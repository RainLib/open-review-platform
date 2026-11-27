package domain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestWorkPlanDAGAndFrozenIssueCriteria(t *testing.T) {
	node := func(key string, deps ...string) domain.WorkPlanItemInput {
		return domain.WorkPlanItemInput{Key: key, InstallationID: uuid.New(), Repository: "team/repo", Title: "Update documentation",
			Description: "Describe the response.\n## Acceptance criteria\n- Not an approved requirement", Scope: "Only documentation", AcceptanceCriteria: []string{"Document example responses"}, DependsOn: deps}
	}
	a, b, c := node("alpha"), node("beta"), node("gamma", "beta", "alpha")
	d := domain.WorkPlanDraft{IdempotencyKey: uuid.New(), Title: "Update API docs", Requirement: "Document the contract and the client", Concurrency: 2, Items: []domain.WorkPlanItemInput{c, a, b}}
	normal, err := domain.NormalizeWorkPlan(d)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(normal.Items[0].DependsOn, []string{"alpha", "beta"}) || !slices.Equal(d.Items[0].DependsOn, []string{"beta", "alpha"}) {
		t.Fatalf("unexpected normalized graph: %+v", normal)
	}
	d.Items[0].DependsOn = []string{"alpha", "beta"}
	equal, err := domain.NormalizeWorkPlan(d)
	if err != nil || equal.SHA256() != normal.SHA256() {
		t.Fatalf("canonical draft changed: %v", err)
	}
	itemID := uuid.New()
	body := domain.WorkPlanIssueBody(uuid.New(), itemID, normal.Items[0])
	if !strings.HasSuffix(body, domain.WorkPlanIssueMarker(itemID)) ||
		!slices.Equal(agentplan.AcceptanceCriteria(body), c.AcceptanceCriteria) {
		t.Fatalf("Issue did not preserve exactly the signed criteria: %s", body)
	}
	for _, deps := range [][]string{{"gamma"}, {"missing"}, {"alpha", "alpha"}} {
		d.Items[0].DependsOn = deps
		if _, err = domain.NormalizeWorkPlan(d); err == nil {
			t.Fatalf("accepted invalid dependencies %v", deps)
		}
	}
	d.Items[0].DependsOn, d.Items[1].DependsOn = []string{"alpha"}, []string{"gamma"}
	if _, err = domain.NormalizeWorkPlan(d); err == nil {
		t.Fatal("accepted a dependency cycle")
	}
}
