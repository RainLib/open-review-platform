// Package issuepublisher coordinates durable provider Issue creation and
// closure. Provider credentials remain behind the injected publisher; the
// broker payload carries only the immutable receipt ID.
package issuepublisher

import (
	"context"
	"errors"
	"fmt"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/publisher"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type Store interface {
	ExternalIssuePublication(context.Context, uuid.UUID) (domain.ExternalIssuePublication, error)
	CancelExternalIssuePublication(context.Context, uuid.UUID, string) error
	MarkExternalIssueSyncFailed(context.Context, uuid.UUID, string) error
	MarkExternalIssuePublicationClosed(context.Context, uuid.UUID) error
	MarkExternalIssuePublicationFailed(context.Context, uuid.UUID, string) error
	MarkExternalIssuePublicationCreated(context.Context, uuid.UUID, string, string) error
}

type Provider interface {
	PublishExternalIssue(context.Context, domain.ExternalIssuePublication) (publisher.ExternalIssueResult, error)
	CloseExternalIssue(context.Context, domain.ExternalIssuePublication) error
}

type WorkPlanStore interface {
	DeliverWorkPlanItem(context.Context, uuid.UUID, int, store.WorkPlanIssueWriter) error
}

type Processor struct {
	Store     Store
	WorkPlans WorkPlanStore
	Provider  Provider
}

func (p Processor) Handle(ctx context.Context, message domain.OutboxMessage) error {
	if message.Topic == domain.WorkPlanAggregateStatusTopic {
		return p.handleAggregateStatus(ctx, message)
	}
	if message.Topic == domain.WorkPlanIssueTopic {
		return p.handleWorkPlanItem(ctx, message)
	}
	if p.Store == nil || p.Provider == nil {
		return fmt.Errorf("external issue store and provider are required")
	}
	if message.Topic != "external.issue.create" && message.Topic != "external.issue.close" {
		return fmt.Errorf("unexpected external issue topic %q", message.Topic)
	}
	receiptID, err := ReceiptIDFromPayload(message.Payload)
	if err != nil {
		return err
	}
	publication, err := p.Store.ExternalIssuePublication(ctx, receiptID)
	if errors.Is(err, store.ErrNotFound) {
		// The workspace may have disabled the policy, disconnected the provider,
		// or been deleted after enqueue. No external write is still authorised.
		return p.Store.CancelExternalIssuePublication(ctx, receiptID, "The policy or verified provider installation is no longer active.")
	}
	if err != nil {
		return err
	}

	if message.Topic == "external.issue.close" {
		if publication.State == domain.ExternalIssuePublicationClosed || publication.State == domain.ExternalIssuePublicationCancelled {
			return nil
		}
		if publication.State != domain.ExternalIssuePublicationCreated || publication.ExternalID == "" {
			return fmt.Errorf("external issue is not yet available for closure")
		}
		if err := p.Provider.CloseExternalIssue(ctx, publication); err != nil {
			if markErr := p.Store.MarkExternalIssueSyncFailed(ctx, receiptID, err.Error()); markErr != nil {
				return fmt.Errorf("close external issue: %w; record failure: %v", err, markErr)
			}
			return err
		}
		return p.Store.MarkExternalIssuePublicationClosed(ctx, receiptID)
	}

	if publication.State == domain.ExternalIssuePublicationCreated || publication.State == domain.ExternalIssuePublicationClosed || publication.State == domain.ExternalIssuePublicationCancelled {
		return nil
	}
	result, err := p.Provider.PublishExternalIssue(ctx, publication)
	if err != nil {
		if markErr := p.Store.MarkExternalIssuePublicationFailed(ctx, receiptID, err.Error()); markErr != nil {
			return fmt.Errorf("publish external issue: %w; record failure: %v", err, markErr)
		}
		return err
	}
	return p.Store.MarkExternalIssuePublicationCreated(ctx, receiptID, result.ExternalID, result.ExternalURL)
}

func (p Processor) handleWorkPlanItem(ctx context.Context, message domain.OutboxMessage) error {
	if p.WorkPlans == nil || p.Provider == nil {
		return fmt.Errorf("work plan store and Issue provider are required")
	}
	raw, _ := message.Payload["item_id"].(string)
	id, err := uuid.Parse(raw)
	// The AMQP envelope is decoded with encoding/json's default number type.
	generation, ok := message.Payload["generation"].(float64)
	if err != nil || id == uuid.Nil || id != message.AggregateID || !ok ||
		generation < 1 || generation > 1<<31-1 || generation != float64(int(generation)) {
		return fmt.Errorf("invalid work plan Issue envelope")
	}
	return p.WorkPlans.DeliverWorkPlanItem(ctx, id, int(generation), func(ctx context.Context, input domain.ExternalIssuePublication) (string, string, error) {
		result, err := p.Provider.PublishExternalIssue(ctx, input)
		return result.ExternalID, result.ExternalURL, err
	})
}

func (p Processor) handleAggregateStatus(ctx context.Context, message domain.OutboxMessage) error {
	backend, ok := p.WorkPlans.(interface {
		PublishWorkPlanAggregateStatus(context.Context, uuid.UUID, store.WorkPlanAggregateStatusWriter) error
	})
	provider, publishOK := p.Provider.(interface {
		PublishWorkPlanAggregateStatus(context.Context, domain.WorkPlanAggregateStatus) error
	})
	raw, _ := message.Payload["plan_id"].(string)
	id, err := uuid.Parse(raw)
	if !ok || !publishOK || err != nil || id == uuid.Nil || id != message.AggregateID {
		return fmt.Errorf("invalid work plan aggregate status envelope")
	}
	return backend.PublishWorkPlanAggregateStatus(ctx, id, provider.PublishWorkPlanAggregateStatus)
}

func ReceiptIDFromPayload(payload map[string]any) (uuid.UUID, error) {
	raw, ok := payload["receipt_id"].(string)
	if !ok {
		return uuid.Nil, fmt.Errorf("external issue receipt id is invalid")
	}
	value, err := uuid.Parse(raw)
	if err != nil || value == uuid.Nil {
		return uuid.Nil, fmt.Errorf("parse external issue receipt id: %w", err)
	}
	return value, nil
}
