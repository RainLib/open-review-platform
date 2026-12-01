package publisher

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// ExternalIssuePublisher performs the provider-side effect behind the durable
// external_issue_receipts ledger. The caller persists the result; this type
// never treats a successful HTTP request as durable completion by itself.
type ExternalIssuePublisher interface {
	PublishExternalIssue(context.Context, domain.ExternalIssuePublication) (ExternalIssueResult, error)
	CloseExternalIssue(context.Context, domain.ExternalIssuePublication) error
}

type ExternalIssueResult struct {
	ExternalID  string
	ExternalURL string
}

type providerExternalIssue struct {
	ID          int64     `json:"id"`
	Number      int64     `json:"number"`
	IID         int64     `json:"iid"`
	HTMLURL     string    `json:"html_url"`
	WebURL      string    `json:"web_url"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	Description string    `json:"description"`
	State       string    `json:"state"`
	PullRequest *struct{} `json:"pull_request"`
	Assignees   []struct {
		ID int64 `json:"id"`
	} `json:"assignees"`
}

func (p *HTTPPublisher) PublishExternalIssue(ctx context.Context, publication domain.ExternalIssuePublication) (ExternalIssueResult, error) {
	if publication.ID == [16]byte{} || publication.IssueID == [16]byte{} || !publication.Provider.Valid() ||
		strings.TrimSpace(publication.Repository) == "" || strings.TrimSpace(publication.Marker) == "" ||
		strings.TrimSpace(publication.Title) == "" || strings.TrimSpace(publication.Body) == "" {
		return ExternalIssueResult{}, fmt.Errorf("external issue publication is incomplete")
	}
	job := domain.ReviewJob{
		TenantID:               publication.TenantID,
		Provider:               publication.Provider,
		APIBaseURL:             publication.APIBaseURL,
		InstallationExternalID: publication.InstallationExternalID,
		CredentialRef:          publication.CredentialRef,
		Repository:             publication.Repository,
	}
	token, err := p.resolve(ctx, job)
	if err != nil {
		return ExternalIssueResult{}, err
	}
	switch publication.Provider {
	case domain.ProviderGitHub:
		return p.publishGitHubExternalIssue(ctx, publication, token)
	case domain.ProviderGitLab:
		return p.publishGitLabExternalIssue(ctx, publication, token)
	default:
		return ExternalIssueResult{}, fmt.Errorf("unsupported provider %q", publication.Provider)
	}
}

// CloseExternalIssue applies the resolved aggregate state to the exact
// provider Issue recorded in the durable receipt. The provider mutations are
// idempotent: replaying a close for an already-closed ticket is safe.
func (p *HTTPPublisher) CloseExternalIssue(ctx context.Context, publication domain.ExternalIssuePublication) error {
	if publication.ID == [16]byte{} || publication.IssueID == [16]byte{} || !publication.Provider.Valid() ||
		strings.TrimSpace(publication.Repository) == "" || strings.TrimSpace(publication.ExternalID) == "" {
		return fmt.Errorf("external issue closure is incomplete")
	}
	job := domain.ReviewJob{
		TenantID:               publication.TenantID,
		Provider:               publication.Provider,
		APIBaseURL:             publication.APIBaseURL,
		InstallationExternalID: publication.InstallationExternalID,
		CredentialRef:          publication.CredentialRef,
		Repository:             publication.Repository,
	}
	token, err := p.resolve(ctx, job)
	if err != nil {
		return err
	}
	switch publication.Provider {
	case domain.ProviderGitHub:
		endpoint := fmt.Sprintf("%s/repos/%s/issues/%s", githubAPIBase(publication.APIBaseURL), publication.Repository, url.PathEscape(publication.ExternalID))
		if err := p.requestJSON(ctx, http.MethodPatch, endpoint, token, map[string]any{"state": "closed", "state_reason": "completed"}, nil); err != nil {
			return fmt.Errorf("close GitHub external issue: %w", err)
		}
		return nil
	case domain.ProviderGitLab:
		base := strings.TrimSuffix(strings.TrimSpace(publication.APIBaseURL), "/")
		if base == "" {
			base = "https://gitlab.com/api/v4"
		}
		endpoint := fmt.Sprintf("%s/projects/%s/issues/%s", base, url.PathEscape(publication.Repository), url.PathEscape(publication.ExternalID))
		if err := p.requestJSON(ctx, http.MethodPut, endpoint, token, map[string]any{"state_event": "close"}, nil); err != nil {
			return fmt.Errorf("close GitLab external issue: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported provider %q", publication.Provider)
	}
}

func (p *HTTPPublisher) publishGitHubExternalIssue(ctx context.Context, publication domain.ExternalIssuePublication, token string) (ExternalIssueResult, error) {
	base := githubAPIBase(publication.APIBaseURL)
	endpoint := fmt.Sprintf("%s/repos/%s/issues", base, publication.Repository)
	if publication.AssignExistingWorkPlanIssue {
		return p.assignExistingWorkPlanIssue(ctx, endpoint, token, publication)
	}
	if publication.RequiredAssigneeID > 0 && publication.ExternalID != "" {
		return p.readAssignedWorkPlanIssue(ctx, endpoint, token, publication)
	}
	issues, err := p.githubExternalIssues(ctx, endpoint+"?state=all", token)
	if err != nil {
		return ExternalIssueResult{}, fmt.Errorf("list GitHub external issues: %w", err)
	}
	if existing, found, err := recoverExternalIssue(issues, publication, domain.ProviderGitHub); found || err != nil {
		return existing, err
	}
	payload := map[string]any{"title": publication.Title, "body": publication.Body}
	if len(publication.Labels) > 0 {
		payload["labels"] = publication.Labels
	}
	assignee := strings.TrimSpace(publication.AssigneeExternalID)
	if id := publication.RequiredAssigneeID; id > 0 {
		var user struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Type  string `json:"type"`
		}
		if err := p.requestJSON(ctx, http.MethodGet, fmt.Sprintf("%s/user/%d", base, id), token, nil, &user); err != nil {
			return ExternalIssueResult{}, fmt.Errorf("resolve approved GitHub assignee: %w", err)
		}
		if user.ID != id || user.Type != "User" || strings.TrimSpace(user.Login) == "" {
			return ExternalIssueResult{}, domain.ErrWorkPlanAssigneeUnconfirmed
		}
		assignee = user.Login
	}
	if assignee != "" {
		payload["assignees"] = []string{assignee}
	}
	var created providerExternalIssue
	if err := p.requestJSON(ctx, http.MethodPost, endpoint, token, payload, &created); err != nil {
		return ExternalIssueResult{}, fmt.Errorf("create GitHub external issue: %w", err)
	}
	return publicationIssueResult(created, publication, domain.ProviderGitHub)
}

func (p *HTTPPublisher) publishGitLabExternalIssue(ctx context.Context, publication domain.ExternalIssuePublication, token string) (ExternalIssueResult, error) {
	base := strings.TrimSuffix(strings.TrimSpace(publication.APIBaseURL), "/")
	if base == "" {
		base = "https://gitlab.com/api/v4"
	}
	endpoint := fmt.Sprintf("%s/projects/%s/issues", base, url.PathEscape(publication.Repository))
	if publication.AssignExistingWorkPlanIssue {
		return p.assignExistingWorkPlanIssue(ctx, endpoint, token, publication)
	}
	if publication.RequiredAssigneeID > 0 && publication.ExternalID != "" {
		return p.readAssignedWorkPlanIssue(ctx, endpoint, token, publication)
	}
	issues, err := p.gitLabExternalIssues(ctx, endpoint+"?state=all", token)
	if err != nil {
		return ExternalIssueResult{}, fmt.Errorf("list GitLab external issues: %w", err)
	}
	if existing, found, err := recoverExternalIssue(issues, publication, domain.ProviderGitLab); found || err != nil {
		return existing, err
	}
	payload := map[string]any{"title": publication.Title, "description": publication.Body}
	if len(publication.Labels) > 0 {
		payload["labels"] = strings.Join(publication.Labels, ",")
	}
	// GitLab accepts numeric assignee IDs. A cross-provider policy may carry a
	// GitHub login instead, so omit a non-numeric value instead of turning a
	// valid repository publication into an endlessly retried configuration bug.
	assigneeID, _ := strconv.ParseInt(strings.TrimSpace(publication.AssigneeExternalID), 10, 64)
	if publication.RequiredAssigneeID > 0 {
		assigneeID = publication.RequiredAssigneeID
	}
	if assigneeID > 0 {
		payload["assignee_ids"] = []int64{assigneeID}
	}
	var created providerExternalIssue
	if err := p.requestJSON(ctx, http.MethodPost, endpoint, token, payload, &created); err != nil {
		return ExternalIssueResult{}, fmt.Errorf("create GitLab external issue: %w", err)
	}
	return publicationIssueResult(created, publication, domain.ProviderGitLab)
}

// Assignment always starts with an exact receipt read and ends with another
// provider read, including after an ambiguous mutation response.
func (p *HTTPPublisher) assignExistingWorkPlanIssue(ctx context.Context, endpoint, token string, pub domain.ExternalIssuePublication) (ExternalIssueResult, error) {
	if pub.RequiredAssigneeID <= 0 || pub.ExternalID == "" || pub.ExternalURL == "" || !strings.HasPrefix(pub.Marker, domain.WorkPlanMarkerPrefix) {
		return ExternalIssueResult{}, fmt.Errorf("invalid work plan assignment")
	}
	issueEndpoint := endpoint + "/" + url.PathEscape(pub.ExternalID)
	read := func() (ExternalIssueResult, providerExternalIssue, error) {
		var issue providerExternalIssue
		if err := p.requestJSON(ctx, http.MethodGet, issueEndpoint, token, nil, &issue); err != nil {
			return ExternalIssueResult{}, issue, err
		}
		result, found, err := recoverExternalIssue([]providerExternalIssue{issue}, pub, pub.Provider)
		if !found || result.ExternalID != pub.ExternalID || result.ExternalURL != pub.ExternalURL {
			return ExternalIssueResult{}, issue, fmt.Errorf("recorded work plan Issue no longer matches its receipt")
		}
		if err != nil && !errors.Is(err, domain.ErrWorkPlanAssigneeUnconfirmed) {
			return ExternalIssueResult{}, issue, err
		}
		if issue.PullRequest != nil || (pub.Provider == domain.ProviderGitHub && (issue.Number <= 0 || issue.State != "open")) || (pub.Provider == domain.ProviderGitLab && (issue.IID <= 0 || issue.State != "opened")) {
			return result, issue, domain.ErrWorkPlanAssigneeUnconfirmed
		}
		return result, issue, err
	}
	result, issue, err := read()
	alreadyAssigned := err == nil
	if err != nil && !errors.Is(err, domain.ErrWorkPlanAssigneeUnconfirmed) {
		return result, err
	}
	if (pub.Provider == domain.ProviderGitHub && issue.State != "open") || (pub.Provider == domain.ProviderGitLab && issue.State != "opened") || issue.PullRequest != nil {
		return result, domain.ErrWorkPlanAssigneeUnconfirmed
	}
	base := strings.TrimSuffix(strings.TrimSpace(pub.APIBaseURL), "/")
	var user struct {
		ID       int64  `json:"id"`
		Login    string `json:"login"`
		Username string `json:"username"`
		Type     string `json:"type"`
		State    string `json:"state"`
		Bot      bool   `json:"bot"`
	}
	userBase := base
	if pub.Provider == domain.ProviderGitHub {
		userBase = githubAPIBase(base)
	}
	if err = p.requestJSON(ctx, http.MethodGet, fmt.Sprintf("%s/user%s/%d", userBase, map[bool]string{true: "s", false: ""}[pub.Provider == domain.ProviderGitLab], pub.RequiredAssigneeID), token, nil, &user); err != nil {
		return result, domain.ErrWorkPlanAssigneeUnconfirmed
	}
	login := user.Login
	if pub.Provider == domain.ProviderGitLab {
		login = user.Username
	}
	if user.ID != pub.RequiredAssigneeID || strings.TrimSpace(login) == "" || user.Bot || (pub.Provider == domain.ProviderGitHub && user.Type != "User") || (pub.Provider == domain.ProviderGitLab && user.State != "active") {
		return result, domain.ErrWorkPlanAssigneeUnconfirmed
	}
	if alreadyAssigned {
		return result, nil
	}
	if pub.Provider == domain.ProviderGitHub {
		if err = p.requestJSON(ctx, http.MethodGet, issueEndpoint+"/assignees/"+url.PathEscape(login), token, nil, nil); err != nil {
			return result, domain.ErrWorkPlanAssigneeUnconfirmed
		}
		err = p.requestJSON(ctx, http.MethodPost, issueEndpoint+"/assignees", token, map[string]any{"assignees": []string{login}}, nil)
	} else {
		root, ok := strings.CutSuffix(base, "/api/v4")
		if !ok {
			return result, domain.ErrWorkPlanAssigneeUnconfirmed
		}
		var response struct {
			Errors []any `json:"errors"`
			Data   struct {
				IssueSetAssignees *struct {
					Errors []string `json:"errors"`
				} `json:"issueSetAssignees"`
			} `json:"data"`
		}
		query := `mutation Assign($input: IssueSetAssigneesInput!) { issueSetAssignees(input: $input) { errors } }`
		payload := map[string]any{"query": query, "variables": map[string]any{"input": map[string]any{"projectPath": pub.Repository, "iid": pub.ExternalID, "assigneeUsernames": []string{login}, "operationMode": "APPEND"}}}
		err = p.requestJSON(ctx, http.MethodPost, root+"/api/graphql", token, payload, &response)
		if err == nil && (len(response.Errors) > 0 || response.Data.IssueSetAssignees == nil || len(response.Data.IssueSetAssignees.Errors) > 0) {
			err = fmt.Errorf("GitLab assignment was not accepted")
		}
	}
	// A successful write is not confirmation; an error can still mean the
	// provider committed the mutation before the response was lost.
	confirmed, _, readErr := read()
	if readErr == nil {
		return confirmed, nil
	}
	return result, domain.ErrWorkPlanAssigneeUnconfirmed
}

// A previous create can succeed while the provider drops its assignee.
// Re-read that exact receipt. An absent or changed Issue cannot authorize another POST.
func (p *HTTPPublisher) readAssignedWorkPlanIssue(ctx context.Context, endpoint, token string, publication domain.ExternalIssuePublication) (ExternalIssueResult, error) {
	var issue providerExternalIssue
	if err := p.requestJSON(ctx, http.MethodGet, endpoint+"/"+url.PathEscape(publication.ExternalID), token, nil, &issue); err != nil {
		return ExternalIssueResult{}, fmt.Errorf("read recorded work plan Issue: %w", err)
	}
	result, found, err := recoverExternalIssue([]providerExternalIssue{issue}, publication, publication.Provider)
	if !found || result.ExternalID != publication.ExternalID || result.ExternalURL != publication.ExternalURL {
		return ExternalIssueResult{}, fmt.Errorf("recorded work plan Issue no longer matches its receipt")
	}
	return result, err
}

func (p *HTTPPublisher) githubExternalIssues(ctx context.Context, endpoint, token string) ([]providerExternalIssue, error) {
	return collectProviderPages(func(page int) ([]providerExternalIssue, error) {
		pageEndpoint, err := providerListPage(endpoint, page)
		if err != nil {
			return nil, err
		}
		var issues []providerExternalIssue
		if err := p.requestJSON(ctx, http.MethodGet, pageEndpoint, token, nil, &issues); err != nil {
			return nil, err
		}
		return issues, nil
	})
}

func (p *HTTPPublisher) gitLabExternalIssues(ctx context.Context, endpoint, token string) ([]providerExternalIssue, error) {
	return collectProviderPages(func(page int) ([]providerExternalIssue, error) {
		pageEndpoint, err := providerListPage(endpoint, page)
		if err != nil {
			return nil, err
		}
		var issues []providerExternalIssue
		if err := p.requestJSON(ctx, http.MethodGet, pageEndpoint, token, nil, &issues); err != nil {
			return nil, err
		}
		return issues, nil
	})
}

// A work plan receipt is an executable source binding. Do not adopt a
// copied marker attached to different text or pick an arbitrary duplicate.
func recoverExternalIssue(issues []providerExternalIssue, p domain.ExternalIssuePublication, provider domain.Provider) (ExternalIssueResult, bool, error) {
	workPlan := strings.HasPrefix(p.Marker, domain.WorkPlanMarkerPrefix)
	var matched *providerExternalIssue
	for i := range issues {
		issue := &issues[i]
		body := issue.Body
		if provider == domain.ProviderGitLab {
			body = issue.Description
		}
		if !strings.Contains(body, p.Marker) {
			continue
		}
		if !workPlan {
			result, err := externalIssueResult(*issue, string(provider))
			return result, true, err
		}
		if matched != nil || strings.TrimSpace(issue.Title) != strings.TrimSpace(p.Title) || strings.TrimSpace(body) != strings.TrimSpace(p.Body) {
			return ExternalIssueResult{}, false, fmt.Errorf("work plan Issue marker does not identify one exact approved Issue")
		}
		matched = issue
	}
	if matched == nil {
		return ExternalIssueResult{}, false, nil
	}
	result, err := publicationIssueResult(*matched, p, provider)
	return result, true, err
}

func publicationIssueResult(issue providerExternalIssue, p domain.ExternalIssuePublication, provider domain.Provider) (ExternalIssueResult, error) {
	result, err := externalIssueResult(issue, string(provider))
	if err != nil || p.RequiredAssigneeID == 0 {
		return result, err
	}
	if issue.PullRequest != nil || (provider == domain.ProviderGitHub && issue.Number <= 0) || (provider == domain.ProviderGitLab && issue.IID <= 0) {
		return ExternalIssueResult{}, fmt.Errorf("expected a native provider Issue")
	}
	open := provider == domain.ProviderGitHub && issue.State == "open" || provider == domain.ProviderGitLab && issue.State == "opened"
	if open {
		for _, user := range issue.Assignees {
			if user.ID == p.RequiredAssigneeID {
				return result, nil
			}
		}
	}
	return result, domain.ErrWorkPlanAssigneeUnconfirmed
}

func externalIssueResult(issue providerExternalIssue, provider string) (ExternalIssueResult, error) {
	id := issue.ID
	if provider == "gitlab" && issue.IID > 0 {
		id = issue.IID
	}
	if provider == "github" && issue.Number > 0 {
		id = issue.Number
	}
	url := strings.TrimSpace(issue.HTMLURL)
	if url == "" {
		url = strings.TrimSpace(issue.WebURL)
	}
	if id <= 0 || url == "" {
		return ExternalIssueResult{}, fmt.Errorf("provider external issue response is incomplete")
	}
	return ExternalIssueResult{ExternalID: strconv.FormatInt(id, 10), ExternalURL: url}, nil
}
