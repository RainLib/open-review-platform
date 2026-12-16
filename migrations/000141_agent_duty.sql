-- One routing decision for the queue, immutable assignment history and notifier.
-- _ref identifies repeated actions on distinct questions or plans. It stays private.
CREATE FUNCTION agent_task_routing(t agent_tasks) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT raw_flow || coalesce(agent_human_assignment(t,raw_flow->>'action'),'{}'::jsonb)
 FROM (
 SELECT jsonb_strip_nulls(jsonb_build_object(
 '_ref',CASE
  WHEN h.state='reconciling' OR (h.state='requested' AND h.revision=t.revision) THEN h.id::text
  WHEN oq.state IN ('open','expired','answered') THEN oq.id::text
  WHEN sq.id IS NOT NULL THEN sq.id::text
  WHEN plan.id IS NOT NULL THEN plan.id::text
  WHEN ac.task_id IS NOT NULL THEN concat_ws('/',ac.attempt_id,ac.review_run_id,ac.head_sha)
  ELSE t.revision::text END,
 'action',CASE
 WHEN h.state='reconciling' THEN 'reconcile'
 WHEN h.state='requested' AND h.revision=t.revision AND t.state IN ('executing','execution_queued','received','awaiting_approval','needs_attention') THEN 'handoff'
 WHEN t.state IN ('cancelled','rejected','superseded') THEN NULL
 WHEN oq.state='open' AND oq.expires_at>now() AND a.locked_until>now() AND a.deadline_at>now() AND oq.task_revision=t.revision THEN 'answer'
 WHEN oq.state IN ('expired','open') OR (oq.state='answered' AND oq.expires_at<=now()) THEN 'expired'
 WHEN sq.expires_at IS NOT NULL THEN 'clarify'
 WHEN t.state='awaiting_approval' THEN 'approve'
 WHEN t.state='received' AND t.source_state='ready' THEN CASE WHEN
  (SELECT decision FROM agent_task_classifications WHERE task_id=t.id ORDER BY created_at DESC,id DESC LIMIT 1)='requires_human'
  THEN 'plan' ELSE 'investigate' END
 WHEN t.state IN ('failed','needs_attention') OR t.source_state='failed' THEN 'investigate'
 WHEN ac.state IN ('needs_attention','checks_failed') THEN 'review'
 WHEN m.state='merged' OR preview.outcome='merged' THEN NULL
 WHEN m.state='needs_attention' THEN 'merge_check'
 WHEN ac.state='awaiting_acceptance' AND ac.decision='' THEN CASE
   WHEN preview.started_at IS NOT NULL OR m.worker_id IS NOT NULL THEN NULL
   WHEN preview.revoked_at IS NULL AND preview.expires_at>now() AND preview.approved_by IS NOT NULL THEN NULL
   WHEN preview.outcome IN ('blocked','policy_hold','ready') THEN 'merge_check'
   WHEN preview.outcome IN ('draft','eligible') AND preview.checked_at>now()-interval '2 minutes'
    AND ac.provider_head_sha=ac.head_sha AND ac.provider_observed_at>now()-interval '2 minutes'
    AND preview.policy_revision=t.policy_revision AND preview.revoked_at IS NULL AND preview.approved_by IS NULL THEN 'merge'
   ELSE 'accept' END
 END,
 'due',CASE WHEN oq.state IN ('open','expired') THEN oq.expires_at ELSE sq.expires_at END,'node',nullif(d.node_name,''),'waiting',w.reason,
 'handoff',h.state,'delivery',CASE WHEN m.state='merged' OR preview.outcome='merged' THEN 'merged' ELSE ac.state END
 )) AS raw_flow
 FROM (VALUES (1)) singleton(v)
 LEFT JOIN LATERAL (SELECT id,state,locked_until,deadline_at FROM agent_task_attempts WHERE task_id=t.id ORDER BY created_at DESC,id DESC LIMIT 1) a ON true
 LEFT JOIN agent_orca_dispatches d ON d.attempt_id=a.id
 LEFT JOIN LATERAL (SELECT id,state,expires_at,task_revision FROM agent_orca_questions WHERE attempt_id=a.id ORDER BY created_at DESC,id DESC LIMIT 1) oq ON a.state='running' AND t.state='executing'
 LEFT JOIN LATERAL (SELECT id FROM agent_task_plans WHERE task_id=t.id ORDER BY revision DESC LIMIT 1) plan ON t.state='awaiting_approval'
 LEFT JOIN agent_session_questions sq ON sq.plan_id=plan.id AND sq.state='open' AND sq.expires_at>now()
 LEFT JOIN LATERAL (SELECT id,state,revision FROM agent_handoff_requests WHERE task_id=t.id ORDER BY created_at DESC LIMIT 1) h ON true
 LEFT JOIN orca_waiting w ON w.task_id=t.id AND w.revision=t.revision AND t.state='execution_queued'
 LEFT JOIN agent_task_acceptances ac ON ac.task_id=t.id AND ac.attempt_id=a.id AND ac.state<>'superseded'
 LEFT JOIN agent_merge_ledger m ON m.attempt_id=ac.attempt_id AND m.head_sha=ac.head_sha
 LEFT JOIN agent_merge_previews preview ON preview.attempt_id=ac.attempt_id AND preview.review_run_id=ac.review_run_id
 ) info
$$;

CREATE FUNCTION agent_duty_binding(f jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
 SELECT f - ARRAY['node','handoff','waiting','delivery','due']
$$;

ALTER TABLE tenants ADD COLUMN agent_duty_timeout interval NOT NULL DEFAULT interval '1 hour'
 CHECK (agent_duty_timeout BETWEEN interval '1 minute' AND interval '30 days');

CREATE TABLE agent_duty_events (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 task_id uuid NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind IN ('assigned','reassigned','reminder','escalated','closed')),
 binding jsonb NOT NULL,
 supervisor text,
 due_at timestamptz NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX agent_duty_history ON agent_duty_events(task_id,seq DESC);

CREATE TABLE agent_duties (
 task_id uuid PRIMARY KEY REFERENCES agent_tasks(id) ON DELETE CASCADE,
 binding jsonb NOT NULL,
 due_at timestamptz NOT NULL,
 remind_at timestamptz NOT NULL,
 reminded_at timestamptz,
 escalated_at timestamptz,
 supervisor text,
 latest bigint NOT NULL REFERENCES agent_duty_events(seq),
 next_check timestamptz NOT NULL
);
CREATE INDEX agent_duty_timer ON agent_duties(next_check,task_id);

-- One independent outbox entry per matching destination, never per route.
CREATE TABLE agent_duty_deliveries (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 event_seq bigint NOT NULL REFERENCES agent_duty_events(seq) ON DELETE CASCADE,
 destination_id uuid NOT NULL REFERENCES notification_destinations(id) ON DELETE CASCADE,
 destination_revision integer NOT NULL,
 target_branch text NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','sending','delivered','failed','cancelled')),
 attempt int NOT NULL DEFAULT 0,
 response_code integer,
 next_attempt timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(event_seq,destination_id)
);
CREATE INDEX agent_duty_pending ON agent_duty_deliveries(next_attempt,id) WHERE state IN ('pending','sending');

CREATE FUNCTION agent_route_match(pattern text, val text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT CASE WHEN right(pattern,1)='*' THEN starts_with(lower(trim(val)),lower(left(pattern,-1)))
 ELSE lower(trim(val))=lower(pattern) END
$$;
CREATE FUNCTION agent_duty_topic(kind text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
 SELECT 'agent.task.' || CASE WHEN kind='reassigned' THEN 'assigned' ELSE kind END
$$;

-- Called with the task locked. A reassignment retains the original deadline.
-- Time comparisons also run from notifier, without a console visit.
CREATE FUNCTION refresh_agent_duty(task uuid) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 t agent_tasks;
 d agent_duties;
 f jsonb;
 b jsonb;
 stamp timestamptz := clock_timestamp();
 timeout_interval interval;
 kind text;
 branch text;
 leader text;
 previous bigint;
BEGIN
 SELECT * INTO t FROM agent_tasks WHERE id=task FOR UPDATE;
 IF NOT FOUND THEN RETURN; END IF;
 SELECT * INTO d FROM agent_duties WHERE task_id=task;
 previous:=d.latest;
 f:=agent_task_routing(t);
 b:=agent_duty_binding(f);
 IF NOT (b ? 'action') THEN
   IF d.task_id IS NULL THEN RETURN; END IF;
   kind:='closed';
 ELSE
   IF d.task_id IS NULL OR d.binding->>'action'<>b->>'action' OR d.binding->>'_ref' IS DISTINCT FROM b->>'_ref' THEN
     IF d.task_id IS NOT NULL THEN
       INSERT INTO agent_duty_events(task_id,kind,binding,supervisor,due_at)
         VALUES(task,'closed',d.binding,d.supervisor,d.due_at);
     END IF;
     SELECT agent_duty_timeout INTO timeout_interval FROM tenants WHERE id=t.tenant_id;
     d.due_at:=least(stamp+timeout_interval,(f->>'due')::timestamptz);
     d.remind_at:=stamp+(d.due_at-stamp)/2;
     d.reminded_at:=NULL;
     d.escalated_at:=NULL;
     d.supervisor:=NULL;
     kind:='assigned';
   ELSIF d.binding<>b THEN
     kind:='reassigned';
   END IF;
   IF NOT (d.binding ? 'handler') AND b ? 'handler' AND stamp<d.due_at AND b->>'action'<>'expired' THEN
     d.escalated_at:=NULL;
     d.supervisor:=NULL;
   END IF;
   d.binding:=b;
   IF d.escalated_at IS NOT NULL OR stamp>=d.due_at OR b->>'action'='expired' OR NOT (b ? 'handler') THEN
     -- Escalation is a request for coordination, never an approval grant.
     SELECT m.subject INTO leader FROM memberships m
       WHERE m.tenant_id=t.tenant_id AND m.active AND m.role IN ('owner','admin')
       ORDER BY (m.subject IS NOT DISTINCT FROM (b->>'handler')),m.role='admin',m.subject LIMIT 1;
     IF d.escalated_at IS NULL OR d.supervisor IS DISTINCT FROM leader THEN
       IF kind IS NOT NULL THEN
         INSERT INTO agent_duty_events(task_id,kind,binding,due_at) VALUES(task,kind,b,d.due_at);
       END IF;
       kind:='escalated';
       d.escalated_at:=stamp;
       d.supervisor:=leader;
     END IF;
   ELSIF d.reminded_at IS NULL AND stamp>=d.remind_at AND kind IS NULL THEN
     kind:='reminder';
     d.reminded_at:=stamp;
   END IF;
   d.next_check:=least(stamp+interval '1 minute',
      CASE WHEN d.escalated_at IS NULL THEN CASE WHEN d.reminded_at IS NULL THEN d.remind_at ELSE d.due_at END END,
      CASE WHEN (f->>'due')::timestamptz>stamp THEN (f->>'due')::timestamptz END);
 END IF;

 IF kind IS NOT NULL THEN
   INSERT INTO agent_duty_events(task_id,kind,binding,supervisor,due_at)
     VALUES(task,kind,d.binding,d.supervisor,d.due_at) RETURNING seq INTO d.latest;
   UPDATE agent_duty_deliveries SET state='cancelled',updated_at=stamp
     WHERE event_seq=previous AND state='pending';
   IF kind='closed' THEN
     DELETE FROM agent_duties WHERE task_id=task;
     RETURN;
   END IF;
   branch:=coalesce(t.source_base_ref,'');
   IF t.origin_kind='pull_request' THEN
     SELECT source_base_ref INTO branch FROM agent_tasks WHERE tenant_id=t.tenant_id
       AND installation_id=t.installation_id AND repository=t.repository AND execution_branch=t.execution_branch
       AND origin_kind='issue' ORDER BY created_at,id LIMIT 1;
   END IF;
   INSERT INTO agent_duty_deliveries(event_seq,destination_id,destination_revision,target_branch)
     SELECT DISTINCT d.latest,n.id,n.revision,coalesce(branch,'') FROM notification_routes r
      JOIN notification_destinations n ON n.id=r.destination_id AND n.tenant_id=r.tenant_id
      WHERE r.tenant_id=t.tenant_id AND r.enabled AND n.enabled
       AND agent_duty_topic(kind)=ANY(r.event_types)
       AND agent_route_match(r.repository_glob,t.repository)
       AND agent_route_match(r.branch_glob,coalesce(branch,''));
 END IF;
 INSERT INTO agent_duties(task_id,binding,due_at,remind_at,reminded_at,escalated_at,supervisor,latest,next_check)
 VALUES(task,d.binding,d.due_at,d.remind_at,d.reminded_at,d.escalated_at,d.supervisor,d.latest,d.next_check)
 ON CONFLICT(task_id) DO UPDATE SET binding=excluded.binding,due_at=excluded.due_at,
   remind_at=excluded.remind_at,reminded_at=excluded.reminded_at,escalated_at=excluded.escalated_at,
   supervisor=excluded.supervisor,latest=excluded.latest,next_check=excluded.next_check;
END $$;


-- Defer until commit to record only complete, committed transitions. A short
-- lived question can close between scheduler ticks without losing its trail.
CREATE FUNCTION agent_duty_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 row_data jsonb;
 target uuid;
 tenant uuid;
BEGIN
 IF TG_OP='DELETE' THEN row_data:=to_jsonb(OLD); ELSE row_data:=to_jsonb(NEW); END IF;
 CASE TG_TABLE_NAME
 WHEN 'agent_tasks' THEN target:=(row_data->>'id')::uuid;
 WHEN 'agent_orca_questions' THEN
   SELECT task_id INTO target FROM agent_task_attempts WHERE id=(row_data->>'attempt_id')::uuid;
 WHEN 'agent_session_questions' THEN
   SELECT task_id INTO target FROM agent_task_plans WHERE id=(row_data->>'plan_id')::uuid;
 WHEN 'agent_issue_assignments' THEN
   FOR target IN SELECT t.id FROM agent_tasks root JOIN agent_tasks t
    ON root.tenant_id=t.tenant_id AND root.installation_id=t.installation_id AND t.execution_branch=root.execution_branch
    JOIN agent_duties d ON d.task_id=t.id WHERE root.origin_kind='issue'
     AND root.installation_id=(row_data->>'installation_id')::uuid AND root.repository=row_data->>'repository'
     AND root.origin_number=(row_data->>'issue_number')::int ORDER BY t.id
   LOOP PERFORM refresh_agent_duty(target); END LOOP;
   RETURN NULL;
 WHEN 'memberships','provider_actor_mappings','tenants','agent_task_policies' THEN
   tenant:=coalesce(row_data->>'tenant_id',row_data->>'id')::uuid;
   FOR target IN SELECT d.task_id FROM agent_duties d JOIN agent_tasks t ON t.id=d.task_id
     WHERE t.tenant_id=tenant ORDER BY t.id
   LOOP PERFORM refresh_agent_duty(target); END LOOP;
   RETURN NULL;
 ELSE target:=(row_data->>'task_id')::uuid;
 END CASE;
 IF target IS NOT NULL THEN PERFORM refresh_agent_duty(target); END IF;
 RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER duty_task AFTER INSERT OR UPDATE OF state,revision,source_state,requested_by,intake_actor_id
 ON agent_tasks DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed();
CREATE CONSTRAINT TRIGGER duty_approval AFTER UPDATE OF allow_agent_plan_self_approval
 ON tenants DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed();
CREATE CONSTRAINT TRIGGER duty_membership AFTER INSERT OR DELETE OR UPDATE OF role,active,subject
 ON memberships DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed();
CREATE CONSTRAINT TRIGGER duty_policy AFTER UPDATE OF updated_by
 ON agent_task_policies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed();
CREATE CONSTRAINT TRIGGER duty_attempt AFTER INSERT OR UPDATE OF state
 ON agent_task_attempts DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed();
DO $$
DECLARE tab text; target uuid;
BEGIN
 FOREACH tab IN ARRAY ARRAY['agent_task_plans','agent_handoff_requests','agent_orca_questions',
  'agent_session_questions','agent_task_acceptances','agent_merge_ledger','agent_merge_previews',
  'agent_task_classifications','agent_issue_assignments','provider_actor_mappings']
 LOOP
  EXECUTE format('CREATE CONSTRAINT TRIGGER duty_changed AFTER INSERT OR UPDATE OR DELETE ON %I DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION agent_duty_changed()',tab);
 END LOOP;
 FOR target IN SELECT id FROM agent_tasks WHERE state NOT IN ('rejected','superseded') ORDER BY id
 LOOP PERFORM refresh_agent_duty(target); END LOOP;
END $$;
