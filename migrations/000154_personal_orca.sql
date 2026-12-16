-- An employee receipt is not a worker lease or a verification result.
CREATE TABLE orca_personal_receipts(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 handoff_id uuid NOT NULL REFERENCES agent_handoff_requests(id) ON DELETE CASCADE,
 subject text NOT NULL,
 workspace_fingerprint text NOT NULL CHECK(workspace_fingerprint ~ '^[0-9a-f]{64}$'),
 branch text NOT NULL CHECK(length(branch) BETWEEN 1 AND 200),
 head_sha text NOT NULL CHECK(head_sha ~ '^[0-9a-f]{40}$'),
 action text NOT NULL CHECK(action IN ('bind','report')),
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(handoff_id,action,head_sha)
);
CREATE UNIQUE INDEX orca_one_personal_tree ON orca_personal_receipts(handoff_id) WHERE action='bind';
CREATE INDEX orca_personal_handoffs ON agent_handoff_requests(requester,task_id,created_at DESC);
