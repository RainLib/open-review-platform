-- A previously accepted intermediary cannot mask a changed grandparent.
ALTER FUNCTION work_plan_current_acceptance(uuid) RENAME TO work_plan_direct_acceptance;

CREATE FUNCTION work_plan_current_acceptance(p_item_id uuid)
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
 WHERE h.item_id=p_item_id AND h.accepted_attempt_id IS NOT NULL AND NOT EXISTS (
   SELECT 1 FROM current_heads child JOIN work_plan_edges e ON e.item_id=child.item_id
   JOIN current_heads upstream ON upstream.item_id=e.prerequisite_id
   LEFT JOIN work_plan_attempt_dependencies d ON d.attempt_id=child.accepted_attempt_id
       AND d.prerequisite_id=e.prerequisite_id
   WHERE d.attempt_id IS NULL OR d.upstream_attempt_id IS DISTINCT FROM upstream.accepted_attempt_id
      OR d.head_sha IS DISTINCT FROM upstream.accepted_head_sha OR d.request_url IS DISTINCT FROM upstream.request_url
 )
$$;
