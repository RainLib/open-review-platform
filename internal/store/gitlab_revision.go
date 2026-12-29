package store

import (
	"context"
	"fmt"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// BindGitLabReviewBase fixes the missing base exactly once, under the current
// execution lease. The job and run must both still refer to this revision.
func (s *PostgresStore) BindGitLabReviewBase(ctx context.Context, job domain.ReviewJob, runID uuid.UUID, worker, base string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Match cancellation and supersession: lock the run before the job.
	// Validate the lease against wall time after waiting on the run lock.
	tag, err := tx.Exec(ctx, `
		UPDATE review_runs r SET base_sha=$1
		WHERE r.id=$2 AND r.legacy_job_id=$3 AND r.base_sha='' AND r.head_sha=$4
		  AND $1::text ~ '^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$'
		  AND r.state='admitted' AND r.cancel_requested_at IS NULL AND r.superseded_by IS NULL
		  AND EXISTS (SELECT 1 FROM review_requests q WHERE q.id=r.request_id AND q.current_run_id=r.id)`,
		base, runID, job.ID, job.HeadSHA)
	if err != nil {
		return fmt.Errorf("bind GitLab run base: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrJobClaimLost
	}
	tag, err = tx.Exec(ctx, `
		UPDATE review_jobs SET base_sha=$1
		WHERE id=$2 AND tenant_id=$3 AND installation_id=$4 AND provider='gitlab'
		  AND state='running' AND locked_by=$5 AND locked_until>clock_timestamp() AND attempts=$9
		  AND repository=$10 AND review_number=$11 AND api_base_url=$12
		  AND base_sha='' AND head_sha=$6 AND base_ref=$7 AND head_ref=$8`,
		base, job.ID, job.TenantID, job.InstallationID, worker, job.HeadSHA, job.BaseRef, job.HeadRef,
		job.Attempts, job.Repository, job.ReviewNumber, job.APIBaseURL)
	if err != nil {
		return fmt.Errorf("bind GitLab job base: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrJobClaimLost
	}
	return tx.Commit(ctx)
}
