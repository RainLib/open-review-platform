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
	Repository         string            `json:"repository"`
	Base               string            `json:"base"`
	Package            string            `json:"package"`
	AdditionalPackages []string          `json:"additional_packages,omitempty"`
	ModuleFiles        map[string]string `json:"module_files,omitempty"`
	Files              []string          `json:"files"`
	Criterion          []string          `json:"criterion"`
}

var (
	other    = regexp.MustCompile(`^\./(cmd|internal|pkg)(/[a-zA-Z0-9][a-zA-Z0-9_-]*)+$`)
	checksum = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commit   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	command  = regexp.MustCompile(`^\./cmd/[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	source   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*\.go$`)
)

// Packages lists the executable first and then each additional test target.
func (t Task) Packages() []string { return append([]string{t.Package}, t.AdditionalPackages...) }

func (t Task) Validate() error {
	if t.Repository == "" || strings.TrimSpace(t.Repository) != t.Repository || !commit.MatchString(t.Base) || strings.Trim(t.Base, "0") == "" || !command.MatchString(t.Package) {
		return fmt.Errorf("invalid Go verification repository, base or command package")
	}
	if len(t.Files) == 0 || len(t.Files) > 100 || !slices.IsSorted(t.Files) {
		return fmt.Errorf("expected sorted Go verification paths")
	}
	if len(t.AdditionalPackages) > 15 || !slices.IsSorted(t.AdditionalPackages) {
		return fmt.Errorf("expected at most 15 sorted additional Go packages")
	}
	tested := map[string]bool{}
	for _, name := range t.Packages() {
		if _, seen := tested[name]; seen || !other.MatchString(name) {
			return fmt.Errorf("invalid or repeated Go package")
		}
		tested[name] = false
	}
	for name, digest := range t.ModuleFiles {
		if (name != "go.mod" && name != "go.sum") || !checksum.MatchString(digest) || !slices.Contains(t.Files, name) {
			return fmt.Errorf("invalid Go module file binding")
		}
	}
	for i, f := range t.Files {
		if i > 0 && f == t.Files[i-1] {
			return fmt.Errorf("duplicate Go verification path")
		}
		if _, ok := t.ModuleFiles[f]; ok {
			continue
		}
		dir := "./" + path.Dir(f)
		if _, ok := tested[dir]; !ok || !source.MatchString(path.Base(f)) || path.Clean(f) != f {
			return fmt.Errorf("invalid or unbound Go verification path")
		}
		if strings.HasSuffix(f, "_test.go") {
			tested[dir] = true
		}
	}
	for _, ok := range tested {
		if !ok {
			return fmt.Errorf("each Go package requires a changed test file")
		}
	}
	if len(t.Criterion) == 0 || len(t.Criterion) > 20 {
		return fmt.Errorf("Go verification requires 1–20 criteria")
	}
	for i, c := range t.Criterion {
		if c != strings.TrimSpace(c) || len(c) < 3 || len(c) > 1000 || strings.ContainsRune(c, 0) || slices.Contains(t.Criterion[:i], c) {
			return fmt.Errorf("invalid or repeated Go verification criterion")
		}
	}
	return nil
}
