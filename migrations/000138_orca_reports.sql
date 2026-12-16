-- Distinct from scheduling authority: a stale report cannot issue a lease.
CREATE TABLE orca_pool_reports (
 policy_id uuid PRIMARY KEY REFERENCES agent_task_policies(id) ON DELETE CASCADE,
 installation_id uuid NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
 report jsonb NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE orca_pool_commands (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 policy_id uuid NOT NULL REFERENCES orca_pool_reports(policy_id) ON DELETE CASCADE,
 installation_id uuid NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
 node text NOT NULL, run_id text NOT NULL, action text NOT NULL CHECK(action IN ('pause','drain')),
 actor text NOT NULL, requested_at timestamptz NOT NULL DEFAULT now(),
 applied_at timestamptz
);
CREATE INDEX orca_pool_commands_pending ON orca_pool_commands(policy_id,requested_at) WHERE applied_at IS NULL;
