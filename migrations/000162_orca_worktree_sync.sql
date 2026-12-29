-- Only a developer's explicit handback stores source data. The mirror
-- records an independent manifest digest, never a copy of the payload.
ALTER TABLE orca_personal_receipts
 ADD COLUMN mirror_manifest text CHECK(mirror_manifest ~ '^[a-f0-9]{64}$'),
 ADD COLUMN snapshot_sha256 text CHECK(snapshot_sha256 ~ '^[a-f0-9]{64}$'),
 ADD COLUMN worktree_snapshot bytea,
 ADD CONSTRAINT personal_snapshot_valid CHECK (
 (snapshot_sha256 IS NULL AND worktree_snapshot IS NULL) OR
 (action='report' AND cloud_requested_at IS NOT NULL AND snapshot_sha256 IS NOT NULL
  AND worktree_snapshot IS NOT NULL AND octet_length(worktree_snapshot) BETWEEN 1 AND 327680));
