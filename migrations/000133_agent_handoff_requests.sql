CREATE TABLE agent_handoff_requests(
 id uuid PRIMARY KEY,
 task_id uuid NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
 revision integer NOT NULL,
 requester text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 state text NOT NULL CHECK(state IN ('requested','declined','reconciling','ready')),
 decided_by text,
 decision_id uuid UNIQUE,
 decided_at timestamptz,
 confirmed_by text,
 confirmation_id uuid UNIQUE,
 confirmed_at timestamptz,
 reconciliation text
);
CREATE UNIQUE INDEX agent_handoff_one_request ON agent_handoff_requests(task_id,revision) WHERE state<>'declined';
