package orcaexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func bindFixture(t Ticket, plan uuid.UUID, run, key string) Ticket {
	repo := domain.AggregateRepository{Provider: t.Provider, APIBaseURL: t.APIBase, Repository: t.Name}
	t.WorkPlan = &domain.WorkPlanOrcaBinding{
		PlanID: plan, PlanSHA: strings.Repeat("b", 64), ItemID: uuid.New(), ItemKey: key,
		RunID: run, IssueNumber: t.Number, IssueURL: repo.NativeIssueURL(t.Number),
	}
	return t
}

func waitFixtureTicket(t *testing.T, dir string) {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		_, err := loadTicket(dir)
		if err == nil {
			return
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("adapter ticket not retained")
}

func TestFollowDispatchesOnlyLiveApprovedPlanItems(t *testing.T) {
	github := Repository{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "team/common"}
	gitlab := Repository{Provider: domain.ProviderGitLab, APIBase: "https://gitlab.example/forge/api/v4", Name: "team/common"}
	q := queueForTest(t, github, gitlab)
	plan, run := uuid.New(), "run_approved"
	left, right := bindFixture(testTicket(github), plan, run, "api"), bindFixture(testTicket(gitlab), plan, run, "web")
	otherPlan := bindFixture(testTicket(github), uuid.New(), run, "other")
	wrongRun := bindFixture(testTicket(github), plan, "run_other", "other-run")
	canceled := bindFixture(testTicket(gitlab), plan, run, "canceled")
	legacy := testTicket(github)
	tickets := []Ticket{left, right, otherPlan, wrongRun, canceled, legacy}
	for _, ticket := range tickets {
		dir := filepath.Join(q.root, ticket.AttemptID)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := publish(dir, TicketFile, ticket); err != nil {
			t.Fatal(err)
		}
		if ticket.AttemptID != canceled.AttemptID && ticket.WorkPlan != nil {
			if err := renewActiveTicket(dir, ticket, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	routes := []route{{Repository: github, Run: run, OrcaRepo: "github-repo"}, {Repository: gitlab, Run: run, OrcaRepo: "gitlab-repo"}, {Repository: github, Run: wrongRun.WorkPlan.RunID, OrcaRepo: "wrong-run"}}
	if err := publish(q.root, "routes.json", routes); err != nil {
		t.Fatal(err)
	}
	var starts, links atomic.Int32
	c := Client{environment: "paired-server", run: func(_ context.Context, spec string, argv []string, dst any) error {
		if !slices.Contains(argv, "paired-server") {
			return fmt.Errorf("wrong target environment")
		}
		if argv[0] == "reference" {
			if !slices.Contains(argv, left.WorkPlan.IssueURL) && !slices.Contains(argv, right.WorkPlan.IssueURL) {
				return fmt.Errorf("unapproved Issue link")
			}
			links.Add(1)
			return nil
		}
		if argv[1] != "worker-start" || !slices.Contains(argv, "term_coordinator") || !slices.Contains(argv, run) {
			return fmt.Errorf("unbound native command")
		}
		for i, ticket := range []Ticket{left, right} {
			target := routes[i]
			if slices.Contains(argv, "id:"+target.OrcaRepo) && strings.Contains(spec, ticket.WorkPlan.IssueURL) {
				starts.Add(1)
				*dst.(*Receipt) = Receipt{Dispatch: "ctx_" + target.OrcaRepo, Task: "task_" + target.OrcaRepo, Run: run,
					Workspace: target.OrcaRepo + "::/workspaces/" + worktreeName(ticket), State: "ready"}
				return nil
			}
		}
		return fmt.Errorf("unapproved dispatch")
	}}
	opts := FollowOptions{Root: q.root, Routes: filepath.Join(q.root, "routes.json"), Plan: plan, Run: run, From: "term_coordinator", Once: true}
	for range 2 {
		var events []FollowEvent
		if err := c.Follow(t.Context(), opts, func(e FollowEvent) error { events = append(events, e); return nil }); err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[0].State != "dispatched" || events[1].State != "dispatched" || starts.Load() != 2 {
			t.Fatalf("unexpected new or duplicate launches: %d %+v", starts.Load(), events)
		}
	}
	if links.Load() != 4 {
		t.Fatal("retry did not link the exact Issues to the original dispatches")
	}
}

func TestFollowDoesNotReplayAnUnknownLaunchAndCancellationWithdrawsActiveTicket(t *testing.T) {
	repo := Repository{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "team/fixture"}
	q := queueForTest(t, repo)
	ticket := bindFixture(testTicket(repo), uuid.New(), "run_one", "task")
	dir := filepath.Join(q.root, ticket.AttemptID)
	if err := publish(q.root, "routes.json", []route{{Repository: repo, Run: ticket.WorkPlan.RunID, OrcaRepo: "repo-id"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := q.AwaitPatch(ctx, ticket); done <- err }()
	waitFixtureTicket(t, dir)
	opts := FollowOptions{Root: q.root, Routes: filepath.Join(q.root, "routes.json"), Plan: ticket.WorkPlan.PlanID, Run: ticket.WorkPlan.RunID, From: "term_test", Once: true}
	var starts atomic.Int32
	c := Client{run: func(context.Context, string, []string, any) error {
		starts.Add(1)
		return context.DeadlineExceeded
	}}
	for range 2 {
		count := 0
		if err := c.Follow(t.Context(), opts, func(e FollowEvent) error {
			count++
			if e.State != "recovery_required" || e.Receipt != nil {
				return fmt.Errorf("ambiguous start classified as %+v", e)
			}
			return nil
		}); err != nil || count != 1 || starts.Load() != 1 {
			t.Fatalf("unknown dispatch was repeated: %d %v", starts.Load(), err)
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := requireActiveTicket(dir, ticket, time.Now()); err == nil {
		t.Fatal("canceled ticket still active")
	}
	if err := c.Follow(t.Context(), opts, func(FollowEvent) error { return fmt.Errorf("canceled attempt was considered") }); err != nil {
		t.Fatal(err)
	}
}
