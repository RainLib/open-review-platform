-- Each code identifies one delivery, not a task or a user. Existing deliveries
-- stay read-only. A retry keeps the same code and task revision.
ALTER TABLE agent_duty_deliveries ADD COLUMN reply_code text UNIQUE,
 ADD COLUMN reply_revision integer;

CREATE TABLE agent_dm_replies (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 delivery_id uuid NOT NULL REFERENCES agent_duty_deliveries(id) ON DELETE CASCADE,
 event_hash text NOT NULL UNIQUE,
 command text NOT NULL CHECK(command IN ('ack','note','answer','request_takeover','approve_plan','approve_takeover','decline_takeover','unknown')),
 result text NOT NULL CHECK(result IN ('applied','stale','forbidden','invalid','blocked')),
 note text CHECK (note IS NULL OR (command='note' AND result='applied' AND octet_length(note) BETWEEN 1 AND 2000)),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 feedback text NOT NULL DEFAULT 'pending' CHECK(feedback IN ('pending','sending','delivered','failed','cancelled')),
 attempt integer NOT NULL DEFAULT 0,
 next_attempt timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX agent_dm_history ON agent_dm_replies(delivery_id,created_at);
CREATE INDEX agent_dm_feedback ON agent_dm_replies(next_attempt,id) WHERE feedback IN ('pending','sending');
