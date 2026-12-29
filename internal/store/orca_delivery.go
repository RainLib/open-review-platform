package store

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func releaseDependency(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in OperationsCommand) error {
	if in.Action == "revoke_dependency" {
		return tx.QueryRow(ctx, `UPDATE orca_dependency_releases r SET revoked_at=now() FROM work_plan_items i JOIN work_plans p ON i.plan_id=p.id
 WHERE r.item_id=i.id AND p.tenant_id=$1 AND i.id=$2 AND r.id=$3 AND r.revoked_at IS NULL RETURNING r.id`, tenant, in.ID, in.Receipt).Scan(&in.ID)
	}
	// Snapshot upstream versions for a human intermediary just like an adapter.
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO orca_dependency_releases(item_id,receipt,actor,required_checks)
 SELECT h.item_id,h.receipt,$4,h.required_checks FROM orca_human_candidates h JOIN work_plan_items i ON i.id=h.item_id
 WHERE h.tenant_id=$1 AND h.item_id=$2 AND h.receipt=$3 AND h.actor<>$4 AND h.eligible
 AND h.head_sha=$5 AND work_plan_item_ready(i.id) AND NOT EXISTS(
 SELECT FROM installation_actors a WHERE a.installation_id=i.installation_id AND a.subject=$4 AND a.external_id=i.confirmed_assignee_id)
 FOR UPDATE OF i RETURNING id`, tenant, in.ID, in.Receipt, actor, in.Fingerprint).Scan(&id)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO orca_release_dependencies SELECT $1,e.prerequisite_id,a.* FROM work_plan_edges e CROSS JOIN LATERAL work_plan_current_acceptance(e.prerequisite_id)a WHERE e.item_id=$2`, id, in.ID)
	if err != nil {
		return err
	}
	var ok bool
	if err = tx.QueryRow(ctx, "SELECT work_plan_item_ready($1) AND EXISTS(SELECT FROM work_plan_direct_acceptance($1))", in.ID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

// Replay only an already-published message, never manufacture an admission or
// override an active claim. Reuse the original ID so inbox dedup still applies.
func replayReview(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, in OperationsCommand) error {
	return tx.QueryRow(ctx, `UPDATE outbox_messages m SET published_at=NULL,available_at=now(),locked_by=NULL,locked_until=NULL
 FROM review_runs r JOIN review_requests q ON q.current_run_id=r.id
 JOIN provider_installations i ON i.id=q.installation_id AND i.active AND i.verification_state='verified'
 WHERE q.tenant_id=$1 AND r.id=$2 AND r.revision=$3 AND r.head_sha=$4 AND r.state IN ('acknowledged','admitted')
 AND r.trigger_kind<>'cli' AND r.cancel_requested_at IS NULL AND r.superseded_by IS NULL
 AND m.aggregate_id=r.id AND m.topic='review.run.'||r.state AND m.payload->>'revision'=r.revision::text
 AND m.published_at<now()-interval '2 minutes' AND (m.locked_until IS NULL OR m.locked_until<now())
 AND NOT EXISTS(SELECT FROM inbox_messages x WHERE x.message_id=m.id)
 AND NOT EXISTS(SELECT FROM audit_events a WHERE a.tenant_id=$1 AND a.action='orca_operations.replay_review'
 AND a.target=r.id::text AND a.created_at>now()-interval '10 minutes') RETURNING m.id`, tenant, in.ID, in.Revision, in.Fingerprint).Scan(&in.ID)
}

const deliveryOverview = `
WITH recent AS (
 SELECT t.id,t.repository,t.api_base_url,t.state,t.executor_profile,t.parent_task_id,
 EXISTS(SELECT FROM agent_handoff_requests h WHERE h.task_id=t.id) takeover
 FROM agent_tasks t WHERE t.tenant_id=$1 AND t.created_at>=now()-interval '30 days'
), attempts AS (
 SELECT coalesce(v.model_name,t.executor_profile) executor_profile,v.reported_tokens,a.id,a.state,a.finished_at,a.started_at,
 CASE WHEN v.attempt_id IS NULL THEN 'worker' ELSE 'thread' END mode,
 p.skill_manifest IS NOT NULL AS skills,
 (SELECT sum(tokens) FROM orca_account_reservations WHERE attempt_id=a.id) reserved
 FROM recent t JOIN agent_task_attempts a ON t.id=a.task_id
 JOIN agent_task_plans p ON p.id=a.plan_id
 LEFT JOIN orca_proposal_turns v ON v.attempt_id=a.id
), stats AS (
 SELECT executor_profile,mode,skills,count(*) attempts,count(*) FILTER(WHERE state='succeeded') succeeded,
 count(*) FILTER(WHERE finished_at IS NOT NULL) finished,
 round(avg(extract(epoch FROM finished_at-started_at))) mean_seconds,sum(reserved) reserved_tokens,sum(reported_tokens) reported_tokens,count(reported_tokens) metered
 FROM attempts GROUP BY 1,2,3 ORDER BY 1,2,3
), gates AS (
 SELECT DISTINCT ON(q.id) g.conclusion FROM review_requests q JOIN review_runs r ON r.request_id=q.id
 JOIN review_merge_gate_decisions g ON g.run_id=r.id AND g.enabled
 WHERE q.tenant_id=$1 AND q.created_at>=now()-interval '30 days' AND r.trigger_kind<>'cli'
 ORDER BY q.id,r.created_at,r.id
), feedback AS (
 SELECT kind FROM finding_feedback WHERE tenant_id=$1 AND retracted_at IS NULL AND created_at>=now()-interval '30 days'
), merges AS (
 SELECT l.attempt_id,l.provider_sha,t.repository,t.api_base_url,x.revert_sha FROM agent_merge_ledger l JOIN recent t ON t.id=l.task_id
 LEFT JOIN orca_merge_returns x ON x.attempt_id=l.attempt_id WHERE l.state='merged'
), setup AS (
 SELECT i.id,i.provider,i.api_base_url,i.repository_scope repository,i.active,i.verification_state verification,
 b.result bot,b.checked_at,b.received_at,
 (SELECT count(*) FROM agent_session_nodes n WHERE n.installation_id=i.id AND n.heartbeat>now()-interval '30 seconds' AND NOT n.draining) nodes,
 (SELECT count(*) FROM orca_proposal_hosts n WHERE n.installation_id=i.id AND n.heartbeat>now()-interval '30 seconds' AND NOT n.paused) pools
 FROM provider_installations i LEFT JOIN bot_connections b ON b.id=i.id WHERE i.tenant_id=$1 ORDER BY i.provider,i.repository_scope,i.id LIMIT 50 OFFSET $2)
 SELECT jsonb_build_object('delivery',jsonb_build_object(
 'watches',coalesce((SELECT jsonb_agg(x) FROM (SELECT w.*,i.api_base_url FROM orca_unreceived w JOIN provider_installations i ON i.id=w.installation_id WHERE w.tenant_id=$1 AND ($3::uuid IS NULL OR w.id=$3) ORDER BY w.created_at DESC,w.id LIMIT 50 OFFSET $2)x),'[]'),
 'bridges',coalesce((SELECT jsonb_agg(x) FROM (SELECT i.api_base_url,l.repository,l.run_id,l.epoch,l.expires_at>now() active
 FROM orca_bridge_leaders l JOIN provider_installations i ON i.id=l.installation_id WHERE i.tenant_id=$1 ORDER BY l.installation_id,l.repository,l.run_id LIMIT 50 OFFSET $2)x),'[]'),
 'stages',coalesce((SELECT jsonb_agg(x) FROM (SELECT c.*,false AS inactive FROM orca_stage_candidates c WHERE c.tenant_id=$1
 UNION ALL
 SELECT p.tenant_id,i.id,i.repository,i.item_key,s.stage,s.source_id,s.head_sha,''::text,s.actor,s.created_at,s.proof_id,s.revoked_at,i.api_base_url,true
 FROM orca_stage_proofs s JOIN work_plan_items i ON i.id=s.item_id JOIN work_plans p ON p.id=i.plan_id
 WHERE p.tenant_id=$1 AND s.revoked_at IS NULL AND NOT EXISTS(SELECT FROM orca_stage_candidates c WHERE c.proof_id=s.proof_id)
 ORDER BY item_id,source_id LIMIT 50 OFFSET $2)x),'[]'),
 'setup',coalesce((SELECT jsonb_agg(x) FROM setup x),'[]'),
 'reviews',coalesce((SELECT jsonb_agg(x) FROM (SELECT t.*,q.api_base_url,q.installation_id,r.finished_at,
 coalesce((SELECT jsonb_agg(step ORDER BY step.created_at,step.revision,step.id) FROM (
   SELECT m.id,m.topic,m.payload->>'revision' revision,m.created_at,m.published_at,m.publish_attempts,
     ack.state AS consumer,ack.updated_at AS seen_at
   FROM outbox_messages m LEFT JOIN LATERAL (
     SELECT state,updated_at FROM inbox_messages WHERE message_id=m.id ORDER BY updated_at DESC,consumer LIMIT 1
   ) ack ON true
   WHERE m.aggregate_type='review_run' AND m.aggregate_id=t.id AND m.topic LIKE 'review.run.%'
   ORDER BY m.created_at DESC,m.id DESC LIMIT 20
 )step),'[]') AS messages,
 (t.state IN ('acknowledged','admitted') AND t.consumer IS NULL AND t.published_at<now()-interval '2 minutes'
 AND r.cancel_requested_at IS NULL AND r.superseded_by IS NULL AND i.active AND i.verification_state='verified'
 AND NOT EXISTS(SELECT FROM audit_events a WHERE a.tenant_id=$1 AND a.action='orca_operations.replay_review'
 AND a.target=t.id::text AND a.created_at>now()-interval '10 minutes')) replayable
 FROM orca_review_trace t JOIN review_runs r ON r.id=t.id JOIN review_requests q ON q.id=r.request_id
 JOIN provider_installations i ON i.id=q.installation_id
 WHERE t.tenant_id=$1 AND ($3::uuid IS NULL OR t.id=$3) ORDER BY t.created_at DESC,t.id LIMIT 50 OFFSET $2)x),'[]'),
 'releases',coalesce((SELECT jsonb_agg(x) FROM (SELECT h.*,i.api_base_url,work_plan_item_accepted(h.item_id) accepted FROM orca_human_candidates h JOIN work_plan_items i ON i.id=h.item_id WHERE h.tenant_id=$1 ORDER BY h.item_id LIMIT 50 OFFSET $2)x),'[]'),
 'first_pass',(SELECT count(*) FROM gates WHERE conclusion='success'),'reviewed',(SELECT count(*) FROM gates),
 'merged',(SELECT count(*) FROM merges),'reverted',(SELECT count(*) FROM merges WHERE revert_sha IS NOT NULL),
 'merges',coalesce((SELECT jsonb_agg(x) FROM (SELECT * FROM merges ORDER BY attempt_id LIMIT 50 OFFSET $2)x),'[]'),
 'recovery',(SELECT jsonb_build_object('revision',revision,'enabled',enabled) FROM orca_review_recovery WHERE tenant_id=$1),
 'feedback',(SELECT count(*) FROM feedback),'rejected',(SELECT count(*) FROM feedback WHERE kind='false_positive'),
 'stats',coalesce((SELECT jsonb_agg(x) FROM stats x),'[]'),
 'tasks',(SELECT count(*) FROM recent),'repairs',(SELECT count(*) FROM recent WHERE parent_task_id IS NOT NULL),
 'takeovers',(SELECT count(*) FROM recent WHERE takeover),
 'destinations',(SELECT count(*) FROM notification_destinations WHERE tenant_id=$1)
 ))`

// Each opt-in covers new runs only. A retry never creates a new review,
// changes a decision or moves the execution state machine forward.
func (s *PostgresStore) recoverMissedReviews(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `WITH due AS (
 SELECT m.id,r.id AS run_id,q.tenant_id FROM orca_review_recovery f
 JOIN review_requests q ON f.tenant_id=q.tenant_id
 JOIN provider_installations i ON i.id=q.installation_id AND i.active AND i.verification_state='verified'
 JOIN review_runs r ON r.id=q.current_run_id AND r.created_at>=f.since_at
 JOIN outbox_messages m ON m.aggregate_id=r.id AND m.topic='review.run.'||r.state AND m.payload->>'revision'=r.revision::text
 WHERE f.enabled AND r.state IN ('acknowledged','admitted') AND r.trigger_kind<>'cli' AND r.cancel_requested_at IS NULL AND r.superseded_by IS NULL
 AND m.published_at BETWEEN now()-interval '1 hour' AND now()-interval '5 minutes'
 AND (m.locked_until IS NULL OR m.locked_until<now()) AND NOT EXISTS(SELECT FROM inbox_messages x WHERE x.message_id=m.id)
 AND NOT EXISTS(SELECT FROM audit_events a WHERE a.tenant_id=f.tenant_id AND a.action IN ('orca_operations.replay_review','orca_operations.auto_replay') AND a.target=r.id::text)
 ORDER BY m.published_at LIMIT 20 FOR UPDATE OF m SKIP LOCKED FOR SHARE OF f,r,q
 ), replay AS (
 UPDATE outbox_messages m SET published_at=NULL,available_at=now(),locked_by=NULL,locked_until=NULL
 FROM due d WHERE m.id=d.id RETURNING d.run_id,d.tenant_id,m.id)
 INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
 SELECT tenant_id,'system:orca','orca_operations.auto_replay',run_id::text,jsonb_build_object('message',id) FROM replay`)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
