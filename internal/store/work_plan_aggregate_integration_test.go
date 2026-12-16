package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestParentIssueWorkPlanDispatchesRepositoriesIndependently(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const slug, api = "aggregate-fixture", "https://api.github.com"
	tenant, install, webhook, analysis := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Aggregate test')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true),($1,'planner','reviewer',true)`, tenant)
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state)
		VALUES($1,$2,'github',$3,'team/*',$4,'fixture','verified')`, install, tenant, install.String(), api)
	for i, name := range []string{"aggregate", "api", "web", "unregistered"} {
		exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,$2,$3)`, install, fmt.Sprint(i+101), "team/"+name)
	}
	exec(`INSERT INTO webhook_deliveries(id,provider,delivery_id,event_name,payload) VALUES($1,'github',$2,'issues','{}')`, webhook, webhook.String())
	exec(`INSERT INTO provider_issue_analysis_jobs(id,tenant_id,installation_id,last_delivery_id,provider,api_base_url,repository,issue_number,
		action,title,body,stable_marker,model_route,model_route_sha256,prompt_config,prompt_config_sha256)
		VALUES($1,$2,$3,$4,'github',$5,'team/aggregate',42,'opened','Align shared format','Use one consistent example format.',$6,'{}','','{}','')`, analysis, tenant, install, webhook, api, "fixture-"+analysis.String())
	route := func(name string) domain.WorkPlanRepoRoute {
		return domain.WorkPlanRepoRoute{InstallationID: install, Repository: "team/" + name}
	}
	registered := domain.WorkPlanAggregateGroup{Parent: route("aggregate"), Members: []domain.WorkPlanRepoRoute{route("api"), route("web")}}
	if _, err = s.SaveWorkPlanAggregateGroup(ctx, "planner", slug, registered); !errors.Is(err, ErrForbidden) {
		t.Fatalf("planner registered child repositories: %v", err)
	}
	if _, err = s.SaveWorkPlanAggregateGroup(ctx, "owner", slug, registered); err != nil {
		t.Fatal(err)
	}
	if g, err := s.GetWorkPlanAggregateGroup(ctx, "planner", slug, registered.Parent); err != nil || g.PlannerLabel != "openreview:plan" || len(g.Members) != 2 {
		t.Fatalf("planner couldn't fetch verified registered routes: %+v %v", g, err)
	}
	exec("UPDATE provider_issue_analysis_jobs SET labels=ARRAY['openreview:plan','openreview:implement'] WHERE id=$1", analysis)
	if _, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: api, Repository: "team/aggregate", Mode: "manual", DecisionBackend: "deterministic", AutoAdmissionEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.CreateAgentTaskFromProviderIssue(ctx, "owner", slug, analysis, 1); !errors.Is(e, ErrConflict) {
		t.Fatalf("retained parent admitted %v", e)
	}
	const criterion = "The repository example uses the agreed value"
	node := func(key string) domain.WorkPlanItemInput {
		return domain.WorkPlanItemInput{Key: key, InstallationID: install, Repository: "team/" + key,
			Title: "Align example in " + key, Description: "Update the README example and keep the behavior unchanged.",
			Scope: "Documentation only", AcceptanceCriteria: []string{criterion}}
	}
	for _, name := range []string{"api", "web"} {
		workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxTaskAttempts: 2, RequiredChecks: []string{"ci"}}
		_, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: api, Repository: "team/" + name, Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow})
		if err != nil {
			t.Fatal(err)
		}
	}
	input := domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Align shared example format", Requirement: "A shared README value for API and Web.", Concurrency: 2,
		OrcaRunID: "run_parent_fixture", ParentIssue: &domain.WorkPlanAggregateInput{AnalysisID: analysis, Revision: 1}, Items: []domain.WorkPlanItemInput{node("api"), node("web")}}
	wrong := input
	wrong.Items = []domain.WorkPlanItemInput{node("api"), node("unregistered")}
	if _, err = s.CreateWorkPlan(ctx, "planner", slug, wrong); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an unregistered repository entered a parent plan: %v", err)
	}
	draft, err := s.CreateWorkPlan(ctx, "planner", slug, input)
	if err != nil || draft.AggregateSource == nil || draft.AggregateSource.URL != "https://github.com/team/aggregate/issues/42" {
		t.Fatalf("frozen draft parent: %+v %v", draft.AggregateSource, err)
	}
	exec(`UPDATE provider_issue_analysis_jobs SET body='Edited request',revision=2 WHERE id=$1`, analysis)
	if _, err = s.ApproveWorkPlan(ctx, "owner", slug, draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approved a stale parent snapshot: %v", err)
	}
	input.ParentIssue.Revision = 2
	draft, err = s.EditWorkPlan(ctx, "planner", slug, draft.ID, domain.WorkPlanEdit{Revision: draft.Revision, Draft: input})
	if err != nil {
		t.Fatal(err)
	}
	live := false
	s.ConfigureParentReader(func(_ context.Context, j domain.ReviewJob, rev, label string) error {
		if !live || j.Repository != "team/aggregate" || j.ReviewNumber != 42 || label != "openreview:plan" || rev == "" {
			return ErrConflict
		}
		return nil
	})
	if _, e := s.ApproveWorkPlan(ctx, "owner", slug, draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA}); !errors.Is(e, ErrConflict) {
		t.Fatal("closed parent approved", e)
	}
	live = true
	approved, err := s.ApproveWorkPlan(ctx, "owner", slug, draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	live = false
	if err = s.DeliverWorkPlanItem(ctx, approved.Items[0].ID, 1, func(context.Context, domain.ExternalIssuePublication) (string, string, error) {
		t.Fatal("published after parent lost its label")
		return "", "", nil
	}); err != nil {
		t.Fatal(err)
	}
	live = true
	created := map[string]domain.ExternalIssuePublication{}
	for _, item := range approved.Items {
		err = s.DeliverWorkPlanItem(ctx, item.ID, 1, func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
			if !strings.Contains(p.Body, draft.AggregateSource.URL) || created[p.Repository].ID != uuid.Nil {
				t.Fatalf("wrong or duplicate child Issue: %+v", p)
			}
			created[p.Repository] = p
			return "19", "https://github.com/" + p.Repository + "/issues/19", nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	detail, err := s.GetWorkPlan(ctx, "owner", slug, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	const worker = "parent-plan-worker"
	var attempts []*domain.AgentTaskAttempt
	for i, item := range detail.Items {
		if item.AgentTaskID == nil {
			t.Fatal("publish did not admit child task")
		}
		task, err := s.GetAgentTask(ctx, "owner", slug, *item.AgentTaskID)
		if err != nil {
			t.Fatal(err)
		}
		issued := created[item.Node.Repository]
		snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat(fmt.Sprint(i+1), 40),
			Issue: &domain.AgentTaskIssueSnapshot{Title: issued.Title, Body: issued.Body, Revision: task.Task.OriginRevision}}
		sections, err := (agentplan.Planner{}).Generate(ctx, task.Task, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		snapshot.GeneratedPlan = &sections
		root, err := s.RecordAgentTaskSourceSnapshot(ctx, task.Task.ID, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		task, err = s.GetAgentTask(ctx, "owner", slug, root.ID)
		if err != nil || len(task.Plans) != 1 {
			t.Fatalf("child plan unavailable: %+v %v", task.Plans, err)
		}
		approved, err := s.ApproveAgentTaskPlan(ctx, "owner", slug, root.ID, task.Plans[0].ID, domain.AgentTaskPlanApprovalInput{Revision: task.Plans[0].Revision})
		if err != nil {
			t.Fatal(err)
		}
		req := domain.AgentTaskExecutionRequest{TaskID: root.ID, TaskRevision: root.Revision + 1, PlanID: approved.ID, PlanRevision: approved.Revision, PlanSHA256: approved.PlanSHA256}
		if i == 0 {
			// The broker recovery path must not keep the old whole-group gate
			// when the second repository has not approved any code plan yet.
			exec(`UPDATE agent_tasks SET execution_dispatch_after=now()-interval '1 second' WHERE id=$1`, root.ID)
			if err := s.ScheduleAgentCampaignExecutions(ctx); err != nil {
				t.Fatal(err)
			}
			var requeued bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM outbox_messages WHERE aggregate_id=$1 AND dedupe_key LIKE 'campaign-dispatch:%')`, root.ID).
				Scan(&requeued); err != nil || !requeued {
				t.Fatalf("ready child was not requeued independently: %t %v", requeued, err)
			}
		}
		attempt, err := s.ClaimAgentTaskAttempt(ctx, worker, req, time.Minute)
		if err != nil {
			t.Fatalf("child %s did not start independently: %v", item.Node.Key, err)
		}
		attempts = append(attempts, attempt)
	}
	var targets []domain.AgentTaskAttemptTarget
	var events []domain.AgentTaskAdapterEvent
	for i, attempt := range attempts {
		target, err := s.LoadAgentTaskAttemptTarget(ctx, attempt.ID, worker)
		if err != nil || target.WorkPlanParent == nil || target.WorkPlanParent.URL != draft.AggregateSource.URL ||
			target.WorkPlanOrca == nil || target.WorkPlanOrca.RunID != "run_parent_fixture" {
			t.Fatalf("parent Issue or Orca Run not retained: %+v %v", target, err)
		}
		job := "fixture-" + attempt.ID.String()
		if err = s.AttachAgentTaskAdapterJob(ctx, attempt.ID, worker, job); err != nil {
			t.Fatal(err)
		}
		if err = s.ClaimAgentTaskAdapterStart(ctx, attempt.ID, job); err != nil {
			t.Fatal(err)
		}
		head, patch := strings.Repeat(fmt.Sprint(i+3), 40), strings.Repeat(fmt.Sprint(i+5), 64)
		event := domain.AgentTaskAdapterEvent{AttemptID: attempt.ID, AdapterJobID: job, DeliveryID: job + ":checkpoint", Kind: "publication_checkpoint",
			BranchName: target.Task.ExecutionBranch, HeadSHA: head, PatchSHA256: patch, ChangedFileCount: 1, DiffBytes: 100,
			VerificationProfileSHA256: strings.Repeat("a", 64), VerificationOutputSHA256: strings.Repeat("b", 64), VerificationOutputBytes: 20,
			VerificationCriteria: []domain.AgentCriterionResult{{Criterion: criterion, Status: "passed", Evidence: "Fixture criterion"}}}
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
			t.Fatalf("independent checkpoint refused: %v", err)
		}
		targets, events = append(targets, target), append(events, event)
	}
	for i, event := range events {
		event.Kind, event.DeliveryID, event.Summary, event.PullRequestNumber = "completed", event.AdapterJobID+":done", "Delivered each repository", 7+i
		event.PullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", targets[i].Task.Repository, event.PullRequestNumber)
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	current, err := s.GetWorkPlan(ctx, "owner", slug, draft.ID)
	if err != nil || current.JointVerification != nil {
		t.Fatalf("independent plan unexpectedly requires joint verification: %+v %v", current.JointVerification, err)
	}
	writes := 0
	write := func(_ context.Context, status domain.WorkPlanAggregateStatus) error {
		writes++
		if status.Comment.ReviewNumber != 42 || len(status.Children) != 2 || !strings.Contains(status.Comment.Body, "team/api/pull/7") ||
			!strings.Contains(status.Comment.Body, "team/web/pull/8") ||
			strings.Contains(status.Comment.Body, "Closes #") {
			t.Fatalf("parent omitted/misrepresented deliveries: %+v", status)
		}
		return nil
	}
	for range 2 {
		if err = s.PublishWorkPlanAggregateStatus(ctx, draft.ID, write); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Fatalf("stable parent rollup replay wrote %d comments", writes)
	}

	// A historical shared plan is never reinterpreted as new independent work.
	exec(`UPDATE work_plans SET draft=(draft-'parent_issue'-'orca_run_id') || jsonb_build_object('aggregate',draft->'parent_issue') WHERE id=$1`, draft.ID)
	retired, err := s.GetWorkPlan(ctx, "owner", slug, draft.ID)
	if err != nil || !retired.RetiredSharedExecution || retired.CanRetry || len(retired.Items) != 2 {
		t.Fatalf("historical plan should retain receipts without permitting another dispatch: %+v %v", retired, err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if allowed, err := workPlanExecutionAllowedTx(ctx, tx, targets[0].Task); err != nil || allowed {
		t.Fatalf("historical shared execution still eligible: %t %v", allowed, err)
	}
	if allowed, err := workPlanStartAllowedTx(ctx, tx, targets[0].Task.ID, attempts[0].ID); err != nil || allowed {
		t.Fatalf("historical shared execution still startable: %t %v", allowed, err)
	}
}
