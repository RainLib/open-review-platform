package store

import (
	"context"
	"errors"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// List the workspace roster even before any member has been mapped. Only
// administrators may read platform addresses, including for disabled apps.
func (s *PostgresStore) ListNotificationIdentities(ctx context.Context, actor, slug string, id uuid.UUID) ([]domain.NotificationIdentity, error) {
	tenant, role, err := s.authorizedTenant(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	if role != "admin" && role != "owner" {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, `SELECT m.subject,coalesce(i.recipient,''),coalesce(i.version::text,'')
 FROM notification_destinations n JOIN memberships m ON m.tenant_id=n.tenant_id AND m.active
 LEFT JOIN notification_identities i ON i.destination_id=n.id AND i.subject=m.subject
 WHERE n.id=$1 AND n.tenant_id=$2 AND n.provider IN ('slack_dm','dingtalk_dm','feishu_dm')
 ORDER BY i.version IS NULL DESC,m.subject`, id, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.NotificationIdentity
	for rows.Next() {
		var m domain.NotificationIdentity
		if err := rows.Scan(&m.Subject, &m.Recipient, &m.Version); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	if len(result) == 0 {
		return nil, ErrNotFound
	}
	return result, nil
}

func (s *PostgresStore) ChangeNotificationIdentity(ctx context.Context, actor, slug string, id uuid.UUID, in domain.IdentityChange) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return err
	}
	if role != "admin" && role != "owner" {
		return ErrForbidden
	}
	var provider domain.NotificationProvider
	var revision int
	err = tx.QueryRow(ctx, `SELECT provider,revision FROM notification_destinations
 WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, id, tenant).Scan(&provider, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !provider.Direct() || strings.TrimSpace(in.Subject) == "" || in.DestinationRevision < 1 {
		return ErrInvalidNotification
	}
	if revision != in.DestinationRevision {
		return ErrRevisionConflict
	}
	err = tx.QueryRow(ctx, `SELECT subject FROM memberships WHERE tenant_id=$1 AND subject=$2 AND active FOR SHARE`, tenant, in.Subject).Scan(&in.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var version string
	err = tx.QueryRow(ctx, `SELECT version::text FROM notification_identities
 WHERE destination_id=$1 AND subject=$2 FOR UPDATE`, id, in.Subject).Scan(&version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if version != in.ExpectedVersion {
		return ErrRevisionConflict
	}
	op := "notification_identity.bound"
	if in.Revoke {
		if version == "" || in.Recipient != "" {
			return ErrInvalidNotification
		}
		op = "notification_identity.revoked"
		_, err = tx.Exec(ctx, `DELETE FROM notification_identities WHERE destination_id=$1 AND subject=$2`, id, in.Subject)
	} else {
		in.Recipient = strings.TrimSpace(in.Recipient)
		if !provider.ValidRecipient(in.Recipient) {
			return ErrInvalidNotification
		}
		_, err = tx.Exec(ctx, `INSERT INTO notification_identities(tenant_id,destination_id,subject,recipient) VALUES($1,$2,$3,$4)
 ON CONFLICT(destination_id,subject) DO UPDATE SET recipient=excluded.recipient,version=excluded.version,
 updated_at=now() WHERE notification_identities.recipient<>excluded.recipient`, tenant, id, in.Subject, in.Recipient)
	}
	if isUniqueViolation(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata)
 VALUES($1,$2,$3,$4,jsonb_build_object('member',$5::text,'provider',$6::text))`, tenant, actor, op, id.String(), in.Subject, string(provider))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
