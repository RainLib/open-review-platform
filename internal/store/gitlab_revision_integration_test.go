package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/webhook"
	"github.com/google/uuid"
)

func TestBindGitLabReviewBaseRequiresCurrentClaimAndRun(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	tenant := uuid.New()
	slug := "gitlab-base-" + tenant.String()[:8]
	repo := "group/" + slug
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'GitLab base test')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'owner','owner')`, tenant)
	exec(`INSERT INTO workspace_setup_checkpoints(tenant_id,current_step,revision,updated_by,completed_at)
		VALUES($1,'complete',1,'owner',now())`, tenant)
	exec(`INSERT INTO provider_installations(tenant_id,provider,external_id,repository_scope,automatic_reviews,api_base_url,credential_ref,verification_state)
		VALUES($1,'gitlab',$2,$3,TRUE,'https://gitlab.example/api/v4','gitlab-token','verified')`, tenant, slug, repo)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	payload := fmt.Sprintf(`{"project":{"id":17,"path_with_namespace":%q,"git_http_url":%q},
		"object_attributes":{"action":"open","iid":12,"target_branch":"main","source_branch":"feature","last_commit":{"id":%q}}}`,
		repo, "https://gitlab.example/"+repo+".git", head)
	event, ok, err := webhook.NormalizeGitLab(slug, "Merge Request Hook", []byte(payload), time.Now())
	if err != nil || !ok || event.BaseSHA != "" {
		t.Fatalf("expected a GitLab hook without a base: ok=%t err=%v", ok, err)
	}
	queued, duplicate, err := db.Enqueue(ctx, event)
	if err != nil || duplicate || queued.ID == uuid.Nil {
		t.Fatalf("enqueue: duplicate=%t err=%v reason=%s", duplicate, err, queued.ErrorMessage)
	}
	run, err := db.AdvanceLegacyRun(ctx, queued.ID, domain.RunAdmitted)
	if err != nil {
		t.Fatal(err)
	}
	const worker = "gitlab-base-test"
	job, err := db.ClaimForRun(ctx, worker, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertBase := func(want string) {
		t.Helper()
		var jobBase, runBase string
		if err := db.pool.QueryRow(ctx, `SELECT j.base_sha,r.base_sha FROM review_jobs j JOIN review_runs r ON r.legacy_job_id=j.id WHERE r.id=$1`, run.ID).Scan(&jobBase, &runBase); err != nil {
			t.Fatal(err)
		}
		if jobBase != want || runBase != want {
			t.Fatalf("job=%q run=%q, want both %q", jobBase, runBase, want)
		}
	}
	reject := func() {
		t.Helper()
		if err := db.BindGitLabReviewBase(ctx, *job, run.ID, worker, base); !errors.Is(err, ErrJobClaimLost) {
			t.Fatalf("stale bind: %v", err)
		}
		assertBase("")
	}
	job.Attempts--
	reject()
	job.Attempts++
	exec(`UPDATE review_jobs SET locked_until=now()-interval '1 second' WHERE id=$1`, job.ID)
	reject()
	exec(`UPDATE review_jobs SET locked_until=now()+interval '2 minutes' WHERE id=$1`, job.ID)
	// Both run-side rejections must roll back the job-side write.
	exec(`UPDATE review_requests SET current_run_id=NULL WHERE current_run_id=$1`, run.ID)
	reject()
	exec(`UPDATE review_requests SET current_run_id=$1 WHERE id=$2`, run.ID, run.RequestID)
	exec(`UPDATE review_runs SET cancel_requested_at=now() WHERE id=$1`, run.ID)
	reject()
	exec(`UPDATE review_runs SET cancel_requested_at=NULL WHERE id=$1`, run.ID)
	if err := db.BindGitLabReviewBase(ctx, *job, run.ID, worker, base); err != nil {
		t.Fatal(err)
	}
	if err := db.BindGitLabReviewBase(ctx, *job, run.ID, worker, head); !errors.Is(err, ErrJobClaimLost) {
		t.Fatalf("second bind: %v", err)
	}
	assertBase(base)
}
