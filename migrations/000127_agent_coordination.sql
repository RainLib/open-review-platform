-- Each continuation references immutable evidence, never a second writer.
ALTER TABLE agent_session_nodes ADD COLUMN pool_key text NOT NULL DEFAULT '',
 ADD COLUMN paused boolean NOT NULL DEFAULT false;
ALTER TABLE agent_sessions ADD COLUMN parent_session_id uuid REFERENCES agent_sessions(id);
ALTER TABLE agent_session_turns DROP CONSTRAINT agent_session_turns_purpose_check,
 ADD CONSTRAINT agent_session_turns_purpose_check CHECK (purpose IN ('analysis','verification','answer','followup')),
 ADD COLUMN instruction text NOT NULL DEFAULT '' CHECK (octet_length(instruction)<=4096),
 ADD COLUMN snapshot text NOT NULL DEFAULT '' CHECK (octet_length(snapshot)<=16384),
 ADD COLUMN retry_of uuid UNIQUE REFERENCES agent_session_turns(id);
CREATE INDEX agent_session_pool ON agent_sessions(node_id,profile);
CREATE INDEX agent_session_plan ON agent_sessions(plan_id);
CREATE TABLE agent_session_questions (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 source_turn uuid NOT NULL UNIQUE REFERENCES agent_session_turns(id) ON DELETE CASCADE,
 plan_id uuid NOT NULL REFERENCES agent_task_plans(id),
 question text NOT NULL CHECK(octet_length(question) BETWEEN 1 AND 1800),
 state text NOT NULL DEFAULT 'open' CHECK(state IN ('open','answered','expired','revoked')),
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL DEFAULT now()+interval '24 hours',
 answered_by text, answered_at timestamptz,
 answer_turn uuid UNIQUE REFERENCES agent_session_turns(id)
);
CREATE UNIQUE INDEX agent_session_question_open ON agent_session_questions(plan_id) WHERE state='open';

CREATE TABLE agent_task_handoffs (
 task_id uuid PRIMARY KEY REFERENCES agent_tasks(id) ON DELETE CASCADE,
 actor text NOT NULL,
 task_revision integer NOT NULL,
 previous_state text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE agent_task_interactions DROP CONSTRAINT agent_task_interactions_command_check,
 ADD CONSTRAINT agent_task_interactions_command_check CHECK(command IN ('implement','status','cancel','approve','invalid','auto','answer','takeover','followup','analyze'));
CREATE UNIQUE INDEX agent_coordinator_comment ON agent_task_interactions(tenant_id,provider,repository,issue_number,comment_external_id)
 WHERE command IN ('answer','takeover','followup','analyze') AND result='accepted';

CREATE FUNCTION agent_question_revoke() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.state<>'awaiting_approval' OR OLD.revision<>NEW.revision THEN
   UPDATE agent_session_questions SET state='revoked' WHERE state='open'
   AND plan_id IN (SELECT id FROM agent_task_plans WHERE task_id=NEW.id);
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER agent_question_revoke AFTER UPDATE OF state,revision ON agent_tasks
 FOR EACH ROW EXECUTE FUNCTION agent_question_revoke();
