package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestAgentWorkflowPlansDeliveryRereviewAndRequirementAcceptance(t *testing.T) {
	for _, origin := range []string{"issue", "campaign"} {
		t.Run("github/"+origin, func(t *testing.T) { agentWorkflowClosureFixture(t, origin, domain.ProviderGitHub, nil) })
	}
	for _, mergeCase := range []string{"merge", "merge-revoked", "merge-human", "merge-expired", "merge-risk-hold", "merge-late", "merge-grant-revoked", "merge-grant-expired", "merge-policy-drift", "merge-draft", "merge-rule-draft", "merge-rule-pause", "merge-rule-owner", "merge-rule-hold", "merge-rule-manual-draft", "merge-rule-branch", "merge-rule-author"} {
		t.Run("github/"+mergeCase, func(t *testing.T) { agentWorkflowClosureFixture(t, mergeCase, domain.ProviderGitHub, nil) })
	}
	t.Run("gitlab/issue", func(t *testing.T) { agentWorkflowClosureFixture(t, "issue", domain.ProviderGitLab, nil) })
}

// WithGovernedGitHubMerge exposes a fully delivered and reviewed task only to
// external-package tests of the real provider writer and PostgreSQL queue.
func WithGovernedGitLabMerge(t *testing.T, check func(*PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
	agentWorkflowClosureFixture(t, "merge-writer", domain.ProviderGitLab, check)
}

func WithGovernedGitHubMerge(t *testing.T, check func(*PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
	t.Helper()
	agentWorkflowClosureFixture(t, "merge-writer", domain.ProviderGitHub, check)
}

func WithRuleMerge(t *testing.T, provider domain.Provider, check func(*PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
	t.Helper()
	agentWorkflowClosureFixture(t, "merge-rule-writer", provider, check)
}

func agentWorkflowClosureFixture(t *testing.T, origin string, provider domain.Provider, check func(*PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
	if os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL") == "" || os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx := context.Background()
	s, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	tenant, installation := uuid.New(), uuid.New()
	slug := "workflow-" + tenant.String()[:8]
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	apiBase, draftURL, cloneURL, checkKind := "https://api.github.com", "https://github.com/team/repo/pull/19", "https://github.com/team/repo.git", "check_run"
	if provider == domain.ProviderGitLab {
		apiBase, draftURL, cloneURL, checkKind = "https://gitlab.example/api/v4", "https://gitlab.example/team/repo/-/merge_requests/19", "https://gitlab.example/team/repo.git", "job"
	}
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Workflow fixture')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true),($1,'reviewer','reviewer',true),($1,'campaign-author','admin',true)`, tenant)
	externalID, credential := installation.String(), "fixture"
	if check != nil {
		externalID, credential = "12345", "github-app"
		if provider == domain.ProviderGitLab {
			credential = "secret://provider/gitlab-oauth/" + uuid.NewString()
		}
	}
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,$3,$4,'team/repo',$5,$6,'verified')`, installation, tenant, provider, externalID, apiBase, credential)
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 2, MaxTaskAttempts: 3, RequiredChecks: []string{"CI / tests"}}
	if strings.HasPrefix(origin, "merge") {
		workflow.AutoMergeLowRisk = true
		exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,'42','team/repo')`, installation)
	}
	policyInput := domain.AgentTaskPolicyInput{Provider: provider, APIBaseURL: apiBase, Repository: "team/repo", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow, MaxFeedbackCycles: 2}
	if strings.HasPrefix(origin, "merge-rule-") {
		rules := &domain.AgentMergeRules{TargetBranch: "main", MaxFiles: 3, MaxLines: 20, Automatic: true, PromoteDrafts: origin == "merge-rule-draft", Paths: []domain.MergePathRule{{Path: "internal/", Level: "low"}}}
		if origin == "merge-rule-branch" {
			rules.TargetBranch = "release"
		}
		if origin == "merge-rule-hold" {
			rules.Paths = append(rules.Paths, domain.MergePathRule{Path: "internal/logic.go", Level: "high"})
		}
		workflow.MergeRules = rules
		if _, e := s.SaveAgentTaskPolicy(ctx, "campaign-author", slug, policyInput); !errors.Is(e, ErrForbidden) {
			t.Fatalf("admin enabled standing grant: %v", e)
		}
	}
	policy, err := s.SaveAgentTaskPolicy(ctx, "owner", slug, policyInput)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(origin, "merge") {
		stored, e := s.GetAgentTaskPolicy(ctx, "owner", slug, provider, apiBase, "team/repo")
		if e != nil || !policy.Workflow.AutoMergeLowRisk || !stored.Workflow.AutoMergeLowRisk {
			t.Fatalf("policy opt-in failed roundtrip: %+v %v", stored.Workflow, e)
		}
	}
	issue := domain.AgentTaskIssueSnapshot{Title: "Fix bounded retry status in the worker", Body: "Observed behavior: final failures disappear. Expected behavior: retain the final failure and retry exactly twice.\n## Acceptance criteria\n- Retry exactly twice\n- Show the final failure"}
	input := domain.AgentTaskInput{Provider: policyInput.Provider, APIBaseURL: policyInput.APIBaseURL, Repository: policyInput.Repository, OriginKind: "issue", OriginNumber: 18, Intent: "implement"}
	input.OriginRevision = domain.AgentIssueRevision(input.Provider, input.APIBaseURL, input.Repository, input.OriginNumber, issue.Title, issue.Body)
	issue.Revision = input.OriginRevision
	task, err := s.CreateAgentTask(ctx, "reviewer", slug, input)
	var campaignID uuid.UUID
	var campaignTarget domain.AgentCampaignTarget
	if origin == "campaign" {
		// The unused Issue task stays separate; campaign requests have no Issue number.
		_, _ = s.pool.Exec(ctx, `UPDATE agent_tasks SET state='cancelled' WHERE id=$1`, task.ID)
		exec(`INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,'repo','team/repo')`, installation)
		c, e := s.CreateAgentCampaign(ctx, "campaign-author", slug, domain.AgentCampaignInput{IdempotencyKey: uuid.NewString(), Title: "Verify campaign closure", Mode: "docs", Requirements: issue.Body, AcceptanceCriteria: []string{"Retry exactly twice", "Show the final failure"}, Paths: []string{"README.md"}, Repositories: []domain.AgentCampaignRepository{{InstallationID: installation, Repository: "team/repo"}}, Concurrency: 1})
		if e != nil {
			t.Fatal(e)
		}
		campaignID = c.ID
		_, campaignTarget, e = s.ClaimAgentCampaignScan(ctx, "campaign-scan")
		if e != nil {
			t.Fatal(e)
		}
		task = campaignTarget.PlanningTask
		task.Workflow = workflow
	}

	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `UPDATE agent_task_acceptances SET state='superseded' WHERE task_id=$1`, task.ID)
	})
	if strings.HasPrefix(origin, "merge") && !task.Workflow.AutoMergeLowRisk {
		t.Fatal("opt-in was not frozen")
	}
	if !task.Workflow.Enabled {
		t.Fatal("workflow was not frozen on admission")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_tasks SET workflow='{}' WHERE id=$1`, task.ID); err == nil && origin == "issue" {
		t.Fatal("workflow contract could be widened/changed")
	}
	snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat("a", 40), Issue: &issue}
	if origin == "campaign" {
		campaignTarget.Scan = domain.AgentCampaignScan{BaseRef: snapshot.BaseRef, BaseSHA: snapshot.BaseSHA, Complete: true, FilesScanned: 1, Files: []domain.AgentCampaignFile{{Path: "README.md", SHA256: strings.Repeat("1", 64)}}}
		b := CampaignBinding(domain.AgentCampaign{ID: campaignID, RequestSHA256: strings.Split(task.OriginRevision, ":")[2], Input: domain.AgentCampaignInput{Mode: "docs", Requirements: issue.Body, AcceptanceCriteria: []string{"Retry exactly twice", "Show the final failure"}, Paths: []string{"README.md"}}}, campaignTarget)
		snapshot.Issue = nil
		snapshot.Campaign = &b
	}
	planSections, err := (agentplan.Planner{}).Generate(ctx, task, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.GeneratedPlan = &planSections
	if origin == "campaign" {
		err = s.FinishAgentCampaignScan(ctx, "campaign-scan", campaignTarget, campaignTarget.Scan, snapshot, "")
		if err == nil {
			d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
			err = e
			task = d.Task
		}
	} else {
		task, err = s.RecordAgentTaskSourceSnapshot(ctx, task.ID, snapshot)
	}
	if err != nil || task.State != "awaiting_approval" {
		t.Fatalf("automatic plan: %s %v", task.State, err)
	}
	detail, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	if err != nil || len(detail.Plans) != 1 || len(detail.Plans[0].Sections.AcceptanceCriteria) != 2 {
		t.Fatalf("generated plan: %+v %v", detail.Plans, err)
	}
	// Repository edits cannot enable or expand a previously admitted task.
	disabled := domain.AgentWorkflowPolicy{}
	policyInput.Workflow = &disabled
	policyInput.Revision = policy.Revision
	if strings.HasPrefix(origin, "merge") {
		// Simulate a temporary suspension, leaving a policy revision change for the drift test.
		exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, disabled)
	} else if _, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, policyInput); err != nil {
		t.Fatal(err)
	}
	plan := detail.Plans[0]
	weakPlan := planSections
	weakPlan.AcceptanceCriteria = weakPlan.AcceptanceCriteria[:1]
	if _, err = s.CreateAgentTaskPlan(ctx, "reviewer", slug, task.ID, domain.AgentTaskPlanInput{Sections: &weakPlan}); !errors.Is(err, ErrInvalidAgentTaskPlan) {
		t.Fatalf("original requirements weakened: %v", err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE agent_task_requirements SET criteria='["Weakened criterion"]' WHERE task_id=$1`, task.ID); err == nil {
		t.Fatal("verified criteria mutable")
	}
	if _, err = s.ApproveAgentTaskPlan(ctx, "reviewer", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reviewer approval: %v", err)
	}
	plan, err = s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	if err != nil {
		t.Fatal(err)
	}
	detail, err = s.GetAgentTask(ctx, "owner", slug, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := s.ClaimAgentTaskAttempt(ctx, "fixture-executor", domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: detail.Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	jobID := "fixture-job-" + attempt.ID.String()
	if err = s.AttachAgentTaskAdapterJob(ctx, attempt.ID, "fixture-executor", jobID); err != nil {
		t.Fatal(err)
	}
	if err = s.ClaimAgentTaskAdapterStart(ctx, attempt.ID, jobID); err != nil {
		t.Fatal(err)
	}
	event := domain.AgentTaskAdapterEvent{AttemptID: attempt.ID, AdapterJobID: jobID, DeliveryID: "fixture-completed-" + attempt.ID.String(), Kind: "completed", Summary: "Fixture delivery", BranchName: task.ExecutionBranch, HeadSHA: strings.Repeat("b", 40), PullRequestNumber: 19, PullRequestURL: draftURL, PatchSHA256: strings.Repeat("c", 64), ChangedFileCount: 1, DiffBytes: 123}
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); !errors.Is(err, ErrInvalidAgentTask) {
		t.Fatalf("unverified delivery allowed: %v", err)
	}
	event.VerificationProfileSHA256 = strings.Repeat("d", 64)
	event.VerificationOutputSHA256 = strings.Repeat("e", 64)
	event.VerificationOutputBytes = 45
	event.VerificationCriteria = []domain.AgentCriterionResult{{Criterion: "Retry exactly twice", Status: "passed", Evidence: "TestRetryLimits passed"}, {Criterion: "Show the final failure", Status: "passed", Evidence: "TestFinalFailure passed"}}
	checkpoint := event
	checkpoint.Kind = "publication_checkpoint"
	checkpoint.Summary = ""
	checkpoint.DeliveryID = "fixture-checkpoint-" + attempt.ID.String()
	checkpoint.PullRequestURL = ""
	checkpoint.PullRequestNumber = 0
	missingProof := checkpoint
	missingProof.VerificationCriteria = nil
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, missingProof, time.Minute); !errors.Is(err, ErrInvalidAgentTask) {
		t.Fatalf("unproved requirements published: %v", err)
	}
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, checkpoint, time.Minute); err != nil {
		t.Fatal(err)
	}
	tampered := event
	tampered.VerificationCriteria = append([]domain.AgentCriterionResult(nil), event.VerificationCriteria...)
	tampered.VerificationCriteria[0].Evidence = "Different unbound evidence"
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, tampered, time.Minute); !errors.Is(err, ErrInvalidAgentTask) {
		t.Fatalf("changed criterion proof accepted: %v", err)
	}
	if _, _, err = s.RecordAgentTaskAdapterEvent(ctx, event, time.Minute); err != nil {
		t.Fatal(err)
	}
	target, err := s.ClaimAgentWorkflow(ctx, "fixture-monitor")
	if err != nil || target.Task.ID != task.ID {
		t.Fatalf("delivery target: %+v %v", target, err)
	}
	if _, err = s.ClaimAgentWorkflow(ctx, "competing-monitor"); !errors.Is(err, ErrNoQueuedAgentTask) {
		t.Fatalf("concurrent delivery lease was duplicated: %v", err)
	}
	if err = s.FinishAgentWorkflowObservation(ctx, "wrong-monitor", *target, event.HeadSHA, "open"); !errors.Is(err, ErrAgentTaskClaimLost) {
		t.Fatalf("foreign worker overwrote delivery: %v", err)
	}
	reviewEvent := domain.InboundEvent{Provider: task.Provider, APIBaseURL: task.APIBaseURL, InstallationExternalID: externalID, Repository: task.Repository, ReviewNumber: 19, CloneURL: cloneURL, HeadRef: task.ExecutionBranch, HeadSHA: event.HeadSHA, BaseRef: "main", BaseSHA: snapshot.BaseSHA, DeliveryID: "fixture-rereview-" + task.ID.String(), EventName: "agent_delivery", Payload: json.RawMessage(`{}`), ReceivedAt: time.Now(), TriggerKind: "manual", ActorKind: "system", ActorSubject: "reviewer", IsDraft: true}
	if err = s.EnsureAgentRereview(ctx, *target, reviewEvent); err != nil {
		t.Fatal(err)
	}
	if err = s.EnsureAgentRereview(ctx, *target, reviewEvent); err != nil {
		t.Fatal(err)
	}
	var runID, reviewJobID uuid.UUID
	var runs int
	if err = s.pool.QueryRow(ctx, `SELECT count(*),min(r.id::text)::uuid,min(j.id::text)::uuid FROM review_runs r JOIN review_jobs j ON j.id=r.legacy_job_id WHERE j.installation_id=$1 AND j.head_sha=$2`, installation, event.HeadSHA).Scan(&runs, &runID, &reviewJobID); err != nil || runs != 1 {
		t.Fatalf("rereview idempotency: %d %v", runs, err)
	}
	exec(`UPDATE review_runs SET state='completed',finished_at=now() WHERE id=$1`, runID)
	exec(`UPDATE review_jobs SET state='succeeded' WHERE id=(SELECT legacy_job_id FROM review_runs WHERE id=$1)`, runID)
	exec(`INSERT INTO review_merge_gate_decisions(run_id,enabled,threshold,conclusion,blocking_findings,finding_count,configuration_content_sha256,origin_scope_kind,origin_revision,evaluation_version) VALUES($1,true,'high','success',0,0,$2,'default',0,'fixture')`, runID, strings.Repeat("f", 64))
	observe := func(head, state string) {
		t.Helper()
		if err := s.FinishAgentWorkflowObservation(ctx, "fixture-monitor", *target, head, state); err != nil {
			t.Fatal(err)
		}
	}
	observe(event.HeadSHA, "open")
	acceptance := func(actor string) domain.AgentTaskAcceptance {
		t.Helper()
		d, err := s.GetAgentTask(ctx, actor, slug, task.ID)
		if err != nil || d.Acceptance == nil {
			t.Fatalf("delivery read: %v", err)
		}
		return *d.Acceptance
	}
	a := acceptance("owner")
	if a.State != "reviewing" {
		t.Fatalf("missing CI inferred as acceptance: %s", a.State)
	}
	lease := func() {
		t.Helper()
		exec(`UPDATE agent_task_acceptances SET poll_after=now()-interval '1 second' WHERE task_id=$1`, task.ID)
		var err error
		target, err = s.ClaimAgentWorkflow(ctx, "fixture-monitor")
		if err != nil {
			t.Fatal(err)
		}
	}
	ci := domain.ProviderCheck{Kind: checkKind, Name: "CI / tests", State: "success", Origin: "independent", ReviewNumber: reviewEvent.ReviewNumber}
	writeCI := func(sha string, check domain.ProviderCheck) {
		exec(`INSERT INTO review_provider_check_observations(run_id,head_sha,state,checks,observed_at) VALUES($1,$2,'observed',$3,now()) ON CONFLICT(run_id) DO UPDATE SET head_sha=EXCLUDED.head_sha,state='observed',checks=EXCLUDED.checks,observed_at=now(),error_code=''`, runID, sha, []domain.ProviderCheck{check})
	}
	otherCI, ownStatus := ci, ci
	otherCI.ReviewNumber++
	ownStatus.Name = domain.OpenReviewAnalysisCheckName
	for _, wrong := range []struct {
		sha   string
		check domain.ProviderCheck
	}{{strings.Repeat("a", 40), ci}, {event.HeadSHA, otherCI}, {event.HeadSHA, ownStatus}} {
		writeCI(wrong.sha, wrong.check)
		lease()
		observe(event.HeadSHA, "open")
		if a = acceptance("owner"); a.State != "reviewing" || a.Decision != "" {
			t.Fatalf("wrong SHA, wrong review, or own status counted as independent CI: %+v", a)
		}
	}
	writeCI(event.HeadSHA, ci)
	if provider == domain.ProviderGitHub {
		exec(`UPDATE review_provider_check_observations SET state='queued',error_code='github_commit_status_read_forbidden' WHERE run_id=$1`, runID)
		lease()
		observe(event.HeadSHA, "open")
		a = acceptance("owner")
		if a.State != "needs_attention" || a.CanDecide || !strings.Contains(a.Reason, "Commit statuses read permission") {
			t.Fatalf("missing provider permission inferred acceptance or hid recovery: %+v", a)
		}
		writeCI(event.HeadSHA, ci)
	}
	lease()
	observe(event.HeadSHA, "open")
	a = acceptance("owner")
	if a.State != "awaiting_acceptance" || !a.CanDecide || acceptance("reviewer").CanDecide {
		t.Fatalf("acceptance permissions/state: %+v", a)
	}
	mergeScope := AgentMergeScope{GitHubAPIBase: "https://api.github.com", GitLabAPIBase: "https://gitlab.example/api/v4", GitLabRepositories: []string{"team/repo"}}
	if origin == "merge-rule-writer" {
		raw, e := s.PersonalOrca(ctx, "reviewer", slug, PersonalCommand{Action: "list", Task: task.ID})
		if e != nil {
			t.Fatal(e)
		}
		var page struct {
			Tasks []struct {
				Title    string
				Delivery int       `json:"delivery_number"`
				Target   string    `json:"target_branch"`
				Updated  time.Time `json:"updated_at"`
			}
		}
		if e = json.Unmarshal(raw.(json.RawMessage), &page); e != nil || len(page.Tasks) != 1 {
			t.Fatal("personal task", e)
		}
		item := page.Tasks[0]
		if item.Title == "" || item.Delivery != 19 || item.Target != "main" || item.Updated.IsZero() {
			t.Fatalf("missing inbox context: %+v", item)
		}
	}
	if !strings.HasPrefix(origin, "merge") {
		if _, e := s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatalf("non-opt-in task eligible: %v", e)
		}
	}
	if strings.HasPrefix(origin, "merge") {
		exec(`INSERT INTO review_execution_plans(run_id,mode,selected_paths,deferred_files,static_impact_signals,file_scopes) VALUES($1,'standard','["internal/logic.go"]',0,'[]','[{"path":"internal/logic.go","selected":true,"score":45,"change_type":"modified","stats_known":true,"additions":2}]')`, runID)
		if _, err = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(err, ErrNoQueuedAgentTask) {
			t.Fatalf("revoked policy eligible: %v", err)
		}
		exec(`UPDATE agent_merge_ledger SET state='ready',available_at=now()-interval '1 second' WHERE attempt_id=$1`, attempt.ID)
		exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, workflow)
		lease()
		observe(event.HeadSHA, "ready")
		exec(`UPDATE agent_task_acceptances SET provider_observed_at=now()-interval '3 minutes' WHERE task_id=$1`, task.ID)
		if _, e := s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatalf("stale observation claimed: %v", e)
		}
		lease()
		observe(event.HeadSHA, "ready")
		exec(`UPDATE agent_merge_ledger SET available_at=now()-interval '1 second' WHERE attempt_id=$1`, attempt.ID)
		approve := func() {
			preview, e := s.NextMergePreview(ctx, mergeScope)
			if e != nil || preview == nil {
				t.Fatalf("preview %v %v", preview, e)
			}
			outcome := "eligible"
			if origin == "merge-draft" {
				outcome = "draft"
			}
			if e = s.FinishMergePreview(ctx, *preview, outcome, ""); e != nil {
				t.Fatal(e)
			}
			view, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
			if e != nil || view.Automation == nil || view.Automation.Merge == nil || view.Automation.Merge.Outcome != outcome {
				t.Fatal("preview missing", view.Automation, e)
			}
			cmd := domain.SessionAction{Action: "approve_merge", PermitID: preview.PreviewID, Digest: event.HeadSHA, Revision: view.Task.Revision, RequestID: uuid.New()}
			if origin == "merge-draft" {
				if _, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, cmd); !errors.Is(e, ErrConflict) {
					t.Fatal("draft got merge grant", e)
				}
				cmd.Action = "approve_ready"
			}
			if _, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, cmd); e != nil {
				t.Fatal("grant", e)
			}
		}
		if origin == "merge-risk-hold" {
			approve()
			exec(`UPDATE review_execution_plans SET file_scopes=jsonb_set(file_scopes,'{0,score}','90') WHERE run_id=$1`, runID)
			if _, e := s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
				t.Fatalf("high-risk diff was leased: %v", e)
			}
			view, e := s.GetAgentTask(ctx, "reviewer", slug, task.ID)
			if e != nil || view.Merge == nil || view.Merge.State != "needs_attention" {
				t.Fatalf("manual review state missing: %+v %v", view.Merge, e)
			}
			// A completed new review on the same head may replace an older,
			// never-leased decision. A provider result is never overwritten.
			previousRun := uuid.New()
			exec(`INSERT INTO review_runs(id,request_id,state,trigger_kind,head_sha,base_sha,created_at)
				SELECT $2,request_id,'superseded',trigger_kind,head_sha,base_sha,created_at-interval '1 hour' FROM review_runs WHERE id=$1`, runID, previousRun)
			exec(`UPDATE agent_merge_ledger SET review_run_id=$2 WHERE attempt_id=$1`, attempt.ID, previousRun)
			exec(`UPDATE review_execution_plans SET file_scopes=jsonb_set(file_scopes,'{0,score}','45') WHERE run_id=$1`, runID)
			current, e := s.ClaimAgentMerge(ctx, "merge-worker", mergeScope)
			if e != nil || current.Acceptance.ReviewRunID == nil || *current.Acceptance.ReviewRunID != runID {
				t.Fatalf("same-head re-review did not replace an unleased prior decision: %v", e)
			}
			return
		}
		if check != nil {
			check(s, slug, task, reviewEvent)
			return
		}
		if strings.HasPrefix(origin, "merge-rule-") {
			preview := func(outcome string) *AgentWorkflowTarget {
				t.Helper()
				v, e := s.NextMergePreview(ctx, mergeScope)
				if e != nil {
					t.Fatal(e)
				}
				if v != nil {
					if err := s.FinishMergePreview(ctx, *v, outcome, ""); err != nil {
						t.Fatal(err)
					}
				}
				return v
			}
			idle := func() {
				t.Helper()
				if _, err := s.ClaimAgentMerge(ctx, "writer", mergeScope); !errors.Is(err, ErrNoQueuedAgentTask) {
					t.Fatalf("unexpected grant %v", err)
				}
			}
			claim := func() *AgentWorkflowTarget {
				t.Helper()
				v, e := s.ClaimAgentMerge(ctx, "writer", mergeScope)
				if e != nil {
					t.Fatal(e)
				}
				return v
			}
			switch origin {
			case "merge-rule-branch", "merge-rule-hold":
				if preview("eligible") != nil {
					t.Fatal("unsafe preview")
				}
				view, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
				if e != nil || view.Automation.Merge.Risk == nil || view.Automation.Merge.Risk.Level == "low" || view.Automation.Merge.Outcome != "policy_hold" {
					t.Fatal("missing rule reason", e)
				}
				idle()
			case "merge-rule-manual-draft":
				if preview("draft") == nil {
					t.Fatal("missing draft preview")
				}
				idle()
			case "merge-rule-author":
				preview("eligible")
				exec(`UPDATE agent_tasks SET requested_by='owner' WHERE id=$1`, task.ID)
				idle()
			case "merge-rule-owner":
				preview("eligible")
				v := claim()
				exec(`UPDATE memberships SET role='admin' WHERE tenant_id=$1 AND subject='owner'`, tenant)
				if err := s.BeginAgentMergeWrite(ctx, "writer", *v); !errors.Is(err, ErrConflict) {
					t.Fatal("downgraded owner could write", err)
				}
			case "merge-rule-pause":
				v := preview("eligible")
				if v == nil {
					t.Fatal("missing rule preview")
				}
				if _, e := s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "revoke_merge", RequestID: uuid.New(), Revision: v.Task.Revision, PermitID: v.PreviewID}); e != nil {
					t.Fatal(e)
				}
				exec(`UPDATE agent_merge_previews SET checked_at=now()-interval '2 minutes' WHERE id=$1`, v.PreviewID)
				if preview("eligible") == nil {
					t.Fatal("preview did not rotate")
				}
				idle()
				view, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
				if e != nil || !view.Automation.Merge.RulePaused {
					t.Fatal("pause lost", e)
				}
			case "merge-rule-draft":
				preview("draft")
				v := claim()
				if v.MergeAction != "draft" {
					t.Fatal("ready not isolated")
				}
				if e := s.BeginAgentMergeWrite(ctx, "writer", *v); e != nil {
					t.Fatal(e)
				}
				if e := s.FinishAgentMerge(ctx, "writer", *v, "ready", ""); e != nil {
					t.Fatal(e)
				}
				exec(`UPDATE agent_merge_ledger SET available_at=now() WHERE attempt_id=$1`, attempt.ID)
				idle()
				preview("eligible")
				m := claim()
				if m.MergeAction != "eligible" || v.PreviewID == m.PreviewID {
					t.Fatal("ready reused grant")
				}
				var count int
				if e := s.pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE target=$1 AND action='agent_task.merge_rule_granted'`, task.ID.String()).Scan(&count); e != nil || count != 2 {
					t.Fatal("grant audit", count, e)
				}
				exec(`UPDATE review_merge_gate_decisions SET finding_count=1 WHERE run_id=$1`, runID)
				if e := s.BeginAgentMergeWrite(ctx, "writer", *m); !errors.Is(e, ErrConflict) {
					t.Fatal("changed findings ignored", e)
				}
			}
			return
		}
		approve()
		merge, e := s.ClaimAgentMerge(ctx, "merge-worker", mergeScope)
		if e != nil {
			t.Fatalf("claim: %v", e)
		}
		if !merge.RequireDraftOwnership || merge.Job.HeadSHA != event.HeadSHA || merge.Job.BaseSHA != snapshot.BaseSHA || merge.Job.ReviewNumber != 19 {
			t.Fatalf("target: %+v", merge.Job)
		}
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); e != nil {
			t.Fatalf("validation: %v", e)
		}
		switch origin {
		case "merge-grant-revoked", "merge-grant-expired", "merge-policy-drift":
			switch origin {
			case "merge-grant-revoked":
				_, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "revoke_merge", RequestID: uuid.New(), Revision: merge.Task.Revision, PermitID: merge.PreviewID})
				if e != nil {
					t.Fatal(e)
				}
			case "merge-grant-expired":
				exec(`UPDATE agent_merge_previews SET expires_at=now()-interval '1 minute' WHERE id=$1`, merge.PreviewID)
			default:
				exec(`UPDATE agent_task_policies SET revision=revision+1 WHERE id=$1`, policy.ID)
			}
			if e = s.BeginAgentMergeWrite(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
				t.Fatal("invalid grant allowed write", e)
			}
			return
		case "merge-draft":
			if merge.MergeAction != "draft" {
				t.Fatal("unexpected action")
			}
			if e = s.BeginAgentMergeWrite(ctx, "merge-worker", *merge); e != nil {
				t.Fatal(e)
			}
			if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "ready", ""); e != nil {
				t.Fatal(e)
			}
			exec(`UPDATE agent_merge_ledger SET available_at=now() WHERE attempt_id=$1`, attempt.ID)
			if _, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
				t.Fatal("draft grant allowed merge", e)
			}
			return
		case "merge-late":
			if e = s.BeginAgentMergeWrite(ctx, "merge-worker", *merge); e != nil {
				t.Fatal(e)
			}
			if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "retry", ""); e != nil {
				t.Fatal(e)
			}
			exec(`UPDATE agent_merge_previews SET checked_at=now()-interval '2 minutes',expires_at=now()-interval '1 minute' WHERE id=$1`, merge.PreviewID)
			if _, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
				t.Fatal("ambiguous write retried", e)
			}
			late, e := s.NextMergePreview(ctx, mergeScope)
			if e != nil || late == nil || late.MergeAction != "reconcile" || mergeAuthority(*late) != mergeAuthority(*merge) {
				t.Fatal("reconciliation", e)
			}
			if e = s.FinishMergePreview(ctx, *late, "merged", strings.Repeat("f", 40)); e != nil {
				t.Fatal(e)
			}
			d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
			if e != nil || d.Merge == nil || d.Merge.State != "merged" || d.Acceptance.Decision != "" {
				t.Fatal("late receipt promoted acceptance", e)
			}
			return
		}
		if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "ready", ""); e != nil {
			t.Fatal(e)
		}
		var attempts int
		if e = s.pool.QueryRow(ctx, `SELECT attempts FROM agent_merge_ledger WHERE attempt_id=$1`, attempt.ID).Scan(&attempts); e != nil || attempts != 0 {
			t.Fatalf("pre-write lease not refunded: %d %v", attempts, e)
		}
		if _, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatalf("ready lacked backoff: %v", e)
		}
		exec(`UPDATE agent_merge_ledger SET available_at=now()-interval '1 second' WHERE attempt_id=$1`, attempt.ID)
		merge, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope)
		if e != nil {
			t.Fatal(e)
		}
		exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, disabled)
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatalf("revocation did not fence claim: %v", e)
		}
		exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, workflow)
		exec(`UPDATE review_requests SET review_number=20 WHERE id=(SELECT request_id FROM review_runs WHERE id=$1)`, runID)
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatalf("same SHA on another PR allowed: %v", e)
		}
		exec(`UPDATE review_requests SET review_number=19 WHERE id=(SELECT request_id FROM review_runs WHERE id=$1)`, runID)
		exec(`UPDATE agent_task_acceptances SET decision='changes_requested' WHERE task_id=$1`, task.ID)
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatalf("returned work allowed: %v", e)
		}
		exec(`UPDATE agent_task_acceptances SET decision='' WHERE task_id=$1`, task.ID)
		newer := uuid.New()
		exec(`INSERT INTO agent_tasks(id,tenant_id,installation_id,provider,api_base_url,repository,origin_kind,origin_number,origin_revision,intent,requested_by,execution_branch,parent_task_id,created_at)
        SELECT $2,tenant_id,installation_id,provider,api_base_url,repository,origin_kind,origin_number,origin_revision||'-newer',intent,requested_by,execution_branch,id,now()+interval '1 second' FROM agent_tasks WHERE id=$1`, task.ID, newer)
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatalf("newer remediation allowed: %v", e)
		}
		exec(`DELETE FROM agent_tasks WHERE id=$1`, newer)
		if origin == "merge-revoked" || origin == "merge-human" || origin == "merge-expired" {
			if origin == "merge-revoked" {
				exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, disabled)
			} else if origin == "merge-human" {
				exec(`UPDATE agent_task_acceptances SET decision='changes_requested',state='changes_requested' WHERE task_id=$1`, task.ID)
			} else {
				exec(`UPDATE agent_merge_ledger SET locked_until=now()-interval '1 second' WHERE attempt_id=$1`, attempt.ID)
				if _, e = s.ClaimAgentMerge(ctx, "other-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
					t.Fatalf("expired lease reissued: %v", e)
				}
				exec(`UPDATE agent_task_policies SET workflow=$2 WHERE id=$1`, policy.ID, disabled)
			}
			mergeSHA := strings.Repeat("f", 40)
			if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "merged", mergeSHA); e != nil {
				t.Fatalf("journal confirmed merge: %v", e)
			}
			var ledgerState, source, commit string
			if e = s.pool.QueryRow(ctx, `SELECT state,head_sha,provider_sha FROM agent_merge_ledger WHERE attempt_id=$1`, attempt.ID).Scan(&ledgerState, &source, &commit); e != nil || ledgerState != "merged" || source != event.HeadSHA || commit != mergeSHA {
				t.Fatalf("receipt: %s %s %s %v", ledgerState, source, commit, e)
			}
			if got := acceptance("owner"); got.Decision == "accepted" || got.State == "accepted" {
				t.Fatalf("ineligible acceptance promoted: %+v", got)
			}
			if _, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
				t.Fatalf("confirmed merge replayed: %v", e)
			}
			return
		}
		wrong := *merge
		wrong.Job.ReviewNumber++
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", wrong); !errors.Is(e, ErrConflict) {
			t.Fatalf("same SHA different PR allowed: %v", e)
		}
		if e = s.FinishAgentMerge(ctx, "merge-worker", wrong, "merged", strings.Repeat("f", 40)); !errors.Is(e, ErrConflict) {
			t.Fatalf("wrong target receipt allowed: %v", e)
		}
		exec(`UPDATE agent_task_acceptances SET provider_head_sha=$2 WHERE task_id=$1`, task.ID, strings.Repeat("c", 40))
		if e = s.ValidateAgentMergeClaim(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatalf("changed head allowed: %v", e)
		}
		exec(`UPDATE agent_task_acceptances SET provider_head_sha=head_sha WHERE task_id=$1`, task.ID)
		if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "retry", ""); e != nil {
			t.Fatal(e)
		}
		if _, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatalf("retry lacked backoff: %v", e)
		}
		exec(`UPDATE agent_merge_ledger SET available_at=now()-interval '1 second' WHERE attempt_id=$1`, attempt.ID)
		merge, e = s.ClaimAgentMerge(ctx, "merge-worker", mergeScope)
		if e != nil {
			t.Fatal(e)
		}
		if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "merged", "invalid"); !errors.Is(e, ErrConflict) {
			t.Fatalf("wrong merge SHA accepted: %v", e)
		}
		if e = s.BeginAgentMergeWrite(ctx, "merge-worker", *merge); e != nil {
			t.Fatal(e)
		}
		if e = s.BeginAgentMergeWrite(ctx, "merge-worker", *merge); !errors.Is(e, ErrConflict) {
			t.Fatal("write intent reused", e)
		}
		exec(`UPDATE agent_task_acceptances SET provider_state='merged' WHERE task_id=$1`, task.ID)
		if e = s.FinishAgentMerge(ctx, "merge-worker", *merge, "merged", strings.Repeat("f", 40)); e != nil {
			t.Fatal(e)
		}
		var source, providerCommit string
		if e = s.pool.QueryRow(ctx, `SELECT head_sha,provider_sha FROM agent_merge_ledger WHERE attempt_id=$1`, attempt.ID).Scan(&source, &providerCommit); e != nil || source != event.HeadSHA || providerCommit != strings.Repeat("f", 40) {
			t.Fatalf("different merge SHA not retained: %s %s %v", source, providerCommit, e)
		}
		if got := acceptance("owner"); got.State != "accepted" || got.DecidedBy != "agent:low-risk-merge" {
			t.Fatalf("merged acceptance: %+v", got)
		}
		view, err := s.GetAgentTask(ctx, "reviewer", slug, task.ID)
		if err != nil || view.Merge == nil || view.Merge.State != "merged" || view.Merge.HeadSHA != source || view.Merge.ProviderSHA != providerCommit || view.Merge.ReviewRunID != runID {
			t.Fatalf("reviewer cannot see the current revision's provider receipt: %+v %v", view.Merge, err)
		}
		return
	}
	decision := domain.AgentTaskAcceptanceInput{Revision: a.Revision, HeadSHA: a.HeadSHA, Decision: "accepted", Evidence: []string{"Retry test passed", "Failure visible in regression fixture"}, Reason: "Every criterion verified at this commit"}
	reviewJob := target.Job
	reviewJob.ID, reviewJob.HeadRef, reviewJob.BaseSHA = reviewJobID, reviewEvent.HeadRef, reviewEvent.BaseSHA
	assertReview := func(want []string) {
		t.Helper()
		summary, err := s.AgentCriterionReviewForJob(ctx, reviewJob)
		if err != nil || summary == nil || summary.TaskID != task.ID || !slices.Equal(summary.Results, want) {
			t.Fatalf("provider criterion projection = %+v, err=%v", summary, err)
		}
		rows := acceptance("reviewer").CriterionReview
		if len(rows) != len(want) {
			t.Fatalf("task criterion projection = %+v", rows)
		}
		for i, row := range rows {
			if row.Criterion != event.VerificationCriteria[i].Criterion || row.Status != want[i] || (row.Evidence == "") != (want[i] == domain.AgentCriterionMissingEvidence) {
				t.Fatalf("task criterion row[%d] = %+v", i, row)
			}
		}
	}
	mixed := slices.Clone(event.VerificationCriteria[:1])
	mixed[0].Status = "failed"
	exec(`UPDATE agent_task_publication_checkpoints SET verification_criteria=$2 WHERE attempt_id=$1`, attempt.ID, mixed)
	assertReview([]string{"failed", domain.AgentCriterionMissingEvidence})
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, decision); !errors.Is(err, ErrConflict) {
		t.Fatalf("strict acceptance inferred from incomplete proof: %v", err)
	}
	exec(`UPDATE agent_task_publication_checkpoints SET verification_criteria=$2,head_sha=$3 WHERE attempt_id=$1`, attempt.ID, event.VerificationCriteria, strings.Repeat("a", 40))
	assertReview([]string{domain.AgentCriterionMissingEvidence, domain.AgentCriterionMissingEvidence})
	exec(`UPDATE agent_task_publication_checkpoints SET head_sha=$2 WHERE attempt_id=$1`, attempt.ID, event.HeadSHA)
	assertReview([]string{"passed", "passed"})
	otherReview := reviewJob
	otherReview.ReviewNumber++
	if summary, err := s.AgentCriterionReviewForJob(ctx, otherReview); err != nil || summary != nil {
		t.Fatalf("wrong PR/MR received criterion evidence: %+v %v", summary, err)
	}
	if a = acceptance("owner"); a.Decision != "" || len(a.Evidence) != 0 {
		t.Fatalf("independent proof stood in for workspace acceptance: %+v", a)
	}
	// Recheck the provider evidence at the decision boundary even when the
	// acceptance read model still reflects a previously passing observation.
	writeCI(event.HeadSHA, otherCI)
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, decision); !errors.Is(err, ErrConflict) {
		t.Fatalf("owner accepted replacement CI from the wrong PR/MR: %v", err)
	}
	writeCI(event.HeadSHA, ci)
	exec(`UPDATE review_jobs SET review_number=review_number+1 WHERE id=$1`, reviewJobID)
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, decision); !errors.Is(err, ErrConflict) {
		t.Fatalf("owner accepted a run with a mismatched review job: %v", err)
	}
	exec(`UPDATE review_jobs SET review_number=$2 WHERE id=$1`, reviewJobID, reviewEvent.ReviewNumber)
	if _, err = s.DecideAgentTaskAcceptance(ctx, "reviewer", slug, task.ID, decision); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reviewer accepted: %v", err)
	}
	stale := decision
	stale.Revision--
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale decision accepted: %v", err)
	}
	missing := decision
	missing.Evidence = missing.Evidence[:1]
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, missing); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial criteria accepted: %v", err)
	}
	exec(`UPDATE provider_installations SET active=false WHERE id=$1`, installation)
	if _, err = s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, decision); !errors.Is(err, ErrConflict) {
		t.Fatalf("revoked installation accepted: %v", err)
	}
	exec(`UPDATE provider_installations SET active=true WHERE id=$1`, installation)
	accepted, err := s.DecideAgentTaskAcceptance(ctx, "owner", slug, task.ID, decision)
	if err != nil || accepted.State != "accepted" || len(accepted.Evidence) != 2 {
		t.Fatalf("acceptance: %+v %v", accepted, err)
	}
	if origin == "campaign" {
		d, e := s.GetAgentCampaign(ctx, "owner", slug, campaignID)
		if e != nil || !d.Summary.Closed || d.Summary.Counts["accepted"] != 1 {
			t.Fatalf("campaign accepted summary: %+v %v", d.Summary, e)
		}
	}
	// Temporary observation loss suspends readiness but preserves the decision.
	lease()
	observe("", "unavailable")
	if a = acceptance("owner"); a.State != "needs_attention" || a.Decision != "accepted" {
		t.Fatalf("decision lost during outage: %+v", a)
	}
	lease()
	observe(event.HeadSHA, "open")
	if a = acceptance("owner"); a.State != "accepted" {
		t.Fatalf("acceptance did not recover: %+v", a)
	}
	exec(`UPDATE review_provider_check_observations SET state='running' WHERE run_id=$1`, runID)
	lease()
	observe(event.HeadSHA, "open")
	if a = acceptance("owner"); a.State != "reviewing" || a.Decision != "accepted" {
		t.Fatalf("CI refresh erased decision: %+v", a)
	}
	exec(`UPDATE review_provider_check_observations SET state='observed' WHERE run_id=$1`, runID)
	lease()
	observe(event.HeadSHA, "open")
	if a = acceptance("owner"); a.State != "accepted" || a.DecisionReason != decision.Reason {
		t.Fatalf("CI recovery lost decision evidence: %+v", a)
	}
	// Acceptance must still be observable after the usual 24-hour CI window.
	exec(`UPDATE review_runs SET created_at=now()-interval '2 days' WHERE id=$1`, runID)
	exec(`UPDATE review_provider_check_observations SET available_at=now()-interval '100 years' WHERE run_id=$1`, runID)
	probe, probeErr := s.ClaimProviderCheckProbe(ctx, "fixture-checks", time.Minute)
	if probeErr != nil || probe.RunID != runID {
		t.Fatalf("workflow CI stopped after 24 hours: %+v %v", probe, probeErr)
	}
	now := time.Now()
	if err = s.CompleteProviderCheckProbe(ctx, *probe, domain.ProviderCheckObservation{Provider: task.Provider, Repository: task.Repository, HeadSHA: event.HeadSHA, State: "observed", ObservedAt: &now, Checks: []domain.ProviderCheck{ci}}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	lease()
	observe(event.HeadSHA, "open")
	if a = acceptance("owner"); a.State != "accepted" {
		t.Fatalf("accepted state lost: %+v", a)
	}
	exec(`UPDATE review_provider_check_observations SET state='failed' WHERE run_id=$1`, runID)
	lease()
	observe(event.HeadSHA, "open")
	a = acceptance("owner")
	if _, err = s.RetryAgentTaskChecks(ctx, "reviewer", slug, task.ID, a.Revision); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reviewer retried checks: %v", err)
	}
	if _, err = s.RetryAgentTaskChecks(ctx, "owner", slug, task.ID, a.Revision-1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale check retry: %v", err)
	}
	if _, err = s.RetryAgentTaskChecks(ctx, "owner", slug, task.ID, a.Revision); err != nil {
		t.Fatal(err)
	}
	var checkState string
	if err = s.pool.QueryRow(ctx, `SELECT state FROM review_provider_check_observations WHERE run_id=$1`, runID).Scan(&checkState); err != nil || checkState != "queued" {
		t.Fatalf("check retry did not queue: %s %v", checkState, err)
	}
	a = acceptance("owner")
	if _, err = s.RetryAgentTaskChecks(ctx, "owner", slug, task.ID, a.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("active check retry duplicated: %v", err)
	}
	exec(`UPDATE review_provider_check_observations SET state='observed',observed_at=now() WHERE run_id=$1`, runID)

	lease()
	observe(strings.Repeat("c", 40), "open")
	if a = acceptance("owner"); a.State != "superseded" {
		t.Fatalf("changed commit inherited acceptance: %+v", a)
	}
	// Shared branch budget covers future plans/feedback, rather than resetting.
	exec(`UPDATE agent_task_attempts SET attempt=3 WHERE id=$1`, attempt.ID)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = checkAgentWorkflowBudgetTx(ctx, tx, target.Task); !errors.Is(err, ErrInvalidAgentTaskPlan) {
		t.Fatalf("branch budget reset: %v", err)
	}
	budgetDetail, detailErr := s.GetAgentTask(ctx, "owner", slug, task.ID)
	if detailErr != nil || budgetDetail.PlanPermissions.CanApprovePlan || budgetDetail.PlanPermissions.CreateBlockReason != "execution_budget_exhausted" {
		t.Fatalf("exhausted budget was not visible: %+v %v", budgetDetail.PlanPermissions, detailErr)
	}

}
