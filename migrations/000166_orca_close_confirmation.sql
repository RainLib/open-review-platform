-- A normal personal close needs a new observation by the bound cloud checkout.
-- Unanswered or expired requests never remove a live session.
ALTER TABLE orca_live_worktrees
 ADD COLUMN close_nonce uuid,
 ADD COLUMN close_version bigint,
 ADD COLUMN close_deadline timestamptz,
 ADD COLUMN close_cloud text,
 ADD COLUMN close_digest text,
 ADD COLUMN close_ack text;
