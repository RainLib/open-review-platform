// Package identity binds native Issue work to its exact provider and delivery
// destination without granting credentials or importing the source worker.
package identity

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
)

// RepositoryIdentity is scoped to an exact provider API installation, including
// a self-managed instance's URL prefix. It is not a clone or user-facing URL.
type RepositoryIdentity struct {
	Provider   domain.Provider `json:"provider"`
	APIBaseURL string          `json:"api_base_url"`
	Repository string          `json:"repository"`
}

// Valid checks the repository coordinate, not whether the deployment grants
// access. Plain HTTP is reserved for GitLab's separate development-only gate.
func (repo RepositoryIdentity) Valid() bool {
	api, err := url.Parse(repo.APIBaseURL)
	if !repo.Provider.Valid() || err != nil || api.Hostname() == "" ||
		api.Opaque != "" || api.User != nil || api.ForceQuery || api.RawQuery != "" ||
		api.Fragment != "" || api.RawPath != "" || api.String() != repo.APIBaseURL ||
		(api.Path != "" && (path.Clean(api.Path) != api.Path || strings.HasSuffix(api.Path, "/"))) ||
		(api.Scheme != "https" && !(repo.Provider == domain.ProviderGitLab && api.Scheme == "http")) {
		return false
	}
	parts := strings.Split(repo.Repository, "/")
	if len(parts) < 2 || (repo.Provider == domain.ProviderGitHub && len(parts) != 2) {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
		for _, c := range part {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
				return false
			}
		}
	}
	return true
}

// IssueSource is the identity of the admitted Issue, independent of where
// any code will be delivered. Reuse the stored digest formats so a worker
// can verify work admitted before or after a delivery executor migration.
type IssueSource struct {
	RepositoryIdentity
	Number   int    `json:"issue_number"`
	Revision string `json:"issue_revision"`
}

func IssueSourceFromTask(task domain.AgentTask) (IssueSource, error) {
	source := IssueSource{
		RepositoryIdentity: RepositoryIdentity{Provider: task.Provider, APIBaseURL: task.APIBaseURL, Repository: task.Repository},
		Number:             task.OriginNumber,
		Revision:           task.OriginRevision,
	}
	if task.OriginKind != "issue" || !source.Valid() || (task.RequestedBy == "policy:auto" && !source.LabelsBound()) {
		return IssueSource{}, fmt.Errorf("agent Issue source identity is invalid")
	}
	return source, nil
}

func (source IssueSource) Valid() bool {
	prefix, hash, ok := strings.Cut(source.Revision, ":")
	if !source.RepositoryIdentity.Valid() || source.Number < 1 || !ok ||
		(prefix != "issue-sha256" && prefix != "issue-labels-sha256") || len(hash) != 64 || hash != strings.ToLower(hash) {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// LabelsBound reports whether the admitted revision also freezes Issue labels.
func (source IssueSource) LabelsBound() bool {
	return strings.HasPrefix(source.Revision, "issue-labels-sha256:")
}

// MatchesContent also checks the exact normalized label set for automatic
// candidates. A pasted revision from another provider, instance, repository,
// or Issue cannot match even when the Issue text is identical.
func (source IssueSource) MatchesContent(title, body string, labels []string) bool {
	title = strings.TrimSpace(title)
	// The retained digest joins normalized fields with newlines. Bound the
	// single-line fields so that only the body may contain field separators.
	if !source.Valid() || title == "" || strings.ContainsAny(title, "\r\n") {
		return false
	}
	if source.LabelsBound() {
		for _, label := range labels {
			if strings.ContainsAny(strings.TrimSpace(label), "\r\n") {
				return false
			}
		}
		return source.Revision == domain.AgentAutomaticIssueRevision(source.Provider, source.APIBaseURL, source.Repository, source.Number, title, body, labels)
	}
	return source.Revision == domain.AgentIssueRevision(source.Provider, source.APIBaseURL, source.Repository, source.Number, title, body)
}

type NativeDeliveryKind string

const (
	GitHubPullRequest  NativeDeliveryKind = "pull_request"
	GitLabMergeRequest NativeDeliveryKind = "merge_request"
)

// NativeDeliveryTarget is the permitted destination of an Issue task. It
// carries no Issue number (which does not identify the new PR/MR), provider
// credentials or user/model-selected clone URL.
type NativeDeliveryTarget struct {
	RepositoryIdentity
	Kind         NativeDeliveryKind `json:"kind"`
	SourceBranch string             `json:"source_branch"`
	TargetBranch string             `json:"target_branch"`
}

// DeliveryTargetForIssue derives the only v1 destination from the existing
// persisted task envelope. The branch in SourceBaseRef was resolved from the
// provider and frozen before planning. The branch the agent may push is
// allocated by Open Review, never taken from the Issue.
func DeliveryTargetForIssue(task domain.AgentTask) (NativeDeliveryTarget, error) {
	source, err := IssueSourceFromTask(task)
	if err != nil {
		return NativeDeliveryTarget{}, err
	}
	kind := GitHubPullRequest
	if source.Provider == domain.ProviderGitLab {
		kind = GitLabMergeRequest
	}
	if !strings.HasPrefix(task.ExecutionBranch, "agent/") || !ValidBranch(task.ExecutionBranch) ||
		!ValidBranch(task.SourceBaseRef) || task.SourceBaseRef == task.ExecutionBranch {
		return NativeDeliveryTarget{}, fmt.Errorf("native Issue delivery branch constraint is invalid")
	}
	return NativeDeliveryTarget{
		RepositoryIdentity: source.RepositoryIdentity,
		Kind:               kind,
		SourceBranch:       task.ExecutionBranch,
		TargetBranch:       task.SourceBaseRef,
	}, nil
}

// ValidateFor rejects any destination other than the one frozen by the
// approved task, including a fork, another instance, or a different base.
func (target NativeDeliveryTarget) ValidateFor(task domain.AgentTask) error {
	expected, err := DeliveryTargetForIssue(task)
	if err != nil {
		return err
	}
	if target != expected {
		return fmt.Errorf("native Issue delivery target differs from the admitted task")
	}
	return nil
}

// ValidBranch accepts a literal branch name, not a full ref or rev expression.
func ValidBranch(branch string) bool {
	if len(branch) == 0 || len(branch) > 512 || branch == "@" || strings.HasPrefix(branch, "-") ||
		strings.HasPrefix(branch, "refs/") || strings.HasSuffix(branch, ".") || strings.Contains(branch, "..") ||
		strings.Contains(branch, "@{") || strings.ContainsAny(branch, "~^:?*[\\") {
		return false
	}
	for _, char := range branch {
		if char <= 0x20 || char == 0x7f {
			return false
		}
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
