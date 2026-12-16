ALTER TABLE work_plan_items ADD COLUMN decision_assignee_id text NOT NULL DEFAULT '', ADD COLUMN confirmed_assignee_id text NOT NULL DEFAULT '';
ALTER TABLE work_plan_item_decisions ADD COLUMN assignee_id text NOT NULL DEFAULT '';
UPDATE work_plan_items SET decision_assignee_id=COALESCE(node->>'assignee_id','') WHERE decision_handling='human';
UPDATE work_plan_item_decisions d SET assignee_id=COALESCE(i.node->>'assignee_id','') FROM work_plan_items i WHERE d.item_id=i.id AND d.handling='human';
