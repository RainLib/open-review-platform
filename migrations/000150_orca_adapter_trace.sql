-- Keep checkpoints and a bounded progress signal, never the model transcript.
CREATE INDEX orca_trace_attempt_time ON orca_operations_events(object_id,recorded_at DESC) WHERE kind='adapter';
CREATE FUNCTION orca_adapter_trace() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.kind='heartbeat' AND EXISTS (
   SELECT FROM orca_operations_events WHERE kind='adapter' AND object_id=NEW.attempt_id
     AND state='heartbeat' AND recorded_at>clock_timestamp()-interval '1 minute'
 ) THEN RETURN NEW; END IF;
 INSERT INTO orca_operations_events(tenant_id,task_id,plan_id,object_id,kind,state)
 SELECT t.tenant_id,t.id,i.plan_id,a.id,'adapter',NEW.kind
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id
 LEFT JOIN work_plan_items i ON i.agent_task_id=t.id WHERE a.id=NEW.attempt_id;
 RETURN NEW;
END $$;
CREATE TRIGGER orca_trace_callback AFTER INSERT ON agent_task_adapter_events FOR EACH ROW EXECUTE FUNCTION orca_adapter_trace();
