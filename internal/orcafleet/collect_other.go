//go:build !unix

package orcafleet

import "fmt"

func readCandidate(root, name string) ([]byte, error) {
	return nil, fmt.Errorf("automatic collection is unavailable on this operating system")
}
