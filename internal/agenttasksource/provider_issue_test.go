package agenttasksource

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestNativeIssueSourceAndDeliveryAreIndependentlyBound(t *testing.T) {
	const repository, number = "team/project", 42
	const title, body = "Retry loses state", "Expected: one durable result after a worker restart."
	sha := strings.Repeat("a", 40)
	var edits, checkouts atomic.Int32
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer read-only-fixture" {
			t.Errorf("unexpected provider request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		route := r.URL.EscapedPath()
		switch {
		case route == "/api/v3/repos/team/project/issues/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title": title, "body": body, "number": number, "state": "open",
				"repository_url": "https://" + r.Host + "/api/v3/repos/" + repository,
			})
		case route == "/api/v3/repos/team/project":
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": "main", "full_name": repository})
		case route == "/api/v3/repos/team/project/commits/main":
			checkouts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha})
		case route == "/first/api/v4/projects/team%2Fproject/issues/42" || route == "/second/api/v4/projects/team%2Fproject/issues/42":
			issue := map[string]any{"title": title, "description": body, "iid": number, "state": "opened", "labels": []string{"agent:implement"}}
			if strings.HasPrefix(route, "/second/") {
				switch edits.Load() {
				case 1:
					issue["description"] = "The Issue was edited after admission."
				case 2:
					issue["state"] = "closed"
				case 3:
					issue["iid"] = 43
				case 4:
					issue["labels"] = []string{}
				}
			}
			_ = json.NewEncoder(w).Encode(issue)
		case strings.HasSuffix(route, "/api/v4/projects/team%2Fproject"):
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": "trunk", "path_with_namespace": repository})
		case strings.HasSuffix(route, "/api/v4/projects/team%2Fproject/repository/branches/trunk"):
			checkouts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": sha}})
		default:
			t.Errorf("unexpected provider path %s", route)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fixture.Close()

	ctx := context.Background()
	r := Resolver{Resolver: staticResolver("read-only-fixture"), HTTPClient: fixture.Client()}
	var tasks []domain.AgentTask
	seen := map[string]bool{}
	for _, instance := range []struct {
		provider       domain.Provider
		prefix, branch string
		kind           identity.NativeDeliveryKind
	}{
		{domain.ProviderGitHub, "/api/v3", "main", identity.GitHubPullRequest},
		{domain.ProviderGitLab, "/first/api/v4", "trunk", identity.GitLabMergeRequest},
		{domain.ProviderGitLab, "/second/api/v4", "trunk", identity.GitLabMergeRequest},
	} {
		id := uuid.New()
		task := domain.AgentTask{ID: id, Provider: instance.provider, APIBaseURL: fixture.URL + instance.prefix, Repository: repository, OriginKind: "issue", OriginNumber: number, ExecutionBranch: "agent/" + id.String()}
		task.OriginRevision = domain.AgentIssueRevision(task.Provider, task.APIBaseURL, repository, number, title, body)
		if seen[task.OriginRevision] {
			t.Fatalf("Issue revision collided across instances: %s", task.OriginRevision)
		}
		seen[task.OriginRevision] = true
		snapshot, err := r.Resolve(ctx, domain.AgentTaskSourceTarget{Task: task, InstallationExternalID: "77", CredentialRef: "fixture-only"})
		if err != nil || snapshot.Issue == nil || snapshot.Issue.Revision != task.OriginRevision ||
			snapshot.BaseSHA != sha || snapshot.BaseRef != instance.branch || snapshot.TargetBranch != instance.branch {
			t.Fatalf("%s snapshot=%#v, err=%v", instance.prefix, snapshot, err)
		}
		task.SourceBaseRef, task.SourceBaseSHA = snapshot.BaseRef, snapshot.BaseSHA
		delivery, err := identity.DeliveryTargetForIssue(task)
		if err != nil || delivery.Kind != instance.kind || delivery.SourceBranch != task.ExecutionBranch || delivery.TargetBranch != instance.branch || delivery.ValidateFor(task) != nil {
			t.Fatalf("%s delivery=%#v, err=%v", instance.prefix, delivery, err)
		}
		for _, change := range []func(*identity.NativeDeliveryTarget){
			func(d *identity.NativeDeliveryTarget) { d.APIBaseURL += "/another-instance" },
			func(d *identity.NativeDeliveryTarget) { d.Repository = "team/fork" },
			func(d *identity.NativeDeliveryTarget) { d.Provider = domain.Provider("other") },
			func(d *identity.NativeDeliveryTarget) { d.Kind = "issue" },
			func(d *identity.NativeDeliveryTarget) { d.SourceBranch = "agent/another-task" },
			func(d *identity.NativeDeliveryTarget) { d.TargetBranch = "release" },
		} {
			altered := delivery
			change(&altered)
			if altered.ValidateFor(task) == nil {
				t.Fatalf("non-native target passed: %#v", altered)
			}
		}
		tasks = append(tasks, task)
	}
	for _, revision := range []string{tasks[0].OriginRevision, tasks[1].OriginRevision} {
		foreign := tasks[2]
		foreign.OriginRevision = revision
		if err := r.VerifyOrigin(ctx, foreign, "read-only-fixture"); !errors.Is(err, ErrIssueSourceStale) {
			t.Fatalf("read of identical Issue on a different platform or instance passed: %v", err)
		}
	}
	for _, change := range []int32{1, 2, 3, 4} {
		edits.Store(change)
		task := tasks[2]
		if change == 4 {
			task.OriginRevision = domain.AgentAutomaticIssueRevision(task.Provider, task.APIBaseURL, repository, number, title, body, []string{"agent:implement"})
		}
		_, err := r.Resolve(ctx, domain.AgentTaskSourceTarget{Task: task, InstallationExternalID: "77", CredentialRef: "fixture-only"})
		if !errors.Is(err, ErrIssueSourceStale) || checkouts.Load() != 3 {
			t.Fatalf("changed Issue (%d) reached base capture: %v, checkouts=%d", change, err, checkouts.Load())
		}
		if err := r.VerifyOrigin(ctx, task, "read-only-fixture"); !errors.Is(err, ErrIssueSourceStale) {
			t.Fatalf("changed Issue (%d) passed execution/publication reread: %v", change, err)
		}
	}
}

func TestNativeIssueRevisionRejectsAmbiguousTitleAndLabelFields(t *testing.T) {
	scope := identity.RepositoryIdentity{Provider: domain.ProviderGitLab, APIBaseURL: "https://gitlab.example/api/v4", Repository: "team/project"}
	source := identity.IssueSource{RepositoryIdentity: scope, Number: 42}
	source.Revision = domain.AgentIssueRevision(scope.Provider, scope.APIBaseURL, scope.Repository, source.Number, "First line", "Second line\nBody")
	if !source.MatchesContent("First line", "Second line\nBody", nil) || source.MatchesContent("First line\nSecond line", "Body", nil) {
		t.Fatal("only the Issue body may contain revision field separators")
	}
	labels := []string{"agent:implement", "bug"}
	source.Revision = domain.AgentAutomaticIssueRevision(scope.Provider, scope.APIBaseURL, scope.Repository, source.Number, "Issue", "Body", labels)
	if !source.MatchesContent("Issue", "Body", labels) || source.MatchesContent("Issue", "Body", []string{"agent:implement\nbug"}) {
		t.Fatal("automatic revision must verify its exact labels")
	}
}
