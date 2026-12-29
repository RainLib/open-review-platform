-- The bridge advertises only a confirmed, local, writable native Dispatch.
-- No developer token or working directory enters an Orca ticket.
CREATE TABLE orca_collaboration_hosts (
 attempt_id uuid PRIMARY KEY REFERENCES agent_orca_dispatches(attempt_id) ON DELETE CASCADE,
 heartbeat timestamptz NOT NULL DEFAULT now(),
 accepting boolean NOT NULL DEFAULT true,
 participated boolean NOT NULL DEFAULT false,
 confirmed text NOT NULL DEFAULT '' CHECK (confirmed='' OR confirmed ~ '^[0-9a-f]{64}$'),
 aborted boolean NOT NULL DEFAULT false
);
ALTER TABLE orca_live_worktrees
 ALTER COLUMN handoff_id DROP NOT NULL,
 ADD COLUMN attempt_id uuid UNIQUE REFERENCES orca_collaboration_hosts(attempt_id) ON DELETE CASCADE,
 ADD COLUMN subject text,
 ADD COLUMN repository_mode boolean NOT NULL DEFAULT false,
 ADD CONSTRAINT orca_sync_identity CHECK (
 (handoff_id IS NOT NULL AND attempt_id IS NULL AND subject IS NULL) OR
 (handoff_id IS NULL AND attempt_id IS NOT NULL AND repository_mode AND subject IS NOT NULL AND subject<>'')),
 DROP CONSTRAINT orca_live_worktrees_file_count_check,
 DROP CONSTRAINT orca_live_worktrees_payload_check,
 DROP CONSTRAINT orca_live_worktrees_conflicts_check,
 ADD CHECK (file_count BETWEEN 0 AND 8192),
 ADD CHECK (octet_length(payload) BETWEEN 1 AND 33554432),
 ADD CHECK (conflicts BETWEEN 0 AND 8192);
CREATE FUNCTION revoke_orca_collaboration() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM orca_collaboration_hosts WHERE attempt_id=OLD.id;
 RETURN NEW;
END
$$;
CREATE TRIGGER revoke_orca_collaboration AFTER UPDATE ON agent_task_attempts
 FOR EACH ROW WHEN (OLD.state='running' AND (NEW.state<>'running' OR NEW.worker_id IS DISTINCT FROM OLD.worker_id))
 EXECUTE FUNCTION revoke_orca_collaboration();
