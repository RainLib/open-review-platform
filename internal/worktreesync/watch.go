package worktreesync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// WatchTree tracks only the user's exact relative paths. No glob expansion,
// recursive discovery, index writes or following symlinks.
type WatchTree struct {
	Dir, API, Repository, Head, Branch string
	Paths                              []string
}

var ErrEdited = errors.New("file changed during sync; re-read required")

func (t WatchTree) Check(ctx context.Context) error {
	if !ValidSelection(t.Paths) || !oid.MatchString(t.Head) || !RepositoryReady(ctx, t.Dir, t.API, t.Repository) {
		return ErrSnapshot
	}
	r := repo{dir: t.Dir}
	b, e := r.git(ctx, nil, 1024, "rev-parse", "--verify", "HEAD")
	if e != nil || strings.TrimSpace(string(b)) != t.Head {
		return ErrSnapshot
	}
	b, e = r.git(ctx, nil, 1024, "symbolic-ref", "--quiet", "--short", "HEAD")
	if e != nil || strings.TrimSpace(string(b)) != t.Branch {
		return ErrSnapshot
	}
	b, e = r.git(ctx, []byte(strings.Join(t.Paths, "\x00")+"\x00"), 16384, "check-ignore", "--stdin", "-z")
	if e != nil || len(b) != 0 {
		return ErrSnapshot
	}
	// Never attempt to resolve an in-progress Git merge.
	b, e = r.git(ctx, nil, 16384, append([]string{"ls-files", "-z", "--unmerged", "--"}, t.Paths...)...)
	if e != nil || len(b) != 0 {
		return ErrSnapshot
	}
	return nil
}

// BaseHashes are computed from the frozen Git tree, never the cloud working
// copy. Pre-existing edits on a joining device therefore count as edits.
func (t WatchTree) BaseHashes(ctx context.Context) ([]string, error) {
	if !ValidSelection(t.Paths) || !oid.MatchString(t.Head) {
		return nil, ErrSnapshot
	}
	r := repo{dir: t.Dir}
	out := make([]string, len(t.Paths))
	for i, p := range t.Paths {
		entry, e := r.git(ctx, nil, 1024, "ls-tree", "-z", t.Head, "--", p)
		if e != nil {
			return nil, e
		}
		if len(entry) == 0 {
			out[i] = "-"
			continue
		}
		if !bytes.HasPrefix(entry, []byte("100644 blob ")) {
			return nil, ErrSnapshot
		}
		blob, e := r.git(ctx, nil, MaxBytes, "cat-file", "blob", t.Head+":"+p)
		if e != nil {
			return nil, e
		}
		out[i] = File{Data: blob}.Hash()
	}
	return out, nil
}
func readWatch(dir, p string) (File, error) { return readLimit(dir, p, MaxBytes) }
func readLimit(dir, p string, limit int) (File, error) {
	f := File{Path: p}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return f, e
	}
	defer root.Close()
	// Walk parents first so a missing target behind a symlink isn't a deletion.
	for _, part := range parents(p) {
		st, err := root.Lstat(part)
		if errors.Is(err, os.ErrNotExist) {
			f.Delete = true
			return f, nil
		}
		if err != nil || !st.IsDir() {
			return f, ErrSnapshot
		}
	}
	if _, e = root.Lstat(p); errors.Is(e, os.ErrNotExist) {
		f.Delete = true
		return f, nil
	}
	f.Data, e = readLocal(dir, p, limit)
	return f, e
}
func parents(p string) []string {
	var out []string
	for i, c := range p {
		if c == '/' {
			out = append(out, p[:i])
		}
	}
	return out
}
func (t WatchTree) Scan() ([]File, error) {
	if !ValidSelection(t.Paths) {
		return nil, ErrSnapshot
	}
	files := make([]File, len(t.Paths))
	total := 0
	for i, p := range t.Paths {
		f, e := readWatch(t.Dir, p)
		if e != nil {
			return nil, e
		}
		total += len(f.Data)
		if total > MaxBytes {
			return nil, ErrSnapshot
		}
		files[i] = f
	}
	if !ValidLiveFiles(files) {
		return nil, ErrSnapshot
	}
	return files, nil
}

func (t WatchTree) Apply(ctx context.Context, observed, updates []File) error {
	if len(updates) == 0 {
		return nil
	}
	if !ValidLiveFiles(observed) || !ValidLiveFiles(updates) || t.Check(ctx) != nil {
		return ErrSnapshot
	}
	expected := map[string]File{}
	for _, f := range observed {
		expected[f.Path] = f
	}
	for _, f := range updates {
		if _, ok := expected[f.Path]; !ok || !slices.Contains(t.Paths, f.Path) {
			return ErrSnapshot
		}
	}
	root, e := os.OpenRoot(t.Dir)
	if e != nil {
		return e
	}
	defer root.Close()
	for _, f := range updates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e = applyFile(root, t.Dir, expected[f.Path], f); e != nil {
			return e
		}
	}
	return nil
}

func applyFile(root *os.Root, dir string, old, next File) error {
	p := next.Path
	current, e := readLimit(dir, p, RepoFileBytes)
	if e != nil {
		return e
	}
	if current.Hash() == next.Hash() {
		return nil
	}
	if current.Hash() != old.Hash() {
		return ErrEdited
	}
	for _, part := range parents(p) {
		if e = root.Mkdir(part, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		st, e := root.Lstat(part)
		if e != nil || !st.IsDir() {
			return ErrSnapshot
		}
	}
	tmp := path.Join(path.Dir(p), ".orca-sync-"+uuid.NewString())
	if !next.Delete {
		file, e := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		defer root.Remove(tmp)
		if _, e = file.Write(next.Data); e == nil {
			e = file.Sync()
		}
		closeErr := file.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if old.Delete {
		if e = root.Link(tmp, p); errors.Is(e, os.ErrExist) {
			return ErrEdited
		}
		return e
	}
	// Reserve the exact previous file and compare again. A concurrent editor
	// winning the destination cannot be overwritten by a rename.
	backup := tmp + ".old"
	if e = root.Rename(p, backup); e != nil {
		return ErrEdited
	}
	restore := func() error {
		if root.Link(backup, p) != nil {
			return fmt.Errorf("concurrent save; recover the previous file from %s", backup)
		}
		if e := root.Remove(backup); e != nil {
			return e
		}
		return ErrEdited
	}
	data, e := readLocal(dir, backup, RepoFileBytes)
	if e != nil || !bytes.Equal(data, old.Data) {
		return restore()
	}
	if !next.Delete {
		if e = root.Link(tmp, p); e != nil {
			return restore()
		}
	}
	return root.Remove(backup)
}
