-- A policy can opt into mandatory signed routing independently of Issue selection.
ALTER TABLE agent_task_policies ADD COLUMN orca_required boolean NOT NULL DEFAULT false,
 ADD COLUMN routing_revision integer NOT NULL DEFAULT 0, ADD COLUMN routing_changed_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE orca_pool_reports ADD COLUMN unavailable_since timestamptz;
CREATE FUNCTION orca_pool_health() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT FROM jsonb_array_elements(nullif(NEW.report->'Nodes','null')) n WHERE n->>'State'='ready') THEN
   NEW.unavailable_since:=NULL;
 ELSE
   NEW.unavailable_since:=coalesce(OLD.unavailable_since,now());
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_pool_health BEFORE INSERT OR UPDATE OF report ON orca_pool_reports FOR EACH ROW EXECUTE FUNCTION orca_pool_health();
UPDATE orca_pool_reports SET report=report;

-- Associate early lifecycle events when the parent link is created. Repair
-- descendants inherit the plan through the tenant-scoped execution branch.
CREATE VIEW orca_task_lineage AS
 SELECT t.tenant_id,t.id task_id,i.plan_id,i.id item_id FROM agent_tasks t
 JOIN agent_tasks root ON root.tenant_id=t.tenant_id AND root.execution_branch=t.execution_branch
 JOIN work_plan_items i ON i.agent_task_id=root.id JOIN work_plans p ON p.id=i.plan_id AND p.tenant_id=t.tenant_id;
CREATE FUNCTION orca_link_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.task_id IS NOT NULL AND NEW.plan_id IS NULL THEN
  SELECT plan_id INTO NEW.plan_id FROM orca_task_lineage WHERE task_id=NEW.task_id AND tenant_id=NEW.tenant_id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_link_event BEFORE INSERT ON orca_operations_events FOR EACH ROW EXECUTE FUNCTION orca_link_event();
CREATE FUNCTION orca_link_item() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE orca_operations_events e SET plan_id=l.plan_id FROM orca_task_lineage l
 WHERE l.item_id=NEW.id AND e.tenant_id=l.tenant_id AND e.task_id=l.task_id AND e.plan_id IS NULL;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_link_item AFTER INSERT OR UPDATE OF agent_task_id ON work_plan_items
 FOR EACH ROW WHEN (NEW.agent_task_id IS NOT NULL) EXECUTE FUNCTION orca_link_item();
UPDATE orca_operations_events e SET plan_id=l.plan_id FROM orca_task_lineage l
 WHERE e.task_id=l.task_id AND e.tenant_id=l.tenant_id AND e.plan_id IS NULL;

-- Count one observation per execution, even when the same review uses a
-- version in multiple path groups. Incomplete work is never a successful sample.
CREATE OR REPLACE VIEW orca_trial_outcomes AS
 WITH samples AS (
 SELECT q.tenant_id, r.id AS run, ref->>'trial' AS trial, ref->>'id' AS version_id,
   bool_and(g->>'status'='completed' AND NOT coalesce(g->'skipped','[]') ? (ref->>'name')
     AND NOT EXISTS(SELECT FROM jsonb_array_elements_text(g->'missing') line WHERE starts_with(line,'[skill:'||(ref->>'name')||':'))) AS ok,
   jsonb_build_array(q.provider,q.api_base_url,q.repository,q.review_number) subject,
   bool_or(g->>'status' NOT IN ('completed','blocked','failed')) pending
 FROM policy_review_receipts x JOIN review_runs r ON r.id=x.run_id JOIN review_requests q ON q.id=r.request_id
 CROSS JOIN LATERAL jsonb_array_elements(x.groups) g
 CROSS JOIN LATERAL jsonb_array_elements(nullif(g->'skills','null')) ref
 WHERE ref ? 'trial'
 GROUP BY 1,2,3,4,6
 UNION ALL
 SELECT t.tenant_id,a.id,ref->>'trial',ref->>'id',a.state='succeeded' AND NOT (ref->>'name'=ANY(a.skill_skipped)),
   jsonb_build_array(t.provider,t.api_base_url,t.repository,t.origin_number),a.state='running'
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id JOIN agent_task_plans p ON p.id=a.plan_id
 CROSS JOIN LATERAL jsonb_array_elements(nullif(p.skill_manifest,'null')) ref
 WHERE ref ? 'trial' AND ref->>'stage'=CASE WHEN t.origin_kind='pull_request' THEN 'repair' ELSE 'develop' END
 AND a.state IN ('running','succeeded','failed','needs_attention')
 UNION ALL
 SELECT t.tenant_id,v.id,ref->>'trial',ref->>'id',v.state='completed' AND NOT(ref->>'name'=ANY(v.skill_skipped)) AND cardinality(v.skill_missing)=0,
   jsonb_build_array(t.provider,t.api_base_url,t.repository,t.origin_number),v.state IN ('queued','running','stopping')
 FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 CROSS JOIN LATERAL jsonb_array_elements(nullif(p.skill_manifest,'null')) ref
 WHERE ref ? 'trial' AND ref->>'stage'=CASE WHEN v.purpose='verification' THEN 'verify' ELSE 'plan' END
 AND v.state IN ('queued','running','stopping','completed','failed','lost')
 )
 SELECT tenant_id, trial,version_id,count(*) FILTER(WHERE NOT pending) AS total,count(*) FILTER(WHERE ok AND NOT pending) AS passed,
   count(DISTINCT subject) FILTER(WHERE NOT pending) subjects,count(*) FILTER(WHERE pending) pending
 FROM samples GROUP BY 1,2,3;

-- Acknowledgements are attached to a particular incident, not its category.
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
