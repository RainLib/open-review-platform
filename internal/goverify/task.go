// Package goverify defines the deployment-owned input shared by the adapter
// and the networkless Go command verifier. It never accepts a shell command.
package goverify

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Task struct {
	Repository string   `json:"repository"`
	Base       string   `json:"base"`
	Package    string   `json:"package"`
	Files      []string `json:"files"`
	Criterion  []string `json:"criterion"`
}

var (
	commit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	command = regexp.MustCompile(`^\./cmd/[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	source  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*\.go$`)
)

func (t Task) Validate() error {
	if t.Repository == "" || strings.TrimSpace(t.Repository) != t.Repository || !commit.MatchString(t.Base) || strings.Trim(t.Base, "0") == "" || !command.MatchString(t.Package) {
		return fmt.Errorf("invalid Go verification repository, base or command package")
	}
	if len(t.Files) == 0 || len(t.Files) > 100 || !slices.IsSorted(t.Files) {
		return fmt.Errorf("expected sorted Go verification paths")
	}
	test := false
	for i, f := range t.Files {
		if !source.MatchString(path.Base(f)) || f != strings.TrimPrefix(t.Package, "./")+"/"+path.Base(f) || (i > 0 && f == t.Files[i-1]) {
			return fmt.Errorf("invalid or repeated Go verification path")
		}
		test = test || strings.HasSuffix(f, "_test.go")
	}
	if !test || len(t.Criterion) == 0 || len(t.Criterion) > 20 {
		return fmt.Errorf("Go verification requires tests and 1–20 criteria")
	}
	for i, c := range t.Criterion {
		if c != strings.TrimSpace(c) || len(c) < 3 || len(c) > 1000 || strings.ContainsRune(c, 0) || slices.Contains(t.Criterion[:i], c) {
			return fmt.Errorf("invalid or repeated Go verification criterion")
		}
	}
	return nil
}
