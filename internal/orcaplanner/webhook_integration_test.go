package orcaplanner

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/RainLib/open-review-platform/internal/api"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/identity"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type intakeFixtureAuthenticator struct{}

func (intakeFixtureAuthenticator) Authenticate(_ context.Context, r *http.Request) (identity.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer fixture-manager" {
		return identity.Principal{}, errors.New("invalid fixture token")
	}
	return identity.Principal{Subject: "planner"}, nil
}

// The control API, signed admission, aggregate registration, draft and outbox use
// real PostgreSQL. Only the provider and the model-side Orca command are fixtures.
func TestSignedAggregateWebhookThroughPlannerApproval(t *testing.T) {
	dsn := os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL")
	if dsn == "" || os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" {
		t.Skip("requires a migrated disposable PostgreSQL database")
	}
	ctx := t.Context()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	const title, body = "Document the aggregate API", "Show the same response format in the API and web."
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/repos/team/aggregate/issues/42" || r.Header.Get("Authorization") != "Bearer fixture-reader" {
			http.Error(w, "unexpected provider request", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "state": "open", "title": title, "body": body, "labels": []map[string]string{{"name": "openreview:plan"}}})
	}))
	defer provider.Close()
	originalTransport := http.DefaultTransport
	http.DefaultTransport = provider.Client().Transport
	defer func() { http.DefaultTransport = originalTransport }()
	const secret = "fixture-webhook-key"
	tenant, install := uuid.New(), uuid.New()
	slug := "intake-" + tenant.String()[:8]
	catalog := []Repository{{install, "team/api"}, {install, "team/web"}}
	parent := domain.WorkPlanRepoRoute{InstallationID: install, Repository: "team/aggregate"}
	batch := &pgx.Batch{}
	batch.Queue("INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Signed intake fixture')", tenant, slug)
	batch.Queue("INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'planner','owner')", tenant)
	batch.Queue(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state)
		VALUES($1,$2,'github','77','team/*',$3,'fixture','verified')`, install, tenant, provider.URL+"/api/v3")
	group := domain.WorkPlanAggregateGroup{Parent: parent}
	for i, repo := range append([]Repository{{install, parent.Repository}}, catalog...) {
		batch.Queue("INSERT INTO provider_repository_inventory(installation_id,external_id,name) VALUES($1,$2,$3)", install, fmt.Sprint(i+100), repo.Repository)
		if i > 0 {
			group.Members = append(group.Members, domain.WorkPlanRepoRoute{InstallationID: install, Repository: repo.Repository})
		}
	}
	if err := db.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveWorkPlanAggregateGroup(ctx, "planner", slug, group); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_LLM_URL", "https://model.example/v1/chat/completions")
	t.Setenv("OCR_LLM_MODEL", "fixture")
	mux := http.NewServeMux()
	api.New(s, intakeFixtureAuthenticator{}, secret, "").Register(mux)
	control := httptest.NewServer(mux)
	defer control.Close()
	payload, err := json.Marshal(map[string]any{"action": "opened", "installation": map[string]int{"id": 77},
		"repository": map[string]string{"full_name": parent.Repository, "clone_url": provider.URL + "/" + parent.Repository + ".git"},
		"issue": map[string]any{"number": 42, "state": "open", "title": title, "body": body, "labels": []string{},
			"user": map[string]string{"login": "employee", "type": "User"}}})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	deliveryID := uuid.NewString()
	var analysisID uuid.UUID
	for attempt := range 2 {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, control.URL+"/v1/webhooks/github", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-GitHub-Delivery", deliveryID)
		request.Header.Set("X-GitHub-Event", "issues")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var admission struct {
			JobID     uuid.UUID `json:"job_id"`
			Duplicate bool      `json:"duplicate"`
		}
		err = json.NewDecoder(response.Body).Decode(&admission)
		response.Body.Close()
		if response.StatusCode != http.StatusAccepted || err != nil || admission.Duplicate != (attempt > 0) ||
			(attempt == 0 && admission.JobID == uuid.Nil) {
			t.Fatalf("signed delivery attempt %d: HTTP %d, receipt=%+v err=%v", attempt, response.StatusCode, admission, err)
		}
		if attempt == 0 {
			analysisID = admission.JobID
		}
	}
	retained, err := s.GetProviderIssueAnalysis(ctx, "planner", slug, analysisID)
	if err != nil || retained.Revision != 1 || retained.Body == nil || *retained.Body != body || len(retained.Labels) != 0 {
		t.Fatalf("signed Issue retention: %+v err=%v", retained, err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	originalHome := intakeHome
	intakeHome = func() (string, error) { return root, nil }
	defer func() { intakeHome = originalHome }()
	tree, state := filepath.Join(root, "tree"), filepath.Join(root, "state")
	for _, dir := range []string{tree, state} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	source := IntakeSource{Provider: domain.ProviderGitHub, APIBaseURL: provider.URL + "/api/v3", Repository: parent.Repository, InstallationID: install, PlannerLabel: "openreview:plan", BatchSize: 10}
	worktree := "fixture::" + tree
	route := Route{Origin: control.URL, Tenant: slug, Run: "run_fixture", From: "term_fixture", Agent: "codex", Worktree: "id:" + worktree, WorktreePath: tree, Catalog: catalog, AllowLoopback: true}
	request, err := requestFor(route, retained)
	if err != nil {
		t.Fatal(err)
	}
	draft := domain.WorkPlanDraft{IdempotencyKey: request.IdempotencyKey, OrcaRunID: route.Run, ParentIssue: request.ParentIssue, Title: title, Requirement: request.Requirement, Concurrency: 2}
	for _, repo := range catalog {
		draft.Items = append(draft.Items, domain.WorkPlanItemInput{Key: filepath.Base(repo.Repository), Handling: "triage", InstallationID: install, Repository: repo.Repository,
			Title: title, Description: body, Scope: "Update README examples", AcceptanceCriteria: []string{"Check the documented response"}})
	}
	rec := receipt{Dispatch: "ctx_fixture", Task: "task_fixture", Run: route.Run, Workspace: worktree, State: "ready"}
	var obs plannerObservation
	obs.Dispatch.ID, obs.Dispatch.TaskID, obs.Dispatch.RunID, obs.Dispatch.Status, obs.Dispatch.HostScope.Kind = rec.Dispatch, rec.Task, rec.Run, "completed", "local"
	obs.Worker.DispatchID, obs.Worker.WorktreeID, obs.Worker.State = rec.Dispatch, worktree, "succeeded"
	obs.Projection.Outcome, obs.Projection.Evidence.Durable = "succeeded", true
	for name, data := range map[string]any{"source.json": source, "route.json": route, "draft.json": draft,
		"launch.json": map[string]any{"ok": true, "result": rec}, "show.json": map[string]any{"ok": true, "result": obs}} {
		if err := put(filepath.Join(root, name), data); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(root, "orca")
	script := `#!/bin/sh
set -eu
cd "$(dirname "$0")"
if [ "$2" = worker-start ]; then
  cp draft.json tree/.openreview-planner-` + request.IdempotencyKey.String() + `.json
  cat launch.json
else
  cat show.json
fi
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var events []IntakeEvent
	for range 2 {
		err := IntakeOnce(ctx, filepath.Join(root, "source.json"), filepath.Join(root, "route.json"), state, binary, "fixture-manager", "fixture-reader", func(e IntakeEvent) error {
			events = append(events, e)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 1 || events[0].State != "draft" || events[0].AnalysisID != analysisID || events[0].PlanID == uuid.Nil {
		t.Fatalf("unexpected intake deliveries: %+v", events)
	}
	plan, err := s.GetWorkPlan(ctx, "planner", slug, events[0].PlanID)
	if err != nil || plan.State != "draft" || plan.AggregateSource == nil || plan.AggregateSource.URL != provider.URL+"/team/aggregate/issues/42" || len(plan.Items) != 2 {
		t.Fatalf("stored draft state=%s parent=%+v items=%d err=%v", plan.State, plan.AggregateSource, len(plan.Items), err)
	}
	countPublications := func() int {
		t.Helper()
		var count int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM outbox_messages o JOIN work_plan_items i ON i.id=o.aggregate_id WHERE i.plan_id=$1 AND o.topic=$2`, plan.ID, domain.WorkPlanIssueTopic).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := countPublications(); count != 0 {
		t.Fatalf("unapproved draft enqueued %d child Issues", count)
	}
	approval, err := json.Marshal(domain.WorkPlanApproval{Revision: plan.Revision, PlanSHA: plan.PlanSHA})
	if err != nil {
		t.Fatal(err)
	}
	approve, err := http.NewRequestWithContext(ctx, http.MethodPost, control.URL+"/v1/tenants/"+slug+"/work-plans/"+plan.ID.String()+"/approve", bytes.NewReader(approval))
	if err != nil {
		t.Fatal(err)
	}
	approve.Header.Set("Content-Type", "application/json")
	approve.Header.Set("Authorization", "Bearer fixture-manager")
	response, err := http.DefaultClient.Do(approve)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("approve through the public management endpoint: HTTP %d", response.StatusCode)
	}
	if count := countPublications(); count != 2 {
		t.Fatalf("approved draft enqueued %d child Issues", count)
	}
}
