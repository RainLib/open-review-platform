package domain

import (
	"io/fs"
	"path"
	"strings"

	"github.com/RainLib/open-review-platform/internal/risk"
	"github.com/google/uuid"
)

// AgentMergeRiskEligible is only a risk and criterion precondition, not an
// authorization to write to a provider. The caller must independently bind
// every input to the current published change and enforce all other gates.
// Missing, partial, binary, or unusually large diff evidence fails closed.
func AgentMergeRiskEligible(classification AgentTaskClassification, criteria []string, proof []AgentCriterionResult, plan ReviewExecutionPlan) bool {
	if classification.TaskID == uuid.Nil || classification.Decision != "requires_human" || classification.RiskLevel != "low" || !completeAdmissionReview(classification.Evaluation) || !CriteriaVerified(criteria, proof) {
		return false
	}
	if _, ok := NormalizeReviewExecutionPlan(plan); !ok || plan.Mode != "standard" || plan.DeferredFiles != 0 || len(plan.FileScopes) == 0 || len(plan.FileScopes) > 10 {
		return false
	}
	for _, signal := range plan.StaticImpactSignals {
		if signal != "documentation-only change" {
			return false
		}
	}
	lines := 0
	for _, file := range plan.FileScopes {
		// Generated or skipped files carry score zero and do not establish
		// that their content was reviewed.
		if !file.Selected || !file.StatsKnown || file.Binary || file.ChangeType == "" || file.ChangeType == "type_changed" || file.Score < 1 || file.Score > 45 {
			return false
		}
		// Historical plans score only the destination of a rename or copy.
		if !lowRiskMergePath(file.Path) || file.PreviousPath != "" && !lowRiskMergePath(file.PreviousPath) {
			return false
		}
		if file.Additions > 500 || file.Deletions > 500 || lines > 500-file.Additions || lines+file.Additions > 500-file.Deletions {
			return false
		}
		lines += file.Additions + file.Deletions
	}
	return lines > 0
}

func completeAdmissionReview(evaluation []AgentTaskEvaluation) bool {
	var judge, evaluate, verify bool
	for _, stage := range evaluation {
		switch stage.Stage {
		case "judge":
			judge = true
		case "evaluate":
			evaluate = true
		case "verify":
			verify = true
		default:
			continue
		}
		if stage.Outcome != "passed" {
			return false
		}
	}
	return judge && evaluate && verify
}

func lowRiskMergePath(name string) bool {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\x00\r\n\\") {
		return false
	}
	lower := strings.ToLower(name)
	for _, segment := range strings.Split(lower, "/") {
		switch segment {
		case ".git", ".github", ".gitlab", ".agents", ".claude", ".codex", ".orca", ".pstack", ".openreview":
			return false
		}
	}
	base := path.Base(lower)
	switch base {
	case "codeowners", "agents.md", "claude.md", "skill.md", "jenkinsfile", ".gitmodules", ".gitattributes", ".gitignore", ".gitlab-ci.yml":
		return false
	}
	// Reapply the classifier to both the full path and the basename. This
	// also recognizes component-local build manifests in historical reviews.
	fullScore, baseScore := risk.Classify(lower).Score, risk.Classify(base).Score
	return fullScore > 0 && fullScore <= 45 && baseScore > 0 && baseScore <= 45
}
