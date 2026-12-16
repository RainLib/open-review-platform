-- Only store platform IDs from an explicit Issue snapshot. An empty array
-- clears ownership. An omitted list does not constitute an unassignment.
CREATE TABLE agent_issue_assignments (
 installation_id uuid NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
 repository text NOT NULL,
 issue_number integer NOT NULL,
 source_time timestamptz NOT NULL,
 assignee_ids text[] NOT NULL,
 PRIMARY KEY(installation_id,repository,issue_number)
);

-- Keep the original admission actor stable across unrelated edits and scans.
ALTER TABLE agent_tasks ADD COLUMN intake_actor_id text NOT NULL DEFAULT '';

-- Recompute from durable records in the same snapshot as the action. This
-- also handles expiry without a scheduled write, inactive members and policy
-- changes. Routing never grants permission to execute the action.
CREATE FUNCTION agent_human_assignment(t agent_tasks, action text)
RETURNS jsonb LANGUAGE sql STABLE STRICT AS $$
 WITH latest AS (
    SELECT created_by,approved_by FROM agent_task_plans WHERE task_id=t.id
    ORDER BY revision DESC LIMIT 1
 ), origin AS (
    SELECT r.id,r.origin_kind,r.origin_number,r.requested_by,r.intake_actor_id
    FROM agent_tasks r WHERE r.tenant_id=t.tenant_id AND r.installation_id=t.installation_id
      AND r.repository=t.repository AND r.execution_branch=t.execution_branch
      AND r.origin_kind='issue' AND (r.id=t.id OR t.parent_task_id IS NOT NULL)
    ORDER BY r.created_at,r.id LIMIT 1
 ), candidates AS (
    SELECT h.requester AS subject,1 AS rank,'handoff' AS reason
    FROM agent_handoff_requests h WHERE h.task_id=t.id AND
      ((action='handoff' AND h.state='requested' AND h.revision=t.revision)
       OR (action='reconcile' AND h.state='reconciling'))
    UNION ALL
    SELECT p.subject,2,'issue' FROM origin o
    JOIN agent_issue_assignments x ON x.installation_id=t.installation_id
      AND x.repository=t.repository AND x.issue_number=o.origin_number
    JOIN provider_actor_mappings p ON p.tenant_id=t.tenant_id AND p.provider=t.provider AND p.external_id=ANY(x.assignee_ids)
    UNION ALL
    SELECT t.requested_by,3,'requester' WHERE t.requested_by<>'policy:auto'
    UNION ALL
    SELECT o.requested_by,4,'origin' FROM origin o WHERE o.requested_by<>'policy:auto'
    UNION ALL
    SELECT p.subject,5,'intake' FROM origin o JOIN provider_actor_mappings p
      ON p.tenant_id=t.tenant_id AND p.provider=t.provider AND p.external_id=o.intake_actor_id AND o.intake_actor_id<>''
    UNION ALL
    SELECT created_by,6,'author' FROM latest
    UNION ALL
    SELECT approved_by,7,'approver' FROM latest
    UNION ALL
    SELECT updated_by,8,'policy' FROM agent_task_policies WHERE tenant_id=t.tenant_id AND provider=t.provider
      AND repository=t.repository AND api_base_url=t.api_base_url
    UNION ALL
    SELECT subject,9,'admin' FROM memberships WHERE tenant_id=t.tenant_id AND active AND role IN ('owner','admin')
 ), eligible AS (
    SELECT c.*,m.role,md5(t.id::text || ':' || c.subject) AS tie
    FROM candidates c JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=c.subject
    WHERE m.active AND m.role IN ('owner','admin','reviewer')
 ), developer AS (
    SELECT * FROM eligible ORDER BY rank,tie,subject LIMIT 1
 ), handler AS (
    SELECT e.* FROM eligible e
    WHERE (e.role IN ('owner','admin') OR action IN ('plan','investigate'))
      AND (action<>'approve' OR (SELECT allow_agent_plan_self_approval FROM tenants WHERE id=t.tenant_id)
        OR e.subject IS DISTINCT FROM (SELECT created_by FROM latest))
    ORDER BY rank,tie,subject LIMIT 1
 )
 SELECT jsonb_strip_nulls(jsonb_build_object(
    'assignee',(SELECT subject FROM developer),'assignment_reason',(SELECT reason FROM developer),
    'handler',(SELECT subject FROM handler),'handler_reason',(SELECT reason FROM handler)
 ))
$$;
