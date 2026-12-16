package orcaexec

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcaplanner"
	"github.com/RainLib/open-review-platform/internal/workspacedeps"
	"github.com/google/uuid"
)

// This test is invoked only by deploy/orca/smoke.sh in an offline Linux
// runtime with two prepared fake repos and a deterministic Codex peer.
func TestNativeGovernedWorkPlanFollow(t *testing.T) {
	if os.Getenv("OPENREVIEW_DISPOSABLE_ORCA_FIXTURE") != "true" {
		t.Skip("requires disposable Orca fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	client, err := NewClient("/opt/orca/bin/orca-ide")
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	var terminal struct{ Terminal struct{ Handle string } }
	if err = client.call(ctx, "", []string{"terminal", "create", "--worktree", "path:" + filepath.Join(home, "projects/api"), "--title", "Governor fixture", "--environment", "local", "--json"}, &terminal); err != nil {
		t.Fatal(err)
	}
	var run struct{ RunID string }
	if err = client.call(ctx, "", []string{"orchestration", "run-create", "--objective", "Approved cross-provider fixture", "--from", terminal.Terminal.Handle, "--environment", "local", "--json"}, &run); err != nil {
		t.Fatal(err)
	}
	var treeList struct {
		Worktrees []struct{ Path, RepoID string }
	}
	if err = client.call(ctx, "", []string{"worktree", "list", "--environment", "local", "--json"}, &treeList); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %s: %v", out, err)
		}
		return out
	}
	repoIDFor := func(path string) string {
		for _, tree := range treeList.Worktrees {
			if tree.Path == path {
				return tree.RepoID
			}
		}
		t.Fatalf("fixture repository %s is not registered", path)
		return ""
	}
	start := func(spec, name, repoID, base string, extra ...string) Receipt {
		t.Helper()
		argv := []string{"orchestration", "worker-start", "--environment", "local", "--run", run.RunID,
			"--from", terminal.Terminal.Handle, "--repo", "id:" + repoID, "--worktree", "new-top-level", "--base-branch", base,
			"--setup", "skip", "--agent", "codex", "--spec-file", "-", "--name", name, "--keep-open", "--json"}
		var r Receipt
		if err := client.call(ctx, spec, append(argv, extra...), &r); err != nil || r.Run != run.RunID || r.Dispatch == "" {
			t.Fatalf("native fixture launch: %+v %v", r, err)
		}
		return r
	}
	waitWorker := func(r Receipt) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; {
			o, err := client.observe(ctx, r.Dispatch)
			if err == nil && o.Dispatch.Status == "completed" && o.Projection.Outcome == "succeeded" && o.Worker.State == "succeeded" {
				return
			}
			if time.Now().After(end) || ctx.Err() != nil {
				t.Fatalf("native Worker did not complete: %+v %v", o, err)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	apiDir := filepath.Join(home, "projects/api")
	base := strings.TrimSpace(string(git(apiDir, "rev-parse", "HEAD")))
	var plannerTree struct{ Worktree struct{ ID string } }
	if err = client.call(ctx, "", []string{"worktree", "create", "--environment", "local", "--repo", "id:" + repoIDFor(apiDir), "--name", "governed-planner", "--base-branch", base, "--no-parent", "--setup", "skip", "--json"}, &plannerTree); err != nil {
		t.Fatal(err)
	}
	plan := uuid.New()
	draft := nativePlannerDraft(t, ctx, run.RunID, terminal.Terminal.Handle, plannerTree.Worktree.ID, plan)
	repos := []Repository{
		{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "openreview-fixture/api"},
		{Provider: domain.ProviderGitLab, APIBase: "https://gitlab.com/api/v4", Name: "openreview-fixture/web"},
	}
	q := queueForTest(t, repos...)
	var routes []route
	tickets := map[string]Ticket{}
	patches := make(chan []byte, 2)
	for i, item := range draft.Items {
		key := item.Key
		baseDir := filepath.Join(home, "projects", key)
		routes = append(routes, route{Repository: repos[i], Run: run.RunID, OrcaRepo: repoIDFor(baseDir), CandidateRoot: filepath.Join(home, "orca/workspaces", key)})
		ticket := testTicket(repos[i])
		ticket.BaseSHA = strings.TrimSpace(string(git(baseDir, "rev-parse", "HEAD")))
		ticket.Plan = "PILOT_CODE. Update the README using the tracked fixture skill. expected-contract=" + key
		ticket.PlanSHA = digest([]byte(ticket.Plan))
		ticket.Deadline = time.Now().Add(85 * time.Second).UTC()
		ticket = bindFixture(ticket, plan, run.RunID, key)
		ticket.WorkspaceDependencies = []workspacedeps.Pin{{Directory: "proto", CommitSHA: os.Getenv("OPENREVIEW_FIXTURE_PROTO_" + strings.ToUpper(key) + "_SHA")}}
		ticket.WorkPlan.PlanSHA = draft.SHA256()
		tickets[ticket.AttemptID] = ticket
		go func() { patch, _ := q.AwaitPatch(ctx, ticket); patches <- patch }()
		waitFixtureTicket(t, filepath.Join(q.root, ticket.AttemptID))
	}
	if err = publish(q.root, "routes.json", routes); err != nil {
		t.Fatal(err)
	}
	opts := FollowOptions{Root: q.root, Routes: filepath.Join(q.root, "routes.json"), Plan: plan, Run: run.RunID, From: terminal.Terminal.Handle}
	followCtx, stopFollow := context.WithCancel(ctx)
	eventsByAttempt := map[string]FollowEvent{}
	imported := map[string]bool{}
	err = client.Follow(followCtx, opts, func(e FollowEvent) error {
		if e.Receipt != nil {
			if old, ok := eventsByAttempt[e.AttemptID]; ok && old.Receipt.Dispatch != e.Receipt.Dispatch {
				t.Errorf("duplicate dispatch for %s", e.AttemptID)
			}
			eventsByAttempt[e.AttemptID] = e
		}
		if e.State == "candidate_imported" {
			imported[e.AttemptID] = true
			if len(imported) == 2 {
				stopFollow()
			}
		}
		return nil
	})
	stopFollow()
	if err != context.Canceled || len(imported) != 2 || len(eventsByAttempt) != 2 {
		t.Fatalf("native auto collection: %+v %+v %v", eventsByAttempt, imported, err)
	}
	var events []FollowEvent
	for _, e := range eventsByAttempt {
		events = append(events, e)
	}

	for _, e := range events {
		ticket := tickets[e.AttemptID]
		var refs struct{ References []struct{ URL string } }
		if err := client.call(ctx, "", []string{"reference", "list", "--worktree", "id:" + e.Receipt.Workspace, "--environment", "local", "--json"}, &refs); err != nil ||
			len(refs.References) != 1 || refs.References[0].URL != ticket.WorkPlan.IssueURL {
			t.Fatalf("native Issue reference did not match %s: %+v %v", ticket.Provider, refs, err)
		}
		waitWorker(*e.Receipt)
		_, worktree, _ := strings.Cut(e.Receipt.Workspace, "::")

		// The fixture checkout's commit stands in for an independently
		// validated published Draft. This does not contact either provider.
		head := strings.TrimSpace(string(git(worktree, "rev-parse", "HEAD")))
		deps, _ := json.Marshal([]string{e.Receipt.Task})
		review := start("PILOT_REVIEW candidate="+head+". Verify the exact fixture Draft without edits. expected-contract="+e.Item, "governed-"+e.Item+"-review",
			repoIDFor(filepath.Join(home, "projects", e.Item)), head, "--parent", e.Receipt.Task, "--deps", string(deps))
		waitWorker(review)
		_, reviewWorktree, _ := strings.Cut(review.Workspace, "::")
		if reviewWorktree == worktree || strings.TrimSpace(string(git(reviewWorktree, "rev-parse", "HEAD"))) != head ||
			len(git(reviewWorktree, "status", "--porcelain")) != 0 {
			t.Fatal("review must use its own clean checkout at the exact candidate SHA")
		}
		t.Logf("%s Issue linked to native task %s and reviewed at the exact candidate SHA in Run %s", ticket.Provider, e.Receipt.Task, run.RunID)
	}
	for range 2 {
		select {
		case patch := <-patches:
			if !strings.Contains(string(patch), "Deterministic review candidate") {
				t.Fatal("adapter did not receive the exact fixture patch")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wrong := bindFixture(testTicket(repos[0]), plan, run.RunID, "wrong-dependency")
	wrong.BaseSHA = base
	wrong.WorkspaceDependencies = []workspacedeps.Pin{{Directory: "proto", CommitSHA: strings.Repeat("0", 40)}}
	go func() { _, _ = q.AwaitPatch(ctx, wrong) }()
	waitFixtureTicket(t, filepath.Join(q.root, wrong.AttemptID))
	var blocked []FollowEvent
	opts.Once = true
	if err := client.Follow(ctx, opts, func(e FollowEvent) error { blocked = append(blocked, e); return nil }); err != nil ||
		len(blocked) != 1 || blocked[0].State != "dependency_preflight_failed" || blocked[0].Receipt != nil {
		t.Fatalf("a mismatched sibling allowed an Agent to start: %+v %v", blocked, err)
	}
	var tasks struct{ Tasks []struct{ ID string } }
	if err := client.call(ctx, "", []string{"orchestration", "task-list", "--run", run.RunID, "--environment", "local", "--json"}, &tasks); err != nil || len(tasks.Tasks) != 5 {
		t.Fatalf("mismatched sibling should add no native Agent task: %d %v", len(tasks.Tasks), err)
	}
	t.Log("Both sibling proto snapshots were read-only and a mismatched commit launched no Agent")
}

func nativePlannerDraft(t *testing.T, ctx context.Context, run, coordinator, treeID string, plan uuid.UUID) domain.WorkPlanDraft {
	t.Helper()
	_, treePath, ok := strings.Cut(treeID, "::")
	if !ok || !filepath.IsAbs(treePath) {
		t.Fatalf("unexpected native Planner worktree ID: %s", treeID)
	}
	catalog := []orcaplanner.Repository{
		{InstallationID: uuid.New(), Repository: "openreview-fixture/api"},
		{InstallationID: uuid.New(), Repository: "openreview-fixture/web"},
	}
	parent := domain.ProviderIssueAnalysisSummary{ID: uuid.New(), InstallationID: uuid.New(), Provider: domain.ProviderGitHub,
		Repository: "openreview-fixture/aggregate", IssueNumber: 7, Revision: 1, Action: "opened", Title: "PILOT_PLAN. Document the examples"}
	body := "Document the GitHub API and GitLab web examples."
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/openreview-fixture/aggregate/issues/7" || r.Header.Get("Authorization") != "Bearer fixture-read" {
			http.Error(w, "unexpected provider read", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "title": parent.Title, "body": body, "labels": []map[string]string{{"name": "openreview:plan"}}})
	}))
	defer provider.Close()
	parent.APIBaseURL = provider.URL
	drafts := make(chan domain.WorkPlanDraft, 2)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			http.Error(w, "invalid control credential", http.StatusForbidden)
			return
		}
		encoder := json.NewEncoder(w)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/tenants/fixture/provider-issues":
			_ = encoder.Encode(domain.ProviderIssueAnalysisPage{Items: []domain.ProviderIssueAnalysisSummary{parent}})
		case "GET /v1/tenants/fixture/provider-issues/" + parent.ID.String():
			_ = encoder.Encode(domain.ProviderIssueAnalysisDetail{ProviderIssueAnalysisSummary: parent, Body: &body,
				RetryReadiness: domain.ProviderIssueRetryReadiness{InstallationReady: true}})
		case "GET /v1/tenants/fixture/work-plan-repository-groups":
			group := domain.WorkPlanAggregateGroup{Parent: domain.WorkPlanRepoRoute{InstallationID: parent.InstallationID, Repository: parent.Repository}}
			for _, repo := range catalog {
				group.Members = append(group.Members, domain.WorkPlanRepoRoute{InstallationID: repo.InstallationID, Repository: repo.Repository})
			}
			_ = encoder.Encode(group)
		case "POST /v1/tenants/fixture/work-plan-skills":
			var repos []orcaplanner.Repository
			if json.NewDecoder(r.Body).Decode(&repos) != nil || len(repos) != len(catalog) {
				w.WriteHeader(400)
				return
			}
			_ = encoder.Encode(repos)
		case "POST /v1/tenants/fixture/work-plans":
			var draft domain.WorkPlanDraft
			if json.NewDecoder(r.Body).Decode(&draft) != nil {
				http.Error(w, "invalid fixture draft", http.StatusBadRequest)
				return
			}
			drafts <- draft
			_ = encoder.Encode(domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: plan, State: "draft"}, Draft: draft})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	route := orcaplanner.Route{Origin: api.URL, Tenant: "fixture", AllowLoopback: true, Run: run, From: coordinator,
		Worktree: "id:" + treeID, WorktreePath: treePath, Agent: "codex", Catalog: catalog}
	source := orcaplanner.IntakeSource{Provider: parent.Provider, APIBaseURL: provider.URL, InstallationID: parent.InstallationID,
		Repository: parent.Repository, PlannerLabel: "openreview:plan", BatchSize: 5, AllowLoopback: true}
	config, state := t.TempDir(), t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := publish(config, "source.json", source); err != nil {
		t.Fatal(err)
	}
	if err := publish(config, "route.json", route); err != nil {
		t.Fatal(err)
	}
	var events []orcaplanner.IntakeEvent
	emit := func(e orcaplanner.IntakeEvent) error { events = append(events, e); return nil }
	routeFile := filepath.Join(config, "route.json")
	for range 2 {
		if err := orcaplanner.IntakeOnce(ctx, filepath.Join(config, "source.json"), routeFile, state, "/opt/orca/bin/orca-ide", "fixture-token", "fixture-read", emit); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 1 || events[0].State != "draft" || events[0].PlanID != plan || events[0].AnalysisID != parent.ID || len(drafts) != 1 {
		t.Fatalf("native retained Issue intake: events=%+v draft count=%d", events, len(drafts))
	}
	draft := <-drafts
	if draft.OrcaRunID != run || draft.ParentIssue == nil || draft.ParentIssue.AnalysisID != parent.ID || draft.ParentIssue.Revision != parent.Revision || len(draft.Items) != 2 {
		t.Fatalf("wrong planner binding: %+v", draft)
	}
	replay, err := orcaplanner.PlanWithFollow(ctx, filepath.Join(state, "intake-request-"+draft.IdempotencyKey.String()+".json"), routeFile, state, "/opt/orca/bin/orca-ide", "fixture-token", true)
	if err != nil || replay.PlanID != plan || replay.Dispatch != events[0].Dispatch || len(drafts) != 0 {
		t.Fatalf("native Planner receipt replay: %+v err=%v", replay, err)
	}
	t.Logf("Retained Issue with a later planning label started native Planner %s and produced one draft for parent revision %d; rescan and receipt replay kept the same delivery", replay.Dispatch, parent.Revision)
	return draft
}
