package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type OrcaBudget struct {
	Binding     string `json:"-"`
	Account     string `json:"account"`
	Limit       int    `json:"limit"`
	Tokens      int64  `json:"reserve_tokens"`
	Micros      int64  `json:"reserve_micros"`
	DailyTokens int64  `json:"daily_tokens"`
	DailyMicros int64  `json:"daily_micros"`
}

func (s *PostgresStore) OrcaScope(ctx context.Context, id uuid.UUID) (domain.OrcaRouteScope, string, error) {
	var r domain.OrcaRouteScope
	var binding, retryRun string
	err := s.pool.QueryRow(ctx, `SELECT t.tenant_id,t.installation_id,t.provider,t.api_base_url,t.repository,t.executor_profile,
 COALESCE((SELECT DISTINCT p.draft->>'orca_run_id' FROM agent_tasks root JOIN work_plan_items i ON i.agent_task_id=root.id JOIN work_plans p ON p.id=i.plan_id AND p.tenant_id=root.tenant_id
 WHERE root.tenant_id=t.tenant_id AND root.execution_branch=t.execution_branch AND p.draft->>'orca_run_id'<>''),''),
 COALESCE(b.binding,''), coalesce(x.node_name,''),coalesce(x.run_id,'') FROM agent_tasks t
 LEFT JOIN orca_task_routes b ON b.task_id=t.id
 LEFT JOIN policy_skill_retries x ON x.task_id=t.id AND x.task_revision=t.revision WHERE t.id=$1`, id).Scan(&r.Tenant, &r.Installation, &r.Provider, &r.APIBase, &r.Repository, &r.Profile, &r.Run, &binding, &r.Node, &retryRun)
	if err == nil && r.Node != "" {
		if retryRun == "" || r.Run != "" && r.Run != retryRun {
			return r, binding, ErrConflict
		}
		r.Run = retryRun
	}
	return r, binding, err
}

var ErrOrcaCapacity = errors.New("Orca account reservation exhausted")

func reserveOrca(ctx context.Context, tx pgx.Tx, t domain.AgentTask, a *domain.AgentTaskAttempt, b *OrcaBudget) error {
	if b == nil {
		var required bool
		if err := tx.QueryRow(ctx, "SELECT "+requiredRoutingSQL, t.ID).Scan(&required); err != nil {
			return err
		}
		if required {
			return ErrOrcaCapacity
		}
		var pinned bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orca_task_routes WHERE task_id=$1)", t.ID).Scan(&pinned); err != nil {
			return err
		}
		if pinned {
			return ErrConflict
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,173))`, b.Account); err != nil {
		return err
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE a.state='running' AND a.attempt=r.attempt AND a.id<>$2)<$3
 AND coalesce(sum(tokens) FILTER(WHERE r.created_at>=date_trunc('day',now(),'UTC')),0)<=$4
 AND coalesce(sum(micros) FILTER(WHERE r.created_at>=date_trunc('day',now(),'UTC')),0)<=$5
 FROM orca_account_reservations r JOIN agent_task_attempts a ON a.id=r.attempt_id WHERE r.account=$1`, b.Account, a.ID, b.Limit, b.DailyTokens-b.Tokens, b.DailyMicros-b.Micros).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrOrcaCapacity
	}
	tag, err := tx.Exec(ctx, `INSERT INTO orca_task_routes(task_id,binding,account) VALUES($1,$2,$3) ON CONFLICT(task_id) DO UPDATE SET binding=excluded.binding WHERE orca_task_routes.binding=excluded.binding AND orca_task_routes.account=excluded.account`, t.ID, b.Binding, b.Account)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	_, err = tx.Exec(ctx, `INSERT INTO orca_account_reservations(attempt_id,attempt,account,tokens,micros) VALUES($1,$2,$3,$4,$5)`, a.ID, a.Attempt, b.Account, b.Tokens, b.Micros)
	return err
}

// DeferOrca keeps the approval queued. Delayed outbox messages preserve the
// exact approved tuple and collapse duplicate probes for the same revision.
func (s *PostgresStore) DeferOrca(ctx context.Context, r domain.AgentTaskExecutionRequest, reason string) error {
	_, err := s.pool.Exec(ctx, deferOrcaSQL, r.TaskID, r.TaskRevision, reason, fmt.Sprintf("orca:%s:%s", r.TaskID, uuid.New()), r)
	return err
}

const deferOrcaSQL = `WITH eligible AS (
 SELECT id,revision FROM agent_tasks WHERE id=$1 AND revision=$2 AND state='execution_queued' FOR UPDATE),
 wait AS (INSERT INTO orca_waiting(task_id,revision,reason) SELECT id,revision,$3 FROM eligible
 ON CONFLICT(task_id) DO UPDATE SET since_at=CASE WHEN (orca_waiting.revision,orca_waiting.reason) IS DISTINCT FROM (excluded.revision,excluded.reason) OR orca_waiting.checked_at<now()-interval '2 minutes' THEN now() ELSE orca_waiting.since_at END,revision=excluded.revision,reason=excluded.reason,checked_at=now()
 WHERE orca_waiting.revision<>excluded.revision OR orca_waiting.checked_at<=now()-interval '10 seconds' RETURNING task_id)
 INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload,available_at)
 SELECT 'agent_task',task_id,'agent.task.execute.requested',$4,$5::jsonb,now()+interval '20 seconds' FROM wait ON CONFLICT DO NOTHING`

func (s *PostgresStore) OrcaAttemptBinding(ctx context.Context, id uuid.UUID) (string, error) {
	var b string
	e := s.pool.QueryRow(ctx, `SELECT r.binding FROM orca_task_routes r JOIN agent_task_attempts a ON a.task_id=r.task_id WHERE a.id=$1`, id).Scan(&b)
	return b, e
}
