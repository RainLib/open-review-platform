package domain

import (
	"testing"

	"github.com/google/uuid"
)

func TestAgentMergeRiskFailsClosed(t *testing.T) {
	classification := AgentTaskClassification{TaskID: uuid.New(), Decision: "requires_human", RiskLevel: "low"}
	criteria := []string{"Behavior remains correct"}
	proof := []AgentCriterionResult{{Criterion: criteria[0], Status: "passed", Evidence: "Independent verifier passed"}}
	plan := ReviewExecutionPlan{Mode: "standard", SelectedPaths: []string{"internal/logic.go"}, FileScopes: []ReviewFileScope{{Path: "internal/logic.go", Selected: true, Score: 45, ChangeType: "modified", StatsKnown: true, Additions: 2}}}
	if !AgentMergeRiskEligible(classification, criteria, proof, plan) {
		t.Fatal("bounded complete low-risk evidence rejected")
	}
	tests := []struct {
		name   string
		change func(*AgentTaskClassification, *[]string, *[]AgentCriterionResult, *ReviewExecutionPlan)
	}{
		{"unknown classification", func(c *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, _ *ReviewExecutionPlan) {
			c.RiskLevel = "unknown"
		}},
		{"high classification", func(c *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, _ *ReviewExecutionPlan) {
			c.RiskLevel = "high"
		}},
		{"rejected classification", func(c *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, _ *ReviewExecutionPlan) {
			c.Decision = "rejected"
		}},
		{"no criteria", func(_ *AgentTaskClassification, c *[]string, _ *[]AgentCriterionResult, _ *ReviewExecutionPlan) {
			*c = nil
		}},
		{"failed criterion", func(_ *AgentTaskClassification, _ *[]string, p *[]AgentCriterionResult, _ *ReviewExecutionPlan) {
			(*p)[0].Status = "failed"
		}},
		{"missing stats", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes[0].StatsKnown = false
			p.FileScopes[0].Additions = 0
		}},
		{"binary", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes[0].Binary = true
		}},
		{"high impact", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes[0].Score = 70
		}},
		{"skipped content", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes[0].Score = 0
		}},
		{"too large", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes[0].Additions = 501
		}},
		{"focused review", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.Mode = "focused"
		}},
		{"no diff evidence", func(_ *AgentTaskClassification, _ *[]string, _ *[]AgentCriterionResult, p *ReviewExecutionPlan) {
			p.FileScopes = nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := classification
			cs := append([]string(nil), criteria...)
			pr := append([]AgentCriterionResult(nil), proof...)
			p := plan
			p.FileScopes = append([]ReviewFileScope(nil), plan.FileScopes...)
			tt.change(&c, &cs, &pr, &p)
			if AgentMergeRiskEligible(c, cs, pr, p) {
				t.Fatal("incomplete or risky evidence allowed")
			}
		})
	}
}
