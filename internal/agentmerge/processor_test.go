package agentmerge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type fixtureStore struct {
	target      store.AgentWorkflowTarget
	state, sha  string
	validations int
	revoked     bool
	idle        bool
}

func (s *fixtureStore) ClaimAgentMerge(context.Context, string) (*store.AgentWorkflowTarget, error) {
	if s.idle {
		return nil, store.ErrNoQueuedAgentTask
	}
	return &s.target, nil
}
func (s *fixtureStore) ValidateAgentMergeClaim(context.Context, string, store.AgentWorkflowTarget) error {
	s.validations++
	if s.revoked {
		return errors.New("revoked")
	}
	return nil
}
func (s *fixtureStore) FinishAgentMerge(_ context.Context, _ string, _ store.AgentWorkflowTarget, state, sha string) error {
	s.state, s.sha = state, sha
	return nil
}

type fixtureResolver struct{}

func (fixtureResolver) Resolve(context.Context, domain.ReviewJob) (string, error) {
	return "fixture", nil
}

func TestGitHubExactHeadMergeContract(t *testing.T) {
	for _, scenario := range []string{"ready", "merge", "reconcile", "ambiguous reconcile", "mismatched confirmation", "already merged wrong head", "changed head", "changed base", "wrong repo", "wrong branch", "missing marker", "unprotected", "not strict", "bypass", "ruleset", "requested changes", "other reviewer requested changes", "human changes requested", "missing approval", "pending checks", "revoked", "redirect", "ambiguous merge", "missing merge sha", "foreign credential", "foreign origin"} {
		t.Run(scenario, func(t *testing.T) {
			head, base, merged := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			branch := "agent/fixture"
			digest := sha256.Sum256([]byte(branch))
			marker := "<!-- open-review-agent:" + hex.EncodeToString(digest[:]) + " -->"
			writes := 0
			providerMerged := false
			var backend *fixtureStore
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing installation credential")
				}
				if scenario == "redirect" {
					http.Redirect(w, r, "https://elsewhere.invalid/", http.StatusFound)
					return
				}
				if r.Method == http.MethodPut || (r.URL.Path == "/graphql" && r.Method == http.MethodPost && strings.Contains(r.Header.Get("Content-Type"), "json") && r.ContentLength > 0) {
					if r.Method == http.MethodPut {
						writes++
						if backend.validations != 1 {
							t.Error("merge without revalidation")
						}
						if r.URL.Path != "/repos/team/repo/pulls/19/merge" {
							t.Error(r.URL.Path)
						}
						var v map[string]string
						_ = json.NewDecoder(r.Body).Decode(&v)
						if v["sha"] != head {
							t.Error("missing SHA precondition")
						}
						if scenario == "ambiguous merge" || scenario == "ambiguous reconcile" {
							providerMerged = true
							w.WriteHeader(503)
							return
						}
						if scenario == "missing merge sha" {
							_, _ = w.Write([]byte(`{"merged":true}`))
							return
						}
						providerMerged = true
						_ = json.NewEncoder(w).Encode(map[string]any{"merged": true, "sha": merged})
						return
					}
					var v struct {
						Query string `json:"query"`
					}
					_ = json.NewDecoder(r.Body).Decode(&v)
					if strings.Contains(v.Query, "mutation") {
						writes++
						if backend.validations != 1 {
							t.Error("ready without revalidation")
						}
						_, _ = w.Write([]byte(`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"id":"node","isDraft":false}}}}`))
						return
					}
					decision, status := "APPROVED", "CLEAN"
					if scenario == "requested changes" {
						decision = "CHANGES_REQUESTED"
					}
					if scenario == "missing approval" {
						decision = "REVIEW_REQUIRED"
					}
					if scenario == "pending checks" {
						status = "PENDING"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": map[string]any{"id": "node", "headRefOid": head, "baseRefOid": base, "reviewDecision": decision, "mergeStateStatus": status, "mergeable": "MERGEABLE", "isDraft": false}}})
					return
				}
				switch r.URL.Path {
				case "/repos/team/repo/pulls/19":
					gotHead, gotBase, gotRepo, gotBranch, gotMarker := head, base, "team/repo", branch, marker
					if scenario == "changed head" || scenario == "already merged wrong head" || scenario == "mismatched confirmation" && providerMerged {
						gotHead = strings.Repeat("d", 40)
					}
					if scenario == "changed base" {
						gotBase = strings.Repeat("e", 40)
					}
					if scenario == "wrong repo" {
						gotRepo = "foreign/repo"
					}
					if scenario == "wrong branch" {
						gotBranch = "agent/other"
					}
					if scenario == "missing marker" {
						gotMarker = ""
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 19, "node_id": "node", "state": "open", "body": gotMarker, "draft": scenario == "ready", "merged": providerMerged || scenario == "reconcile" || scenario == "already merged wrong head", "merge_commit_sha": merged, "head": map[string]any{"sha": gotHead, "ref": gotBranch, "repo": map[string]string{"full_name": gotRepo}}, "base": map[string]any{"sha": gotBase, "ref": "main", "repo": map[string]string{"full_name": "team/repo"}}})
				case "/repos/team/repo/branches/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"protected": scenario != "unprotected", "commit": map[string]string{"sha": base}})
				case "/repos/team/repo/branches/main/protection":
					apps := []string{}
					if scenario == "bypass" {
						apps = []string{"app"}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"enforce_admins": map[string]bool{"enabled": true}, "required_status_checks": map[string]any{"strict": scenario != "not strict", "contexts": []string{"CI"}}, "required_pull_request_reviews": map[string]any{"bypass_pull_request_allowances": map[string]any{"users": []string{}, "teams": []string{}, "apps": apps}}})
				case "/repos/team/repo/rulesets":
					if scenario == "ruleset" {
						_, _ = w.Write([]byte(`[{}]`))
					} else {
						_, _ = w.Write([]byte(`[]`))
					}
				case "/repos/team/repo/pulls/19/reviews":
					if scenario == "other reviewer requested changes" {
						_, _ = w.Write([]byte(`[{"id":1,"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T00:00:00Z","user":{"id":7}}]`))
					} else {
						_, _ = w.Write([]byte(`[]`))
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			task, attempt, tenant, installation := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			backend = &fixtureStore{target: store.AgentWorkflowTarget{Task: domain.AgentTask{ID: task, TenantID: tenant, InstallationID: installation, Provider: domain.ProviderGitHub, APIBaseURL: server.URL, Repository: "team/repo", ExecutionBranch: branch, Workflow: domain.AgentWorkflowPolicy{Enabled: true}}, Attempt: domain.AgentTaskAttempt{ID: attempt, TaskID: task, State: "succeeded", BranchName: branch, HeadSHA: head, PullRequestNumber: 19}, Acceptance: domain.AgentTaskAcceptance{TaskID: task, AttemptID: attempt, HeadSHA: head}, Job: domain.ReviewJob{TenantID: tenant, InstallationID: installation, InstallationExternalID: "123", CredentialRef: "github-app", Provider: domain.ProviderGitHub, APIBaseURL: server.URL, Repository: "team/repo", ReviewNumber: 19, BaseRef: "main", BaseSHA: base}}}
			backend.revoked = scenario == "revoked"
			if scenario == "human changes requested" {
				backend.target.Acceptance.Decision = "changes_requested"
			}
			if scenario == "foreign credential" {
				backend.target.Job.CredentialRef = "token"
			}
			trusted := server.URL
			if scenario == "foreign origin" {
				trusted = "https://github.invalid"
			}
			p := Processor{Store: backend, Resolver: fixtureResolver{}, HTTPClient: server.Client(), WorkerID: "fixture", TrustedAPIBase: trusted}
			if worked, err := p.RunOnce(context.Background()); !worked || err != nil {
				t.Fatalf("run: %v %v", worked, err)
			}
			want, wantWrites := "blocked", 0
			switch scenario {
			case "ready":
				want, wantWrites = "ready", 1
			case "merge":
				want, wantWrites = "merged", 1
			case "reconcile":
				want = "merged"
			case "redirect", "revoked":
				want = "retry"
			case "ambiguous merge", "ambiguous reconcile", "mismatched confirmation", "missing merge sha":
				want, wantWrites = "retry", 1
			}
			if backend.state != want || writes != wantWrites {
				t.Fatalf("state=%s writes=%d, want %s/%d", backend.state, writes, want, wantWrites)
			}
			if (want == "merged") != (backend.sha == merged) {
				t.Fatalf("incorrect receipt SHA: %q", backend.sha)
			}
			if scenario == "ambiguous reconcile" {
				if worked, err := p.RunOnce(context.Background()); !worked || err != nil || backend.state != "merged" || backend.sha != merged || writes != 1 {
					t.Fatalf("reconciliation: worked=%v err=%v state=%s sha=%s writes=%d", worked, err, backend.state, backend.sha, writes)
				}
			}
		})
	}
}

func TestIdleClaimDoesNotFinish(t *testing.T) {
	s := &fixtureStore{idle: true}
	p := Processor{Store: s}
	if worked, err := p.RunOnce(context.Background()); worked || err != nil || s.state != "" {
		t.Fatalf("idle: %v %v %q", worked, err, s.state)
	}
}
