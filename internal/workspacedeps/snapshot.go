// Package workspacedeps stages immutable dependency source next to a single
// writable checkout. A dependency is never a Git delivery target.
package workspacedeps

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const Marker = ".openreview-dependency"
const CheckoutName = "checkout"
const maxSnapshotBytes = 256 << 20
const maxSnapshotEntries = 20000

var directoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,55}$`)
var gitCommit = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)

type Pin struct {
	Directory string `json:"directory"`
	CommitSHA string `json:"commit_sha"`
}

type Snapshot struct {
	Pin
	Path string `json:"snapshot_path"`
}

func ValidPins(pins []Pin) bool {
	if len(pins) > 8 {
		return false
	}
	seen := make(map[string]bool, len(pins))
	for _, pin := range pins {
		key := strings.ToLower(pin.Directory)
		if !directoryName.MatchString(pin.Directory) || key == CheckoutName || seen[key] || !gitCommit.MatchString(pin.CommitSHA) {
			return false
		}
		seen[key] = true
	}
	return true
}

func Pins(snapshots []Snapshot) []Pin {
	pins := make([]Pin, 0, len(snapshots))
	for _, s := range snapshots {
		pins = append(pins, s.Pin)
	}
	return pins
}

func Validate(snapshots []Snapshot) error {
	if !ValidPins(Pins(snapshots)) {
		return fmt.Errorf("workspace dependencies need unique sibling directories and exact Git commits")
	}
	for _, s := range snapshots {
		if !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path || s.Path == "/" {
			return fmt.Errorf("deployment dependency snapshot path must be absolute and clean")
		}
	}
	return nil
}

// Verify checks the immutable commit marker published by the trusted snapshot
// command. The caller enforces the read-only mount or ownership boundary.
func Verify(dir, sha string) error {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o222 != 0 {
		return fmt.Errorf("dependency snapshot must be an immutable directory")
	}
	name := filepath.Join(dir, Marker)
	info, err = os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(sha)+1) || info.Mode().Perm()&0o222 != 0 {
		return fmt.Errorf("dependency snapshot marker is missing or invalid")
	}
	raw, err := os.ReadFile(name)
	if err != nil || string(raw) != sha+"\n" {
		return fmt.Errorf("dependency snapshot does not match the required commit")
	}
	return nil
}

// Stage copies deployment-owned snapshots into one private attempt root. It
// never uses the writable repository's credentials or runs dependency code.
func Stage(root string, snapshots []Snapshot) error {
	if err := Validate(snapshots); err != nil {
		return err
	}
	for _, s := range snapshots {
		if err := Verify(s.Path, s.CommitSHA); err != nil {
			return fmt.Errorf("dependency %s: %w", s.Directory, err)
		}
		if err := copySnapshot(s.Path, filepath.Join(root, s.Directory)); err != nil {
			return fmt.Errorf("stage dependency %s: %w", s.Directory, err)
		}
	}
	return nil
}

func copySnapshot(source, target string) error {
	var dirs []string
	var count int
	var bytes int64
	err := filepath.WalkDir(source, func(path string, item os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || !safePath(rel) || (rel != "." && filepath.Base(rel) == Marker && rel != Marker) {
			return fmt.Errorf("unexpected path in dependency snapshot")
		}
		count++
		if count > maxSnapshotEntries {
			return fmt.Errorf("dependency snapshot has too many entries")
		}
		destination := filepath.Join(target, rel)
		if item.IsDir() {
			dirs = append(dirs, destination)
			return os.Mkdir(destination, 0o755)
		}
		info, err := item.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotBytes-bytes {
			return fmt.Errorf("dependency snapshot contains an unsupported entry or exceeds its size limit")
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		bytes += info.Size()
		return writeFile(destination, in, info.Size(), 0o444|info.Mode().Perm()&0o111)
	})
	if err != nil {
		return err
	}
	return makeDirsReadOnly(dirs)
}

// Fetch exports a pinned commit from an authorized HTTPS/SSH source or a
// trusted local Git mirror. Only the operator runs it with its read identity.
func Fetch(ctx context.Context, git, source, sha, target string) error {
	if !gitCommit.MatchString(sha) || !filepath.IsAbs(target) || filepath.Clean(target) != target || target == "/" {
		return fmt.Errorf("snapshot requires an exact Git commit and an absolute output directory")
	}
	if !filepath.IsAbs(source) && !validRemote(source) {
		return fmt.Errorf("use an authorized HTTPS or SSH Git URL without embedded credentials, or a local Git mirror")
	}
	if _, err := os.Lstat(target); err == nil {
		return Verify(target, sha)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if git == "" {
		git = "git"
	}
	if !filepath.IsAbs(source) {
		tmp, err := os.MkdirTemp("", "openreview-dependency-git-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		init := []string{"init", "--bare", "--quiet", "--template="}
		if len(sha) == 64 {
			init = append(init, "--object-format=sha256")
		}
		if err := gitCommand(ctx, git, tmp, init...).Run(); err != nil {
			return fmt.Errorf("initialize dependency fetch")
		}
		if err := gitCommand(ctx, git, tmp, "fetch", "--no-tags", "--no-recurse-submodules", "--depth=1", "--", source, sha).Run(); err != nil {
			return fmt.Errorf("fetch exact dependency commit with the configured read identity")
		}
		source = tmp
	}
	if id, err := gitCommand(ctx, git, source, "rev-parse", "--verify", sha+"^{commit}").Output(); err != nil || strings.TrimSpace(string(id)) != sha {
		return fmt.Errorf("dependency commit is not available in the authorized Git source")
	}
	tmp, err := os.MkdirTemp(filepath.Dir(target), ".openreview-dependency-source-")
	if err != nil {
		return err
	}
	defer removeSnapshot(tmp)
	command := gitCommand(ctx, git, source, "archive", "--format=tar", sha)
	stream, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start dependency archive")
	}
	dirs, extractErr := extractSnapshot(tar.NewReader(stream), tmp)
	if extractErr == nil {
		// Drain the archive padding before closing the pipe.
		_, extractErr = io.Copy(io.Discard, stream)
	}
	_ = stream.Close()
	waitErr := command.Wait()
	if extractErr != nil {
		return extractErr
	}
	if waitErr != nil {
		return fmt.Errorf("export dependency source at the pinned commit")
	}
	if err := writeFile(filepath.Join(tmp, Marker), strings.NewReader(sha+"\n"), int64(len(sha)+1), 0o444); err != nil {
		return err
	}
	if err := makeDirsReadOnly(append([]string{tmp}, dirs...)); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("publish immutable dependency snapshot: %w", err)
	}
	return nil
}

func gitCommand(ctx context.Context, git, dir string, args ...string) *exec.Cmd {
	argv := append([]string{"-C", dir, "-c", "protocol.ext.allow=never", "-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, git, argv...)
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_INDEX_FILE", "GIT_TERMINAL_PROMPT"}, key) {
			continue
		}
		cmd.Env = append(cmd.Env, v)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	return cmd
}

func validRemote(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.Path == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return u.User == nil
	}
	if u.Scheme == "ssh" {
		if u.User != nil {
			_, hasPassword := u.User.Password()
			return !hasPassword && directoryName.MatchString(u.User.Username())
		}
		return true
	}
	return false
}

func safePath(name string) bool {
	if !filepath.IsLocal(name) || strings.Contains(name, "\\") {
		return false
	}
	for _, part := range strings.Split(name, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") || part == ".." {
			return false
		}
	}
	return true
}

func extractSnapshot(reader *tar.Reader, root string) ([]string, error) {
	var dirs []string
	var remaining int64 = maxSnapshotBytes
	for n := 0; ; n++ {
		h, err := reader.Next()
		if err == io.EOF {
			return dirs, nil
		}
		if err != nil || n >= maxSnapshotEntries || h.Size < 0 || h.Size > remaining {
			return nil, fmt.Errorf("dependency archive exceeds its size or entry limit")
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "." || !safePath(name) || filepath.Clean(name) != name || filepath.Base(name) == Marker {
			return nil, fmt.Errorf("dependency archive contains an unsafe path")
		}
		dest := filepath.Join(root, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(dest, 0o755); err != nil {
				return nil, err
			}
			dirs = append(dirs, dest)
		case tar.TypeReg:
			if err := writeFile(dest, reader, h.Size, 0o444|os.FileMode(h.Mode)&0o111); err != nil {
				return nil, err
			}
			remaining -= h.Size
		default:
			return nil, fmt.Errorf("dependency archive must contain only regular files and directories")
		}
	}
}

func writeFile(path string, src io.Reader, size int64, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.CopyN(f, src, size)
	if err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func makeDirsReadOnly(dirs []string) error {
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], 0o555); err != nil {
			return err
		}
	}
	return nil
}

func removeSnapshot(root string) {
	_ = filepath.WalkDir(root, func(path string, item os.DirEntry, err error) error {
		if err == nil && item.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(root)
}
