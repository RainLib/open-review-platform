-- Optional deployment-owned admission override. Default is the repository policy.
CREATE TABLE agent_issue_intake (
 policy_id uuid PRIMARY KEY REFERENCES agent_task_policies(id) ON DELETE CASCADE,
 installation_id uuid NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
 shadow boolean NOT NULL DEFAULT true,
 reconcile boolean NOT NULL DEFAULT false,
 since_at timestamptz NOT NULL DEFAULT now()-interval '1 day',
 scan_started_at timestamptz,
 page_index integer NOT NULL DEFAULT 1 CHECK(page_index>0),
 next_poll timestamptz NOT NULL DEFAULT now(),
 claim_id uuid,
 last_success timestamptz,
 failures integer NOT NULL DEFAULT 0
);
CREATE TABLE agent_issue_observations (
 installation_id uuid NOT NULL REFERENCES provider_installations(id) ON DELETE CASCADE,
 repository text NOT NULL, issue_number integer NOT NULL,
 source_time timestamptz NOT NULL, revision text NOT NULL,
 selected boolean NOT NULL, shadow boolean NOT NULL,
 action text NOT NULL, observed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(installation_id,repository,issue_number)
);
