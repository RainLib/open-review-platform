package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type DesktopAction struct {
	Action string    `json:"action"`
	Label  string    `json:"label,omitempty"`
	Code   string    `json:"code,omitempty"`
	ID     uuid.UUID `json:"id,omitempty"`
}

func deviceDigest(s string) string  { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func randomDesktopKey(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }

// Only a logged-in web session can issue a one-time pairing code. Its
// replacement credential is recognized exclusively by the personal API.
func (s *PostgresStore) DesktopDevices(ctx context.Context, actor, slug string, in DesktopAction) (any, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	var tenant, id uuid.UUID
	var reply any
	if in.Action == "redeem" {
		if actor != "" || len(in.Code) != 32 {
			return nil, ErrForbidden
		}
		token := "ord1_" + randomDesktopKey(32)
		e = tx.QueryRow(ctx, `UPDATE orca_desktop_devices d SET token_hash=$3,pair_hash=NULL,last_seen_at=NULL
 FROM tenants t,memberships m WHERE d.tenant_id=t.id AND t.slug=$1 AND m.tenant_id=t.id AND m.active AND m.subject=d.subject
 AND m.role IN ('owner','admin','reviewer') AND d.pair_hash=$2 AND d.revoked_at IS NULL AND d.expires_at>now()
 RETURNING d.id,d.tenant_id,d.subject,d.label`, slug, deviceDigest(in.Code), deviceDigest(token)).Scan(&id, &tenant, &actor, &in.Label)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil, ErrForbidden
		}
		if e != nil {
			return nil, e
		}
		reply = map[string]any{"id": id, "tenant": tenant, "subject": actor, "label": in.Label, "token": token}
	} else {
		var role string
		tenant, role, e = authorizedTenantTx(ctx, tx, actor, slug)
		if e != nil {
			return nil, e
		}
		if role != "owner" && role != "admin" && role != "reviewer" {
			return nil, ErrForbidden
		}
		switch in.Action {
		case "list":
			var raw json.RawMessage
			e = tx.QueryRow(ctx, `SELECT jsonb_build_object('subject',$2::text,'devices',coalesce(jsonb_agg(x),'[]')) FROM (
     SELECT id,label,created_at,expires_at,last_seen_at,revoked_at,CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=now() THEN 'expired' WHEN token_hash IS NULL THEN 'pending' WHEN last_seen_at IS NULL THEN 'confirming' WHEN last_seen_at>now()-interval '90 seconds' THEN 'online' ELSE 'offline' END state
     FROM orca_desktop_devices WHERE tenant_id=$1 AND subject=$2 ORDER BY revoked_at IS NULL AND expires_at>now() DESC,created_at DESC LIMIT 100)x`, tenant, actor).Scan(&raw)
			return raw, e
		case "pair":
			name := strings.TrimSpace(in.Label)
			if len(name) == 0 || len(name) > 80 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				return nil, ErrOperationsInput
			}
			// Bound outstanding devices so every active credential is visible in the list.
			var count int
			if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", tenant.String()+"/device/"+actor); e != nil {
				return nil, e
			}
			if e = tx.QueryRow(ctx, "SELECT count(*) FROM orca_desktop_devices WHERE tenant_id=$1 AND subject=$2 AND revoked_at IS NULL AND expires_at>now()", tenant, actor).Scan(&count); e != nil {
				return nil, e
			}
			if count >= 64 {
				return nil, ErrOperationsInput
			}
			code := randomDesktopKey(16)
			e = tx.QueryRow(ctx, "INSERT INTO orca_desktop_devices(tenant_id,subject,label,pair_hash) VALUES($1,$2,$3,$4) RETURNING id", tenant, actor, name, deviceDigest(code)).Scan(&id)
			reply = map[string]any{"id": id, "code": code, "workspace": slug}
		case "revoke":
			e = tx.QueryRow(ctx, `UPDATE orca_desktop_devices SET revoked_at=now(),token_hash=NULL,pair_hash=NULL
    WHERE id=$1 AND tenant_id=$2 AND subject=$3 AND revoked_at IS NULL RETURNING id`, in.ID, tenant, actor).Scan(&id)
			if errors.Is(e, pgx.ErrNoRows) {
				return nil, ErrForbidden
			}
			reply = map[string]any{"revoked": id}
		default:
			return nil, ErrOperationsInput
		}
		if e != nil {
			return nil, e
		}
	}
	_, e = tx.Exec(ctx, "INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,'{}')", tenant, actor, "orca.device."+in.Action, id.String())
	if e != nil {
		return nil, e
	}
	return reply, tx.Commit(ctx)
}

func (s *PostgresStore) DesktopIdentity(ctx context.Context, slug, token string) (string, bool, error) {
	if !strings.HasPrefix(token, "ord1_") || len(token) != 69 {
		return "", false, ErrForbidden
	}
	var actor string
	var pending bool
	e := s.pool.QueryRow(ctx, `SELECT d.subject,d.last_seen_at IS NULL FROM orca_desktop_devices d JOIN tenants t ON t.id=d.tenant_id JOIN memberships m ON m.tenant_id=d.tenant_id AND m.subject=d.subject
 WHERE t.slug=$1 AND d.token_hash=$2 AND d.revoked_at IS NULL AND d.expires_at>now() AND m.active AND m.role IN ('owner','reviewer','admin')`, slug, deviceDigest(token)).Scan(&actor, &pending)
	if e != nil {
		return "", false, ErrForbidden
	}
	return actor, pending, nil
}

// A redeemed credential only authorizes a pulse until its owner and workspace
// have been verified. Retries never renew the original 30-day lifetime.
func (s *PostgresStore) DesktopPulse(ctx context.Context, slug, token, actor string) error {
	result, e := s.pool.Exec(ctx, `UPDATE orca_desktop_devices d SET
 expires_at=CASE WHEN last_seen_at IS NULL THEN now()+interval '30 days' ELSE expires_at END,
 last_seen_at=now() FROM tenants t,memberships m
 WHERE t.id=d.tenant_id AND t.slug=$1 AND d.token_hash=$2 AND d.subject=$3
 AND d.revoked_at IS NULL AND d.expires_at>now() AND m.tenant_id=d.tenant_id AND m.subject=d.subject
 AND m.active AND m.role IN ('owner','reviewer','admin')`, slug, deviceDigest(token), actor)
	if e != nil {
		return e
	}
	if result.RowsAffected() != 1 {
		return ErrForbidden
	}
	return nil
}
