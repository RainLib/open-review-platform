package agenttasksource

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestScanIssuesUsesScopedPages(t *testing.T) {
	for _, provider := range []domain.Provider{"github", "gitlab"} {
		t.Run(string(provider), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != "GET" || q.Get("page") != "3" || q.Get("per_page") != "20" || q.Get("state") != "all" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("wrong request")
				}
				if provider == "github" {
					if r.URL.Path != "/repos/org/test/issues" || q.Get("since") == "" {
						t.Error(r.URL)
					}
					fmt.Fprint(w, `[{"number":1,"title":"skip","user":{"type":"User","login":"me"},"pull_request":{},"state":"open","updated_at":"2026-12-10T10:00:00Z"},{"number":4,"assignees":[{"id":42}],"title":"Issue","state":"closed","user":{"type":"User","login":"me"},"labels":[{"name":"cloud"}],"updated_at":"2026-12-10T10:00:00Z"}]`)
				} else {
					if r.URL.EscapedPath() != "/api/v4/projects/org%2Ftest/issues" || q.Get("updated_after") == "" {
						t.Error(r.URL)
					}
					fmt.Fprint(w, `[{"iid":4,"assignee":{"id":42},"title":"Issue","state":"closed","author":{"username":"me"},"labels":["cloud"],"updated_at":"2026-12-10T10:00:00Z"}]`)
				}
			}))
			defer server.Close()
			base := server.URL
			if provider == "gitlab" {
				base += "/api/v4"
			}
			s := domain.IssueScan{ID: uuid.New(), ReviewJob: domain.ReviewJob{Provider: provider, APIBaseURL: base, InstallationExternalID: "42", Repository: "org/test"}, Page: 3, Since: time.Now()}
			r := Resolver{Resolver: staticResolver("fixture"), HTTPClient: server.Client()}
			events, more, err := r.ScanIssues(t.Context(), s)
			if err != nil || more || len(events) != 1 || len(events[0].AssigneeIDs) != 1 || events[0].AssigneeIDs[0] != "42" || events[0].IssueNumber != 4 || !events[0].Valid() || events[0].Action != "closed" || len(events[0].Labels) != 1 || events[0].Labels[0] != "cloud" || events[0].ScanClaimID != s.ID {
				t.Fatal(events, more, err)
			}
		})
	}
}

func TestPlannerParentChecksCurrentLabelAndState(t *testing.T) {
	for _, tc := range []struct {
		state, label string
		ok           bool
	}{{"open", "plan", true}, {"closed", "plan", false}, {"open", "other", false}} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/repos/org/test/issues/4" {
				t.Error("unexpected request")
			}
			fmt.Fprintf(w, `{"number":4,"state":%q,"labels":[{"name":%q}],"title":"Parent","body":"scope"}`, tc.state, tc.label)
		}))
		j := domain.ReviewJob{Provider: "github", APIBaseURL: server.URL, Repository: "org/test", ReviewNumber: 4}
		rev := domain.AgentIssueRevision(j.Provider, j.APIBaseURL, j.Repository, 4, "Parent", "scope")
		r := Resolver{Resolver: staticResolver("fixture"), HTTPClient: server.Client()}
		err := r.CheckPlannerParent(t.Context(), j, rev, "plan")
		server.Close()
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
