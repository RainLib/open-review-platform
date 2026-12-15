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
)

type mergeFixtureTransport func(*http.Request) (*http.Response, error)

func (f mergeFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type mergeFixtureCredential struct{}

func (mergeFixtureCredential) Resolve(_ context.Context, job domain.ReviewJob) (string, error) {
	if job.InstallationExternalID != "12345" || job.CredentialRef != "github-app" {
		return "", fmt.Errorf("unexpected GitHub installation from the store")
	}
	return "isolated-merge-fixture", nil
}

func TestGovernedGitHubMergeWriterWithPostgres(t *testing.T) {
	store.WithGovernedGitHubMerge(t, func(db *store.PostgresStore, tenant string, task domain.AgentTask, review domain.InboundEvent) {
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
					return map[string]any{"ref": name, "sha": sha, "repo": map[string]string{"full_name": task.Repository}}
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
		worked, err := worker.RunOnce(ctx)
		if err != nil || !worked || mutations != 1 {
			t.Fatalf("governed provider merge: worked=%v mutations=%d err=%v", worked, mutations, err)
		}
		view, err := db.GetAgentTask(ctx, "owner", tenant, task.ID)
		if err != nil || view.Merge == nil || view.Acceptance == nil || view.Merge.State != "merged" || view.Merge.ProviderSHA != providerCommit ||
			view.Merge.HeadSHA != review.HeadSHA || view.Acceptance.State != "accepted" || view.Acceptance.DecidedBy != "agent:low-risk-merge" {
			t.Fatalf("missing provider result or requirement acceptance: %+v %+v %v", view.Merge, view.Acceptance, err)
		}
		if worked, err := worker.RunOnce(ctx); err != nil || worked || mutations != 1 {
			t.Fatalf("completed merge processed again: %v %v", worked, err)
		}
	})
}
