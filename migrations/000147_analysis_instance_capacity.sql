-- Admission counts only slots still held by this instance.
CREATE INDEX agent_turn_active_instance ON agent_session_turns(instance_id)
    WHERE state IN ('running','stopping');
