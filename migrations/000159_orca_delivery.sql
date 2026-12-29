-- Keep receipt recording and permission to start dependants separate.
CREATE TABLE orca_dependency_releases(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 item_id uuid NOT NULL REFERENCES work_plan_items ON DELETE CASCADE,
 receipt uuid NOT NULL REFERENCES work_plan_human_evidence ON DELETE CASCADE,
 actor text NOT NULL, released_at timestamptz NOT NULL DEFAULT now(),
 required_checks jsonb NOT NULL, revoked_at timestamptz
);
CREATE UNIQUE INDEX dependency_active ON orca_dependency_releases(item_id) WHERE revoked_at IS NULL;

CREATE VIEW orca_human_candidates AS
 SELECT p.tenant_id,i.plan_id,i.id item_id,i.repository,i.item_key,h.request_id receipt,h.actor,
 h.review_run_id,h.request_url,h.receipt->>'head_sha' head_sha,
 coalesce(pol.workflow->'required_checks','[]') required_checks,
 coalesce(h.current_review AND r.superseded_by IS NULL AND r.cancel_requested_at IS NULL
 AND c.head_sha=r.head_sha AND c.state='observed' AND NOT c.truncated
 AND c.observed_at BETWEEN now()-interval '10 minutes' AND now()+interval '1 minute'
 AND ci.n>0 AND ci.ok AND ci.names @> coalesce(pol.workflow->'required_checks','[]')
 AND NOT EXISTS(SELECT FROM installation_actors a WHERE a.installation_id=i.installation_id
 AND a.external_id=i.confirmed_assignee_id AND a.subject=h.actor),false) eligible,
 ci.names, rel.id active_release
 FROM work_plan_human_current h JOIN work_plan_items i ON i.id=h.item_id
 JOIN work_plans p ON p.id=i.plan_id AND p.state='approved' AND NOT (p.draft ? 'aggregate')
 JOIN review_runs r ON r.id=h.review_run_id JOIN review_requests q ON q.id=r.request_id
 LEFT JOIN agent_task_policies pol ON pol.tenant_id=p.tenant_id AND pol.provider=i.provider
 AND pol.api_base_url=i.api_base_url AND pol.repository=i.repository
 LEFT JOIN review_provider_check_observations c ON c.run_id=r.id
 LEFT JOIN orca_dependency_releases rel ON rel.item_id=i.id AND rel.revoked_at IS NULL
 CROSS JOIN LATERAL (SELECT count(*) n,bool_and(coalesce(x->>'state','') IN ('success','passed')) ok,
 jsonb_agg(x->>'name') names FROM jsonb_array_elements(c.checks) x
 WHERE x->>'origin'='independent' AND x->>'kind' IN ('check_run','job')
 AND x->>'review_number'=q.review_number::text AND trim(x->>'name')<>'' AND lower(trim(x->>'name'))<>'open review / analysis') ci;

ALTER FUNCTION work_plan_direct_acceptance(uuid) RENAME TO work_plan_agent_acceptance;
CREATE FUNCTION work_plan_direct_acceptance(p_item_id uuid)
RETURNS TABLE(accepted_attempt_id uuid,accepted_head_sha text,request_url text) LANGUAGE sql STABLE AS $$
 SELECT * FROM work_plan_agent_acceptance(p_item_id)
 UNION ALL
 SELECT a.id,h.head_sha,h.request_url FROM orca_human_candidates h
 JOIN orca_dependency_releases a ON a.id=h.active_release AND a.receipt=h.receipt
 WHERE h.item_id=p_item_id AND h.eligible AND h.names @> a.required_checks
$$;

-- No webhook bodies, code, answers or credentials are returned.
CREATE VIEW orca_review_trace AS
 SELECT q.tenant_id,q.provider,q.repository,q.review_number,r.id,r.revision,r.state,r.head_sha,
 r.created_at,r.failure_code,d.delivery_id,d.received_at,o.topic,o.published_at,o.publish_attempts,
 ack.state consumer,c.state observation,c.observed_at,
 receipts.status_at,receipts.last_failure,
 CASE WHEN q.provider='github' AND c.state='observed' AND NOT c.truncated AND c.head_sha=r.head_sha
 AND c.observed_at BETWEEN greatest(r.created_at+interval '2 minutes',coalesce(receipts.status_at,r.created_at)) AND now()+interval '1 minute'
 AND c.observed_at>now()-interval '10 minutes' AND NOT EXISTS(
 SELECT FROM jsonb_array_elements(c.checks) x WHERE x->>'kind'='check_run' AND x->>'origin'='open_review'
 AND x->>'name'='Open Review / Analysis') THEN 'analysis_not_observed'
 WHEN receipts.last_failure THEN 'publication_failed'
 WHEN r.state IN ('failed','needs_attention') THEN 'review_failed'
 WHEN r.state IN ('cancelled','superseded') THEN 'closed'
 WHEN r.state='completed' AND receipts.status_at IS NULL THEN 'missing_receipt'
 WHEN r.state='completed' THEN 'reported'
 WHEN r.created_at>now()-interval '2 minutes' THEN 'processing'
 WHEN r.state IN ('acknowledged','admitted') AND o.id IS NULL THEN 'no_dispatch'
 WHEN r.state IN ('acknowledged','admitted') AND o.published_at IS NULL THEN 'relay_wait'
 WHEN r.state IN ('acknowledged','admitted') AND o.published_at<now()-interval '2 minutes' AND ack.state IS NULL THEN 'consumer_missing'
 WHEN receipts.status_at IS NULL THEN 'check_unconfirmed' ELSE 'processing' END diagnosis
 FROM review_requests q JOIN review_runs r ON r.id=q.current_run_id
 JOIN review_jobs j ON j.id=r.legacy_job_id LEFT JOIN webhook_deliveries d ON d.id=j.delivery_id
 LEFT JOIN review_provider_check_observations c ON c.run_id=r.id
 LEFT JOIN LATERAL (SELECT m.* FROM outbox_messages m WHERE m.aggregate_id=r.id
 AND m.topic='review.run.'||r.state AND m.payload->>'revision'=r.revision::text ORDER BY created_at DESC,id DESC LIMIT 1)o ON true
 LEFT JOIN LATERAL (SELECT state FROM inbox_messages WHERE message_id=o.id ORDER BY updated_at DESC LIMIT 1)ack ON true
 CROSS JOIN LATERAL (SELECT max(published_at) FILTER(WHERE receipt_kind='status') status_at,
 bool_or(coalesce(last_error,'')<>'') last_failure FROM publication_receipts WHERE run_id=r.id AND receipt_kind IN ('ack','status'))receipts
 WHERE r.trigger_kind<>'cli';
CREATE INDEX review_message_trace ON outbox_messages(aggregate_id,topic,created_at DESC) ;
CREATE INDEX review_inbox_trace ON inbox_messages(message_id,updated_at DESC);

CREATE TABLE orca_release_dependencies(
 release_id uuid NOT NULL REFERENCES orca_dependency_releases ON DELETE CASCADE,
 prerequisite_id uuid NOT NULL REFERENCES work_plan_items ON DELETE CASCADE,
 upstream_attempt_id uuid NOT NULL,head_sha text NOT NULL,request_url text NOT NULL,
 PRIMARY KEY(release_id,prerequisite_id)
);
-- An operator independently attests a downstream milestone, never by modifying
-- the PR check. A new acceptance requires a new attestation.
CREATE TABLE orca_stage_proofs(
 item_id uuid REFERENCES work_plan_items ON DELETE CASCADE,
 source_id uuid NOT NULL, head_sha text NOT NULL, stage text NOT NULL,
 evidence text NOT NULL CHECK(length(trim(evidence))>0),
 actor text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(item_id,source_id,stage)
);
CREATE VIEW orca_stage_candidates AS
 SELECT p.tenant_id,i.id item_id,i.repository,i.item_key,i.node->>'release_stage' stage,
 a.accepted_attempt_id source_id,a.accepted_head_sha head_sha,a.request_url,s.actor,s.created_at
 FROM work_plan_items i JOIN work_plans p ON i.plan_id=p.id
 CROSS JOIN LATERAL work_plan_direct_acceptance(i.id) a
 LEFT JOIN orca_stage_proofs s ON s.item_id=i.id AND s.source_id=a.accepted_attempt_id
 AND s.head_sha=a.accepted_head_sha AND s.stage=i.node->>'release_stage'
 WHERE i.node->>'release_stage' IN ('merged','built','published','deployed');
CREATE OR REPLACE FUNCTION work_plan_current_acceptance(p_item_id uuid)
RETURNS TABLE(accepted_attempt_id uuid,accepted_head_sha text,request_url text)
LANGUAGE sql STABLE AS $$
 WITH RECURSIVE lineage(item_id) AS (
   SELECT p_item_id
   UNION
   SELECT e.prerequisite_id FROM work_plan_edges e JOIN lineage l ON l.item_id=e.item_id
 ), current_heads AS MATERIALIZED (
   SELECT l.item_id,a.* FROM lineage l LEFT JOIN LATERAL work_plan_direct_acceptance(l.item_id) a ON true
 )
 SELECT h.accepted_attempt_id,h.accepted_head_sha,h.request_url FROM current_heads h
 WHERE h.item_id=p_item_id AND h.accepted_attempt_id IS NOT NULL
 AND NOT EXISTS (SELECT FROM current_heads x JOIN work_plan_items i ON i.id=x.item_id
 WHERE coalesce(i.node->>'release_stage','') NOT IN ('','accepted') AND NOT EXISTS(
 SELECT FROM orca_stage_proofs s WHERE s.item_id=x.item_id AND s.source_id=x.accepted_attempt_id
 AND s.head_sha=x.accepted_head_sha AND s.stage=i.node->>'release_stage')) AND NOT EXISTS (
   SELECT 1 FROM current_heads child JOIN work_plan_edges e ON e.item_id=child.item_id
   JOIN current_heads upstream ON upstream.item_id=e.prerequisite_id
   LEFT JOIN (SELECT * FROM work_plan_attempt_dependencies UNION ALL SELECT * FROM orca_release_dependencies) d ON d.attempt_id=child.accepted_attempt_id
       AND d.prerequisite_id=e.prerequisite_id
   WHERE d.attempt_id IS NULL OR d.upstream_attempt_id IS DISTINCT FROM upstream.accepted_attempt_id
      OR d.head_sha IS DISTINCT FROM upstream.accepted_head_sha OR d.request_url IS DISTINCT FROM upstream.request_url
 )
$$;


CREATE TABLE orca_review_watches(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),installation_id uuid NOT NULL REFERENCES provider_installations ON DELETE CASCADE,
 repository text NOT NULL,review_number int NOT NULL CHECK(review_number>0),head_sha text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),UNIQUE(installation_id,repository,review_number,head_sha)
);
CREATE VIEW orca_unreceived AS
 SELECT i.tenant_id,w.*,i.provider FROM orca_review_watches w JOIN provider_installations i ON i.id=w.installation_id
 WHERE w.created_at>now()-interval '24 hours' AND NOT EXISTS(
 SELECT FROM review_requests q JOIN review_runs r ON r.request_id=q.id
 WHERE q.installation_id=w.installation_id AND q.repository=w.repository
 AND q.review_number=w.review_number AND r.head_sha=w.head_sha AND r.trigger_kind<>'cli');
ALTER VIEW orca_open_alerts RENAME TO orca_execution_alerts;
CREATE VIEW orca_open_alerts AS
 SELECT * FROM orca_execution_alerts UNION ALL
 SELECT tenant_id,'review_not_received',id,NULL::uuid,created_at,md5(id::text||'review_not_received')
 FROM orca_unreceived WHERE created_at<now()-interval '2 minutes' UNION ALL
 SELECT tenant_id,diagnosis,id,NULL::uuid,created_at,md5(id::text||diagnosis)
 FROM orca_review_trace WHERE diagnosis IN ('analysis_not_observed','consumer_missing','no_dispatch','relay_wait','publication_failed','missing_receipt','check_unconfirmed')
 AND created_at<now()-interval '5 minutes' AND created_at>now()-interval '7 days';

-- Lease and launch reservations live outside the exchange volume.
CREATE TABLE orca_bridge_leaders(
 installation_id uuid REFERENCES provider_installations ON DELETE CASCADE,
 repository text NOT NULL,run_id text NOT NULL,holder uuid NOT NULL,
 epoch bigint NOT NULL DEFAULT 1,expires_at timestamptz NOT NULL,
 PRIMARY KEY(installation_id,repository,run_id)
);
CREATE TABLE orca_bridge_claims(
 attempt_id uuid PRIMARY KEY REFERENCES agent_task_attempts ON DELETE CASCADE,
 holder uuid NOT NULL,epoch bigint NOT NULL,created_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE orca_proposal_turns ADD COLUMN model_name text,
 ADD COLUMN reported_tokens bigint CHECK(reported_tokens>=0);

CREATE TABLE orca_review_recovery(
 tenant_id uuid PRIMARY KEY REFERENCES tenants ON DELETE CASCADE,
 enabled boolean NOT NULL DEFAULT false, revision integer NOT NULL DEFAULT 1,
 since_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE orca_merge_returns(
 attempt_id uuid PRIMARY KEY REFERENCES agent_merge_ledger ON DELETE CASCADE,
 provider_sha text NOT NULL,revert_sha text NOT NULL,actor text NOT NULL,recorded_at timestamptz NOT NULL DEFAULT now()
);
