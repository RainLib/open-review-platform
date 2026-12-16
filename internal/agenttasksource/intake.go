package agenttasksource

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// ScanIssues reads one bounded page from the registered origin. Never follow
// provider pagination URLs. Selection is made by the ordinary admission path.
func (r Resolver) ScanIssues(ctx context.Context, s domain.IssueScan) ([]domain.ProviderIssueEvent, bool, error) {
	scope := identity.RepositoryIdentity{Provider: s.Provider, APIBaseURL: s.APIBaseURL, Repository: s.Repository}
	base, err := trustedAPIBase(s.APIBaseURL, s.Provider == domain.ProviderGitLab && r.AllowGitLabHTTP)
	if err != nil || r.Resolver == nil || s.ID == uuid.Nil || s.Page < 1 || s.Since.IsZero() || !scope.Valid() {
		return nil, false, fmt.Errorf("invalid Issue scan")
	}
	token, err := r.Resolver.Resolve(ctx, s.ReviewJob)
	if err != nil || token == "" {
		return nil, false, fmt.Errorf("Issue scan identity unavailable")
	}
	params := url.Values{"page": {strconv.Itoa(s.Page)}, "per_page": {"20"}, "state": {"all"}}
	since := s.Since.UTC().Format(time.RFC3339)
	endpoint := base + "/projects/" + url.PathEscape(s.Repository) + "/issues"
	if s.Provider == domain.ProviderGitHub {
		endpoint = base + "/repos/" + s.Repository + "/issues"
		params.Set("sort", "updated")
		params.Set("direction", "asc")
		params.Set("since", since)
	} else {
		params.Set("scope", "all")
		params.Set("order_by", "updated_at")
		params.Set("sort", "asc")
		params.Set("updated_after", since)
	}
	var rows []struct {
		Assignees                       []json.RawMessage
		Assignee                        *json.RawMessage
		Number, IID                     int
		Title, Body, Description, State string
		Updated                         time.Time `json:"updated_at"`
		PR                              *struct{} `json:"pull_request"`
		User                            struct{ Login, Type string }
		Author                          struct {
			Username string
			Bot      bool
		}
		Labels []json.RawMessage
	}
	if err := r.getJSON(ctx, endpoint+"?"+params.Encode(), token, s.Provider, &rows); err != nil {
		return nil, false, err
	}
	var events []domain.ProviderIssueEvent
	for _, row := range rows {
		if row.PR != nil {
			continue
		}
		number, body, author, action := row.Number, row.Body, row.User.Login, "edited"
		if s.Provider == domain.ProviderGitLab {
			number, body, author, action = row.IID, row.Description, row.Author.Username, "update"
			if row.Author.Bot || strings.HasSuffix(strings.ToLower(author), "-bot") {
				continue
			}
		} else if row.User.Type != "User" {
			continue
		}
		if number <= 0 || row.Updated.IsZero() || author == "" || strings.TrimSpace(row.Title) == "" || strings.Contains(body, domain.WorkPlanMarkerPrefix) || strings.Contains(body, "open-review-platform:external-issue:") {
			continue
		}
		switch row.State {
		case "closed":
			action = "closed"
		case "open", "opened":
		default:
			continue
		}
		title := []rune(strings.TrimSpace(row.Title))
		if len(title) > 500 {
			title = title[:500]
		}
		description := []rune(strings.TrimSpace(body))
		if len(description) > 30000 {
			description = description[:30000]
		}
		e := domain.ProviderIssueEvent{AssigneeIDs: domain.IssueAssigneeIDs(row.Assignees, row.Assignee, nil), Assigned: len(row.Assignees) > 0 || row.Assignee != nil, Provider: s.Provider, APIBaseURL: s.APIBaseURL, InstallationExternalID: s.InstallationExternalID, Repository: s.Repository, EventName: "issue-reconciliation", Action: action, IssueNumber: number, Title: string(title), Body: string(description), Author: author, AuthorType: "User", ReceivedAt: time.Now().UTC(), SourceTime: row.Updated, ScanClaimID: s.ID}
		for _, raw := range row.Labels {
			var label string
			if s.Provider == domain.ProviderGitHub {
				var l struct{ Name string }
				err = json.Unmarshal(raw, &l)
				label = l.Name
			} else {
				err = json.Unmarshal(raw, &label)
			}
			if err != nil || label == "" {
				return nil, false, fmt.Errorf("invalid Issue labels")
			}
			e.Labels = append(e.Labels, label)
		}
		e.DeliveryID = fmt.Sprintf("sync-%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%s/%d/%s/%s/%s", s.TenantID, s.APIBaseURL, s.Repository, number, action, row.Updated.UTC(), domain.AgentAutomaticIssueRevision(s.Provider, s.APIBaseURL, s.Repository, number, e.Title, e.Body, e.Labels)))))
		events = append(events, e)
	}
	return events, len(rows) >= 20, nil
}

// CheckPlannerParent reuses source capture's origin, revision and open-Issue checks.
func (r Resolver) CheckPlannerParent(ctx context.Context, j domain.ReviewJob, revision, label string) error {
	if r.Resolver == nil || label == "" {
		return ErrIssueSourceStale
	}
	token, e := r.Resolver.Resolve(ctx, j)
	if e != nil || token == "" {
		return ErrIssueSourceStale
	}
	s, e := r.readIssue(ctx, domain.AgentTask{Provider: j.Provider, APIBaseURL: j.APIBaseURL, Repository: j.Repository, OriginNumber: j.ReviewNumber, OriginKind: "issue", OriginRevision: revision}, token)
	if e != nil {
		return e
	}
	for _, v := range s.Labels {
		if v == label && !strings.Contains(s.Body, domain.WorkPlanMarkerPrefix) {
			return nil
		}
	}
	return ErrIssueSourceStale
}
