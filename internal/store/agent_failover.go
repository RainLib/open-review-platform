package store

import (
	"context"
	"errors"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Pause has no effect on the leases of already running turns.
func (s *PostgresStore) PauseNode(ctx context.Context, n domain.AnalysisNode, paused bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent_session_nodes SET paused=$5 WHERE node_id=$1 AND tenant_id=$2 AND installation_id=$3 AND repository=$4`, n.Name, n.TenantID, n.InstallationID, n.Repository, paused)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

// Only stateless, read-only model calls can be replayed. The original turn
// remains terminal and immutable. A recovery creates a child session, keeps
// the previous result and exact instruction, and consumes one plan slot.
func (s *PostgresStore) recoverReadOnly(ctx context.Context, n domain.AnalysisNode) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var task, old, session, plan uuid.UUID
	var actor, purpose, text, previous, sha string
	err = tx.QueryRow(ctx, `SELECT t.id,v.id,s.id,s.plan_id,v.actor,v.purpose,v.instruction,
 coalesce(nullif(v.snapshot,''),(SELECT result FROM agent_session_turns z WHERE z.session_id=s.id AND z.state='completed' ORDER BY z.created_at DESC LIMIT 1),''),s.base_sha
 FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id
 JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 JOIN agent_session_nodes src ON src.node_id=s.node_id AND src.profile=s.profile
 JOIN agent_session_nodes n ON `+onlineAnalysis+` AND src.pool_key=n.pool_key AND n.pool_key<>'' AND src.node_id<>n.node_id
 JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=v.actor AND m.active AND m.role IN ('owner','admin')
 WHERE n.instance_id=$1 AND `+eligibleAnalysis+` AND t.source_base_sha=s.base_sha
 AND NOT EXISTS(SELECT FROM agent_analysis_permits g WHERE g.turn_id=v.id) AND v.retry_of IS NULL AND v.created_at>now()-interval '5 minutes'
 AND ((v.state='lost' AND NOT EXISTS(SELECT FROM agent_session_events e WHERE e.turn_id=v.id AND e.state='stopping'))
 OR (v.state='queued' AND (src.draining OR src.paused OR src.heartbeat<=now()-interval '20 seconds')))
 AND NOT EXISTS(SELECT FROM agent_session_turns x WHERE x.retry_of=v.id)
 AND v.id=(SELECT z.id FROM agent_session_turns z JOIN agent_sessions a ON a.id=z.session_id WHERE a.plan_id=s.plan_id ORDER BY z.created_at DESC,z.id DESC LIMIT 1)
 AND (SELECT count(*) FROM agent_session_turns x JOIN agent_sessions a ON a.id=x.session_id WHERE a.plan_id=s.plan_id)<8
 AND (SELECT count(*) FROM agent_session_turns x JOIN agent_sessions a ON a.id=x.session_id WHERE a.node_id=n.node_id AND x.state IN ('queued','running','stopping'))<n.capacity
 ORDER BY v.created_at LIMIT 1 FOR UPDATE OF t,v SKIP LOCKED`, n.InstanceID).Scan(&task, &old, &session, &plan, &actor, &purpose, &text, &previous, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Recheck after obtaining the task lock, including a concurrently queued request.
	var current bool
	err = tx.QueryRow(ctx, `SELECT $1=(SELECT v.id FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id WHERE s.plan_id=$2 ORDER BY v.created_at DESC,v.id DESC LIMIT 1)`, old, plan).Scan(&current)
	if err != nil || !current {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE agent_session_turns SET state='obsolete',finished_at=now() WHERE id=$1 AND state='queued'`, old); err != nil {
		return err
	}
	var child uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO agent_sessions(task_id,controller,node_id,profile,plan_id,base_sha,parent_session_id)
 SELECT $1,'codex',node_id,profile,$2,$3,$4 FROM agent_session_nodes WHERE instance_id=$5 AND NOT paused AND NOT draining RETURNING id`, task, plan, sha, session, n.InstanceID).Scan(&child)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO agent_session_turns(session_id,request_id,actor,purpose,instruction,snapshot,retry_of)
 VALUES($1,gen_random_uuid(),$2,$3,$4,$5,$6)`, child, actor, purpose, text, previous, old)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
