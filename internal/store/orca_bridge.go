package store

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A fresh holder ID is generated for each process. A stale process cannot
// renew an expired term. A launch of unknown outcome is never auto-retried.
type BridgeLease struct {
	Installation, Holder uuid.UUID
	Repository, Run      string
	Epoch                int64
}

func (s *PostgresStore) AcquireBridge(ctx context.Context, b BridgeLease) (BridgeLease, error) {
	if b.Installation == uuid.Nil || b.Holder == uuid.Nil || b.Repository == "" || b.Run == "" || b.Epoch != 0 {
		return b, ErrOperationsInput
	}
	var scope string
	if err := s.pool.QueryRow(ctx, "SELECT repository_scope FROM provider_installations WHERE id=$1 AND active AND verification_state='verified'", b.Installation).Scan(&scope); err != nil {
		return b, err
	}
	if !repositoryScopeAllows(scope, b.Repository) {
		return b, ErrForbidden
	}
	err := s.pool.QueryRow(ctx, `INSERT INTO orca_bridge_leaders AS l(installation_id,repository,run_id,holder,expires_at)
 VALUES($1,$2,$3,$4,clock_timestamp()+interval '30 seconds')
 ON CONFLICT(installation_id,repository,run_id) DO UPDATE SET holder=excluded.holder,epoch=l.epoch+1,expires_at=clock_timestamp()+interval '30 seconds'
 WHERE l.expires_at<=clock_timestamp() AND l.holder<>excluded.holder RETURNING epoch`, b.Installation, b.Repository, b.Run, b.Holder).Scan(&b.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrConflict
	}
	return b, err
}
func (s *PostgresStore) BridgePulse(ctx context.Context, b BridgeLease, attempt uuid.UUID) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE orca_bridge_leaders l SET expires_at=clock_timestamp()+interval '30 seconds'
 FROM provider_installations i WHERE l.installation_id=$1 AND l.repository=$2 AND run_id=$3 AND holder=$4 AND epoch=$5
 AND expires_at>clock_timestamp() AND i.id=l.installation_id AND i.active AND i.verification_state='verified'`, b.Installation, b.Repository, b.Run, b.Holder, b.Epoch)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	if attempt != uuid.Nil {
		tag, e = tx.Exec(ctx, `INSERT INTO orca_bridge_claims(attempt_id,holder,epoch)
 SELECT a.id,$1,$2 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id
 WHERE a.id=$3 AND t.installation_id=$4 AND t.repository=$5 AND t.state='executing'
 AND a.state='running' AND a.locked_until>clock_timestamp() ON CONFLICT DO NOTHING`, b.Holder, b.Epoch, attempt, b.Installation, b.Repository)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	return tx.Commit(ctx)
}
