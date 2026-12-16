package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const botReport = `SELECT jsonb_build_object('connections',coalesce(jsonb_agg(row_to_json(x)),'[]')) FROM (
 SELECT b.id,b.login,b.revision,b.generation,b.policy,b.enabled AND i.active enabled,
 i.provider,i.api_base_url api,i.repository_scope repository,i.external_id external,i.verification_state,
 b.hook,b.checked_at,b.received_at,b.pending_policy,b.queue_depth,b.queue_failed,
 CASE WHEN b.enabled AND NOT i.active THEN 'disabled' WHEN b.enabled AND coalesce(b.checked_at,b.updated_at)<now()-interval '3 minutes' THEN 'offline' ELSE b.result END result,
 coalesce((SELECT jsonb_agg(jsonb_build_object('actor',external_id,'subject',subject)) FROM bot_members m WHERE m.connection_id=i.id),'[]') members,
 coalesce((SELECT jsonb_agg(d) FROM (SELECT delivery,event,command,result,received_at,outcome,reason,attempts,task_id,run_id FROM bot_deliveries WHERE connection_id=i.id AND ($2::text='' OR delivery=$2 OR delivery=encode(sha256(convert_to(i.id::text||'/'||$2,'UTF8')),'hex')) ORDER BY received_at DESC LIMIT 8)d),'[]') deliveries,
 coalesce((SELECT jsonb_agg(t) FROM (SELECT a.id,a.origin_number,a.state,a.requested_by,
 (SELECT d.run_id FROM agent_task_attempts j JOIN agent_orca_dispatches d ON d.attempt_id=j.id WHERE j.task_id=a.id ORDER BY d.recorded_at DESC LIMIT 1) run,
 (SELECT h.requester FROM agent_handoff_requests h WHERE h.task_id=a.id AND h.state='ready' LIMIT 1) employee,
 (SELECT h.state FROM agent_handoff_requests h WHERE h.task_id=a.id ORDER BY h.created_at DESC LIMIT 1) transfer,
 (SELECT r.mirror_checked_at FROM orca_personal_receipts r JOIN agent_handoff_requests h ON h.id=r.handoff_id WHERE h.task_id=a.id AND h.state IN ('ready','accepted') AND r.action='report' ORDER BY r.created_at DESC,r.id DESC LIMIT 1) checked,
 (SELECT CASE WHEN r.mirror_state='matched' AND r.mirror_checked_at<now()-interval '10 minutes' THEN 'stale' ELSE r.mirror_state END FROM orca_personal_receipts r JOIN agent_handoff_requests h ON h.id=r.handoff_id WHERE h.task_id=a.id AND h.state IN ('ready','accepted') AND r.action='report' ORDER BY r.created_at DESC,r.id DESC LIMIT 1) mirror,
 (SELECT r.head_sha FROM orca_personal_receipts r JOIN agent_handoff_requests h ON h.id=r.handoff_id WHERE h.task_id=a.id AND h.state IN ('ready','accepted') ORDER BY r.created_at DESC LIMIT 1) head
 FROM agent_tasks a WHERE a.tenant_id=b.tenant_id AND a.installation_id=i.id ORDER BY a.updated_at DESC LIMIT 12)t),'[]') tasks
 FROM bot_connections b JOIN provider_installations i ON i.id=b.id WHERE b.tenant_id=$1 ORDER BY b.updated_at DESC,b.id)x`

func (s *PostgresStore) BotConsole(ctx context.Context, actor, slug string, in botlink.Command, available []botlink.Profile) (any, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	tenant, role, e := authorizedTenantTx(ctx, tx, actor, slug)
	if e != nil {
		return nil, e
	}
	if role != "admin" && role != "owner" {
		return nil, ErrForbidden
	}
	var profile botlink.Profile
	catalog := []botlink.Profile{}
	for _, p := range available {
		if p.Tenant == tenant {
			catalog = append(catalog, p)
			if p.ID == in.ID {
				profile = p
			}
		}
	}
	if in.Action == "list" {
		var raw json.RawMessage
		if len(in.Delivery) > 512 {
			return nil, ErrOperationsInput
		}
		e = tx.QueryRow(ctx, botReport, tenant, in.Delivery).Scan(&raw)
		return map[string]any{"available": catalog, "commands": botlink.Commands, "report": raw}, e
	}
	if in.ID == uuid.Nil || strings.TrimSpace(in.Reason) == "" || len(in.Reason) > 500 {
		return nil, ErrOperationsInput
	}
	if in.Action != "disable" && !profile.Valid() {
		return nil, ErrForbidden
	}
	if in.Action == "connect" || in.Action == "policy" {
		if in.Policy == nil || !in.Policy.Valid() {
			return nil, ErrOperationsInput
		}
	}
	id := in.ID
	if in.Action == "connect" {
		var first bool
		if e = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM provider_installations WHERE tenant_id=$1 AND active)`, tenant).Scan(&first); e != nil {
			return nil, e
		}
		if in.Revision != 0 {
			return nil, ErrConflict
		}
		if e = checkBotScope(ctx, tx, profile); e != nil {
			return nil, e
		}
		tag, e := tx.Exec(ctx, `INSERT INTO provider_installations(id,tenant_id,provider,api_base_url,repository_scope,external_id,automatic_reviews,credential_ref,verification_state)
 VALUES($1,$2,$3,$4,$5,$6,$7,'bot:'||$1::uuid::text,'pending') ON CONFLICT DO NOTHING`, id, tenant, profile.Provider, profile.API, profile.Repository, profile.External, in.Policy.Reviews)
		if e != nil {
			return nil, e
		}
		if tag.RowsAffected() != 1 {
			return nil, ErrConflict
		}
		if first {
			_, e = tx.Exec(ctx, `INSERT INTO workspace_setup_checkpoints(tenant_id,current_step,revision,updated_by) VALUES($1,'review_scope',1,$2) ON CONFLICT(tenant_id) DO NOTHING`, tenant, actor)
			if e != nil {
				return nil, e
			}
		}
		_, e = tx.Exec(ctx, `INSERT INTO bot_connections(id,tenant_id,login,policy) VALUES($1,$2,$3,$4)`, id, tenant, profile.Login, in.Policy)
		if e != nil {
			return nil, e
		}
	} else {
		d, e := loadBot(ctx, tx, tenant, id, true)
		if e != nil {
			return nil, e
		}
		if in.Revision != d.Revision || (in.Action != "disable" && d.Profile != profile) {
			return nil, ErrConflict
		}
		if !d.Enabled && in.Action != "enable" && in.Action != "disable" && in.Action != "unmap" {
			return nil, ErrConflict
		}
		refresh := false
		switch in.Action {
		case "disable":
			d.Enabled = false
			d.Generation++
			refresh = true
		case "enable":
			if d.Enabled {
				return nil, ErrConflict
			}
			if e = checkBotScope(ctx, tx, profile); e != nil {
				return nil, e
			}
			d.Enabled = true
			refresh = true
		case "rotate":
			d.Generation++
			refresh = true
		case "sync":
			d.Pending = true
		case "policy":
			d.Policy = *in.Policy
			d.Pending = true
		case "map", "unmap":
			n, err := strconv.ParseInt(in.Actor, 10, 64)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != in.Actor || in.Subject == "" {
				return nil, ErrOperationsInput
			}
			if in.Action == "map" {
				tag, err := tx.Exec(ctx, `INSERT INTO bot_members(connection_id,external_id,subject) SELECT $1,$2,subject FROM memberships WHERE tenant_id=$3 AND subject=$4 AND active ON CONFLICT DO NOTHING`, id, in.Actor, tenant, in.Subject)
				if err != nil {
					return nil, err
				}
				if tag.RowsAffected() != 1 {
					return nil, ErrConflict
				}
			} else {
				tag, err := tx.Exec(ctx, "DELETE FROM bot_members WHERE connection_id=$1 AND external_id=$2 AND subject=$3", id, in.Actor, in.Subject)
				if err != nil {
					return nil, err
				}
				if tag.RowsAffected() != 1 {
					return nil, ErrConflict
				}
			}
		default:
			return nil, ErrOperationsInput
		}
		_, e = tx.Exec(ctx, `UPDATE bot_connections SET revision=revision+1,generation=$2,enabled=$3,policy=$4,updated_at=now(),pending_policy=$6,
 result=CASE WHEN $5 THEN 'pending' ELSE result END,checked_at=CASE WHEN $5 THEN NULL ELSE checked_at END WHERE id=$1`, id, d.Generation, d.Enabled, d.Policy, refresh, d.Pending)
		if e != nil {
			return nil, e
		}
		if in.Action == "policy" {
			if _, e = tx.Exec(ctx, "UPDATE provider_installations SET automatic_reviews=$2,updated_at=now() WHERE id=$1", id, d.Reviews); e != nil {
				return nil, e
			}
		}
		if refresh {
			_, e = tx.Exec(ctx, `UPDATE provider_installations SET active=$2,automatic_reviews=$3,verification_state='pending',updated_at=now() WHERE id=$1`, id, d.Enabled, d.Reviews)
			if e != nil {
				return nil, e
			}
		}
	}
	_, e = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,$5)`, tenant, actor, "bot."+in.Action, id.String(), in)
	if e != nil {
		return nil, e
	}
	return map[string]any{"id": id, "revision": in.Revision + 1}, tx.Commit(ctx)
}

func checkBotScope(ctx context.Context, tx pgx.Tx, p botlink.Profile) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,156))", p.API); err != nil {
		return err
	}
	rows, e := tx.Query(ctx, `SELECT repository_scope,external_id,tenant_id,credential_ref,coalesce((SELECT login FROM bot_connections b WHERE b.id=provider_installations.id),'') FROM provider_installations WHERE active AND provider=$1 AND api_base_url=$2 AND id<>$3`, p.Provider, p.API, p.ID)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var scope, ext, ref, login string
		var owner uuid.UUID
		if err := rows.Scan(&scope, &ext, &owner, &ref, &login); err != nil {
			return err
		}
		shared := p.Provider == domain.ProviderGitHub && owner == p.Tenant && login == p.Login && strings.HasPrefix(ref, "bot:")
		if (ext == p.External && !shared) || repositoryScopeAllows(scope, p.Repository) || strings.EqualFold(scope, p.Repository) {
			return ErrConflict
		}
	}
	return rows.Err()
}
func loadBot(ctx context.Context, tx pgx.Tx, tenant, id uuid.UUID, lock bool) (botlink.Desired, error) {
	var d botlink.Desired
	q := `SELECT i.id,i.tenant_id,i.provider,i.api_base_url,i.repository_scope,i.external_id,b.login,b.pending_policy,b.policy,b.revision,b.generation,b.hook,b.enabled AND i.active,b.result='ready' AND i.verification_state='verified' AND coalesce(b.checked_at>now()-interval '3 minutes',false)
 FROM provider_installations i JOIN bot_connections b ON i.id=b.id WHERE i.tenant_id=$1 AND i.id=$2 AND i.credential_ref='bot:'||i.id::text`
	if lock {
		q += " FOR UPDATE OF i,b"
	}
	err := tx.QueryRow(ctx, q, tenant, id).Scan(&d.ID, &d.Tenant, &d.Provider, &d.API, &d.Repository, &d.External, &d.Login, &d.Pending, &d.Policy, &d.Revision, &d.Generation, &d.Hook, &d.Enabled, &d.Ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}
func (s *PostgresStore) BotSync(ctx context.Context, p botlink.Profile, r *botlink.Receipt) (botlink.Desired, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return botlink.Desired{}, e
	}
	defer tx.Rollback(ctx)
	d, e := loadBot(ctx, tx, p.Tenant, p.ID, r != nil)
	if e != nil {
		return d, e
	}
	if d.Profile != p {
		return d, ErrForbidden
	}
	if r == nil {
		return d, nil
	}
	if r.Queued < 0 || r.Failed < 0 || r.Revision != d.Revision {
		return d, ErrConflict
	}
	state := "failed"
	switch r.Result {
	case "ready":
		if !d.Enabled || r.Hook <= 0 || r.Login != p.Login || r.Project <= 0 || len(r.Branch) > 255 || p.Provider == domain.ProviderGitLab && strconv.FormatInt(r.Project, 10) != p.External {
			return d, ErrConflict
		}
		state = "verified"
		d.Hook = r.Hook
		_, e = tx.Exec(ctx, `INSERT INTO provider_repository_inventory(installation_id,external_id,name,default_branch) VALUES($1,$2,$3,$4) ON CONFLICT(installation_id,external_id) DO UPDATE SET default_branch=excluded.default_branch,last_seen_at=now(),archived=false`, d.ID, strconv.FormatInt(r.Project, 10), p.Repository, r.Branch)
		if e != nil {
			return d, e
		}
	case "disabled":
		if d.Enabled || r.Hook != 0 {
			return d, ErrConflict
		}
		d.Hook = 0
	case "identity_failed", "hook_failed":
	default:
		return d, ErrOperationsInput
	}
	_, e = tx.Exec(ctx, `UPDATE bot_connections SET hook=$2,checked_at=now(),result=$3,
 pending_policy=CASE WHEN $3 IN ('ready','disabled') THEN false ELSE pending_policy END,
 failure_since=CASE WHEN $3 IN ('ready','disabled') THEN NULL ELSE coalesce(failure_since,now()) END,
 queue_depth=$4,queue_failed=$5,queue_since=CASE WHEN $4::int>0 OR $5::int>0 THEN coalesce(queue_since,now()) END
 WHERE id=$1`, p.ID, d.Hook, r.Result, r.Queued, r.Failed)
	if e != nil {
		return d, e
	}
	_, e = tx.Exec(ctx, `UPDATE provider_installations SET verification_state=$2,verification_updated_at=now() WHERE id=$1`, p.ID, state)
	if e != nil {
		return d, e
	}
	return d, tx.Commit(ctx)
}

func (s *PostgresStore) BotCredential(ctx context.Context, id uuid.UUID, job domain.ReviewJob) (botlink.Profile, error) {
	var p botlink.Profile
	err := s.pool.QueryRow(ctx, `SELECT i.id,i.tenant_id,i.provider,i.api_base_url,i.repository_scope,i.external_id,b.login
 FROM provider_installations i JOIN bot_connections b ON b.id=i.id WHERE i.id=$1 AND i.credential_ref=$2 AND i.active AND b.enabled AND b.result='ready' AND i.verification_state='verified' AND coalesce(b.checked_at>now()-interval '3 minutes',false)`, id, job.CredentialRef).Scan(&p.ID, &p.Tenant, &p.Provider, &p.API, &p.Repository, &p.External, &p.Login)
	if err != nil || p.Provider != job.Provider || p.API != job.APIBaseURL || p.External != job.InstallationExternalID || p.Repository != job.Repository || job.TenantID != p.Tenant || job.InstallationID != uuid.Nil && job.InstallationID != p.ID {
		return p, ErrForbidden
	}
	return p, nil
}

// Only a verified, scoped webhook may target a managed installation. Internal
// consumers (publication acknowledgements, scans) retain their own fences.
type webhookScope struct {
	id       uuid.UUID
	revision int
}

func WebhookContext(ctx context.Context, id uuid.UUID, revision int) context.Context {
	return context.WithValue(ctx, webhookScope{}, webhookScope{id, revision})
}
func checkWebhookScope(ctx context.Context, tx pgx.Tx, i domain.Installation) error {
	scope, ok := ctx.Value(webhookScope{}).(webhookScope)
	if !ok {
		return nil
	}
	if scope.id == uuid.Nil {
		if strings.HasPrefix(i.CredentialRef, "bot:") {
			return ErrUnknownInstallation
		}
		return nil
	}
	if scope.id != i.ID {
		return ErrUnknownInstallation
	}
	var ready bool
	err := tx.QueryRow(ctx, `SELECT true FROM bot_connections b JOIN provider_installations i ON i.id=b.id WHERE b.id=$1 AND b.enabled AND i.active AND b.revision=$2 AND b.result='ready' FOR SHARE OF i,b`, i.ID, scope.revision).Scan(&ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnknownInstallation
	}
	return err
}
func (s *PostgresStore) BotDelivery(ctx context.Context, id uuid.UUID, delivery, event, command string, d botlink.Delivery) error {
	_, err := s.pool.Exec(ctx, `WITH receipt AS (
 INSERT INTO bot_deliveries(connection_id,delivery,event,command,result,outcome,reason,task_id,run_id)
 SELECT $1,$2,$3,$4,$5,$6,left($7,320),
 (SELECT id FROM agent_tasks WHERE installation_id=$1 AND id=$8),
 (SELECT r.id FROM review_runs r JOIN review_jobs j ON j.id=r.legacy_job_id WHERE j.installation_id=$1 AND (r.id=$9 OR j.id=$10) LIMIT 1)
 ON CONFLICT(connection_id,delivery) DO UPDATE SET received_at=now(),attempts=bot_deliveries.attempts+1,result=excluded.result,
 outcome=excluded.outcome,reason=CASE WHEN excluded.outcome='duplicate' THEN bot_deliveries.reason ELSE excluded.reason END,
 task_id=coalesce(bot_deliveries.task_id,excluded.task_id),run_id=coalesce(bot_deliveries.run_id,excluded.run_id) RETURNING connection_id)
 UPDATE bot_connections SET received_at=now() WHERE id=(SELECT connection_id FROM receipt)`, id, delivery, event, command, d.Status, d.Outcome, d.Reason, d.Task, d.Run, d.Job)
	return err
}
