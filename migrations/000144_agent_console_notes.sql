-- A web note belongs to the exact visible assignment revision. No DM is sent.
CREATE TABLE agent_console_notes (
 event_seq bigint NOT NULL REFERENCES agent_duty_events(seq) ON DELETE CASCADE,
 actor text NOT NULL,
 request_id uuid NOT NULL,
 body text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 2000),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (event_seq, actor, request_id)
);
