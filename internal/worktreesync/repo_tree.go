package worktreesync

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type RepoTree struct {
	WatchTree
	Base string
}

const listingLimit = 32 << 20

func (t RepoTree) Check(ctx context.Context) error {
	if !oid.MatchString(t.Base) || !oid.MatchString(t.Head) || !RepositoryReady(ctx, t.Dir, t.API, t.Repository) {
		return ErrSnapshot
	}
	r := repo{dir: t.Dir}
	head, e := r.git(ctx, nil, 128, "rev-parse", "--verify", "HEAD")
	if e != nil || strings.TrimSpace(string(head)) != t.Head {
		return ErrSnapshot
	}
	if t.Branch != "" {
		b, e := r.git(ctx, nil, 1024, "symbolic-ref", "--quiet", "--short", "HEAD")
		if e != nil || strings.TrimSpace(string(b)) != t.Branch {
			return ErrSnapshot
		}
	}
	if _, e = r.git(ctx, nil, 0, "merge-base", "--is-ancestor", t.Base, t.Head); e != nil {
		return ErrSnapshot
	}
	b, e := r.git(ctx, nil, listingLimit, "ls-files", "-v", "-z", "--cached")
	if e != nil {
		return e
	}
	for _, row := range bytes.Split(b, []byte{0}) {
		if len(row) > 0 && row[0] != 'H' {
			return ErrSnapshot
		}
	}
	return nil
}

// Git provides discovery only. File bytes are read from disk without invoking
// text conversion. Untracked files are included unless excluded by Git.
func (t RepoTree) Scan(ctx context.Context) ([]File, error) {
	if err := t.Check(ctx); err != nil {
		return nil, err
	}
	r := repo{dir: t.Dir}
	changed, e := r.git(ctx, nil, listingLimit, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", t.Base, "--")
	if e != nil {
		return nil, e
	}
	extra, e := r.git(ctx, nil, listingLimit, "ls-files", "--others", "--exclude-standard", "-z")
	if e != nil {
		return nil, e
	}
	paths := make(map[string]bool)
	for _, raw := range [][]byte{changed, extra} {
		for _, name := range bytes.Split(raw, []byte{0}) {
			p := string(name)
			if RepoPath(p) {
				paths[p] = true
			}
		}
	}
	if len(paths) > RepoPaths {
		return nil, ErrSnapshot
	}
	files := make([]File, 0, len(paths))
	size := 0
	for p := range paths {
		f, e := readLimit(t.Dir, p, RepoFileBytes)
		if e != nil {
			return nil, e
		}
		size += len(f.Data)
		if size > RepoBytes {
			return nil, ErrSnapshot
		}
		files = append(files, f)
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if !ValidRepoFiles(files) {
		return nil, ErrSnapshot
	}
	return files, nil
}

// A missing entry in the delta is reconstructed locally from the shared
// immutable commit. Never infer deletion from a missing local observation.
func (t RepoTree) original(ctx context.Context, p string) (File, error) {
	r := repo{dir: t.Dir}
	f := File{Path: p}
	b, e := r.git(ctx, nil, 2048, "ls-tree", "-z", t.Base, "--", p)
	if e != nil {
		return f, e
	}
	if len(b) == 0 {
		f.Delete = true
		return f, nil
	}
	if !bytes.HasPrefix(b, []byte("100644 blob ")) {
		return f, ErrSnapshot
	}
	f.Data, e = r.git(ctx, nil, RepoFileBytes, "cat-file", "blob", t.Base+":"+p)
	return f, e
}

func (t RepoTree) Apply(ctx context.Context, observed []File, reply LiveReply) error {
	if !ValidRepoFiles(reply.Apply) || !ValidRepoFiles(observed) || len(reply.Restore) > RepoPaths || t.Check(ctx) != nil {
		return ErrSnapshot
	}
	updates := slices.Clone(reply.Apply)
	total := 0
	for _, p := range reply.Restore {
		if !RepoPath(p) {
			return ErrSnapshot
		}
		f, e := t.original(ctx, p)
		if e != nil {
			return e
		}
		total += len(f.Data)
		if total > RepoBytes {
			return ErrSnapshot
		}
		updates = append(updates, f)
	}
	if len(updates) == 0 {
		return nil
	}
	slices.SortFunc(updates, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if !ValidRepoFiles(updates) {
		return ErrSnapshot
	}
	var names bytes.Buffer
	for _, f := range updates {
		names.WriteString(f.Path)
		names.WriteByte(0)
	}
	ignored, e := (repo{dir: t.Dir}).git(ctx, names.Bytes(), listingLimit, "check-ignore", "-z", "--stdin")
	if e != nil || len(ignored) > 0 {
		return ErrSnapshot
	}
	expected := fileMap(observed)
	root, e := os.OpenRoot(t.Dir)
	if e != nil {
		return e
	}
	defer root.Close()
	for _, f := range updates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		old, ok := expected[f.Path]
		if !ok {
			old, e = t.original(ctx, f.Path)
			if e != nil {
				return e
			}
		}
		if e = applyFile(root, t.Dir, old, f); e != nil {
			return e
		}
	}
	return nil
}

// Verify the actual exported patch, including new files, against the last
// acknowledged repository delta. Never write to the worker's Git index.
func (t RepoTree) VerifyPatch(ctx context.Context, data []byte, expected string) error {
	if !oid.MatchString(t.Base) || len(data) == 0 || expected == "" {
		return ErrSnapshot
	}
	d, e := os.MkdirTemp("", "orca-index-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(d)
	r := repo{dir: t.Dir, index: filepath.Join(d, "index")}
	if _, e = r.git(ctx, nil, 0, "read-tree", t.Base); e != nil {
		return e
	}
	if _, e = r.git(ctx, data, 0, "apply", "--cached", "--whitespace=nowarn", "-"); e != nil {
		return e
	}
	raw, e := r.git(ctx, nil, listingLimit, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-abbrev", "--no-ext-diff", "--no-textconv", t.Base, "--")
	if e != nil {
		return e
	}
	parts := bytes.Split(raw, []byte{0})
	if len(parts)%2 != 1 {
		return ErrSnapshot
	}
	var files []File
	size := 0
	for i := 0; i+1 < len(parts); i += 2 {
		fields := strings.Fields(string(parts[i]))
		p := string(parts[i+1])
		if !RepoPath(p) {
			return ErrSnapshot
		}
		if len(fields) != 5 {
			return ErrSnapshot
		}
		f := File{Path: p, Delete: fields[1] == "000000"}
		if !f.Delete {
			if fields[1] != "100644" || !oid.MatchString(fields[3]) {
				return ErrSnapshot
			}
			f.Data, e = r.git(ctx, nil, RepoFileBytes, "cat-file", "blob", fields[3])
			if e != nil {
				return e
			}
			size += len(f.Data)
			if size > RepoBytes {
				return ErrSnapshot
			}
		}
		files = append(files, f)
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if !ValidRepoFiles(files) || RepoDigest(files) != expected {
		return errors.New("exported candidate differs from acknowledged collaboration")
	}
	return nil
}

// Preview reads a single eligible source change against the same immutable
// commit used by the watcher. The caller supplies an index, never a path.
func (t RepoTree) Preview(ctx context.Context, index int) (any, error) {
	files, e := t.Scan(ctx)
	if e != nil {
		return nil, e
	}
	if index == 0 && len(files) == 0 {
		return map[string]any{"count": 0}, nil
	}
	if index < 0 || index >= len(files) {
		return nil, ErrSnapshot
	}
	after := files[index]
	before, e := t.original(ctx, after.Path)
	if e != nil || !ValidRepoFiles([]File{before}) || t.Check(ctx) != nil {
		return nil, ErrSnapshot
	}
	describe := func(f File) any { return map[string]any{"deleted": f.Delete, "text": string(f.Data)} }
	return map[string]any{"path": after.Path, "count": len(files), "index": index, "base": describe(before), "local": describe(after)}, nil
}
