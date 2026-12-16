package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The attempt row is locked and the lease and immutable dispatch were checked
// by RecordAgentTaskAdapterEvent. A normal heartbeat cannot fetch an answer.
func syncOrcaQuestion(ctx context.Context, tx pgx.Tx, a *domain.AgentTaskAttempt, q domain.OrcaQuestion) error {
	if a.DeadlineAt == nil || q.Expires.After(*a.DeadlineAt) {
		return ErrInvalidAgentTask
	}
	if q.State == "open" {
		tag, err := tx.Exec(ctx, `INSERT INTO agent_orca_questions(id,attempt_id,task_revision,question,expires_at)
 SELECT $1,$2,t.revision,$3,$4 FROM agent_tasks t WHERE t.id=$5 AND t.state='executing' AND $4>now()
 AND NOT EXISTS(SELECT FROM agent_task_publication_checkpoints WHERE attempt_id=$2)
 AND (SELECT count(*) FROM agent_orca_questions WHERE attempt_id=$2)<8
 ON CONFLICT DO NOTHING`, q.ID, a.ID, q.Text, q.Expires, a.TaskID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if err = orcaNotice(ctx, tx, a.TaskID, q.ID, "open", fmt.Sprintf("Orca needs a business decision. Inspect Agent Work and answer there. For non-sensitive choices only, an authorized operator may use `@openreview answer %s <choice>` on the original Issue. No tool permissions can be granted here.", q.ID)); err != nil {
				return err
			}
		}
	}
	var state, answer string
	err := tx.QueryRow(ctx, `SELECT q.state,coalesce(q.answer,'') FROM agent_orca_questions q JOIN agent_tasks t ON t.id=$1
 WHERE q.id=$2 AND attempt_id=$3 AND question=$4 AND expires_at=$5 AND expires_at>now()
 AND t.state='executing' AND t.revision=q.task_revision FOR UPDATE OF q`, a.TaskID, q.ID, a.ID, q.Text, q.Expires).Scan(&state, &answer)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentTaskClaimLost
	}
	if err != nil {
		return err
	}
	if q.State == state {
		return nil
	}
	if q.State == "open" && state == "answered" {
		a.Answer = &domain.OrcaAnswer{ID: q.ID, Text: answer}
		return nil
	}
	if !(q.State == "sent" && state == "answered" || q.State == "resumed" && state == "sent") {
		return ErrInvalidAgentTask
	}
	_, err = tx.Exec(ctx, `UPDATE agent_orca_questions SET state=$2,sent_at=coalesce(sent_at,now()),resumed_at=CASE WHEN $2='resumed' THEN now() END WHERE id=$1`, q.ID, q.State)
	if err != nil {
		return err
	}
	body := "Answer delivered to the original Orca Dispatch. Waiting for evidence of progress."
	if q.State == "resumed" {
		body = "Orca progress confirmed on the original Dispatch after the answer."
	}
	return orcaNotice(ctx, tx, a.TaskID, q.ID, q.State, body)
}

func orcaNotice(ctx context.Context, tx pgx.Tx, task, id uuid.UUID, stage, body string) error {
	if os.Getenv("OPEN_REVIEW_AGENT_BOT_DISABLED") == "true" {
		return nil
	}
	return queueAgentTaskAttemptProviderComment(ctx, tx, task, id, "orca-"+stage, body)
}

func answerOrcaTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	out := domain.SessionReceipt{TurnID: in.QuestionID}
	text := strings.TrimSpace(in.Text)
	if in.QuestionID == uuid.Nil || text == "" || len(text) > 2000 || strings.ContainsRune(text, 0) {
		return out, ErrInvalidAgentTask
	}
	var attempt uuid.UUID
	err := tx.QueryRow(ctx, `SELECT a.id FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id JOIN agent_orca_questions q ON q.attempt_id=a.id
 WHERE t.id=$1 AND t.state='executing' AND t.revision=$2 AND q.task_revision=t.revision AND a.state='running'
 AND a.locked_until>now() AND a.deadline_at>now() AND q.id=$3 AND q.expires_at>now()
 AND (q.state='open' OR (q.request_id=$4 AND q.answer=$5 AND q.answered_by=$6))
 FOR UPDATE OF a,q`, task, in.Revision, in.QuestionID, in.RequestID, text, actor).Scan(&attempt)
	if err != nil {
		return out, sessionError(err)
	}
	ready, err := workPlanStartAllowedTx(ctx, tx, task, attempt)
	if err != nil {
		return out, err
	}
	if !ready {
		return out, ErrConflict
	}
	_, err = tx.Exec(ctx, `UPDATE agent_orca_questions SET state='answered',answer=$2,answered_by=$3,answered_at=now(),request_id=$4 WHERE id=$1 AND state='open'`, in.QuestionID, text, actor, in.RequestID)
	return out, sessionError(err)
}
