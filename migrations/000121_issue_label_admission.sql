-- Label additions do not replace the triage snapshot. Keep the text digest
-- alongside the label-bound receipt so a request from that snapshot can find
-- the same candidate even if its retained labels predate the opt-in.
ALTER TABLE agent_task_interactions ADD COLUMN label_event_text_revision TEXT;
