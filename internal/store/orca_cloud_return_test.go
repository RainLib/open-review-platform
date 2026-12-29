package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestCloudReturnLifecycle(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, _, exec, must := sessionFixture(t)
	exec("UPDATE agent_task_policies SET orca_required=true WHERE tenant_id=$1", task.TenantID)
	get := func() domain.AgentTaskDetail { d, e := s.GetAgentTask(ctx, "owner", slug, task.ID); must(e); return d }
	session := func(actor, action string, rev int, hand uuid.UUID) uuid.UUID {
		id := uuid.New()
		_, e := s.ManageAgentSession(ctx, actor, slug, task.ID, domain.SessionAction{Action: action, Revision: rev, RequestID: id, HandoffID: hand, Text: "Original cloud worker stopped; checked branch."})
		must(e)
		return id
	}
	take := func() {
		rev := get().Task.Revision
		h := session("reviewer", "request_takeover", rev, uuid.Nil)
		session("owner", "approve_takeover", rev, h)
		session("owner", "confirm_takeover", get().Task.Revision, h)
	}
	take()
	d := get()
	b := PersonalCommand{Task: task.ID, Revision: d.Task.Revision, Handoff: d.HandoffRequest.ID, Workspace: strings.Repeat("f", 64), Head: task.SourceBaseSHA, Branch: "dev/return", Action: "bind"}
	send := func(want error) {
		t.Helper()
		_, e := s.PersonalOrca(ctx, "reviewer", slug, b)
		if !errors.Is(e, want) {
			t.Fatalf("%s got %v want %v", b.Action, e, want)
		}
	}
	send(nil)
	b.Action = "report"
	b.Head = strings.Repeat("c", 40)
	send(nil)
	var receipt uuid.UUID
	must(s.pool.QueryRow(ctx, "SELECT id FROM orca_personal_receipts WHERE handoff_id=$1 AND action='report'", b.Handoff).Scan(&receipt))
	op := OperationsCommand{Action: "handoff_cloud", ID: b.Handoff, Task: task.ID, Receipt: receipt, Revision: b.Revision, Phase: "ready", Fingerprint: b.Head, Reason: "Personal editing stopped. Reviewed the pinned commit."}
	approve := func(want error) {
		t.Helper()
		_, e := s.OrcaOperations(ctx, "owner", slug, op)
		if !errors.Is(e, want) {
			t.Fatalf("handback %v want %v", e, want)
		}
	}
	b.Action = "handback"
	b.Snapshot = &worktreesync.Snapshot{Base: task.SourceBaseSHA, Head: b.Head, Committed: []worktreesync.File{{Path: "retry.go", Data: []byte("package retry\n")}}}
	send(ErrConflict)
	exec("UPDATE orca_personal_receipts SET mirror_state='matched',mirror_checked_at=now(),mirror_manifest=$2 WHERE id=$1", receipt, b.Snapshot.CommittedDigest())
	approve(ErrConflict)
	b.Snapshot.Committed[0].Path = "other.go"
	send(ErrConflict)
	b.Snapshot.Committed[0].Path = "retry.go"
	s.ConfigureHandbackLimits(func(ctx context.Context, scope domain.OrcaRouteScope) (worktreesync.Limits, error) {
		if scope.Repository != task.Repository || scope.Tenant != task.TenantID || scope.Installation != task.InstallationID {
			t.Fatal("incorrect policy route")
		}
		return worktreesync.Limits{Verified: true, Files: 100, Bytes: 2048, Allowed: []string{"docs/**"}}, nil
	})
	send(ErrExecutionScope)
	s.ConfigureHandbackLimits(nil)
	send(nil)
	manifest := OperationsCommand{Action: "manifest", Task: task.ID, Receipt: receipt}
	if _, e := s.OrcaOperations(ctx, "reviewer", slug, manifest); !errors.Is(e, ErrForbidden) {
		t.Fatal("reviewer read private manifest", e)
	}
	wrong := manifest
	wrong.Task = uuid.New()
	if _, e := s.OrcaOperations(ctx, "owner", slug, wrong); !errors.Is(e, ErrNotFound) {
		t.Fatal("wrong task", e)
	}
	other := uuid.New()
	exec("INSERT INTO tenants(id,slug,name) VALUES($1,'other-tenant','Other')", other)
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true)", other)
	if _, e := s.OrcaOperations(ctx, "owner", "other-tenant", manifest); !errors.Is(e, ErrNotFound) {
		t.Fatal("cross tenant", e)
	}
	view, e := s.OrcaOperations(ctx, "owner", slug, manifest)
	must(e)
	page := view.(manifestPage)
	raw, _ := json.Marshal(page)
	if page.Total != 1 || page.Entries[0].Path != "retry.go" || page.Digest != b.Snapshot.Digest() || strings.Contains(string(raw), "package retry") || strings.Contains(string(raw), `"data"`) {
		t.Fatal("incorrect manifest", string(raw))
	}
	manifest.Offset = 50
	tail, e := s.OrcaOperations(ctx, "owner", slug, manifest)
	must(e)
	if len(tail.(manifestPage).Entries) != 0 {
		t.Fatal("pagination")
	}
	b.Snapshot.Pending = []worktreesync.File{{Path: "tmp.go", Data: []byte("package tmp")}}
	send(ErrConflict)
	b.Snapshot.Pending = nil
	send(nil)
	exec("UPDATE orca_personal_receipts SET mirror_checked_at=now()-interval '12 minutes' WHERE id=$1", receipt)
	approve(ErrConflict)
	exec("UPDATE orca_personal_receipts SET mirror_checked_at=now() WHERE id=$1", receipt)
	approve(nil)
	approve(ErrConflict)
	b.Action = "report"
	b.Snapshot = nil
	send(ErrConflict)
	d = get()
	if d.Task.State != "awaiting_approval" || len(d.Plans) != 2 || d.Handoff != nil || d.Task.ID != task.ID {
		t.Fatal("not replanned", d.Task.State, len(d.Plans))
	}
	next := d.Plans[0]
	events := map[string]string{}
	for _, r := range d.Receipts {
		events[r.Kind] = r.ID
	}
	if events["handback"] != receipt.String() || events["handoff_cloud"] != next.ID.String() {
		t.Fatal("missing handback evidence", events)
	}
	if next.Sections.Scope != plan.Sections.Scope || !strings.Contains(next.Sections.PersonalCheckpoint, b.Head) || next.ID == plan.ID || next.State != "awaiting_approval" || next.Revision != plan.Revision+1 || !strings.Contains(next.Summary, b.Head) || next.PlanSHA256 == plan.PlanSHA256 {
		t.Fatal("missing new evidence")
	}
	if _, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision}); !errors.Is(e, ErrConflict) {
		t.Fatal("stale approval", e)
	}
	if _, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, next.ID, domain.AgentTaskPlanApprovalInput{Revision: next.Revision}); !errors.Is(e, ErrForbidden) {
		t.Fatal("self approval", e)
	}
	edited := next.Sections
	edited.PersonalCheckpoint = "forged"
	if _, e := s.CreateAgentTaskPlan(ctx, "owner", slug, task.ID, domain.AgentTaskPlanInput{Sections: &edited}); !errors.Is(e, ErrInvalidAgentTaskPlan) {
		t.Fatal("accepted forged checkpoint", e)
	}
	edited.PersonalCheckpoint = ""
	edited.Scope = strings.Repeat("x", 4000)
	replacement, e := s.CreateAgentTaskPlan(ctx, "owner", slug, task.ID, domain.AgentTaskPlanInput{Sections: &edited})
	must(e)
	if replacement.Sections.PersonalCheckpoint != next.Sections.PersonalCheckpoint {
		t.Fatal("lost checkpoint on plan revision")
	}
	next = replacement
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'independent','admin',true)", task.TenantID)
	_, e = s.ApproveAgentTaskPlan(ctx, "independent", slug, task.ID, next.ID, domain.AgentTaskPlanApprovalInput{Revision: next.Revision})
	must(e)
	exec("UPDATE agent_task_policies SET orca_required=false WHERE tenant_id=$1", task.TenantID)
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, PlanID: next.ID, TaskRevision: get().Task.Revision, PlanRevision: next.Revision, PlanSHA256: next.PlanSHA256}
	if _, e = s.ClaimAgentTaskAttempt(ctx, "fallback", req, time.Minute); !errors.Is(e, ErrOrcaCapacity) {
		t.Fatal("direct execution", e)
	}
	newAttempt, e := s.ClaimRoutedAttempt(ctx, "routed", req, time.Minute, &OrcaBudget{Binding: "orca", Account: "fixture", Limit: 1, DailyTokens: 10, DailyMicros: 20, Tokens: 1, Micros: 2})
	must(e)
	target, e := s.LoadAgentTaskAttemptTarget(ctx, newAttempt.ID, "routed")
	must(e)
	if target.Snapshot == nil || !strings.Contains(next.Summary, target.Snapshot.Marker()) {
		t.Fatal("unbound worktree")
	}
	take()
	if get().HandoffRequest.State != "ready" {
		t.Fatal("second handoff failed")
	}
}

func TestCheckpointPreviewBudget(t *testing.T) {
	sections := domain.AgentTaskPlanSections{SourceRequirements: strings.Repeat("a", 15000), RepositoryEvidence: strings.Repeat("b", 10400), Objective: strings.Repeat("c", 3500), Scope: strings.Repeat("d", 3500), Verification: strings.Repeat("e", 3500), Risks: strings.Repeat("f", 3500), Unknowns: strings.Repeat("g", 3500)}
	for i := 0; i < 20; i++ {
		sections.AcceptanceCriteria = append(sections.AcceptanceCriteria, strings.Repeat(string(rune(65+i)), 880))
	}
	snap := worktreesync.Snapshot{Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
	for i := 0; i < 331; i++ {
		snap.Committed = append(snap.Committed, worktreesync.File{Path: fmt.Sprintf("src/数据目录/%03d.sql", i), Change: "add", Data: []byte("select 1;")})
	}
	input, e := checkpointPlan(sections, uuid.New(), "dev/fix", snap)
	if e != nil || !input.Valid() || !strings.Contains(input.Sections.PersonalCheckpoint, snap.Marker()) || !strings.Contains(input.Sections.PersonalCheckpoint, "331") || !strings.Contains(input.Sections.PersonalCheckpoint, "omitted") {
		t.Fatal("invalid preview", e)
	}
	sections.RepositoryEvidence += strings.Repeat("x", 63990-len(sections.Summary()))
	if _, e = checkpointPlan(sections, uuid.New(), "dev/fix", snap); !errors.Is(e, ErrCheckpointBudget) {
		t.Fatal("no space", e)
	}
}
