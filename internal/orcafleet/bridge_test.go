package orcafleet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func fixture(t *testing.T) (*Queue, Ticket, string, Receipt, observation) {
	t.Helper()
	r := Route{Repository: Repository{Provider: "github", APIBase: "https://api.github.com", Name: "team/project"}, Run: "run_test", Coordinator: "service", Environment: "server", OrcaRepo: "repo", Model: "pinned", Agent: "claude", WorktreeRoot: "/worktrees", Installation: uuid.NewString(), Verifier: strings.Repeat("b", 64)}
	root := t.TempDir()
	q := &Queue{root: root, route: r}
	if err := q.heartbeat(); err != nil {
		t.Fatal(err)
	}
	ticket := Ticket{Repository: r.Repository, RouteSHA: r.hash(), AttemptID: uuid.NewString(), Origin: "issue", Number: 1, Revision: "rev", BaseRef: "main", BaseSHA: strings.Repeat("a", 40), Agent: r.Agent, Plan: "test", PlanSHA: digest([]byte("test")), Criteria: []string{"check"}, Deadline: time.Now().Add(time.Minute)}
	dir := filepath.Join(root, ticket.AttemptID)
	if os.Mkdir(dir, 0700) != nil || publish(dir, TicketFile, ticket) != nil || renewActiveTicket(dir, ticket, time.Now()) != nil {
		t.Fatal("fixture")
	}
	receipt := Receipt{Dispatch: "ctx_once", Run: r.Run, Task: "task_first", Workspace: r.workspace(ticket), State: "ready"}
	var o observation
	o.Dispatch.ID, o.Dispatch.TaskID, o.Dispatch.RunID, o.Dispatch.HostScope.Kind = receipt.Dispatch, receipt.Task, receipt.Run, "local"
	o.Worker.DispatchID, o.Worker.WorktreeID = receipt.Dispatch, receipt.Workspace
	opt := &o.Worker.StartOptions
	opt.Name, opt.Agent, opt.BaseBranch = worktreeName(ticket), ticket.Agent, ticket.BaseSHA
	opt.Launch.Effective.Model, opt.Launch.Effective.Agent = r.Model, r.Agent
	o.Projection.Evidence.Durable = true
	o.Dispatch.Status, o.Worker.State, o.Projection.Outcome = "completed", "succeeded", "succeeded"
	return q, ticket, dir, receipt, o
}

func TestOrcaLostLaunchNeverStartsTwice(t *testing.T) {
	q, ticket, dir, r, o := fixture(t)
	starts := 0
	c := Client{environment: "server", run: func(ctx context.Context, stdin string, args []string, out any) error {
		switch args[1] {
		case "worker-start":
			starts++
			for _, value := range []string{"--model", "pinned", "claude", ticket.BaseSHA, "--setup", "skip", "id:repo", "--from", "service", "--environment", "server"} {
				if !slices.Contains(args, value) {
					t.Fatalf("missing %s", value)
				}
			}
			if !strings.Contains(stdin, ticket.PlanSHA) {
				t.Fatal("missing plan")
			}
			return errors.New("response lost")
		case "worker-show":
			*out.(*observation) = o
			return nil
		default:
			t.Fatal(args)
			return nil
		}
	}}
	for i := 0; i < 2; i++ {
		if err := c.advance(t.Context(), q, q.root, dir); err == nil {
			t.Fatal("ambiguous launch accepted")
		}
	}
	if starts != 1 {
		t.Fatal(starts)
	}
	o.Worker.StartOptions.Launch.Effective.Model = "other"
	if _, err := c.Recover(t.Context(), dir, r.Dispatch); err == nil {
		t.Fatal("recovered wrong model")
	}
	o.Worker.StartOptions.Launch.Effective.Model = "pinned"
	if _, err := c.Recover(t.Context(), dir, r.Dispatch); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Recover(t.Context(), dir, "ctx_other"); err == nil {
		t.Fatal("rebound dispatch")
	}
}

func TestOrcaRefusesStaleOrUntrustedCandidate(t *testing.T) {
	for _, kind := range []string{"wrong_tree", "wait", "not_durable", "not_local", "switched_model", "symlink", "cancel", "pause", "success"} {
		t.Run(kind, func(t *testing.T) {
			q, ticket, dir, r, o := fixture(t)
			stops, reads := 0, 0
			c := Client{environment: "server", run: func(ctx context.Context, stdin string, args []string, out any) error {
				switch args[1] {
				case "worker-start":
					*out.(*Receipt) = r
				case "worker-show":
					reads++
					if kind == "switched_model" && reads == 2 {
						o.Worker.StartOptions.Launch.Effective.Model = "different"
					}
					*out.(*observation) = o
				case "add":
					if !slices.Contains(args, "https://github.com/team/project/issues/1") || !slices.Contains(args, "id:"+r.Workspace) {
						t.Fatal("incorrect worktree reference")
					}
				case "worker-stop":
					if !slices.Contains(args, r.Dispatch) {
						t.Fatal(args)
					}
					stops++
				default:
					t.Fatal(args)
				}
				return nil
			}}
			if err := c.advance(t.Context(), q, q.root, dir); err != nil {
				t.Fatal(err)
			}
			mount := t.TempDir()
			path := filepath.Join(mount, worktreeName(ticket))
			if os.Mkdir(path, 0700) != nil {
				t.Fatal("mkdir")
			}
			file := filepath.Join(path, candidateFile)
			data := []byte("diff --git a/x b/x\n")
			if kind == "symlink" {
				if os.Symlink(filepath.Join(dir, TicketFile), file) != nil {
					t.Fatal("symlink")
				}
			} else if os.WriteFile(file, data, 0600) != nil {
				t.Fatal("candidate")
			}
			switch kind {
			case "wrong_tree":
				o.Worker.WorktreeID += "-other"
			case "wait":
				o.Observation.AgentWait = []byte("{}")
			case "not_durable":
				o.Projection.Evidence.Durable = false
			case "not_local":
				o.Dispatch.HostScope.Kind = "remote"
			case "cancel":
				o.Dispatch.Status = "dispatched"
				if err := os.Remove(filepath.Join(dir, liveFile)); err != nil {
					t.Fatal(err)
				}
			case "pause":
				if q.Pause() != nil || q.Ready() == nil {
					t.Fatal("pause")
				}
			}
			err := c.advance(t.Context(), q, mount, dir)
			if exists(dir, resultFile) != (kind == "success") {
				t.Fatalf("unexpected candidate %v", err)
			}
			if kind == "success" {
				if reads != 2 {
					t.Fatal("missing second observation")
				}
				if c.importData(t.Context(), dir, ticket, data, true) != nil {
					t.Fatal("identical result")
				}
				if c.importData(t.Context(), dir, ticket, append(data, '!'), true) == nil {
					t.Fatal("candidate replaced")
				}
			}
			if kind == "cancel" && (stops != 1 || err != nil || !exists(dir, "settled.json")) {
				t.Fatalf("cancel %d %v", stops, err)
			}
		})
	}
}

func TestNativeProposalLease(t *testing.T) {
	q, ticket, _, _, _ := fixture(t)
	q.route.Agent = "codex"
	ticket.Agent = "codex"
	ticket.RouteSHA = q.route.hash()
	ticket.AttemptID = uuid.NewString()
	dir := filepath.Join(q.root, ticket.AttemptID)
	if os.Mkdir(dir, 0700) != nil || publish(dir, TicketFile, ticket) != nil || renewActiveTicket(dir, ticket, time.Now()) != nil {
		t.Fatal("setup")
	}
	if _, e := q.Proposal(ticket.AttemptID); e == nil {
		t.Fatal("unclaimed")
	}
	c := claim{TicketSHA: ticket.hash(), Route: q.route}
	r := Receipt{TicketSHA: c.TicketSHA, Dispatch: "ctx_A", Task: "task_example", Run: q.route.Run, Workspace: q.route.workspace(ticket), State: "ready"}
	if publish(dir, claimFile, c) != nil || publish(dir, receiptFile, r) != nil {
		t.Fatal("dispatch")
	}
	p, e := q.Proposal(ticket.AttemptID)
	if e != nil {
		t.Fatal(e)
	}
	if p.Bind("thread1", "") != nil || p.Bind("thread1", "turn1") != nil || p.Bind("thread2", "") == nil {
		t.Fatal("thread binding")
	}
	if q.Pause() != nil || p.Live() == nil {
		t.Fatal("pause ignored")
	}
}
