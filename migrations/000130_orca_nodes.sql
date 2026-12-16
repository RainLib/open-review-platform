ALTER TABLE agent_orca_dispatches ADD COLUMN node_name text NOT NULL DEFAULT ''
    CHECK (node_name ~ '^[a-zA-Z0-9_-]{0,64}$');
