-- Retain prior acknowledgements for the same watch window. A new watch
-- window gets a distinct fingerprint even when the repository and SHA match.
CREATE VIEW orca_review_incidents AS
 SELECT w.tenant_id,'review_not_received'::text AS kind,w.id AS object_id,w.created_at AS since_at,
 md5(w.id::text||'review_not_received') AS fingerprint,w.repository,''::text AS branch,w.review_number,
 w.provider,i.api_base_url,w.head_sha
 FROM orca_unreceived w JOIN provider_installations i ON i.id=w.installation_id
 WHERE w.created_at<now()-interval '2 minutes' AND i.active AND i.verification_state='verified'
 UNION ALL
 SELECT t.tenant_id,t.diagnosis,t.id,t.created_at,md5(t.id::text||t.diagnosis),
 t.repository,j.base_ref,t.review_number,t.provider,q.api_base_url,t.head_sha
 FROM orca_review_trace t JOIN review_runs r ON r.id=t.id JOIN review_requests q ON q.id=r.request_id
 JOIN review_jobs j ON j.id=r.legacy_job_id
 JOIN provider_installations i ON i.id=q.installation_id AND i.active AND i.verification_state='verified'
 WHERE t.diagnosis IN ('analysis_not_observed','consumer_missing','no_dispatch','relay_wait','publication_failed','missing_receipt','check_unconfirmed')
 AND r.cancel_requested_at IS NULL AND r.superseded_by IS NULL AND r.state NOT IN ('cancelled','superseded')
 AND t.created_at<now()-interval '5 minutes' AND t.created_at>now()-interval '7 days';

CREATE OR REPLACE VIEW orca_open_alerts AS
 SELECT * FROM orca_execution_alerts UNION ALL
 SELECT tenant_id,kind,object_id,NULL::uuid,since_at,fingerprint FROM orca_review_incidents;

-- 159 renamed the old alert relation, so existing dependent views still
-- reference the execution-only relation. Include review incidents explicitly.
CREATE OR REPLACE VIEW orca_response_cases AS
 WITH cases AS (
 SELECT x.tenant_id,x.run_id id,x.id::text fingerprint,x.opened_at since_at,'review' AS action,x.repository,x.base_ref branch,
 x.review_number AS number,x.assignee_subject handler,x.provider,x.api_base_url FROM orca_review_blocks x
 UNION ALL
 SELECT a.tenant_id,a.object_id,a.fingerprint,a.since_at,a.kind,coalesce(i.repository,t.repository,p.repository,bi.repository_scope),
 coalesce(t.source_base_ref,''),coalesce(i.issue_number,t.origin_number,0),'',coalesce(i.provider,t.provider,p.provider,bi.provider),
 coalesce(i.api_base_url,t.api_base_url,p.api_base_url,bi.api_base_url)
 FROM orca_execution_alerts a LEFT JOIN agent_task_policies p ON p.id=a.object_id AND p.tenant_id=a.tenant_id
 LEFT JOIN agent_tasks t ON t.id=a.task_id AND t.tenant_id=a.tenant_id
 LEFT JOIN outbox_messages o ON o.id=a.object_id AND o.aggregate_type='work_plan_item'
 LEFT JOIN work_plan_items i ON i.id=CASE WHEN a.kind='admission_stalled' THEN a.object_id ELSE o.aggregate_id END
 LEFT JOIN provider_installations bi ON bi.id=a.object_id AND bi.tenant_id=a.tenant_id
 WHERE a.kind IN ('missing_report','stale_report','pool_unavailable','delivery_stalled','admission_stalled','bot_offline','bot_failure','bot_backlog','quota_wait','route_wait','capacity_wait')
 AND NOT EXISTS(SELECT FROM orca_alert_ack k WHERE k.tenant_id=a.tenant_id AND k.fingerprint=a.fingerprint)
 UNION ALL
 SELECT a.tenant_id,a.object_id,a.fingerprint,a.since_at,a.kind,a.repository,a.branch,a.review_number,'',a.provider,a.api_base_url
 FROM orca_review_incidents a
 WHERE NOT EXISTS(SELECT FROM orca_alert_ack k WHERE k.tenant_id=a.tenant_id AND k.fingerprint=a.fingerprint)
 )
 SELECT c.*,p.id policy_id, CASE WHEN c.since_at<=now()-interval '30 minutes' THEN 'escalated'
 WHEN c.since_at<=now()-interval '15 minutes' THEN 'reminder' ELSE 'assigned' END AS kind,
 (SELECT m.subject FROM memberships m WHERE m.tenant_id=c.tenant_id AND m.active AND m.role IN ('owner','admin')
 ORDER BY m.subject=c.handler,m.role='admin',m.subject LIMIT 1) supervisor
 FROM cases c JOIN agent_task_policies p ON p.tenant_id=c.tenant_id AND p.repository=c.repository AND p.provider=c.provider AND p.api_base_url=c.api_base_url
 WHERE p.incident_notifications;

-- A revoked milestone remains in history. Re-attesting the same SHA gives
-- it a new identity, so stale dependency snapshots cannot become valid again.
ALTER TABLE orca_stage_proofs DROP CONSTRAINT orca_stage_proofs_pkey,
 ADD COLUMN proof_id uuid, ADD COLUMN revoked_at timestamptz,
 ADD COLUMN revoked_by text, ADD COLUMN revoke_reason text;
UPDATE orca_stage_proofs SET proof_id=source_id;
ALTER TABLE orca_stage_proofs ALTER COLUMN proof_id SET DEFAULT gen_random_uuid(),
 ADD PRIMARY KEY(proof_id),
 ADD CHECK ((revoked_at IS NULL AND revoked_by IS NULL AND revoke_reason IS NULL)
 OR (revoked_at IS NOT NULL AND revoked_by IS NOT NULL AND revoke_reason IS NOT NULL));
CREATE UNIQUE INDEX orca_one_stage_proof ON orca_stage_proofs(item_id,source_id,stage) WHERE revoked_at IS NULL;
CREATE INDEX orca_stage_history ON orca_stage_proofs(item_id,source_id,stage,created_at DESC);

CREATE OR REPLACE VIEW orca_stage_candidates AS
 SELECT p.tenant_id,i.id item_id,i.repository,i.item_key,i.node->>'release_stage' stage,
 a.accepted_attempt_id source_id,a.accepted_head_sha head_sha,a.request_url,
 CASE WHEN s.revoked_at IS NULL THEN s.actor END actor,s.created_at,
 s.proof_id,s.revoked_at,i.api_base_url
 FROM work_plan_items i JOIN work_plans p ON i.plan_id=p.id
 CROSS JOIN LATERAL work_plan_direct_acceptance(i.id) a
 LEFT JOIN LATERAL (SELECT * FROM orca_stage_proofs x WHERE x.item_id=i.id AND x.source_id=a.accepted_attempt_id
 AND x.head_sha=a.accepted_head_sha AND x.stage=i.node->>'release_stage'
 ORDER BY (x.revoked_at IS NULL) DESC,x.revoked_at DESC,x.proof_id LIMIT 1) s ON true
 WHERE i.node->>'release_stage' IN ('merged','built','published','deployed');

CREATE OR REPLACE FUNCTION work_plan_current_acceptance(p_item_id uuid)
RETURNS TABLE(accepted_attempt_id uuid,accepted_head_sha text,request_url text)
LANGUAGE sql STABLE AS $$
 WITH RECURSIVE lineage(item_id) AS (
   SELECT p_item_id
   UNION
   SELECT e.prerequisite_id FROM work_plan_edges e JOIN lineage l ON l.item_id=e.item_id
 ), current_heads AS MATERIALIZED (
   SELECT l.item_id,a.*,
     CASE WHEN coalesce(i.node->>'release_stage','') IN ('','accepted')
       THEN a.accepted_attempt_id ELSE s.proof_id END AS version_id
   FROM lineage l JOIN work_plan_items i ON i.id=l.item_id
   LEFT JOIN LATERAL work_plan_direct_acceptance(l.item_id) a ON true
   LEFT JOIN orca_stage_proofs s ON s.item_id=i.id AND s.source_id=a.accepted_attempt_id
     AND s.head_sha=a.accepted_head_sha AND s.stage=i.node->>'release_stage' AND s.revoked_at IS NULL
 )
 SELECT h.version_id,h.accepted_head_sha,h.request_url FROM current_heads h
 WHERE h.item_id=p_item_id AND NOT EXISTS (SELECT FROM current_heads WHERE version_id IS NULL)
 AND NOT EXISTS (
   SELECT 1 FROM current_heads child JOIN work_plan_edges e ON e.item_id=child.item_id
   JOIN current_heads upstream ON upstream.item_id=e.prerequisite_id
   LEFT JOIN (SELECT * FROM work_plan_attempt_dependencies UNION ALL SELECT * FROM orca_release_dependencies) d
     ON d.attempt_id=child.accepted_attempt_id AND d.prerequisite_id=e.prerequisite_id
   WHERE d.attempt_id IS NULL OR d.upstream_attempt_id IS DISTINCT FROM upstream.version_id
      OR d.head_sha IS DISTINCT FROM upstream.accepted_head_sha OR d.request_url IS DISTINCT FROM upstream.request_url
 )
$$;
