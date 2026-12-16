CREATE TABLE agent_merge_ledger (
  attempt_id UUID PRIMARY KEY REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
  task_id UUID NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
  review_run_id UUID NOT NULL REFERENCES review_runs(id),
  head_sha TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'ready' CHECK(state IN ('ready','retry','merged','needs_attention')),
  worker_id TEXT,
  locked_until TIMESTAMPTZ,
  available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  attempts INTEGER NOT NULL DEFAULT 0,
  provider_sha TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX agent_merge_due ON agent_merge_ledger(available_at, attempt_id) WHERE state IN ('ready','retry');
