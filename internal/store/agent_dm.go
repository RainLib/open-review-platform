package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The notifier resolves only enabled DM applications. No sender-supplied
// workspace, actor or task ID is trusted.
func (s *PostgresStore) ReplyDestination(ctx context.Context, id uuid.UUID) (domain.NotificationDestination, string, error) {
	n := domain.NotificationDestination{ID: id}
	var slug string
	err := s.pool.QueryRow(ctx, `SELECT n.provider,n.secret_ref,n.revision,t.slug FROM notification_destinations n JOIN tenants t ON t.id=n.tenant_id WHERE n.id=$1 AND n.enabled AND n.provider IN ('feishu_dm','slack_dm','dingtalk_dm')`, id).Scan(&n.Provider, &n.SecretRef, &n.Revision, &slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NotificationDestination{}, "", nil
	}
	return n, slug, err
}

type replyTarget struct {
	task                              domain.AgentTask
	delivery                          uuid.UUID
	actor, role, action, ref, handler string
	current                           bool
}

// ApplyDirectReply commits the authenticated event, action and private feedback
// together. Unbound senders and unknown codes get no identifying information.
func (s *PostgresStore) ApplyDirectReply(ctx context.Context, in domain.DirectReply) error {
	if !in.Provider.ValidRecipient(in.Sender) || in.EventID == "" || len(in.EventID) > 256 || len(in.Code) != 12 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var b replyTarget
	b.task, err = scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=(
 SELECT e.task_id FROM agent_duty_deliveries x JOIN agent_duty_events e ON e.seq=x.event_seq
 WHERE x.reply_code=$1 AND x.destination_id=$2 AND x.state='delivered') FOR UPDATE`, in.Code, in.DestinationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `SELECT x.id,m.subject,m.role,e.binding->>'action',e.binding->>'_ref',coalesce(e.binding->>'handler',''),
 coalesce(x.reply_revision=t.revision AND d.binding=e.binding AND d.binding=agent_duty_binding(agent_task_routing(t))
 -- A timer event alone must not strand users on an assignment-only route.
 -- Keep the latest delivered code per participant until the duty changes.
 AND (d.latest=e.seq OR (d.latest>e.seq AND (e.supervisor IS NULL OR d.supervisor=e.supervisor)
 AND NOT EXISTS(SELECT FROM agent_duty_events newer WHERE newer.task_id=t.id AND newer.seq>e.seq
 AND (newer.kind IN ('assigned','reassigned','closed') OR EXISTS(
 SELECT FROM agent_duty_deliveries sent WHERE sent.event_seq=newer.seq AND sent.destination_id=n.id
 AND sent.recipient_subject=m.subject AND sent.state='delivered')))))
 AND x.updated_at>clock_timestamp()-interval '24 hours'
 AND EXISTS(SELECT FROM notification_routes r WHERE r.tenant_id=t.tenant_id AND r.destination_id=n.id AND r.enabled
 AND agent_duty_topic(e.kind)=ANY(r.event_types) AND agent_route_match(r.repository_glob,t.repository)
 AND agent_route_match(r.branch_glob,x.target_branch)),false)
 FROM agent_duty_deliveries x JOIN agent_duty_events e ON e.seq=x.event_seq
 JOIN agent_tasks t ON t.id=e.task_id JOIN tenants org ON org.id=t.tenant_id
 LEFT JOIN agent_duties d ON d.task_id=t.id
 JOIN notification_destinations n ON n.id=x.destination_id AND n.tenant_id=t.tenant_id
 JOIN notification_identities i ON i.destination_id=n.id AND i.version=x.identity_version AND i.subject=x.recipient_subject
 JOIN memberships m ON m.tenant_id=t.tenant_id AND m.subject=i.subject AND m.active AND m.role IN ('owner','admin','reviewer')
 WHERE x.reply_code=$1 AND n.id=$2 AND x.state='delivered' AND n.enabled AND n.revision=x.destination_revision
 AND n.provider=$3 AND n.revision=$4 AND org.slug=$5 AND i.recipient=$6 AND t.id=$7
 FOR SHARE OF n,i,m`, in.Code, in.DestinationID, in.Provider, in.DestinationRevision, in.Tenant, in.Sender, b.task.ID).Scan(
		&b.delivery, &b.actor, &b.role, &b.action, &b.ref, &b.handler, &b.current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(in.DestinationID.String()+"/"+in.EventID)))
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO agent_dm_replies(delivery_id,event_hash,command,result)
 VALUES($1,$2,$3,'invalid') ON CONFLICT(event_hash) DO NOTHING RETURNING id`, b.delivery, hash, in.Command).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	result := "stale"
	if b.current {
		// Roll back partial work even when an action's final precondition failed.
		sub, e := tx.Begin(ctx)
		if e != nil {
			return e
		}
		e = b.apply(ctx, sub, id, in)
		if e == nil {
			if err = sub.Commit(ctx); err != nil {
				return err
			}
			result = "applied"
		} else {
			if err = sub.Rollback(ctx); err != nil {
				return err
			}
			switch {
			case errors.Is(e, ErrForbidden):
				result = "forbidden"
			case errors.Is(e, ErrInvalidAgentTask):
				result = "invalid"
			case errors.Is(e, ErrConflict), errors.Is(e, ErrInvalidAgentTaskPlan), errors.Is(e, pgx.ErrNoRows), errors.Is(e, ErrNotFound):
				result = "blocked"
			default:
				return e
			}
		}
	}
	var note any
	if result == "applied" && in.Command == "note" {
		note = strings.TrimSpace(in.Text)
	}
	if _, err = tx.Exec(ctx, "UPDATE agent_dm_replies SET result=$2,note=$3 WHERE id=$1", id, result, note); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
 VALUES($1,$2,'agent_task.dm_reply',$3,$4)`, b.task.TenantID, b.actor, b.task.ID.String(), map[string]any{"command": in.Command, "result": result, "receipt": id, "delivery": b.delivery}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (b replyTarget) apply(ctx context.Context, tx pgx.Tx, id uuid.UUID, in domain.DirectReply) error {
	text := strings.TrimSpace(in.Text)
	if (in.Command == "note" || in.Command == "answer") != (text != "") || len(text) > 2000 || strings.ContainsRune(text, 0) {
		return ErrInvalidAgentTask
	}
	a := domain.SessionAction{RequestID: id, Revision: b.task.Revision, Action: in.Command, Text: text}
	switch in.Command {
	case "ack", "note":
		return nil
	case "request_takeover":
		if b.action == "handoff" || b.action == "reconcile" {
			return ErrConflict
		}
		_, err := employeeHandoffTx(ctx, tx, b.actor, b.task.ID, a)
		return err
	case "answer", "approve_plan", "approve_takeover", "decline_takeover":
		if b.actor != b.handler || (b.role != "owner" && b.role != "admin") {
			return ErrForbidden
		}
	default:
		return ErrInvalidAgentTask
	}
	ref, err := uuid.Parse(b.ref)
	if err != nil {
		return ErrConflict
	}
	if in.Command == "answer" {
		a.QuestionID = ref
		switch b.action {
		case "clarify":
			err = tx.QueryRow(ctx, `SELECT q.plan_id,v.session_id FROM agent_session_questions q JOIN agent_session_turns v ON v.id=q.source_turn
 JOIN agent_sessions s ON s.id=v.session_id WHERE s.task_id=$1 AND q.id=$2 AND q.state='open'`, b.task.ID, ref).Scan(&a.PlanID, &a.SessionID)
			if err != nil {
				return err
			}
		case "answer":
		default:
			return ErrConflict
		}
		_, err = coordinateTx(ctx, tx, b.actor, b.task.ID, a)
		return err
	}
	if !in.Decisions {
		return ErrForbidden
	}
	if in.Command == "approve_plan" && b.action == "approve" {
		var rev int
		if err = tx.QueryRow(ctx, "SELECT revision FROM agent_task_plans WHERE id=$1 AND task_id=$2 FOR UPDATE", ref, b.task.ID).Scan(&rev); err != nil {
			return err
		}
		_, err = approveAgentTaskPlanTx(ctx, tx, b.task.TenantID, b.actor, b.role, b.task, ref, domain.AgentTaskPlanApprovalInput{Revision: rev})
		return err
	}
	if b.action == "handoff" && (in.Command == "approve_takeover" || in.Command == "decline_takeover") {
		a.HandoffID = ref
		_, err = employeeHandoffTx(ctx, tx, b.actor, b.task.ID, a)
		return err
	}
	return ErrConflict
}

func (s *PostgresStore) ClaimReplyFeedback(ctx context.Context) (domain.NotificationDelivery, bool, error) {
	var d domain.NotificationDelivery
	var r domain.ReplyReceipt
	// A changed identity must not get a previous user's confirmation.
	err := s.pool.QueryRow(ctx, `WITH next AS (
 SELECT r.id,x.reply_code,n.id dest,n.provider,n.secret_ref,org.slug,i.recipient,
 (i.version IS NOT NULL AND m.active AND n.enabled AND x.destination_revision=n.revision) valid
 FROM agent_dm_replies r JOIN agent_duty_deliveries x ON x.id=r.delivery_id
 JOIN notification_destinations n ON n.id=x.destination_id JOIN tenants org ON org.id=n.tenant_id
 LEFT JOIN notification_identities i ON i.destination_id=n.id AND i.version=x.identity_version AND i.subject=x.recipient_subject
 LEFT JOIN memberships m ON m.tenant_id=org.id AND m.subject=i.subject
 WHERE r.feedback IN ('pending','sending') AND r.next_attempt<=now()
 ORDER BY r.next_attempt,r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED
 ) UPDATE agent_dm_replies r SET feedback=CASE WHEN r.attempt>=5 THEN 'failed' WHEN next.valid THEN 'sending' ELSE 'cancelled' END,
 attempt=attempt+1,next_attempt=now()+interval '1 minute' FROM next WHERE next.id=r.id
 RETURNING r.id,next.reply_code,r.command,r.result,r.attempt,r.feedback,next.dest,next.provider,next.secret_ref,next.slug,coalesce(next.recipient,'')`).Scan(
		&d.ID, &d.ReplyCode, &r.Command, &r.Result, &d.Attempt, &r.Feedback, &d.Destination.ID, &d.Destination.Provider, &d.Destination.SecretRef, &d.TenantSlug, &d.Recipient)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	if r.Feedback == "sending" {
		d.ReplyFeedback = &r
	}
	return d, true, nil
}

func (s *PostgresStore) FinishReplyFeedback(ctx context.Context, id uuid.UUID, attempt int, ok bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent_dm_replies SET feedback=CASE WHEN $3 THEN 'delivered' WHEN attempt>=5 THEN 'failed' ELSE 'pending' END,
 next_attempt=now()+interval '30 seconds'*(1<<(attempt-1)) WHERE id=$1 AND attempt=$2 AND feedback='sending'`, id, attempt, ok)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}
