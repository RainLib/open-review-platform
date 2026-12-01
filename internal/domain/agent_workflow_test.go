package domain

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAgentAcceptanceRequiresFreshIndependentExactCommitChecks(t *testing.T) {
	head := strings.Repeat("a", 40)
	now := time.Now()
	policy := AgentWorkflowPolicy{Enabled: true, MaxRepairCycles: 2, MaxTaskAttempts: 3, RequiredChecks: []string{"CI / tests"}}
	const reviewNumber = 19
	base := ProviderCheckObservation{State: "observed", HeadSHA: head, ObservedAt: &now, Checks: []ProviderCheck{{Kind: "check_run", Name: "CI / tests", State: "success", Origin: "independent", ReviewNumber: reviewNumber}}}
	cases := []struct {
		name   string
		change func(*ProviderCheckObservation)
	}{
		{"wrong commit", func(o *ProviderCheckObservation) { o.HeadSHA = strings.Repeat("b", 40) }},
		{"incomplete page", func(o *ProviderCheckObservation) { o.Truncated = true }},
		{"pending snapshot", func(o *ProviderCheckObservation) { o.State = "running" }},
		{"own check", func(o *ProviderCheckObservation) {
			o.Checks[0].Origin = "open_review"
		}},
		{"unknown origin", func(o *ProviderCheckObservation) { o.Checks[0].Origin = "" }},
		{"legacy unbound check", func(o *ProviderCheckObservation) { o.Checks[0].ReviewNumber = 0 }},
		{"same SHA but different review", func(o *ProviderCheckObservation) { o.Checks[0].ReviewNumber++ }},
		{"commit-only status", func(o *ProviderCheckObservation) { o.Checks[0].Kind = "commit_status" }},
		{"missing required check", func(o *ProviderCheckObservation) { o.Checks[0].Name = "other" }},
		{"failed check", func(o *ProviderCheckObservation) { o.Checks[0].State = "failure" }},
		{"expired snapshot", func(o *ProviderCheckObservation) { past := now.Add(-11 * time.Minute); o.ObservedAt = &past }},
		{"future snapshot", func(o *ProviderCheckObservation) { future := now.Add(time.Hour); o.ObservedAt = &future }},
		{"no snapshot time", func(o *ProviderCheckObservation) { o.ObservedAt = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := base
			o.Checks = slices.Clone(base.Checks)
			tc.change(&o)
			if ready, _ := AgentChecksReady(o, policy, head, reviewNumber); ready {
				t.Fatal("unverified acceptance allowed")
			}
		})
	}
	if ready, reason := AgentChecksReady(base, policy, head, reviewNumber); !ready {
		t.Fatal(reason)
	}
}

func TestAgentCriterionReviewPreservesSourceOrderAndDoesNotInferCoverage(t *testing.T) {
	original := []string{"Retain failure", "Retry twice", "Keep the breadcrumb"}
	proof := []AgentCriterionResult{
		{Criterion: "Retry twice", Status: "failed", Evidence: "Observed three retries"},
		{Criterion: "Retain failure", Status: "passed", Evidence: "Failure output observed"},
		{Criterion: "keep the breadcrumb", Status: "passed", Evidence: "Not an exact criterion match"},
		{Criterion: "Additional plan check", Status: "passed", Evidence: "Not an original criterion"},
	}
	want := []AgentCriterionReview{
		{Criterion: original[0], Status: "passed", Evidence: proof[1].Evidence},
		{Criterion: original[1], Status: "failed", Evidence: proof[0].Evidence},
		{Criterion: original[2], Status: AgentCriterionMissingEvidence},
	}
	if got := ReviewAgentCriteria(original, proof); !slices.Equal(got, want) {
		t.Fatalf("review = %+v, want %+v", got, want)
	}
	for _, row := range ReviewAgentCriteria(original, append(proof, proof[1])) {
		if row.Status != AgentCriterionMissingEvidence || row.Evidence != "" {
			t.Fatalf("ambiguous proof was treated as evidence: %+v", row)
		}
	}
}

func TestAgentWorkflowBudgetsAndAcceptanceInput(t *testing.T) {
	if !(AgentWorkflowPolicy{}).Valid() {
		t.Fatal("legacy policy rejected")
	}
	for _, p := range []AgentWorkflowPolicy{{MaxRepairCycles: 1}, {Enabled: true}, {Enabled: true, MaxTaskAttempts: 6}, {Enabled: true, MaxTaskAttempts: 2, MaxRepairCycles: 4}, {Enabled: true, MaxTaskAttempts: 2, RequiredChecks: []string{"CI", "CI"}}} {
		if p.Valid() {
			t.Fatalf("invalid budget accepted: %+v", p)
		}
	}
	input := AgentTaskAcceptanceInput{Revision: 1, HeadSHA: strings.Repeat("a", 40), Decision: "accepted", Reason: "Verified behavior", Evidence: []string{"Regression test passed"}}
	if !input.Valid() {
		t.Fatal("valid evidence rejected")
	}
	input.Evidence = []string{""}
	if input.Valid() {
		t.Fatal("empty evidence accepted")
	}
}

func TestAutoMergeRequiresNamedCIAndCriterionEvidence(t *testing.T) {
	p := AgentWorkflowPolicy{Enabled: true, AutoMergeLowRisk: true, MaxTaskAttempts: 1, RequireCriterionEvidence: true, RequiredChecks: []string{"CI"}}
	if !p.Valid() {
		t.Fatal("governed policy rejected")
	}
	p.RequiredChecks = nil
	if p.Valid() {
		t.Fatal("unnamed CI accepted")
	}
	p.RequiredChecks = []string{"CI"}
	p.RequireCriterionEvidence = false
	if p.Valid() {
		t.Fatal("missing criterion evidence accepted")
	}
	p.Enabled = false
	if p.Valid() {
		t.Fatal("disabled workflow accepted")
	}
}
