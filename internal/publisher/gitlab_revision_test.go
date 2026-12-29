package publisher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
)

func TestResolveGitLabBaseForWebhook(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		label                                  string
		iid                                    int
		state, sha, source, target, diff, base string
		valid                                  bool
	}{
		{"exact", 19, "opened", head, "topic", "master", head, base, true},
		{"stale", 19, "opened", base, "topic", "master", head, base, false},
		{"wrong iid", 20, "opened", head, "topic", "master", head, base, false},
		{"closed", 19, "closed", head, "topic", "master", head, base, false},
		{"wrong branch", 19, "opened", head, "topic", "other", head, base, false},
		{"changed source", 19, "opened", head, "other", "master", head, base, false},
		{"stale diff", 19, "opened", head, "topic", "master", base, base, false},
		{"bad base", 19, "opened", head, "topic", "master", head, "short", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.EscapedPath() != "/lab/api/v4/projects/team%2Fsub%2Ftest/merge_requests/19" {
					t.Errorf("unexpected request %s", r.URL.EscapedPath())
				}
				fmt.Fprintf(w, `{"iid":%d,"state":%q,"sha":%q,"source_branch":%q,"target_branch":%q,"diff_refs":{"base_sha":%q,"head_sha":%q}}`, tc.iid, tc.state, tc.sha, tc.source, tc.target, tc.base, tc.diff)
			}))
			defer server.Close()
			p := NewHTTPWithResolver(tokenResolver{})
			j := domain.ReviewJob{Provider: domain.ProviderGitLab, Repository: "team/sub/test", HeadRef: "topic", BaseRef: "master", HeadSHA: head, ReviewNumber: 19, APIBaseURL: server.URL + "/lab/api/v4"}
			got, err := p.ResolveGitLabBase(context.Background(), j)
			if (err == nil) != tc.valid || (tc.valid && got != base) || (!tc.valid && got != "") {
				t.Errorf("got base %q err %v", got, err)
			}
		})
	}
}

func TestVerifyGitLabIssueReactionWhenDuplicateReturnsNotFound(t *testing.T) {
	for _, tc := range []struct {
		label, response string
		ok              bool
	}{
		{"own", `[{"user":{"id":42},"name":"eyes"}]`, true},
		{"second page", `[{"user":{"id":42},"name":"eyes"}]`, true},
		{"other user", `[{"user":{"id":41},"name":"eyes"}]`, false},
		{"other reaction", `[{"user":{"id":42},"name":"heart"}]`, false},
		{"missing", `[]`, false},
		{"unavailable", "", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v4/user":
					fmt.Fprint(w, `{"id":42}`)
				case "GET /api/v4/projects/acme/demo/issues/9/notes":
					fmt.Fprint(w, "[]")
				case "POST /api/v4/projects/acme/demo/issues/9/notes":
					fmt.Fprint(w, `{"id":1}`)
				case "POST /api/v4/projects/acme/demo/issues/9/award_emoji":
					if r.URL.Query().Get("name") != "eyes" {
						t.Errorf("wrong reaction: %s", r.URL.RawQuery)
					}
					w.WriteHeader(http.StatusNotFound)
				case "GET /api/v4/projects/acme/demo/issues/9/award_emoji":
					if tc.label == "second page" && r.URL.Query().Get("page") != "2" {
						fmt.Fprint(w, "["+strings.Repeat(`{"user":{"id":41},"name":"eyes"},`, 99)+"{}]")
					} else if tc.response == "" {
						w.WriteHeader(http.StatusForbidden)
					} else {
						fmt.Fprint(w, tc.response)
					}
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
			}))
			defer server.Close()
			p := NewHTTPWithResolver(tokenResolver{})
			err := p.PublishProviderIssueAcknowledgement(context.Background(), domain.ProviderIssueAnalysisJob{Provider: domain.ProviderGitLab, APIBaseURL: server.URL + "/api/v4", Repository: "acme/demo", IssueNumber: 9, StableMarker: "test-issue-marker"}, "testing")
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected response: %v", err)
			}
		})
	}
}
