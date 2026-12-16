package agentmerge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func TestGitLabMergeContract(t *testing.T) {
	for _, scenario := range []string{"managed release", "missing release", "version drift", "fast forward", "squash", "draft ready", "reconcile squash", "ambiguous reconcile", "different project", "wrong pinned project", "foreign source", "changed head", "changed base", "missing marker", "stale diff", "unprotected", "wildcard", "direct push allowed", "admin", "unknown admin", "group admin", "custom role", "unknown custom role", "untrusted origin", "disabled provider", "global token", "bad job head", "bad job ref", "required approval", "approval satisfied", "unapproved rule", "missing approvals", "missing codeowner rule", "unknown rule", "requested changes", "missing reviewer state", "ci pending", "ci failure", "stale pipeline", "not mergeable", "missing extension", "revoked", "redirect"} {
		t.Run(scenario, func(t *testing.T) {
			head, base, squash := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			branch := "agent/work"
			digest := sha256.Sum256([]byte(branch))
			marker := "<!-- open-review-agent:" + hex.EncodeToString(digest[:]) + " -->"
			writes, graphWrites := 0, 0
			providerMerged := scenario == "reconcile squash"
			var backend *fixtureStore
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing scoped OAuth token")
				}
				if scenario == "redirect" {
					http.Redirect(w, r, "https://elsewhere.invalid", http.StatusFound)
					return
				}
				if r.Method == http.MethodPut {
					writes++
					if backend.validations != 1 || r.URL.Path != "/api/v4/projects/42/merge_requests/19/merge" {
						t.Error("merge without matching validation")
					}
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if len(body) != 2 || body["sha"] != head || body["should_remove_source_branch"] != false {
						t.Error("missing SHA guard")
					}
					providerMerged = true
					if scenario == "ambiguous reconcile" {
						w.WriteHeader(503)
						return
					}
					_, _ = w.Write([]byte(`{}`))
					return
				}
				if r.Method == http.MethodPost {
					graphWrites++
					if backend.validations != 1 || r.URL.Path != "/api/graphql" {
						t.Error("invalid ready mutation")
					}
					var body struct {
						Query     string            `json:"query"`
						Variables map[string]string `json:"variables"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					if !strings.Contains(body.Query, "mergeRequestSetDraft") || strings.Contains(body.Query, "title") || body.Variables["project"] != "team/repo" || body.Variables["iid"] != "19" {
						t.Error("unsafe ready mutation")
					}
					_, _ = w.Write([]byte(`{"data":{"mergeRequestSetDraft":{"errors":[],"mergeRequest":{"iid":"19","draft":false}}}}`))
					return
				}
				switch r.URL.Path {
				case "/api/v4/version":
					_, _ = w.Write([]byte(`{"version":"fixture"}`))
				case "/api/v4/projects/team/repo":
					path := "team/repo"
					if scenario == "different project" {
						path = "team/other"
					}
					level := 30
					if scenario == "group admin" {
						level = 40
					}
					project := map[string]any{"id": 42, "path_with_namespace": path, "merge_method": "ff", "only_allow_merge_if_pipeline_succeeds": true, "allow_merge_on_skipped_pipeline": false, "only_allow_merge_if_all_status_checks_passed": true, "only_allow_merge_if_all_discussions_are_resolved": true, "merge_trains_enabled": false, "permissions": map[string]any{"project_access": nil, "group_access": map[string]any{"access_level": level, "member_role_id": nil}}}
					if scenario == "custom role" {
						project["permissions"] = map[string]any{"project_access": nil, "group_access": map[string]int{"access_level": 30, "member_role_id": 77}}
					}
					if scenario == "unknown custom role" {
						project["permissions"] = map[string]any{"project_access": nil, "group_access": map[string]int{"access_level": 30}}
					}
					if scenario == "missing extension" {
						delete(project, "only_allow_merge_if_all_status_checks_passed")
					}
					_ = json.NewEncoder(w).Encode(project)
				case "/api/v4/user":
					if scenario == "unknown admin" {
						_, _ = w.Write([]byte(`{}`))
					} else {
						_ = json.NewEncoder(w).Encode(map[string]bool{"is_admin": scenario == "admin"})
					}
				case "/api/v4/projects/42/merge_requests/19":
					srcID, gotHead, gotBase, gotDesc, diffHead := 42, head, base, marker, head
					if scenario == "foreign source" {
						srcID = 55
					}
					if scenario == "changed head" {
						gotHead = strings.Repeat("d", 40)
					}
					if scenario == "changed base" {
						gotBase = strings.Repeat("d", 40)
					}
					if scenario == "stale diff" {
						diffHead = strings.Repeat("d", 40)
					}
					if scenario == "missing marker" {
						gotDesc = ""
					}
					state, detail, pipeline, pipeHead := "opened", "mergeable", "success", head
					if scenario == "draft ready" {
						detail = "draft_status"
					}
					if scenario == "ci pending" {
						pipeline = "running"
					}
					if scenario == "ci failure" {
						pipeline = "failed"
					}
					if scenario == "stale pipeline" {
						pipeHead = strings.Repeat("d", 40)
					}
					if scenario == "not mergeable" {
						detail = "need_rebase"
					}
					if providerMerged {
						state = "merged"
					}
					isSquash := scenario == "squash" || scenario == "reconcile squash"
					mr := map[string]any{"iid": 19, "project_id": 42, "source_project_id": srcID, "target_project_id": 42, "source_branch": branch, "target_branch": "main", "sha": gotHead, "state": state, "description": gotDesc, "draft": scenario == "draft ready" && graphWrites == 0, "detailed_merge_status": detail, "squash": isSquash, "merge_commit_sha": nil, "squash_commit_sha": nil, "diff_refs": map[string]string{"head_sha": diffHead, "start_sha": gotBase, "base_sha": gotBase}, "diverged_commits_count": 0, "head_pipeline": map[string]any{"project_id": 42, "sha": pipeHead, "status": pipeline}}
					if isSquash && providerMerged {
						mr["squash_commit_sha"] = squash
					}
					_ = json.NewEncoder(w).Encode(mr)
				case "/api/v4/projects/42/repository/branches/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "protected": scenario != "unprotected", "commit": map[string]string{"id": base}})
				case "/api/v4/projects/42/protected_branches":
					name := "main"
					if scenario == "wildcard" {
						name = "*"
					}
					push := 0
					if scenario == "direct push allowed" {
						push = 30
					}
					_ = json.NewEncoder(w).Encode([]any{map[string]any{"name": name, "allow_force_push": false, "code_owner_approval_required": scenario == "missing codeowner rule", "merge_access_levels": []any{map[string]int{"access_level": 30}}, "push_access_levels": []any{map[string]int{"access_level": push}}}})
				case "/api/v4/projects/42/merge_requests/19/reviewers":
					switch scenario {
					case "requested changes":
						_, _ = w.Write([]byte(`[{"user":{"id":2},"state":"requested_changes"}]`))
					case "missing reviewer state":
						_, _ = w.Write([]byte(`[{"user":{"id":2}}]`))
					default:
						_, _ = w.Write([]byte(`[]`))
					}
				case "/api/v4/projects/42/merge_requests/19/approvals":
					approved, left := true, 0
					if scenario == "required approval" {
						approved, left = false, 1
					}
					a := map[string]any{"approved": approved, "approvals_required": left, "approvals_left": left, "approval_rules_left": []any{}, "invalid_approvers_rules": []any{}}
					if scenario == "approval satisfied" {
						a["approvals_required"] = 1
					}
					if scenario == "missing approvals" {
						delete(a, "approvals_required")
					}
					_ = json.NewEncoder(w).Encode(a)
				case "/api/v4/projects/42/merge_requests/19/approval_state":
					rules := []any{}
					if scenario == "approval satisfied" {
						rules = []any{map[string]any{"rule_type": "regular", "approvals_required": 1, "approved": true, "contains_hidden_groups": false, "overridden": false}}
					}
					if scenario == "unapproved rule" {
						rules = []any{map[string]any{"rule_type": "regular", "approvals_required": 1, "approved": false, "contains_hidden_groups": false, "overridden": false}}
					}
					if scenario == "unknown rule" {
						rules = []any{map[string]any{"rule_type": "security_policy", "approvals_required": 0, "approved": true, "contains_hidden_groups": false, "overridden": false}}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"approval_rules_overwritten": false, "rules": rules})
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			task, attempt, tenant, installation := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			api := server.URL + "/api/v4"
			backend = &fixtureStore{target: store.AgentWorkflowTarget{Task: domain.AgentTask{ID: task, TenantID: tenant, InstallationID: installation, Provider: domain.ProviderGitLab, APIBaseURL: api, Repository: "team/repo", ExecutionBranch: branch, Workflow: domain.AgentWorkflowPolicy{Enabled: true}}, Attempt: domain.AgentTaskAttempt{ID: attempt, TaskID: task, State: "succeeded", BranchName: branch, HeadSHA: head, PullRequestNumber: 19}, Acceptance: domain.AgentTaskAcceptance{TaskID: task, AttemptID: attempt, HeadSHA: head}, Job: domain.ReviewJob{TenantID: tenant, InstallationID: installation, InstallationExternalID: "scope", CredentialRef: "secret://provider/gitlab-oauth/" + uuid.NewString(), Provider: domain.ProviderGitLab, APIBaseURL: api, Repository: "team/repo", ReviewNumber: 19, BaseRef: "main", BaseSHA: base, HeadRef: branch, HeadSHA: head}}}
			backend.target.RepositoryID = "42"
			backend.target.MergeAction = "eligible"
			if scenario == "draft ready" {
				backend.target.MergeAction = "draft"
			}
			if scenario == "global token" {
				backend.target.Job.CredentialRef = "gitlab-token"
			}
			if scenario == "bad job head" {
				backend.target.Job.HeadSHA = strings.Repeat("d", 40)
			}
			if scenario == "bad job ref" {
				backend.target.Job.HeadRef = "agent/other"
			}
			backend.revoked = scenario == "revoked"
			trusted := api
			if scenario == "untrusted origin" {
				trusted = "https://gitlab.invalid/api/v4"
			}
			if scenario == "disabled provider" {
				trusted = ""
			}
			projectID := int64(42)
			if scenario == "wrong pinned project" {
				projectID = 99
			}
			p := Processor{TrustedGitLabVersion: "fixture", Store: backend, Resolver: fixtureResolver{}, HTTPClient: server.Client(), WorkerID: "fixture", TrustedGitLabAPIBase: trusted, TrustedGitLabProjectIDs: map[string]int64{"team/repo": projectID}}
			if scenario == "version drift" {
				p.TrustedGitLabVersion = "different"
			}
			if scenario == "managed release" || scenario == "missing release" {
				backend.target.Job.CredentialRef = "bot:" + backend.target.Job.InstallationID.String()
				if scenario == "managed release" {
					p.Resolver = releaseResolver{}
				}
			}
			if worked, err := p.RunOnce(context.Background()); !worked || err != nil {
				t.Fatalf("run: %v %v", worked, err)
			}
			want, receipt, n, g := "needs_attention", "", 0, 0
			switch scenario {
			case "managed release", "fast forward", "approval satisfied":
				want, receipt, n = "merged", head, 1
			case "squash":
				want, receipt, n = "merged", squash, 1
			case "reconcile squash":
				want, receipt = "merged", squash
			case "draft ready":
				want, g = "ready", 1
			case "required approval", "unapproved rule", "ci pending":
				want = "ready"
			case "revoked", "redirect":
				want = "retry"
			case "ambiguous reconcile":
				want, receipt, n = "merged", head, 1
			}
			if backend.state != want || backend.sha != receipt || writes != n || graphWrites != g {
				t.Fatalf("state=%s sha=%s writes=%d graphql=%d, want %s %s %d %d", backend.state, backend.sha, writes, graphWrites, want, receipt, n, g)
			}
			if scenario == "ambiguous reconcile" {
				if worked, err := p.RunOnce(context.Background()); !worked || err != nil || backend.state != "merged" || backend.sha != head || writes != 1 {
					t.Fatalf("reconcile %v %v %+v", worked, err, backend)
				}
			}
		})
	}
}
