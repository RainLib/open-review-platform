package domain

import (
	"time"

	"github.com/google/uuid"
)

// A preview carries no authority. The permit ID addresses one evaluated
// version and cannot be reused after a new review, plan or policy.
type AutomationStatus struct {
	Analysis *AutomationGate `json:"analysis,omitempty"`
	Merge    *AutomationGate `json:"merge,omitempty"`
}

type AutomationGate struct {
	Risk       *MergeRiskDecision `json:"risk,omitempty"`
	RuleGrant  bool               `json:"rule_grant,omitempty"`
	RulePaused bool               `json:"rule_paused,omitempty"`
	ID         uuid.UUID          `json:"id"`
	Outcome    string             `json:"outcome"`
	Digest     string             `json:"digest"`
	BaseSHA    string             `json:"base_sha,omitempty"`
	ResultSHA  string             `json:"result_sha,omitempty"`
	ObservedAt *time.Time         `json:"observed_at,omitempty"`
	ExpiresAt  *time.Time         `json:"expires_at,omitempty"`
	ApprovedBy string             `json:"approved_by,omitempty"`
}

func LowRiskAdmission(c AgentTaskClassification) bool {
	if c.TaskID == uuid.Nil || c.Decision != "requires_human" || c.RiskLevel != "low" || !completeAdmissionReview(c.Evaluation) {
		return false
	}
	for _, stage := range c.Evaluation {
		if stage.Stage == "model" {
			for _, signal := range stage.Signals {
				switch signal {
				case "human", "reject", "context", "uncertain":
					return false
				}
			}
		}
	}
	return true
}
