package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestWorkPlanTriageReturnRetryAndAdmission(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := s.pool.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	tenant, install := uuid.New(), uuid.New()
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,'triage-test','Triage')`, tenant)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true),($1,'reviewer','reviewer',true)`, tenant)
	foreign := uuid.New()
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,'triage-other','Other')`, foreign)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'outsider','owner',true)`, foreign)
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github','fixture','team/repo','https://api.github.com','fixture','verified')`, install, tenant)
	exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,'repo','team/repo')`, install)
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 1, MaxTaskAttempts: 2, RequiredChecks: []string{"CI"}}
	node := domain.WorkPlanItemInput{Key: "item", Handling: "triage", AssigneeID: "123", InstallationID: install, Repository: "team/repo", Title: "Deliver item", Description: "Complete deliverable", Scope: "Implementation and tests", AcceptanceCriteria: []string{"Evidence is reviewed"}}
	draft, err := s.CreateWorkPlan(ctx, "owner", "triage-test", domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Triage", Requirement: "Complete item", Concurrency: 1, Items: []domain.WorkPlanItemInput{node}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.ApproveWorkPlan(ctx, "owner", "triage-test", draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	id := plan.Items[0].ID
	writer := func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
		if p.RequiredAssigneeID != 123 {
			t.Fatal("missing frozen assignee")
		}
		return "11", "https://github.com/team/repo/issues/11", nil
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 1, writer); err != nil {
		t.Fatal(err)
	}
	unconfigured := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 0, PlanSHA: plan.PlanSHA, Handling: "automation"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, unconfigured); !errors.Is(err, ErrAgentTaskDisabled) {
		t.Fatalf("automation must require a coding policy after publication: %v", err)
	}
	if _, err = s.SaveAgentTaskPolicy(ctx, "owner", "triage-test", domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow, MaxFeedbackCycles: 1}); err != nil {
		t.Fatal(err)
	}
	if err = s.scheduleWorkPlanAdmissions(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages WHERE aggregate_id=$1 AND dedupe_key LIKE 'work-plan-admit:%'`, id).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("undecided scheduled admission: %d %v", queued, err)
	}
	in := workPlanDelivery{ID: id, PlanID: plan.ID, Node: node, Number: 11, Provider: domain.ProviderGitHub, APIBase: "https://api.github.com"}.input()
	if _, err = s.createAgentTask(ctx, "owner", "triage-test", in, &agentIssueSelection{workPlanItemID: id, workPlanGeneration: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("undecided admitted: %v", err)
	}
	if _, err = s.CreateAgentTask(ctx, "owner", "triage-test", in); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate issue bypassed triage: %v", err)
	}
	decision := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 0, PlanSHA: plan.PlanSHA, Handling: "returned", Reason: "Clarify scope"}
	staleSHA := decision
	staleSHA.RequestID = uuid.New()
	staleSHA.PlanSHA = strings.Repeat("0", 64)
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, staleSHA); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale approval: %v", err)
	}
	if err = s.DecideWorkPlanItem(ctx, "outsider", "triage-other", plan.ID, id, decision); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign tenant: %v", err)
	}
	if err = s.DecideWorkPlanItem(ctx, "reviewer", "triage-test", plan.ID, id, decision); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reviewer: %v", err)
	}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, decision); err != nil {
		t.Fatal(err)
	}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, decision); err != nil {
		t.Fatalf("idempotent: %v", err)
	}
	stale := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 0, PlanSHA: plan.PlanSHA, Handling: "automation"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 1, writer); err != nil {
		t.Fatal(err)
	}
	if err = s.scheduleWorkPlanAdmissions(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages WHERE aggregate_id=$1 AND dedupe_key LIKE 'work-plan-admit:%'`, id).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("returned scheduled admission: %d %v", queued, err)
	}
	human := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 1, PlanSHA: plan.PlanSHA, Handling: "human"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, human); err != nil {
		t.Fatal(err)
	}
	unconfirmed := func(_ context.Context, _ domain.ExternalIssuePublication) (string, string, error) {
		return "11", "https://github.com/team/repo/issues/11", domain.ErrWorkPlanAssigneeUnconfirmed
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 3, unconfirmed); err != nil {
		t.Fatal(err)
	}
	pending, err := s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil || pending.Items[0].ErrorCode != "provider_assignee_unconfirmed" || pending.Items[0].AgentTaskID != nil {
		t.Fatalf("unconfirmed human: %+v %v", pending.Items[0], err)
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 3, writer); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[0].AgentTaskID != nil || got.Items[0].ErrorCode != "" || got.Items[0].DecisionHandling != "human" || got.PlanSHA != draft.PlanSHA {
		t.Fatalf("human state: %+v", got.Items[0])
	}
	if _, err = s.createAgentTask(ctx, "owner", "triage-test", in, &agentIssueSelection{workPlanItemID: id, workPlanGeneration: 3}); !errors.Is(err, ErrConflict) {
		t.Fatalf("human admitted: %v", err)
	}
	bot := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 2, PlanSHA: plan.PlanSHA, Handling: "automation"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, bot); err != nil {
		t.Fatal(err)
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 4, writer); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil || got.Items[0].AgentTaskID == nil {
		t.Fatalf("automation admission: %+v %v", got.Items[0], err)
	}
	bot.RequestID = uuid.New()
	bot.Revision = 3
	bot.Handling = "returned"
	bot.Reason = "late"
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, bot); !errors.Is(err, ErrConflict) {
		t.Fatalf("admitted reroute: %v", err)
	}
	node.AssigneeID = ""
	draft, err = s.CreateWorkPlan(ctx, "owner", "triage-test", domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Unassigned", Requirement: "Clarify assignment", Concurrency: 1, Items: []domain.WorkPlanItemInput{node}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err = s.ApproveWorkPlan(ctx, "owner", "triage-test", draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	id = plan.Items[0].ID
	noAssignee := func(_ context.Context, _ domain.ExternalIssuePublication) (string, string, error) {
		return "12", "https://github.com/team/repo/issues/12", nil
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 1, noAssignee); err != nil {
		t.Fatal(err)
	}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, domain.WorkPlanDecision{RequestID: uuid.New(), PlanSHA: plan.PlanSHA, Handling: "human"}); err != nil {
		t.Fatal(err)
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 2, noAssignee); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil || got.Items[0].ErrorCode != "provider_assignee_unconfirmed" || got.Items[0].AgentTaskID != nil {
		t.Fatalf("unassigned human: %+v %v", got.Items[0], err)
	}
	first := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 1, PlanSHA: plan.PlanSHA, Handling: "human", AssigneeID: "123"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, first); err != nil {
		t.Fatal(err)
	}
	changed := first
	changed.AssigneeID = "456"
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("request id reused for another employee: %v", err)
	}
	changed.RequestID = uuid.New()
	changed.Revision = 2
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, changed); err != nil {
		t.Fatal(err)
	}
	writes := 0
	assign := func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
		writes++
		if !p.AssignExistingWorkPlanIssue || p.RequiredAssigneeID != 456 || p.ExternalID != "12" {
			t.Fatalf("unexpected frozen decision: %+v", p)
		}
		return "12", "https://github.com/team/repo/issues/12", nil
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 3, assign); err != nil || writes != 0 {
		t.Fatalf("stale assignment ran: %v %d", err, writes)
	}
	if err = s.DeliverWorkPlanItem(ctx, id, 4, assign); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil || got.PlanSHA != draft.PlanSHA || got.Items[0].Node.AssigneeID != "" || got.Items[0].DecisionAssigneeID != "456" || got.Items[0].ConfirmedAssigneeID != "456" || got.Items[0].AgentTaskID != nil {
		t.Fatalf("selected confirmation: %+v %v", got.Items[0], err)
	}
	returned := domain.WorkPlanDecision{RequestID: uuid.New(), Revision: 3, PlanSHA: plan.PlanSHA, Handling: "returned", Reason: "Need clarity"}
	if err = s.DecideWorkPlanItem(ctx, "owner", "triage-test", plan.ID, id, returned); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetWorkPlan(ctx, "owner", "triage-test", plan.ID)
	if err != nil || got.Items[0].ConfirmedAssigneeID != "" {
		t.Fatalf("returned confirmation: %+v %v", got.Items[0], err)
	}
	var history int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM work_plan_item_decisions WHERE item_id=$1 AND assignee_id IN ('123','456')`, id).Scan(&history); err != nil || history != 2 {
		t.Fatalf("decision audit history: %d %v", history, err)
	}
}
