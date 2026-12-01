ALTER TABLE work_plan_items
  ADD COLUMN decision_revision integer NOT NULL DEFAULT 0 CHECK (decision_revision >= 0),
  ADD COLUMN decision_handling text NOT NULL DEFAULT '' CHECK (decision_handling IN ('','human','automation','returned')),
  ADD COLUMN decision_reason text NOT NULL DEFAULT '',
  ADD COLUMN decision_actor text NOT NULL DEFAULT '';

CREATE TABLE work_plan_item_decisions (
  item_id uuid NOT NULL REFERENCES work_plan_items(id) ON DELETE CASCADE,
  request_id uuid NOT NULL,
  revision integer NOT NULL,
  plan_sha256 text NOT NULL,
  handling text NOT NULL CHECK (handling IN ('human','automation','returned')),
  reason text NOT NULL,
  actor text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (item_id,request_id), UNIQUE (item_id,revision)
);
