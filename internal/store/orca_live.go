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

// PersonalOrca already holds the tenant-scoped task row and checked its revision.
// Both terminals use the handoff owner's identity. Never lend an executing
// agent, another assignee or an administrator the developer's editing session.
func liveWorktree(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in PersonalCommand) (any, error) {
	if in.Handoff == uuid.Nil || in.Request == uuid.Nil {
		return nil, ErrOperationsInput
	}
	var personal, branch, head, base, baseRef, execution string
	err := tx.QueryRow(ctx, `SELECT b.workspace_fingerprint,b.branch,coalesce(r.head_sha,b.head_sha),coalesce(t.source_base_sha,''),coalesce(t.source_base_ref,''),t.execution_branch
 FROM agent_tasks t JOIN agent_handoff_requests h ON h.task_id=t.id
 JOIN orca_personal_receipts b ON b.handoff_id=h.id AND b.action='bind' AND b.subject=h.requester
 LEFT JOIN LATERAL (SELECT head_sha,cloud_requested_at,decision FROM orca_personal_receipts
 WHERE handoff_id=h.id AND action='report' ORDER BY created_at DESC,id DESC LIMIT 1) r ON true
 WHERE t.id=$1 AND h.id=$2 AND h.requester=$3 AND t.state='cancelled' AND h.state='ready'
 AND (r.cloud_requested_at IS NULL OR r.decision='returned')
 AND NOT EXISTS(SELECT FROM agent_task_attempts WHERE task_id=t.id AND state='running')
 FOR UPDATE OF h`, in.Task, in.Handoff, actor).Scan(&personal, &branch, &head, &base, &baseRef, &execution)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, err
	}
	reply := worktreesync.LiveReply{}
	var event string
	switch in.Action {
	case "watch_prepare", "watch_stop", "watch_abort":
		return closePersonalLive(ctx, tx, tenant, actor, in, personal, branch, head)
	case "watch_open", "watch":
		if in.Live == nil || !personalHead.MatchString(base) || !personalHash.MatchString(in.Workspace) {
			return nil, ErrOperationsInput
		}
		req := *in.Live
		switch req.Side {
		case "personal":
			if in.Workspace != personal || in.Branch != branch || in.Head != head {
				return nil, ErrConflict
			}
		case "cloud":
			if in.Workspace == personal || in.Branch == branch || strings.Contains(in.Branch, "..") || in.Head != base || !personalBranch.MatchString(in.Branch) || strings.HasPrefix(in.Branch, "agent/") || in.Branch == baseRef || in.Branch == execution {
				return nil, ErrConflict
			}
		default:
			return nil, ErrOperationsInput
		}
		if in.Action == "watch_open" {
			if req.Side != "personal" || req.Version != 0 || !worktreesync.ValidLiveFiles(req.Files) {
				return nil, ErrOperationsInput
			}
			state := worktreesync.LiveState{Files: req.Files, Personal: worktreesync.LivePeer{Workspace: personal, Branch: branch, Head: head, Known: worktreesync.Hashes(req.Files)}}
			paths := make([]string, len(req.Files))
			for i, f := range req.Files {
				paths[i] = f.Path
			}
			raw, _ := json.Marshal(state)
			tag, e := tx.Exec(ctx, `INSERT INTO orca_live_worktrees(id,handoff_id,version,payload,file_count,selection_sha256)
 SELECT $1,$2,1,$3,$4,$5 WHERE NOT EXISTS(SELECT FROM orca_operations_events WHERE object_id=$1 AND kind='personal' AND state IN ('watch_stop','watch_abort'))
 ON CONFLICT DO NOTHING`, in.Request, in.Handoff, raw, len(state.Files), worktreesync.SelectionDigest(paths))
			if e != nil {
				return nil, e
			}
			if tag.RowsAffected() != 1 {
				// The first response can be lost after commit. Only replay
				// the same opening snapshot, never a closed or newer epoch.
				var same bool
				if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orca_live_worktrees WHERE id=$1 AND handoff_id=$2 AND NOT repository_mode AND version=1 AND payload=$3)", in.Request, in.Handoff, raw).Scan(&same); e != nil {
					return nil, e
				}
				if !same {
					return nil, ErrConflict
				}
				return worktreesync.LiveReply{Version: 1}, nil
			}
			reply.Version = 1
			event = "watch_open"
		} else {
			var raw []byte
			var version int64
			err = tx.QueryRow(ctx, `SELECT version,CASE WHEN $3 THEN payload END FROM orca_live_worktrees WHERE id=$1 AND handoff_id=$2 AND NOT repository_mode FOR UPDATE`, in.Request, in.Handoff, len(req.Files) > 0).Scan(&version, &raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrConflict
			}
			if err != nil {
				return nil, err
			}
			reply.Version = version
			if req.Version != version {
				reply.Refresh = true
				return reply, nil
			}
			if len(req.Files) > 0 {
				var state worktreesync.LiveState
				if json.Unmarshal(raw, &state) != nil {
					return nil, ErrConflict
				}
				peer := state.Peer(req.Side)
				if peer.Workspace == "" && req.Side == "cloud" {
					if len(req.Base) != len(state.Files) {
						return nil, ErrOperationsInput
					}
					for _, h := range req.Base {
						if h != "-" && !personalHash.MatchString(h) {
							return nil, ErrOperationsInput
						}
					}
					*peer = worktreesync.LivePeer{Workspace: in.Workspace, Head: base, Branch: in.Branch, Known: req.Base}
					event = "watch_join"
				}
				if peer.Workspace != in.Workspace || peer.Branch != in.Branch || peer.Head != in.Head {
					return nil, ErrConflict
				}
				old := state.ConflictCount()
				reply, err = state.Exchange(in.Request.String(), req)
				if err != nil {
					return nil, ErrConflict
				}
				data, _ := json.Marshal(state)
				reply.Version = version
				if !bytes.Equal(data, raw) {
					reply.Version++
					if state.ConflictCount() > old {
						event = "watch_conflict"
					} else if state.ConflictCount() < old {
						event = "watch_resolved"
					}
					_, err = tx.Exec(ctx, `UPDATE orca_live_worktrees SET version=$2,payload=$3,conflicts=$4,converged=$5 WHERE id=$1`, in.Request, reply.Version, data, state.ConflictCount(), state.Converged())
					if err != nil {
						return nil, err
					}
				}
			}
			if e := cloudCloseAck(ctx, tx, in, &reply); e != nil {
				return nil, e
			}
			col := "personal_at"
			if req.Side == "cloud" {
				col = "cloud_at"
			}
			_, err = tx.Exec(ctx, "UPDATE orca_live_worktrees SET "+col+"=now() WHERE id=$1 AND ("+col+" IS NULL OR "+col+" < now()-interval '4 seconds')", in.Request)
			if err != nil {
				return nil, err
			}
		}
	default:
		return nil, ErrOperationsInput
	}
	if event != "" {
		_, err = tx.Exec(ctx, `INSERT INTO orca_operations_events(tenant_id,task_id,object_id,kind,state,actor) VALUES($1,$2,$3,'personal',$4,$5)`, tenant, in.Task, in.Request, event, actor)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_events(tenant_id,actor_subject,action,target,metadata) VALUES($1,$2,$3,$4,jsonb_build_object('session',$5::uuid))`, tenant, actor, "personal."+event, in.Task.String(), in.Request)
		if err != nil {
			return nil, err
		}
	}
	return reply, tx.Commit(ctx)
}
