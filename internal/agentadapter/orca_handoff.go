package agentadapter

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcaexec"
	"github.com/RainLib/open-review-platform/internal/workspacedeps"
)

type orcaHandoffFailure struct{ cause error }

func (e *orcaHandoffFailure) Error() string {
	return "approved Orca handoff did not return an applicable candidate"
}
func (e *orcaHandoffFailure) Unwrap() error { return e.cause }

func orcaRepository(submission Submission) orcaexec.Repository {
	return orcaexec.Repository{Provider: submission.Task.Provider, APIBase: submission.Task.APIBaseURL, Name: submission.Task.Repository}
}

func validOrcaSubmission(s Submission) bool {
	if s.Snapshot != nil && (s.Task.OriginKind != "issue" || !s.Limits.Workflow.Enabled || !s.Snapshot.Valid() || s.Snapshot.Base != s.Task.SourceBaseSHA || !strings.Contains(s.Plan.Summary, s.Snapshot.Marker())) {
		return false
	}
	b := s.Task.WorkPlanOrca
	if parent := s.Task.WorkPlanParent; parent != nil && (!parent.Valid() || s.Task.OriginKind == "campaign") {
		return false
	}
	return b == nil || s.Task.Campaign == nil && s.Limits.Workflow.Enabled &&
		(s.Task.OriginKind == "issue" && b.IssueNumber == s.Task.OriginNumber || s.Task.OriginKind == "pull_request") &&
		b.ValidFor(domain.AggregateRepository{Provider: s.Task.Provider, APIBaseURL: s.Task.APIBaseURL, Repository: s.Task.Repository})
}

func (pipeline Pipeline) useOrcaExecution(s Submission) (bool, error) {
	configured := pipeline.OrcaHandoff.Includes(orcaRepository(s))
	if !validOrcaSubmission(s) || s.Snapshot != nil && pipeline.OrcaDelivery == nil || s.Task.WorkPlanOrca != nil && !configured && pipeline.OrcaDelivery == nil {
		return false, &orcaHandoffFailure{cause: fmt.Errorf("approved Orca plan has no matching configured route")}
	}
	return configured && s.Task.OriginKind != "campaign", nil
}

// Orca owns the model and its login. This probe checks only the exchange and
// independent verifier, not the adapter's unrelated local coding model.
func (pipeline Pipeline) CheckOrcaExecutionReady(ctx context.Context) error {
	if pipeline.OrcaDelivery != nil {
		return pipeline.CheckExecutionReady(ctx)
	}
	if pipeline.OrcaHandoff == nil || pipeline.DockerSandbox == nil || pipeline.VerificationProfileFile == "" {
		return fmt.Errorf("Orca exchange and fixed verifier are required")
	}
	return pipeline.CheckSandboxReady(ctx)
}

func (pipeline Pipeline) importOrcaCandidate(ctx context.Context, workspace string, submission Submission, deadline time.Time, pins []workspacedeps.Pin) error {
	ticket := orcaexec.Ticket{
		Skills:     submission.Skills,
		Repository: orcaRepository(submission), AttemptID: submission.AttemptID,
		Origin: submission.Task.OriginKind, Number: submission.Task.OriginNumber, Revision: submission.Task.OriginRevision,
		BaseRef: submission.Task.SourceBaseRef, BaseSHA: strings.ToLower(submission.Task.SourceBaseSHA),
		PlanSHA: strings.ToLower(submission.Plan.SHA256), Plan: submission.Plan.Summary,
		Agent: submission.Task.ExecutorProfile, Deadline: deadline.UTC(),
		WorkPlan: submission.Task.WorkPlanOrca, Prerequisites: submission.Task.WorkPlanPrerequisites,
		ParentIssue: submission.Task.WorkPlanParent, WorkspaceDependencies: pins,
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
