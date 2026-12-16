package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type workPlanDelivery struct {
	ID, PlanID, TenantID                uuid.UUID
	Node                                domain.WorkPlanItemInput
	Provider                            domain.Provider
	APIBase, Actor, Slug, IssueState    string
	RequestedBy, ProviderRepositoryID   string
	ParentIssueURL, IssueURL, ErrorCode string
	Number                              int
	Generation                          int
	DecisionHandling                    string
	DecisionAssigneeID                  string
	AgentTaskID                         *uuid.UUID
	AdmittedAt                          *time.Time
}

// The item lock serializes broker redeliveries and operator retries. A fresh
// lease is not assumed from a lost HTTP response: the publisher must reconcile
// the item marker before trying another create.
func loadWorkPlanDeliveryTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) (workPlanDelivery, error) {
	var d workPlanDelivery
	err := tx.QueryRow(ctx, `SELECT i.id,i.plan_id,p.tenant_id,i.node,i.provider,i.api_base_url,i.provider_repository_id,
		COALESCE(NULLIF(i.dispatch_by,''),p.approved_by),p.requested_by,t.slug,i.issue_state,COALESCE(i.issue_number,0),i.issue_url,i.error_code,i.generation,i.agent_task_id,i.admitted_at,i.decision_handling,i.decision_assignee_id,COALESCE(a.source->>'issue_url','')
		FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id JOIN tenants t ON t.id=p.tenant_id
		LEFT JOIN work_plan_aggregates a ON a.plan_id=p.id
		WHERE i.id=$1 AND p.state='approved' AND NOT (p.draft ? 'aggregate') FOR UPDATE OF i`, id).
		Scan(&d.ID, &d.PlanID, &d.TenantID, &d.Node, &d.Provider, &d.APIBase, &d.ProviderRepositoryID, &d.Actor, &d.RequestedBy, &d.Slug, &d.IssueState, &d.Number, &d.IssueURL, &d.ErrorCode, &d.Generation, &d.AgentTaskID, &d.AdmittedAt, &d.DecisionHandling, &d.DecisionAssigneeID, &d.ParentIssueURL)
	return d, err
}

func (d workPlanDelivery) automationAllowed() bool {
	if d.Node.Handling == "triage" {
		return d.DecisionHandling == "automation"
	}
	return !d.Node.HumanHandled()
}

func (d workPlanDelivery) input() domain.AgentTaskInput {
	return domain.AgentTaskInput{
		Provider: d.Provider, APIBaseURL: d.APIBase, Repository: d.Node.Repository, OriginKind: "issue", OriginNumber: d.Number, Intent: "implement",
		OriginRevision: domain.AgentIssueRevision(d.Provider, d.APIBase, d.Node.Repository, d.Number, d.Node.Title, d.issueBody()),
	}
}

func (d workPlanDelivery) issueBody() string {
	return domain.WorkPlanIssueBody(d.PlanID, d.ID, d.Node, d.ParentIssueURL)
}

type WorkPlanIssueWriter func(context.Context, domain.ExternalIssuePublication) (string, string, error)

// DeliverWorkPlanItem is worker-only. It writes and binds the native Issue
// receipt before admission. A later admission failure never issues another
// provider create; the operator can retry only that incomplete item.
func (s *PostgresStore) DeliverWorkPlanItem(ctx context.Context, id uuid.UUID, generation int, write WorkPlanIssueWriter) error {
	if id == uuid.Nil || generation < 1 || write == nil {
		return ErrInvalidWorkPlan
	}
	// Persist consumer arrival separately from publication. A crash after
	// receipt leaves a visible stage until the item actually advances.
	if _, err := s.pool.Exec(ctx, `UPDATE work_plan_items SET consumer_seen_at=now()
 WHERE id=$1 AND generation=$2 AND admitted_at IS NULL AND consumer_seen_at IS NULL`, id, generation); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	d, err := loadWorkPlanDeliveryTx(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.Generation != generation || d.AdmittedAt != nil {
		return nil
	}
	if d.IssueState != "queued" && d.IssueState != "failed" && d.IssueState != "published" {
		return nil
	}
	mark := func(code string) error {
		_, err := tx.Exec(ctx, `UPDATE work_plan_items SET issue_state=CASE WHEN issue_number IS NULL THEN 'failed' ELSE 'published' END,error_code=$2,confirmed_assignee_id=CASE WHEN decision_handling='human' OR node->>'handling'='human' THEN '' ELSE confirmed_assignee_id END WHERE id=$1`, id, code)
		if err != nil {
			return err
		}
		if err = queueWorkPlanAggregateStatus(ctx, tx, d.PlanID, fmt.Sprintf("issue:%s:%d:%s", id, generation, code)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err = s.verifyParent(ctx, tx, d.PlanID); err != nil {
		return mark("parent_source_unavailable")
	}
	var role string
	err = tx.QueryRow(ctx, `SELECT role FROM memberships WHERE tenant_id=$1 AND subject=$2 AND active FOR SHARE`, d.TenantID, d.Actor).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !workPlanOwner(role)) {
		return mark("publication_actor_unavailable")
	}
	if err != nil {
		return err
	}
	routeNode := d.Node
	if routeNode.Handling == "triage" && d.automationAllowed() {
		routeNode.Handling = "automation"
	}
	repo, err := resolveWorkPlanRepoTx(ctx, tx, d.TenantID, routeNode, true)
	if err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict) || errors.Is(err, ErrAgentTaskDisabled) {
			return mark("repository_unavailable")
		}
		return err
	}
	if repo.Provider != d.Provider || repo.APIBase != d.APIBase || repo.RepositoryID != d.ProviderRepositoryID {
		return mark("repository_changed")
	}
	assigneeID, err := d.Node.ProviderAssigneeID()
	assignExisting := d.Node.Handling == "triage" && d.DecisionHandling == "human" && d.Number != 0
	if assignExisting {
		assigneeID, err = (domain.WorkPlanItemInput{AssigneeID: d.DecisionAssigneeID}).ProviderAssigneeID()
	}
	if err != nil {
		return err
	}
	if d.Number == 0 || assigneeID != 0 {
		publication := domain.ExternalIssuePublication{
			ExternalIssueReceipt: domain.ExternalIssueReceipt{ID: d.ID, IssueID: d.ID, Provider: d.Provider, Repository: d.Node.Repository},
			TenantID:             d.TenantID, APIBaseURL: d.APIBase,
			InstallationExternalID: repo.ExternalID, CredentialRef: repo.CredentialRef,
			Title: d.Node.Title, Body: d.issueBody(), Marker: domain.WorkPlanIssueMarker(d.ID),
			RequiredAssigneeID:          assigneeID,
			AssignExistingWorkPlanIssue: assignExisting,
		}
		if d.Number != 0 {
			publication.ExternalID, publication.ExternalURL = strconv.Itoa(d.Number), d.IssueURL
		}
		providerCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		number, link, writeErr := write(providerCtx, publication)
		cancel()
		n, validURL := workPlanProviderReceipt(d.Provider, d.APIBase, d.Node.Repository, number, link)
		assignmentPending := assigneeID != 0 && errors.Is(writeErr, domain.ErrWorkPlanAssigneeUnconfirmed)
		if assignmentPending && number == "" && link == "" {
			return mark("provider_assignee_unconfirmed")
		}
		if !validURL || (writeErr != nil && !assignmentPending) || (d.Number != 0 && (n != d.Number || link != d.IssueURL)) {
			if err := mark("provider_issue_unconfirmed"); err != nil {
				return err
			}
			return errors.New("work plan provider Issue not confirmed")
		}
		if _, err = tx.Exec(ctx, `UPDATE work_plan_items SET issue_state='published',issue_number=$2,issue_url=$3,error_code='' WHERE id=$1`, id, n, link); err != nil {
			return err
		}
		if d.Number == 0 {
			if err = auditWorkPlan(ctx, tx, d.TenantID, d.Actor, d.PlanID, "issue_published", id.String()); err != nil {
				return err
			}
			if err = queueWorkPlanAggregateStatus(ctx, tx, d.PlanID, fmt.Sprintf("issue:%s:%d:published", id, generation)); err != nil {
				return err
			}
		}
		d.Number = n
		if assignmentPending {
			return mark("provider_assignee_unconfirmed")
		}
		if (assignExisting || d.Node.HumanHandled()) && assigneeID != 0 {
			confirmed := strconv.FormatInt(assigneeID, 10)
			if _, err = tx.Exec(ctx, `UPDATE work_plan_items SET confirmed_assignee_id=$2 WHERE id=$1`, id, confirmed); err != nil {
				return err
			}
			if err = auditWorkPlan(ctx, tx, d.TenantID, d.Actor, d.PlanID, "assignee_confirmed", id.String()+":"+confirmed); err != nil {
				return err
			}
		}
	}
	if d.Node.Handling == "triage" && d.DecisionHandling == "human" && assigneeID == 0 {
		return mark("provider_assignee_unconfirmed")
	}
	if !d.automationAllowed() {
		return tx.Commit(ctx)
	}
	var ready bool
	if err = tx.QueryRow(ctx, `SELECT work_plan_item_ready($1)`, d.ID).Scan(&ready); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil || !ready {
		return err
	}
	_, err = s.createAgentTask(ctx, d.Actor, d.Slug, d.input(), &agentIssueSelection{workPlanItemID: d.ID, workPlanGeneration: generation})
	if err == nil || errors.Is(err, errWorkPlanDependenciesPending) {
		return nil
	}
	_, markErr := s.pool.Exec(ctx, `UPDATE work_plan_items SET error_code='agent_admission_blocked'
		WHERE id=$1 AND generation=$2 AND issue_state='published' AND admitted_at IS NULL AND error_code=''`, d.ID, generation)
	if markErr != nil {
		return markErr
	}
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrAgentTaskDisabled) ||
		errors.Is(err, ErrUnknownInstallation) || errors.Is(err, ErrInvalidAgentTask) || errors.Is(err, ErrAmbiguousInstallation) || errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func workPlanProviderReceipt(provider domain.Provider, apiBase, repository, number, link string) (int, bool) {
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || strconv.Itoa(n) != number || strings.TrimSpace(link) != link {
		return 0, false
	}
	api, err := url.Parse(apiBase)
	if err != nil || api.Host == "" {
		return 0, false
	}
	observed, err := url.Parse(link)
	if err != nil || observed.User != nil || observed.RawQuery != "" || observed.ForceQuery ||
		observed.Fragment != "" || observed.Opaque != "" || observed.RawPath != "" || observed.Scheme != api.Scheme {
		return 0, false
	}
	host, path := api.Host, ""
	switch provider {
	case domain.ProviderGitHub:
		if strings.EqualFold(host, "api.github.com") {
			host = "github.com"
		}
		if api.Path != "" && api.Path != "/api/v3" {
			return 0, false
		}
		path = "/" + repository + "/issues/" + number
	case domain.ProviderGitLab:
		prefix, ok := strings.CutSuffix(api.Path, "/api/v4")
		if !ok {
			return 0, false
		}
		path = prefix + "/" + repository + "/-/issues/" + number
	default:
		return 0, false
	}
	match := observed.Path == path
	if provider == domain.ProviderGitHub {
		match = strings.EqualFold(observed.Path, path)
	}
	return n, strings.EqualFold(observed.Host, host) && match
}

// Non-Bot/manual tasks and repair descendants share the original task's
// execution branch. Only a ledger-bound item can open that plan's gates.
const workPlanExecutionJoin = `FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
	JOIN agent_tasks root ON root.id=i.agent_task_id AND root.tenant_id=p.tenant_id
	WHERE root.tenant_id=$1 AND root.execution_branch=$2`

// Read before the adapter readiness probe so an Orca task never probes the
// adapter's unrelated coding model. Start still revalidates the frozen attempt.
func (s *PostgresStore) RequiresOrcaAgentExecution(ctx context.Context, taskID uuid.UUID) (bool, error) {
	var useOrca bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM agent_tasks task JOIN agent_tasks root ON root.tenant_id=task.tenant_id AND root.execution_branch=task.execution_branch
		JOIN work_plan_items i ON i.agent_task_id=root.id JOIN work_plans p ON p.id=i.plan_id AND p.tenant_id=task.tenant_id
		WHERE task.id=$1 AND COALESCE(p.draft->>'orca_run_id','')<>'')
 OR EXISTS(SELECT FROM policy_skill_retries x JOIN agent_tasks t ON t.id=x.task_id AND t.revision=x.task_revision WHERE t.id=$1)`, taskID).Scan(&useOrca)
	return useOrca, err
}

func (s *PostgresStore) loadWorkPlanOrcaBinding(ctx context.Context, task domain.AgentTask) (*domain.WorkPlanOrcaBinding, error) {
	var b domain.WorkPlanOrcaBinding
	var approved bool
	var repo domain.AggregateRepository
	var issueURL string
	err := s.pool.QueryRow(ctx, `SELECT p.id,p.plan_sha256,i.id,i.item_key,p.draft->>'orca_run_id',
		COALESCE(i.issue_number,0),i.issue_url,COALESCE(i.node->'context_paths','[]'::jsonb),i.provider,i.api_base_url,i.repository,p.state='approved' `+
		workPlanExecutionJoin+` AND COALESCE(p.draft->>'orca_run_id','')<>''`, task.TenantID, task.ExecutionBranch).
		Scan(&b.PlanID, &b.PlanSHA, &b.ItemID, &b.ItemKey, &b.RunID, &b.IssueNumber, &issueURL, &b.ContextPaths, &repo.Provider, &repo.APIBaseURL, &repo.Repository, &approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load approved Orca work plan: %w", err)
	}
	b.IssueURL = repo.NativeIssueURL(b.IssueNumber)
	_, validURL := workPlanProviderReceipt(repo.Provider, repo.APIBaseURL, repo.Repository, strconv.Itoa(b.IssueNumber), issueURL)
	if !approved || !validURL || repo.Provider != task.Provider || repo.APIBaseURL != task.APIBaseURL || repo.Repository != task.Repository ||
		(task.OriginKind == "issue" && task.OriginNumber != b.IssueNumber) || !b.ValidFor(repo) {
		return nil, ErrInvalidAgentTask
	}
	return &b, nil
}

func workPlanExecutionAllowedTx(ctx context.Context, tx pgx.Tx, task domain.AgentTask) (bool, error) {
	reason, err := workPlanWaitTx(ctx, tx, task)
	return reason == "" && err == nil, err
}

func workPlanWaitTx(ctx context.Context, tx pgx.Tx, task domain.AgentTask) (string, error) {
	var planID, itemID uuid.UUID
	var limit int
	var approved bool
	err := tx.QueryRow(ctx, `SELECT p.id,i.id,least((p.draft->>'concurrency')::int,nullif(p.execution_limit,0)),NOT p.execution_paused AND p.state='approved' AND NOT (p.draft ? 'aggregate') `+workPlanExecutionJoin+` FOR UPDATE OF p`,
		task.TenantID, task.ExecutionBranch).Scan(&planID, &itemID, &limit, &approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !approved {
		return "plan_paused", nil
	}
	var ready bool
	var running int
	err = tx.QueryRow(ctx, `SELECT work_plan_item_ready($1),(
		SELECT count(*) FROM work_plan_items i JOIN agent_tasks root ON root.id=i.agent_task_id
		JOIN agent_tasks t ON t.tenant_id=root.tenant_id AND t.execution_branch=root.execution_branch
		JOIN agent_task_attempts a ON a.task_id=t.id AND a.state='running'
		WHERE i.plan_id=$2 AND t.id<>$3)`, itemID, planID, task.ID).Scan(&ready, &running)
	if err != nil {
		return "", err
	}
	if !ready {
		return "dependencies_pending", nil
	}
	if running >= limit {
		return "plan_capacity", nil
	}
	return "", nil
}

var errWorkPlanDependenciesPending = errors.New("work plan prerequisites have not been accepted")

// The existing Agent scheduler drives delayed admission after native Issues
// have been published. A lost or blocked delivery is safe to replay until an
// item has a linked task or a recoverable error for the operator.
func (s *PostgresStore) scheduleWorkPlanAdmissions(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH due AS (
		SELECT i.id FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
		WHERE p.state='approved' AND NOT (p.draft ? 'aggregate') AND i.issue_state='published' AND i.admitted_at IS NULL AND i.error_code=''
		  AND (COALESCE(i.node->>'handling','') NOT IN ('human','triage') OR (i.node->>'handling'='triage' AND i.decision_handling='automation'))
		  AND i.admission_dispatch_after<=now() AND work_plan_item_ready(i.id)
		ORDER BY i.admission_dispatch_after,i.id LIMIT 50 FOR UPDATE OF i SKIP LOCKED
	), scheduled AS (
		UPDATE work_plan_items i SET admission_dispatch_after=now()+interval '15 seconds' FROM due
		WHERE i.id=due.id RETURNING i.id,i.generation
	)
	INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
	SELECT 'work_plan_item',id,$1,'work-plan-admit:'||id||':'||generation||':'||floor(extract(epoch FROM now())/15),
		jsonb_build_object('item_id',id::text,'generation',generation)
	FROM scheduled ON CONFLICT(dedupe_key) DO NOTHING`, domain.WorkPlanIssueTopic)
	return err
}

func freezeWorkPlanAttemptDependencies(ctx context.Context, tx pgx.Tx, task domain.AgentTask, attemptID uuid.UUID) error {
	var itemID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT i.id `+workPlanExecutionJoin, task.TenantID, task.ExecutionBranch).Scan(&itemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Only a fresh lease or a reclaim with no attached adapter job can get
	// here. A running adapter can never switch to a different upstream head.
	if _, err = tx.Exec(ctx, `DELETE FROM work_plan_attempt_dependencies WHERE attempt_id=$1`, attemptID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO work_plan_attempt_dependencies(attempt_id,prerequisite_id,upstream_attempt_id,head_sha,request_url)
		SELECT $1,e.prerequisite_id,a.accepted_attempt_id,a.accepted_head_sha,a.request_url
		FROM work_plan_edges e CROSS JOIN LATERAL work_plan_current_acceptance(e.prerequisite_id) a
		WHERE e.item_id=$2`, attemptID, itemID); err != nil {
		return err
	}
	ready, err := workPlanStartAllowedTx(ctx, tx, task.ID, attemptID)
	if err == nil && !ready {
		return ErrNoQueuedAgentTask
	}
	return err
}

func (s *PostgresStore) loadWorkPlanAttemptDependencies(ctx context.Context, attemptID uuid.UUID) ([]domain.WorkPlanPrerequisite, error) {
	rows, err := s.pool.Query(ctx, `SELECT i.item_key,i.provider,i.repository,d.head_sha,d.request_url
		FROM work_plan_attempt_dependencies d JOIN work_plan_items i ON i.id=d.prerequisite_id
		WHERE d.attempt_id=$1 ORDER BY i.item_key`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var evidence []domain.WorkPlanPrerequisite
	for rows.Next() {
		var p domain.WorkPlanPrerequisite
		if err = rows.Scan(&p.ItemKey, &p.Provider, &p.Repository, &p.HeadSHA, &p.RequestURL); err != nil {
			return nil, err
		}
		evidence = append(evidence, p)
	}
	return evidence, rows.Err()
}

const executionDisabledSQL = `EXISTS(SELECT 1 FROM agent_tasks task JOIN agent_task_policies policy
 ON policy.tenant_id=task.tenant_id AND policy.provider=task.provider AND policy.api_base_url=task.api_base_url AND policy.repository=task.repository
 WHERE task.id=$1 AND policy.mode='disabled')`

func workPlanStartAllowedTx(ctx context.Context, tx pgx.Tx, taskID, attemptID uuid.UUID) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `SELECT NOT `+executionDisabledSQL+` AND NOT EXISTS (
		SELECT 1 FROM agent_tasks t JOIN agent_tasks root ON root.tenant_id=t.tenant_id AND root.execution_branch=t.execution_branch
		JOIN work_plan_items i ON i.agent_task_id=root.id JOIN work_plans p ON p.id=i.plan_id
		WHERE t.id=$1 AND (p.state<>'approved' OR p.draft ? 'aggregate'
		  OR EXISTS (
			SELECT 1 FROM work_plan_edges e
			LEFT JOIN LATERAL work_plan_current_acceptance(e.prerequisite_id) a ON TRUE
			LEFT JOIN work_plan_attempt_dependencies d ON d.prerequisite_id=e.prerequisite_id AND d.attempt_id=$2
			WHERE e.item_id=i.id AND (d.attempt_id IS NULL OR a.accepted_attempt_id IS DISTINCT FROM d.upstream_attempt_id
			  OR a.accepted_head_sha IS DISTINCT FROM d.head_sha OR a.request_url IS DISTINCT FROM d.request_url)
		)))`, taskID, attemptID).Scan(&ready)
	return ready, err
}

func workPlanOwnsIssueTx(ctx context.Context, tx pgx.Tx, tenant, installation uuid.UUID, repository string, number int) (bool, error) {
	var controlled bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
		WHERE p.tenant_id=$1 AND i.installation_id=$2 AND i.repository=$3 AND i.issue_number=$4)`,
		tenant, installation, repository, number).Scan(&controlled)
	return controlled, err
}

func checkWorkPlanIssueAdmissionTx(ctx context.Context, tx pgx.Tx, task domain.AgentTask, body string) error {
	if !strings.Contains(body, domain.WorkPlanMarkerPrefix) {
		return nil
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM work_plan_items WHERE agent_task_id=$1 AND issue_state='published' AND issue_number=$2
		AND installation_id=$3 AND provider=$4 AND api_base_url=$5 AND repository=$6`,
		task.ID, task.OriginNumber, task.InstallationID, task.Provider, task.APIBaseURL, task.Repository).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidAgentTask
	}
	if err != nil {
		return fmt.Errorf("verify Work Plan Issue binding: %w", err)
	}
	if !strings.HasSuffix(strings.TrimSpace(body), domain.WorkPlanIssueMarker(id)) {
		return ErrInvalidAgentTask
	}
	return nil
}
