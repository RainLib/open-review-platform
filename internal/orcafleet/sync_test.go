package orcafleet

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
)

func TestOrcaSyncedStart(t *testing.T) {
	ctx := t.Context()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL="}
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v %s", args, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--template=", "-q")
	git("remote", "add", "origin", "https://github.com/team/project.git")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base", "--allow-empty")
	fleet, ticket, first, second := fleetFixture(t, "active")
	ticket.Snapshot = &worktreesync.Snapshot{}
	if _, err := fleet.choose(ticket, nil); err == nil {
		t.Fatal("selected node without sync")
	}
	client := Client{SyncRepository: repo}
	if client.heartbeat(ctx, second) != nil {
		t.Fatal("sync heartbeat")
	}
	ticket.PreferredNode = first.node.Name
	selected, err := fleet.choose(ticket, nil)
	if err != nil || selected.Node != second.node.Name || first.syncReady() || !second.syncReady() {
		t.Fatal("wrong sync node", selected, err)
	}
	ticket.RequiredNode = first.node.Name
	if _, err = fleet.choose(ticket, nil); err == nil {
		t.Fatal("moved a pinned task")
	}
	for _, bad := range []bool{true, false} {
		q, tk, dir, r, o := fixture(t)
		tk.BaseSHA = git("rev-parse", "HEAD")
		tk.Snapshot = &worktreesync.Snapshot{Base: tk.BaseSHA, Head: strings.Repeat("f", 40), Committed: []worktreesync.File{{Path: "src/a.go", Data: []byte("package a\n")}}}
		tk.Plan = tk.Snapshot.Marker()
		tk.PlanSHA = digest([]byte(tk.Plan))
		start, e := tk.Snapshot.Prepare(ctx, repo, tk.APIBase, tk.Name)
		if e != nil {
			t.Fatal(e)
		}
		tk.SyncStart = start
		if bad {
			tk.SyncStart = tk.BaseSHA
		}
		if e = os.Remove(filepath.Join(dir, TicketFile)); e != nil {
			t.Fatal(e)
		}
		if e = publishTicket(dir, tk); e != nil {
			t.Fatal(e)
		}
		if e = renewActiveTicket(dir, tk, time.Now()); e != nil {
			t.Fatal(e)
		}
		o.Worker.StartOptions.BaseBranch = start
		launches := 0
		c := Client{SyncRepository: repo, environment: "server", run: func(ctx context.Context, spec string, args []string, out any) error {
			switch args[1] {
			case "worker-start":
				launches++
				i := slices.Index(args, "--base-branch")
				if i < 0 || args[i+1] != start || !strings.Contains(spec, "git diff --binary --no-ext-diff "+tk.BaseSHA) || !strings.Contains(spec, "verify HEAD is exactly "+start) || strings.Contains(spec, "package a") {
					t.Fatal("wrong start or publication baseline")
				}
				if git("show", start+":src/a.go") != "package a" {
					t.Fatal("missing source")
				}
				*out.(*Receipt) = r
			default:
				*out.(*observation) = o
			}
			return nil
		}}
		e = c.advance(ctx, q, "", dir)
		if bad {
			if e == nil || launches != 0 || !exists(dir, "worker-failed.json") {
				t.Fatal("launched on mismatch")
			}
			continue
		}
		if e != nil || launches != 1 {
			t.Fatal(e, launches)
		}
		if _, e = c.Status(ctx, dir); e != nil {
			t.Fatal(e)
		}
		o.Worker.StartOptions.BaseBranch = tk.BaseSHA
		if _, e = c.Status(ctx, dir); e == nil {
			t.Fatal("accepted worker without sync")
		}
	}
}
