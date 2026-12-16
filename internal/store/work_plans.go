package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrInvalidWorkPlan = errors.New("invalid work plan")

type workPlanRepo struct {
	Provider                           domain.Provider
	APIBase, ExternalID, CredentialRef string
	RepositoryID                       string
}

// DecideWorkPlanItem keeps the published node immutable and serializes decisions
// with admission and provider delivery through the item row lock.
func (s *PostgresStore) DecideWorkPlanItem(ctx context.Context, actor, slug string, planID, itemID uuid.UUID, in domain.WorkPlanDecision) error {
	if in.RequestID == uuid.Nil || in.Revision < 0 || len(in.PlanSHA) != 64 || (in.Handling != "human" && in.Handling != "automation" && in.Handling != "returned") || len(in.Reason) > 2000 || (in.Handling == "returned" && strings.TrimSpace(in.Reason) == "") {
		return ErrInvalidWorkPlan
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return err
	}
	if !workPlanOwner(role) {
		return ErrForbidden
	}
	var node domain.WorkPlanItemInput
	var sha, state, handling string
	var revision int
	var admitted *uuid.UUID
	var admittedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT i.node,p.plan_sha256,i.issue_state,i.decision_revision,i.decision_handling,i.agent_task_id,i.admitted_at FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id WHERE i.id=$1 AND p.id=$2 AND p.tenant_id=$3 AND p.state='approved' AND NOT (p.draft ? 'aggregate') FOR UPDATE OF i`, itemID, planID, tenant).Scan(&node, &sha, &state, &revision, &handling, &admitted, &admittedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	selected := in.AssigneeID
	if in.Handling == "human" && selected == "" {
		selected = node.AssigneeID
	}
	if in.Handling != "human" && selected != "" {
		return ErrInvalidWorkPlan
	}
	if _, err = (domain.WorkPlanItemInput{AssigneeID: selected}).ProviderAssigneeID(); err != nil {
		return ErrInvalidWorkPlan
	}
	var same bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_item_decisions WHERE item_id=$1 AND request_id=$2 AND revision=$3 AND plan_sha256=$4 AND handling=$5 AND reason=$6 AND actor=$7 AND assignee_id=$8)`, itemID, in.RequestID, in.Revision+1, in.PlanSHA, in.Handling, in.Reason, actor, selected).Scan(&same)
	if err != nil {
		return err
	}
	if same {
		return tx.Commit(ctx)
	}
	var used bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_item_decisions WHERE item_id=$1 AND request_id=$2)`, itemID, in.RequestID).Scan(&used); err != nil {
		return err
	}
	if used || node.Handling != "triage" || sha != in.PlanSHA || revision != in.Revision || state != "published" || admitted != nil || admittedAt != nil {
		return ErrConflict
	}
	if in.Handling == "automation" {
		node.Handling = in.Handling
		if _, err = resolveWorkPlanRepoTx(ctx, tx, tenant, node, true); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO work_plan_item_decisions(item_id,request_id,revision,plan_sha256,handling,reason,actor,assignee_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, itemID, in.RequestID, revision+1, sha, in.Handling, in.Reason, actor, selected); err != nil {
		return err
	}
	// The selected account remains pending until the provider confirms it on
	// the exact open Issue; its decision revision does not alter the plan hash.
	code := ""
	if in.Handling == "human" {
		code = "provider_assignee_unconfirmed"
	}
	var generation int
	if err = tx.QueryRow(ctx, `UPDATE work_plan_items SET decision_revision=$2,decision_handling=$3,decision_reason=$4,decision_actor=$5,dispatch_by=$5,error_code=$6,generation=generation+1,decision_assignee_id=$7,confirmed_assignee_id='' WHERE id=$1 RETURNING generation`, itemID, revision+1, in.Handling, in.Reason, actor, code, selected).Scan(&generation); err != nil {
		return err
	}
	if in.Handling != "returned" {
		if _, err = tx.Exec(ctx, `INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload) VALUES('work_plan_item',$1,$2,'work-plan-issue:'||$1::uuid::text||':'||$3::int,jsonb_build_object('item_id',$1::uuid::text,'generation',$3::int))`, itemID, domain.WorkPlanIssueTopic, generation); err != nil {
			return err
		}
	}
	if err = queueWorkPlanAggregateStatus(ctx, tx, planID, "routing:"+in.RequestID.String()); err != nil {
		return err
	}
	if err = auditWorkPlan(ctx, tx, tenant, actor, planID, "triage_decision", itemID.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func resolveWorkPlanRepoTx(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, input domain.WorkPlanItemInput, checkPolicy bool) (workPlanRepo, error) {
	var r workPlanRepo
	var scope string
	err := tx.QueryRow(ctx, `SELECT provider,api_base_url,external_id,credential_ref,repository_scope
		FROM provider_installations WHERE id=$1 AND tenant_id=$2 AND active AND verification_state='verified' FOR SHARE`,
		input.InstallationID, tenant).Scan(&r.Provider, &r.APIBase, &r.ExternalID, &r.CredentialRef, &scope)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	repo := identity.RepositoryIdentity{Provider: r.Provider, APIBaseURL: r.APIBase, Repository: input.Repository}
	if !repo.Valid() || !repositoryScopeAllows(scope, input.Repository) {
		return r, ErrForbidden
	}
	// A repository name may be reused after a project is transferred. Pin
	// the inventory's immutable provider ID as well as the exact route.
	err = tx.QueryRow(ctx, `SELECT external_id FROM provider_repository_inventory
		WHERE installation_id=$1 AND name=$2 AND NOT archived FOR SHARE`, input.InstallationID, input.Repository).Scan(&r.RepositoryID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.RepositoryID == "") {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if checkPolicy {
		// Refuse an ambiguous routing before any provider-side Issue creation.
		var routes int
		rows, err := tx.Query(ctx, `SELECT repository_scope FROM provider_installations WHERE tenant_id=$1 AND provider=$2 AND api_base_url=$3
			AND active AND verification_state IN ('legacy','verified') ORDER BY id FOR SHARE`, tenant, r.Provider, r.APIBase)
		if err != nil {
			return r, err
		}
		for rows.Next() {
			var other string
			if err = rows.Scan(&other); err != nil {
				rows.Close()
				return r, err
			}
			if repositoryScopeAllows(other, input.Repository) {
				routes++
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return r, err
		}
		if routes != 1 {
			return r, ErrConflict
		}
		if input.HumanHandled() || input.Handling == "triage" {
			// Publishing an undecided Issue only needs an authorized, unambiguous Issue route.
			return r, nil
		}
		var mode string
		var workflow domain.AgentWorkflowPolicy
		err = tx.QueryRow(ctx, `SELECT mode,workflow FROM agent_task_policies
			WHERE tenant_id=$1 AND provider=$2 AND api_base_url=$3 AND repository=$4 FOR SHARE`,
			tenant, r.Provider, r.APIBase, input.Repository).Scan(&mode, &workflow)
		if errors.Is(err, pgx.ErrNoRows) {
			return r, ErrAgentTaskDisabled
		}
		if err != nil {
			return r, err
		}
		if mode != "manual" || !workflow.Enabled || !workflow.Valid() || !workflow.RequireCriterionEvidence || len(workflow.RequiredChecks) == 0 {
			return r, ErrAgentTaskDisabled
		}
	}
	return r, nil
}

func workPlanOwner(role string) bool { return role == "owner" || role == "admin" }

func normalizedPlan(input domain.WorkPlanDraft) (domain.WorkPlanDraft, error) {
	normalized, err := domain.NormalizeWorkPlan(input)
	if err != nil {
		return normalized, fmt.Errorf("%w: %s", ErrInvalidWorkPlan, err)
	}
	return normalized, nil
}

func (s *PostgresStore) CreateWorkPlan(ctx context.Context, actor, slug string, input domain.WorkPlanDraft) (domain.WorkPlanDetail, error) {
	draft, err := normalizedPlan(input)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	raw, _ := json.Marshal(draft)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if !canManageAgentTasks(role) {
		return domain.WorkPlanDetail{}, ErrForbidden
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO work_plans(tenant_id,idempotency_key,draft,plan_sha256,requested_by)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant_id,idempotency_key) DO NOTHING RETURNING id`,
		tenant, draft.IdempotencyKey, raw, draft.SHA256(), actor).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		var sha, owner string
		if err = tx.QueryRow(ctx, `SELECT id,plan_sha256,requested_by FROM work_plans WHERE tenant_id=$1 AND idempotency_key=$2`,
			tenant, draft.IdempotencyKey).Scan(&id, &sha, &owner); err != nil {
			return domain.WorkPlanDetail{}, err
		}
		if sha != draft.SHA256() || owner != actor {
			return domain.WorkPlanDetail{}, ErrConflict
		}
	} else if err != nil {
		return domain.WorkPlanDetail{}, err
	} else {
		if err = insertWorkPlanItems(ctx, tx, tenant, id, draft.Items); err != nil {
			return domain.WorkPlanDetail{}, err
		}
		if err = saveWorkPlanAggregateTx(ctx, tx, tenant, id, draft.ParentIssue); err != nil {
			return domain.WorkPlanDetail{}, err
		}
		if err = auditWorkPlan(ctx, tx, tenant, actor, id, "created", draft.SHA256()); err != nil {
			return domain.WorkPlanDetail{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	return s.GetWorkPlan(ctx, actor, slug, id)
}

func insertWorkPlanItems(ctx context.Context, tx pgx.Tx, tenant, planID uuid.UUID, nodes []domain.WorkPlanItemInput) error {
	var boundary plannerBoundary
	keys := make(map[string]uuid.UUID, len(nodes))
	for position, node := range nodes {
		repo, err := resolveWorkPlanRepoTx(ctx, tx, tenant, node, false)
		if err != nil {
			return fmt.Errorf("item %s target: %w", node.Key, err)
		}
		id := uuid.New()
		if err := boundary.check(ctx, tx, tenant, node.Repository, repo); err != nil {
			return err
		}
		if err := checkPlannerEvidence(ctx, tx, tenant, node, repo); err != nil {
			return fmt.Errorf("item %s plan evidence: %w", node.Key, err)
		}
		keys[node.Key] = id
		raw, _ := json.Marshal(node)
		_, err = tx.Exec(ctx, `INSERT INTO work_plan_items(id,plan_id,item_key,position,node,installation_id,provider,api_base_url,repository,provider_repository_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, id, planID, node.Key, position, raw, node.InstallationID, repo.Provider, repo.APIBase, node.Repository, repo.RepositoryID)
		if err != nil {
			return err
		}
	}
	for _, node := range nodes {
		for _, dep := range node.DependsOn {
			if _, err := tx.Exec(ctx, `INSERT INTO work_plan_edges(plan_id,item_id,prerequisite_id) VALUES($1,$2,$3)`, planID, keys[node.Key], keys[dep]); err != nil {
				return err
			}
		}
	}
	return nil
}

func auditWorkPlan(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, planID uuid.UUID, kind, value string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
		VALUES($1,$2,$3,$4,jsonb_build_object('reference',$5::text))`, tenant, actor, "work_plan."+kind, planID.String(), value)
	return err
}

func (s *PostgresStore) EditWorkPlan(ctx context.Context, actor, slug string, planID uuid.UUID, input domain.WorkPlanEdit) (domain.WorkPlanDetail, error) {
	draft, err := normalizedPlan(input.Draft)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if input.Revision < 1 {
		return domain.WorkPlanDetail{}, ErrInvalidWorkPlan
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	var rowKey uuid.UUID
	var state, owner string
	var version int
	err = tx.QueryRow(ctx, `SELECT idempotency_key,state,requested_by,revision FROM work_plans WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, planID, tenant).Scan(&rowKey, &state, &owner, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkPlanDetail{}, ErrNotFound
	}
	if err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if !canManageAgentTasks(role) || (!workPlanOwner(role) && owner != actor) {
		return domain.WorkPlanDetail{}, ErrForbidden
	}
	if rowKey != draft.IdempotencyKey || version != input.Revision || state != "draft" {
		return domain.WorkPlanDetail{}, ErrConflict
	}
	raw, _ := json.Marshal(draft)
	if _, err = tx.Exec(ctx, `DELETE FROM work_plan_items WHERE plan_id=$1`, planID); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if err = insertWorkPlanItems(ctx, tx, tenant, planID, draft.Items); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM work_plan_aggregates WHERE plan_id=$1`, planID); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if err = saveWorkPlanAggregateTx(ctx, tx, tenant, planID, draft.ParentIssue); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE work_plans SET draft=$2,plan_sha256=$3,revision=revision+1,updated_at=now() WHERE id=$1`, planID, raw, draft.SHA256()); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if err = auditWorkPlan(ctx, tx, tenant, actor, planID, "edited", draft.SHA256()); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.WorkPlanDetail{}, err
	}
	return s.GetWorkPlan(ctx, actor, slug, planID)
}

func (s *PostgresStore) ListWorkPlans(ctx context.Context, actor, slug string) ([]domain.WorkPlanSummary, error) {
	tenant, _, err := s.authorizedTenant(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,draft->>'title',state,revision,requested_by,created_at
		FROM work_plans WHERE tenant_id=$1 ORDER BY created_at DESC,id DESC LIMIT 50`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := []domain.WorkPlanSummary{}
	for rows.Next() {
		var p domain.WorkPlanSummary
		if err := rows.Scan(&p.ID, &p.Title, &p.State, &p.Revision, &p.CreatedBy, &p.CreatedAt); err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

func (s *PostgresStore) GetWorkPlan(ctx context.Context, actor, slug string, planID uuid.UUID) (domain.WorkPlanDetail, error) {
	var d domain.WorkPlanDetail
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return d, err
	}
	defer tx.Rollback(ctx)
	// Read the plan, receipts and dependencies at the same snapshot.
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return d, err
	}
	err = tx.QueryRow(ctx, `SELECT id,draft,state,revision,requested_by,created_at,plan_sha256,approved_by FROM work_plans WHERE id=$1 AND tenant_id=$2`, planID, tenant).
		Scan(&d.ID, &d.Draft, &d.State, &d.Revision, &d.CreatedBy, &d.CreatedAt, &d.PlanSHA, &d.ApprovedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	d.Title = d.Draft.Title
	d.RetiredSharedExecution = d.Draft.Aggregate != nil
	if d.Draft.ParentIssue != nil || d.RetiredSharedExecution {
		err = tx.QueryRow(ctx, `SELECT a.source,(SELECT evidence FROM work_plan_aggregate_proofs WHERE plan_id=a.plan_id
			ORDER BY created_at DESC,proof_sha DESC LIMIT 1) FROM work_plan_aggregates a WHERE a.plan_id=$1`, planID).
			Scan(&d.AggregateSource, &d.JointVerification)
		if err != nil {
			return d, err
		}
	}
	d.CanEdit = d.State == "draft" && canManageAgentTasks(role) && (workPlanOwner(role) || d.CreatedBy == actor)
	d.CanApprove = d.State == "draft" && !d.RetiredSharedExecution && workPlanOwner(role)
	d.CanRetry = d.State == "approved" && !d.RetiredSharedExecution && workPlanOwner(role)
	rows, err := tx.Query(ctx, `SELECT i.id,i.node,i.provider,i.api_base_url,i.issue_state,COALESCE(i.issue_number,0),i.issue_url,
		COALESCE(latest.id,i.agent_task_id),CASE WHEN i.admitted_at IS NOT NULL AND i.agent_task_id IS NULL THEN 'task_record_unavailable' ELSE COALESCE(latest.state,'') END,
		COALESCE(draft.pull_request_url,''),COALESCE(draft.head_sha,''),
		CASE WHEN a.state='accepted' AND NOT work_plan_item_accepted(i.id) THEN 'stale_acceptance' ELSE COALESCE(a.state,'') END,work_plan_item_ready(i.id),
		ARRAY(SELECT prerequisite.item_key FROM work_plan_edges e JOIN work_plan_items prerequisite ON prerequisite.id=e.prerequisite_id
			WHERE e.plan_id=i.plan_id AND e.item_id=i.id AND NOT work_plan_item_accepted(e.prerequisite_id) ORDER BY prerequisite.position),
		i.error_code,i.decision_revision,i.decision_handling,i.decision_reason,i.decision_actor,i.decision_assignee_id,i.confirmed_assignee_id,
 h.receipt || jsonb_build_object('url',h.request_url,'review_run_id',h.review_run_id,'actor',h.actor,'current_review',h.current_review)
 FROM work_plan_items i LEFT JOIN work_plan_human_current h ON h.item_id=i.id LEFT JOIN agent_tasks root ON root.id=i.agent_task_id
		LEFT JOIN LATERAL (SELECT t.id,t.state FROM agent_tasks t WHERE t.tenant_id=root.tenant_id AND t.execution_branch=root.execution_branch
			ORDER BY t.created_at DESC,t.id DESC LIMIT 1) latest ON TRUE
		LEFT JOIN LATERAL (SELECT att.pull_request_url,att.head_sha FROM agent_task_attempts att JOIN agent_tasks t ON t.id=att.task_id
			WHERE t.tenant_id=root.tenant_id AND t.execution_branch=root.execution_branch AND att.state='succeeded' AND att.pull_request_url<>''
			ORDER BY att.finished_at DESC,att.id DESC LIMIT 1) draft ON TRUE
		LEFT JOIN agent_task_acceptances a ON a.task_id=latest.id
		WHERE i.plan_id=$1 ORDER BY i.position`, planID)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	d.Items = []domain.WorkPlanItem{}
	for rows.Next() {
		var i domain.WorkPlanItem
		if err = rows.Scan(&i.ID, &i.Node, &i.Provider, &i.APIBaseURL, &i.IssueState, &i.IssueNumber, &i.IssueURL, &i.AgentTaskID, &i.AgentTaskState, &i.DraftURL, &i.DraftHeadSHA, &i.AcceptanceState, &i.DependenciesReady, &i.BlockedBy, &i.ErrorCode, &i.DecisionRevision, &i.DecisionHandling, &i.DecisionReason, &i.DecisionActor, &i.DecisionAssigneeID, &i.ConfirmedAssigneeID, &i.HumanDelivery); err != nil {
			return d, err
		}
		d.Items = append(d.Items, i)
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	return d, tx.Commit(ctx)
}

func (s *PostgresStore) ApproveWorkPlan(ctx context.Context, actor, slug string, planID uuid.UUID, input domain.WorkPlanApproval) (domain.WorkPlanDetail, error) {
	var d domain.WorkPlanDetail
	if input.Revision < 1 || len(input.PlanSHA) != 64 {
		return d, ErrInvalidWorkPlan
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return d, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return d, err
	}
	if !workPlanOwner(role) {
		return d, ErrForbidden
	}
	var draft domain.WorkPlanDraft
	var state, sha string
	var revision int
	err = tx.QueryRow(ctx, `SELECT draft,state,plan_sha256,revision FROM work_plans WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, planID, tenant).Scan(&draft, &state, &sha, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	if state == "approved" && sha == input.PlanSHA && revision == input.Revision+1 {
		if err = tx.Commit(ctx); err != nil {
			return d, err
		}
		return s.GetWorkPlan(ctx, actor, slug, planID)
	}
	if state != "draft" || sha != input.PlanSHA || revision != input.Revision || draft.SHA256() != sha {
		return d, ErrConflict
	}
	if draft.Aggregate != nil {
		return d, fmt.Errorf("%w: shared multi-repository execution was retired", ErrInvalidWorkPlan)
	}
	var boundary plannerBoundary
	for _, n := range draft.Items {
		repo, err := resolveWorkPlanRepoTx(ctx, tx, tenant, n, true)
		if err != nil {
			return d, fmt.Errorf("item %s target: %w", n.Key, err)
		}
		if err := boundary.check(ctx, tx, tenant, n.Repository, repo); err != nil {
			return d, err
		}
		if err := checkPlannerEvidence(ctx, tx, tenant, n, repo); err != nil {
			return d, err
		}
		var same bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM work_plan_items WHERE plan_id=$1 AND item_key=$2 AND provider=$3 AND api_base_url=$4 AND installation_id=$5 AND repository=$6 AND provider_repository_id=$7)`,
			planID, n.Key, repo.Provider, repo.APIBase, n.InstallationID, n.Repository, repo.RepositoryID).Scan(&same); err != nil {
			return d, err
		}
		if !same {
			return d, ErrConflict
		}
	}
	if err = validateWorkPlanAggregateApproval(ctx, tx, tenant, planID, draft.ParentIssue); err != nil {
		return d, err
	}
	if err = s.verifyParent(ctx, tx, planID); err != nil {
		return d, err
	}
	if _, err = tx.Exec(ctx, `UPDATE work_plans SET state='approved',approved_by=$2,approved_at=now(),revision=revision+1,updated_at=now() WHERE id=$1`, planID, actor); err != nil {
		return d, err
	}
	if _, err = tx.Exec(ctx, `WITH ready AS (
		UPDATE work_plan_items SET issue_state='queued' WHERE plan_id=$1 AND issue_state='unpublished' RETURNING id,generation
	) INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
	SELECT 'work_plan_item',id,$2,'work-plan-issue:'||id::text||':'||generation,
		jsonb_build_object('item_id',id::text,'generation',generation) FROM ready`, planID, domain.WorkPlanIssueTopic); err != nil {
		return d, err
	}
	if err = queueWorkPlanAggregateStatus(ctx, tx, planID, "approved"); err != nil {
		return d, err
	}
	if err = auditWorkPlan(ctx, tx, tenant, actor, planID, "approved", sha); err != nil {
		return d, err
	}
	if err = tx.Commit(ctx); err != nil {
		return d, err
	}
	return s.GetWorkPlan(ctx, actor, slug, planID)
}

func (s *PostgresStore) RetryWorkPlanItem(ctx context.Context, actor, slug string, planID, itemID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return err
	}
	if !workPlanOwner(role) {
		return ErrForbidden
	}
	var generation int
	err = tx.QueryRow(ctx, `UPDATE work_plan_items i SET generation=i.generation+1,error_code='',consumer_seen_at=NULL,
		issue_state=CASE WHEN i.issue_number IS NULL THEN 'queued' ELSE 'published' END
		FROM work_plans p WHERE p.id=i.plan_id AND p.id=$1 AND p.tenant_id=$2 AND p.state='approved' AND NOT (p.draft ? 'aggregate') AND i.id=$3 AND i.admitted_at IS NULL
			AND (i.issue_state='failed' OR (i.issue_state='published' AND i.error_code<>'') OR
 (i.issue_state='queued' AND EXISTS(SELECT FROM outbox_messages o WHERE o.aggregate_type='work_plan_item' AND o.aggregate_id=i.id
 AND o.payload->>'generation'=i.generation::text AND o.published_at<now()-interval '2 minutes')))
		RETURNING i.generation`, planID, tenant, itemID).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	// Retain the original approval separately. A retry records the current
	// authorized operator so an expired original membership can be recovered.
	if _, err = tx.Exec(ctx, `UPDATE work_plan_items SET dispatch_by=$2 WHERE id=$1`, itemID, actor); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload)
		VALUES('work_plan_item',$1,$2,'work-plan-issue:'||$1::uuid::text||':'||$3::int,jsonb_build_object('item_id',$1::uuid::text,'generation',$3::int))`,
		itemID, domain.WorkPlanIssueTopic, generation); err != nil {
		return err
	}
	if err = auditWorkPlan(ctx, tx, tenant, actor, planID, "issue_retry", itemID.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
