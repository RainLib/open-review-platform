package orcaplanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestPlanFixtureAndReplay(t *testing.T) {
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	state := filepath.Join(root, "state")
	tree := filepath.Join(root, "tree")
	for _, p := range []string{state, tree} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	key, installation := uuid.New(), uuid.New()
	repository := Repository{installation, "team/repo"}
	q := Request{IdempotencyKey: key, Requirement: "Document the API", Repositories: []Repository{repository}, ParentIssue: &domain.WorkPlanAggregateInput{AnalysisID: uuid.New(), Revision: 3}}
	worktree := "repo::" + tree
	draft := domain.WorkPlanDraft{OrcaRunID: "run_fixture", IdempotencyKey: key, ParentIssue: q.ParentIssue, Title: "Document API", Requirement: q.Requirement, Concurrency: 1, Items: []domain.WorkPlanItemInput{{Key: "docs", InstallationID: installation, Repository: repository.Repository, Title: "Update documentation", Description: "Describe the API\n[skill:docs:api] Cover API behavior", Scope: "Only docs", AcceptanceCriteria: []string{"Document responses"}}}}
	draft, err := domain.NormalizeWorkPlan(draft)
	if err != nil {
		t.Fatal(err)
	}
	planID := uuid.New()
	posts, lookups := 0, 0
	var first string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/tenants/acme/work-plan-skills" {
			lookups++
			var got []Repository
			if json.NewDecoder(r.Body).Decode(&got) != nil || len(got) != 1 || got[0] != repository || r.Header.Get("Authorization") != "Bearer test-user" {
				t.Error("invalid catalog")
			}
			json.NewEncoder(w).Encode(fixtureSkill(repository))
			return
		}
		posts++
		if r.Method != "POST" || r.URL.Path != "/v1/tenants/acme/work-plans" || r.Header.Get("Authorization") != "Bearer test-user" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var got domain.WorkPlanDraft
		if e := json.NewDecoder(r.Body).Decode(&got); e != nil || got.SHA256() != draft.SHA256() {
			t.Errorf("unexpected draft: %v", e)
		}
		if first == "" {
			first = got.SHA256()
		} else if first != got.SHA256() {
			t.Error("replay changed draft")
		}
		if posts == 1 {
			http.Error(w, "lost response", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: planID}, Draft: got})
	}))
	defer server.Close()
	route := Route{Origin: server.URL, Tenant: "acme", AllowLoopback: true, Run: "run_fixture", From: "term_fixture", Worktree: "id:" + worktree, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repository}}
	requestPath, routePath := filepath.Join(root, "request"), filepath.Join(root, "route")
	if err = put(requestPath, q); err != nil {
		t.Fatal(err)
	}
	if err = put(routePath, route); err != nil {
		t.Fatal(err)
	}
	launch := fmt.Sprintf(`{"ok":true,"result":{"dispatchId":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","workspace":%q,"state":"ready"}}`, worktree)
	show := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":"completed","hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":"succeeded"},"projection":{"outcome":"succeeded","evidence":{"durable":true}}}}`, worktree)
	binary := filepath.Join(root, "orca")
	script := fmt.Sprintf("#!/bin/sh\nif [ -n \"$OPENREVIEW_USER_TOKEN\" ]; then exit 7; fi\nif [ \"$2\" = worker-start ]; then cat > %q; printf '%%s' '%s'; else printf '%%s' '%s'; fi\n", filepath.Join(root, "spec"), launch, show)
	if err = os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENREVIEW_USER_TOKEN", "secret-never-inherited")
	ctx := context.Background()
	res, err := Plan(ctx, requestPath, routePath, state, binary, "test-user")
	if err != nil || res.State != "planning" || posts != 0 {
		t.Fatalf("start: %+v %v posts=%d", res, err, posts)
	}
	spec, err := os.ReadFile(filepath.Join(root, "spec"))
	if err != nil || !strings.Contains(string(spec), "Check API coverage.") || strings.Contains(string(spec), "test-user") {
		t.Fatal("incorrect skill injection")
	}
	artifact := filepath.Join(tree, ".openreview-planner-"+key.String()+".json")
	bad := draft
	bad.ParentIssue = &domain.WorkPlanAggregateInput{AnalysisID: uuid.New(), Revision: q.ParentIssue.Revision}
	if err = put(artifact, bad); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(ctx, requestPath, routePath, state, binary, "test-user"); err == nil || posts != 0 {
		t.Fatal("forged parent reached API")
	}
	bad = draft
	bad.Items = append([]domain.WorkPlanItemInput(nil), draft.Items...)
	bad.Items[0].Description = "Missing evidence"
	if err = put(artifact, bad); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(ctx, requestPath, routePath, state, binary, "test-user"); err == nil || !strings.Contains(err.Error(), "missing evidence") || posts != 0 {
		t.Fatal("unchecked draft", err)
	}
	if err = put(artifact, draft); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(ctx, requestPath, routePath, state, binary, "test-user"); err == nil {
		t.Fatal("expected uncertain first response")
	}
	if err = os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res, err = Plan(ctx, requestPath, routePath, state, binary, "test-user")
		if err != nil || res.State != "draft" || res.PlanID != planID {
			t.Fatalf("reconcile: %+v %v", res, err)
		}
	}
	if lookups != 1 {
		t.Fatalf("skill snapshot resolved %d times", lookups)
	}
	if posts != 2 {
		t.Fatalf("posts=%d", posts)
	}
	if err = put(filepath.Join(state, key.String(), "skills.json"), fixtureSkill(repository)); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(ctx, requestPath, routePath, state, binary, "test-user"); err == nil || !strings.Contains(err.Error(), "changed after launch") {
		t.Fatal("accepted replacement snapshot", err)
	}
	draft.Items[0].Repository = "evil/repo"
	if validateDraft(draft, q, route) == nil {
		t.Fatal("unregistered repository accepted")
	}
	draft.Items[0].Repository = repository.Repository
	draft.ParentIssue = &domain.WorkPlanAggregateInput{AnalysisID: uuid.New(), Revision: 3}
	if validateDraft(draft, q, route) == nil {
		t.Fatal("unrelated parent accepted")
	}
	draft.ParentIssue = &domain.WorkPlanAggregateInput{AnalysisID: q.ParentIssue.AnalysisID, Revision: q.ParentIssue.Revision + 1}
	if validateDraft(draft, q, route) == nil {
		t.Fatal("different parent revision accepted")
	}
	draft.ParentIssue = nil
	if validateDraft(draft, q, route) == nil {
		t.Fatal("missing parent accepted")
	}
}

func TestLostLaunchDoesNotRetry(t *testing.T) {
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	state := filepath.Join(root, "state")
	tree := filepath.Join(root, "tree")
	os.Mkdir(state, 0700)
	os.Mkdir(tree, 0700)
	repo := Repository{uuid.New(), "team/repo"}
	q := Request{IdempotencyKey: uuid.New(), Requirement: "Requirement text", Repositories: []Repository{repo}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveSkillFixture(w, r) {
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	route := Route{Origin: server.URL, AllowLoopback: true, Tenant: "acme", Run: "run_test", From: "term_test", Worktree: "id:repo::" + tree, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repo}}
	rq, rp := filepath.Join(root, "request"), filepath.Join(root, "route")
	put(rq, q)
	put(rp, route)
	count := filepath.Join(root, "count")
	binary := filepath.Join(root, "orca")
	os.WriteFile(binary, []byte("#!/bin/sh\nprintf x >> '"+count+"'\nexit 1\n"), 0700)
	for i := 0; i < 2; i++ {
		if _, err := Plan(context.Background(), rq, rp, state, binary, "token"); err == nil {
			t.Fatal("expected failure")
		}
	}
	b, _ := os.ReadFile(count)
	if string(b) != "x" {
		t.Fatalf("launched %d times", len(b))
	}
	route.Origin = "http://example.test"
	if err := validRoute(route, q, state); err == nil {
		t.Fatal("insecure origin accepted")
	}
	route.Origin = "https://example.test/path"
	if err := validRoute(route, q, state); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatal("path origin accepted")
	}
}

func TestStrictJSONAndOrigin(t *testing.T) {
	var request Request
	for _, input := range []string{`{"requirement":"a","requirement":"b"}`, `{"unknown":true}`, `{} {}`} {
		if decode([]byte(input), &request) == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}

func TestFollowCancellationAndResume(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	state, tree := filepath.Join(root, "state"), filepath.Join(root, "tree")
	os.Mkdir(state, 0700)
	os.Mkdir(tree, 0700)
	repo := Repository{uuid.New(), "team/repo"}
	q := Request{IdempotencyKey: uuid.New(), Requirement: "Document the API", Repositories: []Repository{repo}}
	wt := "repo::" + tree
	d, _ := domain.NormalizeWorkPlan(domain.WorkPlanDraft{OrcaRunID: "run_fixture", IdempotencyKey: q.IdempotencyKey, Title: "Document API", Requirement: q.Requirement, Concurrency: 1, Items: []domain.WorkPlanItemInput{{Key: "docs", InstallationID: repo.InstallationID, Repository: repo.Repository, Title: "Update documentation", Description: "Describe the API", Scope: "Only docs", AcceptanceCriteria: []string{"Document responses"}}}})
	id := uuid.New()
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSkillFixture(w, r) {
			return
		}
		posts++
		json.NewEncoder(w).Encode(domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: id}, Draft: d})
	}))
	defer server.Close()
	route := Route{Origin: server.URL, AllowLoopback: true, Tenant: "acme", Run: "run_fixture", From: "term_test", Worktree: "id:" + wt, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repo}}
	rq, rp := filepath.Join(root, "request"), filepath.Join(root, "route")
	put(rq, q)
	put(rp, route)
	artifact := filepath.Join(tree, ".openreview-planner-"+q.IdempotencyKey.String()+".json")
	source := filepath.Join(root, "draft")
	put(source, d)
	marker := filepath.Join(root, "launches")
	launch := fmt.Sprintf(`{"ok":true,"result":{"dispatchId":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","workspace":%q,"state":"ready"}}`, wt)
	show := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":"completed","hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":"succeeded"},"projection":{"outcome":"succeeded","evidence":{"durable":true}}}}`, wt)
	running := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":"dispatched","hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":"running"},"projection":{"outcome":"in_progress","evidence":{"durable":true}}}}`, wt)
	ready := filepath.Join(root, "ready")
	binary := filepath.Join(root, "orca")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$2\" = worker-start ]; then printf x >> '%s'; cp '%s' '%s'; printf '%%s' '%s'; elif [ -f '%s' ]; then printf '%%s' '%s'; else printf '%%s' '%s'; fi\n", marker, source, artifact, launch, ready, show, running)
	os.WriteFile(binary, []byte(script), 0700)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if _, err := PlanWithFollow(ctx, rq, rp, state, binary, "token", true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cancellation: %v", err)
	}
	os.WriteFile(ready, []byte("ready"), 0600)
	result, err := PlanWithFollow(context.Background(), rq, rp, state, binary, "token", true)
	if err != nil || result.PlanID != id || posts != 1 {
		t.Fatalf("resume: %+v %v posts=%d", result, err, posts)
	}
	b, _ := os.ReadFile(marker)
	if string(b) != "x" {
		t.Fatalf("duplicate launches: %q", b)
	}
}

func TestArtifactNoSymlinkOrHardLink(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	tree := filepath.Join(root, "tree")
	os.Mkdir(tree, 0700)
	outside := filepath.Join(root, "outside")
	os.WriteFile(outside, []byte("{}"), 0600)
	name := "draft.json"
	if err := os.Symlink(outside, filepath.Join(tree, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := readArtifact(tree, name); err == nil {
		t.Fatal("accepted symlink")
	}
	os.Remove(filepath.Join(tree, name))
	if err := os.Link(outside, filepath.Join(tree, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := readArtifact(tree, name); err == nil {
		t.Fatal("accepted hard link")
	}
	os.Remove(filepath.Join(tree, name))
	alias := filepath.Join(root, "alias")
	os.Symlink(tree, alias)
	if _, err := readArtifact(alias, name); err == nil {
		t.Fatal("accepted symlinked worktree")
	}
}

func TestFollowOneSubmission(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	state, tree := filepath.Join(root, "state"), filepath.Join(root, "tree")
	os.Mkdir(state, 0700)
	os.Mkdir(tree, 0700)
	repo := Repository{uuid.New(), "team/repo"}
	q := Request{IdempotencyKey: uuid.New(), Requirement: "Document the API", Repositories: []Repository{repo}}
	wt := "repo::" + tree
	d, err := domain.NormalizeWorkPlan(domain.WorkPlanDraft{OrcaRunID: "run_fixture", IdempotencyKey: q.IdempotencyKey, Title: "Document API", Requirement: q.Requirement, Concurrency: 1, Items: []domain.WorkPlanItemInput{{Key: "docs", InstallationID: repo.InstallationID, Repository: repo.Repository, Title: "Update documentation", Description: "Describe the API", Scope: "Only docs", AcceptanceCriteria: []string{"Document responses"}}}})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSkillFixture(w, r) {
			return
		}
		posts++
		json.NewEncoder(w).Encode(domain.WorkPlanDetail{WorkPlanSummary: domain.WorkPlanSummary{ID: id}, Draft: d})
	}))
	defer server.Close()
	route := Route{Origin: server.URL, AllowLoopback: true, Tenant: "acme", Run: "run_fixture", From: "term_test", Worktree: "id:" + wt, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repo}}
	rq, rp := filepath.Join(root, "request"), filepath.Join(root, "route")
	put(rq, q)
	put(rp, route)
	artifact := filepath.Join(tree, ".openreview-planner-"+q.IdempotencyKey.String()+".json")
	source := filepath.Join(root, "draft")
	put(source, d)
	marker := filepath.Join(root, "launches")
	launch := fmt.Sprintf(`{"ok":true,"result":{"dispatchId":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","workspace":%q,"state":"ready"}}`, wt)
	show := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":"completed","hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":"succeeded"},"projection":{"outcome":"succeeded","evidence":{"durable":true}}}}`, wt)
	binary := filepath.Join(root, "orca")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$2\" = worker-start ]; then printf x >> '%s'; cp '%s' '%s'; printf '%%s' '%s'; else printf '%%s' '%s'; fi\n", marker, source, artifact, launch, show)
	os.WriteFile(binary, []byte(script), 0700)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := PlanWithFollow(ctx, rq, rp, state, binary, "token", true)
	if err != nil || result.PlanID != id || posts != 1 {
		t.Fatalf("follow: %+v %v posts=%d", result, err, posts)
	}
	b, _ := os.ReadFile(marker)
	if string(b) != "x" {
		t.Fatalf("launches: %q", b)
	}
}

func TestFollowSurfacesWaitAndFailure(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	state, tree := filepath.Join(root, "state"), filepath.Join(root, "tree")
	os.Mkdir(state, 0700)
	os.Mkdir(tree, 0700)
	repo := Repository{uuid.New(), "team/repo"}
	q := Request{IdempotencyKey: uuid.New(), Requirement: "Document the API", Repositories: []Repository{repo}}
	wt := "repo::" + tree
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serveSkillFixture(w, r) {
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	route := Route{Origin: server.URL, AllowLoopback: true, Tenant: "acme", Run: "run_fixture", From: "term_test", Worktree: "id:" + wt, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repo}}
	rq, rp := filepath.Join(root, "request"), filepath.Join(root, "route")
	put(rq, q)
	put(rp, route)
	binary := filepath.Join(root, "orca")
	launch := fmt.Sprintf(`{"ok":true,"result":{"dispatchId":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","workspace":%q,"state":"ready"}}`, wt)
	os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s' '"+launch+"'\n"), 0700)
	if _, err := Plan(context.Background(), rq, rp, state, binary, "token"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status, worker, outcome, wait string
		wantErr                       bool
		wantState                     string
	}{{"dispatched", "running", "in_progress", `{"kind":"operator_input"}`, false, "needs_input"}, {"failed", "failed", "failed", `null`, true, ""}, {"completed", "failed", "unknown", `null`, true, ""}} {
		show := fmt.Sprintf(`{"ok":true,"result":{"dispatch":{"id":"ctx_fixture","taskId":"task_fixture","runId":"run_fixture","status":%q,"hostScope":{"kind":"local"}},"worker":{"dispatchId":"ctx_fixture","worktreeId":%q,"state":%q},"projection":{"outcome":%q,"evidence":{"durable":true}},"observation":{"agentWait":%s}}}`, tc.status, wt, tc.worker, tc.outcome, tc.wait)
		os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s' '"+show+"'\n"), 0700)
		result, err := PlanWithFollow(context.Background(), rq, rp, state, binary, "token", true)
		if (err != nil) != tc.wantErr || result.State != tc.wantState {
			t.Fatalf("state %s: %+v %v", tc.status, result, err)
		}
	}
}
