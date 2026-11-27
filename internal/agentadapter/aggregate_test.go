package agentadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestAggregateWorkspaceOneCLIVerifiesAndPublishesExactGitHubDrafts(t *testing.T) {
	for _, scenario := range []string{"verified", "joint_check_failed", "checkpoint_denied"} {
		t.Run(scenario, func(t *testing.T) {
			testAggregateWorkspaceExecution(t, scenario)
		})
	}
}

func testAggregateWorkspaceExecution(t *testing.T, scenario string) {
	const token, title, body = "fixture-token", "Document the shared value", "Both children must use the same value."
	keys := []string{"api", "web"}
	root := t.TempDir()
	bare, base := map[string]string{}, map[string]string{}
	if err := os.Mkdir(filepath.Join(root, "team"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		bare[k] = filepath.Join(root, "team", k+".git")
		seed := filepath.Join(root, "seed-"+k)
		runGitFixture(t, "init", "--bare", "-q", bare[k])
		runGitFixture(t, "init", "-q", seed)
		if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("baseline "+k+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGitFixture(t, "-C", seed, "add", "README.md")
		runGitFixture(t, "-C", seed, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "baseline")
		runGitFixture(t, "-C", seed, "push", "-q", bare[k], "HEAD:main")
		runGitFixture(t, "--git-dir="+bare[k], "symbolic-ref", "HEAD", "refs/heads/main")
		base[k] = strings.TrimSpace(runGitFixture(t, "-C", seed, "rev-parse", "HEAD"))
	}
	var drafts, calls, joint atomic.Int32
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("request used an unexpected credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		for n, k := range keys {
			prefix := "/api/v3/repos/team/" + k
			switch r.URL.Path {
			case prefix + "/issues/19":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": "open", "title": title, "body": body, "labels": []string{}})
				return
			case prefix + "/pulls":
				if r.Method == "GET" {
					_, _ = w.Write([]byte("[]"))
					return
				}
				var req struct {
					Body, Head, Base string
					Draft            bool
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Draft || req.Head != "agent/"+k || req.Base != "main" ||
					!strings.Contains(req.Body, server.URL+"/team/aggregate/issues/42") ||
					!strings.Contains(req.Body, server.URL+"/team/"+k+"/issues/19") ||
					!strings.Contains(req.Body, "Joint verification receipt") || strings.Contains(req.Body, "Closes") {
					t.Errorf("bad repository Draft: %+v %v", req, err)
					http.Error(w, "incorrect Draft input", http.StatusBadRequest)
					return
				}
				head, err := exec.Command("git", "--git-dir="+bare[k], "rev-parse", "refs/heads/"+req.Head).Output()
				if err != nil || joint.Load() != 1 {
					t.Errorf("Draft requested without a verified pushed commit: %v", err)
					http.Error(w, "missing commit evidence", http.StatusConflict)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"html_url": fmt.Sprintf("%s/team/%s/pull/%d", server.URL, k, 7+n),
					"body": req.Body, "number": 7 + n, "draft": true, "state": "open",
					"head": map[string]any{"ref": req.Head, "sha": strings.TrimSpace(string(head)), "repo": map[string]string{"full_name": "team/" + k}},
					"base": map[string]string{"ref": "main"}})
				drafts.Add(1)
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	git := filepath.Join(root, "fixture-git")
	rewrite := "url.file://" + root + "/.insteadOf=" + server.URL + "/"
	wrapper := "#!/bin/sh\nset -eu\ncase \" $* \" in *\" --filter=blob:none \"*) exec git -c '" + rewrite +
		"' clone --no-checkout \"${10}\" \"${11}\";; esac\nexec git -c '" + rewrite + "' \"$@\"\n"
	if err := os.WriteFile(git, []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "fixture-cli")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nset -eu\nprintf 'aligned\\n' >> api/README.md\nprintf 'aligned\\n' >> web/README.md\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	apiBase := server.URL + "/api/v3"
	parent := domain.AggregateRepository{Provider: domain.ProviderGitHub, APIBaseURL: apiBase, Repository: "team/aggregate"}
	binding := domain.AgentAggregateBinding{PlanID: uuid.New(), PlanSHA: strings.Repeat("1", 64),
		Parent: domain.WorkPlanAggregateSource{AggregateRepository: parent, Number: 42, URL: parent.NativeIssueURL(42)}}
	profile := testVerificationProfile()
	profile.Provider, profile.APIBaseURL, profile.Repository = parent.Provider, apiBase, parent.Repository
	profile.CriterionReportRequired = false
	aggregateProfile := AggregateProfile{VerificationProfile: profile}
	var profiles []VerificationProfile
	for i, key := range keys {
		child := domain.AggregateRepository{Provider: parent.Provider, APIBaseURL: apiBase, Repository: "team/" + key}
		binding.Members = append(binding.Members, domain.AgentAggregateMember{AggregateRepository: child, Key: key, TaskID: uuid.New(),
			BaseSHA: base[key], PlanID: uuid.New(), PlanRevision: 1, PlanSHA: strings.Repeat(fmt.Sprint(i+2), 64), IssueURL: child.NativeIssueURL(19)})
		aggregateProfile.Members = append(aggregateProfile.Members, child)
		memberProfile := profile
		memberProfile.Repository = child.Repository
		profiles = append(profiles, memberProfile)
	}
	profilePath := filepath.Join(t.TempDir(), "aggregate.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "entries": []AggregateProfile{aggregateProfile}})
	if err := os.WriteFile(profilePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	coordinator, err := OpenAggregateCoordinator(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := NewExecutorIdentityPool(10002, 2)
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot, _ := filepath.EvalSymlinks(t.TempDir())
	const criterion = "Both repositories use the aligned value"
	p := Pipeline{
		WorkspaceRoot: workspaceRoot, Aggregate: coordinator, GitBinary: git, GitHubToken: token, GitHubCloneBaseURL: server.URL,
		HTTPClient: server.Client(), ExecutorKind: "codex", AllowedPaths: []string{"README.md"},
		CodeModelBroker:      ModelBrokerConfig{APIBaseURL: "https://model.example.test/v1", APIKey: "fixture", Model: "fixture"},
		ExecutorIdentityPool: pool, DockerSandbox: &DockerSandboxConfig{ImageID: profile.ImageID, AdapterHost: "fixture", InternalNetwork: "fixture", WorkspaceVolume: "fixture"},
		VerificationProfileFile: writeVerificationCatalog(t, profiles),
		aggregateAgent: func(ctx context.Context, dir string, s Submission) error {
			if calls.Add(1) != 1 || !strings.Contains(s.Plan.Summary, "api/") || !strings.Contains(s.Plan.Summary, "web/") {
				return fmt.Errorf("one CLI must receive both approved plans")
			}
			cmd := exec.CommandContext(ctx, cli)
			cmd.Dir = dir
			return cmd.Run()
		},
	}
	tested := make(map[string]string)
	p.verifyCommand = func(ctx context.Context, dir string, profile VerificationProfile) (VerificationEvidence, error) {
		result := VerificationEvidence{ProfileSHA256: strings.Repeat("a", 64), OutputSHA256: strings.Repeat("b", 64), OutputBytes: 8}
		if profile.Repository == parent.Repository {
			joint.Add(1)
			for _, k := range keys {
				path := filepath.Join(dir, k)
				data, err := os.ReadFile(filepath.Join(path, "README.md"))
				if err != nil || string(data) != "baseline "+k+"\naligned\n" {
					return result, fmt.Errorf("joint verifier did not receive both edits")
				}
				head, err := p.git(ctx, path, noGitCredential, "rev-parse", "HEAD")
				if err != nil {
					return result, err
				}
				tested[k] = strings.TrimSpace(head)
			}
			if scenario == "joint_check_failed" {
				return result, fmt.Errorf("simulated joint verification failure")
			}
		} else {
			result.Criteria = []domain.AgentCriterionResult{{Criterion: criterion, Status: "passed", Evidence: "Fixture README passes"}}
		}
		return result, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	results := make([]ExecutionResult, len(keys))
	receipts := make([]PublicationCheckpoint, len(keys))
	failures := make([]error, len(keys))
	var wg sync.WaitGroup
	for i, member := range binding.Members {
		wg.Add(1)
		go func(i int, member domain.AgentAggregateMember) {
			defer wg.Done()
			var s Submission
			b := binding
			b.Role = member.Key
			s.Task.Aggregate = &b
			s.AttemptID = uuid.NewString()
			s.Task.Provider, s.Task.APIBaseURL, s.Task.Repository = member.Provider, member.APIBaseURL, member.Repository
			s.Task.ExecutorProfile, s.Task.OriginKind, s.Task.OriginNumber = "codex", "issue", 19
			s.Task.OriginRevision = domain.AgentIssueRevision(member.Provider, member.APIBaseURL, member.Repository, 19, title, body)
			s.Task.SourceBaseRef, s.Task.SourceBaseSHA, s.Task.BranchName = "main", member.BaseSHA, "agent/"+member.Key
			s.Plan.SHA256, s.Plan.Revision, s.Plan.Summary, s.Plan.AcceptanceCriteria = member.PlanSHA, member.PlanRevision, "Align the documented value in "+member.Key, []string{criterion}
			s.Limits.DeadlineAt = time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
			s.Limits.Workflow = domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxTaskAttempts: 2, RequiredChecks: []string{"ci"}}
			guard := context.WithValue(ctx, publicationLeaseGuardKey{}, publicationLeaseGuard(func(context.Context, string) error { return nil }))
			guard = context.WithValue(guard, publicationCheckpointKey{}, publicationCheckpointRecorder(func(_ context.Context, c PublicationCheckpoint) error {
				if scenario == "checkpoint_denied" && member.Key == "web" {
					return fmt.Errorf("simulated control plane checkpoint rejection")
				}
				receipts[i] = c
				return nil
			}))
			results[i], failures[i] = p.Execute(guard, "group-fixture-"+member.Key, s)
		}(i, member)
	}
	wg.Wait()
	if calls.Load() != 1 || joint.Load() != 1 {
		t.Fatalf("shared run counts cli=%d joint=%d errors=%+v", calls.Load(), joint.Load(), failures)
	}
	if scenario != "verified" {
		if failures[0] == nil || failures[1] == nil || drafts.Load() != 0 {
			t.Fatalf("group release failed but published a Draft: %+v %d", failures, drafts.Load())
		}
		for _, k := range keys {
			if err := exec.Command("git", "--git-dir="+bare[k], "show-ref", "--verify", "refs/heads/agent/"+k).Run(); err == nil {
				t.Fatalf("failed group pushed %s", k)
			}
		}
		return
	}
	if failures[0] != nil || failures[1] != nil || drafts.Load() != 2 || receipts[0].AggregateProof == nil || receipts[1].AggregateProof == nil ||
		receipts[0].AggregateProof.SHA256() != receipts[1].AggregateProof.SHA256() {
		t.Fatalf("group delivery did not produce two Drafts with one proof: %+v %d %+v", failures, drafts.Load(), receipts)
	}
	for i, k := range keys {
		remote := strings.TrimSpace(runGitFixture(t, "--git-dir="+bare[k], "rev-parse", "refs/heads/agent/"+k))
		if remote != tested[k] || remote != results[i].HeadSHA || remote != receipts[0].AggregateProof.Heads[i].HeadSHA {
			t.Fatalf("joint check, checkpoint and remote heads for %s differ: %s %s %+v", k, tested[k], remote, receipts[0].AggregateProof.Heads[i])
		}
	}
}
