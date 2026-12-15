//go:build unix

package orcafleet

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Open each component relative to an already opened directory; no worker
// controlled symlink or FIFO can redirect or block the observer.
func readCandidate(root, name string) ([]byte, error) {
	d, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(d)
	w, err := unix.Openat(d, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(w)
	fd, err := unix.Openat(w, candidateFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), candidateFile)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size > MaxPatchBytes {
		return nil, fmt.Errorf("candidate must be a bounded unlinked regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxPatchBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxPatchBytes {
		return nil, fmt.Errorf("candidate exceeds byte limit")
	}
	return data, nil
}
