package store

import (
	"encoding/json"
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestPersonalLifecycle(t *testing.T) {
	for _, end := range []bool{true, false} {
		ctx := t.Context()
		s, slug, task, _, n, exec, must := sessionFixture(t)
		op := func(c OperationsCommand) error { _, e := s.OrcaOperations(ctx, "owner", slug, c); return e }
		_, e := s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "takeover", Revision: task.Revision, RequestID: uuid.New()})
		must(e)
		get := func() *domain.AgentTaskDetail {
			v, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
			must(e)
			return &v
		}
		v := get()
		exec("INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'replacement','reviewer')", task.TenantID)
		c := OperationsCommand{Action: "handoff_reassign", Task: task.ID, ID: v.HandoffRequest.ID, Revision: v.Task.Revision, Reason: "Reconcile old workspace", Phase: "reconciling", Subject: "reviewer"}
		must(op(c))
		if !errors.Is(op(c), ErrConflict) {
			t.Fatal("stale reassign")
		}
		exec("UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='reviewer'", task.TenantID)
		c.ID = get().HandoffRequest.ID
		c.Subject = "replacement"
		if end {
			c.Action = "handoff_end"
			must(op(c))
			continue
		}
		must(op(c))
		c.ID = get().HandoffRequest.ID
		_, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "confirm_takeover", Revision: c.Revision, RequestID: uuid.New(), HandoffID: c.ID, Text: "Rechecked worker, branch, and old workspace."})
		must(e)
		c.Phase = "ready"
		b := PersonalCommand{Action: "bind", Task: task.ID, Revision: c.Revision, Handoff: c.ID, Branch: "dev/fix", Head: strings.Repeat("a", 40), Workspace: strings.Repeat("b", 64)}
		personal := func() string {
			raw, e := s.PersonalOrca(ctx, "replacement", slug, b)
			must(e)
			data, _ := json.Marshal(raw)
			return string(data)
		}
		personal()
		b.Action = "report"
		b.Head = strings.Repeat("c", 40)
		personal()
		latest := func() uuid.UUID {
			var id uuid.UUID
			must(s.pool.QueryRow(ctx, "SELECT id FROM orca_personal_receipts WHERE handoff_id=$1 ORDER BY created_at DESC LIMIT 1", c.ID).Scan(&id))
			return id
		}
		c.Receipt = latest()
		c.Action = "handoff_return"
		must(op(c))
		b.Head = strings.Repeat("d", 40)
		personal()
		if !errors.Is(op(c), ErrConflict) {
			t.Fatal("stale decision")
		}
		c.Receipt = latest()
		c.Action = "handoff_accept"
		c.Run = uuid.New()
		c.Number = 3
		del, job, req := uuid.New(), uuid.New(), uuid.New()
		exec("INSERT INTO webhook_deliveries(id,provider,delivery_id,event_name,payload) VALUES($1,'github',$2,'pull_request','{}')", del, del.String())
		exec(`INSERT INTO review_jobs(id,tenant_id,installation_id,delivery_id,provider,api_base_url,repository,clone_url,review_number,base_ref,base_sha,head_ref,head_sha,state) VALUES($1,$2,$3,$4,'github','https://api.github.com','team/repo','https://github.com/team/repo.git',3,'main',$5,'dev/fix',$6,'succeeded')`, job, n.TenantID, n.InstallationID, del, task.SourceBaseSHA, b.Head)
		exec(`INSERT INTO review_requests(id,tenant_id,installation_id,provider,api_base_url,repository,review_number) VALUES($1,$2,$3,'github','https://api.github.com','team/repo',3)`, req, n.TenantID, n.InstallationID)
		exec(`INSERT INTO review_runs(id,request_id,legacy_job_id,revision,state,trigger_kind,review_mode,head_sha,base_sha,finished_at) VALUES($1,$2,$3,1,'completed','pull_request','standard',$4,$5,now())`, c.Run, req, job, b.Head, task.SourceBaseSHA)
		exec("UPDATE review_requests SET current_run_id=$2 WHERE id=$1", req, c.Run)
		exec(`INSERT INTO review_merge_gate_decisions(run_id,enabled,threshold,conclusion,blocking_findings,finding_count,configuration_content_sha256,origin_scope_kind,origin_revision,evaluation_version) VALUES($1,true,'high','success',0,0,repeat('e',64),'tenant',1,'fixture')`, c.Run)
		exec("UPDATE orca_personal_receipts SET mirror_state='matched',mirror_checked_at=now()-interval '30 days' WHERE id=$1", c.Receipt)
		b.Action = "list"
		if !strings.Contains(personal(), "stale") || !errors.Is(op(c), ErrConflict) {
			t.Fatal("old mirror accepted")
		}
		exec("UPDATE orca_personal_receipts SET mirror_checked_at=now() WHERE id=$1", c.Receipt)
		if !errors.Is(op(c), ErrConflict) {
			t.Fatal("missing CI accepted")
		}
		exec(`INSERT INTO review_provider_check_observations(run_id,head_sha,state,observed_at,checks) VALUES($1,$2,'observed',now(),'[{"origin":"independent","kind":"check_run","state":"success","review_number":3,"name":"unit"}]') ON CONFLICT(run_id) DO UPDATE SET state='observed',observed_at=now(),checks=excluded.checks`, c.Run, b.Head)
		must(op(OperationsCommand{Action: "handoffs"}))
		c.Number = 4
		if !errors.Is(op(c), ErrConflict) {
			t.Fatal("wrong PR accepted")
		}
		c.Number = 3
		must(op(c))
		b.Task = uuid.Nil
		if strings.Contains(personal(), task.ID.String()) {
			t.Fatal("accepted task still active")
		}
		b.Task = task.ID
		if !strings.Contains(personal(), c.Run.String()) {
			t.Fatal("history missing")
		}
	}
}

func TestProposalControl(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	host := ProposalHost{ID: uuid.New(), Installation: n.InstallationID, Provider: "github", API: "https://api.github.com", Repo: "team/repo", Run: "run_example", Capacity: 2}
	must(s.RegisterProposals(ctx, host))
	must(s.ProposalHeartbeat(ctx, host.ID, false))
	op := func(c OperationsCommand) string {
		raw, e := s.OrcaOperations(ctx, "owner", slug, c)
		must(e)
		data, _ := json.Marshal(raw)
		return string(data)
	}
	op(OperationsCommand{Action: "quota", Turns: 1, Reason: "shared"})
	_, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(e)
	v, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	a, e := s.ClaimAgentTaskAttempt(ctx, "worker", domain.AgentTaskExecutionRequest{TaskID: task.ID, PlanID: plan.ID, TaskRevision: v.Task.Revision, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}, time.Minute)
	must(e)
	exec(`INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_example','task_example','ctx_valid','node')`, a.ID)
	cmd := OperationsCommand{Action: "proposal_instance", ID: host.ID, Revision: 1, Paused: true, Limit: 1, Reason: "test pause"}
	op(cmd)
	if !errors.Is(s.ClaimProposal(ctx, host.ID, a.ID, "ctx_valid"), ErrConflict) {
		t.Fatal("paused pool")
	}
	cmd.Paused = false
	cmd.Revision++
	op(cmd)
	if !errors.Is(s.ClaimProposal(ctx, host.ID, a.ID, "ctx_wrong"), ErrConflict) {
		t.Fatal("wrong dispatch")
	}
	must(s.ClaimProposal(ctx, host.ID, a.ID, "ctx_valid"))
	must(s.RecordProposalUsage(ctx, host.ID, a.ID, "fixture-model", 321))
	if !errors.Is(s.RecordProposalUsage(ctx, host.ID, a.ID, "duplicate", 999), ErrConflict) {
		t.Fatal("double metering")
	}
	if !strings.Contains(op(OperationsCommand{Action: "delivery"}), "fixture-model") {
		t.Fatal("missing model")
	}
	must(s.BindProposal(ctx, host.ID, a.ID, "thread_x", ""))
	must(s.BindProposal(ctx, host.ID, a.ID, "thread_x", "turn_x"))
	other, p := sessionTask(t, s, slug, 35)
	_, e = s.ManageAgentSession(ctx, "owner", slug, other.ID, domain.SessionAction{Action: "analysis", PlanID: p.ID, RequestID: uuid.New()})
	must(e)
	if _, e = s.ClaimAnalysis(ctx, n); !errors.Is(e, ErrNoQueuedAgentTask) {
		t.Fatal("shared quota", e)
	}
	if !strings.Contains(op(OperationsCommand{Action: "threads"}), "turn_x") {
		t.Fatal("tracking")
	}
	must(s.FinishProposal(ctx, host.ID, a.ID, true))
	j, e := s.ClaimAnalysis(ctx, n)
	must(e)
	must(s.FinishAnalysis(ctx, n, j, "failed", ""))
	if !strings.Contains(op(OperationsCommand{Action: "events", Task: task.ID}), "proposal") {
		t.Fatal("event")
	}
	must(s.ProposalHeartbeat(ctx, host.ID, true))
	host.ID = uuid.New()
	must(s.RegisterProposals(ctx, host))
}

func TestPersonalFocusBeforePagination(t *testing.T) {
	s, slug, task, _, _, exec, must := sessionFixture(t)
	for i := 0; i < 50; i++ {
		sessionTask(t, s, slug, 100+i)
	}
	exec("UPDATE agent_tasks SET state='received' WHERE tenant_id=$1", task.TenantID)
	exec("UPDATE agent_tasks SET updated_at=now()-interval '1 day' WHERE id=$1", task.ID)
	list := func(cmd PersonalCommand) []domain.AgentTask {
		cmd.Action = "list"
		raw, err := s.PersonalOrca(t.Context(), "reviewer", slug, cmd)
		must(err)
		var result struct{ Tasks []domain.AgentTask }
		must(json.Unmarshal(raw.(json.RawMessage), &result))
		return result.Tasks
	}
	page := list(PersonalCommand{})
	if len(page) != 50 {
		t.Fatal(len(page))
	}
	for _, row := range page {
		if row.ID == task.ID {
			t.Fatal("fixture task must be beyond first page")
		}
	}
	for _, keys := range [][]string{
		{deviceDigest("github.com/team/repo"), deviceDigest("review/" + task.ID.String())},
		{deviceDigest("github.com/team/repo"), deviceDigest("feature"), deviceDigest("18")},
	} {
		page = list(PersonalCommand{Focus: keys})
		if len(page) != 50 || page[0].ID != task.ID {
			t.Fatal("focus after pagination")
		}
	}
	page = list(PersonalCommand{Search: task.ID.String()})
	if len(page) != 1 || page[0].ID != task.ID {
		t.Fatal("search after pagination")
	}
}
