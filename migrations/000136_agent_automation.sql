-- No grants are inferred from a legacy workflow opt-in.
CREATE TABLE agent_analysis_permits (
 id uuid PRIMARY KEY,
 task_id uuid NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
 plan_id uuid NOT NULL UNIQUE REFERENCES agent_task_plans(id) ON DELETE CASCADE,
 plan_sha text NOT NULL, base_sha text NOT NULL, policy_revision int NOT NULL,
 actor text NOT NULL, expires_at timestamptz NOT NULL,
 revoked_at timestamptz, invoked_by text, turn_id uuid UNIQUE REFERENCES agent_session_turns(id) ON DELETE CASCADE
);

CREATE TABLE agent_merge_previews (
 attempt_id uuid PRIMARY KEY REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
 task_id uuid NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
 review_run_id uuid NOT NULL REFERENCES review_runs(id),
 id uuid NOT NULL UNIQUE, checked_at timestamptz NOT NULL,
 outcome text NOT NULL CHECK (outcome IN ('observing','policy_hold','blocked','retry','ready','draft','eligible','merged')),
 authority jsonb, policy_revision int NOT NULL,
 approved_by text, approval_id uuid UNIQUE, expires_at timestamptz, revoked_at timestamptz,
 started_at timestamptz, result_sha text
);
CREATE INDEX agent_merge_preview_task ON agent_merge_previews(task_id);
-- Before upgrade, a retry may already have reached the provider.
UPDATE agent_merge_ledger SET state='needs_attention'
 WHERE state IN ('ready','retry') AND (attempts>0 OR worker_id IS NOT NULL);
