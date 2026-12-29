package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/worktreesync"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Both actions hold the task lock. A request is consent for this particular
// report only. A new commit, reassignment or return invalidates it.
func requestCloudReturn(ctx context.Context, tx pgx.Tx, actor string, in PersonalCommand) (uuid.UUID, bool, error) {
	var receipt uuid.UUID
	var pending bool
	if in.Snapshot == nil || !in.Snapshot.Valid() || in.Snapshot.Head != in.Head {
		return receipt, false, ErrConflict
	}
	raw, err := json.Marshal(in.Snapshot)
	if err != nil {
		return receipt, false, err
	}
	digest := in.Snapshot.Digest()
	err = tx.QueryRow(ctx, `SELECT r.id,r.cloud_requested_at IS NOT NULL
 FROM agent_tasks t JOIN agent_handoff_requests h ON h.task_id=t.id
 JOIN orca_personal_receipts r ON r.handoff_id=h.id
 WHERE t.id=$1 AND t.state='cancelled' AND t.origin_kind='issue'
 AND t.source_base_sha=$7 AND r.mirror_manifest=$8 AND (r.cloud_requested_at IS NULL OR r.snapshot_sha256=$9)
 AND h.state='ready' AND h.id=$2 AND h.requester=$3
 AND r.action='report' AND r.subject=$3 AND r.workspace_fingerprint=$4 AND r.branch=$5 AND r.head_sha=$6
 AND r.id=(SELECT id FROM orca_personal_receipts WHERE handoff_id=h.id AND action='report' ORDER BY created_at DESC,id DESC LIMIT 1)
 AND r.decision='' AND r.mirror_state='matched' AND r.mirror_checked_at BETWEEN now()-interval '10 minutes' AND now()
 FOR UPDATE OF h,r`, in.Task, in.Handoff, actor, in.Workspace, in.Branch, in.Head, in.Snapshot.Base, in.Snapshot.CommittedDigest(), digest).Scan(&receipt, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return receipt, false, ErrConflict
	}
	if err != nil || pending {
		return receipt, pending, err
	}
	prev, e := scanAgentTaskPlan(tx.QueryRow(ctx, "SELECT "+agentTaskPlanColumns+" FROM agent_task_plans WHERE task_id=$1 ORDER BY revision DESC LIMIT 1", in.Task))
	if errors.Is(e, pgx.ErrNoRows) {
		return receipt, false, ErrConflict
	}
	if e != nil {
		return receipt, false, e
	}
	if _, e = checkpointPlan(prev.Sections, receipt, in.Branch, *in.Snapshot); e != nil {
		return receipt, false, e
	}
	_, err = tx.Exec(ctx, "UPDATE orca_personal_receipts SET cloud_requested_at=now(),snapshot_sha256=$2,worktree_snapshot=$3 WHERE id=$1", receipt, digest, raw)
	return receipt, false, err
}

// Resume planning on the same issue. Never reactivate a cancelled attempt,
// change the publication base, or reuse its approval or execution permit.
func returnToCloud(ctx context.Context, tx pgx.Tx, t domain.AgentTask, in OperationsCommand, actor, subject, branch, head string) error {
	if actor == subject || t.OriginKind != "issue" || !t.Workflow.Enabled || t.SourceState != "ready" || in.Fingerprint != head || !personalHead.MatchString(head) || head == t.SourceBaseSHA || !personalBranch.MatchString(branch) {
		return ErrConflict
	}
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT true FROM agent_task_policies p
 JOIN provider_installations i ON i.id=$2 AND i.tenant_id=p.tenant_id AND i.active AND i.verification_state='verified'
 JOIN memberships m ON m.tenant_id=p.tenant_id AND m.subject=$7 AND m.active AND m.role IN ('owner','admin','reviewer')
 WHERE p.tenant_id=$1 AND p.provider=$3 AND p.api_base_url=$4 AND p.repository=$5 AND p.revision=$6
 AND p.mode<>'disabled' AND p.orca_required
 AND EXISTS(SELECT FROM orca_personal_receipts WHERE id=$8 AND subject=$7 AND cloud_requested_at IS NOT NULL)
 AND NOT EXISTS(SELECT FROM agent_task_attempts WHERE task_id=$9 AND (state='running' OR pull_request_number>0))
 AND NOT EXISTS(SELECT FROM agent_task_publication_recoveries x JOIN agent_task_attempts a ON a.id=x.attempt_id WHERE a.task_id=$9 AND x.state='queued')
 AND NOT EXISTS(SELECT FROM agent_task_credential_issuances x JOIN agent_task_attempts a ON a.id=x.attempt_id WHERE a.task_id=$9 AND x.state='reserved')
 AND NOT EXISTS(SELECT FROM agent_merge_ledger WHERE task_id=$9)
 AND NOT EXISTS(SELECT FROM agent_tasks newer WHERE newer.tenant_id=$1 AND newer.installation_id=$2 AND newer.repository=$5 AND newer.origin_kind='issue' AND newer.origin_number=$10 AND newer.created_at>$11)
 FOR SHARE OF p,i,m`, t.TenantID, t.InstallationID, t.Provider, t.APIBaseURL, t.Repository, t.PolicyRevision, subject, in.Receipt, t.ID, t.OriginNumber, t.CreatedAt).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrConflict
	}
	if err = checkAgentWorkflowBudgetTx(ctx, tx, t); err != nil {
		return err
	}
	prev, err := scanAgentTaskPlan(tx.QueryRow(ctx, "SELECT "+agentTaskPlanColumns+" FROM agent_task_plans WHERE task_id=$1 ORDER BY revision DESC LIMIT 1 FOR UPDATE", t.ID))
	if err != nil {
		return err
	}
	if prev.State != "approved" && prev.State != "awaiting_approval" {
		return ErrConflict
	}
	var data []byte
	var sum, verified string
	if err = tx.QueryRow(ctx, `SELECT worktree_snapshot,snapshot_sha256,coalesce(mirror_manifest,'') FROM orca_personal_receipts WHERE id=$1 AND snapshot_sha256 IS NOT NULL`, in.Receipt).Scan(&data, &sum, &verified); err != nil {
		return err
	}
	var snap worktreesync.Snapshot
	if json.Unmarshal(data, &snap) != nil || !snap.Valid() || snap.Digest() != sum || snap.CommittedDigest() != verified || snap.Base != t.SourceBaseSHA || snap.Head != head {
		return ErrConflict
	}
	input, err := checkpointPlan(prev.Sections, in.Receipt, branch, snap)
	if err != nil {
		return err
	}
	sections := *input.Sections
	if err = requireAgentWorkflowCriteriaTx(ctx, tx, t, sections); err != nil {
		return err
	}
	summary := input.CanonicalSummary()
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(summary)))
	raw, err := json.Marshal(sections)
	if err != nil {
		return err
	}
	var plan uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO agent_task_plans(task_id,revision,summary,sections,plan_sha256,created_by) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, t.ID, prev.Revision+1, summary, raw, digest, actor).Scan(&plan)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE agent_task_plans SET state='superseded' WHERE task_id=$1 AND id<>$2 AND state='awaiting_approval'", t.ID, plan); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE orca_personal_receipts SET decision='cloud',decision_note=$2 WHERE id=$1", in.Receipt, in.Reason); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE agent_handoff_requests SET state='cloud',cloud_plan_id=$2,final_at=now(),final_by=$3,final_note=$4 WHERE id=$1", in.ID, plan, actor, in.Reason); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, "UPDATE agent_task_handoffs SET returned_at=now() WHERE task_id=$1 AND returned_at IS NULL", t.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, "UPDATE agent_tasks SET state='awaiting_approval',revision=revision+1,updated_at=now() WHERE id=$1", t.ID); err != nil {
		return err
	}
	t.State = "awaiting_approval"
	t.Revision++
	if err = queueAgentTaskSourceProviderComment(ctx, tx, t, "plan", "", ""); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,'agent_task.plan_created',$3,jsonb_build_object('receipt',$4::uuid,'plan_sha256',$5::text,'task_id',$6::uuid,'plan_revision',$7::int))`, t.TenantID, actor, plan.String(), in.Receipt, digest, t.ID, prev.Revision+1)
	return err
}
