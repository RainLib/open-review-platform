package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const tenantUsageSQL = `SELECT
 (SELECT count(*) FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id WHERE t.tenant_id=$1 AND a.state='running')
 + (SELECT count(*) FROM review_jobs WHERE tenant_id=$1 AND state='running' AND locked_until>now()) running,
 (SELECT count(*) FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id JOIN agent_tasks t ON t.id=s.task_id WHERE t.tenant_id=$1 AND v.state IN ('running','stopping')) + (SELECT count(*) FROM orca_proposal_turns v JOIN orca_proposal_hosts h ON h.id=v.instance_id WHERE v.tenant_id=$1 AND v.state='running' AND h.heartbeat>now()-interval '30 seconds') turns,
 (SELECT count(*) FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id WHERE t.tenant_id=$1 AND a.created_at>=date_trunc('day',now(),'UTC')) today`

// Acquire the per-tenant gate only for the claim transaction. The count must
// use a new READ COMMITTED snapshot after waiting on a concurrent admission.
func tenantCapacity(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, analysis bool) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,148))`, tenant.String()); err != nil {
		return "", err
	}
	var maxJobs, maxTurns, daily int
	var paused bool
	err := tx.QueryRow(ctx, `SELECT max_attempts,max_turns,daily_attempts,suspended FROM orca_tenant_limits WHERE tenant_id=$1 FOR UPDATE`, tenant).Scan(&maxJobs, &maxTurns, &daily, &paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if paused {
		return "workspace_paused", nil
	}
	var jobs, turns, today int
	if err = tx.QueryRow(ctx, tenantUsageSQL, tenant).Scan(&jobs, &turns, &today); err != nil {
		return "", err
	}
	switch {
	case analysis && maxTurns > 0 && turns >= maxTurns:
		return "workspace_turn_limit", nil
	case !analysis && maxJobs > 0 && jobs >= maxJobs:
		return "workspace_attempt_limit", nil
	case !analysis && daily > 0 && today >= daily:
		return "workspace_daily_limit", nil
	}
	return "", nil
}

// A reclaimed lease consumes no additional daily slot, but has never started.
// Share the first-quota lock and serialize with subsequent suspension updates.
func allowUnstartedAttempt(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,148))`, tenant.String()); err != nil {
		return err
	}
	var paused bool
	err := tx.QueryRow(ctx, `SELECT suspended FROM orca_tenant_limits WHERE tenant_id=$1 FOR SHARE`, tenant).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if paused {
		return ErrAgentTaskClaimLost
	}
	return nil
}
