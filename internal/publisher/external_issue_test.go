package publisher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func testExternalIssuePublication(provider domain.Provider) domain.ExternalIssuePublication {
	return domain.ExternalIssuePublication{
		ExternalIssueReceipt:   domain.ExternalIssueReceipt{ID: uuid.New(), IssueID: uuid.New(), Provider: provider, Repository: "RainLib/demo", Trigger: "first_seen"},
		InstallationExternalID: "42",
		CredentialRef:          "github-app",
		Marker:                 "open-review-platform:external-issue:test-marker",
		Title:                  "[Open Review] high security in server.go",
		Body:                   "Retained evidence\n\n<!-- open-review-platform:external-issue:test-marker -->",
		Labels:                 []string{"open-review", "security"},
		AssigneeExternalID:     "reviewer",
	}
}

func TestPublishGitHubExternalIssueCreatesOneMarkerKeyedIssue(t *testing.T) {
	var postBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/RainLib/demo/issues":
			if r.URL.Query().Get("state") != "all" || r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("page") != "1" {
				t.Fatalf("unexpected issue listing query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/RainLib/demo/issues":
			if err := json.NewDecoder(r.Body).Decode(&postBody); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":701,"number":17,"html_url":"https://github.example/RainLib/demo/issues/17"}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitHub)
	publication.APIBaseURL = server.URL
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	result, err := p.PublishExternalIssue(context.Background(), publication)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExternalID != "17" || !strings.Contains(result.ExternalURL, "/issues/17") {
		t.Fatalf("unexpected result: %#v", result)
	}
	if postBody["title"] != publication.Title || !strings.Contains(postBody["body"].(string), publication.Marker) {
		t.Fatalf("publication body lost durable marker: %#v", postBody)
	}
	labels, ok := postBody["labels"].([]any)
	if !ok || len(labels) != 2 || postBody["assignees"].([]any)[0] != "reviewer" {
		t.Fatalf("publication did not retain routing metadata: %#v", postBody)
	}
}

func TestPublishGitHubExternalIssueReusesExistingMarkerOnRetry(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/repos/RainLib/demo/issues" {
			t.Fatalf("retry must not create duplicate issue: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"id":701,"number":17,"html_url":"https://github.example/RainLib/demo/issues/17","body":"<!-- open-review-platform:external-issue:test-marker -->"}]`))
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitHub)
	publication.APIBaseURL = server.URL
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	result, err := p.PublishExternalIssue(context.Background(), publication)
	if err != nil || result.ExternalID != "17" || requests != 1 {
		t.Fatalf("result=%#v requests=%d err=%v", result, requests, err)
	}
}

func TestPublishGitLabExternalIssueCreatesProviderIssue(t *testing.T) {
	var sawCreate bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if !strings.HasSuffix(r.URL.EscapedPath(), "/projects/RainLib%2Fdemo/issues") {
				t.Fatalf("unexpected GitLab project path: %s", r.URL.EscapedPath())
			}
			_, _ = w.Write([]byte(`[]`))
		case http.MethodPost:
			sawCreate = true
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["description"] == nil || !strings.Contains(body["description"].(string), "test-marker") || body["labels"] != "open-review,security" {
				t.Fatalf("unexpected GitLab issue payload: %#v", body)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":701,"iid":9,"web_url":"https://gitlab.example/RainLib/demo/-/issues/9"}`))
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitLab)
	publication.APIBaseURL = server.URL
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	result, err := p.PublishExternalIssue(context.Background(), publication)
	if err != nil || !sawCreate || result.ExternalID != "9" || !strings.Contains(result.ExternalURL, "/issues/9") {
		t.Fatalf("result=%#v created=%v err=%v", result, sawCreate, err)
	}
}

func TestPublishGitLabExternalIssueReusesExistingMarkerOnRetry(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.EscapedPath(), "/projects/RainLib%2Fdemo/issues") {
			t.Fatalf("retry must list the encoded GitLab project before creating: %s %s", r.Method, r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`[{"id":701,"iid":9,"web_url":"https://gitlab.example/RainLib/demo/-/issues/9","description":"<!-- open-review-platform:external-issue:test-marker -->"}]`))
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitLab)
	publication.APIBaseURL = server.URL + "/api/v4"
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	result, err := p.PublishExternalIssue(context.Background(), publication)
	if err != nil || result.ExternalID != "9" || requests != 1 {
		t.Fatalf("result=%#v requests=%d err=%v", result, requests, err)
	}
}

func TestExternalIssueResultRequiresProviderDeepLink(t *testing.T) {
	_, err := externalIssueResult(providerExternalIssue{ID: 701, Number: 17}, "github")
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("missing provider URL must not be recorded as a completed external issue: %v", err)
	}
}

func TestCloseGitHubExternalIssueUsesRecordedNumber(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/repos/RainLib/demo/issues/17" {
			t.Fatalf("unexpected GitHub close request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"number":17,"state":"closed"}`))
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitHub)
	publication.APIBaseURL = server.URL
	publication.ExternalID = "17"
	publication.State = domain.ExternalIssuePublicationCreated
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	if err := p.CloseExternalIssue(context.Background(), publication); err != nil {
		t.Fatal(err)
	}
	if body["state"] != "closed" || body["state_reason"] != "completed" {
		t.Fatalf("unexpected GitHub close body: %#v", body)
	}
}

func TestCloseGitLabExternalIssueUsesRecordedIID(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.EscapedPath(), "/projects/RainLib%2Fdemo/issues/9") {
			t.Fatalf("unexpected GitLab close request: %s %s", r.Method, r.URL.EscapedPath())
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"iid":9,"state":"closed"}`))
	}))
	defer server.Close()
	publication := testExternalIssuePublication(domain.ProviderGitLab)
	publication.APIBaseURL = server.URL + "/api/v4"
	publication.ExternalID = "9"
	publication.State = domain.ExternalIssuePublicationCreated
	p := NewHTTPWithResolver(tokenResolver{})
	p.client = server.Client()
	if err := p.CloseExternalIssue(context.Background(), publication); err != nil {
		t.Fatal(err)
	}
	if body["state_event"] != "close" {
		t.Fatalf("unexpected GitLab close body: %#v", body)
	}
}

func TestWorkPlanIssueMarkerRecoveryRequiresExactText(t *testing.T) {
	id := uuid.New()
	marker := domain.WorkPlanIssueMarker(id)
	issue := providerExternalIssue{Number: 17, Title: "Bound approved contract", Body: "Original text\n\n" + marker,
		HTMLURL: "https://github.com/team/repo/issues/17"}
	input := domain.ExternalIssuePublication{Title: issue.Title, Body: issue.Body, Marker: marker}
	if recovered, found, err := recoverExternalIssue([]providerExternalIssue{issue}, input, domain.ProviderGitHub); err != nil || !found || recovered.ExternalID != "17" {
		t.Fatalf("did not recover an exact plan Issue: %+v %v %v", recovered, found, err)
	}
	copy := issue
	copy.Body = "Different Issue text\n\n" + marker
	for _, match := range [][]providerExternalIssue{{copy}, {issue, issue}} {
		if _, _, err := recoverExternalIssue(match, input, domain.ProviderGitHub); err == nil {
			t.Fatalf("resolved a copied or ambiguous marker: %+v", match)
		}
	}
}

func TestWorkPlanVerifiesAssignedIssueOnCreateRecoveryAndRetry(t *testing.T) {
	for _, provider := range []domain.Provider{domain.ProviderGitHub, domain.ProviderGitLab} {
		t.Run(string(provider), func(t *testing.T) {
			p := testExternalIssuePublication(provider)
			p.Marker = domain.WorkPlanIssueMarker(p.ID)
			p.Body = "Approved scope\n" + p.Marker
			p.RequiredAssigneeID = 82
			issueURL := "https://example.org/RainLib/demo/issues/7"
			path, state := "/repos/RainLib/demo/issues", "open"
			if provider == domain.ProviderGitLab {
				issueURL = "https://example.org/RainLib/demo/-/issues/7"
				path, state = "/projects/RainLib%2Fdemo/issues", "opened"
			}
			var creates atomic.Int32
			var activeOwner atomic.Int64
			activeOwner.Store(81)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				issue := map[string]any{"title": p.Title, "body": p.Body, "description": p.Body, "html_url": issueURL, "web_url": issueURL,
					"number": 7, "iid": 7, "state": state, "assignees": []map[string]int64{{"id": activeOwner.Load()}}}
				switch {
				case provider == domain.ProviderGitHub && r.Method == http.MethodGet && r.URL.Path == "/user/82":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 82, "login": "renamed-employee", "type": "User"})
				case r.Method == http.MethodGet && r.URL.EscapedPath() == path:
					if creates.Load() == 0 {
						_, _ = w.Write([]byte("[]"))
					} else {
						_ = json.NewEncoder(w).Encode([]any{issue})
					}
				case r.Method == http.MethodGet && r.URL.EscapedPath() == path+"/7":
					_ = json.NewEncoder(w).Encode(issue)
				case r.Method == http.MethodPost && r.URL.EscapedPath() == path:
					var sent struct {
						Logins []string `json:"assignees"`
						IDs    []int64  `json:"assignee_ids"`
					}
					if err := json.NewDecoder(r.Body).Decode(&sent); err != nil ||
						(provider == domain.ProviderGitHub && (len(sent.Logins) != 1 || sent.Logins[0] != "renamed-employee")) ||
						(provider == domain.ProviderGitLab && (len(sent.IDs) != 1 || sent.IDs[0] != 82)) {
						t.Errorf("wrong provider assignment: %+v, %v", sent, err)
					}
					creates.Add(1)
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(issue)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			p.APIBaseURL = server.URL
			client := NewHTTPWithResolver(tokenResolver{})
			client.client = server.Client()
			check := func(want error) {
				t.Helper()
				result, err := client.PublishExternalIssue(context.Background(), p)
				if !errors.Is(err, want) || result.ExternalID != "7" || result.ExternalURL != issueURL || creates.Load() != 1 {
					t.Fatalf("receipt=%+v err=%v want=%v creates=%d", result, err, want, creates.Load())
				}
			}
			check(domain.ErrWorkPlanAssigneeUnconfirmed) // Provider created it with another assignee.
			check(domain.ErrWorkPlanAssigneeUnconfirmed) // Lost local receipt, recover by marker.
			p.ExternalID, p.ExternalURL = "7", issueURL
			check(domain.ErrWorkPlanAssigneeUnconfirmed) // Stored receipt, re-read the exact Issue.
			activeOwner.Store(82)
			check(nil)
			p.ExternalURL += "-changed"
			if _, err := client.PublishExternalIssue(context.Background(), p); err == nil || creates.Load() != 1 {
				t.Fatal("a changed receipt was accepted or triggered a second create")
			}
		})
	}
}

func TestWorkPlanAssignsPublishedIssueWithoutReplacingOwners(t *testing.T) {
	for _, provider := range []domain.Provider{domain.ProviderGitHub, domain.ProviderGitLab} {
		t.Run(string(provider), func(t *testing.T) {
			p := testExternalIssuePublication(provider)
			p.Marker = domain.WorkPlanIssueMarker(p.ID)
			p.Body = "Approved\n" + p.Marker
			p.RequiredAssigneeID = 82
			p.AssignExistingWorkPlanIssue = true
			p.ExternalID = "7"
			p.ExternalURL = "https://example.org/RainLib/demo/issues/7"
			path, state, basePath := "/repos/RainLib/demo/issues/7", "open", ""
			if provider == domain.ProviderGitLab {
				path, state, basePath = "/api/v4/projects/RainLib%2Fdemo/issues/7", "opened", "/api/v4"
				p.ExternalURL = "https://example.org/RainLib/demo/-/issues/7"
			}
			issueURL := p.ExternalURL
			assigned, changed, mismatchUser, bot, ignored := false, false, false, false, false
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.EscapedPath() == path:
					body := p.Body
					if changed {
						body = "changed\n" + p.Marker
					}
					owners := []map[string]int64{{"id": 81}}
					if assigned {
						owners = append(owners, map[string]int64{"id": 82})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"title": p.Title, "body": body, "description": body, "html_url": issueURL, "web_url": issueURL, "number": 7, "iid": 7, "state": state, "assignees": owners})
				case r.Method == http.MethodGet && (r.URL.Path == "/user/82" || r.URL.Path == "/api/v4/users/82"):
					id := 82
					if mismatchUser {
						id = 99
					}
					typ := "User"
					if bot {
						typ = "Bot"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "login": "employee", "username": "employee", "type": typ, "state": "active", "bot": bot})
				case r.Method == http.MethodGet && r.URL.Path == path+"/assignees/employee":
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPost && provider == domain.ProviderGitHub && r.URL.Path == path+"/assignees":
					var body struct {
						Assignees []string `json:"assignees"`
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Assignees) != 1 || body.Assignees[0] != "employee" {
						t.Errorf("bad GitHub assignment: %+v", body)
					}
					writes++
					if ignored {
						w.WriteHeader(http.StatusOK)
						return
					}
					assigned = true
					w.WriteHeader(http.StatusInternalServerError)
				case r.Method == http.MethodPost && provider == domain.ProviderGitLab && r.URL.Path == "/api/graphql":
					var body struct {
						Variables struct {
							Input struct {
								Project string   `json:"projectPath"`
								IID     string   `json:"iid"`
								Mode    string   `json:"operationMode"`
								Names   []string `json:"assigneeUsernames"`
							} `json:"input"`
						} `json:"variables"`
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Variables.Input.Project != "RainLib/demo" || body.Variables.Input.IID != "7" || body.Variables.Input.Mode != "APPEND" || len(body.Variables.Input.Names) != 1 || body.Variables.Input.Names[0] != "employee" {
						t.Errorf("bad GitLab assignment: %+v", body)
					}
					writes++
					if ignored {
						_, _ = w.Write([]byte(`{"data":{"issueSetAssignees":{"errors":[]}}}`))
						return
					}
					assigned = true
					w.WriteHeader(http.StatusInternalServerError)
				case r.Method == http.MethodGet && strings.Contains(r.URL.EscapedPath(), "other"):
					http.NotFound(w, r)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			p.APIBaseURL = server.URL + basePath
			client := NewHTTPWithResolver(tokenResolver{})
			client.client = server.Client()
			mismatchUser = true
			if _, err := client.PublishExternalIssue(context.Background(), p); !errors.Is(err, domain.ErrWorkPlanAssigneeUnconfirmed) || writes != 0 {
				t.Fatalf("mismatched user: %v writes=%d", err, writes)
			}
			mismatchUser = false
			changed = true
			if _, err := client.PublishExternalIssue(context.Background(), p); err == nil || writes != 0 {
				t.Fatalf("changed Issue: %v writes=%d", err, writes)
			}
			changed = false
			p.Repository = "other/repo"
			if _, err := client.PublishExternalIssue(context.Background(), p); err == nil || writes != 0 {
				t.Fatalf("mismatched repo: %v writes=%d", err, writes)
			}
			p.Repository = "RainLib/demo"
			ignored = true
			if _, err := client.PublishExternalIssue(context.Background(), p); !errors.Is(err, domain.ErrWorkPlanAssigneeUnconfirmed) || writes != 1 {
				t.Fatalf("ignored assignment falsely confirmed: %v writes=%d", err, writes)
			}
			ignored = false
			if _, err := client.PublishExternalIssue(context.Background(), p); err != nil || writes != 2 {
				t.Fatalf("ambiguous write readback: %v writes=%d", err, writes)
			}
			if _, err := client.PublishExternalIssue(context.Background(), p); err != nil || writes != 2 {
				t.Fatalf("replay: %v writes=%d", err, writes)
			}
			bot = true
			if _, err := client.PublishExternalIssue(context.Background(), p); !errors.Is(err, domain.ErrWorkPlanAssigneeUnconfirmed) || writes != 2 {
				t.Fatalf("bot accepted: %v writes=%d", err, writes)
			}
			bot = false
			p.ExternalURL += "-different"
			if _, err := client.PublishExternalIssue(context.Background(), p); err == nil || writes != 2 {
				t.Fatalf("mismatched receipt: %v writes=%d", err, writes)
			}
		})
	}
}
