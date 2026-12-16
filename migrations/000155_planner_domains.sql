-- Empty values preserve a workspace's existing shared planning boundary.
ALTER TABLE agent_task_policies ADD COLUMN planner_domain text NOT NULL DEFAULT ''
 CHECK(planner_domain='' OR planner_domain ~ '^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$');
CREATE UNIQUE INDEX orca_personal_request_once ON orca_operations_events(tenant_id,object_id)
 WHERE kind='personal' AND state='request';
