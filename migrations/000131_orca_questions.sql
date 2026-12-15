CREATE TABLE agent_orca_questions (
 id uuid PRIMARY KEY,
 attempt_id uuid NOT NULL REFERENCES agent_orca_dispatches(attempt_id) ON DELETE CASCADE,
 task_revision integer NOT NULL,
 question text NOT NULL CHECK(octet_length(question) BETWEEN 1 AND 1800),
 state text NOT NULL DEFAULT 'open' CHECK(state IN ('open','answered','sent','resumed','expired','revoked')),
 expires_at timestamptz NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 request_id uuid UNIQUE,
 answered_by text,
 answer text CHECK(octet_length(answer) BETWEEN 1 AND 2000),
 answered_at timestamptz,
 sent_at timestamptz,
 resumed_at timestamptz
);
CREATE UNIQUE INDEX agent_orca_question_pending ON agent_orca_questions(attempt_id) WHERE state IN ('open','answered');
CREATE INDEX agent_orca_question_latest ON agent_orca_questions(attempt_id,created_at DESC);

CREATE FUNCTION revoke_orca_questions() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.state <> 'running' THEN
   UPDATE agent_orca_questions SET state='revoked' WHERE attempt_id=NEW.id AND state IN ('open','answered','sent');
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_question_revoke AFTER UPDATE OF state ON agent_task_attempts
 FOR EACH ROW EXECUTE FUNCTION revoke_orca_questions();
