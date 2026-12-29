-- Only the current version is retained. Ending the personal handoff revokes
-- both peers and removes the live source payload in the same transaction.
CREATE TABLE orca_live_worktrees (
 id uuid PRIMARY KEY,
 handoff_id uuid NOT NULL UNIQUE REFERENCES agent_handoff_requests(id) ON DELETE CASCADE,
 version bigint NOT NULL CHECK (version>0),
 payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 327680),
 selection_sha256 text NOT NULL CHECK (selection_sha256 ~ '^[0-9a-f]{64}$'),
 file_count integer NOT NULL CHECK (file_count BETWEEN 1 AND 32),
 conflicts integer NOT NULL DEFAULT 0 CHECK (conflicts BETWEEN 0 AND 64),
 converged boolean NOT NULL DEFAULT false,
 personal_at timestamptz NOT NULL DEFAULT now(),
 cloud_at timestamptz
);
CREATE FUNCTION revoke_orca_live_worktree() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM orca_live_worktrees WHERE handoff_id=OLD.id;
 RETURN NEW;
END
$$;
CREATE TRIGGER revoke_orca_live_worktree AFTER UPDATE ON agent_handoff_requests
 FOR EACH ROW WHEN (NEW.state<>'ready' OR NEW.requester<>OLD.requester)
 EXECUTE FUNCTION revoke_orca_live_worktree();
