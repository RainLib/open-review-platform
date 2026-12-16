package store

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) ListAssignments(ctx context.Context, actor, slug string, task uuid.UUID, before int64) (domain.AssignmentPage, error) {
	tenant, _, err := s.authorizedTenant(ctx, actor, slug)
	if err != nil {
		return domain.AssignmentPage{}, err
	}
	var visible bool
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_tasks WHERE id=$1 AND tenant_id=$2)
 AND ($3::bigint=0 OR EXISTS(SELECT FROM agent_duty_events WHERE task_id=$1 AND seq=$3))`, task, tenant, before).Scan(&visible); err != nil {
		return domain.AssignmentPage{}, err
	}
	if !visible {
		return domain.AssignmentPage{}, ErrNotFound
	}
	return s.assignmentPage(ctx, task, before, actor)
}

func (s *PostgresStore) assignmentPage(ctx context.Context, task uuid.UUID, before int64, actor string) (domain.AssignmentPage, error) {
	page := domain.AssignmentPage{Events: []domain.AssignmentEvent{}}
	rows, err := s.pool.Query(ctx, `SELECT e.seq,e.kind,e.binding-'_ref',coalesce(e.supervisor,''),e.due_at,e.created_at,
 coalesce((SELECT jsonb_agg(jsonb_build_object('provider',n.provider,'subject',x.recipient_subject,'state',x.state,'attempt',x.attempt,
 'code',x.response_code,'updated_at',x.updated_at,'replies',
 (SELECT jsonb_agg(jsonb_build_object('command',r.command,'result',r.result,'at',r.created_at,'feedback',r.feedback,
 'note',CASE WHEN x.recipient_subject=$3 OR EXISTS(SELECT FROM memberships m WHERE m.tenant_id=n.tenant_id AND m.subject=$3 AND m.active AND m.role IN ('owner','admin')) THEN r.note END) ORDER BY r.created_at,r.id)
 FROM agent_dm_replies r WHERE r.delivery_id=x.id)) ORDER BY x.id)
 FROM agent_duty_deliveries x JOIN notification_destinations n ON n.id=x.destination_id WHERE x.event_seq=e.seq),'[]'),
 (SELECT jsonb_agg(jsonb_build_object('actor',z.actor,'body',z.body,'at',z.created_at) ORDER BY z.created_at)
 FROM agent_console_notes z WHERE z.event_seq=e.seq AND (z.actor=$3 OR EXISTS(
 SELECT FROM memberships m JOIN agent_tasks t ON t.tenant_id=m.tenant_id WHERE t.id=e.task_id AND m.active AND m.subject=$3 AND m.role IN ('owner','admin'))))
 FROM agent_duty_events e WHERE task_id=$1 AND ($2::bigint=0 OR seq<$2) ORDER BY seq DESC LIMIT 51`, task, before, actor)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var e domain.AssignmentEvent
		if err = rows.Scan(&e.Seq, &e.Kind, &e.Assignment, &e.Supervisor, &e.DueAt, &e.At, &e.Deliveries, &e.Notes); err != nil {
			return page, err
		}
		if len(page.Events) == 50 {
			page.Before = strconv.FormatInt(page.Events[49].Seq, 10)
			break
		}
		page.Events = append(page.Events, e)
	}
	return page, rows.Err()
}

// Lock tasks before the current assignment or a delivery. Mutations use the
// same order. No network request is made while holding the transaction.
func (s *PostgresStore) TickDuties(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH ready AS MATERIALIZED (
 SELECT t.id FROM agent_duties d JOIN agent_tasks t ON t.id=d.task_id
 WHERE d.next_check<=now() ORDER BY d.next_check,t.id LIMIT 100 FOR UPDATE OF t SKIP LOCKED
 ), expired AS MATERIALIZED (
 -- A granted merge permit suppresses the duty until the permit expires.
 SELECT t.id FROM agent_merge_previews p JOIN agent_tasks t ON t.id=p.task_id
 JOIN agent_task_acceptances a ON a.task_id=t.id AND a.attempt_id=p.attempt_id
 WHERE p.expires_at<=now() AND p.started_at IS NULL AND a.state='awaiting_acceptance'
 AND NOT EXISTS(SELECT FROM agent_duties d WHERE d.task_id=t.id)
 AND NOT EXISTS(SELECT FROM agent_merge_ledger m WHERE m.task_id=t.id AND m.worker_id IS NOT NULL)
 ORDER BY p.expires_at,t.id LIMIT 100 FOR UPDATE OF t SKIP LOCKED
 ) SELECT refresh_agent_duty(id) FROM ready UNION ALL SELECT refresh_agent_duty(id) FROM expired`)
	if err != nil {
		return err
	}
	return s.tickResponses(ctx)
}

func (s *PostgresStore) ClaimDuty(ctx context.Context) (domain.NotificationDelivery, bool, error) {
	var item domain.NotificationDelivery
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return item, false, err
	}
	defer tx.Rollback(ctx)
	var task uuid.UUID
	var subject string
	err = tx.QueryRow(ctx, `SELECT x.id,t.id,x.recipient_subject FROM agent_duty_deliveries x JOIN agent_duty_events e ON e.seq=x.event_seq
 JOIN agent_tasks t ON t.id=e.task_id WHERE x.state IN ('pending','sending') AND x.next_attempt<=now()
 ORDER BY x.next_attempt,x.id LIMIT 1 FOR UPDATE OF t SKIP LOCKED`).Scan(&item.ID, &task, &subject)
	if errors.Is(err, pgx.ErrNoRows) {
		tx.Rollback(ctx)
		return s.claimResponse(ctx)
	}
	if err != nil {
		return item, false, err
	}
	if _, err = tx.Exec(ctx, "SELECT refresh_agent_duty($1)", task); err != nil {
		return item, false, err
	}
	var slug string
	var notice domain.DutyNotice
	n := &item.Destination
	err = tx.QueryRow(ctx, `UPDATE agent_duty_deliveries x SET state='sending',attempt=attempt+1,
 reply_code=CASE WHEN x.recipient_subject<>'' THEN coalesce(x.reply_code,upper(left(replace(gen_random_uuid()::text,'-',''),12))) END,
 reply_revision=coalesce(x.reply_revision,t.revision),
 updated_at=now(),next_attempt=now()+interval '1 minute'
 FROM agent_duties d JOIN agent_duty_events e ON e.seq=d.latest
 JOIN agent_tasks t ON t.id=d.task_id JOIN tenants org ON org.id=t.tenant_id
 JOIN notification_destinations n ON n.tenant_id=t.tenant_id AND n.enabled
 LEFT JOIN notification_identities i ON i.destination_id=n.id AND i.tenant_id=t.tenant_id AND i.subject=$2
 LEFT JOIN memberships member ON member.tenant_id=i.tenant_id AND member.subject=i.subject AND member.active
 WHERE x.id=$1 AND x.event_seq=d.latest AND x.destination_id=n.id AND x.destination_revision=n.revision
 AND (CASE WHEN n.provider IN ('slack_dm','feishu_dm','dingtalk_dm')
 THEN x.recipient_subject=member.subject AND i.version=x.identity_version
 ELSE x.recipient_subject='' AND i.version IS NULL END)
 AND x.state IN ('pending','sending') AND x.next_attempt<=now() AND x.attempt<5
 AND EXISTS(SELECT FROM notification_routes r WHERE r.enabled AND r.destination_id=n.id AND r.tenant_id=t.tenant_id
 AND agent_duty_topic(e.kind)=ANY(r.event_types)
 AND agent_route_match(r.repository_glob,t.repository) AND agent_route_match(r.branch_glob,x.target_branch))
 RETURNING coalesce(x.reply_code,''),coalesce(e.binding->>'handler'=x.recipient_subject,false),n.id,n.provider,n.secret_ref,coalesce(i.recipient,''),x.attempt,org.slug,t.id,t.repository,t.origin_kind,t.origin_number,
 agent_duty_topic(e.kind),e.kind,e.binding->>'action',coalesce(e.binding->>'assignee',''),
 coalesce(e.binding->>'handler',''),coalesce(e.supervisor,''),e.due_at`, item.ID, subject).Scan(
		&item.ReplyCode, &item.IsHandler, &n.ID, &n.Provider, &n.SecretRef, &item.Recipient, &item.Attempt, &slug, &notice.TaskID, &notice.Repository, &notice.Origin, &notice.Number,
		&notice.Type, &notice.Kind, &notice.Action, &notice.Assignee, &notice.Handler, &notice.Supervisor, &notice.DueAt)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `UPDATE agent_duty_deliveries SET state=CASE WHEN attempt>=5 THEN 'failed' ELSE 'cancelled' END,
    updated_at=now() WHERE id=$1 AND state IN ('pending','sending') AND next_attempt<=now()`, item.ID)
		if err != nil {
			return item, false, err
		}
		return domain.NotificationDelivery{}, true, tx.Commit(ctx)
	}
	if err != nil {
		return item, false, err
	}
	item.TenantSlug = slug
	notice.ID = item.ID
	notice.URL = "/" + url.PathEscape(slug) + "/agent-work?task=" + task.String()
	item.Event.Duty = &notice
	return item, true, tx.Commit(ctx)
}

func (s *PostgresStore) FinishDuty(ctx context.Context, id uuid.UUID, attempt, status int, success bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent_duty_deliveries SET updated_at=now(),response_code=nullif($3,0),
 state=CASE WHEN $4 THEN 'delivered' WHEN attempt>=5 THEN 'failed'
 WHEN NOT EXISTS(SELECT FROM agent_duties WHERE latest=event_seq) THEN 'cancelled' ELSE 'pending' END,
 next_attempt=now()+interval '30 seconds' * (1 << (attempt-1))
 WHERE id=$1 AND attempt=$2 AND state='sending'`, id, attempt, status, success)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		tag, err = s.pool.Exec(ctx, `UPDATE orca_response_delivery SET updated_at=now(),response_code=nullif($3,0),
 state=CASE WHEN $4 THEN 'delivered' WHEN attempt>=5 THEN 'failed' ELSE 'pending' END,
 next_attempt=now()+interval '30 seconds' * (1 << (attempt-1))
 WHERE id=$1 AND attempt=$2 AND state='sending'`, id, attempt, status, success)
		if err != nil {
			return err
		}
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}
