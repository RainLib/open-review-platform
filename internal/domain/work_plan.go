package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const WorkPlanIssueTopic = "work.plan.issue.create"
const WorkPlanMarkerPrefix = "<!-- open-review-work-plan-item:"

// The native Issue can already exist when its approved assignment is missing.
var ErrWorkPlanAssigneeUnconfirmed = errors.New("approved assignee was not confirmed on an open provider Issue")

var workPlanKey = regexp.MustCompile("^[a-z][a-z0-9-]{0,39}$")
var orcaRunID = regexp.MustCompile(`^run_[A-Za-z0-9_-]{1,128}$`)
var workPlanDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// WorkPlanDraft is planner output. Provider origins and credentials are resolved
// server-side from the exact workspace installation and retained inventory.
type WorkPlanDraft struct {
	// Aggregate is decoded for historical plans only. A parent Issue does not
	// change the single-repository execution model.
	Aggregate      *WorkPlanAggregateInput `json:"aggregate,omitempty"`
	ParentIssue    *WorkPlanAggregateInput `json:"parent_issue,omitempty"`
	OrcaRunID      string                  `json:"orca_run_id,omitempty"`
	IdempotencyKey uuid.UUID               `json:"idempotency_key"`
	Title          string                  `json:"title"`
	Requirement    string                  `json:"requirement"`
	Concurrency    int                     `json:"concurrency"`
	Items          []WorkPlanItemInput     `json:"items"`
}

func ValidOrcaRunID(id string) bool { return orcaRunID.MatchString(id) }

// WorkPlanOrcaBinding comes from the approved Work Plan ledger, not provider
// text. It routes the approved attempt without carrying a host or a command.
type WorkPlanOrcaBinding struct {
	PlanID       uuid.UUID `json:"plan_id"`
	PlanSHA      string    `json:"plan_sha256"`
	ItemID       uuid.UUID `json:"item_id"`
	ItemKey      string    `json:"item_key"`
	RunID        string    `json:"run_id"`
	IssueNumber  int       `json:"issue_number"`
	IssueURL     string    `json:"issue_url"`
	ContextPaths []string  `json:"context_paths,omitempty"`
}

func (b WorkPlanOrcaBinding) ValidFor(repository AggregateRepository) bool {
	return b.PlanID != uuid.Nil && b.ItemID != uuid.Nil && workPlanDigest.MatchString(b.PlanSHA) &&
		workPlanKey.MatchString(b.ItemKey) && ValidOrcaRunID(b.RunID) &&
		b.IssueURL != "" && b.IssueURL == repository.NativeIssueURL(b.IssueNumber) && validWorkPlanContextPaths(b.ContextPaths)
}

type WorkPlanItemInput struct {
	ReleaseStage       string    `json:"release_stage,omitempty"`
	Key                string    `json:"key"`
	Handling           string    `json:"handling,omitempty"`
	InstallationID     uuid.UUID `json:"installation_id"`
	Repository         string    `json:"repository"`
	AssigneeID         string    `json:"assignee_id,omitempty"`
	Title              string    `json:"title"`
	Description        string    `json:"description"`
	Scope              string    `json:"scope"`
	ContextPaths       []string  `json:"context_paths,omitempty"`
	AcceptanceCriteria []string  `json:"acceptance_criteria"`
	DependsOn          []string  `json:"depends_on"`
}

// Empty handling preserves the behavior and digest of plans created before routing.
func (n WorkPlanItemInput) HumanHandled() bool { return n.Handling == "human" }

// References are repository-relative names for reading tracked blobs at the
// task baseline. They carry no URL, credential or permission to write a file.
func validWorkPlanContextPaths(paths []string) bool {
	if len(paths) > 16 {
		return false
	}
	seen := make(map[string]bool, len(paths))
	for _, name := range paths {
		if name == "." || !fs.ValidPath(name) || len(name) > 512 || strings.TrimSpace(name) != name ||
			strings.ContainsAny(name, "\\:*?") || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 ||
			strings.Contains("/"+strings.ToLower(name)+"/", "/.git/") || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// The plan binds the account on this item's provider instance. A decimal
// string survives a round trip through the JSON editor without losing digits.
func (n WorkPlanItemInput) ProviderAssigneeID() (int64, error) {
	if n.AssigneeID == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(n.AssigneeID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != n.AssigneeID {
		return 0, fmt.Errorf("item %s needs a positive decimal provider user ID in assignee_id", n.Key)
	}
	return id, nil
}

type WorkPlanSummary struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Revision  int       `json:"revision"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

type WorkPlanDetail struct {
	WorkPlanSummary
	Draft                  WorkPlanDraft            `json:"draft"`
	AggregateSource        *WorkPlanAggregateSource `json:"aggregate_source,omitempty"`
	JointVerification      *AgentAggregateProof     `json:"joint_verification,omitempty"`
	RetiredSharedExecution bool                     `json:"retired_shared_execution,omitempty"`
	PlanSHA                string                   `json:"plan_sha256"`
	ApprovedBy             string                   `json:"approved_by,omitempty"`
	CanEdit                bool                     `json:"can_edit"`
	CanApprove             bool                     `json:"can_approve"`
	CanRetry               bool                     `json:"can_retry"`
	Items                  []WorkPlanItem           `json:"items"`
}

type WorkPlanItem struct {
	HumanDelivery       *HumanDelivery    `json:"human_delivery,omitempty"`
	DecisionRevision    int               `json:"decision_revision"`
	DecisionHandling    string            `json:"decision_handling,omitempty"`
	DecisionReason      string            `json:"decision_reason,omitempty"`
	DecisionActor       string            `json:"decision_actor,omitempty"`
	DecisionAssigneeID  string            `json:"decision_assignee_id,omitempty"`
	ConfirmedAssigneeID string            `json:"confirmed_assignee_id,omitempty"`
	ID                  uuid.UUID         `json:"id"`
	Node                WorkPlanItemInput `json:"node"`
	Provider            Provider          `json:"provider"`
	APIBaseURL          string            `json:"api_base_url"`
	IssueState          string            `json:"issue_state"`
	IssueNumber         int               `json:"issue_number,omitempty"`
	IssueURL            string            `json:"issue_url,omitempty"`
	AgentTaskID         *uuid.UUID        `json:"agent_task_id,omitempty"`
	AgentTaskState      string            `json:"agent_task_state,omitempty"`
	DraftURL            string            `json:"draft_url,omitempty"`
	DraftHeadSHA        string            `json:"draft_head_sha,omitempty"`
	AcceptanceState     string            `json:"acceptance_state,omitempty"`
	DependenciesReady   bool              `json:"dependencies_ready"`
	BlockedBy           []string          `json:"blocked_by"`
	ErrorCode           string            `json:"error_code,omitempty"`
}

type WorkPlanDecision struct {
	RequestID  uuid.UUID `json:"request_id"`
	Revision   int       `json:"revision"`
	PlanSHA    string    `json:"plan_sha256"`
	Handling   string    `json:"handling"`
	Reason     string    `json:"reason"`
	AssigneeID string    `json:"assignee_id,omitempty"`
}

type WorkPlanApproval struct {
	Revision int    `json:"revision"`
	PlanSHA  string `json:"plan_sha256"`
}

type WorkPlanEdit struct {
	Revision int           `json:"revision"`
	Draft    WorkPlanDraft `json:"draft"`
}

// NormalizeWorkPlan checks both intent shape and the DAG before a draft enters
// storage. The model cannot supply provider endpoints, lease or approval state.
func NormalizeWorkPlan(input WorkPlanDraft) (WorkPlanDraft, error) {
	input.Title, input.Requirement = strings.TrimSpace(input.Title), workPlanProse(input.Requirement)
	if input.IdempotencyKey == uuid.Nil || !workPlanText(input.Title, 3, 180, true) || !workPlanText(input.Requirement, 3, 6000, false) ||
		input.Concurrency < 1 || input.Concurrency > 8 || len(input.Items) == 0 || len(input.Items) > 12 {
		return WorkPlanDraft{}, fmt.Errorf("a draft needs a title, requirement, idempotency key, concurrency of 1–8 and 1–12 items")
	}
	if input.Aggregate != nil {
		return WorkPlanDraft{}, fmt.Errorf("shared multi-repository execution was retired; use parent_issue for independent tasks linked to a parent Issue")
	}
	if input.OrcaRunID != "" && !ValidOrcaRunID(input.OrcaRunID) {
		return WorkPlanDraft{}, fmt.Errorf("an Orca plan needs an exact Run ID")
	}
	if input.ParentIssue != nil {
		parent := *input.ParentIssue
		if parent.AnalysisID == uuid.Nil || parent.Revision < 1 {
			return WorkPlanDraft{}, fmt.Errorf("a parent Issue needs a retained analysis and revision")
		}
		input.ParentIssue = &parent
	}
	input.Items = append([]WorkPlanItemInput(nil), input.Items...)
	nodes := make(map[string][]string, len(input.Items))
	for i := range input.Items {
		n := &input.Items[i]
		if n.Handling != "" && n.Handling != "human" && n.Handling != "automation" && n.Handling != "triage" {
			return WorkPlanDraft{}, fmt.Errorf("item %s has an invalid handling route", n.Key)
		}
		if n.HumanHandled() && n.AssigneeID == "" {
			return WorkPlanDraft{}, fmt.Errorf("item %s needs an accountable provider assignee for human handling", n.Key)
		}
		switch n.ReleaseStage {
		case "", "accepted", "merged", "built", "published", "deployed":
		default:
			return WorkPlanDraft{}, fmt.Errorf("unknown release stage for %s", n.Key)
		}
		if !validWorkPlanContextPaths(n.ContextPaths) {
			return WorkPlanDraft{}, fmt.Errorf("item %s requires unique repository-relative files in context_paths", n.Key)
		}
		n.ContextPaths = append([]string(nil), n.ContextPaths...)
		sort.Strings(n.ContextPaths)
		if _, err := n.ProviderAssigneeID(); err != nil {
			return WorkPlanDraft{}, err
		}
		n.Repository, n.Title, n.Description, n.Scope = strings.TrimSpace(n.Repository), strings.TrimSpace(n.Title), workPlanProse(n.Description), workPlanProse(n.Scope)
		if !workPlanKey.MatchString(n.Key) || n.InstallationID == uuid.Nil || !workPlanText(n.Repository, 3, 512, true) ||
			!workPlanText(n.Title, 3, 180, true) || !workPlanText(n.Description, 3, 4500, false) || !workPlanText(n.Scope, 3, 1800, false) ||
			len(n.AcceptanceCriteria) == 0 || len(n.AcceptanceCriteria) > 10 || len(n.DependsOn) > 11 {
			return WorkPlanDraft{}, fmt.Errorf("item %d needs a valid key, exact repository, title, description, scope and 1–10 acceptance criteria", i+1)
		}
		if _, exists := nodes[n.Key]; exists {
			return WorkPlanDraft{}, fmt.Errorf("duplicate item key %s", n.Key)
		}
		n.AcceptanceCriteria = append([]string(nil), n.AcceptanceCriteria...)
		criteria := map[string]bool{}
		for j, c := range n.AcceptanceCriteria {
			c = strings.TrimSpace(c)
			if !workPlanText(c, 3, 400, true) || criteria[c] || strings.HasPrefix(c, "[ ] ") || strings.HasPrefix(c, "[x] ") || strings.HasPrefix(c, "- ") || strings.HasPrefix(c, "* ") {
				return WorkPlanDraft{}, fmt.Errorf("item %s contains an invalid or duplicate criterion", n.Key)
			}
			n.AcceptanceCriteria[j], criteria[c] = c, true
		}
		n.DependsOn = append([]string{}, n.DependsOn...)
		sort.Strings(n.DependsOn)
		for j, dep := range n.DependsOn {
			if !workPlanKey.MatchString(dep) || dep == n.Key || (j > 0 && n.DependsOn[j-1] == dep) {
				return WorkPlanDraft{}, fmt.Errorf("item %s contains an invalid, repeated or self dependency", n.Key)
			}
		}
		nodes[n.Key] = n.DependsOn
	}
	for _, n := range input.Items {
		for _, dep := range n.DependsOn {
			if _, exists := nodes[dep]; !exists {
				return WorkPlanDraft{}, fmt.Errorf("item %s depends on unknown item %s", n.Key, dep)
			}
		}
	}
	marks := make(map[string]uint8, len(nodes))
	var visit func(string) bool
	visit = func(key string) bool {
		if marks[key] == 1 {
			return false
		}
		if marks[key] == 2 {
			return true
		}
		marks[key] = 1
		for _, dep := range nodes[key] {
			if !visit(dep) {
				return false
			}
		}
		marks[key] = 2
		return true
	}
	for _, n := range input.Items {
		if !visit(n.Key) {
			return WorkPlanDraft{}, fmt.Errorf("work plan contains a dependency cycle")
		}
	}
	return input, nil
}

func workPlanProse(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n"))
}

func workPlanText(value string, min, max int, singleLine bool) bool {
	if len(value) < min || len(value) > max || strings.Contains(value, WorkPlanMarkerPrefix) ||
		strings.Contains(value, "open-review-platform:external-issue:") || strings.ContainsRune(value, 0) {
		return false
	}
	if singleLine && strings.ContainsAny(value, "\r\n") {
		return false
	}
	return true
}

func (d WorkPlanDraft) SHA256() string {
	raw, _ := json.Marshal(d)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func WorkPlanIssueMarker(itemID uuid.UUID) string {
	return WorkPlanMarkerPrefix + itemID.String() + " -->"
}

// Quote supplied prose to keep the ordered criteria unambiguous to the
// existing Issue planner, including when the description contains headings.
func WorkPlanIssueBody(planID, itemID uuid.UUID, node WorkPlanItemInput, parentURL ...string) string {
	var b strings.Builder
	b.WriteString("## Acceptance criteria\n")
	for _, criterion := range node.AcceptanceCriteria {
		fmt.Fprintf(&b, "- %s\n", criterion)
	}
	fmt.Fprintf(&b, "\n## Work\n> %s\n\n## Scope\n> %s\n", strings.ReplaceAll(node.Description, "\n", "\n> "), strings.ReplaceAll(node.Scope, "\n", "\n> "))
	if len(node.ContextPaths) > 0 {
		b.WriteString("\n## Repository context\n\n")
		for _, name := range node.ContextPaths {
			fmt.Fprintf(&b, "    %s\n", name)
		}
	}
	if node.HumanHandled() {
		b.WriteString("\n## Handling\nAssigned for human handling. Downstream automation requires independent review, current CI and an explicit release.\n")
	}
	if node.ReleaseStage != "" {
		fmt.Fprintf(&b, "\nRequired milestone: %s.\n", node.ReleaseStage)
	}
	if len(node.DependsOn) > 0 {
		fmt.Fprintf(&b, "\n## Dependencies\nBlocked until Open Review verifies acceptance of: %s.\n", strings.Join(node.DependsOn, ", "))
	}
	if len(parentURL) == 1 && parentURL[0] != "" {
		fmt.Fprintf(&b, "\n## Parent Issue\n[Parent Issue](%s)\n", parentURL[0])
	}
	fmt.Fprintf(&b, "\nOpen Review work plan %s, item %s.\n\n%s", planID, node.Key, WorkPlanIssueMarker(itemID))
	return b.String()
}

// WorkPlanPrerequisite is a worker-only handoff of exact-head acceptance. It
// carries no credential or authority to fetch from or write to another repo.
type WorkPlanPrerequisite struct {
	ItemKey    string   `json:"item_key"`
	Provider   Provider `json:"provider"`
	Repository string   `json:"repository"`
	HeadSHA    string   `json:"head_sha"`
	RequestURL string   `json:"request_url"`
}

func ValidWorkPlanPrerequisites(all []WorkPlanPrerequisite) bool {
	if len(all) > 11 {
		return false
	}
	seen := make(map[string]bool, len(all))
	for _, p := range all {
		u, err := url.Parse(p.RequestURL)
		if !workPlanKey.MatchString(p.ItemKey) || seen[p.ItemKey] || !p.Provider.Valid() ||
			!workPlanText(p.Repository, 3, 512, true) || !workPlanCommit.MatchString(p.HeadSHA) ||
			len(p.RequestURL) > 1500 || err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
			u.Host == "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(p.RequestURL, "\r\n\t") {
			return false
		}
		seen[p.ItemKey] = true
	}
	return true
}

var workPlanCommit = regexp.MustCompile("^[[:xdigit:]]{40}([[:xdigit:]]{24})?$")

type HumanReceipt struct {
	RequestID uuid.UUID `json:"request_id"`
	Revision  int       `json:"revision"`
	PlanSHA   string    `json:"plan_sha256"`
	Number    int       `json:"number"`
	HeadSHA   string    `json:"head_sha"`
	Evidence  []string  `json:"evidence"`
}
type HumanDelivery struct {
	HumanReceipt
	Actor   string    `json:"actor"`
	URL     string    `json:"url"`
	RunID   uuid.UUID `json:"review_run_id"`
	Current bool      `json:"current_review"`
}
