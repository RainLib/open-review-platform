-- These notifications require an explicit per-repository opt-in AND an
-- existing notification route. Never copy evidence text into a notification.
ALTER TABLE agent_task_policies ADD COLUMN incident_notifications boolean NOT NULL DEFAULT false;

CREATE VIEW orca_review_blocks AS
 SELECT x.tenant_id,x.id,x.run_id,x.opened_at,x.assignee_subject,q.repository,q.provider,q.api_base_url,
 q.review_number,j.base_ref, count(*) blocked
 FROM review_run_interventions x JOIN review_runs r ON r.id=x.run_id JOIN review_requests q ON q.id=r.request_id AND q.tenant_id=x.tenant_id
 JOIN review_jobs j ON j.id=r.legacy_job_id AND j.tenant_id=x.tenant_id
 JOIN policy_review_receipts g ON g.run_id=r.id CROSS JOIN LATERAL jsonb_array_elements(g.groups) b
 WHERE x.state IN ('open','claimed') AND b->>'status' IN ('blocked','failed')
 GROUP BY x.id,q.id,j.id;

CREATE VIEW orca_response_cases AS
 WITH cases AS (
 SELECT x.tenant_id,x.run_id id,x.id::text fingerprint,x.opened_at since_at,'review' AS action,x.repository,x.base_ref branch,
 x.review_number AS number,x.assignee_subject handler,x.provider,x.api_base_url FROM orca_review_blocks x
 UNION ALL
 SELECT a.tenant_id,a.object_id,a.fingerprint,a.since_at,a.kind,coalesce(i.repository,t.repository,p.repository),
 coalesce(t.source_base_ref,''),coalesce(i.issue_number,t.origin_number,0),'',coalesce(i.provider,t.provider,p.provider),
 coalesce(i.api_base_url,t.api_base_url,p.api_base_url)
 FROM orca_open_alerts a LEFT JOIN agent_task_policies p ON p.id=a.object_id AND p.tenant_id=a.tenant_id
 LEFT JOIN agent_tasks t ON t.id=a.task_id AND t.tenant_id=a.tenant_id
 LEFT JOIN outbox_messages o ON o.id=a.object_id AND o.aggregate_type='work_plan_item'
 LEFT JOIN work_plan_items i ON i.id=o.aggregate_id
 WHERE a.kind IN ('missing_report','stale_report','pool_unavailable','delivery_stalled')
 AND NOT EXISTS(SELECT FROM orca_alert_ack k WHERE k.tenant_id=a.tenant_id AND k.fingerprint=a.fingerprint)
 )
 SELECT c.*,p.id policy_id, CASE WHEN c.since_at<=now()-interval '30 minutes' THEN 'escalated'
 WHEN c.since_at<=now()-interval '15 minutes' THEN 'reminder' ELSE 'assigned' END AS kind,
 (SELECT m.subject FROM memberships m WHERE m.tenant_id=c.tenant_id AND m.active AND m.role IN ('owner','admin')
 ORDER BY m.subject=c.handler,m.role='admin',m.subject LIMIT 1) supervisor
 FROM cases c JOIN agent_task_policies p ON p.tenant_id=c.tenant_id AND p.repository=c.repository AND p.provider=c.provider AND p.api_base_url=c.api_base_url
 WHERE p.incident_notifications;

CREATE TABLE orca_response_delivery (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
 fingerprint text NOT NULL,kind text NOT NULL,destination_id uuid NOT NULL REFERENCES notification_destinations ON DELETE CASCADE,
 destination_revision integer NOT NULL,subject text NOT NULL,identity_version uuid,attempt integer NOT NULL DEFAULT 0,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','sending','delivered','cancelled','failed')),
 next_attempt timestamptz NOT NULL DEFAULT now(),response_code integer,updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(tenant_id,fingerprint,kind,destination_id,subject)
);
CREATE INDEX orca_response_due ON orca_response_delivery(next_attempt) WHERE state IN ('sending','pending');

CREATE VIEW orca_response_targets AS
 SELECT DISTINCT c.*,n.id destination_id,n.revision destination_revision,
 CASE WHEN right(n.provider,3)='_dm' THEN coalesce(nullif(CASE WHEN c.kind<>'escalated' THEN c.handler END,''),c.supervisor) ELSE '' END subject
 FROM orca_response_cases c JOIN notification_routes r ON r.tenant_id=c.tenant_id AND r.enabled
 JOIN notification_destinations n ON n.id=r.destination_id AND n.tenant_id=c.tenant_id AND n.enabled
 WHERE agent_duty_topic(c.kind)=ANY(r.event_types) AND agent_route_match(r.repository_glob,c.repository)
 AND agent_route_match(r.branch_glob,c.branch);
