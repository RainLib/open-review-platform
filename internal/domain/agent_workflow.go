package domain

import (
	"github.com/RainLib/open-review-platform/internal/skillset"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AgentWorkflowPolicy is frozen on admission. Legacy tasks retain their
// original execution contract; enabling a repository never expands them.
type AgentWorkflowPolicy struct {
	AutoMergeLowRisk         bool     `json:"auto_merge_low_risk,omitempty"`
	RequireCriterionEvidence bool     `json:"require_criterion_evidence,omitempty"`
	Enabled                  bool     `json:"enabled"`
	MaxRepairCycles          int      `json:"max_repair_cycles"`
	MaxTaskAttempts          int      `json:"max_task_attempts"`
	RequiredChecks           []string `json:"required_checks,omitempty"`
}

func (p AgentWorkflowPolicy) Valid() bool {
	if !p.Enabled {
		return !p.AutoMergeLowRisk && !p.RequireCriterionEvidence && p.MaxRepairCycles == 0 && p.MaxTaskAttempts == 0 && len(p.RequiredChecks) == 0
	}
	if p.MaxRepairCycles < 0 || p.MaxRepairCycles > 3 || p.MaxTaskAttempts < 1 || p.MaxTaskAttempts > 5 || len(p.RequiredChecks) > 10 {
		return false
	}
	if p.AutoMergeLowRisk && (!p.RequireCriterionEvidence || len(p.RequiredChecks) == 0) {
		return false
	}
	seen := map[string]bool{}
	for _, name := range p.RequiredChecks {
		if name != strings.TrimSpace(name) || len(name) < 1 || len(name) > 180 || strings.ContainsAny(name, "\r\n\x00") || seen[name] || strings.EqualFold(name, OpenReviewAnalysisCheckName) {
			return false
		}
		seen[name] = true
	}
	return true
}

// Acceptance belongs to one exact delivered commit, independently of the
// coding task's legacy completed (Draft delivered) state.
type AgentTaskAcceptance struct {
	CanRetryChecks       bool                   `json:"can_retry_checks"`
	VerificationCriteria []AgentCriterionResult `json:"verification_criteria,omitempty"`
	CriterionReview      []AgentCriterionReview `json:"criterion_review,omitempty"`
	DecisionReason       string                 `json:"decision_reason,omitempty"`
	DecisionRevision     int                    `json:"decision_revision,omitempty"`
	Decision             string                 `json:"decision,omitempty"`
	RecoveryReason       string                 `json:"recovery_reason,omitempty"`
	RemediationTaskID    *uuid.UUID             `json:"remediation_task_id,omitempty"`
	CanDecide            bool                   `json:"can_decide"`
	Evidence             []string               `json:"evidence,omitempty"`
	TaskID               uuid.UUID              `json:"task_id"`
	AttemptID            uuid.UUID              `json:"attempt_id"`
	HeadSHA              string                 `json:"head_sha"`
	Revision             int                    `json:"revision"`
	State                string                 `json:"state"`
	Criteria             []string               `json:"criteria"`
	ReviewRunID          *uuid.UUID             `json:"review_run_id,omitempty"`
	Reason               string                 `json:"reason,omitempty"`
	DecidedBy            string                 `json:"decided_by,omitempty"`
	DecidedAt            *time.Time             `json:"decided_at,omitempty"`
	UpdatedAt            time.Time              `json:"updated_at"`
}

type AgentTaskAcceptanceInput struct {
	Revision int      `json:"revision"`
	HeadSHA  string   `json:"head_sha"`
	Decision string   `json:"decision"`
	Evidence []string `json:"evidence"`
	Reason   string   `json:"reason"`
}

func (input AgentTaskAcceptanceInput) Valid() bool {
	if input.Revision < 1 || !validAgentHeadSHAForWorkflow(input.HeadSHA) || (input.Decision != "accepted" && input.Decision != "changes_requested") || len(strings.TrimSpace(input.Reason)) < 3 || len(input.Reason) > 2000 || strings.ContainsRune(input.Reason, 0) || len(input.Evidence) > 20 {
		return false
	}
	for _, evidence := range input.Evidence {
		if len(strings.TrimSpace(evidence)) < 3 || len(evidence) > 2000 || strings.ContainsRune(evidence, 0) {
			return false
		}
	}
	return true
}

func validAgentHeadSHAForWorkflow(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, digit := range value {
		if !(digit >= '0' && digit <= '9' || digit >= 'a' && digit <= 'f') {
			return false
		}
	}
	return true
}

// Checks are considered only after a complete, exact-SHA provider snapshot.
// Neither Open Review's own success nor an absent CI proves independent tests.
func AgentChecksReady(observation ProviderCheckObservation, policy AgentWorkflowPolicy, head string, reviewNumber int) (bool, string) {
	if observation.State != "observed" || observation.HeadSHA != head || observation.Truncated || observation.Stale || observation.ObservedAt == nil || (time.Since(*observation.ObservedAt) > 10*time.Minute || time.Until(*observation.ObservedAt) > time.Minute) {
		return false, "waiting_for_current_checks"
	}
	success := map[string]bool{}
	for _, check := range observation.Checks {
		if !check.IndependentForReview(reviewNumber) {
			continue
		}
		if check.State != "success" && check.State != "passed" {
			return false, "independent_checks_not_passed"
		}
		success[check.Name] = true
	}
	for _, name := range policy.RequiredChecks {
		if !success[name] {
			return false, "required_check_missing"
		}
	}
	if len(success) == 0 {
		return false, "independent_checks_missing"
	}
	return true, ""
}

const AgentCriterionMissingEvidence = "missing_evidence"

// AgentCriterionReview is a read-only projection of an original frozen
// criterion and its exact-delivery verifier evidence. It is not a decision.
type AgentCriterionReview struct {
	Criterion string `json:"criterion"`
	Status    string `json:"status"`
	Evidence  string `json:"evidence,omitempty"`
}

// AgentCriterionReviewSummary is safe to share on the provider. Criteria and
// verifier output may be private to the workspace and are not published.
type AgentCriterionReviewSummary struct {
	TaskID  uuid.UUID
	Results []string
}

func ReviewAgentCriteria(criteria []string, proof []AgentCriterionResult) []AgentCriterionReview {
	byCriterion := make(map[string]AgentCriterionResult, len(proof))
	if ValidCriterionResults(proof) {
		for _, result := range proof {
			byCriterion[result.Criterion] = result
		}
	}
	rows := make([]AgentCriterionReview, 0, len(criteria))
	for _, criterion := range criteria {
		row := AgentCriterionReview{Criterion: criterion, Status: AgentCriterionMissingEvidence}
		if result, ok := byCriterion[criterion]; ok {
			row.Status, row.Evidence = result.Status, result.Evidence
		}
		rows = append(rows, row)
	}
	return rows
}

// Results originate in the fixed independent verifier, never the coding CLI.
type AgentCriterionResult struct {
	Criterion string `json:"criterion"`
	Status    string `json:"status"`
	Evidence  string `json:"evidence"`
}

func ValidCriterionResults(results []AgentCriterionResult) bool {
	if len(results) > 20 {
		return false
	}
	seen := map[string]bool{}
	for _, r := range results {
		if len(strings.TrimSpace(r.Criterion)) < 3 || len(r.Criterion) > 1000 || r.Criterion != strings.TrimSpace(r.Criterion) || seen[r.Criterion] || (r.Status != "passed" && r.Status != "failed") || len(strings.TrimSpace(r.Evidence)) < 3 || len(r.Evidence) > 2000 || strings.ContainsRune(r.Criterion+r.Evidence, 0) {
			return false
		}
		seen[r.Criterion] = true
	}
	return true
}
func CriteriaVerified(criteria []string, results []AgentCriterionResult) bool {
	if len(criteria) == 0 || len(results) != len(criteria) || len(criteria) > 20 || !ValidCriterionResults(results) {
		return false
	}
	// Approved criteria must be unique and well-formed so verification stays
	// a one-to-one mapping: duplicate approved criteria cannot stand in for
	// distinct unapproved evidence.
	approved := map[string]bool{}
	for _, c := range criteria {
		if len(strings.TrimSpace(c)) < 1 || c != strings.TrimSpace(c) || strings.ContainsRune(c, 0) || approved[c] {
			return false
		}
		approved[c] = true
	}
	// Every result must correspond to an approved criterion and must have
	// passed; equal unique counts then force a bijection.
	matched := map[string]bool{}
	for _, r := range results {
		if !approved[r.Criterion] || r.Status != "passed" || matched[r.Criterion] {
			return false
		}
		matched[r.Criterion] = true
	}
	for _, c := range criteria {
		if !matched[c] {
			return false
		}
	}
	return true
}

// DeliveryVerified checks the frozen manifest on both sides of the adapter
// boundary. A passing status without the configured observation is insufficient.
func DeliveryVerified(refs []skillset.Ref, required bool, base []string, results []AgentCriterionResult) bool {
	criteria, gated := skillset.DeliveryCriteria(refs, base)
	if !gated && !required {
		return true
	}
	if !CriteriaVerified(criteria, results) {
		return false
	}
	for _, r := range refs {
		if !r.Required || (r.Stage != "develop" && r.Stage != "repair") {
			continue
		}
		for _, c := range r.Checks {
			for _, result := range results {
				if result.Criterion == r.Label(c)+" "+c.Contains && !c.Matches(result.Evidence) {
					return false
				}
			}
		}
	}
	return true
}
