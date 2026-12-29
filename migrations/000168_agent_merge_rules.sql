-- Old previews are manual. Pausing a rule survives preview rotation for
-- this attempt, including a fresh review of the same delivered commit.
ALTER TABLE agent_merge_previews
 ADD COLUMN rule_grant boolean NOT NULL DEFAULT false,
 ADD COLUMN rule_paused boolean NOT NULL DEFAULT false,
 ADD COLUMN risk jsonb;
