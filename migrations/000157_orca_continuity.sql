-- Managed GitHub installs share an upstream identity, but retain one local
-- installation per repository. Legacy and cross-tenant ownership stay exclusive.
DROP INDEX provider_installations_active_identity_uq;
CREATE UNIQUE INDEX provider_installations_active_identity_uq ON provider_installations(provider,api_base_url,external_id)
 WHERE active AND NOT(provider='github' AND credential_ref LIKE 'bot:%');
CREATE UNIQUE INDEX bot_github_repository ON provider_installations(api_base_url,lower(repository_scope))
 WHERE active AND provider='github' AND credential_ref LIKE 'bot:%';
CREATE FUNCTION check_github_install_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.provider='github' AND NEW.active THEN
   PERFORM pg_advisory_xact_lock(hashtextextended(NEW.api_base_url,156));
   IF EXISTS(SELECT FROM provider_installations i WHERE i.provider='github' AND i.active AND i.id<>NEW.id
    AND i.api_base_url=NEW.api_base_url AND i.external_id=NEW.external_id
    AND (i.tenant_id<>NEW.tenant_id OR (i.credential_ref LIKE 'bot:%')<>(NEW.credential_ref LIKE 'bot:%'))) THEN
     RAISE unique_violation USING MESSAGE='active installation owner conflict';
   END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER check_github_install_owner BEFORE INSERT OR UPDATE OF active,credential_ref,tenant_id,external_id,api_base_url
 ON provider_installations FOR EACH ROW EXECUTE FUNCTION check_github_install_owner();

ALTER TABLE agent_task_interactions ADD COLUMN instance_api text NOT NULL DEFAULT '';
UPDATE agent_task_interactions r SET instance_api=t.api_base_url FROM agent_tasks t WHERE r.task_id=t.id;
DROP INDEX agent_coordinator_comment;
CREATE UNIQUE INDEX agent_coordinator_comment ON agent_task_interactions(tenant_id,provider,instance_api,repository,issue_number,comment_external_id)
 WHERE command IN ('answer','takeover','followup','analyze') AND result='accepted';
ALTER TABLE agent_task_interactions DROP CONSTRAINT agent_task_interactions_command_check,
 ADD CONSTRAINT agent_task_interactions_command_check CHECK(command IN ('implement','status','cancel','approve','invalid','auto','answer','takeover','followup','analyze','help'));

-- Already revoked automation can be reconciled, never silently marked ready.
INSERT INTO agent_handoff_requests(id,task_id,revision,requester,state,created_at,decided_by,decision_id,decided_at)
 SELECT gen_random_uuid(),h.task_id,h.task_revision,h.actor,'reconciling',h.created_at,h.actor,gen_random_uuid(),h.created_at
 FROM agent_task_handoffs h JOIN agent_tasks t ON t.id=h.task_id AND t.state='cancelled'
 WHERE NOT EXISTS(SELECT FROM agent_handoff_requests x WHERE x.task_id=h.task_id AND x.state<>'declined')
 ON CONFLICT DO NOTHING;

ALTER TABLE bot_connections ADD COLUMN pending_policy boolean NOT NULL DEFAULT false,
 ADD COLUMN failure_since timestamptz, ADD COLUMN queue_depth integer NOT NULL DEFAULT 0,
 ADD COLUMN queue_failed integer NOT NULL DEFAULT 0, ADD COLUMN queue_since timestamptz;
ALTER TABLE bot_deliveries ADD COLUMN outcome text NOT NULL DEFAULT '',
 ADD COLUMN reason text NOT NULL DEFAULT '', ADD COLUMN task_id uuid, ADD COLUMN run_id uuid,
 ADD COLUMN attempts integer NOT NULL DEFAULT 1;

ALTER TABLE work_plan_items ADD COLUMN consumer_seen_at timestamptz;
CREATE INDEX orca_unconsumed_work ON outbox_messages(aggregate_id,published_at)
 WHERE aggregate_type IN ('agent_task','work_plan_item') AND published_at IS NOT NULL;
CREATE OR REPLACE VIEW orca_open_alerts AS
 WITH faults AS (
 SELECT t.tenant_id,'lease_expired' AS kind,a.id AS object_id,t.id AS task_id,a.locked_until AS since_at
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id WHERE a.state='running' AND a.locked_until<now()
 UNION ALL
 SELECT t.tenant_id,'attention',t.id,t.id,t.updated_at FROM agent_tasks t WHERE t.state IN ('needs_attention','failed')
 UNION ALL
 SELECT t.tenant_id,'delivery_stalled',o.id,t.id,o.available_at FROM outbox_messages o JOIN agent_tasks t ON t.id=o.aggregate_id
 WHERE o.aggregate_type='agent_task' AND o.published_at IS NULL AND o.available_at<now()-interval '2 minutes'
 UNION ALL
 SELECT p.tenant_id,'delivery_stalled',o.id,i.agent_task_id,o.available_at
 FROM outbox_messages o JOIN work_plan_items i ON i.id=o.aggregate_id JOIN work_plans p ON p.id=i.plan_id
 WHERE o.aggregate_type='work_plan_item' AND o.published_at IS NULL AND o.available_at<now()-interval '2 minutes' AND p.state='approved'
 AND (o.payload->>'generation')::text=i.generation::text AND i.admitted_at IS NULL
 UNION ALL
 SELECT p.tenant_id,'delivery_stalled',o.id,i.agent_task_id,o.published_at
 FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id JOIN LATERAL (
 SELECT id,published_at FROM outbox_messages WHERE aggregate_type='work_plan_item' AND aggregate_id=i.id AND payload->>'generation'=i.generation::text
 AND published_at IS NOT NULL ORDER BY published_at,id LIMIT 1)o ON true
 WHERE p.state='approved' AND o.published_at<now()-interval '2 minutes' AND i.issue_state='queued' AND i.admitted_at IS NULL
 UNION ALL
 SELECT p.tenant_id,'admission_stalled',i.id,NULL,o.first_ready
 FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id JOIN LATERAL (
 SELECT min(available_at) first_ready FROM outbox_messages WHERE aggregate_type='work_plan_item'
 AND aggregate_id=i.id AND payload->>'generation'=i.generation::text AND dedupe_key LIKE 'work-plan-admit:%') o ON true
 WHERE p.state='approved' AND i.issue_state='published' AND i.error_code='' AND i.admitted_at IS NULL
 AND NOT (p.draft ? 'aggregate') AND NOT p.execution_paused AND work_plan_item_ready(i.id)
 AND (coalesce(i.node->>'handling','') NOT IN ('human','triage') OR i.decision_handling='automation')
 AND o.first_ready<now()-interval '2 minutes'
 UNION ALL
 SELECT t.tenant_id,'delivery_stalled',o.id,t.id,o.published_at
 FROM agent_tasks t JOIN LATERAL (SELECT id,published_at FROM outbox_messages WHERE aggregate_type='agent_task' AND aggregate_id=t.id
 AND topic='agent.task.execute.requested' AND payload->>'task_revision'=t.revision::text AND published_at IS NOT NULL ORDER BY published_at DESC LIMIT 1)o ON true
 WHERE t.state='execution_queued' AND o.published_at<now()-interval '2 minutes'
 AND NOT EXISTS(SELECT FROM agent_task_attempts a WHERE a.task_id=t.id AND a.task_revision=t.revision)
 UNION ALL
 SELECT b.tenant_id,'bot_offline',b.id,NULL,coalesce(b.checked_at,b.updated_at)+interval '3 minutes'
 FROM bot_connections b WHERE b.enabled AND coalesce(b.checked_at,b.updated_at)<now()-interval '3 minutes'
 UNION ALL
 SELECT b.tenant_id,'bot_failure',b.id,NULL,b.failure_since FROM bot_connections b WHERE b.failure_since IS NOT NULL
 UNION ALL
 SELECT b.tenant_id,'bot_backlog',b.id,NULL,b.queue_since FROM bot_connections b WHERE b.queue_since<now()-interval '2 minutes' OR b.queue_failed>0
 UNION ALL
 SELECT p.tenant_id,'missing_report',p.id,NULL,p.routing_changed_at FROM agent_task_policies p
 WHERE p.orca_required AND p.mode<>'disabled' AND p.routing_changed_at<=now()-interval '30 seconds'
 AND NOT EXISTS(SELECT FROM orca_pool_reports r WHERE r.policy_id=p.id)
 UNION ALL
 SELECT p.tenant_id,'pool_unavailable',p.id,NULL,r.unavailable_since FROM agent_task_policies p
 JOIN orca_pool_reports r ON r.policy_id=p.id WHERE p.mode<>'disabled' AND r.updated_at>now()-interval '30 seconds'
 AND r.unavailable_since<=now()-interval '30 seconds'
 UNION ALL
 SELECT p.tenant_id,'item_failed',i.id,i.agent_task_id,p.updated_at FROM work_plan_items i JOIN work_plans p ON p.id=i.plan_id
 WHERE p.state='approved' AND (i.issue_state='failed' OR i.error_code<>'')
 UNION ALL
 SELECT p.tenant_id,'stale_report',p.id,NULL,r.updated_at+interval '30 seconds' FROM orca_pool_reports r JOIN agent_task_policies p ON p.id=r.policy_id
 WHERE p.mode<>'disabled' AND r.updated_at<=now()-interval '30 seconds'
 UNION ALL
 SELECT t.tenant_id,'turn_lost',v.id,t.id,v.finished_at FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id
 JOIN agent_tasks t ON t.id=s.task_id WHERE v.state='lost' AND t.state='awaiting_approval' AND NOT EXISTS(
 SELECT FROM agent_sessions ns JOIN agent_session_turns nv ON nv.session_id=ns.id WHERE ns.task_id=t.id AND nv.created_at>v.created_at)
 )
 SELECT *,md5(concat_ws('/',tenant_id,kind,object_id,extract(epoch FROM since_at),
 CASE WHEN kind='item_failed' THEN (SELECT generation FROM work_plan_items WHERE id=object_id) END)) AS fingerprint FROM faults;

CREATE OR REPLACE VIEW orca_response_cases AS
 WITH cases AS (
 SELECT x.tenant_id,x.run_id id,x.id::text fingerprint,x.opened_at since_at,'review' AS action,x.repository,x.base_ref branch,
 x.review_number AS number,x.assignee_subject handler,x.provider,x.api_base_url FROM orca_review_blocks x
 UNION ALL
 SELECT a.tenant_id,a.object_id,a.fingerprint,a.since_at,a.kind,coalesce(i.repository,t.repository,p.repository,bi.repository_scope),
 coalesce(t.source_base_ref,''),coalesce(i.issue_number,t.origin_number,0),'',coalesce(i.provider,t.provider,p.provider,bi.provider),
 coalesce(i.api_base_url,t.api_base_url,p.api_base_url,bi.api_base_url)
 FROM orca_open_alerts a LEFT JOIN agent_task_policies p ON p.id=a.object_id AND p.tenant_id=a.tenant_id
 LEFT JOIN agent_tasks t ON t.id=a.task_id AND t.tenant_id=a.tenant_id
 LEFT JOIN outbox_messages o ON o.id=a.object_id AND o.aggregate_type='work_plan_item'
 LEFT JOIN work_plan_items i ON i.id=CASE WHEN a.kind='admission_stalled' THEN a.object_id ELSE o.aggregate_id END
 LEFT JOIN provider_installations bi ON bi.id=a.object_id AND bi.tenant_id=a.tenant_id
 WHERE a.kind IN ('missing_report','stale_report','pool_unavailable','delivery_stalled','admission_stalled','bot_offline','bot_failure','bot_backlog')
 AND NOT EXISTS(SELECT FROM orca_alert_ack k WHERE k.tenant_id=a.tenant_id AND k.fingerprint=a.fingerprint)
 )
 SELECT c.*,p.id policy_id, CASE WHEN c.since_at<=now()-interval '30 minutes' THEN 'escalated'
 WHEN c.since_at<=now()-interval '15 minutes' THEN 'reminder' ELSE 'assigned' END AS kind,
 (SELECT m.subject FROM memberships m WHERE m.tenant_id=c.tenant_id AND m.active AND m.role IN ('owner','admin')
 ORDER BY m.subject=c.handler,m.role='admin',m.subject LIMIT 1) supervisor
 FROM cases c JOIN agent_task_policies p ON p.tenant_id=c.tenant_id AND p.repository=c.repository AND p.provider=c.provider AND p.api_base_url=c.api_base_url
 WHERE p.incident_notifications;

ALTER TABLE orca_personal_receipts ADD COLUMN mirror_state text NOT NULL DEFAULT 'pending',
 ADD COLUMN mirror_checked_at timestamptz;
