package store

import (
	"context"
	"errors"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Shared by policy issuance, claim, and the last transactional check before
// each provider mutation. Never extend a standing grant to a different task
// snapshot, a manually supplied PR, or an unapproved draft transition.
const ruleAuthoritySQL = `t.origin_kind='issue' AND t.requested_by<>p.updated_by AND p.mode='manual'
 AND p.revision=t.policy_revision AND p.revision=x.policy_revision AND p.workflow=t.workflow
 AND t.workflow#>>'{merge_rules,automatic}'='true'
 AND t.workflow#>>'{merge_rules,target_branch}'=x.authority->>'BaseRef'
 AND x.risk->>'level'='low'
 AND (x.outcome='eligible' OR (x.outcome='draft' AND t.workflow#>>'{merge_rules,promote_drafts}'='true'))`

// Only the scoped write worker may consume an owner's explicit opt-in.
// A read-only preview never mints a grant. Ready and merge require separate
// provider observations, grants, and idempotency boundaries.
func grantNextRuleTx(ctx context.Context, tx pgx.Tx, scope AgentMergeScope) error {
	var task uuid.UUID
	var owner, outcome string
	in := domain.SessionAction{RequestID: uuid.New(), Action: "approve_merge"}
	err := tx.QueryRow(ctx, `SELECT t.id,p.updated_by,x.id,x.authority->>'HeadSHA',x.outcome
 FROM agent_tasks t JOIN agent_task_acceptances a ON a.task_id=t.id
 JOIN agent_merge_previews x ON x.task_id=t.id AND x.attempt_id=a.attempt_id AND x.review_run_id=a.review_run_id
 JOIN agent_task_policies p ON p.tenant_id=t.tenant_id AND p.provider=t.provider AND p.api_base_url=t.api_base_url AND p.repository=t.repository
 JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=p.updated_by AND m.role='owner' AND m.active
 WHERE a.state='awaiting_acceptance' AND a.decision='' AND x.approved_by IS NULL AND x.started_at IS NULL
 AND x.revoked_at IS NULL AND NOT x.rule_paused AND x.checked_at>now()-interval '90 seconds'
 AND NOT EXISTS(SELECT FROM agent_merge_ledger l WHERE l.attempt_id=x.attempt_id AND
 (l.worker_id IS NOT NULL OR l.state IN ('needs_attention','merged') OR l.available_at>now()))
 AND `+ruleAuthoritySQL+` AND `+agentMergeScopeSQL+`
 ORDER BY x.checked_at,t.id LIMIT 1 FOR UPDATE OF t,x SKIP LOCKED FOR SHARE OF p,m SKIP LOCKED`,
		scope.GitHubAPIBase, scope.GitLabAPIBase, scope.GitLabRepositories, scope.ManagedConnections).Scan(&task, &owner, &in.PermitID, &in.Digest, &outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if outcome == "draft" {
		in.Action = "approve_ready"
	}
	err = grantMergeTx(ctx, tx, owner, task, in, true)
	if errors.Is(err, ErrConflict) || errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrInvalidAgentTaskPlan) {
		// Evidence changed while the read-only preview was outstanding.
		_, err = tx.Exec(ctx, `UPDATE agent_merge_previews SET outcome='policy_hold',risk=NULL WHERE id=$1 AND approved_by IS NULL`, in.PermitID)
		return err
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
 SELECT t.tenant_id,'agent:merge-rules','agent_task.merge_rule_granted',t.id::text,
 jsonb_build_object('owner',x.approved_by,'revision',x.policy_revision,'action',$2::text,'approval_id',x.approval_id,
 'preview_id',x.id,'head_sha',x.authority->>'HeadSHA','base_sha',x.authority->>'BaseSHA','risk',x.risk,'expires_at',x.expires_at)
 FROM agent_merge_previews x JOIN agent_tasks t ON t.id=x.task_id WHERE x.id=$1`, in.PermitID, in.Action)
	return err
}
