-- A versioned front-door plan does not replace native Agent tasks or approvals.
CREATE TABLE work_plans (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  idempotency_key UUID NOT NULL,
  draft JSONB NOT NULL,
  plan_sha256 TEXT NOT NULL CHECK (plan_sha256 ~ '^[0-9a-f]{64}$'),
  state TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft','approved')),
  revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
  requested_by TEXT NOT NULL,
  approved_by TEXT NOT NULL DEFAULT '',
  approved_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id,idempotency_key),
  CHECK ((state='approved') = (approved_at IS NOT NULL AND approved_by<>''))
);
CREATE INDEX work_plans_tenant_history ON work_plans(tenant_id,created_at DESC,id DESC);

CREATE TABLE work_plan_items (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  plan_id UUID NOT NULL REFERENCES work_plans(id) ON DELETE CASCADE,
  item_key TEXT NOT NULL,
  position INTEGER NOT NULL CHECK (position >= 0),
  node JSONB NOT NULL,
  installation_id UUID NOT NULL REFERENCES provider_installations(id),
  provider TEXT NOT NULL CHECK (provider IN ('github','gitlab')),
  api_base_url TEXT NOT NULL,
  repository TEXT NOT NULL,
  provider_repository_id TEXT NOT NULL CHECK (provider_repository_id<>''),
  issue_state TEXT NOT NULL DEFAULT 'unpublished' CHECK (issue_state IN ('unpublished','queued','failed','published')),
  issue_number BIGINT CHECK (issue_number > 0),
  issue_url TEXT NOT NULL DEFAULT '',
  agent_task_id UUID UNIQUE REFERENCES agent_tasks(id) ON DELETE SET NULL,
  admitted_at TIMESTAMPTZ,
  CHECK (agent_task_id IS NULL OR admitted_at IS NOT NULL),
  error_code TEXT NOT NULL DEFAULT '',
  dispatch_by TEXT NOT NULL DEFAULT '',
  admission_dispatch_after TIMESTAMPTZ NOT NULL DEFAULT now(),
  generation INTEGER NOT NULL DEFAULT 1 CHECK (generation > 0),
  UNIQUE (plan_id,id),
  UNIQUE (plan_id,item_key),
  UNIQUE (plan_id,position),
  UNIQUE (installation_id,repository,issue_number),
  CHECK ((issue_state='published') = (issue_number IS NOT NULL AND issue_url<>''))
);

CREATE TABLE work_plan_edges (
  plan_id UUID NOT NULL,
  item_id UUID NOT NULL,
  prerequisite_id UUID NOT NULL,
  PRIMARY KEY (plan_id,item_id,prerequisite_id),
  FOREIGN KEY (plan_id,item_id) REFERENCES work_plan_items(plan_id,id) ON DELETE CASCADE,
  FOREIGN KEY (plan_id,prerequisite_id) REFERENCES work_plan_items(plan_id,id) ON DELETE CASCADE,
  CHECK (item_id<>prerequisite_id)
);

-- Resolve the latest task in the same delivery lineage, including repair
-- children. A returned patch, an open/merged PR, or a human-closing an Issue
-- alone is not exact-head acceptance evidence.
CREATE FUNCTION work_plan_current_acceptance(p_item_id UUID)
RETURNS TABLE (accepted_attempt_id UUID, accepted_head_sha TEXT, request_url TEXT)
LANGUAGE sql STABLE AS $$
  SELECT attempt.id,a.head_sha,attempt.pull_request_url
  FROM work_plan_items i
  JOIN work_plans p ON p.id=i.plan_id AND p.state='approved'
  JOIN provider_installations install ON install.id=i.installation_id
    AND install.tenant_id=p.tenant_id AND install.active AND install.verification_state='verified'
  JOIN provider_repository_inventory inventory ON inventory.installation_id=i.installation_id
    AND inventory.name=i.repository AND inventory.external_id=i.provider_repository_id AND NOT inventory.archived
  JOIN agent_tasks root ON root.id=i.agent_task_id AND root.tenant_id=p.tenant_id
    AND root.installation_id=i.installation_id AND root.provider=i.provider
    AND root.api_base_url=i.api_base_url AND root.repository=i.repository
  JOIN LATERAL (
    SELECT t.id FROM agent_tasks t
    WHERE t.tenant_id=root.tenant_id AND t.execution_branch=root.execution_branch
    ORDER BY t.created_at DESC,t.id DESC LIMIT 1
  ) latest ON TRUE
  JOIN agent_task_acceptances a ON a.task_id=latest.id
  JOIN agent_task_attempts attempt ON attempt.id=a.attempt_id AND attempt.task_id=a.task_id
  WHERE i.id=p_item_id AND a.state='accepted' AND a.decision='accepted' AND a.decided_by<>'' AND a.decided_at IS NOT NULL
    AND a.provider_head_sha=a.head_sha AND a.provider_observed_at>=now()-interval '10 minutes'
    AND attempt.head_sha=a.head_sha AND attempt.state='succeeded' AND attempt.pull_request_url<>''
$$;

CREATE FUNCTION work_plan_item_accepted(p_item_id UUID) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT EXISTS (SELECT 1 FROM work_plan_current_acceptance(p_item_id))
$$;

CREATE FUNCTION work_plan_item_ready(p_item_id UUID) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT NOT EXISTS (
    SELECT 1 FROM work_plan_edges e
    WHERE e.item_id=p_item_id AND NOT work_plan_item_accepted(e.prerequisite_id)
  )
$$;

-- Evidence is copied at lease time and compared again to the current
-- acceptance before the one-use adapter start. IDs are internal only.
CREATE TABLE work_plan_attempt_dependencies (
  attempt_id UUID NOT NULL REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
  prerequisite_id UUID NOT NULL REFERENCES work_plan_items(id) ON DELETE CASCADE,
  upstream_attempt_id UUID NOT NULL,
  head_sha TEXT NOT NULL,
  request_url TEXT NOT NULL,
  PRIMARY KEY (attempt_id,prerequisite_id)
);
CREATE INDEX IF NOT EXISTS agent_tasks_execution_lineage ON agent_tasks(tenant_id,execution_branch,created_at DESC,id DESC);
CREATE INDEX work_plan_edges_item ON work_plan_edges(item_id);
CREATE INDEX work_plan_items_pending_admission ON work_plan_items(admission_dispatch_after,id)
  WHERE issue_state='published' AND admitted_at IS NULL AND error_code='';
