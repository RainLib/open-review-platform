package domain

import (
	"github.com/google/uuid"
	"testing"
)

func TestMergeRulesNarrowLowRisk(t *testing.T) {
	r := AgentMergeRules{TargetBranch: "release/next", Automatic: true, MaxFiles: 2, MaxLines: 20, Paths: []MergePathRule{
		{"docs/", "low"}, {"docs/private/", "high"}, {"docs/draft.md", "medium"}, {"README.md", "low"}, {"docs/private/public.md", "low"},
	}}
	policy := AgentWorkflowPolicy{Enabled: true, AutoMergeLowRisk: true, MaxTaskAttempts: 1, RequireCriterionEvidence: true, RequiredChecks: []string{"CI / tests"}, MergeRules: &r}
	if !policy.Valid() {
		t.Fatal("valid rules rejected")
	}
	for _, change := range []func(*AgentMergeRules){
		func(c *AgentMergeRules) { c.TargetBranch = "release/*" }, func(c *AgentMergeRules) { c.TargetBranch = "refs/heads/main" },
		func(c *AgentMergeRules) { c.MaxLines = 501 }, func(c *AgentMergeRules) { c.MaxFiles = 11 },
		func(c *AgentMergeRules) { c.Automatic = false; c.PromoteDrafts = true },
		func(c *AgentMergeRules) { c.Paths = []MergePathRule{{"docs/", "medium"}} },
		func(c *AgentMergeRules) { c.Paths = append(c.Paths, MergePathRule{"docs/", "high"}) },
		func(c *AgentMergeRules) { c.Paths = append(c.Paths, MergePathRule{"x/../docs/", "low"}) },
		func(c *AgentMergeRules) { c.Paths = append(c.Paths, MergePathRule{"x", "none"}) },
	} {
		invalid := r
		change(&invalid)
		if invalid.Valid() {
			t.Fatalf("invalid rules accepted: %+v", invalid)
		}
	}
	policy.AutoMergeLowRisk = false
	if policy.Valid() {
		t.Fatal("inactive eligibility granted automation")
	}
	c := AgentTaskClassification{TaskID: uuid.New(), Decision: "requires_human", RiskLevel: "low", Evaluation: []AgentTaskEvaluation{
		{Stage: "judge", Outcome: "passed"}, {Stage: "evaluate", Outcome: "passed"}, {Stage: "verify", Outcome: "passed"}}}
	criteria := []string{"Check text"}
	proof := []AgentCriterionResult{{Criterion: criteria[0], Status: "passed", Evidence: "verified documentation"}}
	for _, tc := range []struct {
		path, from, branch string
		lines, findings    int
		level, reason      string
	}{
		{"docs/intro.md", "", "release/next", 20, 0, "low", "within_rules"},
		{"README.md", "", "release/next", 1, 0, "low", "within_rules"},
		{"docs/intro.md", "", "main", 1, 0, "medium", "target_mismatch"},
		{"docs/draft.md", "", "release/next", 1, 0, "medium", "manual_path"},
		{"docs/private/public.md", "", "release/next", 1, 0, "high", "high_risk_path"},
		{"docs/intro.md", "docs/private/team.md", "release/next", 1, 0, "high", "high_risk_path"},
		{"docs/intro.md", ".github/workflows/build.yml", "release/next", 1, 0, "high", "outside_envelope"},
		{"docs-other/intro.md", "", "release/next", 1, 0, "medium", "manual_path"},
		{"docs/intro.md", "", "release/next", 21, 0, "medium", "size_limit"},
		{"docs/intro.md", "", "release/next", 2, 1, "medium", "review_findings"},
		{"docs/CODEOWNERS", "", "release/next", 2, 0, "high", "outside_envelope"},
	} {
		f := ReviewFileScope{Path: tc.path, PreviousPath: tc.from, Selected: true, Score: 10, ChangeType: "modified", StatsKnown: true, Additions: tc.lines}
		if f.PreviousPath != "" {
			f.ChangeType = "renamed"
		}
		plan := ReviewExecutionPlan{Mode: "standard", SelectedPaths: []string{f.Path}, FileScopes: []ReviewFileScope{f}}
		d := r.Assess(tc.branch, c, criteria, proof, plan, tc.findings)
		if d.Level != tc.level || d.Reason != tc.reason {
			t.Errorf("%+v: %+v", tc, d)
		}
	}
}
