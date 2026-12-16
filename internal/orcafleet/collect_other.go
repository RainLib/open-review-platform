//go:build !unix

package orcafleet

import "fmt"

func readCandidate(root, name string) ([]byte, error) {
	return nil, fmt.Errorf("automatic collection is unavailable on this operating system")
}
func readArtifact(root, name, artifact string) ([]byte, error) {
	return nil, fmt.Errorf("unsupported collector OS")
}
func writeRecoveryFile(root, name, dest string, data []byte) error {
	return fmt.Errorf("unsupported collector OS")
}
