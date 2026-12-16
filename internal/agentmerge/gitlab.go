package agentmerge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type gitLabMR struct {
	IID                 int    `json:"iid"`
	ProjectID           int64  `json:"project_id"`
	SourceProjectID     int64  `json:"source_project_id"`
	TargetProjectID     int64  `json:"target_project_id"`
	SourceBranch        string `json:"source_branch"`
	TargetBranch        string `json:"target_branch"`
	SHA                 string `json:"sha"`
	State               string `json:"state"`
	Description         string `json:"description"`
	Draft               *bool  `json:"draft"`
	DetailedMergeStatus string `json:"detailed_merge_status"`
	MergeCommitSHA      string `json:"merge_commit_sha"`
	SquashCommitSHA     string `json:"squash_commit_sha"`
	Squash              *bool  `json:"squash"`
	Diverged            *int   `json:"diverged_commits_count"`
	DiffRefs            *struct {
		BaseSHA  string `json:"base_sha"`
		StartSHA string `json:"start_sha"`
		HeadSHA  string `json:"head_sha"`
	} `json:"diff_refs"`
	HeadPipeline *struct {
		ProjectID int64  `json:"project_id"`
		SHA       string `json:"sha"`
		Status    string `json:"status"`
	} `json:"head_pipeline"`
}

func gitLabMatches(t store.AgentWorkflowTarget, id int64, mr gitLabMR) bool {
	digest := sha256.Sum256([]byte(t.Task.ExecutionBranch))
	return id > 0 && mr.IID == t.Job.ReviewNumber && mr.ProjectID == id && mr.SourceProjectID == id && mr.TargetProjectID == id && mr.SourceBranch == t.Job.HeadRef && mr.TargetBranch == t.Job.BaseRef && mr.SHA == t.Job.HeadSHA && mr.Draft != nil && strings.Contains(mr.Description, "<!-- open-review-agent:"+hex.EncodeToString(digest[:])+" -->")
}

// A merge request's source sha is not necessarily the resulting commit.
// A fast-forward without squash has no merge commit, and the source is the
// result; a squash has its own provider-reported resulting commit.
func gitLabReceipt(mr gitLabMR, fastForward bool) string {
	if mr.State != "merged" || mr.Squash == nil {
		return ""
	}
	if mr.MergeCommitSHA != "" {
		if validSHA(mr.MergeCommitSHA) {
			return mr.MergeCommitSHA
		}
		return ""
	}
	if *mr.Squash {
		if validSHA(mr.SquashCommitSHA) {
			return mr.SquashCommitSHA
		}
		return ""
	}
	if fastForward && validSHA(mr.SHA) {
		return mr.SHA
	}
	return ""
}

func (p Processor) processGitLab(ctx context.Context, t store.AgentWorkflowTarget) (string, string) {
	j := t.Job
	if p.Resolver == nil || j.TenantID == uuid.Nil || j.InstallationID == uuid.Nil || t.Task.ID == uuid.Nil || t.Attempt.ID == uuid.Nil || !t.Task.Workflow.Enabled || t.Acceptance.Decision == "changes_requested" || t.Acceptance.State == "superseded" || j.InstallationExternalID == "" || j.Provider != t.Task.Provider || j.APIBaseURL != t.Task.APIBaseURL || j.Repository != t.Task.Repository || j.TenantID != t.Task.TenantID || j.InstallationID != t.Task.InstallationID || t.Attempt.TaskID != t.Task.ID || t.Acceptance.TaskID != t.Task.ID || t.Acceptance.AttemptID != t.Attempt.ID || t.Attempt.State != "succeeded" || t.Attempt.PullRequestNumber < 1 || j.ReviewNumber != t.Attempt.PullRequestNumber || t.Attempt.BranchName == "" || t.Attempt.BranchName != t.Task.ExecutionBranch || j.HeadRef != t.Attempt.BranchName || t.Attempt.HeadSHA != t.Acceptance.HeadSHA || j.HeadSHA != t.Acceptance.HeadSHA || !validSHA(j.HeadSHA) || !validSHA(j.BaseSHA) || j.BaseRef == "" {
		return "blocked", ""
	}
	const prefix = "secret://provider/gitlab-oauth/"
	credentialID, err := uuid.Parse(strings.TrimPrefix(j.CredentialRef, prefix))
	if !managedMerge(j) && (!strings.HasPrefix(j.CredentialRef, prefix) || err != nil || credentialID == uuid.Nil || j.CredentialRef != prefix+credentialID.String()) {
		return "blocked", ""
	}
	base, err := url.Parse(j.APIBaseURL)
	if err != nil || p.TrustedGitLabAPIBase == "" || j.APIBaseURL != p.TrustedGitLabAPIBase || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || !strings.HasSuffix(base.Path, "/api/v4") {
		return "blocked", ""
	}
	parts := strings.Split(j.Repository, "/")
	if len(parts) < 2 {
		return "blocked", ""
	}
	expectedProjectID := p.TrustedGitLabProjectIDs[j.Repository]
	if expectedProjectID <= 0 || strconv.FormatInt(expectedProjectID, 10) != t.RepositoryID || p.TrustedGitLabVersion == "" {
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
	var version struct {
		Version string `json:"version"`
	}
	if code, e := p.request(ctx, token, http.MethodGet, root+"/version", nil, &version); e != nil || code != 200 {
		return readFailure(code), ""
	}
	if version.Version != p.TrustedGitLabVersion {
		return "blocked", ""
	}
	pathURL := root + "/projects/" + url.PathEscape(j.Repository)
	var project struct {
		ID           int64  `json:"id"`
		Path         string `json:"path_with_namespace"`
		MergeMethod  string `json:"merge_method"`
		Pipeline     *bool  `json:"only_allow_merge_if_pipeline_succeeds"`
		AllowSkipped *bool  `json:"allow_merge_on_skipped_pipeline"`
		AllChecks    *bool  `json:"only_allow_merge_if_all_status_checks_passed"`
		Discussions  *bool  `json:"only_allow_merge_if_all_discussions_are_resolved"`
		MergeTrains  *bool  `json:"merge_trains_enabled"`
		Permissions  *struct {
			ProjectAccess json.RawMessage `json:"project_access"`
			GroupAccess   json.RawMessage `json:"group_access"`
		} `json:"permissions"`
	}
	status, err := p.request(ctx, token, http.MethodGet, pathURL, nil, &project)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if project.ID != expectedProjectID || project.Path != j.Repository {
		return "blocked", ""
	}
	projectURL := root + "/projects/" + strconv.FormatInt(project.ID, 10)
	mrURL := projectURL + "/merge_requests/" + strconv.Itoa(j.ReviewNumber)
	var mr gitLabMR
	status, err = p.request(ctx, token, http.MethodGet, mrURL+"?include_diverged_commits_count=true", nil, &mr)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if !gitLabMatches(t, project.ID, mr) {
		return "blocked", ""
	}
	if mr.State == "merged" {
		if sha := gitLabReceipt(mr, project.MergeMethod == "ff"); sha != "" {
			return "merged", sha
		}
		return "retry", ""
	}
	if mr.State != "opened" || mr.DiffRefs == nil || mr.DiffRefs.HeadSHA != j.HeadSHA || mr.DiffRefs.StartSHA != j.BaseSHA || mr.DiffRefs.BaseSHA != j.BaseSHA || mr.Diverged == nil || *mr.Diverged != 0 {
		return "blocked", ""
	}
	if project.MergeMethod != "ff" || project.Pipeline == nil || !*project.Pipeline || project.AllowSkipped == nil || *project.AllowSkipped || project.AllChecks == nil || !*project.AllChecks || project.Discussions == nil || !*project.Discussions || project.MergeTrains == nil || *project.MergeTrains || project.Permissions == nil || !gitLabDeveloper(project.Permissions.ProjectAccess, project.Permissions.GroupAccess) {
		return "blocked", ""
	}
	var user struct {
		IsAdmin *bool `json:"is_admin"`
	}
	status, err = p.request(ctx, token, http.MethodGet, root+"/user", nil, &user)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if user.IsAdmin == nil || *user.IsAdmin {
		return "blocked", ""
	}
	var branch struct {
		Name      string `json:"name"`
		Protected *bool  `json:"protected"`
		Commit    struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	status, err = p.request(ctx, token, http.MethodGet, projectURL+"/repository/branches/"+url.PathEscape(j.BaseRef), nil, &branch)
	if err != nil || status != 200 {
		return readFailure(status), ""
	}
	if branch.Name != j.BaseRef || branch.Protected == nil || !*branch.Protected || branch.Commit.ID != j.BaseSHA {
		return "blocked", ""
	}
	codeOwners, state := p.gitLabProtection(ctx, token, projectURL, j.BaseRef)
	if state != "" {
		return state, ""
	}
	if state := p.gitLabReviews(ctx, token, mrURL); state != "" {
		return state, ""
	}
	if state := p.gitLabApprovals(ctx, token, mrURL, codeOwners); state != "" {
		return state, ""
	}
	if mr.HeadPipeline == nil || mr.HeadPipeline.ProjectID != project.ID || mr.HeadPipeline.SHA != j.HeadSHA {
		return "blocked", ""
	}
	if mr.HeadPipeline.Status == "running" || mr.HeadPipeline.Status == "pending" || mr.HeadPipeline.Status == "created" {
		return "ready", ""
	}
	if mr.HeadPipeline.Status != "success" {
		return "blocked", ""
	}
	if *mr.Draft {
		if mr.DetailedMergeStatus != "draft_status" {
			return "blocked", ""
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
				SetDraft struct {
					Errors       []string `json:"errors"`
					MergeRequest *struct {
						IID   string `json:"iid"`
						Draft *bool  `json:"draft"`
					} `json:"mergeRequest"`
				} `json:"mergeRequestSetDraft"`
			} `json:"data"`
			Errors []json.RawMessage `json:"errors"`
		}
		graphql := strings.TrimSuffix(root, "/api/v4") + "/api/graphql"
		status, err = p.request(ctx, token, http.MethodPost, graphql, map[string]any{"query": "mutation($project:ID!,$iid:String!){mergeRequestSetDraft(input:{projectPath:$project,iid:$iid,draft:false}){errors mergeRequest{iid draft}}}", "variables": map[string]string{"project": j.Repository, "iid": strconv.Itoa(j.ReviewNumber)}}, &result)
		if err != nil || status != 200 || len(result.Errors) != 0 || len(result.Data.SetDraft.Errors) != 0 || result.Data.SetDraft.MergeRequest == nil || result.Data.SetDraft.MergeRequest.IID != strconv.Itoa(j.ReviewNumber) || result.Data.SetDraft.MergeRequest.Draft == nil || *result.Data.SetDraft.MergeRequest.Draft {
			return "retry", ""
		}
		var ready gitLabMR
		status, err = p.request(ctx, token, http.MethodGet, mrURL, nil, &ready)
		if err != nil || status != 200 || !gitLabMatches(t, project.ID, ready) || *ready.Draft || ready.State != "opened" || ready.DiffRefs == nil || ready.DiffRefs.StartSHA != j.BaseSHA {
			return "blocked", ""
		}
		return "ready", ""
	}
	switch mr.DetailedMergeStatus {
	case "checking", "preparing", "approvals_syncing", "ci_still_running", "not_approved":
		return "ready", ""
	case "mergeable":
	default:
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
	var response gitLabMR
	status, err = p.request(ctx, token, http.MethodPut, mrURL+"/merge", map[string]any{"sha": j.HeadSHA, "should_remove_source_branch": false}, &response)
	responseConfirmed := err == nil && status == 200 && response.State == "merged"
	// Even a successful response may precede async completion; only a fresh
	// read of this same source and MR can establish the actual receipt.
	var confirmed gitLabMR
	status, err = p.request(ctx, token, http.MethodGet, mrURL, nil, &confirmed)
	if err != nil || status != 200 || !gitLabMatches(t, project.ID, confirmed) {
		return "retry", ""
	}
	if sha := gitLabReceipt(confirmed, project.MergeMethod == "ff"); sha != "" {
		if responseConfirmed && (!gitLabMatches(t, project.ID, response) || gitLabReceipt(response, true) != sha) {
			return "blocked", ""
		}
		return "merged", sha
	}
	return "retry", ""
}

func gitLabDeveloper(project, group json.RawMessage) bool {
	if len(project) == 0 || len(group) == 0 {
		return false
	}
	maxLevel := 0
	for _, raw := range []json.RawMessage{project, group} {
		if string(raw) == "null" {
			continue
		}
		var access struct {
			Level      *int            `json:"access_level"`
			MemberRole json.RawMessage `json:"member_role_id"`
		}
		if json.Unmarshal(raw, &access) != nil || access.Level == nil || *access.Level < 0 || *access.Level > 30 || len(access.MemberRole) == 0 || string(access.MemberRole) != "null" {
			return false
		}
		if *access.Level > maxLevel {
			maxLevel = *access.Level
		}
	}
	return maxLevel == 30
}

func (p Processor) gitLabProtection(ctx context.Context, token, projectURL, branch string) (bool, string) {
	var all []struct {
		Name       string `json:"name"`
		Force      *bool  `json:"allow_force_push"`
		CodeOwners *bool  `json:"code_owner_approval_required"`
		Merge      []struct {
			Level       *int `json:"access_level"`
			UserID      *int `json:"user_id"`
			GroupID     *int `json:"group_id"`
			DeployKeyID *int `json:"deploy_key_id"`
		} `json:"merge_access_levels"`
		Push []struct {
			Level       *int `json:"access_level"`
			UserID      *int `json:"user_id"`
			GroupID     *int `json:"group_id"`
			DeployKeyID *int `json:"deploy_key_id"`
		} `json:"push_access_levels"`
	}
	status, err := p.request(ctx, token, http.MethodGet, projectURL+"/protected_branches?per_page=100", nil, &all)
	if err != nil || status != 200 {
		return false, readFailure(status)
	}
	// Refuse wildcards and pagination: their effective access may be more permissive.
	if len(all) != 1 || all[0].Name != branch || all[0].Force == nil || *all[0].Force || all[0].CodeOwners == nil || len(all[0].Merge) != 1 || len(all[0].Push) != 1 || all[0].Merge[0].Level == nil || *all[0].Merge[0].Level != 30 || all[0].Merge[0].UserID != nil || all[0].Merge[0].GroupID != nil || all[0].Merge[0].DeployKeyID != nil || all[0].Push[0].Level == nil || *all[0].Push[0].Level != 0 || all[0].Push[0].UserID != nil || all[0].Push[0].GroupID != nil || all[0].Push[0].DeployKeyID != nil {
		return false, "blocked"
	}
	return *all[0].CodeOwners, ""
}

func (p Processor) gitLabReviews(ctx context.Context, token, mrURL string) string {
	for page := 1; page <= 10; page++ {
		var reviews []struct {
			State string `json:"state"`
			User  *struct {
				ID int64 `json:"id"`
			} `json:"user"`
		}
		status, err := p.request(ctx, token, http.MethodGet, mrURL+"/reviewers?per_page=100&page="+strconv.Itoa(page), nil, &reviews)
		if err != nil || status != 200 {
			return readFailure(status)
		}
		if reviews == nil || len(reviews) > 100 {
			return "blocked"
		}
		for _, r := range reviews {
			if r.User == nil || r.User.ID <= 0 {
				return "blocked"
			}
			switch r.State {
			case "requested_changes":
				return "blocked"
			case "unreviewed", "review_started", "reviewed", "approved", "unapproved":
			default:
				return "blocked"
			}
		}
		if len(reviews) < 100 {
			return ""
		}
	}
	return "blocked"
}

func (p Processor) gitLabApprovals(ctx context.Context, token, mrURL string, codeOwners bool) string {
	var a struct {
		Approved  *bool             `json:"approved"`
		Required  *int              `json:"approvals_required"`
		Left      *int              `json:"approvals_left"`
		RulesLeft []json.RawMessage `json:"approval_rules_left"`
		Invalid   []json.RawMessage `json:"invalid_approvers_rules"`
	}
	status, err := p.request(ctx, token, http.MethodGet, mrURL+"/approvals", nil, &a)
	if err != nil || status != 200 {
		return readFailure(status)
	}
	if a.Approved == nil || a.Required == nil || *a.Required < 0 || a.Left == nil || *a.Left < 0 || a.RulesLeft == nil || a.Invalid == nil || len(a.Invalid) != 0 {
		return "blocked"
	}
	var state struct {
		Overwritten *bool `json:"approval_rules_overwritten"`
		Rules       []struct {
			Type       string `json:"rule_type"`
			Required   *int   `json:"approvals_required"`
			Approved   *bool  `json:"approved"`
			Hidden     *bool  `json:"contains_hidden_groups"`
			Overridden *bool  `json:"overridden"`
		} `json:"rules"`
	}
	status, err = p.request(ctx, token, http.MethodGet, mrURL+"/approval_state", nil, &state)
	if err != nil || status != 200 {
		return readFailure(status)
	}
	if state.Overwritten == nil || *state.Overwritten || state.Rules == nil {
		return "blocked"
	}
	codeOwnerRule := false
	requiredRule := false
	for _, rule := range state.Rules {
		if rule.Type != "regular" && rule.Type != "any_approver" && rule.Type != "code_owner" || rule.Required == nil || *rule.Required < 0 || rule.Approved == nil || rule.Hidden == nil || *rule.Hidden || rule.Overridden == nil || *rule.Overridden {
			return "blocked"
		}
		if *rule.Required > 0 && !*rule.Approved {
			return "ready"
		}
		if *rule.Required > 0 {
			requiredRule = true
		}
		if rule.Type == "code_owner" && *rule.Required > 0 && *rule.Approved {
			codeOwnerRule = true
		}
	}
	if codeOwners && !codeOwnerRule || *a.Required > 0 && !requiredRule && *a.Left == 0 {
		return "blocked"
	}
	if !*a.Approved || *a.Left > 0 || len(a.RulesLeft) > 0 {
		return "ready"
	}
	return ""
}
