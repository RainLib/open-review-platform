package orcaexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

const candidateDiff = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-before\n+after\n"

func testTicket(repo Repository) Ticket {
	ticket := Ticket{Repository: repo, AttemptID: uuid.NewString(), Origin: "issue", Number: 17,
		Revision: "issue-revision-17", BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
		Plan: "Correct the retry counter and verify it once.", Agent: "codex", Deadline: time.Now().Add(time.Minute).UTC()}
	ticket.PlanSHA = digest([]byte(ticket.Plan))
	return ticket
}

func queueForTest(t *testing.T, repos ...Repository) *Queue {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publish(root, "repos.json", repos); err != nil {
		t.Fatal(err)
	}
	q, err := OpenQueue(root, filepath.Join(root, "repos.json"))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func testObservation(ticket Ticket, r Receipt, state string, waiting bool) observation {
	var o observation
	o.Dispatch.ID, o.Dispatch.TaskID, o.Dispatch.RunID = r.Dispatch, r.Task, r.Run
	o.Worker.DispatchID, o.Worker.WorktreeID = r.Dispatch, r.Workspace
	o.Worker.StartOptions.BaseBranch, o.Worker.StartOptions.Name, o.Worker.StartOptions.Agent = ticket.BaseSHA, worktreeName(ticket), ticket.Agent
	o.Projection.Evidence.Durable = true
	o.Dispatch.Status, o.Worker.State, o.Projection.Outcome, o.Projection.Liveness.Verdict = "dispatched", state, "in_progress", "live"
	if state == "succeeded" {
		o.Dispatch.Status, o.Projection.Outcome = "completed", "succeeded"
	}
	o.Dispatch.HostScope.Kind = "local"
	o.Observation.AgentWait = []byte("null")
	if waiting {
		o.Observation.AgentWait = []byte("{\"kind\":\"operator_input\"}")
		o.Projection.Stage.Activity = "waiting"
	}
	return o
}

func TestApprovedHandoffRoutesByProviderAndInstance(t *testing.T) {
	repos := []Repository{
		{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "team/project"},
		{Provider: domain.ProviderGitLab, APIBase: "https://gitlab.example/api/v4", Name: "team/project"},
		{Provider: domain.ProviderGitLab, APIBase: "https://other.example/gitlab/api/v4", Name: "team/project"},
	}
	for i, repo := range repos {
		t.Run(repo.APIBase, func(t *testing.T) {
			ticket := testTicket(repo)
			q := queueForTest(t, repo)
			target := route{Repository: repo, Run: "run_review", OrcaRepo: []string{"github-repo", "gitlab-a", "gitlab-b"}[i]}
			if i == 2 {
				target.On = "pair-b"
			}
			routes := filepath.Join(q.root, "routes.json")
			all := []route{target}
			for _, other := range repos {
				if other != repo {
					all = append(all, route{Repository: other, Run: "run_other", OrcaRepo: "other-repo"})
				}
			}
			if err := publish(q.root, "routes.json", all); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answer := make(chan error, 1)
			go func() {
				data, err := q.AwaitPatch(ctx, ticket)
				if err == nil && string(data) != candidateDiff {
					err = errors.New("unexpected patch bytes")
				}
				answer <- err
			}()
			dir := filepath.Join(q.root, ticket.AttemptID)
			for start := time.Now(); ; {
				_, err := loadTicket(dir)
				if err == nil {
					break
				}
				if !errors.Is(err, os.ErrNotExist) || time.Since(start) > 5*time.Second {
					t.Fatal(err)
				}
				time.Sleep(5 * time.Millisecond)
			}
			patchFile := filepath.Join(q.root, "operator.diff")
			if err := os.WriteFile(patchFile, []byte(candidateDiff), 0o600); err != nil {
				t.Fatal(err)
			}
			expected := Receipt{Dispatch: "ctx_review", Task: "task_review", Run: target.Run, Workspace: target.OrcaRepo + "::/workspace/" + worktreeName(ticket), State: "ready"}
			starts := 0
			workerState, waiting := "ready", true
			client := Client{run: func(_ context.Context, spec string, argv []string, dst any) error {
				switch argv[1] {
				case "worker-start":
					starts++
					want := []string{"orchestration", "worker-start", "--environment", "local", "--run", target.Run, "--repo", "id:" + target.OrcaRepo, "--worktree", "new-top-level", "--setup", "skip", "--base-branch", ticket.BaseSHA, "--name", worktreeName(ticket), "--agent", "codex", "--keep-open", "--spec-file", "-", "--json"}
					if target.On != "" {
						want = append(want, "--on", target.On)
					}
					if !slices.Equal(argv, want) || !strings.Contains(spec, ticket.Plan) || strings.Contains(strings.Join(argv, " "), ticket.Plan) {
						t.Fatalf("incorrect worker dispatch arguments %q", argv)
					}
					*dst.(*Receipt) = expected
				default:
					if argv[1] != "worker-show" || !slices.Contains(argv, expected.Dispatch) {
						t.Fatalf("unexpected command %q", argv)
					}
					*dst.(*observation) = testObservation(ticket, expected, workerState, waiting)
				}
				return nil
			}}
			first, err := client.Start(ctx, dir, routes)
			if err != nil {
				t.Fatal(err)
			}
			second, err := client.Start(ctx, dir, routes)
			if err != nil || !reflect.DeepEqual(first, second) || starts != 1 {
				t.Fatalf("duplicate launch: %d %#v %v", starts, second, err)
			}
			status, err := client.Status(ctx, dir)
			if err != nil || status.HumanWait == nil || !*status.HumanWait || status.Outcome != "in_progress" {
				t.Fatalf("operator wait misclassified: %#v %v", status, err)
			}
			if err := client.Import(ctx, dir, patchFile); err == nil {
				t.Fatal("unfinished worker published a candidate")
			}
			workerState, waiting = "succeeded", false
			if err := client.Import(ctx, dir, patchFile); err != nil {
				t.Fatal(err)
			}
			if err := client.Import(ctx, dir, patchFile); err != nil {
				t.Fatalf("repeat import: %v", err)
			}
			if err := <-answer; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnknownOrcaLaunchCanOnlyRecoverExactOriginal(t *testing.T) {
	repo := Repository{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "org/repo"}
	ticket := testTicket(repo)
	q := queueForTest(t, repo)
	dir := filepath.Join(q.root, ticket.AttemptID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publish(dir, TicketFile, ticket); err != nil {
		t.Fatal(err)
	}
	target := route{Repository: repo, Run: "run_recovery", OrcaRepo: "repository"}
	if err := publish(q.root, "routes.json", []route{target}); err != nil {
		t.Fatal(err)
	}
	routes := filepath.Join(q.root, "routes.json")
	expected := Receipt{Dispatch: "ctx_original", Task: "task_original", Run: target.Run, Workspace: target.OrcaRepo + "::/workspaces/" + worktreeName(ticket), State: "ready"}
	starts := 0
	wrongBase := true
	client := Client{run: func(_ context.Context, _ string, argv []string, dst any) error {
		if argv[1] == "worker-start" {
			starts++
			return context.DeadlineExceeded
		}
		o := testObservation(ticket, expected, "ready", false)
		if wrongBase {
			o.Worker.StartOptions.BaseBranch = strings.Repeat("b", 40)
		}
		*dst.(*observation) = o
		return nil
	}}
	if _, err := client.Start(t.Context(), dir, routes); err == nil {
		t.Fatal("unconfirmed launch succeeded")
	}
	if _, err := client.Start(t.Context(), dir, routes); err == nil || starts != 1 {
		t.Fatalf("ambiguous launch replayed as another start: %d %v", starts, err)
	}
	if _, err := client.Recover(t.Context(), dir, expected.Dispatch); err == nil {
		t.Fatal("different base satisfied recovery")
	}
	wrongBase = false
	r, err := client.Recover(t.Context(), dir, expected.Dispatch)
	if err != nil || r.Dispatch != expected.Dispatch || starts != 1 {
		t.Fatalf("recover: %#v %v", r, err)
	}
}

func TestCancelledOrcaHandoffDoesNotYieldLateCandidate(t *testing.T) {
	repo := Repository{Provider: domain.ProviderGitLab, APIBase: "https://gitlab.example/api/v4", Name: "org/team/repo"}
	ticket := testTicket(repo)
	q := queueForTest(t, repo)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.AwaitPatch(ctx, ticket); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel should stop handoff: %v", err)
	}
	ticket.Deadline = time.Now().Add(-time.Second)
	if _, err := q.AwaitPatch(t.Context(), ticket); err == nil {
		t.Fatal("expired attempt was accepted")
	}
}

func TestOrcaCLIReceivesOnlyLocalCoordinatorContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix executable fixture")
	}
	t.Setenv("ORCA_TERMINAL_HANDLE", "term_fixture")
	t.Setenv("ORCA_PAIRING_CODE", "test-do-not-forward")
	t.Setenv("ORCA_AGENT_HOOK_TOKEN", "test-do-not-forward")
	t.Setenv("AGENT_TASK_ADAPTER_SECRET", "test-do-not-forward")
	t.Setenv("GITHUB_TOKEN", "test-do-not-forward")
	script := "#!/bin/sh\n[ \"$ORCA_TERMINAL_HANDLE\" = term_fixture ] || exit 10\n" +
		"[ -z \"$ORCA_PAIRING_CODE$ORCA_AGENT_HOOK_TOKEN$AGENT_TASK_ADAPTER_SECRET$GITHUB_TOKEN\" ] || exit 11\n" +
		"printf '%s\\n' '{\"ok\":true,\"result\":{\"state\":\"ready\"}}'\n"
	bin := filepath.Join(t.TempDir(), "orca-test")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(bin)
	if err != nil {
		t.Fatal(err)
	}
	var result Receipt
	if err := client.call(t.Context(), "", []string{"orchestration", "worker-show"}, &result); err != nil || result.State != "ready" {
		t.Fatalf("CLI environment was not restricted as expected: %#v %v", result, err)
	}
}
