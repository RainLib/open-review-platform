package store

import (
	"context"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type OrcaBinding struct {
	ID               uuid.UUID
	Native, Worktree string
}

// Only the trusted observer CLI can bind a local session. Console users
// cannot probe a workstation with a supplied Orca selector.
func (s *PostgresStore) AttachOrca(ctx context.Context, n domain.AnalysisNode, task uuid.UUID, b OrcaBinding, state string) (uuid.UUID, error) {
	if !nodeName.MatchString(n.Name) || b.Native == "" || b.Worktree == "" || len(b.Worktree) > 4096 || len(b.Native) > 200 || !orcaState(state) {
		return uuid.Nil, ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO agent_sessions(task_id,controller,node_id,profile,base_sha,orca_session_id,worktree_id,observation,observed_at)
 SELECT id,'orca',$1,'observer',source_base_sha,$2,$3,$4,now() FROM agent_tasks
 WHERE id=$5 AND tenant_id=$6 AND installation_id=$7 AND repository=$8 AND state NOT IN ('cancelled','superseded','rejected')
 ON CONFLICT(orca_session_id) WHERE detached_at IS NULL DO UPDATE SET observed_at=now()
 WHERE agent_sessions.task_id=$5 AND agent_sessions.node_id=$1 AND agent_sessions.worktree_id=$3 RETURNING id`,
		n.Name, b.Native, b.Worktree, state, task, n.TenantID, n.InstallationID, n.Repository).Scan(&id)
	if err != nil {
		return uuid.Nil, sessionError(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target) VALUES($1,$2,'agent_session.observe',$3)`, n.TenantID, "node:"+n.Name, task.String())
	if err != nil {
		return uuid.Nil, err
	}
	return id, tx.Commit(ctx)
}

func (s *PostgresStore) OrcaBindings(ctx context.Context, n domain.AnalysisNode) ([]OrcaBinding, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id,s.orca_session_id,s.worktree_id FROM agent_sessions s JOIN agent_tasks t ON t.id=s.task_id
 WHERE s.node_id=$1 AND t.tenant_id=$2 AND t.installation_id=$3 AND t.repository=$4 AND s.controller='orca' AND s.detached_at IS NULL
 ORDER BY s.observed_at NULLS FIRST LIMIT 64`, n.Name, n.TenantID, n.InstallationID, n.Repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []OrcaBinding
	for rows.Next() {
		var b OrcaBinding
		if err := rows.Scan(&b.ID, &b.Native, &b.Worktree); err != nil {
			return nil, err
		}
		bindings = append(bindings, b)
	}
	return bindings, rows.Err()
}

func orcaState(state string) bool {
	switch state {
	case "working", "waiting", "blocked", "done", "unknown", "unavailable", "ambiguous":
		return true
	}
	return false
}
func (s *PostgresStore) RecordOrca(ctx context.Context, b OrcaBinding, state string) error {
	if !orcaState(state) {
		return ErrInvalidAgentTask
	}
	_, err := s.pool.Exec(ctx, `UPDATE agent_sessions SET observation=$4,observed_at=now()
 WHERE id=$1 AND orca_session_id=$2 AND worktree_id=$3 AND detached_at IS NULL`, b.ID, b.Native, b.Worktree, state)
	return err
}
