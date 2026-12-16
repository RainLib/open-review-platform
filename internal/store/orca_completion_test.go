package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestDisablePolicyRevokesQueuedAndRunning(t *testing.T) {
	for _, running := range []bool{false, true} {
		s, slug, task, plan, _, _, must := sessionFixture(t)
		ctx := t.Context()
		plan, err := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
		must(err)
		detail, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
		must(err)
		req := domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: detail.Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
		var a *domain.AgentTaskAttempt
		if running {
			a, err = s.ClaimAgentTaskAttempt(ctx, "audit", req, time.Minute)
			must(err)
			must(s.AttachAgentTaskAdapterJob(ctx, a.ID, "audit", "audit-job"))
		}
		curr, err := s.GetAgentTaskPolicy(ctx, "owner", slug, task.Provider, task.APIBaseURL, task.Repository)
		must(err)
		_, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: task.Provider, APIBaseURL: task.APIBaseURL, Repository: task.Repository, Mode: "disabled", Revision: curr.Revision})
		must(err)
		if running {
			if s.ClaimAgentTaskAdapterStart(ctx, a.ID, "audit-job") == nil {
				t.Fatal("disabled policy allowed start")
			}
		} else if _, e := s.ClaimAgentTaskAttempt(ctx, "audit", req, time.Minute); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatalf("disabled claim %v", e)
		}
		detail, err = s.GetAgentTask(ctx, "owner", slug, task.ID)
		must(err)
		if detail.Task.State != "cancelled" {
			t.Fatal(detail.Task.State)
		}
	}
}
func TestOrcaAccountBudgetAndBinding(t *testing.T) {
	s, slug, task, plan, _, _, must := sessionFixture(t)
	ctx := t.Context()
	plan, err := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(err)
	detail, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: detail.Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	b := OrcaBudget{Binding: "a", Account: "shared", Limit: 1, DailyTokens: 10, DailyMicros: 20, Tokens: 11, Micros: 3}
	if _, e := s.ClaimRoutedAttempt(ctx, "worker", req, time.Minute, &b); !errors.Is(e, ErrOrcaCapacity) {
		t.Fatal(e)
	}
	for range 2 {
		must(s.DeferOrca(ctx, req, "budget"))
	}
	var n int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM outbox_messages WHERE dedupe_key LIKE 'orca:%' AND aggregate_id=$1", task.ID).Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
	b.Tokens = 10
	a, e := s.ClaimRoutedAttempt(ctx, "worker", req, time.Minute, &b)
	must(e)
	if a.Attempt != 1 {
		t.Fatal(a.Attempt)
	}
	scope, pin, e := s.OrcaScope(ctx, task.ID)
	must(e)
	if scope.Repository != task.Repository || pin != "a" || scope.Installation != task.InstallationID {
		t.Fatal(scope, pin)
	}
}

func TestOrcaQuestionHumanQueue(t *testing.T) {
	s, slug, task, plan, _, exec, must := sessionFixture(t)
	ctx := t.Context()
	plan, err := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(err)
	view := func(actor string) domain.AgentTaskDetail {
		d, e := s.GetAgentTask(ctx, actor, slug, task.ID)
		must(e)
		return d
	}
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: view("owner").Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	a, err := s.ClaimAgentTaskAttempt(ctx, "test", req, time.Minute)
	must(err)
	rev := view("owner").Task.Revision
	exec(`INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_lab','task_lab',$2,'east')`, a.ID, "ctx_"+a.ID.String())
	q := uuid.New()
	exec(`INSERT INTO agent_orca_questions(id,attempt_id,task_revision,question,expires_at) VALUES($1,$2,$3,'private-question',now()+interval '60 seconds')`, q, a.ID, rev)
	queue := func(want string) {
		t.Helper()
		p, e := s.ListAgentTasksWaiting(ctx, "owner", slug, 1, uuid.Nil)
		must(e)
		if want == "" && len(p.Tasks) == 0 {
			return
		}
		if len(p.Tasks) != 1 || p.Tasks[0].Flow.Action != want || p.Tasks[0].Flow.Node != "east" || p.Tasks[0].Flow.Due == nil {
			t.Fatalf("wanted %s %+v", want, p.Tasks)
		}
		raw, e := json.Marshal(p)
		must(e)
		if strings.Contains(string(raw), "private-question") {
			t.Fatal("queue leaked question")
		}
	}
	queue("answer")
	r := view("reviewer")
	if len(r.Receipts) != 1 || r.Receipts[0].Kind != "dispatch" || r.Attempts[0].Question != nil {
		t.Fatal("reviewer saw private question")
	}
	in := domain.SessionAction{Action: "answer", RequestID: uuid.New(), QuestionID: q, Revision: rev, Text: "private-answer"}
	_, e := s.ManageAgentSession(ctx, "owner", slug, task.ID, in)
	must(e)
	queue("")
	owner := view("owner")
	raw, e := json.Marshal(owner)
	must(e)
	if len(owner.Receipts) != 3 || strings.Contains(string(raw), "private-answer") {
		t.Fatal("invalid receipt history")
	}
	exec(`UPDATE agent_orca_questions SET state='resumed',sent_at=now(),resumed_at=now() WHERE id=$1`, q)
	exec(`INSERT INTO agent_orca_questions(id,attempt_id,task_revision,question,expires_at) VALUES($1,$2,$3,'expired',now()-interval '1 second')`, uuid.New(), a.ID, rev)
	queue("expired")
}
