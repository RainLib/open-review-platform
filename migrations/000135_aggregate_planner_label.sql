ALTER TABLE work_plan_repository_groups
  ADD COLUMN planner_label text NOT NULL DEFAULT 'openreview:plan'
  CHECK (length(planner_label) BETWEEN 1 AND 100 AND planner_label=btrim(planner_label));
