package store

import (
	"context"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Project the latest attempt and current plan only. Filter before the cursor
// limit so older open questions cannot disappear behind completed deliveries.
// No question text, reconciliation notes or credentials in queue summaries.
const flowJoin = ` CROSS JOIN LATERAL (
 SELECT (r.f-'_ref') || jsonb_strip_nulls(jsonb_build_object('title',
 (SELECT left(split_part(p.sections->>'objective',chr(10),1),160) FROM agent_task_plans p WHERE p.task_id=t.id ORDER BY revision DESC LIMIT 1))) || CASE WHEN d.binding=agent_duty_binding(r.f)
 THEN jsonb_strip_nulls(jsonb_build_object('escalate_at',d.due_at,'reminded_at',d.reminded_at,
 'escalated_at',d.escalated_at,'escalated_to',d.supervisor)) ELSE '{}'::jsonb END AS flow
 FROM (SELECT agent_task_routing(t) f OFFSET 0) r
 LEFT JOIN agent_duties d ON d.task_id=t.id
 OFFSET 0
 ) routed `

func (s *PostgresStore) ListAgentTasksWaiting(ctx context.Context, actor, tenantSlug string, limit int, before uuid.UUID) (domain.AgentTaskPage, error) {
	return s.listAgentTasks(ctx, actor, tenantSlug, limit, before, "human")
}

func (s *PostgresStore) ListAgentTasksAssigned(ctx context.Context, actor, tenantSlug string, limit int, before uuid.UUID, waiting string) (domain.AgentTaskPage, error) {
	if waiting != "mine" && waiting != "unassigned" && waiting != "escalated" && waiting != "delivery" {
		return domain.AgentTaskPage{}, ErrInvalidAgentTask
	}
	return s.listAgentTasks(ctx, actor, tenantSlug, limit, before, waiting)
}

// Keep visibility aligned with the underlying detail fields. An employee
// sees their own request, and only administrators see Orca question IDs.
func (s *PostgresStore) loadTaskReceipts(ctx context.Context, d *domain.AgentTaskDetail, actor, role string) error {
	rows, err := s.pool.Query(ctx, `
 SELECT 'dispatch',o.dispatch_id,o.recorded_at,'' FROM agent_orca_dispatches o
 JOIN agent_task_attempts a ON a.id=o.attempt_id WHERE a.task_id=$1
 UNION ALL
 SELECT e.kind,q.id::text,e.at,coalesce(e.actor,'') FROM agent_orca_questions q
 JOIN agent_task_attempts a ON a.id=q.attempt_id
 CROSS JOIN LATERAL (VALUES ('question',q.created_at,NULL),('answer',q.answered_at,q.answered_by),
 ('sent',q.sent_at,NULL),('resumed',q.resumed_at,NULL)) e(kind,at,actor)
 WHERE a.task_id=$1 AND $2 AND e.at IS NOT NULL
 UNION ALL
 SELECT e.kind,h.id::text,e.at,e.actor FROM agent_handoff_requests h
 CROSS JOIN LATERAL (VALUES ('requested',h.created_at,h.requester),
 (CASE WHEN h.state='declined' THEN 'declined' ELSE 'approved' END,h.decided_at,h.decided_by),
 ('confirmed',h.confirmed_at,h.confirmed_by)) e(kind,at,actor)
 WHERE h.task_id=$1 AND ($2 OR h.requester=$3) AND e.at IS NOT NULL
 UNION ALL
 SELECT 'handback',r.id::text,r.cloud_requested_at,r.subject
 FROM agent_handoff_requests h JOIN orca_personal_receipts r ON r.handoff_id=h.id
 WHERE h.task_id=$1 AND ($2 OR h.requester=$3) AND r.cloud_requested_at IS NOT NULL
 UNION ALL
 SELECT 'handoff_cloud',h.cloud_plan_id::text,h.final_at,h.final_by
 FROM agent_handoff_requests h
 WHERE h.task_id=$1 AND ($2 OR h.requester=$3) AND h.state='cloud'
 ORDER BY 3 DESC LIMIT 256`, d.Task.ID, role == "owner" || role == "admin", actor)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r domain.TaskReceipt
		if err = rows.Scan(&r.Kind, &r.ID, &r.At, &r.Actor); err != nil {
			return err
		}
		d.Receipts = append(d.Receipts, r)
	}
	return rows.Err()
}

func markAssignment(flow *domain.TaskFlow, actor string) {
	if flow == nil || actor == "" {
		return
	}
	switch actor {
	case flow.Handler:
		flow.ViewerRole = "handler"
	case flow.EscalatedTo:
		flow.ViewerRole = "supervisor"
	case flow.Assignee:
		flow.ViewerRole = "assignee"
	}
}
