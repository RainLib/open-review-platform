-- Published material is immutable. A binding pins an exact version, never latest.
CREATE TABLE policy_skills (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 name text NOT NULL, version integer NOT NULL CHECK(version>0),
 state text NOT NULL CHECK(state IN ('draft','pending','published','rejected')),
 files jsonb NOT NULL, digest text NOT NULL, origin text NOT NULL DEFAULT '',
 stages text[] NOT NULL, author text NOT NULL, reviewer text NOT NULL DEFAULT '',
 note text NOT NULL DEFAULT '', created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(tenant_id,name,version), UNIQUE(tenant_id,name,id)
);
CREATE TABLE policy_skill_bindings (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 provider text NOT NULL, api_base_url text NOT NULL, repository text NOT NULL, branch text NOT NULL,
 name text NOT NULL, skill_id uuid NOT NULL, stage text NOT NULL,
 rule_key text NOT NULL DEFAULT '', pattern text NOT NULL DEFAULT '', reference text NOT NULL DEFAULT '',
 required boolean NOT NULL, revision integer NOT NULL DEFAULT 1, active boolean NOT NULL DEFAULT true,
 actor text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(tenant_id,name,skill_id) REFERENCES policy_skills(tenant_id,name,id),
 UNIQUE(tenant_id,provider,api_base_url,repository,branch,name,stage,rule_key,pattern)
);
CREATE TABLE policy_skill_rollbacks (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 binding_id uuid NOT NULL REFERENCES policy_skill_bindings(id) ON DELETE CASCADE,
 revision integer NOT NULL, target uuid NOT NULL REFERENCES policy_skills(id), reason text NOT NULL,
 author text NOT NULL, reviewer text NOT NULL DEFAULT '', note text NOT NULL DEFAULT '',
 state text NOT NULL DEFAULT 'pending',created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX policy_one_rollback ON policy_skill_rollbacks(binding_id,revision) WHERE state='pending';
CREATE TABLE policy_skill_events (
 seq bigserial PRIMARY KEY,tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 actor text NOT NULL,action text NOT NULL,object_id uuid NOT NULL,detail jsonb NOT NULL,created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX policy_skill_history ON policy_skill_events(tenant_id,seq DESC);
CREATE TABLE policy_review_receipts (
 run_id uuid PRIMARY KEY REFERENCES review_runs(id) ON DELETE CASCADE,
 groups jsonb NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE agent_task_plans ADD COLUMN skill_manifest jsonb;


CREATE TABLE policy_skill_retries(
 attempt_id uuid PRIMARY KEY REFERENCES agent_task_attempts(id),
 task_id uuid NOT NULL REFERENCES agent_tasks(id),
 task_revision integer NOT NULL, node_name text NOT NULL, run_id text NOT NULL,
 actor text NOT NULL, note text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(task_id,task_revision)
);
