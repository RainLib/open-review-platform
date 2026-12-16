-- Operational controls never rewrite an approved plan or an execution snapshot.
ALTER TABLE work_plans ADD COLUMN execution_paused boolean NOT NULL DEFAULT false,
 ADD COLUMN execution_limit integer NOT NULL DEFAULT 0 CHECK (execution_limit>=0),
 ADD COLUMN control_revision integer NOT NULL DEFAULT 0;

CREATE TABLE orca_tenant_limits (
 tenant_id uuid PRIMARY KEY REFERENCES tenants ON DELETE CASCADE,
 revision integer NOT NULL DEFAULT 1,
 max_attempts integer NOT NULL CHECK(max_attempts BETWEEN 0 AND 32768),
 max_turns integer NOT NULL CHECK(max_turns BETWEEN 0 AND 32768),
 daily_attempts integer NOT NULL CHECK(daily_attempts BETWEEN 0 AND 10000000),
 suspended boolean NOT NULL DEFAULT false
);
CREATE INDEX agent_attempt_usage ON agent_task_attempts(created_at,task_id);
CREATE TABLE orca_operations_events (
 seq bigserial PRIMARY KEY, tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
 task_id uuid, plan_id uuid, object_id uuid NOT NULL, kind text NOT NULL,
 state text NOT NULL, code text NOT NULL DEFAULT '', actor text NOT NULL DEFAULT '',
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX orca_events_tenant ON orca_operations_events(tenant_id,seq DESC);
CREATE INDEX orca_events_task ON orca_operations_events(tenant_id,task_id,seq DESC);
CREATE INDEX orca_events_plan ON orca_operations_events(tenant_id,plan_id,seq DESC);

-- Fixed projections only. Never retain prompts, raw output, URLs, payloads or secrets.
CREATE FUNCTION orca_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 tenant uuid; task uuid; plan uuid; obj uuid; status text; reason text := '';
BEGIN
 CASE TG_TABLE_NAME
 WHEN 'agent_tasks' THEN
   task:=NEW.id; obj:=task; status:=NEW.state;
   IF TG_OP='UPDATE' AND OLD.state=NEW.state THEN RETURN NEW; END IF;
 WHEN 'agent_task_attempts' THEN
   task:=NEW.task_id; obj:=NEW.id; status:=NEW.state; reason:=NEW.error_code;
   IF TG_OP='UPDATE' AND (OLD.state,OLD.attempt,OLD.error_code) IS NOT DISTINCT FROM (NEW.state,NEW.attempt,NEW.error_code) THEN RETURN NEW; END IF;
 WHEN 'agent_orca_dispatches' THEN
   SELECT task_id INTO task FROM agent_task_attempts WHERE id=NEW.attempt_id;
   obj:=NEW.attempt_id; status:='dispatched'; reason:=NEW.node_name;
 WHEN 'agent_session_turns' THEN
   SELECT task_id INTO task FROM agent_sessions WHERE id=NEW.session_id;
   obj:=NEW.id; status:=NEW.state; reason:=NEW.purpose;
   IF TG_OP='UPDATE' AND OLD.state=NEW.state THEN RETURN NEW; END IF;
 WHEN 'orca_waiting' THEN
   task:=NEW.task_id; obj:=task; status:='waiting'; reason:=NEW.reason;
   IF TG_OP='UPDATE' AND (OLD.revision,OLD.reason) IS NOT DISTINCT FROM (NEW.revision,NEW.reason) THEN RETURN NEW; END IF;
 WHEN 'work_plan_items' THEN
   plan:=NEW.plan_id; task:=NEW.agent_task_id; obj:=NEW.id;
   status:=CASE WHEN task IS NOT NULL THEN 'linked' ELSE NEW.issue_state END; reason:=NEW.error_code;
   IF TG_OP='UPDATE' AND (OLD.issue_state,OLD.error_code,OLD.agent_task_id,OLD.generation) IS NOT DISTINCT FROM (NEW.issue_state,NEW.error_code,NEW.agent_task_id,NEW.generation) THEN RETURN NEW; END IF;
   SELECT tenant_id INTO tenant FROM work_plans WHERE id=plan;
 END CASE;
 IF tenant IS NULL AND task IS NOT NULL THEN
   SELECT t.tenant_id,i.plan_id INTO tenant,plan FROM agent_tasks t LEFT JOIN work_plan_items i ON i.agent_task_id=t.id WHERE t.id=task;
 END IF;
 IF tenant IS NOT NULL THEN
   INSERT INTO orca_operations_events(tenant_id,task_id,plan_id,object_id,kind,state,code)
   VALUES(tenant,task,plan,obj,TG_ARGV[0],status,CASE WHEN reason ~ '^[a-zA-Z0-9_.-]{1,96}$' THEN reason ELSE '' END);
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_trace_task AFTER INSERT OR UPDATE OF state ON agent_tasks FOR EACH ROW EXECUTE FUNCTION orca_event('task');
CREATE TRIGGER orca_trace_attempt AFTER INSERT OR UPDATE OF state,attempt,error_code ON agent_task_attempts FOR EACH ROW EXECUTE FUNCTION orca_event('attempt');
CREATE TRIGGER orca_trace_dispatch AFTER INSERT ON agent_orca_dispatches FOR EACH ROW EXECUTE FUNCTION orca_event('dispatch');
CREATE TRIGGER orca_trace_turn AFTER INSERT OR UPDATE OF state ON agent_session_turns FOR EACH ROW EXECUTE FUNCTION orca_event('turn');
CREATE TRIGGER orca_trace_wait AFTER INSERT OR UPDATE ON orca_waiting FOR EACH ROW EXECUTE FUNCTION orca_event('placement');
CREATE TRIGGER orca_trace_item AFTER INSERT OR UPDATE OF issue_state,error_code,generation,agent_task_id ON work_plan_items FOR EACH ROW EXECUTE FUNCTION orca_event('item');

CREATE TABLE orca_skill_trials (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
 binding_id uuid NOT NULL REFERENCES policy_skill_bindings ON DELETE CASCADE, binding_revision int NOT NULL,
 baseline uuid NOT NULL REFERENCES policy_skills,candidate uuid NOT NULL REFERENCES policy_skills,
 percent integer NOT NULL CHECK(percent BETWEEN 1 AND 99),actor text NOT NULL,
 state text NOT NULL DEFAULT 'active' CHECK(state IN ('active','stopped','promoted','superseded')),
 created_at timestamptz NOT NULL DEFAULT now(), CHECK(baseline<>candidate)
);
CREATE UNIQUE INDEX one_skill_trial ON orca_skill_trials(binding_id) WHERE state='active';
CREATE FUNCTION supersede_orca_trial() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE orca_skill_trials SET state='superseded' WHERE binding_id=NEW.id AND state='active' AND binding_revision<>NEW.revision;
 RETURN NEW;
END $$;
CREATE TRIGGER supersede_trial AFTER UPDATE OF revision ON policy_skill_bindings FOR EACH ROW EXECUTE FUNCTION supersede_orca_trial();

CREATE TABLE orca_alert_ack (
 tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE, fingerprint text NOT NULL,
 actor text NOT NULL, acknowledged_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(tenant_id,fingerprint)
);
