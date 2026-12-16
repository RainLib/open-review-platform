package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

func TestPolicySkillGovernance(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'admin','admin',true)", n.TenantID)
	exec(`INSERT INTO provider_installations(tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,'gitlab','fixture','team/repo','https://gitlab.example.com/api/v4','fixture','verified')`, n.TenantID)
	call := func(actor string, c SkillCommand) (any, error) { return s.SkillConsole(ctx, actor, slug, c) }
	write := func(c SkillCommand) map[string]any {
		t.Helper()
		x, e := call("owner", c)
		must(e)
		return x.(map[string]any)
	}
	sample := skillset.Sample{Check: skillset.Check{Key: "replay", Contains: "operation_id"}, Positive: "operation_id 42", Negative: "operation_id fails"}
	submit := SkillCommand{Action: "submit", Name: "replay", Stages: []string{"plan", "verify", "develop", "repair", "review"}, Files: map[string]string{"SKILL.md": "test"}, Samples: []skillset.Sample{sample}}
	if _, e := call("owner", submit); !errors.Is(e, ErrSkillPolicy) {
		t.Fatal("bad negative example accepted", e)
	}
	submit.Samples[0].Negative = "absent"
	v := write(submit)["id"].(uuid.UUID)
	_, e := call("admin", SkillCommand{Action: "approve", ID: v, Note: "ok"})
	must(e)
	b := SkillCommand{Action: "bind", Workspace: true, VersionID: v, Required: true, Stage: "plan"}
	write(b)
	targets := []SkillTarget{{task.Provider, task.APIBaseURL, task.Repository}, {domain.ProviderGitLab, "https://gitlab.example.com/api/v4", "team/repo"}}
	for _, stage := range []string{"plan", "verify", "develop", "repair"} {
		if stage != "plan" {
			b.Stage = stage
			write(b)
		}
		for _, r := range targets {
			preview := SkillCommand{Action: "preview", Provider: r.Provider, API: r.API, Repo: r.Repo, Stage: stage, Branch: "dev"}
			g := write(preview)["groups"].([]rules.Group)[0]
			if len(g.Skills) != 1 || !g.Skills[0].Workspace || len(g.Skills[0].Checks) != 1 || !g.Skills[0].Required {
				t.Fatal(stage, g)
			}
		}
	}
	// A repository binding cannot relax an inherited mandatory requirement.
	local := SkillCommand{Action: "bind", Provider: task.Provider, API: task.APIBaseURL, Repo: task.Repository, Stage: "plan", Branch: "main", VersionID: v}
	write(local)
	local.Action = "preview"
	refs := write(local)["groups"].([]rules.Group)[0].Skills
	if len(refs) != 1 || !refs[0].Required {
		t.Fatal(refs)
	}
	batch := SkillCommand{Action: "batchPreview", Targets: targets, VersionID: v, Stage: "review", Branch: "main", Pattern: "src/**", Required: true}
	preview := write(batch)
	if !preview["passed"].(bool) || len(preview["diffs"].([]skillDiff)) != 2 {
		t.Fatal(preview)
	}
	count := func(want int) {
		t.Helper()
		var got int
		must(s.pool.QueryRow(ctx, `SELECT count(*) FROM policy_skill_bindings WHERE tenant_id=$1 AND stage='review'`, n.TenantID).Scan(&got))
		if got != want {
			t.Fatal("unexpected batch changes", got)
		}
	}
	count(0)
	batch.Token = preview["token"].(string)
	batch.Action = "batch"
	batch.Pattern = "docs/**"
	if _, e = call("owner", batch); !errors.Is(e, ErrConflict) {
		t.Fatal("changed token accepted", e)
	}
	count(0)
	batch.Pattern = "src/**"
	invalid := batch
	invalid.Targets = append([]SkillTarget(nil), batch.Targets...)
	invalid.Targets[1].Repo = "unauthorized/repo"
	if _, e = call("owner", invalid); e == nil {
		t.Fatal("unauthorized batch")
	}
	count(0)
	write(batch)
	count(2)
	if _, e = call("owner", batch); !errors.Is(e, ErrConflict) {
		t.Fatal("stale batch replay", e)
	}
	batch.Action = "batchPreview"
	for _, d := range write(batch)["diffs"].([]skillDiff) {
		if d.State != "unchanged" || d.Revision != 1 {
			t.Fatal(d)
		}
	}
	action := domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()}
	_, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, action)
	must(e)
	j, e := s.ClaimAnalysis(ctx, n)
	must(e)
	if !strings.Contains(j.Instruction, "[skill:replay:replay]") || strings.Contains(j.Instruction, "operation_id 42") {
		t.Fatal("missing instructions or sample leakage")
	}
	must(s.BindAnalysis(ctx, n, j, "thread1", ""))
	must(s.BindAnalysis(ctx, n, j, "thread1", "native1"))
	must(s.FinishAnalysis(ctx, n, j, "completed", "no evidence"))
	var state string
	var missing []string
	must(s.pool.QueryRow(ctx, "SELECT state,skill_missing FROM agent_session_turns WHERE id=$1", j.TurnID).Scan(&state, &missing))
	if state != "failed" || len(missing) != 1 {
		t.Fatal(state, missing)
	}
	exec(`INSERT INTO policy_skill_events(tenant_id,actor,action,object_id,detail) SELECT $1,'owner','test',gen_random_uuid(),'{}' FROM generate_series(1,55)`, n.TenantID)
	result := write(SkillCommand{Action: "list"})
	if !result["more"].(map[string]bool)["events"] || len(result["usage"].([]json.RawMessage)) == 0 {
		t.Fatal("missing usage or paging")
	}
	more := write(SkillCommand{Action: "list", Collection: "events", Offset: 50})
	if len(more["events"].([]json.RawMessage)) == 0 {
		t.Fatal("next page empty")
	}
}
