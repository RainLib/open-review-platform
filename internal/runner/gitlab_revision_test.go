package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/publisher"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type gitLabBaseStore struct {
	staleHeadStore
	bound string
	err   error
}

func (s *gitLabBaseStore) BindGitLabReviewBase(_ context.Context, _ domain.ReviewJob, _ uuid.UUID, _, base string) error {
	s.bound = base
	return s.err
}

type gitLabBasePublisher struct {
	recordingPublisher
	resolved bool
	checked  string
}

func (p *gitLabBasePublisher) ResolveGitLabBase(context.Context, domain.ReviewJob) (string, error) {
	p.resolved = true
	return strings.Repeat("a", 40), nil
}

func (p *gitLabBasePublisher) VerifyCurrentReview(_ context.Context, job domain.ReviewJob) error {
	p.checked = job.BaseSHA
	// End this test at the normal preflight boundary, before any checkout.
	return publisher.ErrReviewNotOpen
}

func TestRunClaimedBindsOnlyMissingGitLabBaseBeforePreflight(t *testing.T) {
	resolved, existing := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name                    string
		provider                domain.Provider
		initial, bound, checked string
		bindErr                 error
	}{
		{"missing", domain.ProviderGitLab, "", resolved, resolved, nil},
		{"already bound", domain.ProviderGitLab, existing, "", existing, nil},
		{"github", domain.ProviderGitHub, existing, "", existing, nil},
		{"claim lost", domain.ProviderGitLab, "", resolved, "", store.ErrJobClaimLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &gitLabBaseStore{err: tc.bindErr}
			pub := &gitLabBasePublisher{}
			p := Processor{Store: db, Publisher: pub, WorkerID: "worker"}
			job := domain.ReviewJob{ID: uuid.New(), Provider: tc.provider, HeadSHA: strings.Repeat("c", 40), BaseSHA: tc.initial}
			worked, err := p.runClaimed(context.Background(), &job)
			if err != nil || !worked || pub.resolved != (tc.bound != "") || db.bound != tc.bound || pub.checked != tc.checked || job.BaseSHA != tc.checked {
				t.Fatalf("worked=%t err=%v resolved=%t bound=%q checked=%q base=%q", worked, err, pub.resolved, db.bound, pub.checked, job.BaseSHA)
			}
			if tc.bindErr != nil && (db.cancelled || len(db.advanced) != 1) {
				t.Fatalf("lost claim changed the run: %v", db.advanced)
			}
		})
	}
}
