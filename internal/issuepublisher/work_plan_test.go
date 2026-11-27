package issuepublisher

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/messaging"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type workPlanDeliveryProbe struct {
	item       uuid.UUID
	generation int
}

func (s *workPlanDeliveryProbe) DeliverWorkPlanItem(ctx context.Context, id uuid.UUID, generation int, write store.WorkPlanIssueWriter) error {
	s.item, s.generation = id, generation
	_, _, err := write(ctx, domain.ExternalIssuePublication{})
	return err
}

func TestWorkPlanIssueTopicUsesOnlyTheBoundWorkerPayload(t *testing.T) {
	id := uuid.New()
	payload := map[string]any{"item_id": id, "generation": 2}
	envelope := map[string]any{"message_id": uuid.New(), "aggregate_id": id, "topic": domain.WorkPlanIssueTopic, "payload": payload}
	raw, _ := json.Marshal(envelope)
	message, err := messaging.DecodeOutboxMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	storage, provider := &workPlanDeliveryProbe{}, &processorProvider{}
	p := Processor{WorkPlans: storage, Provider: provider}
	if err = p.Handle(context.Background(), message); err != nil || storage.item != id || storage.generation != 2 || !provider.created {
		t.Fatalf("work plan topic: %+v %+v %v", storage, provider, err)
	}
	for _, invalid := range []float64{0, -1, 1.5, 1 << 32} {
		message.Payload["generation"] = invalid
		if err = p.Handle(context.Background(), message); err == nil {
			t.Fatalf("invalid generation accepted: %v", invalid)
		}
	}
	message.Payload["generation"] = float64(1)
	message.AggregateID = uuid.New()
	if err = p.Handle(context.Background(), message); err == nil {
		t.Fatal("payload item and aggregate may not disagree")
	}
}
