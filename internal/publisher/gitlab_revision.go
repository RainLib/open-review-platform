package publisher

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// ResolveGitLabBase reads the MR diff version. GitLab MR webhooks provide the
// head but do not provide the merge base. Never infer it from a moving branch.
func (p *HTTPPublisher) ResolveGitLabBase(ctx context.Context, job domain.ReviewJob) (string, error) {
	if job.Provider != domain.ProviderGitLab || job.BaseSHA != "" || !fullCommitSHA(job.HeadSHA) || job.ReviewNumber < 1 || job.BaseRef == "" || job.HeadRef == "" || job.Repository == "" {
		return "", ErrInvalidReviewRevision
	}
	api, err := url.Parse(job.APIBaseURL)
	if err != nil || (api.Scheme != "http" && api.Scheme != "https") || api.Hostname() == "" || api.User != nil || api.RawQuery != "" || api.Fragment != "" || !strings.HasSuffix(strings.TrimSuffix(api.Path, "/"), "/api/v4") {
		return "", fmt.Errorf("invalid GitLab provider API base")
	}
	token, err := p.resolve(ctx, job)
	if err != nil {
		return "", err
	}
	var mr struct {
		IID    int    `json:"iid"`
		SHA    string `json:"sha"`
		State  string `json:"state"`
		Source string `json:"source_branch"`
		Target string `json:"target_branch"`
		Diff   struct {
			Head string `json:"head_sha"`
			Base string `json:"base_sha"`
		} `json:"diff_refs"`
	}
	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests/%d", strings.TrimSuffix(job.APIBaseURL, "/"), url.PathEscape(job.Repository), job.ReviewNumber)
	if err = p.requestJSON(ctx, http.MethodGet, endpoint, token, nil, &mr); err != nil {
		return "", fmt.Errorf("read GitLab diff version: %w", err)
	}
	if mr.IID != job.ReviewNumber || mr.State == "" || !fullCommitSHA(mr.SHA) {
		return "", fmt.Errorf("incomplete or unrelated GitLab merge request")
	}
	if mr.State != "opened" {
		return "", ErrReviewNotOpen
	}
	if !strings.EqualFold(mr.SHA, job.HeadSHA) || mr.Source != job.HeadRef || mr.Target != job.BaseRef {
		return "", ErrReviewHeadChanged
	}
	// The MR API can still be generating the new diff right after a push.
	if !strings.EqualFold(mr.Diff.Head, job.HeadSHA) || !fullCommitSHA(mr.Diff.Base) {
		return "", fmt.Errorf("GitLab diff refs are not ready for the admitted revision")
	}
	return mr.Diff.Base, nil
}
