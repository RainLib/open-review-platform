-- Do not copy answer bodies, review text or other user data to the timeline.
CREATE FUNCTION orca_record_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE task uuid; obj uuid; status text;
BEGIN
 IF TG_TABLE_NAME='agent_duty_events' THEN
  task:=NEW.task_id; obj:=task; status:=NEW.kind;
 ELSE
  IF TG_OP='UPDATE' AND OLD.state=NEW.state THEN RETURN NEW; END IF;
  status:=NEW.state;
  CASE TG_TABLE_NAME
   WHEN 'agent_orca_questions' THEN
    SELECT task_id INTO task FROM agent_task_attempts WHERE id=NEW.attempt_id;
    obj:=NEW.id;
   WHEN 'agent_session_questions' THEN
    SELECT task_id INTO task FROM agent_task_plans WHERE id=NEW.plan_id;
    obj:=NEW.id;
   WHEN 'agent_task_plans' THEN task:=NEW.task_id;obj:=NEW.id;
   ELSE task:=NEW.task_id;obj:=NEW.attempt_id;
  END CASE;
 END IF;
 INSERT INTO orca_operations_events(tenant_id,task_id,object_id,kind,state)
 SELECT t.tenant_id,t.id,obj,TG_ARGV[0],status FROM agent_tasks t WHERE t.id=task;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_trace_duty AFTER INSERT ON agent_duty_events FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('assignment');
CREATE TRIGGER orca_trace_question AFTER INSERT OR UPDATE OF state ON agent_orca_questions FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('question');
CREATE TRIGGER orca_trace_analysis_question AFTER INSERT OR UPDATE OF state ON agent_session_questions FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('question');
CREATE TRIGGER orca_trace_plan AFTER INSERT OR UPDATE OF state ON agent_task_plans FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('code_plan');
CREATE TRIGGER orca_trace_acceptance AFTER INSERT OR UPDATE OF state ON agent_task_acceptances FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('acceptance');
CREATE TRIGGER orca_trace_merge AFTER INSERT OR UPDATE OF state ON agent_merge_ledger FOR EACH ROW EXECUTE FUNCTION orca_record_lifecycle('merge');

-- A running node cannot raise its own control-plane capacity.
ALTER TABLE agent_session_nodes ADD COLUMN operator_limit int NOT NULL DEFAULT 0 CHECK(operator_limit BETWEEN 0 AND 1024),
 ADD COLUMN operator_revision int NOT NULL DEFAULT 0;
CREATE INDEX orca_response_interventions ON review_run_interventions(tenant_id,opened_at) WHERE state IN ('open','claimed');
