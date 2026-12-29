package store

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/jackc/pgx/v5"
	"net/url"
)

// Keep the original review run and its intervention. Retry resolves that
// intervention through the workflow's existing audited retry transaction.
func (s *PostgresStore) tickResponses(ctx context.Context) error {
	if e := s.recoverMissedReviews(ctx); e != nil {
		return e
	}
	_, err := s.pool.Exec(ctx, `WITH candidates AS (
 SELECT x.id,coalesce((SELECT m.subject FROM memberships m
 WHERE m.tenant_id=x.tenant_id AND m.active AND m.role IN ('owner','admin','reviewer','rule_admin')
 ORDER BY NOT EXISTS (SELECT FROM agent_tasks t JOIN agent_task_attempts a ON a.task_id=t.id
 WHERE t.tenant_id=x.tenant_id AND t.provider=b.provider AND t.api_base_url=b.api_base_url AND t.repository=b.repository
 AND a.pull_request_number=b.review_number AND t.requested_by=m.subject),m.role<>'owner',m.subject LIMIT 1),'') handler
 FROM review_run_interventions x JOIN orca_review_blocks b ON b.id=x.id
 WHERE x.state='open' OR NOT EXISTS(SELECT FROM memberships m WHERE m.tenant_id=x.tenant_id AND m.active AND m.subject=x.assignee_subject AND m.role IN ('owner','admin','reviewer','rule_admin'))
 ORDER BY x.opened_at LIMIT 100 FOR UPDATE OF x SKIP LOCKED),
 assigned AS (UPDATE review_run_interventions x SET state='claimed',assignee_subject=c.handler,claimed_at=now(),updated_at=now(),revision=revision+1
 FROM candidates c WHERE x.id=c.id AND c.handler<>'' RETURNING x.*)
 INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
 SELECT tenant_id,'system:orca','review_intervention.assigned',id::text,jsonb_build_object('run_id',run_id,'handler',assignee_subject) FROM assigned`)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO orca_response_delivery(tenant_id,fingerprint,kind,destination_id,destination_revision,subject,identity_version)
 SELECT c.tenant_id,c.fingerprint,c.kind,c.destination_id,c.destination_revision,c.subject,i.version
 FROM orca_response_targets c LEFT JOIN notification_identities i ON i.tenant_id=c.tenant_id AND i.destination_id=c.destination_id AND i.subject=c.subject
 WHERE (c.subject='' OR i.version IS NOT NULL) AND NOT EXISTS(SELECT FROM orca_response_delivery x
 WHERE (x.tenant_id,x.fingerprint,x.kind,x.destination_id,x.subject)=(c.tenant_id,c.fingerprint,c.kind,c.destination_id,c.subject))
 ORDER BY c.since_at LIMIT 200 ON CONFLICT DO NOTHING`)
	return err
}

func (s *PostgresStore) claimResponse(ctx context.Context) (domain.NotificationDelivery, bool, error) {
	var item domain.NotificationDelivery
	n := &item.Destination
	var notice domain.DutyNotice
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return item, false, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `SELECT id FROM orca_response_delivery WHERE state IN ('pending','sending') AND next_attempt<=now() ORDER BY next_attempt,id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&item.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, err
	}
	err = tx.QueryRow(ctx, `UPDATE orca_response_delivery d SET state='sending',attempt=d.attempt+1,next_attempt=now()+interval '1 minute',updated_at=now()
 FROM orca_response_targets c JOIN tenants t ON t.id=c.tenant_id JOIN notification_destinations n ON n.id=c.destination_id
 LEFT JOIN notification_identities i ON i.tenant_id=c.tenant_id AND i.destination_id=n.id AND i.subject=c.subject
 WHERE d.id=$1 AND (d.tenant_id,d.fingerprint,d.kind,d.destination_id,d.destination_revision,d.subject)=(c.tenant_id,c.fingerprint,c.kind,n.id,n.revision,c.subject)
 AND (c.subject='' OR (i.version=d.identity_version AND EXISTS(SELECT FROM memberships m WHERE m.tenant_id=c.tenant_id AND m.subject=c.subject AND m.active)))
 AND d.attempt<5 RETURNING n.id,n.provider,n.secret_ref,coalesce(i.recipient,''),d.attempt,t.slug,c.id,c.repository,c.number,agent_duty_topic(c.kind),c.kind,c.action,
 coalesce(nullif(c.handler,''),c.supervisor,''),coalesce(c.supervisor,''),c.since_at+interval '30 minutes'`, item.ID).Scan(&n.ID, &n.Provider, &n.SecretRef, &item.Recipient, &item.Attempt, &item.TenantSlug, &notice.TaskID, &notice.Repository, &notice.Number, &notice.Type, &notice.Kind, &notice.Action, &notice.Handler, &notice.Supervisor, &notice.DueAt)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx, `UPDATE orca_response_delivery SET state=CASE WHEN attempt>=5 THEN 'failed' ELSE 'cancelled' END,updated_at=now() WHERE id=$1`, item.ID)
		if err != nil {
			return item, false, err
		}
		return domain.NotificationDelivery{}, true, tx.Commit(ctx)
	}
	if err != nil {
		return item, false, err
	}
	notice.ID = item.ID
	notice.Origin = "incident"
	notice.URL = "/" + url.PathEscape(item.TenantSlug) + "/agent-work?view=runtime&section=health"
	switch notice.Action {
	case "review_not_received", "analysis_not_observed", "consumer_missing", "no_dispatch", "relay_wait", "publication_failed", "missing_receipt", "check_unconfirmed":
		notice.URL = "/" + url.PathEscape(item.TenantSlug) + "/agent-work?view=runtime&section=delivery&incident=" + notice.TaskID.String()
	case "review":
		notice.Origin = "review"
		notice.URL = "/" + url.PathEscape(item.TenantSlug) + "/reviews/" + notice.TaskID.String()
	}
	item.Event.Duty = &notice
	return item, true, tx.Commit(ctx)
}
