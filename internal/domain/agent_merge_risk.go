package domain

import "github.com/google/uuid"

// AgentMergeRiskEligible is only a risk and criterion precondition, not an
// authorization to write to a provider. The caller must independently bind
// every input to the current published change and enforce all other gates.
// Missing, partial, binary, or unusually large diff evidence fails closed.
func AgentMergeRiskEligible(classification AgentTaskClassification, criteria []string, proof []AgentCriterionResult, plan ReviewExecutionPlan) bool {
	if classification.TaskID == uuid.Nil || classification.Decision != "requires_human" || classification.RiskLevel != "low" || !CriteriaVerified(criteria, proof) {
		return false
	}
	if _, ok := NormalizeReviewExecutionPlan(plan); !ok || plan.Mode != "standard" || plan.DeferredFiles != 0 || len(plan.FileScopes) == 0 || len(plan.FileScopes) > 10 || len(plan.StaticImpactSignals) != 0 {
		return false
	}
	lines := 0
	for _, file := range plan.FileScopes {
		// Generated or skipped files carry score zero and do not establish
		// that their content was reviewed.
		if !file.Selected || !file.StatsKnown || file.Binary || file.ChangeType == "" || file.Score < 1 || file.Score > 45 {
			return false
		}
		if file.Additions > 500 || file.Deletions > 500 || lines > 500-file.Additions || lines+file.Additions > 500-file.Deletions {
			return false
		}
		lines += file.Additions + file.Deletions
	}
	return lines > 0
}
