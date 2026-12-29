package store

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readOperations(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, in OperationsCommand) (any, error) {
	var raw json.RawMessage
	var err error
	switch in.Action {
	case "delivery":
		err = tx.QueryRow(ctx, deliveryOverview, tenant, in.Offset, optionalID(in.ID)).Scan(&raw)
	case "handoffs":
		err = tx.QueryRow(ctx, handoffReport, tenant, in.Offset, optionalID(in.Task)).Scan(&raw)
	case "routes":
		err = tx.QueryRow(ctx, routingSQL, tenant, in.Offset).Scan(&raw)
	case "threads":
		err = tx.QueryRow(ctx, threadsSQL, tenant, in.Offset, optionalID(in.Task)).Scan(&raw)
	case "events":
		err = tx.QueryRow(ctx, `SELECT jsonb_build_object('events',coalesce(jsonb_agg(x ORDER BY seq DESC),'[]')) FROM (
   SELECT e.seq,e.task_id,e.plan_id,e.object_id,e.kind,e.state,e.code,e.actor,e.recorded_at,t.repository,t.origin_number,
    t.state AS current_state,t.revision, d.run_id,d.node_name,d.dispatch_id,
   receipt.branch personal_branch, receipt.head_sha personal_head, a.pull_request_number, CASE WHEN a.state='running' THEN a.locked_until END lease_until
   FROM orca_operations_events e LEFT JOIN agent_tasks t ON t.id=e.task_id AND t.tenant_id=e.tenant_id
   LEFT JOIN agent_task_attempts a ON a.task_id=t.id AND a.id=e.object_id AND e.kind IN ('attempt','adapter','dispatch','acceptance','merge')
   LEFT JOIN orca_personal_receipts receipt ON e.kind='personal' AND receipt.id=e.object_id
   LEFT JOIN agent_orca_dispatches d ON d.attempt_id=a.id
   WHERE e.tenant_id=$1 AND ($2=0 OR e.seq<$2) AND ($3::uuid IS NULL OR e.task_id=$3) AND ($4::uuid IS NULL OR e.plan_id=$4)
   ORDER BY e.seq DESC LIMIT 100) x`, tenant, in.Before, optionalID(in.Task), optionalID(in.Plan)).Scan(&raw)
	case "health":
		err = tx.QueryRow(ctx, `WITH usage AS (`+tenantUsageSQL+`), incidents AS (SELECT a.*,k.actor,k.acknowledged_at,coalesce(t.repository,i.repository,p.repository,bi.repository_scope,ri.repository) repository,ri.api_base_url,ri.review_number,ri.head_sha,t.revision,t.state,i.plan_id,i.id item_id,i.generation,i.consumer_seen_at,o.published_at
   FROM orca_open_alerts a LEFT JOIN orca_review_incidents ri USING(tenant_id,fingerprint) LEFT JOIN orca_alert_ack k USING(tenant_id,fingerprint)
   LEFT JOIN agent_tasks t ON t.id=a.task_id AND t.tenant_id=a.tenant_id
   LEFT JOIN outbox_messages o ON a.kind='delivery_stalled' AND o.id=a.object_id
   LEFT JOIN provider_installations bi ON bi.id=a.object_id AND bi.tenant_id=a.tenant_id
   LEFT JOIN work_plan_items i ON i.id=coalesce(o.aggregate_id,a.object_id) AND (a.kind IN ('item_failed','admission_stalled') OR o.id IS NOT NULL)
   LEFT JOIN agent_task_policies p ON p.id=a.object_id AND p.tenant_id=a.tenant_id
   WHERE a.tenant_id=$1)
   SELECT jsonb_build_object('observed_at',now(),'usage',(SELECT to_jsonb(usage) FROM usage),
    'limits',(SELECT jsonb_build_object('revision',revision,'attempts',max_attempts,'turns',max_turns,'daily',daily_attempts,'paused',suspended) FROM orca_tenant_limits WHERE tenant_id=$1),
    'blocks',coalesce((SELECT jsonb_agg(b) FROM (SELECT run_id,repository,review_number,assignee_subject,opened_at,blocked FROM orca_review_blocks WHERE tenant_id=$1 ORDER BY opened_at DESC,run_id LIMIT 50 OFFSET $2)b),'[]'),
    'waiting',coalesce((SELECT jsonb_agg(w) FROM (SELECT * FROM orca_current_wait WHERE tenant_id=$1 ORDER BY since_at,task_id LIMIT 50 OFFSET $2)w),'[]'),
    'backlog',(SELECT count(*) FROM agent_tasks WHERE tenant_id=$1 AND state='execution_queued'),
    'unacknowledged',(SELECT count(*) FROM incidents WHERE actor IS NULL),
    'open',(SELECT count(*) FROM incidents),
    'alerts',coalesce((SELECT jsonb_agg(x) FROM (SELECT * FROM incidents ORDER BY actor IS NOT NULL,since_at,fingerprint LIMIT 50 OFFSET $2)x),'[]'))`, tenant, in.Offset).Scan(&raw)
	case "plans":
		err = tx.QueryRow(ctx, `WITH plans AS (SELECT id,draft->>'title' title,execution_paused paused,
    (draft->>'concurrency')::int approved,coalesce(nullif(execution_limit,0),(draft->>'concurrency')::int) AS slots,
    control_revision revision,created_at FROM work_plans WHERE tenant_id=$1 AND state='approved' AND NOT (draft ? 'aggregate')
    AND ($2::uuid IS NULL OR id=$2) ORDER BY created_at DESC,id LIMIT 20 OFFSET $3),
   items AS (SELECT i.id,i.plan_id,i.item_key,i.repository,i.issue_number,i.agent_task_id root_task_id,t.id agent_task_id,i.error_code,i.issue_state,i.generation,
    i.admitted_at IS NULL AND (i.issue_state='failed' OR i.issue_state='published' AND i.error_code<>'' OR
     (i.issue_state='queued' AND EXISTS(SELECT FROM outbox_messages o WHERE o.aggregate_type='work_plan_item' AND o.aggregate_id=i.id
     AND o.payload->>'generation'=i.generation::text AND o.published_at<now()-interval '2 minutes'))) retryable,
    work_plan_item_accepted(i.id) accepted,work_plan_item_ready(i.id) ready,coalesce(nullif(i.decision_handling,''),i.node->>'handling','automation') handling,
    t.state,t.revision,i.position,
    ARRAY(SELECT u.item_key FROM work_plan_edges e JOIN work_plan_items u ON u.id=e.prerequisite_id WHERE e.item_id=i.id ORDER BY u.position) AS dependencies,
    ARRAY(SELECT u.item_key FROM work_plan_edges e JOIN work_plan_items u ON u.id=e.prerequisite_id WHERE e.item_id=i.id AND NOT work_plan_item_accepted(u.id) ORDER BY u.position) AS blockers
   FROM work_plan_items i JOIN plans p ON p.id=i.plan_id LEFT JOIN agent_tasks root ON root.id=i.agent_task_id AND root.tenant_id=$1
   LEFT JOIN LATERAL (SELECT id,state,revision FROM agent_tasks WHERE tenant_id=$1 AND execution_branch=root.execution_branch ORDER BY created_at DESC,id DESC LIMIT 1)t ON true)
   SELECT jsonb_build_object('plans',coalesce(jsonb_agg(to_jsonb(p)||jsonb_build_object('items',coalesce((
     SELECT jsonb_agg(i ORDER BY i.position) FROM items i WHERE i.plan_id=p.id),'[]')) ORDER BY created_at DESC,id),'[]')) FROM plans p`, tenant, optionalID(in.Plan), in.Offset).Scan(&raw)
	case "skills":
		err = tx.QueryRow(ctx, trialOverview, tenant, in.Offset).Scan(&raw)
	}
	return raw, err
}

func optionalID(v uuid.UUID) any {
	if v == uuid.Nil {
		return nil
	}
	return v
}

// Candidate eligibility must match the picker and the locked write. An
// overlapping binding could route two versions of the same skill into one job.
const trialEligible = `c.tenant_id=b.tenant_id AND c.name=b.name AND c.version>s.version AND c.state='published'
    AND b.stage=ANY(c.stages) AND (b.reference='' OR c.files ? b.reference) AND jsonb_array_length(c.samples)>0
    AND NOT EXISTS(SELECT FROM jsonb_array_elements(s.samples) chk WHERE NOT EXISTS(
       SELECT FROM jsonb_array_elements(c.samples) nxt WHERE chk->>'key'=nxt->>'key' AND chk->>'contains'=nxt->>'contains'))
 AND NOT EXISTS (SELECT FROM policy_skill_bindings sibling WHERE sibling.tenant_id=b.tenant_id
   AND sibling.active AND sibling.id<>b.id AND sibling.name=b.name AND sibling.stage=b.stage
   AND (sibling.repository='' OR b.repository='' OR (sibling.provider,sibling.api_base_url,sibling.repository)=(b.provider,b.api_base_url,b.repository))
   AND (sibling.branch=b.branch OR sibling.branch='' OR b.branch=''))`

const trialOverview = `WITH outcomes AS MATERIALIZED (SELECT * FROM orca_trial_outcomes WHERE tenant_id=$1), selected AS (
 SELECT b.*,s.version FROM policy_skill_bindings b JOIN policy_skills s ON s.id=b.skill_id AND s.tenant_id=b.tenant_id
 WHERE b.tenant_id=$1 AND b.active ORDER BY b.updated_at DESC,b.id LIMIT 50 OFFSET $2)
 SELECT jsonb_build_object('bindings',coalesce(jsonb_agg(x),'[]')) FROM (
 SELECT b.id,b.name,b.provider,b.api_base_url,b.repository,b.branch,b.pattern,b.stage,b.revision,b.version,b.required,b.rule_key,
  coalesce((SELECT jsonb_agg(jsonb_build_object('id',c.id,'version',c.version,'checks',jsonb_array_length(c.samples)) ORDER BY c.version DESC)
    FROM policy_skills c WHERE ` + trialEligible + `),'[]') candidates,
  (SELECT jsonb_build_object('id',t.id,'actor',t.actor,'percent',t.percent,'state',t.state,'version',c.version,
     'subjects',coalesce(v.subjects,0),'pending',coalesce(v.pending,0)+coalesce(a.pending,0),'total',coalesce(v.total,0),'passed',coalesce(v.passed,0),'base_total',coalesce(a.total,0),'base_passed',coalesce(a.passed,0))
   FROM orca_skill_trials t JOIN policy_skills c ON c.id=t.candidate AND c.tenant_id=t.tenant_id
   LEFT JOIN outcomes v ON v.tenant_id=t.tenant_id AND v.trial=t.id::text AND v.version_id=t.candidate::text
   LEFT JOIN outcomes a ON a.tenant_id=t.tenant_id AND a.trial=t.id::text AND a.version_id=t.baseline::text
   WHERE t.binding_id=b.id AND t.tenant_id=b.tenant_id ORDER BY t.created_at DESC,t.id LIMIT 1) trial
 FROM selected b JOIN policy_skills s ON s.id=b.skill_id ORDER BY b.updated_at DESC,b.id)x`
