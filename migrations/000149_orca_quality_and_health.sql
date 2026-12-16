-- Count one observation per execution, even when the same review uses a
-- version in multiple path groups. Incomplete work is never a successful sample.
CREATE VIEW orca_trial_outcomes AS
 WITH samples AS (
 SELECT q.tenant_id, r.id AS run, ref->>'trial' AS trial, ref->>'id' AS version_id,
   bool_and(g->>'status'='completed' AND NOT coalesce(g->'skipped','[]') ? (ref->>'name')
     AND NOT EXISTS(SELECT FROM jsonb_array_elements_text(g->'missing') line WHERE starts_with(line,'[skill:'||(ref->>'name')||':'))) AS ok
 FROM policy_review_receipts x JOIN review_runs r ON r.id=x.run_id JOIN review_requests q ON q.id=r.request_id
 CROSS JOIN LATERAL jsonb_array_elements(x.groups) g
 CROSS JOIN LATERAL jsonb_array_elements(nullif(g->'skills','null')) ref
 WHERE ref ? 'trial'
 GROUP BY 1,2,3,4 HAVING bool_and(g->>'status' IN ('completed','blocked','failed'))
 UNION ALL
 SELECT t.tenant_id,a.id,ref->>'trial',ref->>'id',a.state='succeeded' AND NOT (ref->>'name'=ANY(a.skill_skipped))
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id JOIN agent_task_plans p ON p.id=a.plan_id
 CROSS JOIN LATERAL jsonb_array_elements(nullif(p.skill_manifest,'null')) ref
 WHERE ref ? 'trial' AND ref->>'stage'=CASE WHEN t.origin_kind='pull_request' THEN 'repair' ELSE 'develop' END
 AND a.state IN ('succeeded','failed','needs_attention')
 UNION ALL
 SELECT t.tenant_id,v.id,ref->>'trial',ref->>'id',v.state='completed' AND NOT(ref->>'name'=ANY(v.skill_skipped)) AND cardinality(v.skill_missing)=0
 FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 CROSS JOIN LATERAL jsonb_array_elements(nullif(p.skill_manifest,'null')) ref
 WHERE ref ? 'trial' AND ref->>'stage'=CASE WHEN v.purpose='verification' THEN 'verify' ELSE 'plan' END
 AND v.state IN ('completed','failed','lost')
 )
 SELECT tenant_id, trial,version_id,count(*) AS total,count(*) FILTER(WHERE ok) AS passed
 FROM samples GROUP BY 1,2,3;

-- Acknowledgements are attached to a particular incident, not its category.
CREATE VIEW orca_open_alerts AS
 WITH faults AS (
 SELECT t.tenant_id,'lease_expired' AS kind,a.id AS object_id,t.id AS task_id,a.locked_until AS since_at
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id WHERE a.state='running' AND a.locked_until<now()
 UNION ALL
 SELECT t.tenant_id,'attention',t.id,t.id,t.updated_at FROM agent_tasks t WHERE t.state IN ('needs_attention','failed')
 UNION ALL
 SELECT t.tenant_id,'delivery_stalled',o.id,t.id,o.available_at FROM outbox_messages o JOIN agent_tasks t ON t.id=o.aggregate_id
 WHERE o.aggregate_type='agent_task' AND o.published_at IS NULL AND o.available_at<now()-interval '2 minutes'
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
