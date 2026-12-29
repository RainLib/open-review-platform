package store

import (
	"context"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Resolve installation from the authorized policy, never from the browser.
func updateRouting(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, in OperationsCommand) (uuid.UUID, error) {
	var provider domain.Provider
	var api, repo string
	if in.PlannerDomain != nil && *in.PlannerDomain != "" && !nodeName.MatchString(*in.PlannerDomain) {
		return uuid.Nil, ErrOperationsInput
	}
	if in.Required == nil || in.Shadow == nil || in.Scan == nil {
		return uuid.Nil, ErrOperationsInput
	}
	err := tx.QueryRow(ctx, `UPDATE agent_task_policies SET planner_domain=coalesce($6,planner_domain),incident_notifications=coalesce($5,incident_notifications),orca_required=$4,routing_revision=routing_revision+1,routing_changed_at=now()
 WHERE tenant_id=$1 AND id=$2 AND routing_revision=$3 RETURNING provider,api_base_url,repository`, tenant, in.ID, in.Revision, *in.Required, in.Notify, in.PlannerDomain).Scan(&provider, &api, &repo)
	if err != nil {
		return uuid.Nil, err
	}
	installation, err := authorizedAgentInstallationTx(ctx, tx, tenant, provider, api, repo)
	if err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO agent_issue_intake(policy_id,installation_id,shadow,reconcile) VALUES($1,$2,$3,$4)
 ON CONFLICT(policy_id) DO UPDATE SET shadow=excluded.shadow,reconcile=excluded.reconcile,claim_id=NULL,next_poll=now()
 WHERE agent_issue_intake.installation_id=excluded.installation_id RETURNING policy_id`, in.ID, installation, *in.Shadow, *in.Scan).Scan(&id)
	return id, err
}

const routingSQL = `SELECT jsonb_build_object('routes',coalesce(jsonb_agg(x),'[]')) FROM (
 SELECT p.id,p.provider,p.api_base_url,p.repository,p.mode,p.routing_revision revision,p.planner_domain,p.orca_required required,p.incident_notifications notify,
 coalesce(i.shadow,false) shadow,coalesce(i.reconcile,false) scan,i.last_success,i.page_index,i.failures,
 coalesce((SELECT jsonb_agg(o) FROM (SELECT issue_number,selected,assigned,shadow,action,observed_at
 FROM agent_issue_observations WHERE installation_id=i.installation_id AND repository=p.repository ORDER BY observed_at DESC LIMIT 8)o),'[]') observed
 FROM agent_task_policies p LEFT JOIN agent_issue_intake i ON i.policy_id=p.id WHERE p.tenant_id=$1
 ORDER BY p.repository,p.id LIMIT 50 OFFSET $2)x`

const threadsSQL = `SELECT jsonb_build_object('instances',coalesce((SELECT jsonb_agg(n) FROM (
 SELECT node_id,repository,profile,instance_id,heartbeat,paused,draining,operator_revision revision,operator_limit,capacity,
 (SELECT count(*) FROM agent_session_turns v WHERE v.instance_id=x.instance_id AND state IN ('running','stopping')) active,false proposal
 FROM agent_session_nodes x WHERE x.tenant_id=$1
 UNION ALL SELECT run_id,repository,'proposal',id,heartbeat,paused,heartbeat<=now()-interval '30 seconds',revision,operator_limit,capacity,
 (SELECT count(*) FROM orca_proposal_turns v WHERE v.instance_id=h.id AND v.state='running' AND h.heartbeat>now()-interval '30 seconds'),true
 FROM orca_proposal_hosts h WHERE tenant_id=$1 ORDER BY node_id,instance_id LIMIT 50 OFFSET $2)n),'[]'),'proposals',coalesce((SELECT jsonb_agg(p) FROM (
 SELECT v.attempt_id,v.task_id,t.repository,t.origin_number,v.run_id,v.dispatch_id,v.instance_id,v.thread_id,v.turn_id,v.created_at,v.finished_at,
 CASE WHEN v.state='running' AND (h.id IS NULL OR h.heartbeat<=now()-interval '30 seconds') THEN 'lost' ELSE v.state END state
 FROM orca_proposal_turns v JOIN agent_tasks t ON t.id=v.task_id LEFT JOIN orca_proposal_hosts h ON h.id=v.instance_id
 WHERE v.tenant_id=$1 AND ($3::uuid IS NULL OR v.task_id=$3) ORDER BY v.created_at DESC,v.attempt_id LIMIT 50 OFFSET $2)p),'[]'),
 'threads',coalesce(jsonb_agg(x),'[]')) FROM (
 SELECT s.id,s.task_id,t.repository,t.origin_number,s.controller,s.node_id,s.profile,s.thread_id,s.orca_session_id,
 v.instance_id,v.id turn_id,v.purpose,v.created_at,v.finished_at,coalesce(v.state,case when s.detached_at is null then 'attached' else 'detached' end) state,
 least(n.capacity,nullif(n.operator_limit,0)) capacity,n.heartbeat,n.paused,n.draining,
 (SELECT count(*) FROM agent_session_turns live WHERE live.instance_id=n.instance_id AND live.state IN ('running','stopping')) active
 FROM agent_sessions s JOIN agent_tasks t ON t.id=s.task_id LEFT JOIN agent_session_turns v ON v.session_id=s.id
 LEFT JOIN agent_session_nodes n ON n.tenant_id=t.tenant_id AND n.node_id=s.node_id AND (v.instance_id IS NULL OR n.instance_id=v.instance_id)
 WHERE t.tenant_id=$1 AND ($3::uuid IS NULL OR t.id=$3)
 ORDER BY case when v.state IN ('running','stopping','queued') then 0 else 1 end,coalesce(v.created_at,s.created_at) DESC,s.id,v.id LIMIT 50 OFFSET $2)x`

const requiredRoutingSQL = `(EXISTS(SELECT FROM agent_tasks t JOIN agent_task_policies p ON
 (p.tenant_id,p.provider,p.api_base_url,p.repository)=(t.tenant_id,t.provider,t.api_base_url,t.repository)
 WHERE t.id=$1 AND p.orca_required)
 OR EXISTS(SELECT FROM agent_handoff_requests WHERE task_id=$1 AND state='cloud'))`

func (s *PostgresStore) MandatoryRoute(ctx context.Context, id uuid.UUID) (bool, error) {
	var value bool
	err := s.pool.QueryRow(ctx, "SELECT "+requiredRoutingSQL, id).Scan(&value)
	return value, err
}
