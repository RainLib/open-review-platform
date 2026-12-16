package store

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/rules"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

func TestPolicySkills(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'admin','admin',true)", n.TenantID)
	call := func(actor string, in SkillCommand) (any, error) { return s.SkillConsole(ctx, actor, slug, in) }
	write := func(actor string, in SkillCommand) uuid.UUID {
		t.Helper()
		v, e := call(actor, in)
		must(e)
		return v.(map[string]any)["id"].(uuid.UUID)
	}
	if _, err := call("reviewer", SkillCommand{Action: "list"}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	list := func() { t.Helper(); _, err := call("owner", SkillCommand{Action: "list"}); must(err) }
	list()
	publish := func(text string) uuid.UUID {
		id := write("owner", SkillCommand{Action: "submit", Name: "offline-sync", Files: map[string]string{"SKILL.md": text, "references/review.md": "Check retry."}, Stages: []string{"review", "develop", "plan", "verify"}})
		in := SkillCommand{Action: "approve", ID: id, Note: "reviewed"}
		if _, e := call("owner", in); !errors.Is(e, ErrConflict) {
			t.Fatal("self approval", e)
		}
		write("admin", in)
		if _, e := call("admin", in); !errors.Is(e, ErrConflict) {
			t.Fatal("duplicate approval", e)
		}
		return id
	}
	// Together the two versions exceed the 48 KiB stage limit. Use different
	// names so this also exercises normal published version lookups.
	var refs []skillset.Ref
	for _, name := range []string{"a-optional", "z-required"} {
		files := map[string]string{"SKILL.md": strings.Repeat("x", 26000)}
		id := write("owner", SkillCommand{Action: "submit", Name: name, Files: files, Stages: []string{"review"}})
		write("admin", SkillCommand{Action: "approve", ID: id, Note: "checked"})
		refs = append(refs, skillset.Ref{ID: id, Name: name, Version: 1, Digest: skillset.Digest(files), Stage: "review", Required: name == "z-required"})
	}
	bundle, skips, err := s.loadSkillMaterials(ctx, n.TenantID, refs)
	must(err)
	if len(bundle) != 1 || bundle[0].Name != "z-required" || len(skips) != 1 || skips[0] != "a-optional" || refs[0].Required {
		t.Fatal("mandatory material was displaced or snapshot reordered")
	}
	v1 := publish("first")
	exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name,default_branch) VALUES($1,'777',$2,'main')`, task.InstallationID, task.Repository)
	repos := []skillset.PlannerRepository{{InstallationID: task.InstallationID, Repository: task.Repository}}
	write("owner", SkillCommand{Action: "bind", VersionID: v1, Stage: "plan", Provider: task.Provider, API: task.APIBaseURL, Repo: task.Repository, Branch: "main", Required: true})
	planner, err := s.PlannerSkills(ctx, "owner", slug, repos)
	must(err)
	if len(planner) != 1 || planner[0].Branch != "main" || len(planner[0].Materials) != 1 || planner[0].Materials[0].ID != v1 {
		t.Fatal(planner)
	}
	if _, err = s.PlannerSkills(ctx, "outsider", slug, repos); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	denied := append(repos, skillset.PlannerRepository{InstallationID: uuid.New(), Repository: task.Repository})
	if rows, e := s.PlannerSkills(ctx, "owner", slug, denied); e == nil || len(rows) != 0 {
		t.Fatal("partial catalog returned")
	}
	exec("UPDATE provider_repository_inventory SET default_branch='stable' WHERE installation_id=$1", task.InstallationID)
	planner, err = s.PlannerSkills(ctx, "owner", slug, repos)
	must(err)
	if len(planner[0].Materials) != 0 {
		t.Fatal("wrong branch")
	}
	exec("UPDATE provider_repository_inventory SET default_branch='main' WHERE installation_id=$1", task.InstallationID)
	b := SkillCommand{Action: "bind", VersionID: v1, Stage: "develop", Provider: task.Provider, API: task.APIBaseURL, Repo: task.Repository, Branch: "main", Required: true}
	id := write("owner", b)
	if _, e := call("owner", b); !errors.Is(e, ErrConflict) {
		t.Fatal("missing revision", e)
	}
	other := b
	other.Repo = "another/repo"
	if _, e := call("owner", other); e == nil {
		t.Fatal("unauthorized repository")
	}
	r := b
	r.Stage = "review"
	r.Pattern = "src/**"
	r.Reference = "references/review.md"
	write("owner", r)
	r.Action = "preview"
	r.Paths = []string{"src/sync/retry.ts", "docs/guide.md"}
	out, err := call("owner", r)
	must(err)
	groups := out.(map[string]any)["groups"].([]rules.Group)
	if len(groups) != 2 || len(groups[0].Skills) != 1 || len(groups[1].Skills) != 0 {
		t.Fatal(groups)
	}
	var count int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM rule_snapshots WHERE tenant_id=$1", n.TenantID).Scan(&count))
	if count != 0 {
		t.Fatal("preview persisted")
	}
	_, err = s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(err)
	v2 := publish("second")
	b.ID = id
	b.VersionID = v2
	b.Revision = 1
	write("owner", b)
	materials, _, err := s.planMaterials(ctx, n.TenantID, plan.ID, "develop")
	must(err)
	if len(materials) != 1 || materials[0].Text != "first" {
		t.Fatal("frozen version drift")
	}
	b.VersionID = v1
	b.Revision = 2
	if _, e := call("owner", b); !errors.Is(e, ErrConflict) {
		t.Fatal("unapproved downgrade", e)
	}
	b.Action = "rollback"
	b.Note = "restore prior"
	rollback := write("owner", b)
	decide := SkillCommand{Action: "acceptRollback", ID: rollback, Note: "ok"}
	if _, e := call("owner", decide); !errors.Is(e, ErrConflict) {
		t.Fatal("self rollback", e)
	}
	write("admin", decide)
	list()
	var manifest json.RawMessage
	must(s.pool.QueryRow(ctx, "SELECT skill_manifest FROM agent_task_plans WHERE id=$1", plan.ID).Scan(&manifest))
	detail, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: detail.Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	attempt, err := s.ClaimAgentTaskAttempt(ctx, "fixture", req, time.Minute)
	must(err)
	target, err := s.LoadAgentTaskAttemptTarget(ctx, attempt.ID, "fixture")
	must(err)
	if len(target.Skills) != 1 || target.Skills[0].Text != "first" {
		t.Fatal("missing material")
	}
	must(s.MarkAgentTaskAttemptNeedsAttention(ctx, attempt.ID, "fixture", "required_skill_unavailable", "fixture"))
	exec(`INSERT INTO orca_pool_reports(policy_id,installation_id,report) SELECT id,$1,'{"Nodes":[{"Name":"east","Run":"r","State":"ready","Active":1,"Capacity":3}]}' FROM agent_task_policies WHERE tenant_id=$2`, n.InstallationID, n.TenantID)
	detail, err = s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	retry := SkillCommand{Action: "retry", ID: attempt.ID, Revision: detail.Task.Revision, Run: "r", Node: "wrong", Note: "original snapshot"}
	if _, e := call("owner", retry); !errors.Is(e, ErrConflict) {
		t.Fatal("unknown node", e)
	}
	retry.Node = "east"
	exec(`UPDATE orca_pool_reports SET report=jsonb_set(report,'{Nodes,0,EffectiveCapacity}','1') WHERE installation_id=$1`, task.InstallationID)
	if _, e := call("owner", retry); !errors.Is(e, ErrConflict) {
		t.Fatal("adaptive capacity ignored", e)
	}
	exec(`UPDATE orca_pool_reports SET report=jsonb_set(report,'{Nodes,0,EffectiveCapacity}','2') WHERE installation_id=$1`, task.InstallationID)
	write("owner", retry)
	scope, _, err := s.OrcaScope(ctx, task.ID)
	must(err)
	needsOrca, err := s.RequiresOrcaAgentExecution(ctx, task.ID)
	must(err)
	if !needsOrca || scope.Node != "east" || scope.Run != "r" {
		t.Fatal("retry pin absent before claim", scope)
	}
	if _, e := call("owner", retry); !errors.Is(e, ErrConflict) {
		t.Fatal("duplicate retry", e)
	}
	req.TaskRevision = detail.Task.Revision + 1
	attempt, err = s.ClaimAgentTaskAttempt(ctx, "fixture", req, time.Minute)
	must(err)
	target, err = s.LoadAgentTaskAttemptTarget(ctx, attempt.ID, "fixture")
	must(err)
	if target.RequiredNode != "east" || target.RequiredRun != "r" || len(target.Skills) != 1 || target.Skills[0].Text != "first" {
		t.Fatal("retry drift")
	}
	list()
	if !json.Valid(manifest) {
		t.Fatal("missing manifest")
	}
}

func TestPolicySkillMirror(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OPEN_REVIEW_SKILL_MIRRORS", root)
	tenant := uuid.New()
	in := SkillCommand{API: "https://api.github.com", Repo: "atlas/mobile", Source: "offline-sync"}
	repo := filepath.Join(root, tenant.String(), skillMirrorKey(in.API, in.Repo))
	dir := filepath.Join(repo, ".agents", "skills", in.Source)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "references"), 0700))
	if commit := os.Getenv("OPENREVIEW_FIXTURE_COMMIT"); commit != "" {
		t.Run("read-only-bare-mirror", func(t *testing.T) {
			t.Setenv("OPEN_REVIEW_SKILL_MIRRORS", "/mirrors")
			frozen := in
			frozen.Commit = commit
			got, e := readSkillMirror(t.Context(), uuid.MustParse("00000000-0000-4000-8000-000000000001"), frozen)
			if e != nil || got.Files["SKILL.md"] != "pinned" {
				t.Fatal("read-only non-owner import", e)
			}
		})
	}
	git := func(args ...string) string {
		t.Helper()
		c := exec.CommandContext(t.Context(), "git", args...)
		c.Dir = repo
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL="}
		data, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v %s", args[0], err, data)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q")
	commit := func(body string) string {
		must(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0600))
		git("add", ".")
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
		return git("rev-parse", "HEAD")
	}
	must(os.WriteFile(filepath.Join(dir, "references", "check.md"), []byte("criteria"), 0600))
	must(os.WriteFile(filepath.Join(dir, "script.sh"), []byte("ignored"), 0700))
	must(os.Symlink("../SKILL.md", filepath.Join(dir, "references", "link.md")))
	in.Commit = commit("pinned")
	mirror := t.TempDir()
	var src MirrorSource
	src.APIBaseURL = in.API
	src.Provider = "github"
	src.Tenant = tenant
	src.Repository = in.Repo
	src.Local = repo
	must(SyncOrcaMirror(t.Context(), mirror, src, true, nil))
	if err := SyncOrcaMirror(t.Context(), mirror, src, false, nil); err == nil {
		t.Fatal("local path accepted for remote sync")
	}
	updated := in
	updated.Commit = commit("newer")
	must(SyncOrcaMirror(t.Context(), mirror, src, true, nil))
	t.Setenv("OPEN_REVIEW_SKILL_MIRRORS", mirror)
	newer, err := readSkillMirror(t.Context(), tenant, updated)
	if err != nil || newer.Files["SKILL.md"] != "newer" {
		t.Fatal("mirror did not advance", err)
	}
	got, err := readSkillMirror(t.Context(), tenant, in)
	must(err)
	if len(got.Files) != 2 || got.Files["SKILL.md"] != "pinned" || got.Files["references/check.md"] != "criteria" || len(got.Skipped) != 2 {
		t.Fatal(got)
	}
	if _, err = readSkillMirror(t.Context(), uuid.New(), in); err == nil {
		t.Fatal("cross-tenant read")
	}
	in.Commit = "HEAD"
	if _, err = readSkillMirror(t.Context(), tenant, in); err == nil {
		t.Fatal("mutable ref")
	}
}
