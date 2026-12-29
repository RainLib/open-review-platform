package store

import (
	"context"
	"encoding/json"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The caller has locked the task and checked the current handoff owner. Prepare
// never closes anything. A new nonce supersedes prior checks even at the same
// version, and the ack is accepted only from the originally joined checkout.
func closePersonalLive(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, actor string, in PersonalCommand, workspace, branch, head string) (any, error) {
	r := in.Live
	if r == nil || r.Worker || r.Side != "personal" || r.Version < 1 || in.Request == uuid.Nil {
		return nil, ErrConflict
	}
	var raw []byte
	var ready bool
	var nonce, ack, expected string
	err := tx.QueryRow(ctx, `SELECT CASE WHEN $5 THEN payload END,converged AND conflicts=0 AND cloud_at IS NOT NULL,
 coalesce(CASE WHEN close_deadline>clock_timestamp() AND close_version=version THEN close_nonce::text END,''),coalesce(close_ack,''),coalesce(close_digest,'')
 FROM orca_live_worktrees WHERE id=$1 AND handoff_id=$2 AND repository_mode=$3 AND version=$4 FOR UPDATE`, in.Request, in.Handoff, r.Repository, r.Version, in.Action == "watch_prepare").Scan(&raw, &ready, &nonce, &ack, &expected)
	if err != nil {
		return nil, repoSessionError(err)
	}
	reply := worktreesync.LiveReply{Version: r.Version}
	if in.Action == "watch_abort" {
		if !r.Discard {
			return nil, ErrConflict
		}
	} else {
		if !ready || in.Workspace != workspace || in.Branch != branch || in.Head != head {
			return nil, ErrConflict
		}
		if in.Action == "watch_prepare" {
			var cloud string
			var files []worktreesync.File
			if r.Repository {
				var state worktreesync.RepoState
				if json.Unmarshal(raw, &state) != nil || !state.Converged() || state.Personal.Workspace != workspace {
					return nil, ErrConflict
				}
				cloud, files = state.Cloud.Workspace, state.Personal.Files
			} else {
				var state worktreesync.LiveState
				if json.Unmarshal(raw, &state) != nil || !state.Converged() || state.Personal.Workspace != workspace {
					return nil, ErrConflict
				}
				cloud, files = state.Cloud.Workspace, state.Files
				for _, f := range files {
					reply.Paths = append(reply.Paths, f.Path)
				}
			}
			if cloud == "" {
				return nil, ErrConflict
			}
			reply.Challenge = uuid.NewString()
			_, err = tx.Exec(ctx, `UPDATE orca_live_worktrees SET close_nonce=$2,close_version=version,close_deadline=clock_timestamp()+interval '30 seconds',close_cloud=$3,close_digest=$4,close_ack=NULL WHERE id=$1`, in.Request, reply.Challenge, cloud, worktreesync.RepoDigest(files))
			if err != nil {
				return nil, err
			}
			return reply, tx.Commit(ctx)
		}
		if in.Action != "watch_stop" || nonce == "" || r.Challenge != nonce || expected == "" || r.Confirm != expected {
			return nil, ErrConflict
		}
		if ack == "" {
			reply.Waiting = true
			return reply, nil
		}
		if ack != expected {
			return nil, ErrConflict
		}
	}
	if _, err = tx.Exec(ctx, "DELETE FROM orca_live_worktrees WHERE id=$1 AND handoff_id=$2", in.Request, in.Handoff); err != nil {
		return nil, err
	}
	if err = repoEvent(ctx, tx, tenant, in.Task, in.Request, actor, in.Action); err != nil {
		return nil, err
	}
	return reply, tx.Commit(ctx)
}

// A heartbeat sent before the close request is not evidence of a final scan.
func cloudCloseAck(ctx context.Context, tx pgx.Tx, in PersonalCommand, reply *worktreesync.LiveReply) error {
	r := in.Live
	if r.Side != "cloud" || r.Worker || reply.Refresh || r.Version != reply.Version {
		return nil
	}
	var challenge string
	err := tx.QueryRow(ctx, `SELECT coalesce(CASE WHEN close_version=version AND close_cloud=$2 AND close_deadline>clock_timestamp() THEN close_nonce::text END,'') FROM orca_live_worktrees WHERE id=$1`, in.Request, in.Workspace).Scan(&challenge)
	if err != nil || challenge == "" {
		return err
	}
	if r.Challenge != challenge {
		reply.Challenge = challenge
		return nil
	}
	if !personalHash.MatchString(r.Confirm) {
		return ErrConflict
	}
	_, err = tx.Exec(ctx, `UPDATE orca_live_worktrees SET close_ack=$2 WHERE id=$1 AND close_nonce::text=$3`, in.Request, r.Confirm, challenge)
	return err
}
