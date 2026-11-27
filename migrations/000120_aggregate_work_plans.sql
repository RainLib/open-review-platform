-- The aggregate Issue is a frozen origin, never a child coding target.
CREATE TABLE work_plan_aggregates (
  plan_id UUID PRIMARY KEY REFERENCES work_plans(id) ON DELETE CASCADE,
  analysis_id UUID NOT NULL,
  analysis_revision INTEGER NOT NULL CHECK (analysis_revision > 0),
  source_revision TEXT NOT NULL,
  installation_id UUID NOT NULL REFERENCES provider_installations(id),
  provider_repository_id TEXT NOT NULL CHECK (provider_repository_id <> ''),
  source JSONB NOT NULL,
  status_sha TEXT NOT NULL DEFAULT '',
  status_version INTEGER NOT NULL DEFAULT 0,
  UNIQUE (analysis_id, analysis_revision)
);

-- The exact commit tuple can be inspected even if a later branch push fails
-- or a newer attempt invalidates the original candidate's combined test.
CREATE TABLE work_plan_aggregate_proofs (
  plan_id UUID NOT NULL REFERENCES work_plan_aggregates(plan_id) ON DELETE CASCADE,
  proof_sha TEXT NOT NULL CHECK (proof_sha ~ '^[0-9a-f]{64}$'),
  evidence JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (plan_id, proof_sha)
);
CREATE TABLE work_plan_aggregate_attempt_proofs (
  attempt_id UUID PRIMARY KEY REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
  plan_id UUID NOT NULL,
  proof_sha TEXT NOT NULL,
  FOREIGN KEY (plan_id, proof_sha) REFERENCES work_plan_aggregate_proofs(plan_id, proof_sha) ON DELETE CASCADE
);

-- One signed attempt per member retains the existing repository publication
-- boundary. Gather those attempts only after every code plan is approved.
CREATE FUNCTION work_plan_aggregate_can_claim(p_plan_id UUID) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT count(DISTINCT t.executor_profile)=1
    AND count(*) FILTER (WHERE t.id IS NULL OR t.source_state<>'ready'
      OR t.state NOT IN ('execution_queued','executing') OR code_plan.id IS NULL
      OR code_plan.state<>'approved' OR i.issue_state<>'published')=0
  FROM work_plan_items i
  LEFT JOIN agent_tasks t ON t.id=i.agent_task_id
  LEFT JOIN LATERAL (
    SELECT id,state FROM agent_task_plans WHERE task_id=t.id ORDER BY revision DESC LIMIT 1
  ) code_plan ON TRUE
  WHERE i.plan_id=p_plan_id
$$;

-- A workspace owner registers the exact parent-to-child repository routes.
-- The provider's immutable repository ID fences recycled repository names.
CREATE TABLE work_plan_repository_groups (
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  parent_installation_id UUID NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
  parent_repository TEXT NOT NULL,
  parent_provider_repository_id TEXT NOT NULL,
  members JSONB NOT NULL CHECK (jsonb_typeof(members)='array'),
  PRIMARY KEY (tenant_id,parent_installation_id,parent_repository)
);
