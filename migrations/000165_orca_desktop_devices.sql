-- Pair codes and device tokens are independently random. Keep digests only.
CREATE TABLE orca_desktop_devices (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 subject text NOT NULL,
 label text NOT NULL CHECK (length(label) BETWEEN 1 AND 80),
 pair_hash text UNIQUE,
 token_hash text UNIQUE,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL DEFAULT now()+interval '5 minutes',
 last_seen_at timestamptz,
 revoked_at timestamptz,
 CHECK ((revoked_at IS NOT NULL AND pair_hash IS NULL AND token_hash IS NULL) OR
        (revoked_at IS NULL AND (pair_hash IS NULL) <> (token_hash IS NULL)))
);
CREATE INDEX orca_desktop_owner ON orca_desktop_devices(tenant_id,subject,created_at DESC);
CREATE FUNCTION revoke_orca_desktop_membership() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE orca_desktop_devices SET revoked_at=now(),pair_hash=NULL,token_hash=NULL
 WHERE tenant_id=OLD.tenant_id AND subject=OLD.subject AND revoked_at IS NULL;
 RETURN OLD;
END
$$;
CREATE TRIGGER revoke_orca_desktop_membership AFTER UPDATE OF active,role ON memberships
 FOR EACH ROW WHEN (NOT NEW.active OR NEW.role NOT IN ('owner','admin','reviewer'))
 EXECUTE FUNCTION revoke_orca_desktop_membership();
CREATE TRIGGER delete_orca_desktop_membership AFTER DELETE ON memberships
 FOR EACH ROW EXECUTE FUNCTION revoke_orca_desktop_membership();
