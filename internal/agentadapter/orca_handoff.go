package agentadapter

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/orcaexec"
)

type orcaHandoffFailure struct{ cause error }

func (e *orcaHandoffFailure) Error() string {
	return "approved Orca handoff did not return an applicable candidate"
}
func (e *orcaHandoffFailure) Unwrap() error { return e.cause }

func orcaRepository(submission Submission) orcaexec.Repository {
	return orcaexec.Repository{Provider: submission.Task.Provider, APIBase: submission.Task.APIBaseURL, Name: submission.Task.Repository}
}

func (pipeline Pipeline) importOrcaCandidate(ctx context.Context, workspace string, submission Submission, deadline time.Time) error {
	ticket := orcaexec.Ticket{
		Repository: orcaRepository(submission), AttemptID: submission.AttemptID,
		Origin: submission.Task.OriginKind, Number: submission.Task.OriginNumber, Revision: submission.Task.OriginRevision,
		BaseRef: submission.Task.SourceBaseRef, BaseSHA: strings.ToLower(submission.Task.SourceBaseSHA),
		PlanSHA: strings.ToLower(submission.Plan.SHA256), Plan: submission.Plan.Summary,
		Agent: submission.Task.ExecutorProfile, Deadline: deadline.UTC(),
	}
	patch, err := pipeline.OrcaHandoff.AwaitPatch(ctx, ticket)
	if err != nil {
		return &orcaHandoffFailure{cause: err}
	}
	if err := pipeline.applyOrcaCandidate(ctx, workspace, patch); err != nil {
		return &orcaHandoffFailure{cause: err}
	}
	return nil
}

func (pipeline Pipeline) applyOrcaCandidate(ctx context.Context, workspace string, patch []byte) error {
	if pipeline.MaxDiffBytes > 0 && int64(len(patch)) > pipeline.MaxDiffBytes {
		return fmt.Errorf("candidate exceeded adapter diff budget")
	}
	f, err := os.CreateTemp(pipeline.WorkspaceRoot, ".orca-candidate-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(patch)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if _, err = pipeline.git(ctx, workspace, noGitCredential, "apply", "--whitespace=error", "--", f.Name()); err != nil {
		return err
	}
	return nil
}
