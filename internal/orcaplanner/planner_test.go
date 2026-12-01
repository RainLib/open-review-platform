package orcaplanner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	q := Request{key, "Document the API", []Repository{repository}}
	worktree := "repo::" + tree
	draft := domain.WorkPlanDraft{OrcaRunID: "run_fixture", IdempotencyKey: key, Title: "Document API", Requirement: q.Requirement, Concurrency: 1, Items: []domain.WorkPlanItemInput{{Key: "docs", InstallationID: installation, Repository: repository.Repository, Title: "Update documentation", Description: "Describe the API", Scope: "Only docs", AcceptanceCriteria: []string{"Document responses"}}}}
	draft, err := domain.NormalizeWorkPlan(draft)
	if err != nil {
		t.Fatal(err)
	}
	planID := uuid.New()
	posts := 0
	var first string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	script := fmt.Sprintf("#!/bin/sh\nif [ -n \"$OPENREVIEW_USER_TOKEN\" ]; then exit 7; fi\nif [ \"$2\" = worker-start ]; then printf '%%s' '%s'; else printf '%%s' '%s'; fi\n", launch, show)
	if err = os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENREVIEW_USER_TOKEN", "secret-never-inherited")
	ctx := context.Background()
	res, err := Plan(ctx, requestPath, routePath, state, binary, "test-user")
	if err != nil || res.State != "planning" || posts != 0 {
		t.Fatalf("start: %+v %v posts=%d", res, err, posts)
	}
	artifact := filepath.Join(tree, ".openreview-planner-"+key.String()+".json")
	if err = put(artifact, draft); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res, err = Plan(ctx, requestPath, routePath, state, binary, "test-user")
		if err != nil || res.State != "draft" || res.PlanID != planID {
			t.Fatalf("reconcile: %+v %v", res, err)
		}
	}
	if posts != 2 {
		t.Fatalf("posts=%d", posts)
	}
	draft.Items[0].Repository = "evil/repo"
	if err = put(artifact, draft); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(ctx, requestPath, routePath, state, binary, "test-user"); err == nil || posts != 2 {
		t.Fatal("unregistered repository accepted")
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
	q := Request{uuid.New(), "Requirement text", []Repository{repo}}
	route := Route{Origin: "https://example.test", Tenant: "acme", Run: "run_test", From: "term_test", Worktree: "id:repo::" + tree, WorktreePath: tree, Agent: "codex", Catalog: []Repository{repo}}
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
