-- The connector's shared key and the provider credentials stay out of PostgreSQL.
CREATE TABLE bot_connections (
 id uuid PRIMARY KEY REFERENCES provider_installations(id),
 tenant_id uuid NOT NULL REFERENCES tenants(id),
 login text NOT NULL,
 enabled boolean NOT NULL DEFAULT true,
 revision integer NOT NULL DEFAULT 1,
 generation integer NOT NULL DEFAULT 1,
 policy jsonb NOT NULL,
 hook bigint NOT NULL DEFAULT 0,
 result text NOT NULL DEFAULT 'pending',
 checked_at timestamptz,
 received_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX bot_connections_by_tenant ON bot_connections(tenant_id,id);
CREATE TABLE bot_members (
 connection_id uuid NOT NULL REFERENCES bot_connections(id),
 external_id text NOT NULL,
 subject text NOT NULL,
 PRIMARY KEY(connection_id,external_id),
 UNIQUE(connection_id,subject)
);
CREATE VIEW installation_actors AS
 SELECT i.id installation_id,p.tenant_id,p.provider,p.external_id,p.subject
 FROM provider_installations i JOIN provider_actor_mappings p ON p.tenant_id=i.tenant_id AND p.provider=i.provider
 WHERE i.credential_ref NOT LIKE 'bot:%'
 UNION ALL
 SELECT i.id,i.tenant_id,i.provider,m.external_id,m.subject
 FROM provider_installations i JOIN bot_members m ON m.connection_id=i.id
 WHERE i.credential_ref='bot:'||i.id::text;
CREATE TABLE bot_deliveries (
 connection_id uuid NOT NULL REFERENCES bot_connections(id),
 delivery text NOT NULL,
 event text NOT NULL,
 command text NOT NULL,
 result integer NOT NULL,
 received_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(connection_id,delivery)
);
CREATE INDEX bot_recent_deliveries ON bot_deliveries(connection_id,received_at DESC);
