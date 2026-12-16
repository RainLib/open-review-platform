// Package agentmerge owns the narrowly scoped provider merge writer. It is
// separate from the read-only delivery monitor and coding worker.
package agentmerge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/httpguard"
	"github.com/RainLib/open-review-platform/internal/providertransport"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type Store interface {
	ClaimAgentMerge(context.Context, string, store.AgentMergeScope) (*store.AgentWorkflowTarget, error)
	BeginAgentMergeWrite(context.Context, string, store.AgentWorkflowTarget) error
	FinishAgentMerge(context.Context, string, store.AgentWorkflowTarget, string, string) error
}

type Processor struct {
	ManagedConnections   []uuid.UUID
	preview              bool
	TrustedGitLabVersion string
	Store                Store
	Resolver             credentials.Resolver
	HTTPClient           *http.Client
	WorkerID             string
	// TrustedAPIBase is the configured origin for the GitHub App installation.
	TrustedAPIBase          string
	TrustedGitLabAPIBase    string
	TrustedGitLabProjectIDs map[string]int64
	AllowPrivateNetworks    bool
}

// PreviewOnce never obtains a write lease or issues a provider mutation.
func (p Processor) PreviewOnce(ctx context.Context) (bool, error) {
	db, ok := p.Store.(interface {
		NextMergePreview(context.Context, store.AgentMergeScope) (*store.AgentWorkflowTarget, error)
		FinishMergePreview(context.Context, store.AgentWorkflowTarget, string, string) error
	})
	if !ok {
		return false, errors.New("preview store unavailable")
	}
	t, err := db.NextMergePreview(ctx, store.AgentMergeScope{ManagedConnections: p.ManagedConnections, GitHubAPIBase: p.TrustedAPIBase, GitLabAPIBase: p.TrustedGitLabAPIBase, GitLabRepositories: slices.Collect(maps.Keys(p.TrustedGitLabProjectIDs))})
	if errors.Is(err, store.ErrNoQueuedAgentTask) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if t == nil {
		return true, nil
	}
	p.preview = true
	state, sha := p.process(ctx, *t)
	return true, db.FinishMergePreview(ctx, *t, state, sha)
}

func (p Processor) RunOnce(ctx context.Context) (bool, error) {
	target, err := p.Store.ClaimAgentMerge(ctx, p.WorkerID, store.AgentMergeScope{ManagedConnections: p.ManagedConnections,
		GitHubAPIBase: p.TrustedAPIBase, GitLabAPIBase: p.TrustedGitLabAPIBase,
		GitLabRepositories: slices.Collect(maps.Keys(p.TrustedGitLabProjectIDs)),
	})
	if errors.Is(err, store.ErrNoQueuedAgentTask) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if target == nil {
		return false, errors.New("empty merge claim")
	}
	state, sha := p.process(ctx, *target)
	if state == "blocked" {
		state = "needs_attention"
	}
	return true, p.Store.FinishAgentMerge(ctx, p.WorkerID, *target, state, sha)
}

func validSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}

type pull struct {
	NodeID         string `json:"node_id"`
	Number         int    `json:"number"`
	State          string `json:"state"`
	Body           string `json:"body"`
	Draft          *bool  `json:"draft"`
	Merged         *bool  `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Head           struct {
		SHA, Ref string
		Repo     struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		}
	} `json:"head"`
	Base struct {
		SHA, Ref string
		Repo     struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		}
	} `json:"base"`
}

func managedMerge(j domain.ReviewJob) bool {
	return j.InstallationID != uuid.Nil && j.CredentialRef == "bot:"+j.InstallationID.String()
}
func (p Processor) mergeToken(ctx context.Context, j domain.ReviewJob) (string, error) {
	if !managedMerge(j) {
		return p.Resolver.Resolve(ctx, j)
	}
	scoped, ok := p.Resolver.(interface {
		ResolveMerge(context.Context, domain.ReviewJob) (string, error)
	})
	if !ok {
		return "", errors.New("independent merge identity required")
	}
	return scoped.ResolveMerge(ctx, j)
}
func (p Processor) process(ctx context.Context, t store.AgentWorkflowTarget) (string, string) {
	if t.Job.Provider == domain.ProviderGitLab {
		return p.processGitLab(ctx, t)
	}
	j := t.Job
	if p.Resolver == nil || j.Provider != domain.ProviderGitHub || (j.CredentialRef != "github-app" && !managedMerge(j)) || j.TenantID == uuid.Nil || j.InstallationID == uuid.Nil || t.Task.ID == uuid.Nil || t.Attempt.ID == uuid.Nil || !t.Task.Workflow.Enabled || t.Acceptance.Decision == "changes_requested" || t.Acceptance.State == "superseded" || j.InstallationExternalID == "" || j.ReviewNumber < 1 || j.ReviewNumber != t.Attempt.PullRequestNumber || t.Attempt.TaskID != t.Task.ID || t.Acceptance.TaskID != t.Task.ID || t.Acceptance.AttemptID != t.Attempt.ID || t.Attempt.State != "succeeded" || t.Attempt.BranchName != t.Task.ExecutionBranch || t.Attempt.HeadSHA != t.Acceptance.HeadSHA || j.HeadSHA != t.Acceptance.HeadSHA || j.HeadRef != t.Attempt.BranchName || !validSHA(t.Acceptance.HeadSHA) || !validSHA(j.BaseSHA) || j.BaseRef == "" || j.Repository != t.Task.Repository || j.Provider != t.Task.Provider || j.APIBaseURL != t.Task.APIBaseURL || j.InstallationID != t.Task.InstallationID || j.TenantID != t.Task.TenantID {
		return "blocked", ""
	}
	installationID, err := strconv.ParseInt(j.InstallationExternalID, 10, 64)
	if err != nil || installationID <= 0 || strconv.FormatInt(installationID, 10) != j.InstallationExternalID {
		return "blocked", ""
	}
	base, err := url.Parse(j.APIBaseURL)
	trusted, trustErr := url.Parse(p.TrustedAPIBase)
	if err != nil || trustErr != nil || base.String() != trusted.String() || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/api/v3") {
		return "blocked", ""
	}
	parts := strings.Split(j.Repository, "/")
	if len(parts) != 2 {
		return "blocked", ""
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\?#%") {
			return "blocked", ""
		}
	}
	token, err := p.mergeToken(ctx, j)
	if managedMerge(j) && (err != nil || token == "") {
		return "blocked", ""
	}
	if err != nil || token == "" {
		return "retry", ""
	}
	root := strings.TrimSuffix(base.String(), "/")
	repo := root + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	prURL := repo + "/pulls/" + strconv.Itoa(j.ReviewNumber)
	var pr pull
	status, err := p.request(ctx, token, http.MethodGet, prURL, nil, &pr)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if !matches(t, pr) {
		return "blocked", ""
	}
	if *pr.Merged {
		if validSHA(pr.MergeCommitSHA) {
			return "merged", pr.MergeCommitSHA
		}
		return "retry", ""
	}
	if pr.State != "open" || pr.Base.SHA != j.BaseSHA || pr.NodeID == "" {
		return "blocked", ""
	}
	graphql := root + "/graphql"
	if base.Path == "/api/v3" {
		graphql = strings.TrimSuffix(root, "/api/v3") + "/api/graphql"
	}
	// Check protection before either mutation; GitHub still enforces its rules
	// at merge time.
	var branch struct {
		Protected *bool `json:"protected"`
		Commit    struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	status, err = p.request(ctx, token, http.MethodGet, repo+"/branches/"+url.PathEscape(j.BaseRef), nil, &branch)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if branch.Protected == nil || !*branch.Protected || branch.Commit.SHA != j.BaseSHA {
		return "blocked", ""
	}
	// A merge identity must not be able to bypass branch protection. Refuse
	// configurations we cannot fully inspect, including rulesets whose bypass
	// actors are not visible to a read-only integration.
	var protection struct {
		EnforceAdmins *struct {
			Enabled *bool `json:"enabled"`
		} `json:"enforce_admins"`
		RequiredStatusChecks *struct {
			Strict   *bool             `json:"strict"`
			Contexts []string          `json:"contexts"`
			Checks   []json.RawMessage `json:"checks"`
		} `json:"required_status_checks"`
		Reviews json.RawMessage `json:"required_pull_request_reviews"`
	}
	status, err = p.request(ctx, token, http.MethodGet, repo+"/branches/"+url.PathEscape(j.BaseRef)+"/protection", nil, &protection)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if protection.EnforceAdmins == nil || protection.EnforceAdmins.Enabled == nil || !*protection.EnforceAdmins.Enabled || len(protection.Reviews) == 0 {
		return "blocked", ""
	}
	approvalRequired := false
	if string(protection.Reviews) != "null" {
		var reviewPolicy struct {
			Count      *int  `json:"required_approving_review_count"`
			CodeOwners *bool `json:"require_code_owner_reviews"`
			Bypass     *struct {
				Users []json.RawMessage `json:"users"`
				Teams []json.RawMessage `json:"teams"`
				Apps  []json.RawMessage `json:"apps"`
			} `json:"bypass_pull_request_allowances"`
		}
		if json.Unmarshal(protection.Reviews, &reviewPolicy) != nil || reviewPolicy.Count == nil || *reviewPolicy.Count < 0 || reviewPolicy.CodeOwners == nil || reviewPolicy.Bypass == nil || reviewPolicy.Bypass.Users == nil || reviewPolicy.Bypass.Teams == nil || reviewPolicy.Bypass.Apps == nil || len(reviewPolicy.Bypass.Users)+len(reviewPolicy.Bypass.Teams)+len(reviewPolicy.Bypass.Apps) != 0 {
			return "blocked", ""
		}
		approvalRequired = *reviewPolicy.Count > 0 || *reviewPolicy.CodeOwners
	}
	// GitHub's merge API compares only the head SHA. Strict required checks
	// make GitHub reject an out-of-date head if the protected base advances.
	if protection.RequiredStatusChecks == nil || protection.RequiredStatusChecks.Strict == nil || !*protection.RequiredStatusChecks.Strict || len(protection.RequiredStatusChecks.Contexts)+len(protection.RequiredStatusChecks.Checks) == 0 {
		return "blocked", ""
	}
	// Strict protection must actually cover the named independent checks.
	contexts := slices.Clone(protection.RequiredStatusChecks.Contexts)
	for _, raw := range protection.RequiredStatusChecks.Checks {
		var check struct {
			Context string `json:"context"`
		}
		if json.Unmarshal(raw, &check) != nil || strings.TrimSpace(check.Context) == "" {
			return "blocked", ""
		}
		contexts = append(contexts, check.Context)
	}
	for _, required := range t.Task.Workflow.RequiredChecks {
		if !slices.Contains(contexts, required) {
			return "blocked", ""
		}
	}
	var rulesets []json.RawMessage
	status, err = p.request(ctx, token, http.MethodGet, repo+"/rulesets?includes_parents=true&per_page=100", nil, &rulesets)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if rulesets == nil || len(rulesets) != 0 {
		return "blocked", ""
	}
	if *pr.Draft {
		if state := p.reviewsClear(ctx, token, prURL); state != "" {
			return state, ""
		}
		if p.preview {
			return "draft", ""
		}
		if t.MergeAction != "draft" {
			return "blocked", ""
		}
		if err := p.Store.BeginAgentMergeWrite(ctx, p.WorkerID, t); err != nil {
			return "retry", ""
		}
		var result struct {
			Data struct {
				Ready struct {
					PullRequest struct {
						ID      string `json:"id"`
						IsDraft *bool  `json:"isDraft"`
					} `json:"pullRequest"`
				} `json:"markPullRequestReadyForReview"`
			} `json:"data"`
			Errors []json.RawMessage `json:"errors"`
		}
		status, err = p.request(ctx, token, http.MethodPost, graphql, map[string]any{"query": "mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{id isDraft}}}", "variables": map[string]string{"id": pr.NodeID}}, &result)
		if err != nil || status != 200 || len(result.Errors) != 0 || result.Data.Ready.PullRequest.ID != pr.NodeID || result.Data.Ready.PullRequest.IsDraft == nil || *result.Data.Ready.PullRequest.IsDraft {
			return "retry", ""
		}
		var ready pull
		status, err = p.request(ctx, token, http.MethodGet, prURL, nil, &ready)
		if err != nil || status != 200 || !matches(t, ready) || *ready.Draft || *ready.Merged || ready.State != "open" || ready.Base.SHA != j.BaseSHA {
			return "blocked", ""
		}
		return "ready", ""
	}
	var graph struct {
		Data struct {
			Node struct {
				ID, HeadRefOid, BaseRefOid, MergeStateStatus, Mergeable string
				ReviewDecision                                          json.RawMessage `json:"reviewDecision"`
				IsDraft                                                 *bool           `json:"isDraft"`
			} `json:"node"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	status, err = p.request(ctx, token, http.MethodPost, graphql, map[string]any{"query": "query($id:ID!){node(id:$id){... on PullRequest{id headRefOid baseRefOid reviewDecision mergeStateStatus mergeable isDraft}}}", "variables": map[string]string{"id": pr.NodeID}}, &graph)
	if err != nil || status != 200 || len(graph.Errors) != 0 {
		return "retry", ""
	}
	n := graph.Data.Node
	if n.ID != pr.NodeID || n.HeadRefOid != t.Acceptance.HeadSHA || n.BaseRefOid != j.BaseSHA || n.IsDraft == nil || *n.IsDraft || len(n.ReviewDecision) == 0 {
		return "blocked", ""
	}
	// Check every native review even when the required-review decision is
	// still pending: an outstanding request for changes is a human hold.
	if state := p.reviewsClear(ctx, token, prURL); state != "" {
		return state, ""
	}
	decision := ""
	if string(n.ReviewDecision) != "null" && json.Unmarshal(n.ReviewDecision, &decision) != nil {
		return "blocked", ""
	}
	if decision == "CHANGES_REQUESTED" {
		return "blocked", ""
	}
	if decision == "REVIEW_REQUIRED" || approvalRequired && decision == "" {
		// No write was attempted. The store's ready state reschedules without
		// consuming the bounded ambiguous-mutation retry budget.
		return "ready", ""
	}
	if decision != "" && decision != "APPROVED" {
		return "blocked", ""
	}
	if n.Mergeable == "UNKNOWN" || n.MergeStateStatus == "UNKNOWN" || n.MergeStateStatus == "PENDING" || n.MergeStateStatus == "BLOCKED" {
		return "ready", ""
	}
	if n.Mergeable != "MERGEABLE" || n.MergeStateStatus != "CLEAN" {
		return "blocked", ""
	}
	if p.preview {
		return "eligible", ""
	}
	if t.MergeAction != "eligible" {
		return "blocked", ""
	}
	if err := p.Store.BeginAgentMergeWrite(ctx, p.WorkerID, t); err != nil {
		return "retry", ""
	}
	var merged struct {
		Merged *bool  `json:"merged"`
		SHA    string `json:"sha"`
	}
	status, err = p.request(ctx, token, http.MethodPut, prURL+"/merge", map[string]string{"sha": t.Acceptance.HeadSHA}, &merged)
	// Even a timeout can follow a successful write. Never resend the PUT.
	responseConfirmed := err == nil && status == 200 && merged.Merged != nil && *merged.Merged && validSHA(merged.SHA)
	// A response alone is not a settled receipt: confirm the provider still
	// identifies this exact PR and head as merged with the same merge commit.
	var confirmed pull
	status, err = p.request(ctx, token, http.MethodGet, prURL, nil, &confirmed)
	if err != nil || status != 200 {
		return "retry", ""
	}
	if !matches(t, confirmed) || !*confirmed.Merged || !validSHA(confirmed.MergeCommitSHA) || (responseConfirmed && confirmed.MergeCommitSHA != merged.SHA) {
		return "retry", ""
	}
	return "merged", confirmed.MergeCommitSHA
}

func (p Processor) reviewsClear(ctx context.Context, token, prURL string) string {
	type review struct {
		ID          int64      `json:"id"`
		State       string     `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
		User        *struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	type lastReview struct {
		at    time.Time
		id    int64
		state string
	}
	latest := map[int64]lastReview{}
	for page := 1; page <= 10; page++ {
		var reviews []review
		status, err := p.request(ctx, token, http.MethodGet, prURL+"/reviews?per_page=100&page="+strconv.Itoa(page), nil, &reviews)
		if err != nil || status != 200 {
			return readFailure(status)
		}
		if reviews == nil || len(reviews) > 100 {
			return "blocked"
		}
		for _, r := range reviews {
			if r.State == "PENDING" {
				continue
			}
			if r.State != "APPROVED" && r.State != "CHANGES_REQUESTED" && r.State != "DISMISSED" && r.State != "COMMENTED" {
				return "blocked"
			}
			if r.State == "COMMENTED" {
				continue
			}
			if r.ID < 1 || r.User == nil || r.User.ID < 1 || r.SubmittedAt == nil || r.SubmittedAt.IsZero() {
				return "blocked"
			}
			previous := latest[r.User.ID]
			if r.SubmittedAt.After(previous.at) || r.SubmittedAt.Equal(previous.at) && r.ID > previous.id {
				latest[r.User.ID] = lastReview{*r.SubmittedAt, r.ID, r.State}
			}
		}
		if len(reviews) < 100 {
			for _, r := range latest {
				if r.state == "CHANGES_REQUESTED" {
					return "blocked"
				}
			}
			return ""
		}
	}
	return "blocked"
}

func matches(t store.AgentWorkflowTarget, pr pull) bool {
	digest := sha256.Sum256([]byte(t.Task.ExecutionBranch))
	marker := "<!-- open-review-agent:" + hex.EncodeToString(digest[:]) + " -->"
	return pr.Head.Repo.ID > 0 && pr.Base.Repo.ID == pr.Head.Repo.ID && strconv.FormatInt(pr.Head.Repo.ID, 10) == t.RepositoryID && pr.Number == t.Job.ReviewNumber && pr.Draft != nil && pr.Merged != nil && strings.Contains(pr.Body, marker) && pr.Head.Repo.FullName == t.Job.Repository && pr.Base.Repo.FullName == t.Job.Repository && pr.Head.Ref == t.Task.ExecutionBranch && pr.Base.Ref == t.Job.BaseRef && pr.Head.SHA == t.Acceptance.HeadSHA
}

func readFailure(status int) string {
	if status == 401 || status == 403 || status == 404 || status == 422 {
		return "blocked"
	}
	return "retry"
}

func (p Processor) request(ctx context.Context, token, method, endpoint string, body any, out any) (int, error) {
	if p.preview && method != http.MethodGet {
		data, ok := body.(map[string]any)
		query, _ := data["query"].(string)
		if !ok || method != http.MethodPost || !strings.HasPrefix(query, "query(") || strings.Contains(query, "mutation") {
			return 0, errors.New("preview permits only reads")
		}
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := p.HTTPClient
	if client == nil {
		client = providertransport.NewClient(p.AllowPrivateNetworks)
	}
	res, err := httpguard.NoRedirects(client, 20*time.Second).Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return res.StatusCode, fmt.Errorf("invalid provider response")
	}
	if (strings.Contains(endpoint, "/protected_branches?") || strings.Contains(endpoint, "/rulesets?")) && (res.Header.Get("X-Next-Page") != "" || strings.Contains(res.Header.Get("Link"), `rel="next"`)) {
		return res.StatusCode, errors.New("incomplete branch policy")
	}
	if res.StatusCode == 200 && json.Unmarshal(raw, out) != nil {
		return res.StatusCode, fmt.Errorf("invalid provider response")
	}
	return res.StatusCode, nil
}
