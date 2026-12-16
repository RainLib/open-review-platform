package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/risk"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type skillFixture struct {
	RunnerStore
	ReviewExecutor
	snap    domain.RuleSnapshot
	logs    []rules.Group
	prompts map[string]string
	results []domain.Finding
}

func (f *skillFixture) RuleSnapshotForJob(context.Context, uuid.UUID) (domain.RuleSnapshot, error) {
	return f.snap, nil
}
func (f *skillFixture) RecordReviewGroups(_ context.Context, _ uuid.UUID, groups []rules.Group) error {
	f.logs = groups
	return nil
}
func (f *skillFixture) ReviewMaterials(_ context.Context, _ uuid.UUID, refs []skillset.Ref) (skillset.Bundle, []string, error) {
	var result skillset.Bundle
	for _, r := range refs {
		item, err := skillset.Build(r, map[string]string{"SKILL.md": "check-replay"})
		if err != nil {
			return nil, nil, store.ErrSkillUnavailable
		}
		result = append(result, item)
	}
	return result, nil, nil
}
func (f *skillFixture) ReviewWithRuleAndSelectedPaths(_ context.Context, _, _, _ string, raw []byte, files []string) ([]domain.Finding, error) {
	for _, file := range files {
		f.prompts[file] = string(raw)
	}
	if f.results != nil {
		return f.results, nil
	}
	issue := domain.Finding{Path: files[0], Body: "result"}
	return []domain.Finding{issue, issue, {Path: "foreign.ts"}}, nil
}
func TestReviewSkillGroups(t *testing.T) {
	source := func(key, include, exclude string) rules.Source {
		raw, _ := json.Marshal(map[string]string{"prompt": key})
		return rules.Source{VersionID: uuid.NewString(), Rules: []rules.Rule{{Key: key, Enforcement: rules.Advisory, MergeBehavior: rules.Replace, Severity: "high", Content: raw}}, Filters: []rules.Filter{{Include: include, Exclude: exclude}}}
	}
	sources := []rules.Source{source("public.common", "", ""), source("sync.replay", "src/**", "**/generated/**"), source("docs.check", "docs/**", "")}
	ref := skillset.Ref{ID: uuid.New(), Digest: skillset.Digest(map[string]string{"SKILL.md": "check-replay"}), Name: "offline", Stage: "review", Rule: "sync.replay", Required: true}
	snap := rules.Snapshot{Engine: "ocr", Scoped: sources, Skills: []skillset.Ref{ref, ref}}
	f := &skillFixture{prompts: map[string]string{}}
	f.snap.CanonicalPayload, _ = json.Marshal(snap)
	p := Processor{Store: f, Executor: f}
	plan := risk.Plan{Selected: []risk.Item{{Path: "src/sync/retry.ts"}, {Path: "src/generated/a.ts"}, {Path: "docs/help.md"}, {Path: "src/queue.ts"}}}
	out, err := p.reviewWithSnapshot(t.Context(), domain.ReviewJob{}, "", "", plan)
	if err != nil || len(out) != 3 || len(f.logs) != 3 || len(f.prompts) != 4 {
		t.Fatal(err, len(out), len(f.logs))
	}
	for file, prompt := range f.prompts {
		if !strings.Contains(prompt, "public.common") || strings.Contains(prompt, "docs.check") != strings.HasPrefix(file, "docs/") || strings.Contains(prompt, "sync.replay") != (file == "src/queue.ts" || file == "src/sync/retry.ts") || strings.Contains(prompt, "check-replay") != strings.Contains(prompt, "sync.replay") {
			t.Fatal("scope leaked", file, prompt)
		}
	}
	if len(f.logs[0].Skills) != 1 || f.logs[0].Status != "completed" || f.logs[0].Evidence != 1 {
		t.Fatal(f.logs)
	}
	snap.Skills[0].Checks = []skillset.Check{{Key: "check", Contains: "retry"}}
	f.snap.CanonicalPayload, _ = json.Marshal(snap)
	if items, e := p.reviewWithSnapshot(t.Context(), domain.ReviewJob{}, "", "", plan); !isTerminalExecutionFailure(e) || len(items) != 0 || f.logs[0].Status != "blocked" || f.logs[2].Status != "completed" {
		t.Fatal("partial evidence", e, f.logs)
	}
	snap.Skills[0].Digest = "mismatch"
	f.snap.CanonicalPayload, _ = json.Marshal(snap)
	if _, e := p.reviewWithSnapshot(t.Context(), domain.ReviewJob{}, "", "", plan); e == nil || f.logs[0].Status != "blocked" || f.logs[2].Status != "completed" {
		t.Fatal("missing mandatory material")
	}
}

func TestReviewSkillEvidenceGate(t *testing.T) {
	ref := skillset.Ref{ID: uuid.New(), Digest: skillset.Digest(map[string]string{"SKILL.md": "check-replay"}), Name: "offline", Stage: "review", Required: true, Checks: []skillset.Check{{Key: "retry", Contains: "operation_id"}, {Key: "ack", Contains: "sequence"}}}
	f := &skillFixture{prompts: map[string]string{}}
	p := Processor{Store: f, Executor: f}
	plan := risk.Plan{Selected: []risk.Item{{Path: "src/a.go"}}}
	run := func(items []domain.Finding) ([]domain.Finding, error) {
		f.results = items
		f.snap.CanonicalPayload, _ = json.Marshal(rules.Snapshot{SchemaVersion: 2, Engine: "ocr", Skills: []skillset.Ref{ref}})
		return p.reviewWithSnapshot(t.Context(), domain.ReviewJob{}, "", "", plan)
	}
	hit := domain.Finding{Path: "src/a.go", StartLine: 11, Body: "[skill:offline:retry] operation_id 42"}
	wrong := domain.Finding{Path: "docs/a.md", StartLine: 10, Body: "[skill:offline:ack] sequence 1"}
	if items, err := run([]domain.Finding{hit, wrong}); !isTerminalExecutionFailure(err) || len(items) != 0 || f.logs[0].Status != "blocked" || len(f.logs[0].Missing) != 1 {
		t.Fatal(items, err, f.logs)
	}
	wrong.Path = hit.Path
	if items, err := run([]domain.Finding{hit, wrong}); err != nil || len(items) != 0 || len(f.logs[0].Proofs) != 2 || f.logs[0].Evidence != 0 {
		t.Fatal(items, err, f.logs)
	}
	hit.Body += "\nA user-visible defect"
	if items, err := run([]domain.Finding{hit, wrong}); err != nil || len(items) != 1 || items[0].Body != "A user-visible defect" {
		t.Fatal(items, err)
	}
	ref.Required = false
	if _, err := run([]domain.Finding{}); err != nil || f.logs[0].Status != "completed" || len(f.logs[0].Missing) != 2 {
		t.Fatal(err, f.logs)
	}
}
