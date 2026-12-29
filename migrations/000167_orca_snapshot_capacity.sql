-- Two separately validated source layers, including JSON and base64 overhead.
ALTER TABLE orca_personal_receipts DROP CONSTRAINT personal_snapshot_valid,
 ADD CONSTRAINT personal_snapshot_valid CHECK (
 (snapshot_sha256 IS NULL AND worktree_snapshot IS NULL) OR
 (action='report' AND cloud_requested_at IS NOT NULL AND snapshot_sha256 IS NOT NULL
  AND worktree_snapshot IS NOT NULL AND octet_length(worktree_snapshot) BETWEEN 1 AND 33554432));
