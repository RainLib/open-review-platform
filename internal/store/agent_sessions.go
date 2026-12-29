package store

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"regexp"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Re-evaluate the exact authority at enqueue, claim, heartbeat and finish.
// Analysis never creates or mutates an execution attempt.
const eligibleAnalysis = `t.state='awaiting_approval' AND t.source_state='ready'
 AND p.state='awaiting_approval' AND p.task_id=t.id
 AND p.revision=(SELECT max(revision) FROM agent_task_plans WHERE task_id=t.id)
 AND EXISTS(SELECT 1 FROM agent_task_policies a WHERE a.tenant_id=t.tenant_id
  AND a.repository=t.repository AND a.provider=t.provider AND a.api_base_url=t.api_base_url
  AND a.revision=t.policy_revision AND a.mode<>'disabled')
 AND EXISTS(SELECT 1 FROM provider_installations i WHERE i.id=t.installation_id
 AND i.tenant_id=t.tenant_id AND i.active AND i.verification_state='verified')`
const onlineAnalysis = liveAnalysis + ` AND NOT n.paused`
const liveAnalysis = `n.tenant_id=t.tenant_id AND n.installation_id=t.installation_id
 AND n.repository=t.repository AND NOT n.draining AND n.heartbeat>now()-interval '20 seconds'`

func (s *PostgresStore) loadAgentSessions(ctx context.Context, d *domain.AgentTaskDetail, role string) error {
	var handoff domain.AgentHandoff
	if err := s.pool.QueryRow(ctx, `SELECT actor,previous_state,created_at FROM agent_task_handoffs WHERE task_id=$1 AND returned_at IS NULL`, d.Task.ID).Scan(&handoff.Actor, &handoff.Previous, &handoff.Created); err == nil {
		d.Handoff = &handoff
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	d.ManageSessions = role == "admin" || role == "owner"
	if d.ManageSessions && d.Task.State == "awaiting_approval" {
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_tasks t JOIN agent_task_plans p ON p.task_id=t.id JOIN agent_session_nodes n ON `+onlineAnalysis+` WHERE t.id=$1 AND `+eligibleAnalysis+`
 AND (SELECT count(*) FROM agent_sessions x JOIN agent_session_turns v ON v.session_id=x.id WHERE x.plan_id=p.id)<8)`, d.Task.ID).Scan(&d.AnalysisAvailable); err != nil {
			return err
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT s.id,s.controller,s.node_id,s.plan_id,s.parent_session_id,
 (SELECT jsonb_build_object('id',q.id,'question',q.question,'expires_at',q.expires_at)
 FROM agent_session_questions q JOIN agent_session_turns z ON z.id=q.source_turn
 WHERE z.session_id=s.id AND q.state='open' AND q.expires_at>now()),
 EXISTS(SELECT 1 FROM agent_session_nodes n WHERE n.node_id=s.node_id AND n.profile=s.profile AND NOT n.draining AND NOT n.paused AND n.heartbeat>now()-interval '20 seconds'),
 CASE WHEN s.observed_at<now()-interval '45 seconds' THEN 'stale' ELSE coalesce(s.observation,'') END,s.observed_at,s.detached_at IS NOT NULL,
 (SELECT coalesce(jsonb_agg(to_jsonb(h) ORDER BY h.created_at DESC),'[]') FROM
 (SELECT id,purpose,CASE
 WHEN state IN ('running','stopping') AND NOT EXISTS(SELECT FROM agent_session_nodes n WHERE n.instance_id=v.instance_id AND heartbeat>now()-interval '20 seconds') THEN 'lost'
 WHEN state='queued' AND created_at<now()-interval '5 minutes' THEN 'obsolete' ELSE state END AS state,
 result,instruction,retry_of,created_at,started_at,finished_at FROM agent_session_turns v
 WHERE session_id=s.id ORDER BY created_at DESC LIMIT 8) h)
 FROM agent_sessions s WHERE task_id=$1 ORDER BY detached_at NULLS FIRST,created_at DESC LIMIT 16`, d.Task.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a domain.AgentSession
		if err := rows.Scan(&a.ID, &a.Controller, &a.Node, &a.PlanID, &a.ParentID, &a.Question, &a.Online, &a.Observation, &a.ObservedAt, &a.Detached, &a.Turns); err != nil {
			return err
		}
		if a.Question != nil && d.PlanPermissions.CanApprovePlan {
			d.PlanPermissions.CanApprovePlan = false
			d.PlanPermissions.ApproveBlockReason = "question_open"
		}
		d.Sessions = append(d.Sessions, a)
	}
	return rows.Err()
}

func sessionError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) || isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

func (s *PostgresStore) ManageAgentSession(ctx context.Context, actor, slug string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	var out domain.SessionReceipt
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return out, err
	}
	if role != "owner" && role != "admin" && !(role == "reviewer" && (in.Action == "request_takeover" || in.Action == "use_analysis")) {
		return out, ErrForbidden
	}
	var exists bool
	err = tx.QueryRow(ctx, `SELECT true FROM agent_tasks WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, task, tenant).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	switch in.Action {
	case "permit_analysis", "revoke_analysis", "use_analysis", "approve_merge", "approve_ready", "revoke_merge":
		out, err = automationActionTx(ctx, tx, actor, task, in)
	case "request_takeover", "approve_takeover", "decline_takeover", "confirm_takeover":
		out, err = employeeHandoffTx(ctx, tx, actor, task, in)
	case "answer", "followup", "takeover":
		out, err = coordinateTx(ctx, tx, actor, task, in)
	case "detach":
		err = tx.QueryRow(ctx, `UPDATE agent_sessions SET detached_at=now() WHERE task_id=$1 AND id=$2 AND controller='orca' AND detached_at IS NULL RETURNING id`, task, in.SessionID).Scan(&out.SessionID)
	case "interrupt":
		err = tx.QueryRow(ctx, `UPDATE agent_session_turns v SET state=CASE WHEN v.state='queued' THEN 'interrupted' ELSE 'stopping' END,
   finished_at=CASE WHEN v.state='queued' THEN now() END FROM agent_sessions s
   WHERE v.id=$1 AND v.session_id=s.id AND s.task_id=$2 AND s.id=$3 AND v.state IN ('queued','running')
   RETURNING s.id,v.id`, in.TurnID, task, in.SessionID).Scan(&out.SessionID, &out.TurnID)
	case "analysis", "verification":
		if in.RequestID == uuid.Nil || in.PlanID == uuid.Nil || in.TurnID != uuid.Nil || (in.SessionID == uuid.Nil) != (in.Action == "analysis") {
			return out, ErrInvalidAgentTask
		}
		err = tx.QueryRow(ctx, `SELECT s.id,v.id FROM agent_sessions s JOIN agent_session_turns v ON v.session_id=s.id
   WHERE s.task_id=$1 AND v.request_id=$2 AND v.actor=$3 AND v.purpose=$4 AND s.plan_id=$5 AND ($6::uuid IS NULL OR s.id=$6)`,
			task, in.RequestID, actor, in.Action, in.PlanID, nullableSession(in.SessionID)).Scan(&out.SessionID, &out.TurnID)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		out, err = enqueueAnalysisTx(ctx, tx, actor, task, in)
	default:
		return out, ErrInvalidAgentTask
	}
	if err != nil {
		return out, sessionError(err)
	}
	var audit any = out
	switch in.Action {
	case "permit_analysis", "revoke_analysis", "use_analysis", "approve_merge", "approve_ready", "revoke_merge":
		audit = map[string]any{"request_id": in.RequestID, "permit_id": in.PermitID, "revision": in.Revision, "receipt": out}
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,$5)`, tenant, actor, "agent_session."+in.Action, task.String(), audit)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func nullableSession(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

var nodeName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")

func (s *PostgresStore) RegisterAnalysisNode(ctx context.Context, n domain.AnalysisNode) error {
	if !nodeName.MatchString(n.Name) || n.Profile == "" || n.InstanceID == uuid.Nil || n.Repository == "" {
		return ErrInvalidAgentTask
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO agent_session_nodes(node_id,tenant_id,installation_id,repository,profile,instance_id,capacity,draining,pool_key)
 SELECT $1,$2,$3,$4,$5,$6,$7,true,$8 FROM provider_installations WHERE id=$3 AND tenant_id=$2 AND verification_state='verified'
 ON CONFLICT(node_id) DO UPDATE SET instance_id=$6,capacity=$7,pool_key=$8,heartbeat=now(),draining=true
 WHERE agent_session_nodes.heartbeat<=now()-interval '20 seconds'
 AND agent_session_nodes.tenant_id=$2 AND agent_session_nodes.installation_id=$3 AND agent_session_nodes.repository=$4 AND agent_session_nodes.profile=$5 AND (agent_session_nodes.pool_key=$8 OR agent_session_nodes.pool_key='')`,
		n.Name, n.TenantID, n.InstallationID, n.Repository, n.Profile, n.InstanceID, n.Capacity, n.PoolKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

// Fence expired instances before offering a bounded read-only continuation.
// A lost model call may already have been billed. Its result cannot be accepted.
func (s *PostgresStore) HeartbeatAnalysis(ctx context.Context, n domain.AnalysisNode, drain bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent_session_nodes SET heartbeat=CASE WHEN $3 THEN now()-interval '21 seconds' ELSE now() END,draining=$3
 WHERE node_id=$1 AND instance_id=$2 AND heartbeat>now()-interval '20 seconds'`, n.Name, n.InstanceID, drain)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrAgentTaskClaimLost
	}
	_, err = s.pool.Exec(ctx, `UPDATE agent_session_turns v SET state=CASE WHEN v.state='queued' THEN 'obsolete' ELSE 'lost' END,finished_at=now()
 FROM agent_sessions s JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 WHERE v.session_id=s.id AND t.tenant_id=$1 AND t.installation_id=$2 AND t.repository=$3 AND v.state IN ('queued','running','stopping')
 AND ((v.state='queued' AND (NOT (`+eligibleAnalysis+`) OR v.created_at<now()-interval '5 minutes' OR EXISTS(SELECT FROM agent_analysis_permits g WHERE g.turn_id=v.id AND (g.revoked_at IS NOT NULL OR g.expires_at<=now())))) OR
 (v.state<>'queued' AND NOT EXISTS(SELECT FROM agent_session_nodes WHERE instance_id=v.instance_id AND heartbeat>now()-interval '20 seconds')))`, n.TenantID, n.InstallationID, n.Repository)
	if err == nil && !drain && n.PoolKey != "" {
		err = s.recoverReadOnly(ctx, n)
	}
	return err
}

const analysisJoin = ` FROM agent_session_turns v JOIN agent_sessions s ON v.session_id=s.id
 JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 JOIN agent_session_nodes n ON s.node_id=n.node_id AND s.profile=n.profile AND ` + liveAnalysis + `
 JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=v.actor AND m.active AND m.role IN ('admin','owner')
 WHERE s.base_sha=t.source_base_sha
 AND NOT EXISTS(SELECT FROM agent_analysis_permits g WHERE g.turn_id=v.id AND (
 g.revoked_at IS NOT NULL OR g.expires_at<=now() OR g.task_id<>t.id OR g.plan_id<>p.id OR g.plan_sha<>p.plan_sha256 OR g.base_sha<>s.base_sha OR g.policy_revision<>t.policy_revision
 OR NOT EXISTS(SELECT FROM memberships x WHERE x.tenant_id=t.tenant_id AND x.subject=g.invoked_by AND x.active AND x.role IN ('owner','admin','reviewer'))))
 AND ` + eligibleAnalysis

func (s *PostgresStore) ClaimAnalysis(ctx context.Context, n domain.AnalysisNode) (domain.AnalysisJob, error) {
	var job domain.AnalysisJob
	var planID uuid.UUID
	// Serialize admission per instance, not model execution. A second statement
	// observes the latest committed slot count after waiting for the node lock.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return job, err
	}
	defer tx.Rollback(ctx)
	var capacity int
	err = tx.QueryRow(ctx, `SELECT least(capacity,nullif(operator_limit,0)) FROM agent_session_nodes
 WHERE node_id=$1 AND instance_id=$2 AND tenant_id=$3 AND installation_id=$4 AND repository=$5 AND profile=$6
 AND NOT paused AND NOT draining AND heartbeat>now()-interval '20 seconds' FOR UPDATE`,
		n.Name, n.InstanceID, n.TenantID, n.InstallationID, n.Repository, n.Profile).Scan(&capacity)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, ErrNoQueuedAgentTask
	}
	if err != nil {
		return job, err
	}
	reason, err := tenantCapacity(ctx, tx, n.TenantID, true)
	if err != nil {
		return job, err
	}
	if reason != "" {
		return job, ErrNoQueuedAgentTask
	}
	err = tx.QueryRow(ctx, `WITH claim AS (SELECT v.id,p.id AS plan_id,s.id AS sid,coalesce(s.thread_id,'') AS thread,s.base_sha,p.sections::text AS plan,
 coalesce(NULLIF(v.snapshot,''),(SELECT result FROM agent_session_turns h WHERE h.session_id=s.id AND h.state='completed' ORDER BY h.created_at DESC LIMIT 1),'') AS previous`+analysisJoin+`
 AND n.instance_id=$1 AND NOT n.paused AND v.state='queued' AND v.created_at>now()-interval '5 minutes'
 AND (SELECT count(*) FROM agent_session_turns live WHERE live.instance_id=$1 AND live.state IN ('running','stopping'))<$2
 ORDER BY v.created_at,v.id LIMIT 1 FOR UPDATE OF v SKIP LOCKED)
 UPDATE agent_session_turns v SET state='running',instance_id=$1,started_at=now() FROM claim c
 WHERE v.id=c.id RETURNING v.id,c.sid,c.thread,v.purpose,c.base_sha,c.plan,c.previous,v.instruction,c.plan_id`, n.InstanceID, capacity).Scan(&job.TurnID, &job.SessionID, &job.ThreadID, &job.Purpose, &job.BaseSHA, &job.Plan, &job.Previous, &job.Instruction, &planID)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, ErrNoQueuedAgentTask
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err == nil {
		stage := "plan"
		if job.Purpose == "verification" {
			stage = "verify"
		}
		materials, skipped, e := s.planMaterials(ctx, n.TenantID, planID, stage)
		if e == nil && len(skipped) > 0 {
			_, e = s.pool.Exec(ctx, `UPDATE agent_session_turns SET skill_skipped=$1 WHERE id=$2 AND instance_id=$3`, skipped, job.TurnID, n.InstanceID)
		}
		if e != nil {
			_ = s.FinishAnalysis(ctx, n, job, "failed", "")
			return job, e
		}
		job.Instruction += materials.Prompt()
	}
	return job, err
}

func (s *PostgresStore) BindAnalysis(ctx context.Context, n domain.AnalysisNode, j domain.AnalysisJob, thread, turn string) error {
	if thread == "" || len(thread) > 256 || len(turn) > 256 {
		return ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var sid uuid.UUID
	err = tx.QueryRow(ctx, `SELECT s.id`+analysisJoin+` AND v.id=$1 AND v.instance_id=$2 AND n.instance_id=$2 AND v.state='running' FOR UPDATE OF v`, j.TurnID, n.InstanceID).Scan(&sid)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && sid != j.SessionID {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_sessions SET thread_id=$2 WHERE id=$1 AND (thread_id IS NULL OR thread_id=$2)`, sid, thread)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	if turn != "" {
		tag, err = tx.Exec(ctx, `UPDATE agent_session_turns SET native_id=$2 WHERE id=$1 AND (native_id IS NULL OR native_id=$2)`, j.TurnID, turn)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConflict
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) AnalysisActive(ctx context.Context, n domain.AnalysisNode, j domain.AnalysisJob) (bool, error) {
	var active bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1`+analysisJoin+` AND v.id=$1 AND v.instance_id=$2 AND n.instance_id=$2 AND v.state='running')`, j.TurnID, n.InstanceID).Scan(&active)
	return active, err
}

func (s *PostgresStore) FinishAnalysis(ctx context.Context, n domain.AnalysisNode, j domain.AnalysisJob, state, result string) error {
	if state != "completed" && state != "failed" && state != "interrupted" && state != "lost" {
		return ErrInvalidAgentTask
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var task uuid.UUID
	err = tx.QueryRow(ctx, `SELECT t.id FROM agent_tasks t JOIN agent_sessions s ON s.task_id=t.id JOIN agent_session_turns v ON v.session_id=s.id WHERE v.id=$1 AND v.instance_id=$2 AND s.id=$3 FOR UPDATE OF t`, j.TurnID, n.InstanceID, j.SessionID).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	if state == "completed" {
		var refs []skillset.Ref
		var stage string
		if err = tx.QueryRow(ctx, `SELECT coalesce(p.skill_manifest,'[]'),CASE WHEN v.purpose='verification' THEN 'verify' ELSE 'plan' END FROM agent_session_turns v JOIN agent_sessions j ON j.id=v.session_id JOIN agent_task_plans p ON p.id=j.plan_id WHERE v.id=$1`, j.TurnID).Scan(&refs, &stage); err != nil {
			return err
		}
		if missing := skillset.Missing(refs, stage, result); len(missing) > 0 {
			state = "failed"
			if _, err = tx.Exec(ctx, `UPDATE agent_session_turns SET skill_missing=$2 WHERE id=$1`, j.TurnID, missing); err != nil {
				return err
			}
		}
	}
	var final, purpose string
	err = tx.QueryRow(ctx, `WITH decision AS (SELECT v.id,CASE
 WHEN v.state='stopping' AND $3<>'lost' THEN 'interrupted'
 WHEN NOT EXISTS(SELECT 1`+analysisJoin+` AND v.id=$1 AND n.instance_id=$2) THEN 'obsolete'
 WHEN $3='completed' AND (v.native_id IS NULL OR $4='') THEN 'failed' ELSE $3 END AS final
 FROM agent_session_turns v WHERE v.id=$1 AND v.instance_id=$2 AND v.state IN ('running','stopping')
 AND EXISTS(SELECT FROM agent_session_nodes WHERE instance_id=$2 AND heartbeat>now()-interval '20 seconds')
 FOR UPDATE OF v)
 UPDATE agent_session_turns v SET state=d.final,finished_at=now(),result=CASE WHEN d.final='completed' THEN $4 ELSE '' END
 FROM decision d WHERE v.id=d.id RETURNING v.state,v.purpose`, j.TurnID, n.InstanceID, state, result).Scan(&final, &purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	if err = recordAnalysisTx(ctx, tx, task, j.TurnID, final, purpose, result); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AnalysisNodeStatus deliberately excludes account details, prompts and native IDs.
type AnalysisNodeStatus struct {
	Node     string `json:"node"`
	Paused   bool   `json:"paused"`
	Online   bool   `json:"online"`
	Capacity int    `json:"capacity"`
	Active   int    `json:"active_turns"`
	Queued   int    `json:"queued_turns"`
	Threads  int    `json:"stored_threads"`
}

func (s *PostgresStore) AnalysisStatus(ctx context.Context, scope domain.AnalysisNode) ([]AnalysisNodeStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT n.node_id,n.paused,NOT n.draining AND NOT n.paused AND n.heartbeat>now()-interval '20 seconds',n.capacity,
 count(v.id) FILTER(WHERE v.state IN ('running','stopping') AND v.instance_id=n.instance_id AND n.heartbeat>now()-interval '20 seconds'),
 count(v.id) FILTER(WHERE v.state='queued' AND v.created_at>now()-interval '5 minutes'),
 count(DISTINCT s.thread_id)
 FROM agent_session_nodes n LEFT JOIN agent_sessions s ON s.node_id=n.node_id AND s.profile=n.profile
 LEFT JOIN agent_session_turns v ON v.session_id=s.id AND v.state IN ('running','stopping','queued')
 WHERE n.tenant_id=$1 AND n.installation_id=$2 AND n.repository=$3
 GROUP BY n.node_id ORDER BY n.node_id`, scope.TenantID, scope.InstallationID, scope.Repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AnalysisNodeStatus{}
	for rows.Next() {
		var a AnalysisNodeStatus
		if err = rows.Scan(&a.Node, &a.Paused, &a.Online, &a.Capacity, &a.Active, &a.Queued, &a.Threads); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func enqueueAnalysisTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	var out domain.SessionReceipt
	var err error
	// A task has one active analysis, at most eight model calls per plan.
	var node, profile, base string
	err = tx.QueryRow(ctx, `SELECT n.node_id,n.profile,t.source_base_sha FROM agent_tasks t
    JOIN agent_task_plans p ON p.id=$2 JOIN agent_session_nodes n ON `+onlineAnalysis+`
    WHERE t.id=$1 AND `+eligibleAnalysis+`
    AND NOT EXISTS(SELECT FROM agent_session_questions WHERE plan_id=p.id AND state='open' AND expires_at>now())
    AND NOT EXISTS(SELECT FROM agent_sessions s JOIN agent_session_turns v ON v.session_id=s.id WHERE s.task_id=t.id AND v.state IN ('queued','running','stopping'))
    AND (SELECT count(*) FROM agent_sessions s JOIN agent_session_turns v ON v.session_id=s.id WHERE s.plan_id=p.id)<8
    AND ($3::uuid IS NULL OR EXISTS(SELECT FROM agent_sessions s WHERE s.id=$3 AND s.task_id=t.id AND s.plan_id=p.id
      AND s.node_id=n.node_id AND s.profile=n.profile AND s.thread_id IS NOT NULL AND
       (SELECT state FROM agent_session_turns WHERE session_id=s.id ORDER BY created_at DESC LIMIT 1)='completed'))
    ORDER BY (SELECT count(*)::numeric FROM agent_sessions x JOIN agent_session_turns y ON y.session_id=x.id
      WHERE x.node_id=n.node_id AND y.state IN ('queued','running','stopping'))/least(n.capacity,nullif(n.operator_limit,0)),n.node_id LIMIT 1`, task, in.PlanID, nullableSession(in.SessionID)).Scan(&node, &profile, &base)
	if err != nil {
		return out, sessionError(err)
	}
	source, e := scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=$1`, task))
	if e != nil {
		return out, e
	}
	if e = freezePlanSkills(ctx, tx, source, in.PlanID); e != nil {
		return out, e
	}
	out.SessionID = in.SessionID
	if in.Action == "analysis" {
		err = tx.QueryRow(ctx, `INSERT INTO agent_sessions(task_id,controller,node_id,profile,plan_id,base_sha)
    VALUES($1,'codex',$2,$3,$4,$5) RETURNING id`, task, node, profile, in.PlanID, base).Scan(&out.SessionID)
		if err != nil {
			return out, err
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO agent_session_turns(session_id,request_id,actor,purpose) VALUES($1,$2,$3,$4) RETURNING id`, out.SessionID, in.RequestID, actor, in.Action).Scan(&out.TurnID)
	return out, err
}
