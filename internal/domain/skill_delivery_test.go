package domain

import (
	"github.com/RainLib/open-review-platform/internal/skillset"
	"testing"
)

func TestSkillDeliveryCriteria(t *testing.T) {
	for _, stage := range []string{"develop", "repair"} {
		refs := []skillset.Ref{{Name: "sync", Stage: stage, Required: true, Checks: []skillset.Check{{Key: "ack", Contains: "operation_id"}}}}
		base := []string{"Keep existing data"}
		results := []AgentCriterionResult{{Criterion: base[0], Status: "passed", Evidence: "all tests passed"}}
		if DeliveryVerified(refs, false, base, results) {
			t.Fatal("missing check")
		}
		results = append(results, AgentCriterionResult{Criterion: "[skill:sync:ack] operation_id", Status: "passed", Evidence: "passed"})
		if DeliveryVerified(refs, true, base, results) {
			t.Fatal("missing observation")
		}
		results[1].Evidence = "operation_id is stable across retries"
		if !DeliveryVerified(refs, true, base, results) {
			t.Fatal("accepted evidence blocked")
		}
		results[0].Status = "failed"
		if DeliveryVerified(refs, true, base, results) {
			t.Fatal("superseded baseline")
		}
	}
}
