//go:build !unix

package orcaplanner

import "errors"

func readArtifact(worktree, name string) ([]byte, error) {
	return nil, errors.New("safe artifact collection is unavailable on this operating system")
}
