package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestWorkPlanCoordinatesNativeIssuesAndExactHeadAcceptance(t *testing.T) {
	t.Run("existing adapter", func(t *testing.T) { testWorkPlanCoordinatesNativeIssues(t, "") })
	t.Run("Orca governed Run", func(t *testing.T) { testWorkPlanCoordinatesNativeIssues(t, "run_work_plan_fixture") })
}

func testWorkPlanCoordinatesNativeIssues(t *testing.T, orcaRun string) {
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
	const slug = "work-plan-fixture"
	tenant, foreignTenant := uuid.New(), uuid.New()
	exec(`INSERT INTO tenants (id,slug,name) VALUES($1,$3,'Work plan test'),($2,'another-workspace','Other workspace')`, tenant, foreignTenant, slug)
	exec(`INSERT INTO memberships (tenant_id,subject,role,active) VALUES($1,'operator','owner',true),($1,'planner','reviewer',true),($2,'other','owner',true)`, tenant, foreignTenant)

	configure := func(tenantID uuid.UUID, provider domain.Provider, base, repo string) uuid.UUID {
		t.Helper()
		install := uuid.New()
		exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state)
			VALUES($1,$2,$3,$4,$5,$6,'fixture','verified')`, install, tenantID, provider, install.String(), repo, base)
		exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,'repo',$2)`, install, repo)
		if tenantID == tenant {
			workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 1, MaxTaskAttempts: 2, RequiredChecks: []string{"CI / tests"}}
			_, err := s.SaveAgentTaskPolicy(ctx, "operator", slug, domain.AgentTaskPolicyInput{Provider: provider, APIBaseURL: base, Repository: repo, Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow, MaxFeedbackCycles: 1})
			if err != nil {
				t.Fatal(err)
			}
		}
		return install
	}
	const githubBase, gitlabBase = "https://api.github.com", "https://gitlab.example/api/v4"
	left := configure(tenant, domain.ProviderGitHub, githubBase, "team/contracts")
	right := configure(tenant, domain.ProviderGitHub, githubBase, "team/client")
	third := configure(tenant, domain.ProviderGitLab, gitlabBase, "group/documentation")
	foreign := configure(foreignTenant, domain.ProviderGitHub, githubBase, "other/private")
	node := func(key, repo string, install uuid.UUID, deps ...string) domain.WorkPlanItemInput {
		return domain.WorkPlanItemInput{Key: key, InstallationID: install, Repository: repo, Title: "Document the clear response in " + key,
			Description: "Add an example response and a regression fixture.", Scope: "Documentation and tests only", DependsOn: deps, ContextPaths: []string{"docs/contract.md"},
			AcceptanceCriteria: []string{"Document the bounded response and validate its fixture"}}
	}
	input := domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Document API response", Requirement: "Agree on a response and document how the client consumes it.", Concurrency: 1, OrcaRunID: orcaRun,
		Items: []domain.WorkPlanItemInput{node("contract", "team/contracts", left), node("consumer", "team/client", right, "contract"), node("docs", "group/documentation", third)}}
	input.Items[2].AssigneeID = "7002"
	exec("UPDATE agent_task_policies SET planner_domain='separate' WHERE tenant_id=$1 AND repository='team/client'", tenant)
	if _, e := s.CreateWorkPlan(ctx, "planner", slug, input); !errors.Is(e, ErrConflict) {
		t.Fatal("mixed planner domains", e)
	}
	exec("UPDATE agent_task_policies SET planner_domain='' WHERE tenant_id=$1", tenant)
	other := input
	other.Items = []domain.WorkPlanItemInput{node("private", "other/private", foreign)}
	if _, err = s.CreateWorkPlan(ctx, "planner", slug, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant repo accepted: %v", err)
	}

	draft, err := s.CreateWorkPlan(ctx, "planner", slug, input)
	if err != nil || draft.State != "draft" || draft.CanApprove || !draft.CanEdit || len(draft.Items) != 3 {
		t.Fatalf("draft: %+v %v", draft, err)
	}
	countOutbox := func(topic string, aggregateID uuid.UUID) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages WHERE topic=$1 AND ($2::uuid='00000000-0000-0000-0000-000000000000' OR aggregate_id=$2)`, topic, aggregateID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if countOutbox(domain.WorkPlanIssueTopic, uuid.Nil) != 0 {
		t.Fatal("a draft attempted provider work")
	}
	again, err := s.CreateWorkPlan(ctx, "planner", slug, input)
	if err != nil || again.ID != draft.ID {
		t.Fatalf("create replay: %+v %v", again, err)
	}
	if _, err = s.GetWorkPlan(ctx, "other", "another-workspace", draft.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant plan visible: %v", err)
	}
	initial := domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA}
	if _, err = s.ApproveWorkPlan(ctx, "planner", slug, draft.ID, initial); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized approval: %v", err)
	}
	input.Requirement += " Keep existing consumers compatible."
	draft, err = s.EditWorkPlan(ctx, "planner", slug, draft.ID, domain.WorkPlanEdit{Revision: draft.Revision, Draft: input})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ApproveWorkPlan(ctx, "operator", slug, draft.ID, initial); !errors.Is(err, ErrConflict) || countOutbox(domain.WorkPlanIssueTopic, uuid.Nil) != 0 {
		t.Fatalf("stale approval changed state: %v", err)
	}
	approval := domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA}
	exec(`UPDATE provider_repository_inventory SET external_id='replacement' WHERE installation_id=$1`, right)
	if _, err = s.ApproveWorkPlan(ctx, "operator", slug, draft.ID, approval); !errors.Is(err, ErrConflict) || countOutbox(domain.WorkPlanIssueTopic, uuid.Nil) != 0 {
		t.Fatalf("repository ID changed without renewed approval: %v", err)
	}
	exec(`UPDATE provider_repository_inventory SET external_id='repo' WHERE installation_id=$1`, right)
	approved, err := s.ApproveWorkPlan(ctx, "operator", slug, draft.ID, approval)
	if err != nil || approved.State != "approved" || approved.CanEdit {
		t.Fatalf("approval: %+v %v", approved, err)
	}
	if _, err = s.EditWorkPlan(ctx, "operator", slug, draft.ID, domain.WorkPlanEdit{Revision: approved.Revision, Draft: input}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approved scope editable: %v", err)
	}
	if _, err = s.ApproveWorkPlan(ctx, "operator", slug, draft.ID, approval); err != nil || countOutbox(domain.WorkPlanIssueTopic, uuid.Nil) != 3 {
		t.Fatalf("approved replay produced duplicate publication instructions: %v", err)
	}

	exec("UPDATE outbox_messages SET available_at=now()-interval '10 minutes' WHERE topic=$1", domain.WorkPlanIssueTopic)
	var stalled, aged int
	if err := s.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM orca_open_alerts WHERE tenant_id=$1 AND kind='delivery_stalled'),(SELECT count(*) FROM outbox_messages WHERE topic=$2 AND published_at IS NULL AND available_at<now()-interval '2 minutes')", tenant, domain.WorkPlanIssueTopic).Scan(&stalled, &aged); err != nil {
		t.Fatal(err)
	}
	if aged != 3 || stalled != 3 {
		t.Fatal(aged, stalled)
	}

	exec("UPDATE outbox_messages SET published_at=now()-interval '9 minutes' WHERE topic=$1", domain.WorkPlanIssueTopic)
	var after, pendingItems int
	if err := s.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM orca_open_alerts WHERE tenant_id=$1 AND kind='delivery_stalled'), (SELECT count(*) FROM work_plan_items WHERE plan_id=$2 AND admitted_at IS NULL)", tenant, draft.ID).Scan(&after, &pendingItems); err != nil {
		t.Fatal(err)
	}
	if after != 3 || pendingItems != 3 {
		t.Fatal("unconsumed publications", after, pendingItems)
	}
	t.Logf("Before publish alerts=%d; 9 min after simulated publish without consuming: alerts=%d pendingItems=%d", stalled, after, pendingItems)
	exec("UPDATE outbox_messages SET published_at=NULL WHERE topic=$1", domain.WorkPlanIssueTopic)
	native := make(map[string]domain.ExternalIssuePublication)
	write := func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
		current, exists := native[p.Repository]
		if !exists {
			native[p.Repository] = p
		} else if current.Marker != p.Marker || current.Body != p.Body {
			t.Fatalf("a retry changed approved request: %+v", p)
		}
		if !exists && p.Repository == "team/contracts" {
			return "", "", errors.New("simulated provider response lost after opening Issue")
		}
		if p.Repository == "group/documentation" {
			if p.RequiredAssigneeID != 7002 {
				t.Fatal("provider writer lost the approved assignee")
			}
			if !exists {
				return "41", "https://gitlab.example/group/documentation/-/issues/41", domain.ErrWorkPlanAssigneeUnconfirmed
			}
			if p.ExternalID != "41" || p.ExternalURL != "https://gitlab.example/group/documentation/-/issues/41" {
				t.Fatalf("assignment retry did not use the existing receipt: %+v", p)
			}
			return "41", "https://gitlab.example/group/documentation/-/issues/41", nil
		}
		return "41", "https://github.com/" + p.Repository + "/issues/41", nil
	}
	contract, consumer, docs := approved.Items[0], approved.Items[1], approved.Items[2]
	read := func() domain.WorkPlanDetail {
		t.Helper()
		d, err := s.GetWorkPlan(ctx, "operator", slug, approved.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if err = s.DeliverWorkPlanItem(ctx, contract.ID, 1, write); err == nil || read().Items[0].IssueState != "failed" {
		t.Fatalf("lost response not visible/recoverable: %v", err)
	}
	if err = s.RetryWorkPlanItem(ctx, "operator", slug, approved.ID, contract.ID); err != nil {
		t.Fatal(err)
	}
	neverWrite := func(context.Context, domain.ExternalIssuePublication) (string, string, error) {
		t.Fatal("published Issue or stale generation reached the provider writer")
		return "", "", nil
	}
	if err = s.DeliverWorkPlanItem(ctx, contract.ID, 1, neverWrite); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id         uuid.UUID
		generation int
	}{{contract.ID, 2}, {consumer.ID, 1}, {docs.ID, 1}} {
		if err = s.DeliverWorkPlanItem(ctx, item.id, item.generation, write); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.DeliverWorkPlanItem(ctx, contract.ID, 2, neverWrite); err != nil {
		t.Fatal(err)
	}
	pending := read().Items[2]
	if pending.IssueNumber != 41 || pending.IssueURL == "" || pending.ErrorCode != "provider_assignee_unconfirmed" || pending.AgentTaskID != nil {
		t.Fatalf("an unassigned Issue must keep its link and hold admission: %+v", pending)
	}
	pendingInput := workPlanDelivery{ID: docs.ID, PlanID: approved.ID, Node: docs.Node, Number: 41, Provider: domain.ProviderGitLab, APIBase: gitlabBase}.input()
	if _, err := s.createAgentTask(ctx, "operator", slug, pendingInput, &agentIssueSelection{workPlanItemID: docs.ID, workPlanGeneration: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("an unconfirmed assignment reached admission: %v", err)
	}
	if err := s.RetryWorkPlanItem(ctx, "operator", slug, approved.ID, docs.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeliverWorkPlanItem(ctx, docs.ID, 2, write); err != nil {
		t.Fatal(err)
	}
	state := read()
	if len(native) != 3 || state.Items[0].AgentTaskID == nil || state.Items[2].AgentTaskID == nil || state.Items[1].AgentTaskID != nil ||
		state.Items[1].IssueState != "published" || !slices.Equal(state.Items[1].BlockedBy, []string{"contract"}) {
		t.Fatalf("only upstream and independent nodes should be admitted: %+v", state.Items)
	}
	var absent, linked int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FILTER(WHERE plan_id IS NULL),count(*) FILTER(WHERE plan_id=$2) FROM orca_operations_events WHERE task_id=$1", *state.Items[0].AgentTaskID, approved.ID).Scan(&absent, &linked); err != nil {
		t.Fatal(err)
	}
	if absent != 0 || linked < 2 {
		t.Fatal(absent, linked)
	}
	in := workPlanDelivery{ID: consumer.ID, PlanID: approved.ID, Number: 41, Node: consumer.Node, Provider: domain.ProviderGitHub, APIBase: githubBase}.input()
	if _, err = s.CreateAgentTask(ctx, "planner", slug, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual API bypassed the dependency gate: %v", err)
	}
	if err = s.ScheduleAgentCampaignExecutions(ctx); err != nil || countOutbox(domain.WorkPlanIssueTopic, consumer.ID) != 1 {
		t.Fatalf("unaccepted dependency queued admission: %v", err)
	}

	const runner = "fixture-agent-runner"
	prepare := func(item domain.WorkPlanItem) (domain.AgentTask, domain.AgentTaskExecutionRequest) {
		t.Helper()
		d, err := s.GetAgentTask(ctx, "operator", slug, *item.AgentTaskID)
		if err != nil {
			t.Fatal(err)
		}
		captured := native[item.Node.Repository]
		snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
			Issue: &domain.AgentTaskIssueSnapshot{Title: captured.Title, Body: captured.Body, Revision: d.Task.OriginRevision}}
		sections, err := (agentplan.Planner{}).Generate(ctx, d.Task, snapshot)
		if err != nil || !slices.Equal(sections.AcceptanceCriteria, item.Node.AcceptanceCriteria) {
			t.Fatalf("frozen plan criteria: %+v %v", sections, err)
		}
		snapshot.GeneratedPlan = &sections
		_, err = s.RecordAgentTaskSourceSnapshot(ctx, d.Task.ID, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		d, err = s.GetAgentTask(ctx, "operator", slug, d.Task.ID)
		if err != nil || len(d.Plans) != 1 {
			t.Fatalf("code plan not generated: %+v %v", d, err)
		}
		plan := d.Plans[0]
		plan, err = s.ApproveAgentTaskPlan(ctx, "operator", slug, d.Task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
		if err != nil {
			t.Fatal(err)
		}
		useOrca, err := s.RequiresOrcaAgentExecution(ctx, d.Task.ID)
		if err != nil || useOrca != (orcaRun != "") {
			t.Fatalf("incorrect readiness route for %s: %t %v", item.Provider, useOrca, err)
		}
		binding, err := s.loadWorkPlanOrcaBinding(ctx, d.Task)
		if err != nil || (binding != nil) != useOrca {
			t.Fatalf("incorrect Work Plan binding for %s: %+v %v", item.Provider, binding, err)
		}
		if useOrca && (binding.RunID != orcaRun || binding.PlanID != draft.ID || binding.ItemID != item.ID || binding.PlanSHA != draft.PlanSHA || binding.IssueURL != item.IssueURL || !slices.Equal(binding.ContextPaths, item.Node.ContextPaths)) {
			t.Fatalf("Orca approval or provider receipt was not preserved: %+v for %+v", binding, item)
		}
		return d.Task, domain.AgentTaskExecutionRequest{TaskID: d.Task.ID, TaskRevision: d.Task.Revision + 1, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	}
	root, request := prepare(state.Items[0])
	_, independent := prepare(state.Items[2])
	graph, err := s.OrcaOperations(ctx, "operator", slug, OperationsCommand{Action: "plans", Plan: approved.ID})
	if err != nil || !strings.Contains(string(graph.(json.RawMessage)), "contract") {
		t.Fatal("DAG", err)
	}
	ctl := OperationsCommand{Action: "control", ID: approved.ID, Paused: true, Limit: 1, Reason: "pause for dependency inspection"}
	if _, err = s.OrcaOperations(ctx, "operator", slug, ctl); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimAgentTaskAttempt(ctx, runner, request, time.Minute); !errors.Is(err, ErrNoQueuedAgentTask) {
		t.Fatal("paused plan started", err)
	}
	ctl.Paused = false
	if _, err = s.OrcaOperations(ctx, "operator", slug, ctl); !errors.Is(err, ErrConflict) {
		t.Fatal("stale control", err)
	}
	ctl.Revision++
	if _, err = s.OrcaOperations(ctx, "operator", slug, ctl); err != nil {
		t.Fatal(err)
	}
	attempt, err := s.ClaimAgentTaskAttempt(ctx, runner, request, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimAgentTaskAttempt(ctx, runner, independent, time.Minute); !errors.Is(err, ErrNoQueuedAgentTask) {
		t.Fatalf("parallel limit not enforced: %v", err)
	}
	job := "work-plan-fixture-" + attempt.ID.String()
	if err = s.AttachAgentTaskAdapterJob(ctx, attempt.ID, runner, job); err != nil {
		t.Fatal(err)
	}
	if err = s.ClaimAgentTaskAdapterStart(ctx, attempt.ID, job); err != nil {
		t.Fatal(err)
	}
	head, ticket := strings.Repeat("b", 40), 42
	draftURL := "https://github.com/team/contracts/pull/" + strconv.Itoa(ticket)
	event := domain.AgentTaskAdapterEvent{AttemptID: attempt.ID, AdapterJobID: job, DeliveryID: "delivered-" + attempt.ID.String(), Kind: "completed", Summary: "Fixture", BranchName: root.ExecutionBranch, HeadSHA: head,
		PullRequestNumber: ticket, PullRequestURL: draftURL, PatchSHA256: strings.Repeat("c", 64), ChangedFileCount: 1, DiffBytes: 123,
		VerificationProfileSHA256: strings.Repeat("d", 64), VerificationOutputSHA256: strings.Repeat("e", 64), VerificationOutputBytes: 42,
		VerificationCriteria: []domain.AgentCriterionResult{{Criterion: contract.Node.AcceptanceCriteria[0], Status: "passed", Evidence: "Example regression fixture passed"}}}
	checkpoint := event
	checkpoint.Kind, checkpoint.Summary, checkpoint.DeliveryID, checkpoint.PullRequestURL, checkpoint.PullRequestNumber = "publication_checkpoint", "", "checkpoint-"+attempt.ID.String(), "", 0
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, checkpoint, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
		t.Fatal(err)
	}
	target, err := s.ClaimAgentWorkflow(ctx, "fixture-monitor")
	if err != nil || target.Task.ID != root.ID {
		t.Fatalf("claim root workflow: %v", err)
	}
	review := domain.InboundEvent{Provider: root.Provider, APIBaseURL: root.APIBaseURL, InstallationExternalID: left.String(), Repository: root.Repository, ReviewNumber: ticket, CloneURL: "https://github.com/team/contracts.git", HeadRef: root.ExecutionBranch, HeadSHA: head, BaseRef: "main", BaseSHA: root.SourceBaseSHA, DeliveryID: "fixture-rereview-" + root.ID.String(), EventName: "agent_delivery", Payload: json.RawMessage(`{}`), ReceivedAt: time.Now(), TriggerKind: "manual", ActorKind: "system", ActorSubject: "operator", IsDraft: true}
	if err = s.EnsureAgentRereview(ctx, *target, review); err != nil {
		t.Fatal(err)
	}
	var runID uuid.UUID
	if err = s.pool.QueryRow(ctx, `SELECT r.id FROM review_runs r JOIN review_jobs j ON j.id=r.legacy_job_id WHERE j.installation_id=$1 AND j.head_sha=$2`, left, head).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE review_runs SET state='completed',finished_at=now() WHERE id=$1`, runID)
	exec(`UPDATE review_jobs SET state='succeeded' WHERE id=(SELECT legacy_job_id FROM review_runs WHERE id=$1)`, runID)
	exec(`INSERT INTO review_merge_gate_decisions(run_id,enabled,threshold,conclusion,blocking_findings,finding_count,configuration_content_sha256,origin_scope_kind,origin_revision,evaluation_version)
		VALUES($1,true,'high','success',0,0,$2,'default',0,'fixture')`, runID, strings.Repeat("f", 64))
	exec(`INSERT INTO review_provider_check_observations(run_id,head_sha,state,checks,observed_at) VALUES($1,$2,'observed',$3,now())`, runID, head, []domain.ProviderCheck{
		{Kind: "check_run", Name: "CI / tests", State: "success", Origin: "independent", ReviewNumber: ticket},
	})
	if err = s.FinishAgentWorkflowObservation(ctx, "fixture-monitor", *target, head, "open"); err != nil {
		t.Fatal(err)
	}
	if read().Items[1].DependenciesReady {
		t.Fatal("Draft, review and CI alone must not release a dependent node")
	}
	rootDetail, err := s.GetAgentTask(ctx, "operator", slug, root.ID)
	if err != nil || rootDetail.Acceptance == nil || !rootDetail.Acceptance.CanDecide {
		t.Fatalf("root acceptance unavailable: %+v %v", rootDetail.Acceptance, err)
	}
	decision := domain.AgentTaskAcceptanceInput{Revision: rootDetail.Acceptance.Revision, HeadSHA: head, Decision: "accepted", Evidence: []string{"Confirmed the example at the exact revision"}, Reason: "Verified the contract description and fixture"}
	if _, err = s.DecideAgentTaskAcceptance(ctx, "operator", slug, root.ID, decision); err != nil {
		t.Fatal(err)
	}
	if err = s.ScheduleAgentCampaignExecutions(ctx); err != nil || countOutbox(domain.WorkPlanIssueTopic, consumer.ID) != 2 {
		t.Fatalf("accepted dependency did not drive scheduler: %v", err)
	}
	if err = s.DeliverWorkPlanItem(ctx, consumer.ID, 1, neverWrite); err != nil {
		t.Fatal(err)
	}
	item := read().Items[1]
	if !item.DependenciesReady || item.AgentTaskID == nil {
		t.Fatalf("dependent work not released: %+v", item)
	}
	_, downstream := prepare(item)
	second, err := s.ClaimAgentTaskAttempt(ctx, runner, downstream, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	handoff, err := s.LoadAgentTaskAttemptTarget(ctx, second.ID, runner)
	want := []domain.WorkPlanPrerequisite{{ItemKey: "contract", Provider: domain.ProviderGitHub, Repository: "team/contracts", HeadSHA: head, RequestURL: draftURL}}
	if err != nil || !slices.Equal(handoff.WorkPlanPrerequisites, want) {
		t.Fatalf("exact-head dependency handoff = %+v, want %+v, err %v", handoff.WorkPlanPrerequisites, want, err)
	}
	if (handoff.WorkPlanOrca != nil) != (orcaRun != "") || handoff.WorkPlanOrca != nil && handoff.WorkPlanOrca.RunID != orcaRun {
		t.Fatalf("approved Orca route missing from the attempt envelope: %+v", handoff.WorkPlanOrca)
	}
	startJob := fmt.Sprintf("fixture-%s", second.ID)
	if err = s.AttachAgentTaskAdapterJob(ctx, second.ID, runner, startJob); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE agent_task_acceptances SET provider_head_sha=$2 WHERE task_id=$1`, root.ID, strings.Repeat("0", 40))
	if err = s.ClaimAgentTaskAdapterStart(ctx, second.ID, startJob); !errors.Is(err, ErrAgentTaskClaimLost) || read().Items[1].DependenciesReady {
		t.Fatalf("a stale upstream head could start coding: %v", err)
	}
	exec(`UPDATE agent_task_acceptances SET provider_head_sha=head_sha,provider_observed_at=now()-interval '11 minutes' WHERE task_id=$1`, root.ID)
	if err = s.ClaimAgentTaskAdapterStart(ctx, second.ID, startJob); !errors.Is(err, ErrAgentTaskClaimLost) {
		t.Fatalf("expired upstream evidence could start coding: %v", err)
	}
	exec(`UPDATE agent_task_acceptances SET provider_observed_at=now() WHERE task_id=$1`, root.ID)
	if err = s.ClaimAgentTaskAdapterStart(ctx, second.ID, startJob); err != nil {
		t.Fatalf("identical, freshly verified head did not open the start gate: %v", err)
	}
	pulse := domain.AgentTaskAdapterEvent{AttemptID: second.ID, AdapterJobID: startJob, DeliveryID: "upstream-current", Kind: "heartbeat"}
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, pulse, time.Minute); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE agent_task_acceptances SET provider_head_sha=$2 WHERE task_id=$1`, root.ID, strings.Repeat("0", 40))
	for _, key := range []string{"upstream-current", "pre-push"} {
		pulse.DeliveryID = key
		if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, pulse, time.Minute); !errors.Is(err, ErrAgentTaskClaimLost) {
			t.Fatal("changed upstream still permitted downstream lease", err)
		}
	}
}

func TestWorkPlanHumanRoutingPersistsAndReplayCannotAdmit(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	tenant, install := uuid.New(), uuid.New()
	exec(`INSERT INTO tenants (id,slug,name) VALUES($1,'human-route','Human route')`, tenant)
	exec(`INSERT INTO memberships (tenant_id,subject,role,active) VALUES($1,'operator','owner',true)`, tenant)
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github','fixture','team/repo','https://api.github.com','fixture','verified')`, install, tenant)
	exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,'repo','team/repo')`, install)
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 1, MaxTaskAttempts: 2, RequiredChecks: []string{"CI"}}
	_, err = s.SaveAgentTaskPolicy(ctx, "operator", "human-route", domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow, MaxFeedbackCycles: 1})
	if err != nil {
		t.Fatal(err)
	}
	node := func(key string) domain.WorkPlanItemInput {
		return domain.WorkPlanItemInput{Key: key, InstallationID: install, Repository: "team/repo", Title: "Deliver " + key, Description: "Complete the deliverable", Scope: "Implementation and tests", AcceptanceCriteria: []string{"Evidence is reviewed"}}
	}
	human, downstream := node("human"), node("downstream")
	human.Handling, human.AssigneeID = "human", "123"
	human.ReleaseStage = "built"
	downstream.Handling = "automation"
	downstream.DependsOn = []string{"human"}
	draft, err := s.CreateWorkPlan(ctx, "operator", "human-route", domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Route work", Requirement: "Complete both items", Concurrency: 1, Items: []domain.WorkPlanItemInput{human, downstream}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.ApproveWorkPlan(ctx, "operator", "human-route", draft.ID, domain.WorkPlanApproval{Revision: draft.Revision, PlanSHA: draft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	writer := func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
		writes++
		if p.IssueID == plan.Items[0].ID && p.RequiredAssigneeID != 123 {
			t.Fatal("assignee lost")
		}
		if p.IssueID == plan.Items[0].ID {
			return "11", "https://github.com/team/repo/issues/11", nil
		}
		return "12", "https://github.com/team/repo/issues/12", nil
	}
	for _, i := range plan.Items {
		if err := s.DeliverWorkPlanItem(ctx, i.ID, 1, writer); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeliverWorkPlanItem(ctx, plan.Items[0].ID, 1, writer); err != nil {
		t.Fatal(err)
	}
	if err := s.scheduleWorkPlanAdmissions(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanSHA != draft.PlanSHA || got.Items[0].Node.Handling != "human" || got.Items[0].AgentTaskID != nil || got.Items[0].IssueNumber != 11 || got.Items[1].AgentTaskID != nil || got.Items[1].DependenciesReady || !slices.Equal(got.Items[1].BlockedBy, []string{"human"}) {
		t.Fatalf("unexpected persisted routing: %+v", got.Items)
	}
	if writes != 3 {
		t.Fatalf("expected issue publication and assignee readback, got %d", writes)
	}
	in := workPlanDelivery{ID: got.Items[0].ID, PlanID: got.ID, Node: got.Items[0].Node, Number: 11, Provider: domain.ProviderGitHub, APIBase: "https://api.github.com"}.input()
	if _, err := s.createAgentTask(ctx, "operator", "human-route", in, &agentIssueSelection{workPlanItemID: got.Items[0].ID, workPlanGeneration: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("human route admitted: %v", err)
	}
	if _, err := s.CreateAgentTask(ctx, "operator", "human-route", in); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual admission bypass: %v", err)
	}
	var queued int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages WHERE topic=$1 AND aggregate_id=$2 AND dedupe_key LIKE 'work-plan-admit:%'`, domain.WorkPlanIssueTopic, got.Items[0].ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("human replay scheduled: %d %v", queued, err)
	}

	review := domain.InboundEvent{Provider: "github", APIBaseURL: "https://api.github.com", InstallationExternalID: "fixture", Repository: "team/repo", ReviewNumber: 72, CloneURL: "https://github.com/team/repo.git", HeadRef: "employee/change", HeadSHA: strings.Repeat("b", 40), BaseRef: "main", BaseSHA: strings.Repeat("a", 40), DeliveryID: uuid.NewString(), EventName: "agent_delivery", Payload: json.RawMessage(`{}`), ReceivedAt: time.Now(), TriggerKind: "manual", ActorKind: "system", ActorSubject: "operator", IsDraft: true}
	enabled := true
	recovery := OperationsCommand{Action: "review_recovery", Notify: &enabled, Reason: "operator opt in"}
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", recovery); err != nil {
		t.Fatal(err)
	}
	watch := OperationsCommand{Action: "watch_review", ID: install, Subject: "team/repo", Number: review.ReviewNumber, Fingerprint: review.HeadSHA, Reason: "check incoming PR"}
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", watch); err != nil {
		t.Fatal(err)
	}
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", watch); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate watch")
	}
	exec("UPDATE orca_review_watches SET created_at=now()-interval '3 minutes'")
	var count int
	if err = s.pool.QueryRow(ctx, "SELECT count(*) FROM orca_open_alerts WHERE kind='review_not_received' AND tenant_id=$1", tenant).Scan(&count); err != nil || count != 1 {
		t.Fatalf("missing alert %d %v", count, err)
	}
	// Exercise the real reminder/claim path with a private DB and no sender.
	dest, err := s.CreateNotificationDestination(ctx, "operator", "human-route", domain.NotificationDestinationInput{Name: "local", Provider: "webhook", SecretRef: "env:LOCAL_ONLY", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateNotificationRoute(ctx, "operator", "human-route", domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: "team/repo", BranchGlob: "*", MinSeverity: "low", EventTypes: []string{"agent.task.assigned", "agent.task.reminder", "agent.task.escalated"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	assertCount := func(q string, want int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, q, tenant).Scan(&count); err != nil || count != want {
			t.Fatalf("count=%d want=%d %v %s", count, want, err, q)
		}
	}
	tick := func() {
		t.Helper()
		if err := s.tickResponses(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	const notifications = "SELECT count(*) FROM orca_response_delivery WHERE tenant_id=$1"
	assertCount(notifications, 0)
	exec("UPDATE agent_task_policies SET incident_notifications=true WHERE tenant_id=$1", tenant)
	tick()
	tick()
	assertCount(notifications, 1)
	var watchID uuid.UUID
	var fingerprint string
	if err = s.pool.QueryRow(ctx, "SELECT object_id,fingerprint FROM orca_review_incidents WHERE tenant_id=$1", tenant).Scan(&watchID, &fingerprint); err != nil {
		t.Fatal(err)
	}
	message, claimed, err := s.claimResponse(ctx)
	if err != nil || !claimed || message.Event.Duty == nil || message.Event.Duty.Number != 72 || message.Event.Duty.Action != "review_not_received" || !strings.HasSuffix(message.Event.Duty.URL, "section=delivery&incident="+watchID.String()) {
		t.Fatal("review incident delivery", message.Event.Duty, err)
	}
	for _, minutes := range []int{16, 31} {
		exec("UPDATE orca_review_watches SET created_at=now()-$1*interval '1 minute'", minutes)
		tick()
	}
	assertCount(notifications, 3)
	assertCount(notifications+" AND kind='escalated'", 1)
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", OperationsCommand{Action: "ack", Fingerprint: fingerprint, Reason: "checked webhook"}); err != nil {
		t.Fatal(err)
	}
	assertCount("SELECT count(*) FROM orca_response_targets WHERE tenant_id=$1", 0)
	for range 2 {
		cancelled, ok, e := s.claimResponse(ctx)
		if e != nil || !ok || cancelled.Event.Duty != nil {
			t.Fatalf("acknowledged alert still deliverable %v", e)
		}
	}
	exec("UPDATE orca_review_watches SET created_at=now()-interval '25 hours'")
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", watch); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE orca_review_watches SET created_at=now()-interval '3 minutes'")
	tick()
	assertCount(notifications, 4)
	assertCount("SELECT count(*) FROM orca_response_targets WHERE tenant_id=$1", 1)
	focused, err := s.OrcaOperations(ctx, "operator", "human-route", OperationsCommand{Action: "delivery", ID: watchID})
	if err != nil || !strings.Contains(string(focused.(json.RawMessage)), `"watches": []`) {
		t.Fatalf("old watch resolved to new window: %v", err)
	}
	job, _, err := s.Enqueue(ctx, review)
	if err != nil {
		t.Fatal(err)
	}
	runID := uuid.New()
	if err = s.pool.QueryRow(ctx, "SELECT id FROM review_runs WHERE legacy_job_id=$1", job.ID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE outbox_messages SET published_at=now()-interval '5 minutes' WHERE aggregate_id=$1 AND topic='review.run.acknowledged'`, runID)
	if err = s.pool.QueryRow(ctx, "SELECT count(*) FROM orca_unreceived WHERE tenant_id=$1", tenant).Scan(&count); err != nil || count != 0 {
		t.Fatal("watch still open")
	}
	assertCount("SELECT count(*) FROM orca_response_targets WHERE tenant_id=$1", 0)
	exec("UPDATE review_runs SET created_at=now()-interval '8 minutes' WHERE id=$1", runID)
	assertCount("SELECT count(*) FROM orca_response_targets WHERE tenant_id=$1 AND action='consumer_missing' AND branch='main'", 1)
	exec("UPDATE orca_review_recovery SET since_at=now()-interval '9 minutes' WHERE tenant_id=$1", tenant)
	exec("UPDATE outbox_messages SET published_at=now()-interval '6 minutes' WHERE aggregate_id=$1", runID)
	if err = s.recoverMissedReviews(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.pool.QueryRow(ctx, "SELECT count(*) FROM audit_events WHERE target=$1 AND action='orca_operations.auto_replay'", runID.String()).Scan(&count); err != nil || count != 1 {
		t.Fatalf("recovery %d %v", count, err)
	}
	exec("UPDATE outbox_messages SET published_at=now()-interval '6 minutes' WHERE aggregate_id=$1", runID)
	if err = s.recoverMissedReviews(ctx); err != nil {
		t.Fatal(err)
	}
	replay := OperationsCommand{Action: "replay_review", ID: runID, Fingerprint: review.HeadSHA, Revision: 1, Reason: "lost relay"}
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", replay); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if _, err = s.OrcaOperations(ctx, "operator", "human-route", replay); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate replay: %v", err)
	}
	receipt := domain.HumanReceipt{RequestID: uuid.New(), PlanSHA: plan.PlanSHA, Number: 72, HeadSHA: review.HeadSHA, Evidence: []string{"Checked exported headers in the approved fixture"}}
	submit := func() error {
		return s.RecordHumanDelivery(ctx, "operator", "human-route", plan.ID, got.Items[0].ID, receipt)
	}
	if !errors.Is(submit(), ErrConflict) {
		t.Fatal("accepted unreviewed delivery")
	}
	exec(`UPDATE review_runs SET state='completed',finished_at=now() WHERE legacy_job_id=$1`, job.ID)
	exec(`UPDATE review_jobs SET state='succeeded' WHERE id=$1`, job.ID)
	exec(`INSERT INTO review_merge_gate_decisions(run_id,enabled,threshold,conclusion,blocking_findings,finding_count,configuration_content_sha256,origin_scope_kind,origin_revision,evaluation_version) SELECT id,true,'high','success',0,0,$2,'default',0,'fixture' FROM review_runs WHERE legacy_job_id=$1`, job.ID, strings.Repeat("f", 64))
	if err = submit(); err != nil {
		t.Fatal(err)
	}
	if err = submit(); err != nil {
		t.Fatal("receipt replay", err)
	}
	current, err := s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || current.Items[0].HumanDelivery == nil || !current.Items[0].HumanDelivery.Current || current.Items[0].HumanDelivery.URL != "https://github.com/team/repo/pull/72" || current.Items[1].DependenciesReady {
		t.Fatal("human evidence not scoped", err)
	}
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'gatekeeper','admin',true)`, tenant)
	check := func(actor string, cmd OperationsCommand, want error) {
		t.Helper()
		if _, err := s.OrcaOperations(ctx, actor, "human-route", cmd); !errors.Is(err, want) {
			t.Fatalf("%s %v want %v", cmd.Action, err, want)
		}
	}
	cmd := OperationsCommand{Action: "release_dependency", ID: got.Items[0].ID, Receipt: receipt.RequestID, Fingerprint: review.HeadSHA, Reason: "verified exact head"}
	check("gatekeeper", cmd, ErrConflict)
	exec(`INSERT INTO review_provider_check_observations(run_id,head_sha,state,observed_at,checks)
 SELECT id,head_sha,'observed',now(),'[{"kind":"check_run","state":"success","name":"CI","origin":"independent","review_number":72}]' FROM review_runs WHERE legacy_job_id=$1
 ON CONFLICT (run_id) DO UPDATE SET state='observed',checks=excluded.checks,observed_at=now()`, job.ID)
	check("operator", cmd, ErrConflict)
	check("gatekeeper", cmd, nil)
	check("gatekeeper", cmd, ErrConflict)
	check("gatekeeper", OperationsCommand{Action: "delivery"}, nil)
	current, err = s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || current.Items[1].DependenciesReady {
		t.Fatal("missing build proof")
	}
	stage := OperationsCommand{Action: "attest_stage", ID: cmd.ID, Phase: "built", Fingerprint: review.HeadSHA, Reason: "build #2"}
	if err = s.pool.QueryRow(ctx, "SELECT source_id FROM orca_stage_candidates WHERE item_id=$1", cmd.ID).Scan(&stage.Receipt); err != nil {
		t.Fatal(err)
	}
	check("gatekeeper", stage, ErrConflict)
	check("operator", stage, nil)
	check("operator", stage, ErrConflict)
	current, err = s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || !current.Items[1].DependenciesReady {
		t.Fatalf("release not visible: %v", err)
	}
	var firstProof, secondProof uuid.UUID
	proof := func(id *uuid.UUID) {
		t.Helper()
		if e := s.pool.QueryRow(ctx, "SELECT accepted_attempt_id FROM work_plan_current_acceptance($1)", cmd.ID).Scan(id); e != nil {
			t.Fatal(e)
		}
	}
	proof(&firstProof)
	revoke := stage
	revoke.Action = "revoke_stage"
	revoke.Candidate = firstProof
	revoke.Reason = "withdraw build evidence"
	check("operator", revoke, nil)
	check("operator", revoke, ErrConflict)
	check("operator", stage, ErrConflict)
	current, err = s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || current.Items[1].DependenciesReady {
		t.Fatal("revoked build released dependant", err)
	}
	stage.Candidate = firstProof
	check("operator", stage, nil)
	check("operator", revoke, ErrConflict)
	proof(&secondProof)
	if firstProof == secondProof {
		t.Fatal("revoked proof was reused")
	}
	assertCount("SELECT count(*) FROM orca_stage_proofs s JOIN work_plan_items i ON i.id=s.item_id JOIN work_plans p ON p.id=i.plan_id WHERE p.tenant_id=$1 AND s.revoked_by='operator'", 1)
	exec("UPDATE review_provider_check_observations SET observed_at=now()-interval '11 minutes'")
	current, err = s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || current.Items[1].DependenciesReady {
		t.Fatal("stale CI released dependants")
	}
	exec("UPDATE review_provider_check_observations SET observed_at=now()")
	review.HeadSHA = strings.Repeat("c", 40)
	review.DeliveryID = uuid.NewString()
	if _, _, err = s.Enqueue(ctx, review); err != nil {
		t.Fatal(err)
	}
	current, err = s.GetWorkPlan(ctx, "operator", "human-route", plan.ID)
	if err != nil || current.Items[0].HumanDelivery == nil || current.Items[0].HumanDelivery.Current || current.Items[1].DependenciesReady {
		t.Fatal("stale receipt", err)
	}
	// Removing coding policy must still allow an employee-only plan to publish
	// an assigned Issue on the verified repository.
	exec(`DELETE FROM agent_task_policies WHERE tenant_id=$1`, tenant)
	humanOnly := got.Draft
	humanOnly.IdempotencyKey = uuid.New()
	humanOnly.Items = humanOnly.Items[:1]
	newDraft, err := s.CreateWorkPlan(ctx, "operator", "human-route", humanOnly)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := s.ApproveWorkPlan(ctx, "operator", "human-route", newDraft.ID, domain.WorkPlanApproval{Revision: newDraft.Revision, PlanSHA: newDraft.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	err = s.DeliverWorkPlanItem(ctx, approved.Items[0].ID, 1, func(_ context.Context, p domain.ExternalIssuePublication) (string, string, error) {
		if p.RequiredAssigneeID != 123 {
			t.Fatal("employee assignment was lost")
		}
		return "13", "https://github.com/team/repo/issues/13", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := s.GetWorkPlan(ctx, "operator", "human-route", newDraft.ID)
	if err != nil || delivered.Items[0].IssueState != "published" || delivered.Items[0].AgentTaskID != nil {
		t.Fatalf("employee Issue in repository without a coding policy: %+v %v", delivered, err)
	}
}
