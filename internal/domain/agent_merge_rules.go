package domain

import (
	"io/fs"
	"strings"
)

// AgentMergeRules can only narrow the platform's low-risk envelope. An omitted
// policy retains the original per-write approval flow, including on old tasks.
type AgentMergeRules struct {
	TargetBranch  string          `json:"target_branch"`
	MaxFiles      int             `json:"max_files"`
	MaxLines      int             `json:"max_lines"`
	Paths         []MergePathRule `json:"paths"`
	Automatic     bool            `json:"automatic"`
	PromoteDrafts bool            `json:"promote_drafts"`
}

type MergePathRule struct {
	Path  string `json:"path"`
	Level string `json:"level"`
}

type MergeRiskDecision struct {
	Level  string `json:"level"`
	Reason string `json:"reason"`
	Branch string `json:"branch"`
	Files  int    `json:"files"`
	Lines  int    `json:"lines"`
}

func (r AgentMergeRules) Valid() bool {
	if !validCLIRef(r.TargetBranch) || strings.HasPrefix(r.TargetBranch, "refs/") || r.TargetBranch == "HEAD" || r.TargetBranch == "@" ||
		r.MaxFiles < 1 || r.MaxFiles > 10 || r.MaxLines < 1 || r.MaxLines > 500 || len(r.Paths) == 0 || len(r.Paths) > 32 || r.PromoteDrafts && !r.Automatic {
		return false
	}
	seen := map[string]bool{}
	hasLow := false
	for _, rule := range r.Paths {
		name := strings.TrimSuffix(rule.Path, "/")
		if !fs.ValidPath(name) || name == "." || len(rule.Path) > 256 || strings.TrimSpace(rule.Path) != rule.Path ||
			strings.ContainsAny(rule.Path, "\\*?[]\x00\r\n\t") || seen[rule.Path] {
			return false
		}
		seen[rule.Path] = true
		switch rule.Level {
		case "low":
			hasLow = true
		case "medium", "high":
		default:
			return false
		}
	}
	return !r.Automatic || hasLow
}

// A directory always ends in '/'. Never let a narrower allow-list override
// an explicit hold. Matching uses the provider's case-sensitive Git paths.
func (r AgentMergeRules) pathLevel(name string) string {
	level := ""
	for _, rule := range r.Paths {
		if rule.Path != name && !(strings.HasSuffix(rule.Path, "/") && strings.HasPrefix(name, rule.Path)) {
			continue
		}
		if rule.Level == "high" {
			return "high"
		}
		if level == "" || rule.Level == "medium" {
			level = rule.Level
		}
	}
	if level == "" {
		return "medium"
	}
	return level
}

// Assess evaluates a bound review. It confers no authority to write.
func (r AgentMergeRules) Assess(branch string, classification AgentTaskClassification, criteria []string, proof []AgentCriterionResult, plan ReviewExecutionPlan, findings int) MergeRiskDecision {
	d := MergeRiskDecision{Branch: branch, Files: len(plan.FileScopes), Level: "low", Reason: "within_rules"}
	if !r.Valid() {
		d.Level, d.Reason = "high", "invalid_rules"
		return d
	}
	for _, f := range plan.FileScopes {
		if f.Additions < 0 || f.Deletions < 0 || f.Additions > 500 || f.Deletions > 500 {
			d.Level, d.Reason = "high", "outside_envelope"
			return d
		}
		d.Lines += f.Additions + f.Deletions
		if (f.ChangeType == "renamed" || f.ChangeType == "copied") && f.PreviousPath == "" {
			d.Level, d.Reason = "high", "outside_envelope"
			return d
		}
		for _, name := range []string{f.Path, f.PreviousPath} {
			if name == "" {
				continue
			}
			switch r.pathLevel(name) {
			case "high":
				d.Level, d.Reason = "high", "high_risk_path"
			case "medium":
				if d.Level == "low" {
					d.Level, d.Reason = "medium", "manual_path"
				}
			}
		}
	}
	switch {
	case d.Level == "high":
	case !LowRiskAdmission(classification):
		d.Level, d.Reason = "high", "admission_hold"
		if classification.RiskLevel == "medium" {
			d.Level = "medium"
		}
	case !AgentMergeRiskEligible(classification, criteria, proof, plan):
		d.Level, d.Reason = "high", "outside_envelope"
	case branch != r.TargetBranch:
		d.Level, d.Reason = "medium", "target_mismatch"
	case findings != 0:
		d.Level, d.Reason = "medium", "review_findings"
	case d.Files > r.MaxFiles || d.Lines > r.MaxLines:
		d.Level, d.Reason = "medium", "size_limit"
	}
	return d
}
