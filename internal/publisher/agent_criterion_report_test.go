package publisher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type criterionSnapshotFixture struct {
	messageSnapshotReader
	job    domain.ReviewJob
	taskID uuid.UUID
}

func (f criterionSnapshotFixture) AgentCriterionReviewForJob(_ context.Context, job domain.ReviewJob) (*domain.AgentCriterionReviewSummary, error) {
	if job != f.job {
		return nil, fmt.Errorf("wrong review job")
	}
	return &domain.AgentCriterionReviewSummary{TaskID: f.taskID, Results: []string{"passed", "failed", domain.AgentCriterionMissingEvidence}}, nil
}

func TestAgentCriterionEvidenceLivesInPRMRReportNotInAProviderApproval(t *testing.T) {
	for _, provider := range []domain.Provider{domain.ProviderGitHub, domain.ProviderGitLab} {
		for _, scenario := range []string{"exact", "wrong change", "old head"} {
			t.Run(string(provider)+"/"+scenario, func(t *testing.T) {
				job := domain.ReviewJob{ID: uuid.New(), TenantSlug: "team", Provider: provider, Repository: "team/repo", ReviewNumber: 19, HeadRef: "agent/change", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40)}
				number, head := job.ReviewNumber, job.HeadSHA
				if scenario == "wrong change" {
					number++
				}
				if scenario == "old head" {
					head = strings.Repeat("c", 40)
				}
				path, thread := "/repos/team/repo/pulls/19", "/repos/team/repo/issues/19/comments"
				meta := map[string]any{"number": number, "head": map[string]string{"sha": head}, "state": "open", "body": "## Acceptance mapping\nAuthor says all passed"}
				inlinePath := path + "/reviews"
				if provider == domain.ProviderGitLab {
					path = "/api/v4/projects/team%2Frepo/merge_requests/19"
					thread, inlinePath = path+"/notes", path+"/discussions"
					meta = map[string]any{"iid": number, "sha": head, "state": "opened", "description": "## Acceptance mapping\nAuthor says all passed"}
				}
				summary := make(chan string, 1)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					route := r.URL.EscapedPath()
					if r.Method == http.MethodGet && route == path {
						_ = json.NewEncoder(w).Encode(meta)
						return
					}
					if scenario != "exact" {
						t.Errorf("stale/wrong review reached %s %s", r.Method, route)
						http.NotFound(w, r)
						return
					}
					switch {
					case r.Method == http.MethodGet && (route == thread || strings.HasPrefix(route, path+"/")):
						fmt.Fprint(w, `[]`)
					case r.Method == http.MethodPost && route == inlinePath:
						var payload struct {
							Event    string `json:"event"`
							CommitID string `json:"commit_id"`
							Position struct {
								HeadSHA string `json:"head_sha"`
							}
						}
						if err := json.NewDecoder(r.Body).Decode(&payload); err != nil ||
							(provider == domain.ProviderGitHub && (payload.Event != "COMMENT" || payload.CommitID != head)) ||
							(provider == domain.ProviderGitLab && payload.Position.HeadSHA != head) {
							t.Errorf("technical finding was not a same-SHA advisory comment: %+v %v", payload, err)
						}
					case r.Method == http.MethodPost && route == thread:
						var payload struct{ Body string }
						if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
							t.Error(err)
						}
						summary <- payload.Body
					default:
						t.Errorf("unexpected provider action %s %s", r.Method, route)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				job.APIBaseURL = server.URL
				if provider == domain.ProviderGitLab {
					job.APIBaseURL += "/api/v4"
				}
				fixture := criterionSnapshotFixture{job: job, taskID: uuid.New()}
				p := NewHTTPWithResolverAndSnapshotsAndConsoleURL(tokenResolver{}, fixture, "https://review.example.test")
				p.client = server.Client()
				findings := []domain.Finding{{Path: "worker.go", StartLine: 3, EndLine: 3, Severity: "high", Category: "correctness", Body: "Code finding"}}
				receipts, err := p.PublishWithReceipts(context.Background(), job, ReviewResult{Gate: EvaluateMergeGate(findings, "high"), Findings: findings})
				if scenario != "exact" {
					if err == nil || len(receipts) != 0 {
						t.Fatalf("wrong/stale review published evidence: %v %v", receipts, err)
					}
					return
				}
				if err != nil || len(receipts) != 2 {
					t.Fatalf("expected one finding and one summary receipt: %v %v", receipts, err)
				}
				select {
				case body := <-summary:
					for _, expected := range []string{"Review gate failed", "Agent original acceptance evidence", job.HeadSHA, "| 1 | Passed |", "| 2 | Failed |", "| 3 | Missing evidence", "not provider CI, human acceptance, or platform approval", "https://review.example.test/team/agent-work?task=" + fixture.taskID.String(), "declared by the author"} {
						if !strings.Contains(body, expected) {
							t.Errorf("report missing %q: %s", expected, body)
						}
					}
				default:
					t.Fatal("missing summary comment/note")
				}
			})
		}
	}
}
