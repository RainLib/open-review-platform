package store

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ProposalHost struct {
	ID, Installation         uuid.UUID
	Provider, API, Repo, Run string
	Capacity                 int
}

func (s *PostgresStore) RegisterProposals(ctx context.Context, h ProposalHost) error {
	if h.ID == uuid.Nil || h.Installation == uuid.Nil || h.Capacity < 1 || h.Capacity > 16 || h.Run == "" || h.Repo == "" {
		return ErrOperationsInput
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var scope string
	if e = tx.QueryRow(ctx, "SELECT repository_scope FROM provider_installations WHERE id=$1 FOR SHARE", h.Installation).Scan(&scope); e != nil {
		return e
	}
	if !repositoryScopeAllows(scope, h.Repo) {
		return ErrForbidden
	}
	var tenant uuid.UUID
	e = tx.QueryRow(ctx, `INSERT INTO orca_proposal_hosts(id,tenant_id,installation_id,repository,run_id,capacity)
 SELECT $1,i.tenant_id,i.id,$3,$4,$5 FROM provider_installations i WHERE i.id=$2 AND i.provider=$6 AND i.api_base_url=$7 AND i.active AND i.verification_state='verified'
 ON CONFLICT(installation_id,repository,run_id) DO UPDATE SET id=excluded.id,heartbeat=now(),capacity=excluded.capacity,
 operator_limit=least(orca_proposal_hosts.operator_limit,excluded.capacity),revision=orca_proposal_hosts.revision+1
 WHERE orca_proposal_hosts.heartbeat<=now()-interval '30 seconds' AND orca_proposal_hosts.tenant_id=excluded.tenant_id
 RETURNING tenant_id`, h.ID, h.Installation, h.Repo, h.Run, h.Capacity, h.Provider, h.API).Scan(&tenant)
	if e == pgx.ErrNoRows {
		return ErrConflict
	}
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `UPDATE orca_proposal_turns v SET state='lost',finished_at=now()
 WHERE tenant_id=$1 AND state='running' AND NOT EXISTS(SELECT FROM orca_proposal_hosts WHERE id=v.instance_id AND heartbeat>now()-interval '30 seconds')`, tenant)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *PostgresStore) ProposalHeartbeat(ctx context.Context, id uuid.UUID, stop bool) error {
	tag, e := s.pool.Exec(ctx, `UPDATE orca_proposal_hosts h SET heartbeat=CASE WHEN $2 THEN now()-interval '31 seconds' ELSE now() END
 WHERE id=$1 AND heartbeat>now()-interval '30 seconds' AND EXISTS(SELECT FROM provider_installations WHERE id=h.installation_id AND active AND verification_state='verified')`, id, stop)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	_, e = s.pool.Exec(ctx, `UPDATE orca_proposal_turns v SET state='lost',finished_at=now() WHERE instance_id=$1 AND state='running'
 AND ($2 OR NOT EXISTS(SELECT FROM agent_task_attempts a WHERE a.id=v.attempt_id AND a.state='running' AND a.locked_until>now()))`, id, stop)
	return e
}
func (s *PostgresStore) ClaimProposal(ctx context.Context, instance, attempt uuid.UUID, dispatch string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var tenant uuid.UUID
	var limit int
	e = tx.QueryRow(ctx, `SELECT tenant_id,least(capacity,nullif(operator_limit,0)) FROM orca_proposal_hosts
 WHERE id=$1 AND NOT paused AND heartbeat>now()-interval '30 seconds' FOR UPDATE`, instance).Scan(&tenant, &limit)
	if e == pgx.ErrNoRows {
		return ErrConflict
	}
	if e != nil {
		return e
	}
	reason, e := tenantCapacity(ctx, tx, tenant, true)
	if e != nil {
		return e
	}
	if reason != "" {
		return ErrConflict
	}
	tag, e := tx.Exec(ctx, `INSERT INTO orca_proposal_turns(attempt_id,tenant_id,instance_id,task_id,run_id,dispatch_id,state)
 SELECT a.id,h.tenant_id,h.id,t.id,d.run_id,d.dispatch_id,'running' FROM orca_proposal_hosts h
 JOIN agent_tasks t ON t.tenant_id=h.tenant_id AND t.repository=h.repository AND t.installation_id=h.installation_id
 JOIN provider_installations i ON i.id=h.installation_id AND i.active AND i.verification_state='verified' AND i.provider=t.provider AND i.api_base_url=t.api_base_url
 JOIN agent_task_attempts a ON a.task_id=t.id AND a.id=$2 AND a.locked_until>now() AND a.state='running'
 JOIN agent_orca_dispatches d ON d.attempt_id=a.id AND d.dispatch_id=$3 AND d.run_id=h.run_id
 WHERE h.id=$1 AND t.state='executing' AND (SELECT count(*) FROM orca_proposal_turns WHERE instance_id=$1 AND state='running')<$4
 ON CONFLICT DO NOTHING`, instance, attempt, dispatch, limit)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}
func (s *PostgresStore) BindProposal(ctx context.Context, instance, attempt uuid.UUID, thread, turn string) error {
	tag, e := s.pool.Exec(ctx, `UPDATE orca_proposal_turns SET thread_id=$3,turn_id=$4 WHERE instance_id=$1 AND attempt_id=$2 AND state='running'
 AND $3<>'' AND (thread_id='' OR thread_id=$3) AND turn_id=''`, instance, attempt, thread, turn)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}
func (s *PostgresStore) FinishProposal(ctx context.Context, instance, attempt uuid.UUID, ok bool) error {
	tag, e := s.pool.Exec(ctx, `UPDATE orca_proposal_turns v SET state=CASE WHEN $3 THEN 'completed' ELSE 'failed' END,finished_at=now()
 WHERE instance_id=$1 AND attempt_id=$2 AND state='running' AND (NOT $3 OR (turn_id<>'' AND EXISTS(
 SELECT FROM orca_proposal_hosts h JOIN agent_task_attempts a ON a.id=v.attempt_id JOIN provider_installations i ON i.id=h.installation_id
 WHERE h.id=$1 AND h.heartbeat>now()-interval '30 seconds' AND i.active AND i.verification_state='verified' AND a.state='running' AND a.locked_until>now())))`, instance, attempt, ok)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

// Missing provider usage remains NULL rather than being estimated from a reservation.
func (s *PostgresStore) RecordProposalUsage(ctx context.Context, instance, attempt uuid.UUID, model string, tokens int64) error {
	if model == "" || len(model) > 160 || tokens < 0 {
		return ErrOperationsInput
	}
	tag, e := s.pool.Exec(ctx, `UPDATE orca_proposal_turns SET model_name=$3,reported_tokens=$4 WHERE instance_id=$1 AND attempt_id=$2 AND state='running' AND reported_tokens IS NULL`, instance, attempt, model, tokens)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}
