package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Both ingress paths hold the exact task row lock and check an active owner
// or administrator first. Never turn a reply into plan edits or tool grants.
func coordinateTx(ctx context.Context, tx pgx.Tx, actor string, task uuid.UUID, in domain.SessionAction) (domain.SessionReceipt, error) {
	var out domain.SessionReceipt
	if in.RequestID == uuid.Nil {
		return out, ErrInvalidAgentTask
	}
	if in.Action == "answer" && in.SessionID == uuid.Nil {
		return answerOrcaTx(ctx, tx, actor, task, in)
	}
	if in.Action == "takeover" {
		t, err := scanAgentTask(tx.QueryRow(ctx, `SELECT `+agentTaskColumns+` FROM agent_tasks WHERE id=$1 FOR UPDATE`, task))
		if err != nil {
			return out, err
		}
		if t.Revision != in.Revision || !agentTaskStateCancellable(t.State) {
			return out, ErrConflict
		}
		if _, err = cancelAgentTaskTx(ctx, tx, t, actor, "Human takeover. Reconcile any in-flight publication before editing."); err != nil {
			return out, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO agent_task_handoffs(task_id,task_revision,actor,previous_state) VALUES($1,$2,$3,$4)`, task, t.Revision, actor, t.State)
		if err != nil {
			return out, err
		}
		// Bot takeover revokes immediately. Preserve an existing employee request,
		// otherwise start a reconciliation for the acting administrator.
		err = tx.QueryRow(ctx, `INSERT INTO agent_handoff_requests(id,task_id,revision,requester,state,decided_by,decision_id,decided_at)
 VALUES($1,$2,$3,$4,'reconciling',$4,$1,now())
 ON CONFLICT(task_id,revision) WHERE state IN ('requested','reconciling','ready') DO UPDATE SET state='reconciling',decided_by=excluded.decided_by,
 decision_id=excluded.decision_id,decided_at=now() WHERE agent_handoff_requests.state='requested' RETURNING id`, in.RequestID, task, t.Revision, actor).Scan(&out.TurnID)
		return out, err
	}
	text := strings.TrimSpace(in.Text)
	if text == "" || len(text) > 2000 || strings.ContainsRune(text, 0) || in.SessionID == uuid.Nil || in.PlanID == uuid.Nil {
		return out, ErrInvalidAgentTask
	}
	if (in.Action == "answer") != (in.QuestionID != uuid.Nil) {
		return out, ErrInvalidAgentTask
	}
	// Duplicate submissions must match the original binding and answer.
	err := tx.QueryRow(ctx, `SELECT v.id,v.session_id FROM agent_session_turns v JOIN agent_sessions s ON s.id=v.session_id
 LEFT JOIN agent_session_questions q ON q.answer_turn=v.id
 WHERE v.request_id=$1 AND v.actor=$2 AND s.task_id=$3 AND s.plan_id=$4 AND v.purpose=$5 AND v.instruction=$6
 AND (s.id=$7 OR s.parent_session_id=$7)
 AND q.id IS NOT DISTINCT FROM $8::uuid`, in.RequestID, actor, task, in.PlanID, in.Action, text, in.SessionID, nullableSession(in.QuestionID)).Scan(&out.TurnID, &out.SessionID)
	if err == nil {
		return out, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	var prev, profile, node, base string
	var original uuid.UUID
	err = tx.QueryRow(ctx, `SELECT v.id,v.result,n.node_id,n.profile,s.base_sha
 FROM agent_sessions s JOIN agent_tasks t ON t.id=s.task_id JOIN agent_task_plans p ON p.id=s.plan_id
 JOIN agent_session_nodes src ON src.node_id=s.node_id AND src.profile=s.profile
 JOIN agent_session_nodes n ON `+onlineAnalysis+` AND (n.node_id=src.node_id OR (n.pool_key<>'' AND n.pool_key=src.pool_key))
 JOIN agent_session_turns v ON v.session_id=s.id
 WHERE s.id=$1 AND s.task_id=$2 AND s.plan_id=$3 AND s.thread_id IS NOT NULL AND s.base_sha=t.source_base_sha
 AND `+eligibleAnalysis+` AND v.state='completed'
 AND v.id=(SELECT x.id FROM agent_session_turns x JOIN agent_sessions y ON y.id=x.session_id WHERE y.plan_id=p.id ORDER BY x.created_at DESC,x.id DESC LIMIT 1)
 AND (SELECT count(*) FROM agent_sessions y JOIN agent_session_turns x ON x.session_id=y.id WHERE y.plan_id=p.id)<8
 AND NOT EXISTS(SELECT FROM agent_session_questions WHERE plan_id=p.id AND state='open' AND expires_at>now() AND id<>$4)
 ORDER BY (n.node_id=src.node_id) DESC,n.node_id LIMIT 1`, in.SessionID, task, in.PlanID, in.QuestionID).Scan(&original, &prev, &node, &profile, &base)
	if err != nil {
		return out, sessionError(err)
	}
	if in.Action == "answer" {
		var question string
		err = tx.QueryRow(ctx, `SELECT question FROM agent_session_questions WHERE id=$1 AND plan_id=$2 AND source_turn=$3 AND state='open' AND expires_at>now() FOR UPDATE`, in.QuestionID, in.PlanID, original).Scan(&question)
		if err != nil {
			return out, sessionError(err)
		}
	}
	out.SessionID = in.SessionID
	var same bool
	if err = tx.QueryRow(ctx, `SELECT node_id=$2 FROM agent_sessions WHERE id=$1`, in.SessionID, node).Scan(&same); err != nil {
		return out, err
	}
	if !same {
		err = tx.QueryRow(ctx, `INSERT INTO agent_sessions(task_id,controller,node_id,profile,plan_id,base_sha,parent_session_id)
   VALUES($1,'codex',$2,$3,$4,$5,$6) RETURNING id`, task, node, profile, in.PlanID, base, in.SessionID).Scan(&out.SessionID)
		if err != nil {
			return out, err
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO agent_session_turns(session_id,request_id,actor,purpose,instruction,snapshot) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, out.SessionID, in.RequestID, actor, in.Action, text, prev).Scan(&out.TurnID)
	if err != nil {
		return out, sessionError(err)
	}
	if in.Action == "answer" {
		_, err = tx.Exec(ctx, `UPDATE agent_session_questions SET state='answered',answered_by=$2,answered_at=now(),answer_turn=$3 WHERE id=$1`, in.QuestionID, actor, out.TurnID)
	}
	return out, err
}

// Only the original provider thread receives the notice. The text itself
// stays in the authenticated console, never in a public Issue.
func recordAnalysisTx(ctx context.Context, tx pgx.Tx, task, turn uuid.UUID, state, purpose, result string) error {
	var envelope struct {
		Question string `json:"question"`
	}
	if state == "completed" && json.Unmarshal([]byte(result), &envelope) == nil && strings.TrimSpace(envelope.Question) != "" && len(envelope.Question) <= 1800 {
		_, err := tx.Exec(ctx, `UPDATE agent_session_questions SET state='expired' WHERE state='open' AND expires_at<=now() AND plan_id IN (SELECT id FROM agent_task_plans WHERE task_id=$1)`, task)
		if err != nil {
			return err
		}
		var q uuid.UUID
		err = tx.QueryRow(ctx, `INSERT INTO agent_session_questions(source_turn,plan_id,question)
   SELECT v.id,s.plan_id,$2 FROM agent_session_turns v JOIN agent_sessions s ON v.session_id=s.id
   WHERE v.id=$1 AND (SELECT count(*) FROM agent_session_turns x JOIN agent_sessions y ON y.id=x.session_id WHERE y.plan_id=s.plan_id)<8 RETURNING id`, turn, envelope.Question).Scan(&q)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return sessionNotice(ctx, tx, task, q, "question", fmt.Sprintf("A clarification is needed for the pending plan. Review it in Agent Work → Execution history. A mapped owner or admin can reply within 24h using `@openreview answer %s <answer>`. Keep sensitive information in the console. This does not approve the plan.", q))
	}
	var initiated bool
	if purpose == "analysis" {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_session_turns v JOIN agent_task_interactions i ON i.id=v.request_id WHERE v.id=$1 AND i.command='analyze')`, turn).Scan(&initiated); err != nil {
			return err
		}
	}
	if initiated || purpose == "answer" || purpose == "followup" {
		return sessionNotice(ctx, tx, task, turn, "result", "Read-only continuation status: **"+state+"**. Inspect the result in Agent Work. The plan has not been changed.")
	}
	return nil
}

func sessionNotice(ctx context.Context, tx pgx.Tx, task, id uuid.UUID, kind, body string) error {
	if os.Getenv("OPEN_REVIEW_AGENT_BOT_DISABLED") == "true" {
		return nil
	}
	var issue bool
	if err := tx.QueryRow(ctx, `SELECT origin_kind='issue' FROM agent_tasks WHERE id=$1`, task).Scan(&issue); err != nil {
		return err
	}
	if !issue {
		return nil
	}
	return queueAgentTaskAttemptProviderComment(ctx, tx, task, id, "session-"+kind, body)
}
