package orcafleet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
)

const collaborationMarker = "collaboration-required.json"

// Run only after status has correlated the exact native dispatch with the
// retained claim. The bridge, never the Worker process, holds DB credentials.
func (c *Client) collaborate(ctx context.Context, q *Queue, mount, dir string, t Ticket, s Status) (bool, string, error) {
	if !exists(dir, collaborationMarker) {
		if c.Collaboration == nil || t.Origin != "issue" {
			return false, "", nil
		}
		if err := publish(dir, collaborationMarker, s.Dispatch); err != nil {
			return true, "", err
		}
	}
	if c.Collaboration == nil || c.Vault != nil || !q.assigned(t) || mount != q.route.WorktreeRoot || s.HostScope != "local" {
		return true, "", errors.New("collaboration requires its original local bridge and writable worktree root")
	}
	var marker string
	if readJSON(filepath.Join(dir, collaborationMarker), 512, &marker) != nil || marker != s.Dispatch {
		return true, "", errors.New("wrong collaboration dispatch")
	}
	done := s.DispatchState == "completed"
	if !done && s.DispatchState != "dispatched" && s.DispatchState != "running" {
		return true, "", nil
	}
	b := worktreesync.DispatchBinding{Installation: uuid.MustParse(q.route.Installation), Attempt: uuid.MustParse(t.AttemptID), Run: s.Run, Dispatch: s.Dispatch, NativeTask: s.Task, Repository: t.Name, API: t.APIBase, Base: t.BaseSHA, Head: t.StartSHA(), Finished: done}
	if q.node != nil {
		b.Node = q.node.Name
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pulse, err := c.Collaboration.WorkerExchange(ctx, b, uuid.Nil, 0, nil)
	if errors.Is(err, worktreesync.ErrAborted) {
		if exists(dir, "worker-failed.json") {
			return true, "", nil
		}
		// AwaitPatch withdraws the live ticket. The normal revocation path
		// then stops just this Worker, using the one-shot stop receipt.
		return true, "", publish(dir, "worker-failed.json", s.Dispatch)
	}
	if err != nil {
		// The adapter's first dispatch heartbeat may still be in transit. Fail
		// closed for this ticket without stopping unrelated work on the node.
		log.Printf("waiting for collaboration authorization for %s", t.AttemptID)
		return true, "", nil
	}
	if pulse.Session == uuid.Nil && (!pulse.Participated || !done) {
		return false, "", nil
	}
	root := filepath.Join(mount, worktreeName(t))
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root {
		return true, "", errors.New("collaboration worktree unavailable")
	}
	tree := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, API: b.API, Repository: b.Repository, Head: b.Head}, Base: b.Base}
	files, err := tree.Scan(ctx)
	if err != nil {
		return true, "", fmt.Errorf("unsafe or changed collaboration worktree: %w", err)
	}
	if pulse.Session == uuid.Nil {
		digest := worktreesync.RepoDigest(files)
		if pulse.Confirmed != "" && pulse.Confirmed != digest {
			return true, "", errors.New("worker changed after final confirmation")
		}
		return false, digest, nil
	}
	// Debounce non-atomic saves before transmitting a deletion or partial file.
	select {
	case <-ctx.Done():
		return true, "", nil
	case <-time.After(120 * time.Millisecond):
	}
	check, err := tree.Scan(ctx)
	if err != nil || worktreesync.RepoDigest(files) != worktreesync.RepoDigest(check) {
		return true, "", nil
	}
	if !q.enabled() || !q.assigned(t) || requireActiveTicket(dir, t, time.Now()) != nil {
		return true, "", nil
	}
	reply, err := c.Collaboration.WorkerExchange(ctx, b, pulse.Session, pulse.Version, files)
	if err != nil || reply.Refresh {
		return true, "", nil
	}
	// Never change a finished worker's checkout. Wait for the developer to
	// acknowledge its final contents or explicitly abort the candidate.
	if !done && (len(reply.Apply) > 0 || len(reply.Restore) > 0) {
		if !q.enabled() || !q.assigned(t) || requireActiveTicket(dir, t, time.Now()) != nil {
			return true, "", nil
		}
		if err = tree.Apply(ctx, files, reply.LiveReply); err != nil && !errors.Is(err, worktreesync.ErrEdited) {
			return true, "", err
		}
	}
	return true, "", nil
}

func verifyCollaboration(ctx context.Context, mount string, t Ticket, data []byte, expected string) error {
	if expected == "" {
		return nil
	}
	root := filepath.Join(mount, worktreeName(t))
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() {
		return worktreesync.ErrSnapshot
	}
	tree := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, Head: t.StartSHA(), Repository: t.Name, API: t.APIBase}, Base: t.BaseSHA}
	return tree.VerifyPatch(ctx, data, expected)
}
