package store

import (
	"context"
	"encoding/json"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"strings"
)

// A current PR is a candidate only. The decision re-reads all identity and
// evidence rows under locks, including the exact receipt shown to the operator.
const handoffReport = `SELECT jsonb_build_object('collaborations',coalesce((SELECT jsonb_agg(c) FROM (
 SELECT t.id task_id,t.repository,t.origin_number,d.run_id,d.node_name,live.subject,live.version,live.file_count,live.conflicts,live.converged,
 live.personal_at,live.cloud_at,ch.accepting,ch.heartbeat>now()-interval '15 seconds' AND a.locked_until>now() online
 FROM orca_live_worktrees live JOIN orca_collaboration_hosts ch ON ch.attempt_id=live.attempt_id
 JOIN agent_task_attempts a ON a.id=ch.attempt_id JOIN agent_tasks t ON t.id=a.task_id
 JOIN agent_orca_dispatches d ON d.attempt_id=a.id
 WHERE t.tenant_id=$1 AND ($3::uuid IS NULL OR t.id=$3)
 ORDER BY live.conflicts DESC,live.id LIMIT 50 OFFSET $2)c),'[]'),'handoffs',coalesce(jsonb_agg(x),'[]')) FROM (
 SELECT h.id,h.task_id,h.requester,h.state,h.final_note,t.repository,t.origin_number,t.revision,t.api_base_url,
 EXISTS(SELECT FROM memberships m WHERE m.tenant_id=t.tenant_id AND m.subject=h.requester AND m.active) member_active,
 live.repository_mode live_repository,live.id live_session,live.version live_version,live.conflicts live_conflicts,live.file_count live_files,live.converged live_converged,live.personal_at live_personal_at,live.cloud_at live_cloud_at,
 h.cloud_plan_id,b.cloud_requested_at,b.snapshot_sha256,b.id receipt,b.branch,b.head_sha,b.decision,b.decision_note,b.mirror_checked_at,
 CASE WHEN b.mirror_state='matched' AND b.mirror_checked_at<now()-interval '10 minutes' THEN 'stale' ELSE b.mirror_state END mirror,
 b.review_run,b.review_number,coalesce((SELECT jsonb_agg(jsonb_build_object('run',r.id,'number',j.review_number,'review',r.state,'gate',g.conclusion,'ci',c.state,'checked',c.observed_at) ORDER BY r.created_at DESC)
 FROM review_requests q JOIN review_runs r ON r.request_id=q.id AND q.current_run_id=r.id
 JOIN review_jobs j ON j.id=r.legacy_job_id AND j.review_number=q.review_number AND j.installation_id=q.installation_id
 LEFT JOIN review_merge_gate_decisions g ON g.run_id=r.id AND g.enabled
 LEFT JOIN review_provider_check_observations c ON c.run_id=r.id AND c.head_sha=b.head_sha
 WHERE q.tenant_id=t.tenant_id AND q.installation_id=t.installation_id AND q.repository=t.repository AND q.api_base_url=t.api_base_url
 AND r.head_sha=b.head_sha AND j.head_sha=b.head_sha AND j.head_ref=b.branch AND j.base_ref=t.source_base_ref),'[]') reviews
 FROM agent_handoff_requests h JOIN agent_tasks t ON t.id=h.task_id
 LEFT JOIN orca_live_worktrees live ON live.handoff_id=h.id
 LEFT JOIN LATERAL (SELECT * FROM orca_personal_receipts WHERE handoff_id=h.id AND action='report' ORDER BY created_at DESC,id DESC LIMIT 1)b ON true
 WHERE t.tenant_id=$1 AND h.state IN ('ready','reconciling','terminated','accepted','reassigned','cloud') AND ($3::uuid IS NULL OR t.id=$3)
 ORDER BY h.final_at IS NULL DESC,h.created_at DESC,h.id LIMIT 50 OFFSET $2)x`

func resolveHandoff(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in OperationsCommand) error {
	t, e := scanAgentTask(tx.QueryRow(ctx, "SELECT "+agentTaskColumns+" FROM agent_tasks WHERE id=$1 AND tenant_id=$2 FOR UPDATE", in.Task, tenant))
	if e != nil {
		return e
	}
	if t.Revision != in.Revision || t.State != "cancelled" {
		return ErrConflict
	}
	var state, subject string
	e = tx.QueryRow(ctx, "SELECT state,requester FROM agent_handoff_requests WHERE task_id=$1 AND id=$2 AND state IN ('ready','reconciling') FOR UPDATE", t.ID, in.ID).Scan(&state, &subject)
	if e != nil {
		return e
	}
	var receipt uuid.UUID
	var head, branch, decision string
	var fresh bool
	e = tx.QueryRow(ctx, `SELECT id,head_sha,branch,decision,coalesce(mirror_state='matched' AND mirror_checked_at BETWEEN now()-interval '10 minutes' AND now(),false)
 FROM orca_personal_receipts WHERE handoff_id=$1 AND action='report' ORDER BY created_at DESC,id DESC LIMIT 1 FOR UPDATE`, in.ID).Scan(&receipt, &head, &branch, &decision, &fresh)
	if e != nil && e != pgx.ErrNoRows {
		return e
	}
	if receipt != in.Receipt || state != in.Phase {
		return ErrConflict
	}
	if in.Action != "handoff_end" && in.Action != "handoff_reassign" {
		var live bool
		if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orca_live_worktrees WHERE handoff_id=$1)", in.ID).Scan(&live); e != nil {
			return e
		}
		if live {
			return ErrConflict
		}
	}
	final := "terminated"
	switch in.Action {
	case "handoff_reassign":
		in.Subject = strings.TrimSpace(in.Subject)
		if in.Subject == "" || in.Subject == subject {
			return ErrOperationsInput
		}
		var active bool
		if e = tx.QueryRow(ctx, "SELECT active FROM memberships WHERE tenant_id=$1 AND subject=$2 AND role IN ('owner','admin','reviewer') FOR SHARE", tenant, in.Subject).Scan(&active); e != nil {
			return e
		}
		if !active {
			return ErrConflict
		}
		final = "reassigned"
	case "handoff_cloud":
		if state != "ready" || receipt == uuid.Nil || decision != "" || !fresh {
			return ErrConflict
		}
		return returnToCloud(ctx, tx, t, in, actor, subject, branch, head)
	case "handoff_end":
	case "handoff_return", "handoff_accept":
		if state != "ready" || receipt == uuid.Nil || decision != "" || actor == subject {
			return ErrConflict
		}
		if in.Action == "handoff_return" {
			_, e = tx.Exec(ctx, "UPDATE orca_personal_receipts SET decision='returned',decision_note=$2 WHERE id=$1", receipt, in.Reason)
			if e != nil {
				return e
			}
			return sessionNotice(ctx, tx, t.ID, receipt, "personal-returned", "A reviewer requested changes. Check your personal task for the reason and report a new commit.")
		}
		if !fresh || in.Run == uuid.Nil || in.Number < 1 {
			return ErrConflict
		}
		args := agentReviewArgs(t, in.Number, head, t.SourceBaseRef)
		args[7] = branch
		var obs domain.ProviderCheckObservation
		e = tx.QueryRow(ctx, `SELECT c.head_sha,c.state,c.checks,c.truncated,c.observed_at `+agentReviewJoins+`
  JOIN review_provider_check_observations c ON c.run_id=r.id
  JOIN review_merge_gate_decisions g ON g.run_id=r.id
  JOIN provider_installations i ON i.id=request.installation_id AND i.active AND i.verification_state='verified'
  JOIN memberships m ON m.tenant_id=request.tenant_id AND m.subject=$11 AND m.active
  `+agentReviewBinding+` AND r.id=$10 AND request.current_run_id=r.id AND r.state='completed'
  AND j.state='succeeded' AND g.enabled AND g.conclusion='success' AND r.superseded_by IS NULL
  FOR SHARE OF request,r,j,c,g,i,m`, append(args, in.Run, subject)...).Scan(&obs.HeadSHA, &obs.State, &obs.Checks, &obs.Truncated, &obs.ObservedAt)
		if e != nil {
			return e
		}
		if ok, _ := domain.AgentChecksReady(obs, t.Workflow, head, in.Number); !ok {
			return ErrConflict
		}
		evidence, _ := json.Marshal(map[string]any{"head": head, "observed_at": obs.ObservedAt, "checks": len(obs.Checks)})
		_, e = tx.Exec(ctx, "UPDATE orca_personal_receipts SET decision='accepted',decision_note=$2,review_run=$3,review_number=$4,evidence=$5 WHERE id=$1", receipt, in.Reason, in.Run, in.Number, evidence)
		if e != nil {
			return e
		}
		final = "accepted"
	default:
		return ErrOperationsInput
	}
	_, e = tx.Exec(ctx, "UPDATE agent_handoff_requests SET state=$2,final_at=now(),final_by=$3,final_note=$4 WHERE id=$1", in.ID, final, actor, in.Reason)
	if e != nil {
		return e
	}
	if final == "reassigned" {
		id := uuid.New()
		_, e = tx.Exec(ctx, `INSERT INTO agent_handoff_requests(id,task_id,revision,requester,state,decided_by,decision_id,decided_at,previous_id)
  VALUES($1,$2,$3,$4,'reconciling',$5,gen_random_uuid(),now(),$6)`, id, t.ID, t.Revision, in.Subject, actor, in.ID)
		if e != nil {
			return e
		}
		return sessionNotice(ctx, tx, t.ID, id, "handoff-reassigned", "A replacement recipient was assigned. An administrator must reconcile the former workspace before confirming handoff.")
	}
	return nil
}
