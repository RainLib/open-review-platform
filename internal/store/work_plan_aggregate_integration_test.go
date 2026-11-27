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

func TestAggregateWorkPlanFreezesParentAndRequiresOneJointProof(t *testing.T) {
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
	if g, err := s.GetWorkPlanAggregateGroup(ctx, "planner", slug, registered.Parent); err != nil || len(g.Members) != 2 {
		t.Fatalf("planner couldn't fetch verified registered routes: %+v %v", g, err)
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
		Aggregate: &domain.WorkPlanAggregateInput{AnalysisID: analysis, Revision: 1}, Items: []domain.WorkPlanItemInput{node("api"), node("web")}}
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
	input.Aggregate.Revision = 2
	draft, err = s.EditWorkPlan(ctx, "planner", slug, draft.ID, domain.WorkPlanEdit{Revision: draft.Revision, Draft: input})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := s.ApproveWorkPlan(ctx, "owner", slug, draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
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
	const worker = "aggregate-worker"
	var requests []domain.AgentTaskExecutionRequest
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
		requests = append(requests, req)
		if i == 0 {
			if _, err = s.ClaimAgentTaskAttempt(ctx, worker, req, time.Minute); !errors.Is(err, ErrNoQueuedAgentTask) {
				t.Fatalf("one repo started independently: %v", err)
			}
		}
	}
	var targets []domain.AgentTaskAttemptTarget
	var events []domain.AgentTaskAdapterEvent
	proof := domain.AgentAggregateProof{ProfileSHA: strings.Repeat("e", 64), OutputSHA: strings.Repeat("f", 64), OutputBytes: 22}
	for i, req := range requests {
		attempt, err := s.ClaimAgentTaskAttempt(ctx, worker, req, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		target, err := s.LoadAgentTaskAttemptTarget(ctx, attempt.ID, worker)
		if err != nil || target.Aggregate == nil || len(target.Aggregate.Members) != 2 || target.Aggregate.Role != detail.Items[i].Node.Key {
			t.Fatalf("incorrect aggregate handoff: %+v %v", target.Aggregate, err)
		}
		if i == 0 {
			proof.GroupSHA = target.Aggregate.GroupSHA()
		} else if proof.GroupSHA != target.Aggregate.GroupSHA() {
			t.Fatal("members did not receive one group")
		}
		job := "fixture-" + attempt.ID.String()
		if err = s.AttachAgentTaskAdapterJob(ctx, attempt.ID, worker, job); err != nil {
			t.Fatal(err)
		}
		if err = s.ClaimAgentTaskAdapterStart(ctx, attempt.ID, job); err != nil {
			t.Fatal(err)
		}
		head, patch := strings.Repeat(fmt.Sprint(i+3), 40), strings.Repeat(fmt.Sprint(i+5), 64)
		proof.Heads = append(proof.Heads, domain.AgentAggregateHead{Key: target.Aggregate.Role, AttemptID: attempt.ID, HeadSHA: head, PatchSHA: patch})
		event := domain.AgentTaskAdapterEvent{AttemptID: attempt.ID, AdapterJobID: job, DeliveryID: job + ":checkpoint", Kind: "publication_checkpoint",
			BranchName: target.Task.ExecutionBranch, HeadSHA: head, PatchSHA256: patch, ChangedFileCount: 1, DiffBytes: 100,
			VerificationProfileSHA256: strings.Repeat("a", 64), VerificationOutputSHA256: strings.Repeat("b", 64), VerificationOutputBytes: 20,
			VerificationCriteria: []domain.AgentCriterionResult{{Criterion: criterion, Status: "passed", Evidence: "Fixture criterion"}}}
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); !errors.Is(err, ErrInvalidAgentTask) {
			t.Fatalf("checkpoint didn't require the joint proof: %v", err)
		}
		targets, events = append(targets, target), append(events, event)
	}
	tampered := proof
	tampered.Heads = append([]domain.AgentAggregateHead(nil), proof.Heads...)
	tampered.Heads[0].HeadSHA = strings.Repeat("0", 40)
	bad := events[0]
	bad.AggregateProof = &tampered
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, bad, time.Minute); !errors.Is(err, ErrInvalidAgentTask) {
		t.Fatalf("another head used the group proof: %v", err)
	}
	for _, event := range events {
		event.AggregateProof = &proof
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	for i, event := range events {
		event.AggregateProof = nil
		event.Kind, event.DeliveryID, event.Summary, event.PullRequestNumber = "completed", event.AdapterJobID+":done", "Delivered each repository", 7+i
		event.PullRequestURL = fmt.Sprintf("https://github.com/%s/pull/%d", targets[i].Task.Repository, event.PullRequestNumber)
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	current, err := s.GetWorkPlan(ctx, "owner", slug, draft.ID)
	if err != nil || current.JointVerification == nil || current.JointVerification.SHA256() != proof.SHA256() {
		t.Fatalf("joint verification not retained: %+v %v", current.JointVerification, err)
	}
	writes := 0
	write := func(_ context.Context, status domain.WorkPlanAggregateStatus) error {
		writes++
		if status.Comment.ReviewNumber != 42 || len(status.Children) != 2 || !strings.Contains(status.Comment.Body, "team/api/pull/7") ||
			!strings.Contains(status.Comment.Body, "team/web/pull/8") || !strings.Contains(status.Comment.Body, proof.SHA256()) ||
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
}
