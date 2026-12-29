package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/agentmerge"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type mergeFixtureTransport func(*http.Request) (*http.Response, error)

func (f mergeFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type mergeFixtureCredential struct{}

func (mergeFixtureCredential) Resolve(_ context.Context, job domain.ReviewJob) (string, error) {
	if job.Provider == domain.ProviderGitLab && strings.HasPrefix(job.CredentialRef, "secret://provider/gitlab-oauth/") {
		return "gitlab-fixture", nil
	}
	if job.InstallationExternalID != "12345" || job.CredentialRef != "github-app" {
		return "", fmt.Errorf("unexpected GitHub installation from the store")
	}
	return "isolated-merge-fixture", nil
}

func TestGovernedGitHubMergeWriterWithPostgres(t *testing.T) {
	t.Run("manual", func(t *testing.T) { testGitHubMergeWriter(t, false) })
	t.Run("rules", func(t *testing.T) { testGitHubMergeWriter(t, true) })
}

func testGitHubMergeWriter(t *testing.T, automatic bool) {
	fixture := store.WithGovernedGitHubMerge
	if automatic {
		fixture = func(t *testing.T, check func(*store.PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
			store.WithRuleMerge(t, domain.ProviderGitHub, check)
		}
	}
	fixture(t, func(db *store.PostgresStore, tenant string, task domain.AgentTask, review domain.InboundEvent) {
		ctx := t.Context()
		for _, unrelated := range []store.AgentMergeScope{
			{GitHubAPIBase: "https://another.github.example/api/v3"},
			{GitLabAPIBase: "https://gitlab.example/api/v4", GitLabRepositories: []string{task.Repository}},
		} {
			if _, err := db.ClaimAgentMerge(ctx, "unrelated-worker", unrelated); !errors.Is(err, store.ErrNoQueuedAgentTask) {
				t.Fatalf("another origin consumed the GitHub task: %v", err)
			}
		}
		repo := "/repos/" + task.Repository
		pull := repo + "/pulls/" + strconv.Itoa(review.ReviewNumber)
		providerCommit := strings.Repeat("f", 40)
		marker := fmt.Sprintf("<!-- open-review-agent:%x -->", sha256.Sum256([]byte(review.HeadRef)))
		merged, mutations := false, 0
		transport := mergeFixtureTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "api.github.com" || req.Header.Get("Authorization") != "Bearer isolated-merge-fixture" {
				return nil, fmt.Errorf("unexpected origin or identity")
			}
			var body any
			switch req.Method + " " + req.URL.Path {
			case "GET " + pull:
				ref := func(name, sha string) map[string]any {
					return map[string]any{"ref": name, "sha": sha, "repo": map[string]any{"id": 42, "full_name": task.Repository}}
				}
				body = map[string]any{"node_id": "fixture-pr", "number": review.ReviewNumber, "state": "open",
					"body": marker, "draft": false, "merged": merged, "merge_commit_sha": providerCommit,
					"head": ref(review.HeadRef, review.HeadSHA), "base": ref(review.BaseRef, review.BaseSHA)}
			case "GET " + repo + "/branches/" + review.BaseRef:
				body = map[string]any{"protected": true, "commit": map[string]string{"sha": review.BaseSHA}}
			case "GET " + repo + "/branches/" + review.BaseRef + "/protection":
				body = map[string]any{"enforce_admins": map[string]bool{"enabled": true},
					"required_status_checks":        map[string]any{"strict": true, "contexts": []string{"CI / tests"}},
					"required_pull_request_reviews": nil}
			case "GET " + repo + "/rulesets", "GET " + pull + "/reviews":
				body = []any{}
			case "POST /graphql":
				body = map[string]any{"data": map[string]any{"node": map[string]any{"id": "fixture-pr", "headRefOid": review.HeadSHA,
					"baseRefOid": review.BaseSHA, "isDraft": false, "reviewDecision": nil, "mergeStateStatus": "CLEAN", "mergeable": "MERGEABLE"}}}
			case "PUT " + pull + "/merge":
				var payload struct{ SHA string }
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.SHA != review.HeadSHA || merged {
					return nil, fmt.Errorf("unexpected merge payload or repeated mutation")
				}
				mutations++
				merged = true
				body = map[string]any{"merged": true, "sha": providerCommit}
			default:
				return nil, fmt.Errorf("unhandled fixture request %s %s", req.Method, req.URL.Path)
			}
			response, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(response)))}, nil
		})
		worker := agentmerge.Processor{Store: db, Resolver: mergeFixtureCredential{}, WorkerID: "isolated-merge",
			TrustedAPIBase: "https://api.github.com", HTTPClient: &http.Client{Transport: transport}}
		if automatic {
			if worked, e := worker.PreviewOnce(t.Context()); e != nil || !worked || mutations != 0 {
				t.Fatalf("auto preview mutated or failed: %v", e)
			}
			view, e := db.GetAgentTask(t.Context(), "owner", tenant, task.ID)
			if e != nil || view.Automation == nil || view.Automation.Merge == nil || view.Automation.Merge.Risk == nil || view.Automation.Merge.Risk.Level != "low" || view.Automation.Merge.ApprovedBy != "" {
				t.Fatalf("read-only risk preview: %+v %v", view.Automation, e)
			}
		} else {
			approvePreview(t, db, tenant, task, worker, func() int { return mutations })
		}
		worked, err := worker.RunOnce(ctx)
		if err != nil || !worked || mutations != 1 {
			t.Fatalf("governed provider merge: worked=%v mutations=%d err=%v", worked, mutations, err)
		}
		view, err := db.GetAgentTask(ctx, "owner", tenant, task.ID)
		if err != nil || view.Merge == nil || view.Acceptance == nil || view.Merge.State != "merged" || view.Merge.ProviderSHA != providerCommit ||
			view.Merge.HeadSHA != review.HeadSHA || view.Acceptance.State != "accepted" || view.Acceptance.DecidedBy != "agent:low-risk-merge" {
			t.Fatalf("missing provider result or requirement acceptance: %+v %+v %v", view.Merge, view.Acceptance, err)
		}
		if automatic && !view.Automation.Merge.RuleGrant {
			t.Fatal("missing rule attribution")
		}
		checkMergeMetrics(t, db, tenant, task, providerCommit)
		if worked, err := worker.RunOnce(ctx); err != nil || worked || mutations != 1 {
			t.Fatalf("completed merge processed again: %v %v", worked, err)
		}
	})
}

func approvePreview(t *testing.T, db *store.PostgresStore, tenant string, task domain.AgentTask, worker agentmerge.Processor, writes func() int) {
	t.Helper()
	ctx := t.Context()
	if worked, e := worker.PreviewOnce(ctx); e != nil || !worked || writes() != 0 {
		t.Fatal("preview mutated or failed", e, worked, writes())
	}
	d, e := db.GetAgentTask(ctx, "owner", tenant, task.ID)
	if e != nil || d.Automation == nil || d.Automation.Merge == nil || d.Automation.Merge.Outcome != "eligible" || d.Merge != nil {
		t.Fatal("expected a read-only preview", d.Automation, d.Merge, e)
	}
	if d.Task.Flow == nil || d.Task.Flow.Action != "merge" {
		t.Fatalf("missing approval in task queue: %+v", d.Task.Flow)
	}
	g := d.Automation.Merge
	cmd := domain.SessionAction{Action: "approve_merge", PermitID: g.ID, Digest: g.Digest, RequestID: uuid.New(), Revision: d.Task.Revision}
	if _, e = db.ManageAgentSession(ctx, "reviewer", tenant, task.ID, cmd); !errors.Is(e, store.ErrForbidden) {
		t.Fatal("reviewer approved merge", e)
	}
	wrong := cmd
	wrong.Digest = strings.Repeat("c", 40)
	if _, e = db.ManageAgentSession(ctx, "owner", tenant, task.ID, wrong); !errors.Is(e, store.ErrConflict) {
		t.Fatal("wrong head", e)
	}
	if _, e = db.ManageAgentSession(ctx, "owner", tenant, task.ID, cmd); e != nil {
		t.Fatal("approve", e)
	}
	d, e = db.GetAgentTask(ctx, "owner", tenant, task.ID)
	if e != nil || d.Task.Flow == nil || d.Task.Flow.Action != "" {
		t.Fatalf("already authorized action still pending: %+v %v", d.Task.Flow, e)
	}
}

func TestGovernedGitLabMergeWriterWithPostgres(t *testing.T) {
	t.Run("manual", func(t *testing.T) { testGitLabMergeWriter(t, false) })
	t.Run("rules", func(t *testing.T) { testGitLabMergeWriter(t, true) })
}

func testGitLabMergeWriter(t *testing.T, automatic bool) {
	fixture := store.WithGovernedGitLabMerge
	if automatic {
		fixture = func(t *testing.T, check func(*store.PostgresStore, string, domain.AgentTask, domain.InboundEvent)) {
			store.WithRuleMerge(t, domain.ProviderGitLab, check)
		}
	}
	fixture(t, func(db *store.PostgresStore, tenant string, task domain.AgentTask, r domain.InboundEvent) {
		writes := 0
		marker := fmt.Sprintf("<!-- open-review-agent:%x -->", sha256.Sum256([]byte(r.HeadRef)))
		transport := mergeFixtureTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "gitlab.example" || req.Header.Get("Authorization") != "Bearer gitlab-fixture" {
				t.Fatal("wrong origin")
			}
			var body string
			switch req.Method + " " + strings.TrimPrefix(req.URL.Path, "/api/v4") {
			case "GET /version":
				body = `{"version":"fixture"}`
			case "GET /projects/team/repo":
				body = `{"id":42,"path_with_namespace":"team/repo","merge_method":"ff","only_allow_merge_if_pipeline_succeeds":true,"allow_merge_on_skipped_pipeline":false,"only_allow_merge_if_all_status_checks_passed":true,"only_allow_merge_if_all_discussions_are_resolved":true,"merge_trains_enabled":false,"permissions":{"project_access":{"access_level":30,"member_role_id":null},"group_access":null}}`
			case "GET /user":
				body = `{"is_admin":false}`
			case "GET /projects/42/repository/branches/main":
				body = fmt.Sprintf(`{"name":"main","protected":true,"commit":{"id":%q}}`, r.BaseSHA)
			case "GET /projects/42/protected_branches":
				body = `[{"name":"main","allow_force_push":false,"code_owner_approval_required":false,"merge_access_levels":[{"access_level":30}],"push_access_levels":[{"access_level":0}]}]`
			case "GET /projects/42/merge_requests/19/approvals":
				body = `{"approved":true,"approvals_required":1,"approvals_left":0,"approval_rules_left":[],"invalid_approvers_rules":[]}`
			case "GET /projects/42/merge_requests/19/approval_state":
				body = `{"approval_rules_overwritten":false,"rules":[{"rule_type":"regular","approvals_required":1,"approved":true,"contains_hidden_groups":false,"overridden":false}]}`
			case "GET /projects/42/merge_requests/19/reviewers":
				body = `[{"user":{"id":1},"state":"approved"}]`
			case "GET /projects/42/merge_requests/19":
				state := "opened"
				if writes > 0 {
					state = "merged"
				}
				body = fmt.Sprintf(`{"iid":19,"project_id":42,"source_project_id":42,"target_project_id":42,"source_branch":%q,"target_branch":"main","sha":%q,"state":%q,"description":%q,"draft":false,"detailed_merge_status":"mergeable","squash":false,"diff_refs":{"head_sha":%q,"base_sha":%q,"start_sha":%q},"diverged_commits_count":0,"head_pipeline":{"project_id":42,"status":"success","sha":%q}}`, r.HeadRef, r.HeadSHA, state, marker, r.HeadSHA, r.BaseSHA, r.BaseSHA, r.HeadSHA)
			case "PUT /projects/42/merge_requests/19/merge":
				var payload struct{ SHA string }
				if json.NewDecoder(req.Body).Decode(&payload) != nil || payload.SHA != r.HeadSHA {
					t.Fatal("missing head")
				}
				writes++
				return nil, io.ErrUnexpectedEOF // lost reply after provider commit
			default:
				t.Fatalf("unexpected call %v", req.URL)
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		worker := agentmerge.Processor{Store: db, WorkerID: "lab", Resolver: mergeFixtureCredential{}, TrustedGitLabVersion: "fixture", TrustedGitLabAPIBase: task.APIBaseURL, TrustedGitLabProjectIDs: map[string]int64{task.Repository: 42}, HTTPClient: &http.Client{Transport: transport}}
		if automatic {
			if worked, e := worker.PreviewOnce(t.Context()); e != nil || !worked || writes != 0 {
				t.Fatalf("auto preview mutated or failed: %v", e)
			}
			view, e := db.GetAgentTask(t.Context(), "owner", tenant, task.ID)
			if e != nil || view.Automation == nil || view.Automation.Merge == nil || view.Automation.Merge.Risk == nil || view.Automation.Merge.Risk.Level != "low" || view.Automation.Merge.ApprovedBy != "" {
				t.Fatalf("read-only risk preview: %+v %v", view.Automation, e)
			}
		} else {
			approvePreview(t, db, tenant, task, worker, func() int { return writes })
		}
		if worked, e := worker.RunOnce(t.Context()); e != nil || !worked || writes != 1 {
			t.Fatalf("merge %v %v %d", worked, e, writes)
		}
		d, e := db.GetAgentTask(t.Context(), "owner", tenant, task.ID)
		if e != nil || d.Merge == nil || d.Merge.State != "merged" || d.Merge.ProviderSHA != r.HeadSHA || d.Acceptance.State != "accepted" {
			t.Fatal("missing merge receipt", d.Merge, e)
		}
		if automatic && !d.Automation.Merge.RuleGrant {
			t.Fatal("missing rule attribution")
		}
		checkMergeMetrics(t, db, tenant, task, r.HeadSHA)
		if worked, e := worker.RunOnce(t.Context()); e != nil || worked || writes != 1 {
			t.Fatal("merge replayed")
		}
	})
}

// Check both providers against the actual managed merge ledger. Registering
// an external revert should affect metrics without invoking the writer.
func checkMergeMetrics(t *testing.T, db *store.PostgresStore, tenant string, task domain.AgentTask, commit string) {
	t.Helper()
	type entry struct {
		AttemptID uuid.UUID `json:"attempt_id"`
		API       string    `json:"api_base_url"`
		Commit    string    `json:"provider_sha"`
		Revert    string    `json:"revert_sha"`
	}
	read := func(reverted int) entry {
		t.Helper()
		v, err := db.OrcaOperations(t.Context(), "owner", tenant, store.OperationsCommand{Action: "delivery"})
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			Delivery struct {
				Merged, Reverted int
				Merges           []entry
			}
		}
		if err = json.Unmarshal(v.(json.RawMessage), &report); err != nil || report.Delivery.Merged != 1 || report.Delivery.Reverted != reverted || len(report.Delivery.Merges) != 1 {
			t.Fatalf("invalid merge report %+v %v", report, err)
		}
		return report.Delivery.Merges[0]
	}
	item := read(0)
	if item.Commit != commit || item.API != task.APIBaseURL || item.Revert != "" {
		t.Fatalf("wrong instance or SHA %+v", item)
	}
	cmd := store.OperationsCommand{Action: "record_revert", ID: item.AttemptID, Subject: strings.Repeat("d", 40), Fingerprint: strings.Repeat("e", 40), Reason: "fixture revert"}
	if _, err := db.OrcaOperations(t.Context(), "owner", tenant, cmd); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale head: %v", err)
	}
	cmd.Fingerprint = commit
	if _, err := db.OrcaOperations(t.Context(), "owner", tenant, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OrcaOperations(t.Context(), "owner", tenant, cmd); !errors.Is(err, store.ErrConflict) {
		t.Fatal("duplicate revert", err)
	}
	if read(1).Revert != cmd.Subject {
		t.Fatal("revert missing")
	}
}
