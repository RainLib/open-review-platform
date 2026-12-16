//go:build unix

package orcaplanner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Resolve every component from the filesystem root without following links.
func readArtifact(worktree, name string) ([]byte, error) {
	if !filepath.IsAbs(worktree) || filepath.Clean(worktree) != worktree || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid artifact path")
	}
	dir, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { unix.Close(dir) }()
	for _, part := range strings.Split(strings.TrimPrefix(worktree, "/"), "/") {
		if part == "" {
			continue
		}
		next, e := unix.Openat(dir, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if e != nil {
			return nil, e
		}
		unix.Close(dir)
		dir = next
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size > 128<<10 {
		return nil, fmt.Errorf("artifact must be a bounded, unlinked regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, (128<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 128<<10 {
		return nil, fmt.Errorf("artifact exceeds limit")
	}
	return b, nil
}
