-- A human receipt is independently reviewable. It never impersonates an
-- adapter attempt or authorizes automated dependants.
CREATE TABLE work_plan_human_evidence (
 request_id uuid PRIMARY KEY,
 item_id uuid NOT NULL REFERENCES work_plan_items(id) ON DELETE CASCADE,
 review_run_id uuid NOT NULL REFERENCES review_runs(id),
 actor text NOT NULL,
 assignee_id text NOT NULL CHECK(assignee_id <> ''),
 request_url text NOT NULL,
 receipt jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(item_id,review_run_id)
);
CREATE INDEX work_plan_human_history ON work_plan_human_evidence(item_id,created_at DESC);

CREATE VIEW work_plan_human_current AS
SELECT DISTINCT ON (h.item_id) h.item_id,h.request_id,h.review_run_id,h.request_url,h.receipt,h.actor,h.created_at,
 COALESCE(req.current_run_id=r.id AND r.state='completed' AND g.enabled AND g.conclusion='success' AND g.blocking_findings=0
 AND r.head_sha=h.receipt->>'head_sha' AND p.state='approved' AND p.plan_sha256=h.receipt->>'plan_sha256'
 AND i.decision_revision=(h.receipt->>'revision')::int AND i.confirmed_assignee_id=h.assignee_id
 AND i.issue_state='published' AND i.error_code='' AND i.agent_task_id IS NULL
 AND x.active AND x.verification_state='verified' AND NOT inv.archived
 AND NOT EXISTS(SELECT FROM review_runs newer WHERE newer.request_id=r.request_id
   AND (newer.created_at,newer.id)>(r.created_at,r.id)),false) AS current_review
FROM work_plan_human_evidence h JOIN work_plan_items i ON i.id=h.item_id JOIN work_plans p ON p.id=i.plan_id
JOIN review_runs r ON r.id=h.review_run_id JOIN review_requests req ON req.id=r.request_id
LEFT JOIN review_merge_gate_decisions g ON g.run_id=r.id
LEFT JOIN provider_installations x ON x.id=i.installation_id AND x.tenant_id=p.tenant_id
LEFT JOIN provider_repository_inventory inv ON inv.installation_id=i.installation_id AND inv.name=i.repository AND inv.external_id=i.provider_repository_id
ORDER BY h.item_id,h.created_at DESC,h.request_id DESC;
