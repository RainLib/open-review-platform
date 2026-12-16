ALTER TABLE agent_issue_observations ADD COLUMN assigned boolean NOT NULL DEFAULT false,
 ADD COLUMN sender_id text NOT NULL DEFAULT '', ADD COLUMN sender_verified boolean NOT NULL DEFAULT false;

-- No adapter credentials or URLs in the control database. A route change must
-- never send a retry or cancellation to another installation.
CREATE TABLE orca_task_routes (
 task_id uuid PRIMARY KEY REFERENCES agent_tasks(id) ON DELETE CASCADE,
 binding text NOT NULL, account text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE orca_account_reservations (
 attempt_id uuid NOT NULL REFERENCES agent_task_attempts(id) ON DELETE CASCADE,
 attempt integer NOT NULL, account text NOT NULL, tokens bigint NOT NULL CHECK(tokens>0),
 micros bigint NOT NULL CHECK(micros>0), created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(attempt_id,attempt)
);
CREATE INDEX orca_account_usage ON orca_account_reservations(account,created_at);
CREATE TABLE orca_waiting (
 task_id uuid PRIMARY KEY REFERENCES agent_tasks(id) ON DELETE CASCADE,
 revision integer NOT NULL, reason text NOT NULL, checked_at timestamptz NOT NULL DEFAULT now()
);
