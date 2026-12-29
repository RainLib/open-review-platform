package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func repoEvent(ctx context.Context, tx pgx.Tx, tenant, task, session uuid.UUID, actor, event string) error {
	if event == "" {
		return nil
	}
	if _, e := tx.Exec(ctx, "INSERT INTO orca_operations_events(tenant_id,task_id,object_id,kind,state,actor) VALUES($1,$2,$3,'personal',$4,$5)", tenant, task, session, event, actor); e != nil {
		return e
	}
	_, e := tx.Exec(ctx, "INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,jsonb_build_object('session',$5::uuid))", tenant, actor, "personal."+event, task.String(), session)
	return e
}

func repoSessionError(e error) error {
	if errors.Is(e, pgx.ErrNoRows) {
		return ErrConflict
	}
	return e
}

// The caller holds the tenant-scoped task lock. A live Worker is reachable
// only through a freshly advertised Dispatch and a separate opt-in mode.
func repoPersonal(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in PersonalCommand) (any, error) {
	req := *in.Live
	opening := in.Action == "watch_open"
	metadataOnly := in.Action == "watch_stop" || in.Action == "watch_abort" || in.Action == "watch_review"
	if in.Request == uuid.Nil || !req.Repository || req.Side != "personal" && (req.Side != "cloud" || req.Worker || opening || metadataOnly) {
		return nil, ErrOperationsInput
	}
	var attempt, hand uuid.UUID
	var subject any
	if req.Worker {
		if in.Action == "watch_prepare" {
			return nil, ErrOperationsInput
		}
		var accepting bool
		var base, ref, execution string
		e := tx.QueryRow(ctx, `SELECT a.id,ch.accepting AND ch.heartbeat>now()-interval '15 seconds',t.source_base_sha,t.source_base_ref,t.execution_branch
  FROM agent_tasks t JOIN agent_task_attempts a ON a.task_id=t.id AND a.task_revision+1=t.revision
  JOIN orca_collaboration_hosts ch ON ch.attempt_id=a.id
  WHERE t.id=$1 AND (t.requested_by=$2 OR agent_task_routing(t)->>'assignee'=$2)
  AND t.state='executing' AND a.state='running' AND a.locked_until>now() AND NOT ch.aborted
  AND EXISTS(SELECT FROM provider_installations i WHERE i.id=t.installation_id AND i.active AND i.verification_state='verified')
  FOR UPDATE OF a,ch`, in.Task, actor).Scan(&attempt, &accepting, &base, &ref, &execution)
		if e != nil {
			return nil, repoSessionError(e)
		}
		if in.Attempt != attempt || opening && !accepting || !metadataOnly && (in.Head != base || in.Branch == ref || in.Branch == execution) {
			return nil, ErrConflict
		}
		subject = actor
	} else {
		hand = in.Handoff
		if hand == uuid.Nil {
			return nil, ErrOperationsInput
		}
		// Validate the original personal binding and the independent cloud branch.
		var local, branch, head, base, ref, execution string
		e := tx.QueryRow(ctx, `SELECT b.workspace_fingerprint,b.branch,coalesce(r.head_sha,b.head_sha),t.source_base_sha,t.source_base_ref,t.execution_branch
 FROM agent_tasks t JOIN agent_handoff_requests h ON h.task_id=t.id
 JOIN orca_personal_receipts b ON b.handoff_id=h.id AND b.action='bind' AND b.subject=h.requester
 LEFT JOIN LATERAL (SELECT head_sha,cloud_requested_at,decision FROM orca_personal_receipts
 WHERE handoff_id=h.id AND action='report' ORDER BY created_at DESC,id DESC LIMIT 1) r ON true
 WHERE t.id=$1 AND h.id=$2 AND h.requester=$3 AND t.state='cancelled' AND h.state='ready'
 AND (r.cloud_requested_at IS NULL OR r.decision='returned')
 AND NOT EXISTS(SELECT FROM agent_task_attempts WHERE task_id=t.id AND state='running')
 FOR UPDATE OF h`, in.Task, hand, actor).Scan(&local, &branch, &head, &base, &ref, &execution)
		if e != nil {
			return nil, repoSessionError(e)
		}
		if in.Action == "watch_prepare" || in.Action == "watch_stop" || in.Action == "watch_abort" {
			return closePersonalLive(ctx, tx, tenant, actor, in, local, branch, head)
		}
		if !metadataOnly && (req.Side == "personal" && (in.Workspace != local || in.Head != head || in.Branch != branch) || req.Side == "cloud" && (in.Workspace == local || in.Branch == branch || in.Head != base || in.Branch == ref || in.Branch == execution)) {
			return nil, ErrConflict
		}
	}
	if !metadataOnly && (!personalHash.MatchString(in.Workspace) || !personalBranch.MatchString(in.Branch) || strings.HasPrefix(in.Branch, "agent/") || strings.Contains(in.Branch, "..")) {
		return nil, ErrOperationsInput
	}
	peer := worktreesync.RepoPeer{Workspace: in.Workspace, Branch: in.Branch, Head: in.Head}
	var reply worktreesync.LiveReply
	var event string
	if opening {
		if !req.Scan || !worktreesync.ValidRepoFiles(req.Files) || req.Version != 0 || req.Resolve != "" || req.Remote != "" {
			return nil, ErrOperationsInput
		}
		peer.Files = req.Files
		state := worktreesync.RepoState{Personal: peer}
		tag, e := tx.Exec(ctx, `INSERT INTO orca_live_worktrees(id,handoff_id,attempt_id,subject,repository_mode,version,payload,file_count,selection_sha256)
 SELECT $1,$2,$3,$4,true,1,$5,$6,$7 WHERE NOT EXISTS(SELECT FROM orca_operations_events WHERE object_id=$1 AND kind='personal' AND state IN ('watch_stop','watch_abort'))
 ON CONFLICT DO NOTHING`, in.Request, optionalID(hand), optionalID(attempt), subject, state.Marshal(), len(req.Files), worktreesync.SelectionDigest(nil))
		if e != nil {
			return nil, e
		}
		if tag.RowsAffected() == 0 {
			var ok bool
			e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM orca_live_worktrees WHERE id=$1 AND handoff_id IS NOT DISTINCT FROM $2 AND attempt_id IS NOT DISTINCT FROM $3 AND subject IS NOT DISTINCT FROM $4 AND version=1 AND payload=$5)`, in.Request, optionalID(hand), optionalID(attempt), subject, state.Marshal()).Scan(&ok)
			if e != nil {
				return nil, e
			}
			if !ok {
				return nil, ErrConflict
			}
			return worktreesync.LiveReply{Version: 1}, nil
		}
		event = "repo_open"
		if req.Worker {
			event = "worker_join"
			if _, e = tx.Exec(ctx, "UPDATE orca_collaboration_hosts SET participated=true WHERE attempt_id=$1", attempt); e != nil {
				return nil, e
			}
		}
		reply.Version = 1
	} else {
		var raw []byte
		var converged bool
		var version int64
		e := tx.QueryRow(ctx, `SELECT version,converged,CASE WHEN $5 THEN payload END FROM orca_live_worktrees
  WHERE id=$1 AND repository_mode AND handoff_id IS NOT DISTINCT FROM $2 AND attempt_id IS NOT DISTINCT FROM $3 AND subject IS NOT DISTINCT FROM $4 FOR UPDATE`, in.Request, optionalID(hand), optionalID(attempt), subject, req.Scan || in.Action == "watch_review" || req.Worker && in.Action == "watch_stop").Scan(&version, &converged, &raw)
		if e != nil {
			return nil, repoSessionError(e)
		}
		if in.Action == "watch_review" {
			var state worktreesync.RepoState
			if req.Side != "personal" || !personalHash.MatchString(req.Resolve) || json.Unmarshal(raw, &state) != nil {
				return nil, ErrConflict
			}
			for name, key := range state.Conflicts {
				if key != req.Resolve || state.Winners[name] != "" {
					continue
				}
				describe := func(files []worktreesync.File) any {
					for _, f := range files {
						if f.Path == name {
							return map[string]any{"deleted": f.Delete, "text": string(f.Data)}
						}
					}
					return map[string]any{"at_base": true}
				}
				if e = repoEvent(ctx, tx, tenant, in.Task, in.Request, actor, "watch_review"); e != nil {
					return nil, e
				}
				return map[string]any{"path": name, "personal": describe(state.Personal.Files), "remote": describe(state.Cloud.Files), "digest": key}, tx.Commit(ctx)
			}
			return nil, ErrConflict
		}
		if metadataOnly {
			if req.Worker && in.Action == "watch_stop" {
				var state worktreesync.RepoState
				if !converged || req.Version != version || json.Unmarshal(raw, &state) != nil || state.Personal.Workspace != in.Workspace || worktreesync.RepoDigest(state.Personal.Files) != req.Confirm {
					return nil, ErrConflict
				}
				// If the Worker has already finished, pin the jointly observed final delta.
				if _, e = tx.Exec(ctx, "UPDATE orca_collaboration_hosts SET confirmed=$2 WHERE attempt_id=$1 AND NOT accepting", attempt, req.Confirm); e != nil {
					return nil, e
				}
			}
			if in.Action == "watch_abort" {
				if _, e = tx.Exec(ctx, "UPDATE orca_collaboration_hosts SET aborted=true,accepting=false WHERE attempt_id=$1", attempt); e != nil {
					return nil, e
				}
			}
			if _, e = tx.Exec(ctx, "DELETE FROM orca_live_worktrees WHERE id=$1", in.Request); e != nil {
				return nil, e
			}
			event = in.Action
		} else if req.Version != version {
			return worktreesync.LiveReply{Version: version, Refresh: true}, nil
		} else {
			reply.Version = version
			if req.Scan {
				reply, event, e = exchangeRepo(ctx, tx, in.Request, raw, version, peer, req)
				if e != nil {
					return nil, e
				}
			}
			if e := cloudCloseAck(ctx, tx, in, &reply); e != nil {
				return nil, e
			}
			col := "personal_at"
			if req.Side == "cloud" {
				col = "cloud_at"
			}
			if _, e = tx.Exec(ctx, "UPDATE orca_live_worktrees SET "+col+"=now() WHERE id=$1 AND ("+col+" IS NULL OR "+col+"<now()-interval '4 seconds')", in.Request); e != nil {
				return nil, e
			}
		}
	}
	if err := repoEvent(ctx, tx, tenant, in.Task, in.Request, actor, event); err != nil {
		return nil, err
	}
	return reply, tx.Commit(ctx)
}

func exchangeRepo(ctx context.Context, tx pgx.Tx, id uuid.UUID, raw []byte, version int64, who worktreesync.RepoPeer, req worktreesync.LiveRequest) (worktreesync.LiveReply, string, error) {
	var state worktreesync.RepoState
	var reply worktreesync.LiveReply
	if json.Unmarshal(raw, &state) != nil {
		return reply, "", ErrConflict
	}
	p := state.Peer(req.Side)
	event := ""
	if p == nil {
		return reply, "", ErrConflict
	}
	if p.Workspace == "" && req.Side == "cloud" {
		*p = who
		event = "watch_join"
	}
	if p.Workspace != who.Workspace || p.Branch != who.Branch || p.Head != who.Head {
		return reply, "", ErrConflict
	}
	old := len(state.Conflicts)
	reply, e := state.Exchange(id.String(), req)
	if e != nil {
		return reply, "", ErrConflict
	}
	next := state.Marshal()
	reply.Version = version
	if !bytes.Equal(next, raw) {
		reply.Version++
		if len(state.Conflicts) > old {
			event = "watch_conflict"
		} else if len(state.Conflicts) < old {
			event = "watch_resolved"
		}
		_, e = tx.Exec(ctx, "UPDATE orca_live_worktrees SET version=$2,payload=$3,conflicts=$4,converged=$5,file_count=$6 WHERE id=$1", id, reply.Version, next, len(state.Conflicts), state.Converged(), state.Count())
	}
	return reply, event, e
}

// WorkerExchange has no HTTP route. The native bridge authenticates using its
// control DB and must match the exact live attempt and approved installation.
func (s *PostgresStore) WorkerExchange(ctx context.Context, b worktreesync.DispatchBinding, id uuid.UUID, v int64, files []worktreesync.File) (worktreesync.WorkerStatus, error) {
	var out worktreesync.WorkerStatus
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var tenant, task uuid.UUID
	var scope string
	e = tx.QueryRow(ctx, `SELECT t.tenant_id,t.id,i.repository_scope
 FROM agent_task_attempts a JOIN agent_tasks t ON t.id=a.task_id AND a.task_revision+1=t.revision
 JOIN provider_installations i ON i.id=t.installation_id AND i.tenant_id=t.tenant_id AND i.active AND i.verification_state='verified'
 JOIN agent_orca_dispatches d ON d.attempt_id=a.id
 WHERE a.id=$1 AND t.installation_id=$2 AND d.run_id=$3 AND d.dispatch_id=$4 AND d.node_name=$5
 AND t.repository=$6 AND t.api_base_url=$7 AND i.api_base_url=$7 AND t.source_base_sha=$8 AND d.task_id=$9 AND t.origin_kind='issue'
 AND a.locked_until>now() AND a.state='running' AND t.state='executing'
 FOR UPDATE OF t,a`, b.Attempt, b.Installation, b.Run, b.Dispatch, b.Node, b.Repository, b.API, b.Base, b.NativeTask).Scan(&tenant, &task, &scope)
	if e != nil {
		return out, repoSessionError(e)
	}
	if !repositoryScopeAllows(scope, b.Repository) {
		return out, ErrForbidden
	}
	var aborted bool
	e = tx.QueryRow(ctx, `INSERT INTO orca_collaboration_hosts AS h(attempt_id,accepting) VALUES($1,$2)
 ON CONFLICT(attempt_id) DO UPDATE SET heartbeat=now(), accepting=h.accepting AND excluded.accepting
 RETURNING participated,aborted,confirmed`, b.Attempt, !b.Finished).Scan(&out.Participated, &aborted, &out.Confirmed)
	if e != nil {
		return out, e
	}
	if aborted {
		return out, worktreesync.ErrAborted
	}
	var raw []byte
	var actor string
	e = tx.QueryRow(ctx, `SELECT id,version,subject,CASE WHEN $2 THEN payload END FROM orca_live_worktrees WHERE attempt_id=$1 FOR UPDATE`, b.Attempt, id != uuid.Nil).Scan(&out.Session, &out.Version, &actor, &raw)
	if errors.Is(e, pgx.ErrNoRows) {
		if id != uuid.Nil {
			return out, ErrConflict
		}
		return out, tx.Commit(ctx)
	}
	if e != nil {
		return out, e
	}
	var allowed bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM memberships m JOIN agent_tasks t ON m.tenant_id=t.tenant_id
 WHERE t.id=$1 AND m.subject=$2 AND m.active AND m.role IN ('reviewer','owner','admin') AND (t.requested_by=m.subject OR agent_task_routing(t)->>'assignee'=m.subject))`, task, actor).Scan(&allowed)
	if e != nil {
		return out, e
	}
	if !allowed {
		return out, ErrForbidden
	}
	if id != uuid.Nil {
		if id != out.Session {
			return out, ErrConflict
		}
		if v != out.Version {
			out.Refresh = true
			return out, tx.Commit(ctx)
		}
		peer := worktreesync.RepoPeer{Workspace: b.Dispatch, Branch: b.Run, Head: b.Head}
		var event string
		out.LiveReply, event, e = exchangeRepo(ctx, tx, id, raw, v, peer, worktreesync.LiveRequest{Side: "cloud", Scan: true, Repository: true, Worker: true, Files: files})
		if e != nil {
			return out, e
		}
		out.Version = out.LiveReply.Version
		if e = repoEvent(ctx, tx, tenant, task, id, "orca-worker", event); e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, "UPDATE orca_live_worktrees SET cloud_at=now() WHERE id=$1", id); e != nil {
			return out, e
		}
	}
	return out, tx.Commit(ctx)
}
