package store

import (
	"context"
	"errors"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Evaluate without creating a session or contacting a model. The same
// evaluation runs again when the one-use permit is issued and consumed.
func analysisGateTx(ctx context.Context, tx pgx.Tx, task uuid.UUID) (*domain.AutomationGate, error) {
	var g domain.AutomationGate
	var origin string
	var ready bool
	err := tx.QueryRow(ctx, `SELECT p.id,p.plan_sha256,t.source_base_sha,t.origin_revision,
 (t.origin_kind='issue' AND t.intent='implement' AND coalesce(t.workflow->>'enabled','false')='true'
 AND EXISTS(SELECT FROM agent_task_policies a WHERE a.tenant_id=t.tenant_id AND a.provider=t.provider AND a.api_base_url=t.api_base_url AND a.repository=t.repository AND a.mode='manual')
 AND NOT EXISTS(SELECT FROM agent_sessions s JOIN agent_session_turns v ON v.session_id=s.id WHERE s.plan_id=p.id)
 AND `+eligibleAnalysis+`)
 FROM agent_tasks t JOIN agent_task_plans p ON p.task_id=t.id WHERE t.id=$1 AND t.state='awaiting_approval'
 ORDER BY p.revision DESC LIMIT 1`, task).Scan(&g.ID, &g.Digest, &g.BaseSHA, &origin, &ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g.Outcome = "policy_hold"
	if ready {
		c, e := latestAgentTaskClassification(ctx, tx, task)
		if e != nil && !errors.Is(e, ErrInvalidAgentTaskPlan) {
			return nil, e
		}
		if e == nil && c.SourceRevision == origin && c.NextAction == "await_plan_approval" && domain.LowRiskAdmission(c) && mergeCommitSHA.MatchString(g.BaseSHA) {
			g.Outcome = "eligible"
		}
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id,actor,expires_at,CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=now() THEN 'expired'
 WHEN turn_id IS NOT NULL THEN 'used' WHEN $2 AND EXISTS(SELECT FROM memberships m JOIN agent_tasks t ON m.tenant_id=t.tenant_id WHERE t.id=x.task_id AND m.subject=x.actor AND m.active AND m.role IN ('admin','owner')) THEN 'approved' ELSE 'policy_hold' END
 FROM agent_analysis_permits x WHERE plan_id=$1`, g.ID, ready && g.Outcome == "eligible").Scan(&id, &g.ApprovedBy, &g.ExpiresAt, &g.Outcome)
	if err == nil {
		g.ID = id
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return &g, nil
}

func (s *PostgresStore) loadAutomation(ctx context.Context, d *domain.AgentTaskDetail) error {
	if d.Task.State != "awaiting_approval" && !d.Task.Workflow.AutoMergeLowRisk {
		return nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	status := &domain.AutomationStatus{}
	if d.Task.State == "awaiting_approval" {
		status.Analysis, err = analysisGateTx(ctx, tx, d.Task.ID)
		if err != nil {
			return err
		}
	}
	if d.Acceptance != nil && d.Task.Workflow.AutoMergeLowRisk {
		var g domain.AutomationGate
		err = tx.QueryRow(ctx, `SELECT x.id,x.checked_at,coalesce(x.approved_by,''),x.expires_at,coalesce(x.authority->>'HeadSHA',a.head_sha),
 coalesce(x.authority->>'BaseSHA',''),coalesce(x.result_sha,''),x.risk,x.rule_grant,x.rule_paused,
 CASE WHEN x.outcome='merged' THEN 'merged'
 WHEN x.started_at IS NOT NULL THEN 'reconcile'
 WHEN x.revoked_at IS NOT NULL THEN 'revoked'
 WHEN EXISTS(SELECT FROM agent_merge_ledger l WHERE l.attempt_id=x.attempt_id AND l.state='needs_attention') THEN 'policy_hold'
 WHEN x.approved_by IS NOT NULL AND NOT EXISTS(SELECT FROM memberships m WHERE m.tenant_id=t.tenant_id AND m.subject=x.approved_by AND m.active AND m.role IN ('owner','admin') AND (NOT x.rule_grant OR m.role='owner')) THEN 'revoked'
 WHEN x.review_run_id IS DISTINCT FROM a.review_run_id OR a.state<>'awaiting_acceptance' OR a.decision<>'' OR a.provider_head_sha<>a.head_sha
 OR a.provider_observed_at<=now()-interval '2 minutes' OR p.revision IS DISTINCT FROM x.policy_revision OR p.mode IS DISTINCT FROM 'manual'
 OR x.expires_at<=now() OR (x.approved_by IS NULL AND x.checked_at<=now()-interval '2 minutes') THEN 'expired'
 WHEN x.approved_by IS NOT NULL THEN 'approved' ELSE x.outcome END
 FROM agent_merge_previews x JOIN agent_task_acceptances a ON a.attempt_id=x.attempt_id AND a.task_id=x.task_id
 JOIN agent_tasks t ON t.id=x.task_id LEFT JOIN agent_task_policies p ON p.tenant_id=t.tenant_id AND p.api_base_url=t.api_base_url AND p.provider=t.provider AND p.repository=t.repository
 WHERE x.task_id=$1`, d.Task.ID).Scan(&g.ID, &g.ObservedAt, &g.ApprovedBy, &g.ExpiresAt, &g.Digest, &g.BaseSHA, &g.ResultSHA, &g.Risk, &g.RuleGrant, &g.RulePaused, &g.Outcome)
		if err == nil {
			status.Merge = &g
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if status.Merge != nil || status.Analysis != nil {
		d.Automation = status
	}
	return tx.Commit(ctx)
}

func automationActionTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	var out domain.SessionReceipt
	if in.RequestID == uuid.Nil || in.Revision < 1 || in.PermitID == uuid.Nil {
		return out, ErrInvalidAgentTask
	}
	var revision int
	if err := tx.QueryRow(ctx, `SELECT revision FROM agent_tasks WHERE id=$1`, task).Scan(&revision); err != nil {
		return out, err
	}
	if revision != in.Revision {
		return out, ErrConflict
	}
	if in.Action == "approve_ready" || in.Action == "approve_merge" || in.Action == "revoke_merge" {
		out.TurnID = in.PermitID
		return out, mergeDecisionTx(ctx, tx, actor, task, in)
	}
	if in.Action == "revoke_analysis" {
		err := tx.QueryRow(ctx, `UPDATE agent_analysis_permits SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 AND task_id=$2 RETURNING id`, in.PermitID, task).Scan(&out.TurnID)
		return out, sessionError(err)
	}
	g, err := analysisGateTx(ctx, tx, task)
	if err != nil {
		return out, err
	}
	if g == nil || g.Digest != in.Digest || g.ID != in.PermitID {
		return out, ErrConflict
	}
	if in.Action == "permit_analysis" {
		if g.Outcome != "eligible" || g.ID != in.PlanID {
			return out, ErrConflict
		}
		err = tx.QueryRow(ctx, `INSERT INTO agent_analysis_permits(id,task_id,plan_id,plan_sha,base_sha,policy_revision,actor,expires_at)
 SELECT $1,id,$3,$4,source_base_sha,policy_revision,$5,now()+interval '10 minutes' FROM agent_tasks WHERE id=$2 ON CONFLICT DO NOTHING RETURNING id`, in.RequestID, task, in.PlanID, g.Digest, actor).Scan(&out.TurnID)
		return out, sessionError(err)
	}
	if g.Outcome != "approved" || g.ExpiresAt == nil || !time.Now().Before(*g.ExpiresAt) {
		return out, ErrConflict
	}
	// Use the authorizing identity for the existing worker checks. The invoking
	// identity is independently checked and retained for revocation and audit.
	out, err = enqueueAnalysisTx(ctx, tx, g.ApprovedBy, task, domain.SessionAction{Action: "analysis", RequestID: in.RequestID, PlanID: in.PlanID})
	if err != nil {
		return out, err
	}
	err = tx.QueryRow(ctx, `UPDATE agent_analysis_permits SET turn_id=$3,invoked_by=$4 WHERE id=$1 AND plan_id=$2 AND revoked_at IS NULL AND turn_id IS NULL AND expires_at>now() RETURNING turn_id`, g.ID, in.PlanID, out.TurnID, actor).Scan(&out.TurnID)
	return out, sessionError(err)
}
