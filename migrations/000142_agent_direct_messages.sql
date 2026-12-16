-- A DM application has its own address namespace. Never interpret a webhook
-- URL, a source-control login or an arbitrary channel as a member address.
ALTER TABLE notification_destinations DROP CONSTRAINT notification_destinations_provider_check,
 ADD CONSTRAINT notification_destinations_provider_check CHECK (provider IN
 ('dingtalk','feishu','slack','webhook','slack_dm','feishu_dm','dingtalk_dm')),
 ADD UNIQUE(tenant_id,id);

CREATE TABLE notification_identities (
 tenant_id uuid NOT NULL,
 destination_id uuid NOT NULL,
 subject text NOT NULL CHECK (subject <> ''),
 recipient text NOT NULL CHECK (length(recipient) BETWEEN 1 AND 128),
 version uuid NOT NULL DEFAULT gen_random_uuid(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(destination_id,subject),
 UNIQUE(destination_id,recipient),
 FOREIGN KEY(tenant_id,destination_id) REFERENCES notification_destinations(tenant_id,id) ON DELETE CASCADE,
 FOREIGN KEY(tenant_id,subject) REFERENCES memberships(tenant_id,subject) ON DELETE CASCADE
);
CREATE INDEX notification_identity_member ON notification_identities(tenant_id,subject);

ALTER TABLE agent_duty_deliveries
 DROP CONSTRAINT agent_duty_deliveries_event_seq_destination_id_key,
 DROP CONSTRAINT agent_duty_deliveries_state_check,
 ADD COLUMN recipient_subject text NOT NULL DEFAULT '',
 ADD COLUMN identity_version uuid,
 ADD CONSTRAINT agent_duty_deliveries_state_check CHECK
 (state IN ('pending','sending','delivered','failed','cancelled','unmapped')),
 ADD UNIQUE(event_seq,destination_id,recipient_subject);
CREATE INDEX agent_dm_active ON agent_duty_deliveries(identity_version)
 WHERE identity_version IS NOT NULL AND state='pending';

-- Expand only the one row per matching route destination emitted by 141.
-- The recursive insert always has a non-empty subject and skips this trigger.
CREATE FUNCTION expand_agent_dm() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NOT EXISTS(SELECT FROM notification_destinations WHERE id=NEW.destination_id
    AND provider IN ('slack_dm','feishu_dm','dingtalk_dm')) THEN RETURN NEW; END IF;
 INSERT INTO agent_duty_deliveries(event_seq,destination_id,destination_revision,target_branch,
    recipient_subject,identity_version,state)
 SELECT NEW.event_seq,NEW.destination_id,NEW.destination_revision,NEW.target_branch,
    u.subject,i.version,CASE WHEN i.version IS NULL THEN 'unmapped' ELSE 'pending' END
 FROM agent_duty_events e JOIN agent_tasks t ON t.id=e.task_id
 JOIN notification_destinations n ON n.tenant_id=t.tenant_id AND n.id=NEW.destination_id
 CROSS JOIN LATERAL (
    SELECT DISTINCT subject FROM unnest(ARRAY[e.binding->>'assignee',e.binding->>'handler',
      CASE WHEN e.kind='escalated' THEN e.supervisor END]) AS people(subject)
    WHERE subject<>''
 ) u
 JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=u.subject AND m.active
 LEFT JOIN notification_identities i ON i.destination_id=n.id AND i.subject=u.subject
 WHERE e.seq=NEW.event_seq;
 RETURN NULL;
END $$;
CREATE TRIGGER expand_dm BEFORE INSERT ON agent_duty_deliveries
 FOR EACH ROW WHEN (NEW.recipient_subject='') EXECUTE FUNCTION expand_agent_dm();

-- Changes invalidate queued work. A replacement address must never receive an
-- earlier member's queued messages. Preserve completed receipts without IDs.
CREATE FUNCTION cancel_agent_dm() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE agent_duty_deliveries SET state='cancelled',updated_at=now()
 WHERE identity_version=OLD.version AND state='pending';
 RETURN NULL;
END $$;
CREATE TRIGGER cancel_dm AFTER DELETE OR UPDATE ON notification_identities
 FOR EACH ROW EXECUTE FUNCTION cancel_agent_dm();

CREATE FUNCTION revoke_notification_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='memberships' THEN
   DELETE FROM notification_identities WHERE tenant_id=OLD.tenant_id AND subject=OLD.subject;
 ELSE
   DELETE FROM notification_identities WHERE destination_id=OLD.id;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER revoke_disabled_member_dm AFTER UPDATE OF active ON memberships
 FOR EACH ROW WHEN (NOT NEW.active) EXECUTE FUNCTION revoke_notification_identity();
CREATE TRIGGER revoke_changed_app_dm AFTER UPDATE OF secret_ref ON notification_destinations
 FOR EACH ROW WHEN (NEW.secret_ref IS DISTINCT FROM OLD.secret_ref) EXECUTE FUNCTION revoke_notification_identity();
