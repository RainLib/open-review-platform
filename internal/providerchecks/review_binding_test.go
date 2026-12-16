package providerchecks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
)

func TestGitHubPRCIRequiresProviderAssociationAndAnIndependentApp(t *testing.T) {
	for _, scenario := range []string{"exact", "other PR", "other repo", "old PR head", "wrong target", "commit-only", "own app", "own status name", "old run"} {
		t.Run(scenario, func(t *testing.T) {
			old := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected provider mutation: %s", r.Method)
				}
				switch r.URL.Path {
				case "/repos/team/repo/commits/" + testSHA + "/check-runs":
					name, repo, runHead, prHead, baseRef := "Test", "team/repo", testSHA, testSHA, "main"
					number, app := 19, 22
					switch scenario {
					case "other PR":
						number++
					case "other repo":
						repo = "other/repo"
					case "old PR head":
						prHead = old
					case "wrong target":
						baseRef = "release"
					case "own app":
						app = 11
					case "own status name":
						name = domain.OpenReviewAnalysisCheckName
					case "old run":
						runHead = old
					}
					if scenario == "commit-only" {
						fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
						return
					}
					fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"name":%q,"head_sha":%q,"status":"completed","conclusion":"success","app":{"id":%d},"pull_requests":[{"number":%d,"url":"http://%s/repos/%s/pulls/%d","head":{"sha":%q,"ref":"agent/change"},"base":{"ref":%q}}]}]}`, name, runHead, app, number, r.Host, repo, number, prHead, baseRef)
				case "/repos/team/repo/commits/" + testSHA + "/status":
					fmt.Fprintf(w, `{"sha":%q,"total_count":1,"statuses":[{"context":"CI status","state":"success"}]}`, testSHA)
				default:
					t.Errorf("unexpected provider route: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := Client{Resolver: testResolver{"fixture"}, HTTPClient: server.Client(), AllowInsecureHTTP: true, OwnGitHubAppID: 11}
			job := domain.ReviewJob{Provider: domain.ProviderGitHub, APIBaseURL: server.URL, Repository: "team/repo", HeadSHA: testSHA, ReviewNumber: 19, HeadRef: "agent/change", BaseRef: "main"}
			assertCIReviewBinding(t, client, job, scenario == "exact", scenario == "old run")
		})
	}
}

func TestGitLabMRCICountsOnlyMatchingJobsNotThePipelineOrOwnStatus(t *testing.T) {
	for _, scenario := range []string{"exact", "old only", "other MR", "old job", "unbound job", "other pipeline", "own status"} {
		t.Run(scenario, func(t *testing.T) {
			old := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected provider mutation: %s", r.Method)
				}
				switch r.URL.EscapedPath() {
				case "/gitlab/api/v4/projects/team%2Frepo/merge_requests/19/pipelines":
					if scenario == "old only" {
						fmt.Fprintf(w, `[{"id":30,"sha":%q,"status":"success"}]`, old)
						return
					}
					iid := 19
					if scenario == "other MR" {
						iid++
					}
					fmt.Fprintf(w, `[{"id":30,"sha":%q,"status":"success"},{"id":31,"sha":%q,"ref":"refs/merge-requests/%d/head","status":"success"}]`, old, testSHA, iid)
				case "/gitlab/api/v4/projects/team%2Frepo/pipelines/31/jobs":
					name, jobSHA, pipelineID := "Test", testSHA, 31
					switch scenario {
					case "old job":
						jobSHA = old
					case "unbound job":
						jobSHA = ""
					case "other pipeline":
						pipelineID++
					case "own status":
						name = domain.OpenReviewAnalysisCheckName
					}
					fmt.Fprintf(w, `[{"id":500,"name":%q,"status":"success","pipeline":{"id":%d,"sha":%q}}]`, name, pipelineID, jobSHA)
				default:
					t.Errorf("read outside the exact MR and current pipeline: %s", r.URL.EscapedPath())
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := Client{Resolver: testResolver{"fixture"}, HTTPClient: server.Client(), AllowInsecureHTTP: true}
			job := domain.ReviewJob{Provider: domain.ProviderGitLab, APIBaseURL: server.URL + "/gitlab/api/v4", Repository: "team/repo", HeadSHA: testSHA, ReviewNumber: 19, HeadRef: "agent/change"}
			assertCIReviewBinding(t, client, job, scenario == "exact", scenario == "other MR" || scenario == "old job" || scenario == "other pipeline")
		})
	}
}

func assertCIReviewBinding(t *testing.T, client Client, job domain.ReviewJob, wantReady, wantErr bool) {
	t.Helper()
	snapshot, err := client.Fetch(context.Background(), job)
	if (err != nil) != wantErr {
		t.Fatalf("provider observation = %+v, err = %v", snapshot, err)
	}
	if ready, reason := domain.AgentChecksReady(snapshot, domain.AgentWorkflowPolicy{RequiredChecks: []string{"Test"}}, job.HeadSHA, job.ReviewNumber); ready != wantReady {
		t.Fatalf("CI readiness = %v (%s), checks = %+v", ready, reason, snapshot.Checks)
	}
}
