package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
)

var errOffline = errors.New("personal API temporarily unavailable")

func watchPause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func watchPersonal(ctx context.Context, p personalProfile, t personalTask, tree worktreesync.WatchTree, fingerprint string, args []string) (json.RawMessage, error) {
	f := flag.NewFlagSet("watch", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	supervised := f.Bool("supervised", false, "stop on parent pipe close")
	reconcile := f.String("reconcile-head", "", "confirm the current descendant of the reported commit")
	side := f.String("side", "personal", "personal or cloud")
	repository := f.Bool("repo", false, "discover repository changes relative to the frozen base")
	worker := f.Bool("worker", false, "join the approved running Orca Worker")
	remote := f.String("resolve-remote", "", "confirmed conflict digest to accept the other copy")
	paths := f.String("files", "", "exact comma-separated source paths")
	interval := f.Duration("interval", 750*time.Millisecond, "poll interval")
	resolve := f.String("resolve-local", "", "confirmed conflict digest for this endpoint")
	session := f.String("session", "", "existing session UUID")
	if f.Parse(args) != nil || f.NArg() != 0 || (*side != "personal" && *side != "cloud") || *interval < 250*time.Millisecond || *interval > 10*time.Second {
		return nil, errors.New("watch TASK --side personal|cloud (--files a.go,b.go | --repo [--worker]) [--session UUID] [--interval 750ms] [--resolve-local DIGEST]")
	}
	if *supervised {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx = child
		go func() { io.Copy(io.Discard, os.Stdin); cancel() }()
	}
	if *repository == (*paths != "") || *worker && (!*repository || *side != "personal") || *remote != "" && (!*repository || *resolve != "") {
		return nil, errors.New("choose --files or --repo, use --worker only with --repo on the personal side")
	}
	if t.LiveSession != uuid.Nil && (t.LiveRepository != *repository || t.LiveWorker != *worker) {
		return nil, errors.New("live session mode changed")
	}
	if *worker {
		if t.WorkerAttempt == uuid.Nil || !t.WorkerAvailable && !t.LiveWorker || tree.Head != t.Base || tree.Branch == t.BaseRef || strings.HasPrefix(tree.Branch, "agent/") {
			return nil, errors.New("worker collaboration requires a live Orca dispatch and a dedicated branch at the frozen base")
		}
	} else if t.Handoff == uuid.Nil || t.Transfer != "ready" {
		return nil, errors.New("wait for handoff confirmation")
	}
	repo := worktreesync.RepoTree{WatchTree: tree, Base: t.Base}
	scan := tree.Scan
	check := tree.Check
	if *repository {
		scan = func() ([]worktreesync.File, error) { return repo.Scan(ctx) }
		check = repo.Check
	} else {
		tree.Paths = strings.Split(*paths, ",")
		slices.Sort(tree.Paths)
		if !worktreesync.ValidSelection(tree.Paths) || tree.Check(ctx) != nil {
			return nil, errors.New("watch requires allowed paths and an unchanged repository, branch and HEAD")
		}
		if t.LiveSession != uuid.Nil && worktreesync.SelectionDigest(tree.Paths) != t.LiveSelection {
			return nil, errors.New("selected files differ from the open session")
		}
		scan = tree.Scan
		check = tree.Check
	}
	anchor := tree.Head
	if *reconcile != "" {
		if *side != "personal" || *worker || *session == "" || *reconcile != tree.Head || !validPersonalAdvance(ctx, t, tree) {
			return nil, errors.New("cannot reconcile this checkout")
		}
		anchor = t.Head
	}
	if !*worker && *side == "personal" && (tree.Branch != t.Branch || anchor != t.Head) {
		return nil, errors.New("use the bound branch at its last bound or reported commit")
	}
	dir, err := os.Open(tree.Dir)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, errors.New("cannot lock worktree for watching; check for another watcher")
	}
	id := t.LiveSession
	action := "watch"
	if *session != "" && *session != id.String() {
		return nil, errors.New("live session changed")
	}
	if id == uuid.Nil {
		if *side != "personal" || *resolve != "" || *remote != "" || *session != "" {
			return nil, errors.New("start the session in the bound personal worktree first")
		}
		action = "watch_open"
		id = uuid.New()
	}
	if *side == "cloud" && (*session == "" || tree.Head != t.Base || tree.Branch == t.Branch || tree.Branch == t.BaseRef || strings.HasPrefix(tree.Branch, "agent/")) {
		return nil, errors.New("cloud watch requires --session and a dedicated personal branch at the original base")
	}
	req := worktreesync.LiveRequest{Repository: *repository, Worker: *worker, Remote: *remote, Side: *side, Version: t.LiveVersion, Resolve: *resolve}
	if *side == "cloud" && !*repository {
		hashes, e := tree.BaseHashes(ctx)
		if e != nil {
			return nil, e
		}
		req.Base = hashes
	}
	cmd := map[string]any{"attempt": t.WorkerAttempt, "task": t.ID, "revision": t.Revision, "handoff": t.Handoff, "request": id, "workspace": fingerprint, "branch": tree.Branch, "head": anchor, "live": &req}
	var last []string
	delay := *interval
	full := true
	// Idle ticks only fingerprint the selected files. Avoid spawning Git for
	// every poll, but always revalidate before transmitting or applying data.
	nextCheck := time.Now().Add(4 * time.Second)
	for ctx.Err() == nil {
		if !*repository && time.Now().After(nextCheck) {
			if check(ctx) != nil {
				return nil, errors.New("watch stopped: repository, HEAD, selected paths or branch changed")
			}
			nextCheck = time.Now().Add(4 * time.Second)
		}
		local, e := scan()
		if e != nil {
			return nil, e
		}
		hashes := worktreesync.Hashes(local)
		if *repository {
			hashes = []string{worktreesync.RepoDigest(local)}
		}
		changed := !slices.Equal(last, hashes)
		req.Files = nil
		req.Scan = false
		if changed || full {
			if !watchPause(ctx, 120*time.Millisecond) {
				break
			}
			reread, err := scan()
			if err != nil {
				return nil, err
			}
			if worktreesync.RepoDigest(local) != worktreesync.RepoDigest(reread) {
				continue
			}
			if check(ctx) != nil {
				return nil, worktreesync.ErrSnapshot
			}
			nextCheck = time.Now().Add(4 * time.Second)
			req.Files = local
			req.Scan = *repository
		}
		if req.Challenge != "" {
			if *side != "cloud" || check(ctx) != nil {
				return nil, worktreesync.ErrSnapshot
			}
			req.Confirm = worktreesync.RepoDigest(local)
		}
		cmd["action"] = action
		raw, e := p.call(ctx, cmd)
		if ctx.Err() != nil {
			break
		}
		if errors.Is(e, errOffline) {
			if *supervised {
				fmt.Fprintln(os.Stdout, `{"offline":true}`)
			} else {
				fmt.Fprintln(os.Stderr, "sync paused; retrying in", delay)
			}
			if !watchPause(ctx, delay) {
				break
			}
			delay = min(10*time.Second, delay*2)
			full = true
			continue
		}
		if e != nil {
			return nil, e
		}
		delay = *interval
		var reply worktreesync.LiveReply
		if json.Unmarshal(raw, &reply) != nil || reply.Version < 1 || reply.Version < req.Version {
			return nil, errors.New("invalid sync response")
		}
		req.Version = reply.Version
		req.Challenge, req.Confirm = reply.Challenge, ""
		if reply.Challenge != "" {
			full = true
			continue
		}
		if reply.Refresh {
			full = true
			continue
		}
		if *supervised {
			if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"session": id, "version": reply.Version, "scan": req.Scan, "conflicts": reply.Conflicts}); err != nil {
				return nil, err
			}
		} else if req.Files != nil || req.Scan {
			fmt.Fprintf(os.Stderr, "watch %s %s version %d, incoming %d, conflicts %d\n", id, *side, reply.Version, len(reply.Apply)+len(reply.Restore), len(reply.Conflicts))
			for name, key := range reply.Conflicts {
				if *repository {
					fmt.Fprintf(os.Stderr, "inspect both saved copies with personal watch-review %s --conflict %s, accept the other copy with --resolve-remote %s\n", t.ID, key, key)
				}
				fmt.Fprintf(os.Stderr, "conflict %s, keep this file with --resolve-local %s\n", name, key)
			}
		}
		action = "watch"
		req.Resolve = ""
		req.Remote = ""
		last = hashes
		full = false
		if len(reply.Apply)+len(reply.Restore) > 0 {
			if req.Files == nil && !req.Scan {
				return nil, errors.New("unsolicited sync update")
			}
			if *repository {
				e = repo.Apply(ctx, local, reply)
			} else {
				e = tree.Apply(ctx, local, reply.Apply)
			}
			if e != nil && !errors.Is(e, worktreesync.ErrEdited) {
				return nil, e
			}
			full = true
			continue
		}
		if !watchPause(ctx, *interval) {
			break
		}
	}
	return json.Marshal(map[string]any{"paused": id, "version": req.Version})
}

// A commit on the same branch may advance the personal checkout. The server
// still pins the last reported commit until an explicit report after close.
func validPersonalAdvance(ctx context.Context, t personalTask, tree worktreesync.WatchTree) bool {
	if tree.Branch != t.Branch || t.LiveWorker || t.LiveSession == uuid.Nil || len(t.Head) != 40 {
		return false
	}
	if tree.Head == t.Head {
		return true
	}
	base, e := gitValue(ctx, "merge-base", t.Head, tree.Head)
	return e == nil && base == t.Head
}

func stopPersonal(ctx context.Context, p personalProfile, t personalTask, tree worktreesync.WatchTree, fingerprint string) (json.RawMessage, error) {
	if !validPersonalAdvance(ctx, t, tree) {
		return nil, errors.New("return to the bound branch and reconcile HEAD")
	}
	req := worktreesync.LiveRequest{Side: "personal", Repository: t.LiveRepository, Version: t.LiveVersion}
	cmd := map[string]any{"action": "watch_prepare", "task": t.ID, "request": t.LiveSession, "revision": t.Revision, "handoff": t.Handoff, "workspace": fingerprint, "branch": tree.Branch, "head": t.Head, "live": &req}
	raw, e := p.call(ctx, cmd)
	if e != nil {
		return nil, e
	}
	var response worktreesync.LiveReply
	if json.Unmarshal(raw, &response) != nil || response.Challenge == "" || response.Version != t.LiveVersion {
		return nil, errors.New("missing close confirmation")
	}
	req.Challenge = response.Challenge
	tree.Paths = response.Paths
	if !t.LiveRepository && (!worktreesync.ValidSelection(tree.Paths) || worktreesync.SelectionDigest(tree.Paths) != t.LiveSelection) {
		return nil, errors.New("selection changed")
	}
	scan := func() ([]worktreesync.File, error) {
		if t.LiveRepository {
			return (worktreesync.RepoTree{WatchTree: tree, Base: t.Base}).Scan(ctx)
		}
		if e := tree.Check(ctx); e != nil {
			return nil, e
		}
		return tree.Scan()
	}
	cmd["action"] = "watch_stop"
	deadline := time.Now().Add(24 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		files, err := scan()
		if err != nil {
			return nil, err
		}
		req.Confirm = worktreesync.RepoDigest(files)
		raw, e = p.call(ctx, cmd)
		if e != nil {
			return nil, e
		}
		var reply worktreesync.LiveReply
		if json.Unmarshal(raw, &reply) != nil || reply.Version != req.Version {
			return nil, errors.New("close unconfirmed")
		}
		if !reply.Waiting {
			return raw, nil
		}
		if !watchPause(ctx, 300*time.Millisecond) {
			break
		}
	}
	return nil, errors.New("cloud confirmation timed out; session preserved")
}
