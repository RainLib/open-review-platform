package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"regexp"
	"strings"
)

type PersonalCommand struct {
	Action    string    `json:"action"`
	Task      uuid.UUID `json:"task"`
	Revision  int       `json:"revision"`
	Request   uuid.UUID `json:"request"`
	Handoff   uuid.UUID `json:"handoff"`
	Workspace string    `json:"workspace"`
	Branch    string    `json:"branch"`
	Head      string    `json:"head"`
	Offset    int       `json:"offset"`
}

var personalHash = regexp.MustCompile("^[a-f0-9]{64}$")
var personalHead = regexp.MustCompile("^[a-f0-9]{40}$")
var personalBranch = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_./-]{0,199}$")

const personalScope = ` FROM agent_tasks t ` + flowJoin + `
 LEFT JOIN LATERAL(SELECT id,requester,state,reconciliation,final_note FROM agent_handoff_requests
 WHERE task_id=t.id ORDER BY created_at DESC,id DESC LIMIT 1) h ON true
 LEFT JOIN LATERAL(SELECT action,branch,head_sha,mirror_checked_at,mirror_state,decision,decision_note,review_number,review_run FROM orca_personal_receipts
 WHERE handoff_id=h.id AND subject=$2 ORDER BY created_at DESC,id DESC LIMIT 1) b ON true
 WHERE t.tenant_id=$1 AND (t.requested_by=$2 OR h.requester=$2 OR flow->>'assignee'=$2 OR flow->>'handler'=$2 OR flow->>'escalated_to'=$2)
 AND EXISTS(SELECT FROM provider_installations i WHERE i.id=t.installation_id AND i.tenant_id=t.tenant_id AND i.active AND i.verification_state IN ('legacy','verified'))`

func (s *PostgresStore) PersonalOrca(ctx context.Context, actor, slug string, in PersonalCommand) (any, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tenant, role, err := authorizedTenantTx(ctx, tx, actor, slug)
	if err != nil {
		return nil, err
	}
	if role != "reviewer" && role != "admin" && role != "owner" {
		return nil, ErrForbidden
	}
	if in.Action == "list" {
		if in.Offset < 0 || in.Offset > 1000000 {
			return nil, ErrOperationsInput
		}
		var out json.RawMessage
		err = tx.QueryRow(ctx, `SELECT jsonb_build_object('subject',$2::text,'tenant',$1::uuid,'tasks',coalesce(jsonb_agg(row_to_json(x)),'[]'))
   FROM (SELECT t.id,t.revision,t.repository,t.api_base_url,t.provider,t.origin_kind,t.origin_number,t.state,
   (SELECT login FROM bot_connections WHERE id=t.installation_id AND tenant_id=t.tenant_id) bot_login,
   (SELECT d.run_id FROM agent_task_attempts a JOIN agent_orca_dispatches d ON d.attempt_id=a.id WHERE a.task_id=t.id ORDER BY d.recorded_at DESC LIMIT 1) orca_run,
   flow->>'action' pending,CASE WHEN h.requester=$2 THEN h.id END handoff,
   CASE WHEN h.requester=$2 THEN h.state END transfer,b.action receipt,b.branch,b.head_sha,b.decision,b.decision_note,b.review_number,b.review_run,
   CASE WHEN h.requester=$2 THEN h.final_note END final_note,b.mirror_checked_at,
   CASE WHEN b.action='report' THEN CASE WHEN b.mirror_state='matched' AND b.mirror_checked_at<now()-interval '10 minutes' THEN 'stale' ELSE b.mirror_state END END mirror,
   CASE WHEN $3::uuid IS NOT NULL AND h.requester=$2 AND h.state='ready' THEN h.reconciliation END reconciliation,
   CASE WHEN $3::uuid IS NOT NULL THEN t.source_base_sha END base_sha `+personalScope+`
   AND ($3::uuid IS NULL OR t.id=$3) AND ($3::uuid IS NOT NULL OR flow->>'action' IS NOT NULL
    OR (h.requester=$2 AND h.state IN ('requested','reconciling','ready')) OR t.state IN ('received','execution_queued','executing'))
   ORDER BY t.updated_at DESC,t.id LIMIT 50 OFFSET $4)x`, tenant, actor, optionalID(in.Task), in.Offset).Scan(&out)
		return out, err
	}
	if in.Task == uuid.Nil || in.Revision < 1 {
		return nil, ErrOperationsInput
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, "SELECT t.id"+personalScope+" AND t.id=$3 AND t.revision=$4 FOR UPDATE OF t", tenant, actor, in.Task, in.Revision).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "request":
		var current uuid.UUID
		err = tx.QueryRow(ctx, "SELECT id FROM agent_handoff_requests WHERE task_id=$1 AND requester=$2 AND state IN ('reconciling','ready') ORDER BY created_at DESC LIMIT 1", id, actor).Scan(&current)
		if err == nil {
			return map[string]any{"id": current, "replayed": true}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		var replay bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_handoff_requests WHERE id=$1 AND task_id=$2 AND requester=$3 AND revision=$4)`, in.Request, id, actor, in.Revision).Scan(&replay)
		if err != nil {
			return nil, err
		}
		if replay {
			return map[string]any{"id": in.Request, "replayed": true}, nil
		}
		_, err = employeeHandoffTx(ctx, tx, actor, id, domain.SessionAction{Action: "request_takeover", RequestID: in.Request, Revision: in.Revision})
		if err != nil {
			return nil, err
		}
		id = in.Request
	case "bind", "report":
		if in.Handoff == uuid.Nil || !personalHash.MatchString(in.Workspace) || !personalHead.MatchString(in.Head) || !personalBranch.MatchString(in.Branch) || strings.Contains(in.Branch, "..") || strings.HasPrefix(in.Branch, "agent/") {
			return nil, ErrOperationsInput
		}
		err = tx.QueryRow(ctx, `INSERT INTO orca_personal_receipts(handoff_id,subject,workspace_fingerprint,branch,head_sha,action)
   SELECT h.id,h.requester,$5,$6,$7,$8 FROM agent_tasks t JOIN agent_handoff_requests h ON h.task_id=t.id
   WHERE t.id=$1 AND t.tenant_id=$2 AND h.id=$3 AND h.requester=$4 AND h.state='ready' AND t.state='cancelled'
   AND t.execution_branch<>$6 AND coalesce(t.source_base_ref,'')<>$6 AND NOT EXISTS(SELECT FROM agent_task_attempts a WHERE a.task_id=t.id AND a.state='running')
   AND ($8='bind' OR EXISTS(SELECT FROM orca_personal_receipts r WHERE r.handoff_id=h.id AND r.subject=$4 AND r.action='bind' AND r.workspace_fingerprint=$5 AND r.branch=$6 AND r.head_sha<>$7))
   ON CONFLICT DO NOTHING RETURNING id`, in.Task, tenant, in.Handoff, actor, in.Workspace, in.Branch, in.Head, in.Action).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `SELECT r.id FROM orca_personal_receipts r JOIN agent_handoff_requests h ON h.id=r.handoff_id
    WHERE h.task_id=$1 AND h.id=$2 AND h.requester=$3 AND h.state='ready' AND r.action=$4 AND r.workspace_fingerprint=$5 AND r.branch=$6 AND r.head_sha=$7`, in.Task, in.Handoff, actor, in.Action, in.Workspace, in.Branch, in.Head).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrConflict
			}
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": id, "replayed": true}, nil
		}
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrOperationsInput
	}
	_, err = tx.Exec(ctx, `INSERT INTO orca_operations_events(tenant_id,task_id,object_id,kind,state,actor) VALUES($1,$2,$3,'personal',$4,$5)`, tenant, in.Task, id, in.Action, actor)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,jsonb_build_object('receipt',$5::uuid))`, tenant, actor, "personal."+in.Action, in.Task.String(), id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "action": in.Action}, tx.Commit(ctx)
}
