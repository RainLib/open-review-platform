package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func providerIssueScope(provider domain.Provider, apiBaseURL, repository string) identity.RepositoryIdentity {
	return identity.RepositoryIdentity{Provider: provider, APIBaseURL: apiBaseURL, Repository: repository}
}

// The existing unique (provider, delivery_id) ledgers can retain independent
// Issue events from two instances without a new delivery store. UUIDs and
// fallback body hashes are only unique within their provider API instance.
func providerIssueDeliveryKey(apiBaseURL, deliveryID string) string {
	digest := sha256.Sum256([]byte(apiBaseURL + "\x00" + deliveryID))
	return "issue-delivery-sha256:" + hex.EncodeToString(digest[:])
}

func recordProviderIssueDeliveryTx(ctx context.Context, tx pgx.Tx, event domain.ProviderIssueEvent) (uuid.UUID, error) {
	var deliveryID uuid.UUID
	// Recognize old raw Issue receipts by their recorded instance or, for a
	// skipped event, its identical payload.
	err := tx.QueryRow(ctx, `
		INSERT INTO webhook_deliveries (provider, delivery_id, event_name, payload, received_at)
		SELECT $1,$2,$3,$4::jsonb,$5
		WHERE NOT EXISTS (
			SELECT 1 FROM webhook_deliveries d
			LEFT JOIN provider_issue_analysis_receipts receipt ON receipt.delivery_id=d.id
			LEFT JOIN provider_issue_analysis_jobs job ON job.id=receipt.job_id
			WHERE d.provider=$1 AND d.delivery_id=$6 AND d.event_name=$3
			  AND (job.api_base_url=$7 OR (job.id IS NULL AND d.payload=$4::jsonb))
		)
		ON CONFLICT (provider,delivery_id) DO NOTHING
		RETURNING id`, event.Provider, providerIssueDeliveryKey(event.APIBaseURL, event.DeliveryID), event.EventName, string(event.Payload), event.ReceivedAt, event.DeliveryID, event.APIBaseURL).Scan(&deliveryID)
	return deliveryID, err
}

func recordIssueAgentTaskInteractionTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, source identity.IssueSource, deliveryID, actorID, commentID, command, normalized string) (uuid.UUID, error) {
	var id uuid.UUID
	// Older ledgers stored raw delivery IDs. A receipt from before this
	// change is a replay only when its Issue digest binds the same instance
	// and source. Raw IDs alone can collide across installations.
	err := tx.QueryRow(ctx, `
		INSERT INTO agent_task_interactions(tenant_id,provider,provider_delivery_id,actor_external_id,repository,issue_number,issue_revision,comment_external_id,command,normalized_input,result,instance_api)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'ignored',$12
		WHERE NOT EXISTS (
			SELECT 1 FROM agent_task_interactions WHERE provider=$2 AND provider_delivery_id=$11
			  AND tenant_id=$1 AND repository=$5 AND issue_number=$6 AND issue_revision=$7
		)
		ON CONFLICT(provider,provider_delivery_id) DO NOTHING RETURNING id`,
		tenantID, source.Provider, providerIssueDeliveryKey(source.APIBaseURL, deliveryID), actorID, source.Repository,
		source.Number, source.Revision, commentID, command, normalized, deliveryID, source.APIBaseURL).Scan(&id)
	return id, err
}
