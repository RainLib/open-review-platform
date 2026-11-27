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
)

func TestAggregateParentMirrorsAndLinksGitHubWithoutCloses(t *testing.T) {
	var currentComment string
	var links, creates, updates int
	var linked []map[string]any
	var child domain.WorkPlanAggregateSource
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			http.Error(w, "expected installation credential", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v3/repos/team/group/issues/42/comments":
			if r.Method == "GET" {
				if currentComment == "" {
					_, _ = w.Write([]byte("[]"))
				} else {
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 11, "body": currentComment}})
				}
				return
			}
			creates++
		case "/api/v3/repos/team/group/issues/comments/11":
			if r.Method != "PATCH" {
				t.Errorf("unexpected comment verb %s", r.Method)
			}
			updates++
		case "/api/v3/repos/team/api/issues/19":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 800, "number": 19, "html_url": child.URL})
			return
		case "/api/v3/repos/team/group/issues/42/sub_issues":
			if r.Method == "GET" {
				if linked == nil {
					_, _ = w.Write([]byte("[]"))
				} else {
					_ = json.NewEncoder(w).Encode(linked)
				}
				return
			}
			var data map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data["replace_parent"] != false || data["sub_issue_id"] != float64(800) {
				t.Errorf("did not explicitly preserve the child's current parent: %+v", data)
				http.Error(w, "invalid link", http.StatusBadRequest)
				return
			}
			links++
			linked = append(linked, map[string]any{"number": 19, "id": 800, "html_url": child.URL})
			_, _ = w.Write([]byte("{}"))
			return
		default:
			t.Errorf("unexpected remote write or read: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var comment map[string]string
		if err := json.NewDecoder(r.Body).Decode(&comment); err != nil || strings.Contains(comment["body"], "Closes #") {
			t.Errorf("bad parent comment: %+v %v", comment, err)
		}
		currentComment = comment["body"]
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()

	coord := func(repo string, number int) domain.WorkPlanAggregateSource {
		r := domain.AggregateRepository{Provider: domain.ProviderGitHub, APIBaseURL: server.URL + "/api/v3", Repository: repo}
		return domain.WorkPlanAggregateSource{AggregateRepository: r, Number: number, URL: r.NativeIssueURL(number)}
	}
	parent := coord("team/group", 42)
	child = coord("team/api", 19)
	publisher := NewHTTP("fixture-token", "")
	publisher.client = server.Client()
	status := domain.WorkPlanAggregateStatus{Parent: parent, Children: []domain.WorkPlanAggregateSource{child}, Comment: domain.InteractionResponse{
		Provider: parent.Provider, APIBaseURL: parent.APIBaseURL, Repository: parent.Repository, ReviewNumber: parent.Number, ResourceKind: "issue",
		Reaction: domain.InteractionReactionNone, Marker: "open-review-platform:aggregate-work-plan:fixture",
	}}
	for i := 1; i <= 2; i++ {
		status.Comment.StatusVersion = i
		status.Comment.Body = fmt.Sprintf("progress %d · [Child](%s)", i, child.URL)
		if err := publisher.PublishWorkPlanAggregateStatus(context.Background(), status); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 || updates != 1 || links != 1 || !strings.Contains(currentComment, "progress 2") {
		t.Fatalf("non-idempotent link/mirror: create=%d update=%d links=%d body=%s", creates, updates, links, currentComment)
	}
}

func TestAggregateParentUsesGitLabRelationAcrossProjects(t *testing.T) {
	var posted bool
	var child domain.WorkPlanAggregateSource
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forge/api/v4/projects/group/aggregate/issues/42/notes":
			if r.Method == "GET" {
				_, _ = w.Write([]byte("[]"))
			} else if r.Method == "POST" {
				_, _ = w.Write([]byte("{}"))
			} else {
				t.Errorf("unexpected issue notes method %s", r.Method)
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		case "/forge/api/v4/projects/group/aggregate/issues/42/links":
			if r.Method == "GET" {
				_, _ = w.Write([]byte("[]"))
				return
			}
			var data map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data["target_project_id"] != child.Repository ||
				data["target_issue_iid"] != float64(child.Number) || data["link_type"] != "relates_to" {
				t.Errorf("incorrect GitLab Issue relation: %+v", data)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			posted = true
			_, _ = w.Write([]byte("{}"))
		default:
			t.Errorf("request left the expected GitLab Issue routes: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	coord := func(repo string, number int) domain.WorkPlanAggregateSource {
		r := domain.AggregateRepository{Provider: domain.ProviderGitLab, APIBaseURL: server.URL + "/forge/api/v4", Repository: repo}
		return domain.WorkPlanAggregateSource{AggregateRepository: r, Number: number, URL: r.NativeIssueURL(number)}
	}
	parent := coord("group/aggregate", 42)
	child = coord("group/api", 19)
	p := NewHTTP("", "fixture-token")
	p.client = server.Client()
	status := domain.WorkPlanAggregateStatus{Parent: parent, Children: []domain.WorkPlanAggregateSource{child}, Comment: domain.InteractionResponse{
		Provider: parent.Provider, APIBaseURL: parent.APIBaseURL, Repository: parent.Repository, ReviewNumber: parent.Number, ResourceKind: "issue",
		Reaction: domain.InteractionReactionNone, Marker: "open-review-platform:aggregate-work-plan:fixture", StatusVersion: 1,
		Body: "A related child Issue at " + child.URL,
	}}
	if err := p.PublishWorkPlanAggregateStatus(context.Background(), status); err != nil || !posted {
		t.Fatalf("GitLab relation missing: posted=%v err=%v", posted, err)
	}
}
