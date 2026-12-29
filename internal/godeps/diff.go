// Package godeps compares the require directives in two local go.mod files.
package godeps

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
)

// Change describes a requirement before and after a change. An empty version
// means that the module was absent on that side.
type Change struct {
	Path           string `json:"path"`
	Before         string `json:"before"`
	After          string `json:"after"`
	BeforeIndirect bool   `json:"before_indirect"`
	AfterIndirect  bool   `json:"after_indirect"`
}

type requirement struct {
	version  string
	indirect bool
}

func parse(data []byte) (string, map[string]requirement, error) {
	file, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		// Parser diagnostics can quote arbitrary input from the file.
		return "", nil, errors.New("invalid go.mod syntax")
	}
	if file.Module == nil || strings.TrimSpace(file.Module.Mod.Path) == "" {
		return "", nil, errors.New("missing module path")
	}
	reqs := make(map[string]requirement, len(file.Require))
	for _, r := range file.Require {
		if strings.TrimSpace(r.Mod.Path) == "" {
			return "", nil, errors.New("missing require path")
		}
		if _, exists := reqs[r.Mod.Path]; exists {
			return "", nil, errors.New("duplicate require path")
		}
		reqs[r.Mod.Path] = requirement{r.Mod.Version, r.Indirect}
	}
	return file.Module.Mod.Path, reqs, nil
}

// Diff returns changes in module path order, including changes in directness.
func Diff(base, candidate []byte) ([]Change, error) {
	oldModule, before, err := parse(base)
	if err != nil {
		return nil, fmt.Errorf("base: %w", err)
	}
	newModule, after, err := parse(candidate)
	if err != nil {
		return nil, fmt.Errorf("candidate: %w", err)
	}
	if oldModule != newModule {
		return nil, errors.New("base and candidate module paths differ")
	}

	changes := make([]Change, 0)
	for path, old := range before {
		next := after[path]
		if old != next {
			changes = append(changes, Change{
				Path: path, Before: old.version, After: next.version,
				BeforeIndirect: old.indirect, AfterIndirect: next.indirect,
			})
		}
	}
	for path, next := range after {
		if _, exists := before[path]; !exists {
			changes = append(changes, Change{Path: path, After: next.version, AfterIndirect: next.indirect})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}
