-- Immutable, non-secret correlation only. No terminal handles, absolute paths
-- or agent output are part of the control plane's task history.
CREATE TABLE agent_orca_dispatches (
  attempt_id uuid PRIMARY KEY REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
  run_id text NOT NULL CHECK (run_id ~ '^run_[A-Za-z0-9_-]{1,128}$'),
  task_id text NOT NULL CHECK (task_id ~ '^task_[A-Za-z0-9_-]{1,128}$'),
  dispatch_id text NOT NULL UNIQUE CHECK (dispatch_id ~ '^ctx_[A-Za-z0-9_-]{1,128}$'),
  recorded_at timestamptz NOT NULL DEFAULT now()
);
