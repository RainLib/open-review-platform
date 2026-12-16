package domain

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

const OpenReviewAnalysisCheckName = "Open Review / Analysis"

// ProviderCheck is source evidence for one external check on an immutable
// commit. It never changes an Open Review merge-gate decision.
type ProviderCheck struct {
	Diagnostics  string `json:"diagnostics,omitempty"`
	FailureClass string `json:"failure_class,omitempty"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	State        string `json:"state"`
	URL          string `json:"url,omitempty"`
	// Origin is deliberately conservative: an unclassified provider status is
	// not evidence that an independent CI system has run.
	Origin string `json:"origin,omitempty"`
	// ReviewNumber is set only when the provider associates the check with
	// this PR/MR, not when the check merely shares its commit SHA.
	ReviewNumber int `json:"review_number,omitempty"`
}

func (c ProviderCheck) IndependentForReview(number int) bool {
	return number > 0 && c.ReviewNumber == number && c.Origin == "independent" &&
		(c.Kind == "check_run" || c.Kind == "job") && c.Name != "" &&
		!strings.EqualFold(strings.TrimSpace(c.Name), OpenReviewAnalysisCheckName)
}

type ProviderCheckObservation struct {
	Provider   Provider        `json:"provider"`
	Repository string          `json:"repository"`
	HeadSHA    string          `json:"head_sha"`
	State      string          `json:"state"`
	ObservedAt *time.Time      `json:"observed_at,omitempty"`
	Checks     []ProviderCheck `json:"checks"`
	Truncated  bool            `json:"truncated"`
	Stale      bool            `json:"stale"`
	ErrorCode  string          `json:"error_code,omitempty"`
}

type ProviderCheckTarget struct {
	RunID    uuid.UUID
	Job      ReviewJob
	WorkerID string
	Attempt  int
}
