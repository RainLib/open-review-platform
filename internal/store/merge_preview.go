package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Preview leases are separate from the write ledger. Rechecking a review
// cannot renew or manufacture authorization, or reset an uncertain mutation.
func (s *PostgresStore) NextMergePreview(ctx context.Context, scope AgentMergeScope) (*AgentWorkflowTarget, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if pending, e := reconcileTargetTx(ctx, tx, scope); e != nil {
		return nil, e
	} else if pending != nil {
		return pending, tx.Commit(ctx)
	}
	var task, attempt, run uuid.UUID
	var revision int
	err = tx.QueryRow(ctx, `SELECT t.id,a.attempt_id,a.review_run_id,t.policy_revision FROM agent_task_acceptances a JOIN agent_tasks t ON t.id=a.task_id
 LEFT JOIN agent_merge_previews x ON x.attempt_id=a.attempt_id
 WHERE a.state='awaiting_acceptance' AND a.decision='' AND a.review_run_id IS NOT NULL AND t.workflow->>'auto_merge_low_risk'='true'
 AND (x.id IS NULL OR (x.started_at IS NULL AND x.outcome<>'merged' AND (x.review_run_id<>a.review_run_id
 OR (x.checked_at<now()-interval '90 seconds' AND (x.approved_by IS NULL OR x.expires_at<=now() OR x.revoked_at IS NOT NULL)))))
 AND NOT EXISTS(SELECT FROM agent_merge_ledger l WHERE l.attempt_id=a.attempt_id AND (l.worker_id IS NOT NULL OR l.state='merged'))
 AND `+agentMergeScopeSQL+` ORDER BY x.checked_at NULLS FIRST,t.id LIMIT 1 FOR UPDATE OF t SKIP LOCKED`, scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections).Scan(&task, &attempt, &run, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoQueuedAgentTask
	}
	if err != nil {
		return nil, err
	}
	var risk *domain.MergeRiskDecision
	t, err := mergeEvidenceTx(ctx, tx, task, attempt, run, &risk)
	state := "observing"
	var authority []byte
	if errors.Is(err, ErrConflict) || errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrInvalidAgentTaskPlan) {
		state = "policy_hold"
		t = nil
	} else if err != nil {
		return nil, err
	} else {
		authority, err = json.Marshal(mergeAuthority(*t))
		if err != nil {
			return nil, err
		}
	}
	id := uuid.New()
	_, err = tx.Exec(ctx, `INSERT INTO agent_merge_previews(attempt_id,task_id,review_run_id,id,checked_at,outcome,authority,policy_revision,risk)
 VALUES($1,$2,$3,$4,now(),$5,$6,$7,$8) ON CONFLICT(attempt_id) DO UPDATE SET id=excluded.id,review_run_id=excluded.review_run_id,
 checked_at=now(),outcome=excluded.outcome,authority=excluded.authority,policy_revision=excluded.policy_revision,
 approved_by=NULL,approval_id=NULL,expires_at=NULL,revoked_at=NULL,result_sha=NULL,rule_grant=false,risk=excluded.risk`, attempt, task, run, id, state, authority, revision, risk)
	if err != nil {
		return nil, err
	}
	if t != nil {
		t.PreviewID = id
	}
	return t, tx.Commit(ctx)
}

func (s *PostgresStore) FinishMergePreview(ctx context.Context, t AgentWorkflowTarget, state, sha string) error {
	switch state {
	case "eligible", "blocked", "draft", "retry", "ready":
		if sha != "" {
			return ErrConflict
		}
	case "merged":
		if !mergeCommitSHA.MatchString(sha) {
			return ErrConflict
		}
	default:
		return ErrConflict
	}
	if t.MergeAction == "reconcile" {
		if state != "merged" {
			return nil
		}
		return s.confirmLateMerge(ctx, t, sha)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE agent_merge_previews SET outcome=$3,result_sha=$4 WHERE id=$1 AND attempt_id=$2 AND outcome='observing' AND checked_at>now()-interval '90 seconds'`, t.PreviewID, t.Attempt.ID, state, sha)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

func mergeDecisionTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) error {
	if in.Action == "revoke_merge" {
		tag, err := tx.Exec(ctx, `UPDATE agent_merge_previews SET revoked_at=coalesce(revoked_at,now()),rule_paused=true WHERE id=$1 AND task_id=$2 AND (approved_by IS NOT NULL OR risk IS NOT NULL)`, in.PermitID, task)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
		return nil
	}
	return grantMergeTx(ctx, tx, actor, task, in, false)
}

func grantMergeTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction, rule bool) error {
	var attempt, run uuid.UUID
	err := tx.QueryRow(ctx, `SELECT attempt_id,review_run_id FROM agent_merge_previews WHERE task_id=$1 AND id=$2`, task, in.PermitID).Scan(&attempt, &run)
	if err != nil {
		return sessionError(err)
	}
	t, err := mergeEvidenceTx(ctx, tx, task, attempt, run, nil)
	if err != nil {
		return sessionError(err)
	}
	if t.Job.HeadSHA != in.Digest || actor == t.Task.RequestedBy {
		return ErrConflict
	}
	raw, err := json.Marshal(mergeAuthority(*t))
	if err != nil {
		return err
	}
	outcome := "eligible"
	if in.Action == "approve_ready" {
		outcome = "draft"
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_merge_previews SET approved_by=$3,approval_id=$4,expires_at=now()+interval '5 minutes',rule_grant=$8
 WHERE id=$1 AND task_id=$2 AND outcome=$5 AND authority=$6::jsonb AND checked_at>now()-interval '2 minutes'
 AND started_at IS NULL AND revoked_at IS NULL AND approved_by IS NULL AND (NOT $8 OR NOT rule_paused)
 AND NOT EXISTS(SELECT FROM agent_merge_ledger l WHERE l.attempt_id=$7 AND (l.worker_id IS NOT NULL OR l.state IN ('needs_attention','merged')))`,
		in.PermitID, task, actor, in.RequestID, outcome, raw, attempt, rule)
	if err != nil {
		return sessionError(err)
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

func mergeTargetTx(ctx context.Context, tx pgx.Tx, task, attempt, run uuid.UUID) (*AgentWorkflowTarget, error) {
	t, err := mergeEvidenceTx(ctx, tx, task, attempt, run, nil)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(mergeAuthority(*t))
	if err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `SELECT x.id,x.outcome FROM agent_merge_previews x JOIN memberships m ON m.subject=x.approved_by AND m.tenant_id=$4 AND m.active AND m.role IN ('owner','admin')
 WHERE x.task_id=$1 AND x.attempt_id=$2 AND x.review_run_id=$3 AND x.revoked_at IS NULL AND x.expires_at>clock_timestamp()
 AND x.authority=$5::jsonb AND x.policy_revision=$6 AND x.outcome IN ('eligible','draft')
 AND (NOT x.rule_grant OR (NOT x.rule_paused AND m.role='owner' AND EXISTS(
 SELECT FROM agent_tasks t JOIN agent_task_policies p ON p.tenant_id=t.tenant_id AND p.provider=t.provider AND p.api_base_url=t.api_base_url AND p.repository=t.repository
 WHERE t.id=x.task_id AND p.updated_by=x.approved_by AND `+ruleAuthoritySQL+`))) FOR SHARE OF x,m`, task, attempt, run, t.Task.TenantID, raw, t.Task.PolicyRevision).Scan(&t.PreviewID, &t.MergeAction)
	if err != nil {
		return nil, sessionError(err)
	}
	return t, nil
}

// Reconcile only the immutable change identified before a mutation. Even if
// approval has expired, a confirmed merge is a fact. Late observations never
// renew the lease, authorize another mutation or sign off requirements.
func reconcileTargetTx(ctx context.Context, tx pgx.Tx, scope AgentMergeScope) (*AgentWorkflowTarget, error) {
	var a agentMergeAuthority
	var task, attempt, preview uuid.UUID
	var slug, ref string
	err := tx.QueryRow(ctx, `SELECT x.id,x.task_id,x.attempt_id,x.authority,tenant.slug,i.credential_ref
 FROM agent_merge_previews x JOIN agent_merge_ledger l ON x.attempt_id=l.attempt_id AND l.task_id=x.task_id
 JOIN agent_tasks t ON t.id=x.task_id JOIN tenants tenant ON tenant.id=t.tenant_id
 JOIN provider_installations i ON i.id=t.installation_id AND i.tenant_id=t.tenant_id AND i.provider=t.provider AND i.api_base_url=t.api_base_url
 AND i.active AND i.verification_state='verified' AND i.external_id=x.authority->>'InstallationExternalID'
 JOIN provider_repository_inventory inv ON inv.installation_id=i.id AND inv.name=t.repository AND inv.external_id=x.authority->>'RepositoryID' AND NOT inv.archived
 WHERE x.started_at IS NOT NULL AND x.started_at>now()-interval '24 hours' AND x.checked_at<now()-interval '1 minute'
 AND x.authority=l.authorized_target AND x.outcome='eligible' AND l.state<>'merged' AND (l.worker_id IS NULL OR l.locked_until<now())
 AND `+agentMergeScopeSQL+` ORDER BY x.checked_at LIMIT 1 FOR UPDATE OF x SKIP LOCKED`, scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections).Scan(&preview, &task, &attempt, &a, &slug, &ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := &AgentWorkflowTarget{PreviewID: preview, RepositoryID: a.RepositoryID, MergeAction: "reconcile", RequireDraftOwnership: true}
	t.Task, err = scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=$1`, task))
	if err != nil {
		return nil, err
	}
	t.Attempt, err = scanAgentTaskAttempt(tx.QueryRow(ctx, `SELECT `+agentTaskAttemptColumns+` FROM agent_task_attempts WHERE id=$1 AND task_id=$2`, attempt, task))
	if err != nil {
		return nil, err
	}
	t.Acceptance = domain.AgentTaskAcceptance{TaskID: task, AttemptID: attempt, HeadSHA: a.HeadSHA}
	t.Job = domain.ReviewJob{ID: a.JobID, TenantID: a.TenantID, TenantSlug: slug, InstallationID: a.InstallationID, InstallationExternalID: a.InstallationExternalID, CredentialRef: ref, Provider: a.Provider, APIBaseURL: a.APIBaseURL, Repository: a.Repository, ReviewNumber: a.ReviewNumber, HeadRef: a.HeadRef, BaseRef: a.BaseRef, HeadSHA: a.HeadSHA, BaseSHA: a.BaseSHA}
	_, err = tx.Exec(ctx, `UPDATE agent_merge_previews SET checked_at=now() WHERE id=$1`, preview)
	return t, err
}

func (s *PostgresStore) confirmLateMerge(ctx context.Context, t AgentWorkflowTarget, sha string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	raw, err := json.Marshal(mergeAuthority(t))
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_merge_ledger SET state='merged',provider_sha=$3,worker_id=NULL,locked_until=NULL,updated_at=now()
 WHERE task_id=$1 AND attempt_id=$2 AND authorized_target=$4::jsonb AND state<>'merged' AND (worker_id IS NULL OR locked_until<now())`, t.Task.ID, t.Attempt.ID, sha, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	tag, err = tx.Exec(ctx, `UPDATE agent_merge_previews SET outcome='merged',result_sha=$2 WHERE id=$1 AND authority=$3::jsonb AND started_at IS NOT NULL`, t.PreviewID, sha, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,'agent:merge-monitor','agent_task.merge_reconciled',$2,jsonb_build_object('head_sha',$3::text,'provider_sha',$4::text,'acceptance_promoted',false))`, t.Task.TenantID, t.Task.ID.String(), t.Job.HeadSHA, sha)
	if err != nil {
		return err
	}
	if err = queueAggregateStatusForTask(ctx, tx, t.Task, "reconciled:"+sha); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
