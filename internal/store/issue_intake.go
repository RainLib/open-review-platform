package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The repository policy row is already locked. Labels revoke only automation
// owned by that policy, never an employee's manual request or a Work Plan.
func observeIssueTx(ctx context.Context, tx pgx.Tx, inst domain.Installation, e domain.ProviderIssueEvent, label string, admit, parent bool) (bool, error) {
	var shadow, claimLive bool
	err := tx.QueryRow(ctx, `SELECT i.shadow OR i.installation_id<>$5,coalesce(i.reconcile AND i.installation_id=$5 AND i.claim_id=$6 AND i.next_poll>now(),false) FROM agent_issue_intake i JOIN agent_task_policies p ON p.id=i.policy_id
 WHERE p.tenant_id=$1 AND p.provider=$2 AND p.api_base_url=$3 AND p.repository=$4 FOR SHARE OF i`, inst.TenantID, inst.Provider, inst.APIBaseURL, e.Repository, inst.ID, e.ScanClaimID).Scan(&shadow, &claimLive)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if e.ScanClaimID != uuid.Nil && !claimLive {
		return false, ErrConflict
	}
	if !parent && !e.Assigned && e.Action == "unlabeled" && !strings.EqualFold(e.RemovedLabel, label) {
		return false, nil
	}
	if !parent && !e.Assigned && e.IsGitHubLabelAddition() && !strings.EqualFold(e.AddedLabel, label) {
		return false, nil
	}
	stamp := e.SourceTime
	if stamp.IsZero() {
		stamp = e.ReceivedAt
	}
	revision := automaticAgentTaskIssueRevision(e)
	tag, err := tx.Exec(ctx, `INSERT INTO agent_issue_observations(installation_id,repository,issue_number,source_time,revision,selected,shadow,action,assigned,sender_id,sender_verified)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$10,$11,EXISTS(SELECT 1 FROM installation_actors a JOIN memberships m ON m.tenant_id=a.tenant_id AND m.subject=a.subject WHERE a.tenant_id=$12 AND a.provider=$13 AND a.external_id=$11 AND a.installation_id=$1 AND m.active AND m.role IN ('owner','admin','reviewer')))
 ON CONFLICT(installation_id,repository,issue_number) DO UPDATE SET source_time=excluded.source_time,revision=excluded.revision,
 selected=excluded.selected,shadow=excluded.shadow,action=excluded.action,observed_at=now(),
 assigned=excluded.assigned,sender_id=excluded.sender_id,sender_verified=excluded.sender_verified
 WHERE agent_issue_observations.source_time<excluded.source_time OR
 (agent_issue_observations.source_time=excluded.source_time AND ($9 OR NOT excluded.selected OR agent_issue_observations.selected))`,
		inst.ID, e.Repository, e.IssueNumber, stamp, revision, admit, shadow, e.Action, e.ScanClaimID != uuid.Nil, e.Assigned, e.SenderID, inst.TenantID, inst.Provider)
	if err != nil || tag.RowsAffected() == 0 || shadow {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE tenant_id=$1 AND installation_id=$2 AND repository=$3 AND origin_number=$4 AND origin_kind='issue'
 AND requested_by='policy:auto' AND state IN ('received','awaiting_approval','execution_queued','executing','needs_attention')
 AND (NOT $5::boolean OR origin_revision<>$6) ORDER BY id FOR UPDATE`, inst.TenantID, inst.ID, e.Repository, e.IssueNumber, admit, revision)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var old []domain.AgentTask
	for rows.Next() {
		t, err := scanAgentTask(rows)
		if err != nil {
			return false, err
		}
		old = append(old, t)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	rows.Close()
	for _, t := range old {
		if _, err := cancelAgentTaskTx(ctx, tx, t, "policy:auto", "Source Issue changed, closed or lost its admission label"); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Claim one page without holding a transaction during provider I/O. The
// generation prevents a late result from moving another worker's cursor.
func (s *PostgresStore) ClaimIssueScan(ctx context.Context) (domain.IssueScan, error) {
	var scan domain.IssueScan
	err := s.pool.QueryRow(ctx, `WITH ready AS (
 SELECT i.policy_id FROM agent_issue_intake i JOIN agent_task_policies p ON p.id=i.policy_id
 JOIN provider_installations x ON x.id=i.installation_id AND x.tenant_id=p.tenant_id AND x.provider=p.provider AND x.api_base_url=p.api_base_url
 WHERE (x.credential_ref NOT LIKE 'bot:%' OR EXISTS(SELECT FROM bot_connections b WHERE b.id=x.id AND b.enabled AND (b.policy->>'issues')::boolean)) AND i.reconcile AND p.mode='manual' AND p.auto_admission_enabled AND x.active AND x.verification_state='verified' AND i.next_poll<=now()
 ORDER BY next_poll,i.policy_id LIMIT 1 FOR UPDATE OF i SKIP LOCKED)
 UPDATE agent_issue_intake i SET claim_id=gen_random_uuid(),next_poll=now()+interval '2 minutes',scan_started_at=coalesce(i.scan_started_at,now())
 FROM ready,agent_task_policies p,provider_installations x
 WHERE i.policy_id=ready.policy_id AND p.id=i.policy_id AND x.id=i.installation_id
 RETURNING i.claim_id,i.since_at,i.page_index,p.tenant_id,p.provider,p.api_base_url,p.repository,x.external_id,x.credential_ref,x.repository_scope`).Scan(
		&scan.ID, &scan.Since, &scan.Page, &scan.TenantID, &scan.Provider, &scan.APIBaseURL, &scan.Repository, &scan.InstallationExternalID, &scan.CredentialRef, &scan.Scope)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.IssueScan{}, nil
	}
	if err == nil && !repositoryScopeAllows(scan.Scope, scan.Repository) {
		return domain.IssueScan{}, ErrUnknownInstallation
	}
	return scan, err
}

func (s *PostgresStore) FinishIssueScan(ctx context.Context, id uuid.UUID, more, success bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent_issue_intake SET claim_id=NULL,
 failures=CASE WHEN $3 THEN 0 ELSE failures+1 END,
 next_poll=now()+CASE WHEN NOT $3 THEN interval '5 minutes' WHEN $2 THEN interval '2 seconds' ELSE interval '2 minutes' END,
 last_success=CASE WHEN $3 THEN now() ELSE last_success END,
 page_index=CASE WHEN NOT $3 THEN page_index WHEN $2 THEN page_index+1 ELSE 1 END,
 since_at=CASE WHEN $3 AND NOT $2 THEN greatest(since_at,scan_started_at-interval '2 minutes') ELSE since_at END,
 scan_started_at=CASE WHEN $3 AND NOT $2 THEN NULL ELSE scan_started_at END WHERE claim_id=$1`, id, more, success)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

func saveIssueAssignment(ctx context.Context, tx pgx.Tx, installation uuid.UUID, repo string, issue int, stamp time.Time, ids []string, readBack bool) error {
	if ids == nil {
		return nil
	}
	// An undated snapshot can seed a missing assignment but cannot replace a
	// newer observation. Prefer a provider read over a hook at the same time.
	_, err := tx.Exec(ctx, `INSERT INTO agent_issue_assignments(installation_id,repository,issue_number,source_time,assignee_ids)
 VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(installation_id,repository,issue_number) DO UPDATE
 SET source_time=excluded.source_time,assignee_ids=excluded.assignee_ids
 WHERE agent_issue_assignments.source_time<excluded.source_time
 OR (agent_issue_assignments.source_time=excluded.source_time AND $6
     AND agent_issue_assignments.assignee_ids IS DISTINCT FROM excluded.assignee_ids)`,
		installation, repo, issue, stamp, ids, readBack)
	return err
}
