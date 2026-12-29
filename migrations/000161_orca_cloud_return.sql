-- Keep a record for every writer transfer, including repeated takeovers.
ALTER TABLE agent_task_handoffs DROP CONSTRAINT agent_task_handoffs_pkey,
 ADD PRIMARY KEY(task_id,task_revision), ADD COLUMN returned_at timestamptz;
CREATE UNIQUE INDEX agent_handoff_current ON agent_task_handoffs(task_id) WHERE returned_at IS NULL;

ALTER TABLE agent_handoff_requests DROP CONSTRAINT agent_handoff_requests_state_check,
 ADD CONSTRAINT agent_handoff_requests_state_check CHECK(state IN
 ('requested','declined','reconciling','ready','reassigned','terminated','accepted','cloud')),
 ADD COLUMN cloud_plan_id uuid UNIQUE REFERENCES agent_task_plans(id),
 ADD CONSTRAINT cloud_plan_required CHECK ((state='cloud')=(cloud_plan_id IS NOT NULL));

ALTER TABLE orca_personal_receipts ADD COLUMN cloud_requested_at timestamptz,
 ADD CONSTRAINT cloud_report_only CHECK (cloud_requested_at IS NULL OR action='report');
