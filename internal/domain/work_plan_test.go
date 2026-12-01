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
	routed := normal
	routed.Items = slices.Clone(normal.Items)
	routed.Items[0].Handling = "human"
	if _, err := domain.NormalizeWorkPlan(routed); err == nil {
		t.Fatal("human route requires an assignee")
	}
	routed.Items[0].AssigneeID = "123"
	human, err := domain.NormalizeWorkPlan(routed)
	if err != nil || !human.Items[0].HumanHandled() || human.SHA256() == normal.SHA256() {
		t.Fatal("human route must be approved in the digest")
	}
	routed.Items[0].Handling = "unknown"
	if _, err := domain.NormalizeWorkPlan(routed); err == nil {
		t.Fatal("unknown route accepted")
	}
	assigned := normal
	assigned.Items = slices.Clone(normal.Items)
	assigned.Items[0].AssigneeID = "9007199254740993"
	withAssignee, err := domain.NormalizeWorkPlan(assigned)
	if err != nil || withAssignee.SHA256() == normal.SHA256() {
		t.Fatal("the employee's provider ID must survive JSON and change the approved digest")
	}
	for _, invalid := range []string{"0", "-4", "001", "+1", " 1", "octocat", "9223372036854775808"} {
		assigned.Items[0].AssigneeID = invalid
		if _, err := domain.NormalizeWorkPlan(assigned); err == nil {
			t.Fatalf("accepted invalid assignee ID %q", invalid)
		}
	}
	orca := d
	orca.OrcaRunID = "run_approved"
	bound, err := domain.NormalizeWorkPlan(orca)
	if err != nil || bound.SHA256() == normal.SHA256() {
		t.Fatal("the Orca Run is not part of the approved draft digest")
	}
	orca.OrcaRunID = "orca://pair?unsafe"
	if _, err := domain.NormalizeWorkPlan(orca); err == nil {
		t.Fatal("an environment selector or pairing code was accepted as a Run ID")
	}
	orca.OrcaRunID = "run_approved"
	orca.Aggregate = &domain.WorkPlanAggregateInput{AnalysisID: uuid.New(), Revision: 1}
	if _, err := domain.NormalizeWorkPlan(orca); err == nil {
		t.Fatal("Orca per-repository execution was combined with the shared CLI mode")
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
	withContext := normal
	withContext.Items = slices.Clone(normal.Items)
	withContext.Items[0].ContextPaths = []string{"docs/接口约束.md", "apps/[org]/page.tsx"}
	contextPlan, err := domain.NormalizeWorkPlan(withContext)
	if err != nil || contextPlan.SHA256() == normal.SHA256() ||
		!slices.Equal(contextPlan.Items[0].ContextPaths, []string{"apps/[org]/page.tsx", "docs/接口约束.md"}) {
		t.Fatalf("context references did not survive approval: %v", err)
	}
	body = domain.WorkPlanIssueBody(uuid.New(), itemID, contextPlan.Items[0])
	if !strings.Contains(body, "    docs/接口约束.md\n") || !slices.Equal(agentplan.AcceptanceCriteria(body), c.AcceptanceCriteria) {
		t.Fatal("native Issue lost context or changed the frozen criteria")
	}
	for _, refs := range [][]string{{"../proto/README.md"}, {"/etc/hosts"}, {"C:\\spec.md"}, {"docs/../private.md"},
		{".git/config"}, {"external/.Git/config"}, {"https://example.test/context"}, {"docs/*"}, {"docs/a\nb"}, {"a", "a"}} {
		withContext.Items[0].ContextPaths = refs
		if _, err := domain.NormalizeWorkPlan(withContext); err == nil {
			t.Fatalf("invalid context references accepted: %q", refs)
		}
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
