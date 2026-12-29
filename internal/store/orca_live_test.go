package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
)

func TestPersonalWatch(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	get := func() domain.AgentTaskDetail { d, e := s.GetAgentTask(ctx, "owner", slug, task.ID); must(e); return d }
	session := func(actor, action string, h uuid.UUID) uuid.UUID {
		id := uuid.New()
		_, e := s.ManageAgentSession(ctx, actor, slug, task.ID, domain.SessionAction{Action: action, Revision: get().Task.Revision, RequestID: id, HandoffID: h, Text: "Worker stopped, verified branch."})
		must(e)
		return id
	}
	hand := session("reviewer", "request_takeover", uuid.Nil)
	session("owner", "approve_takeover", hand)
	session("owner", "confirm_takeover", hand)
	b := PersonalCommand{Task: task.ID, Revision: get().Task.Revision, Handoff: hand, Workspace: strings.Repeat("a", 64), Head: task.SourceBaseSHA, Branch: "dev/local", Action: "bind"}
	send := func(cmd PersonalCommand, want error) worktreesync.LiveReply {
		t.Helper()
		value, e := s.PersonalOrca(ctx, "reviewer", slug, cmd)
		if !errors.Is(e, want) {
			t.Fatalf("%s got %v want %v", cmd.Action, e, want)
		}
		reply, _ := value.(worktreesync.LiveReply)
		return reply
	}
	send(b, nil)
	open := b
	open.Request = uuid.New()
	open.Action = "watch_open"
	open.Live = &worktreesync.LiveRequest{Side: "personal", Files: []worktreesync.File{{Path: "demo.go", Data: []byte("package demo")}}}
	if _, e := s.PersonalOrca(ctx, "owner", slug, open); e == nil {
		t.Fatal("another member opened session")
	}
	send(open, nil)
	if send(open, nil).Version != 1 {
		t.Fatal("open retry")
	}
	b.Action = "report"
	send(b, ErrConflict)
	cloud := open
	cloud.Action = "watch"
	cloud.Workspace = strings.Repeat("b", 64)
	cloud.Branch = "dev/cloud"
	cloud.Live = &worktreesync.LiveRequest{Side: "cloud", Files: []worktreesync.File{{Path: "demo.go", Delete: true}}, Base: []string{"-"}}
	if r := send(cloud, nil); !r.Refresh || len(r.Apply) > 0 || r.Version != 1 {
		t.Fatal("stale version disclosed content")
	}
	cloud.Live.Version = 1
	join := send(cloud, nil)
	if join.Version != 2 || len(join.Apply) != 1 {
		t.Fatal("join", join)
	}
	cloud.Live.Version = 2
	cloud.Live.Files = open.Live.Files
	other := cloud
	other.Workspace = strings.Repeat("d", 64)
	send(other, ErrConflict)
	if send(cloud, nil).Version != 3 {
		t.Fatal("ack")
	}
	exec("UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='reviewer'", task.TenantID)
	if _, e := s.PersonalOrca(ctx, "reviewer", slug, cloud); e == nil {
		t.Fatal("deactivated member polled")
	}
	exec("UPDATE memberships SET active=true,deactivated_at=NULL,deactivated_by='' WHERE tenant_id=$1 AND subject='reviewer'", task.TenantID)
	stop := open
	stop.Live = nil
	stop.Action = "watch_stop"
	send(stop, ErrConflict)
	stop.Action = "watch_prepare"
	stop.Live = &worktreesync.LiveRequest{Side: "personal", Version: 2}
	send(stop, ErrConflict)
	stop.Live.Version = 3
	challenge := send(stop, nil).Challenge
	if challenge == "" {
		t.Fatal("no challenge")
	}
	stop.Live.Challenge = challenge
	stop.Live.Confirm = worktreesync.RepoDigest(open.Live.Files)
	stop.Action = "watch_stop"
	if !send(stop, nil).Waiting {
		t.Fatal("stale cloud ack")
	}
	cloud.Live.Version = 3
	cloud.Live.Files = nil
	if send(cloud, nil).Challenge != challenge {
		t.Fatal("no cloud challenge")
	}
	cloud.Live.Challenge = challenge
	cloud.Live.Confirm = strings.Repeat("a", 64)
	send(cloud, nil)
	send(stop, ErrConflict)
	exec("UPDATE orca_live_worktrees SET close_deadline=now()-interval '1 second' WHERE id=$1", open.Request)
	stop.Live.Confirm = cloud.Live.Confirm
	send(stop, ErrConflict)
	stop.Action = "watch_prepare"
	next := send(stop, nil).Challenge
	if next == "" || next == challenge {
		t.Fatal("reused expired challenge")
	}
	stop.Action = "watch_stop"
	stop.Live.Confirm = worktreesync.RepoDigest(open.Live.Files)
	send(stop, ErrConflict)
	cloud.Live.Challenge = next
	stop.Live.Challenge = next
	cloud.Live.Confirm = stop.Live.Confirm
	send(cloud, nil)
	stop.Live.Confirm = strings.Repeat("b", 64)
	send(stop, ErrConflict)
	stop.Live.Confirm = cloud.Live.Confirm
	send(stop, nil)
	send(open, ErrConflict)
	open.Request = uuid.New()
	send(open, nil)
	send(stop, ErrConflict)
	_, e := s.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "handoff_end", ID: hand, Task: task.ID, Revision: b.Revision, Phase: "ready", Reason: "Developer stopped editing locally."})
	must(e)
	var remains bool
	must(s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orca_live_worktrees WHERE handoff_id=$1)", hand).Scan(&remains))
	if remains {
		t.Fatal("handoff retained live payload")
	}
	send(open, ErrConflict)
}
