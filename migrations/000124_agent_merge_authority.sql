-- Retain the exact non-secret provider change authorized when a lease was issued.
ALTER TABLE agent_merge_ledger ADD COLUMN authorized_target JSONB;
