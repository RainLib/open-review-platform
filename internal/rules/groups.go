package rules

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"io/fs"
	"sort"
	"strings"
)

type Filter struct {
	Include string `json:"include"`
	Exclude string `json:"exclude"`
}
type Proof struct {
	Observation string `json:"observation,omitempty"`
	Label       string `json:"label"`
	Path        string `json:"path"`
	Line        int    `json:"line"`
}
type Group struct {
	Matched  []string       `json:"matched,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Proofs   []Proof        `json:"proofs,omitempty"`
	Missing  []string       `json:"missing,omitempty"`
	Paths    []string       `json:"paths"`
	Keys     []string       `json:"rules"`
	Skills   []skillset.Ref `json:"skills"`
	Snapshot Snapshot       `json:"-"`
	Status   string         `json:"status"`
	Evidence int            `json:"evidence"`
	Skipped  []string       `json:"skipped,omitempty"`
}

func Freeze(c Compiled, sources []Source, refs []skillset.Ref) (Compiled, error) {
	// A single filter already has an exact v2 representation. Preserve its
	// digest so a paused canary resolves back to its original baseline.
	if (len(sources) > 1 || len(sources) == 1 && len(sources[0].Filters) > 1 || len(refs) > 0) && (len(c.Snapshot.Include) > 0 || len(c.Snapshot.Exclude) > 0) {
		c.Snapshot.Scoped = sources
	}
	c.Snapshot.Skills = refs
	if !c.Snapshot.Grouped() {
		return c, nil
	}
	c.Canonical = nil
	raw, err := json.Marshal(c.Snapshot)
	if err != nil {
		return Compiled{}, err
	}
	c.Canonical = raw
	c.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	return c, nil
}
func (s Snapshot) Grouped() bool { return len(s.Scoped) > 0 || len(s.Skills) > 0 }
func (s Source) matches(file string) bool {
	if len(s.Filters) == 0 {
		return true
	}
	for _, p := range s.Filters {
		if skillset.Match(p.Include, file) && (p.Exclude == "" || !skillset.Match(p.Exclude, file)) {
			return true
		}
	}
	return false
}

// Resolve applies each binding's exclusion locally, before re-running the
// normal precedence and exception compiler. Never drop unscoped base rules.
func (s Snapshot) Resolve(files []string) ([]Group, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("missing selected paths for scoped review")
	}
	groups := []Group{}
	bySet := map[string]int{}
	seen := map[string]bool{}
	for _, f := range files {
		if !fs.ValidPath(f) || f == "." || len(f) > 1024 || strings.ContainsAny(f, "\x00\r\n") {
			return nil, fmt.Errorf("invalid changed path")
		}
		if seen[f] {
			continue
		}
		seen[f] = true
		snap := s
		if len(s.Scoped) == 0 {
			allowed := len(s.Include) == 0
			for _, pattern := range s.Include {
				allowed = allowed || skillset.Match(pattern, f)
			}
			for _, pattern := range s.Exclude {
				if skillset.Match(pattern, f) {
					allowed = false
				}
			}
			if !allowed {
				snap.Rules = nil
			}
		}
		if len(s.Scoped) > 0 {
			var sources []Source
			for _, src := range s.Scoped {
				if src.matches(f) {
					src.Include = nil
					src.Exclude = nil
					sources = append(sources, src)
				}
			}
			c, err := Compile(sources)
			if err != nil {
				return nil, err
			}
			c, err = ApplyExceptions(c, s.AppliedExceptions)
			if err != nil {
				return nil, err
			}
			snap = c.Snapshot
		}
		snap.Skills = nil
		snap.Scoped = nil
		g := Group{Snapshot: snap, Status: "selected", Keys: []string{}, Skills: []skillset.Ref{}}
		keys := map[string]bool{}
		for _, r := range snap.Rules {
			if !keys[r.Key] {
				g.Keys = append(g.Keys, r.Key)
			}
			keys[r.Key] = true
		}
		used := map[string]int{}
		for _, ref := range s.Skills {
			if !skillset.Match(ref.Pattern, f) || ref.Rule != "" && !keys[ref.Rule] {
				continue
			}
			if ref.RuleVersion != "" {
				match := false
				for _, r := range snap.Rules {
					if r.SourceVersion == ref.RuleVersion && (ref.Rule == "" || ref.Rule == r.Key) {
						match = true
						break
					}
				}
				if !match {
					continue
				}
			}
			g.Matched = append(g.Matched, ref.Binding.String())
			if idx, ok := used[ref.Name]; ok {
				prior := &g.Skills[idx]
				if prior.ID != ref.ID || prior.Reference != ref.Reference {
					return nil, fmt.Errorf("conflicting skill %s for %s", ref.Name, f)
				}
				prior.Required = prior.Required || ref.Required
				continue
			}
			used[ref.Name] = len(g.Skills)
			g.Skills = append(g.Skills, ref)
		}
		raw, _ := json.Marshal([]any{snap.Rules, g.Skills, g.Matched})
		k := string(raw)
		idx, ok := bySet[k]
		if !ok {
			if len(groups) >= 16 {
				return nil, fmt.Errorf("more than 16 review groups")
			}
			idx = len(groups)
			bySet[k] = idx
			groups = append(groups, g)
		}
		groups[idx].Paths = append(groups[idx].Paths, f)
	}
	for i := range groups {
		sort.Strings(groups[i].Paths)
	}
	return groups, nil
}

// CompileForPaths keeps the legacy digest when the flat policy is valid.
// Otherwise only separate rules whose literal path prefixes prove they cannot
// be active on the same file. Ambiguous globs remain in the same partition.
func CompileForPaths(sources []Source) (Compiled, error) {
	flat, original := Compile(sources)
	if original == nil {
		return flat, nil
	}
	prefixes := map[string]struct{}{"": {}}
	bySource := make([][]string, len(sources))
	for i, src := range sources {
		if len(src.Filters) == 0 {
			bySource[i] = []string{""}
		}
		for _, filter := range src.Filters {
			segments := strings.Split(filter.Include, "/")
			prefix := ""
			for _, part := range segments {
				if part == "" || strings.ContainsAny(part, "*?[\\") {
					break
				}
				prefix += part + "/"
			}
			prefixes[prefix] = struct{}{}
			bySource[i] = append(bySource[i], prefix)
		}
	}
	if len(prefixes) < 2 || len(prefixes) > 256 {
		return Compiled{}, original
	}
	ordered := sortedPatterns(prefixes)
	var union []EffectiveRule
	seen := map[[2]string]bool{}
	for _, prefix := range ordered {
		var matched []Source
		for i, roots := range bySource {
			for _, root := range roots {
				if strings.HasPrefix(prefix, root) {
					matched = append(matched, sources[i])
					break
				}
			}
		}
		c, e := Compile(matched)
		if e != nil {
			return Compiled{}, e
		}
		for _, rule := range c.Snapshot.Rules {
			key := [2]string{rule.SourceVersion, rule.Key}
			if !seen[key] {
				union = append(union, rule)
				seen[key] = true
			}
		}
	}
	base, _ := Compile(nil)
	base.Snapshot.Rules = union
	base.Snapshot.Scoped = sources
	return Freeze(base, sources, nil)
}
