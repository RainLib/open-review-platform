-- A node is pinned to one trust domain. A fresh instance fences a dead process.
CREATE TABLE agent_session_nodes (
    node_id text PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    installation_id uuid NOT NULL REFERENCES provider_installations(id),
    repository text NOT NULL,
    profile text NOT NULL,
    instance_id uuid NOT NULL UNIQUE,
    capacity int NOT NULL CHECK(capacity BETWEEN 1 AND 32),
    heartbeat timestamptz NOT NULL DEFAULT now(),
    draining boolean NOT NULL DEFAULT false
);

CREATE TABLE agent_sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id uuid NOT NULL REFERENCES agent_tasks(id) ON DELETE CASCADE,
    controller text NOT NULL CHECK(controller IN ('orca','codex')),
    node_id text NOT NULL,
    profile text NOT NULL,
    plan_id uuid REFERENCES agent_task_plans(id),
    base_sha text NOT NULL,
    thread_id text,
    orca_session_id text,
    worktree_id text,
    observation text,
    observed_at timestamptz,
    detached_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((controller='codex' AND plan_id IS NOT NULL AND orca_session_id IS NULL)
        OR (controller='orca' AND orca_session_id IS NOT NULL AND worktree_id IS NOT NULL AND thread_id IS NULL))
);
CREATE INDEX agent_sessions_task ON agent_sessions(task_id,created_at DESC);
CREATE UNIQUE INDEX agent_sessions_orca ON agent_sessions(orca_session_id) WHERE detached_at IS NULL;
CREATE UNIQUE INDEX agent_sessions_thread ON agent_sessions(node_id,thread_id) WHERE thread_id IS NOT NULL;

CREATE TABLE agent_session_turns (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id uuid NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    request_id uuid NOT NULL UNIQUE,
    actor text NOT NULL,
    purpose text NOT NULL CHECK(purpose IN ('analysis','verification')),
    state text NOT NULL DEFAULT 'queued' CHECK(state IN
       ('queued','running','stopping','completed','interrupted','failed','lost','obsolete')),
    instance_id uuid,
    native_id text,
    result text NOT NULL DEFAULT '' CHECK(octet_length(result)<=16384),
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    CHECK (state='completed' OR result='')
);
CREATE UNIQUE INDEX agent_session_busy ON agent_session_turns(session_id)
    WHERE state IN ('queued','running','stopping');
CREATE INDEX agent_turn_queue ON agent_session_turns(created_at) WHERE state='queued';
CREATE INDEX agent_turn_history ON agent_session_turns(session_id,created_at DESC);

-- Keep lifecycle proof, without prompts, model output, or personal chat history.
CREATE TABLE agent_session_events (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id uuid NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    turn_id uuid,
    state text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX agent_session_event_history ON agent_session_events(session_id, seq);
CREATE FUNCTION agent_session_record_transition() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='agent_sessions' THEN
        IF TG_OP='UPDATE' AND NEW.observation IS NOT DISTINCT FROM OLD.observation
           AND NEW.detached_at IS NOT DISTINCT FROM OLD.detached_at THEN
            RETURN NEW;
        END IF;
        INSERT INTO agent_session_events(session_id,state)
        VALUES (NEW.id, CASE WHEN NEW.detached_at IS NOT NULL THEN 'detached' ELSE COALESCE(NEW.observation,'bound') END);
    ELSE
        INSERT INTO agent_session_events(session_id,turn_id,state) VALUES(NEW.session_id,NEW.id,NEW.state);
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER agent_session_transition AFTER INSERT OR UPDATE OF observation,detached_at ON agent_sessions
    FOR EACH ROW EXECUTE FUNCTION agent_session_record_transition();
CREATE TRIGGER agent_turn_transition AFTER INSERT OR UPDATE OF state ON agent_session_turns
    FOR EACH ROW EXECUTE FUNCTION agent_session_record_transition();
