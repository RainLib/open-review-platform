package publisher

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// The comment and child Issue backlinks remain the mirror when the native
// API cannot represent the relation. A provider denial never steals a child
// from an existing parent, blocks coding, or closes an Issue.
func (p *HTTPPublisher) PublishWorkPlanAggregateStatus(ctx context.Context, status domain.WorkPlanAggregateStatus) error {
	parent := status.Parent
	if !parent.Valid() || status.Comment.Provider != parent.Provider || status.Comment.APIBaseURL != parent.APIBaseURL ||
		status.Comment.Repository != parent.Repository || status.Comment.ReviewNumber != parent.Number ||
		status.Comment.ResourceKind != "issue" || status.Comment.Reaction != domain.InteractionReactionNone || status.Comment.StatusVersion < 1 {
		return fmt.Errorf("invalid aggregate Issue mirror")
	}
	if err := p.PublishInteractionResponse(ctx, status.Comment); err != nil {
		return err
	}
	if len(status.Children) == 0 {
		return nil
	}
	nativeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	token, err := p.resolve(nativeCtx, domain.ReviewJob{TenantID: status.Comment.TenantID, Provider: parent.Provider, APIBaseURL: parent.APIBaseURL,
		Repository: parent.Repository, InstallationExternalID: status.Comment.InstallationExternalID, CredentialRef: status.Comment.CredentialRef})
	if err != nil {
		return nil
	}
	for _, child := range status.Children {
		if !child.Valid() || child.Provider != parent.Provider || child.APIBaseURL != parent.APIBaseURL || nativeCtx.Err() != nil {
			continue
		}
		if parent.Provider == domain.ProviderGitHub {
			p.linkGitHubAggregateIssue(nativeCtx, token, parent, child)
		} else {
			p.linkGitLabAggregateIssue(nativeCtx, token, parent, child)
		}
	}
	return nil
}

func (p *HTTPPublisher) linkGitHubAggregateIssue(ctx context.Context, token string, parent, child domain.WorkPlanAggregateSource) {
	owner, _, _ := strings.Cut(parent.Repository, "/")
	childOwner, _, _ := strings.Cut(child.Repository, "/")
	if !strings.EqualFold(owner, childOwner) {
		return
	}
	base := githubAPIBase(parent.APIBaseURL)
	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d/sub_issues", base, parent.Repository, parent.Number)
	var linked []providerExternalIssue
	if err := p.requestJSON(ctx, http.MethodGet, endpoint+"?per_page=100", token, nil, &linked); err != nil || len(linked) >= 100 {
		return
	}
	for _, issue := range linked {
		if strings.EqualFold(issue.HTMLURL, child.URL) {
			return
		}
	}
	var issue providerExternalIssue
	childEndpoint := fmt.Sprintf("%s/repos/%s/issues/%d", base, child.Repository, child.Number)
	if err := p.requestJSON(ctx, http.MethodGet, childEndpoint, token, nil, &issue); err != nil ||
		issue.ID < 1 || issue.Number != int64(child.Number) || !strings.EqualFold(issue.HTMLURL, child.URL) {
		return
	}
	_ = p.requestJSON(ctx, http.MethodPost, endpoint, token, map[string]any{"sub_issue_id": issue.ID, "replace_parent": false}, nil)
}

func (p *HTTPPublisher) linkGitLabAggregateIssue(ctx context.Context, token string, parent, child domain.WorkPlanAggregateSource) {
	endpoint := fmt.Sprintf("%s/projects/%s/issues/%d/links", parent.APIBaseURL, url.PathEscape(parent.Repository), parent.Number)
	var linked []providerExternalIssue
	if err := p.requestJSON(ctx, http.MethodGet, endpoint, token, nil, &linked); err != nil {
		return
	}
	for _, issue := range linked {
		if issue.WebURL == child.URL {
			return
		}
	}
	_ = p.requestJSON(ctx, http.MethodPost, endpoint, token,
		map[string]any{"target_project_id": child.Repository, "target_issue_iid": child.Number, "link_type": "relates_to"}, nil)
}
