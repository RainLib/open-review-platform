-- The queue and receipt history include declined and previous revisions.
-- The unique index only covers non-declined requests.
CREATE INDEX agent_handoff_task_time ON agent_handoff_requests(task_id,created_at DESC);
