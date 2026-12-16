package rules

import (
	"encoding/json"
	"testing"

	"github.com/RainLib/open-review-platform/internal/skillset"
)

func TestDisjointScopeAndVersionPin(t *testing.T) {
	source := func(id, pattern string) Source {
		return Source{VersionID: id, Precedence: 20, Include: []string{pattern}, Filters: []Filter{{Include: pattern}}, Rules: []Rule{{Key: "review.api", Severity: "high", Enforcement: Mandatory, MergeBehavior: DenyOverride, Content: json.RawMessage(`{"prompt":"review"}`)}}}
	}
	sources := []Source{source("api", "src/api/**"), source("mobile", "src/mobile/**")}
	if _, err := Compile(sources); err == nil {
		t.Fatal("legacy global compiler changed")
	}
	c, err := CompileForPaths(sources)
	if err != nil {
		t.Fatal(err)
	}
	c, err = Freeze(c, sources, []skillset.Ref{{Name: "sync", RuleVersion: "mobile", Rule: "review.api"}})
	if err != nil {
		t.Fatal(err)
	}
	groups, err := c.Snapshot.Resolve([]string{"src/api/v1.go", "src/mobile/retry.ts", "README.md"})
	if err != nil || len(groups) != 3 || len(groups[0].Skills) != 0 || len(groups[1].Skills) != 1 || len(groups[2].Keys) != 0 {
		t.Fatal(groups, err)
	}
	for _, p := range []string{"src/**", "**/v1.go", "src/api/*.go"} {
		if _, e := CompileForPaths([]Source{sources[0], source("duplicate", p)}); e == nil {
			t.Fatal("overlap accepted", p)
		}
	}
}
