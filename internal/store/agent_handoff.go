package store

import (
	"context"
	"errors"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Caller already holds the task row and has checked the membership. A reviewer
// can request work, but only an administrator can revoke the writer and mark
// the handoff ready after checking the worker, branch and in-flight writes.
func employeeHandoffTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	out := domain.SessionReceipt{TurnID: in.HandoffID}
	if in.RequestID == uuid.Nil || in.Revision < 1 {
		return out, ErrInvalidAgentTask
	}
	t, err := scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=$1 FOR UPDATE`, task))
	if err != nil {
		return out, err
	}
	if in.Action == "request_takeover" {
		if in.Revision != t.Revision || !agentTaskStateCancellable(t.State) {
			return out, ErrConflict
		}
		out.TurnID = in.RequestID
		tag, err := tx.Exec(ctx, `INSERT INTO agent_handoff_requests(id,task_id,revision,requester,state)
 VALUES($1,$2,$3,$4,'requested') ON CONFLICT DO NOTHING`, in.RequestID, task, t.Revision, actor)
		if err != nil {
			return out, err
		}
		if tag.RowsAffected() == 0 {
			var same bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_handoff_requests WHERE id=$1 AND task_id=$2 AND revision=$3 AND requester=$4)`, in.RequestID, task, t.Revision, actor).Scan(&same); err != nil {
				return out, err
			}
			if !same {
				return out, ErrConflict
			}
			return out, nil
		}
		return out, sessionNotice(ctx, tx, task, in.RequestID, "takeover-request", "A team member requested takeover. An owner or admin can review it in Agent Work. Automation is still active.")
	}
	var requester, state string
	var rev int
	var active, duplicate bool
	err = tx.QueryRow(ctx, `SELECT h.requester,h.state,h.revision,EXISTS(SELECT FROM memberships m WHERE m.tenant_id=$3 AND m.subject=h.requester AND m.active AND m.role IN ('reviewer','owner','admin')),
 COALESCE(CASE WHEN $4='confirm_takeover' THEN h.confirmation_id=$5 AND h.confirmed_by=$6 AND h.reconciliation=$7
 ELSE h.decision_id=$5 AND h.decided_by=$6 AND (h.state='declined')=($4='decline_takeover') END,false)
 FROM agent_handoff_requests h WHERE h.task_id=$1 AND h.id=$2 FOR UPDATE`, task, in.HandoffID, t.TenantID, in.Action, in.RequestID, actor, strings.TrimSpace(in.Text)).Scan(&requester, &state, &rev, &active, &duplicate)
	if err != nil {
		return out, sessionError(err)
	}
	if duplicate {
		return out, nil
	}
	if t.Revision != in.Revision {
		return out, ErrConflict
	}
	if in.Action == "confirm_takeover" {
		text := strings.TrimSpace(in.Text)
		if len(text) < 8 || len(text) > 1800 || strings.ContainsRune(text, 0) {
			return out, ErrInvalidAgentTask
		}
		if state != "reconciling" || t.State != "cancelled" || !active {
			return out, ErrConflict
		}
		tag, err := tx.Exec(ctx, `UPDATE agent_handoff_requests SET state='ready',confirmed_by=$2,confirmation_id=$3,confirmed_at=now(),reconciliation=$4
 WHERE id=$1 AND NOT EXISTS(SELECT FROM agent_task_attempts WHERE task_id=$5 AND state='running')
 AND NOT EXISTS(SELECT FROM agent_task_publication_recoveries r JOIN agent_task_attempts a ON a.id=r.attempt_id WHERE a.task_id=$5 AND r.state='queued')
 AND NOT EXISTS(SELECT FROM agent_task_credential_issuances c JOIN agent_task_attempts a ON a.id=c.attempt_id WHERE a.task_id=$5 AND c.state='reserved')
 AND NOT EXISTS(SELECT FROM agent_merge_ledger WHERE task_id=$5 AND (locked_until>now() OR state IN ('ready','retry')))`, in.HandoffID, actor, in.RequestID, text, task)
		if err != nil {
			return out, err
		}
		if tag.RowsAffected() != 1 {
			return out, ErrConflict
		}
		return out, sessionNotice(ctx, tx, task, in.RequestID, "takeover-ready", "An administrator confirmed handoff checks. The recipient can inspect the reconciliation record in Agent Work.")
	}
	if rev != in.Revision || state != "requested" || !agentTaskStateCancellable(t.State) {
		return out, ErrConflict
	}
	next := "declined"
	if in.Action == "approve_takeover" {
		if !active {
			return out, ErrConflict
		}
		if _, err = cancelAgentTaskTx(ctx, tx, t, actor, "Employee takeover approved. Reconcile worker and publication before editing."); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO agent_task_handoffs(task_id,task_revision,actor,previous_state) VALUES($1,$2,$3,$4)`, task, t.Revision, requester, t.State); err != nil {
			return out, err
		}
		next = "reconciling"
	}
	_, err = tx.Exec(ctx, `UPDATE agent_handoff_requests SET state=$2,decided_by=$3,decision_id=$4,decided_at=now() WHERE id=$1`, in.HandoffID, next, actor, in.RequestID)
	return out, err
}

func (s *PostgresStore) loadHandoffRequest(ctx context.Context, d *domain.AgentTaskDetail, actor, role string) error {
	d.CanRequestHandoff = role == "reviewer" && agentTaskStateCancellable(d.Task.State)
	var h domain.HandoffRequest
	err := s.pool.QueryRow(ctx, `SELECT id,requester,state,coalesce(decided_by,''),coalesce(confirmed_by,''),coalesce(reconciliation,'')
 FROM agent_handoff_requests WHERE task_id=$1 AND (revision=$2 OR state IN ('reconciling','ready'))
 AND (requester=$3 OR $4) ORDER BY created_at DESC LIMIT 1`, d.Task.ID, d.Task.Revision, actor, role == "owner" || role == "admin").Scan(&h.ID, &h.Actor, &h.State, &h.Decision, &h.Confirmation, &h.Evidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		d.HandoffRequest = &h
	}
	return err
}
