package agentadapter

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
)

type orcaBindingKey struct{}
type orcaDeliveryFailure struct{ cause error }

func (e *orcaDeliveryFailure) Error() string {
	return "approved Orca handoff did not return an applicable candidate"
}
func (e *orcaDeliveryFailure) Unwrap() error { return e.cause }

func deliveryRepository(submission Submission) orcafleet.Repository {
	return orcafleet.Repository{Provider: submission.Task.Provider, APIBase: submission.Task.APIBaseURL, Name: submission.Task.Repository}
}

func (pipeline Pipeline) importDeliveryCandidate(ctx context.Context, workspace string, submission Submission, deadline time.Time) error {
	ticket := orcafleet.Ticket{
		PreferredNode: submission.PreferredNode, Skills: submission.Skills, Repository: deliveryRepository(submission), AttemptID: submission.AttemptID,
		Origin: submission.Task.OriginKind, Number: submission.Task.OriginNumber, Revision: submission.Task.OriginRevision,
		BaseRef: submission.Task.SourceBaseRef, BaseSHA: strings.ToLower(submission.Task.SourceBaseSHA),
		PlanSHA: strings.ToLower(submission.Plan.SHA256), Plan: submission.Plan.Summary,
		Criteria: submission.Plan.AcceptanceCriteria, Agent: submission.Task.ExecutorProfile, Deadline: deadline.UTC(),
	}
	if snap := submission.Snapshot; snap != nil {
		if !validOrcaSubmission(submission) || pipeline.MaxChangedFiles > 0 && len(snap.Paths()) > pipeline.MaxChangedFiles {
			return &orcaDeliveryFailure{fmt.Errorf("worktree scope mismatch")}
		}
		for _, file := range snap.Paths() {
			if !pipeline.allowedPath(file) {
				return &orcaDeliveryFailure{fmt.Errorf("worktree path not approved")}
			}
		}
		start, e := snap.Prepare(ctx, workspace, "", "")
		if e != nil {
			return &orcaDeliveryFailure{e}
		}
		ticket.Snapshot = snap
		ticket.SyncStart = start
	}
	if b := submission.Task.WorkPlanOrca; b != nil {
		ticket.Run = b.RunID
		ticket.ContextPaths = b.ContextPaths
	}
	if submission.RequiredNode != "" {
		if submission.RequiredRun == "" || ticket.Run != "" && submission.RequiredRun != ticket.Run {
			return &orcaDeliveryFailure{cause: fmt.Errorf("required Run conflicts with plan")}
		}
		ticket.RequiredNode = submission.RequiredNode
		ticket.Run = submission.RequiredRun
	}
	if f := submission.Task.Feedback; f != nil && f.Internal() {
		ticket.Diagnostics = f.SystemInstruction
	}
	ticket.Prerequisites = submission.Task.WorkPlanPrerequisites
	patch, err := pipeline.OrcaDelivery.AwaitPatch(ctx, ticket, func(r orcafleet.Receipt) error {
		o := &domain.OrcaDispatch{Node: r.Node, Run: r.Run, Task: r.Task, Dispatch: r.Dispatch}
		return requirePublicationLease(context.WithValue(ctx, orcaBindingKey{}, o), "orca-dispatched")
	})
	if err != nil {
		return &orcaDeliveryFailure{cause: err}
	}
	if err := pipeline.applyDeliveryCandidate(ctx, workspace, patch); err != nil {
		return &orcaDeliveryFailure{cause: err}
	}
	return nil
}

func (pipeline Pipeline) applyDeliveryCandidate(ctx context.Context, workspace string, patch []byte) error {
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

// An Orca adapter serves one scope exclusively, including repair and recovery.
// Never fall through to a local model when the bridge is unavailable.
func (p Pipeline) ValidateOrca() error {
	if p.OrcaDelivery == nil {
		return nil
	}
	r := p.OrcaDelivery.Route()
	profiles, err := readVerificationProfiles(p.VerificationProfileFile)
	if err != nil || len(profiles) != 1 || p.OrcaHandoff != nil || p.Shared != nil || p.ExecutorKind != r.Agent || p.CredentialSource == nil || p.DockerSandbox == nil || p.ExecutorIdentityPool == nil || p.GitHubToken != "" || p.GitLabToken != "" || p.GitLabAllowHTTP || len(p.AllowedPaths) == 0 || p.CodeModelBroker.APIBaseURL != "" || p.CodeModelBroker.APIKey != "" || p.ClaudeModelBroker.APIBaseURL != "" || p.ClaudeModelBroker.APIKey != "" {
		return fmt.Errorf("Orca requires a dedicated single-repository adapter, isolated verifier and scoped credentials without local coding")
	}
	return p.checkVerifier(profiles[0])
}

func (p Pipeline) checkVerifier(v VerificationProfile) error {
	r := p.OrcaDelivery.Route()
	h, err := v.evidenceHash()
	if err != nil || h != r.Verifier || !v.CriterionReportRequired || v.ImageID != p.DockerSandbox.ImageID || v.Provider != r.Provider || v.APIBaseURL != r.APIBase || v.Repository != r.Name {
		return fmt.Errorf("Orca independent verification binding changed")
	}
	return nil
}

func (p Pipeline) checkOrcaTask(s Submission) error {
	r := p.OrcaDelivery.Route()
	originOK := s.Task.OriginKind == "issue" && s.Task.Feedback == nil
	if s.Task.OriginKind == "pull_request" && s.Task.Feedback != nil && s.Task.Feedback.ExecutionValid() && s.Task.OriginRevision == s.Task.SourceBaseSHA && s.Task.OriginNumber > 0 {
		_, err := publicationBranchLease(s)
		originOK = err == nil && s.Task.Feedback.TargetBranch != s.Task.BranchName
	}
	if r.Repository != deliveryRepository(s) || s.Task.InstallationID != r.Installation || s.Task.ExecutorProfile != r.Agent || !originOK || s.Task.Campaign != nil || !s.Limits.Workflow.Enabled || !s.Limits.Workflow.RequireCriterionEvidence || len(s.Plan.AcceptanceCriteria) == 0 {
		return &orcaDeliveryFailure{fmt.Errorf("Orca route does not cover this installation, repository, task or plan")}
	}
	return nil
}

func VerificationDigest(file string) (string, error) {
	entries, err := readVerificationProfiles(file)
	if err != nil || len(entries) != 1 || !entries[0].CriterionReportRequired {
		return "", fmt.Errorf("expected one approved criterion verifier")
	}
	return entries[0].evidenceHash()
}

func (p Pipeline) CheckDispatchReady() error { return p.checkRoute("") }
func (p Pipeline) checkRoute(attempt string) error {
	if p.OrcaDelivery == nil {
		return nil
	}
	entries, err := readVerificationProfiles(p.VerificationProfileFile)
	if err != nil || len(entries) != 1 || p.checkVerifier(entries[0]) != nil {
		return fmt.Errorf("verification binding changed")
	}
	if attempt != "" {
		return p.OrcaDelivery.PublicationReady(attempt)
	}
	return p.OrcaDelivery.Ready()
}

func (p Pipeline) HandbackLimits(s domain.OrcaRouteScope) (worktreesync.Limits, error) {
	l := worktreesync.DefaultLimits()
	if err := p.matchRoute(s); err != nil {
		return l, err
	}
	if p.MaxChangedFiles > 0 {
		l.Files = p.MaxChangedFiles
	}
	if p.MaxDiffBytes > 0 {
		l.Bytes = min(p.MaxDiffBytes, int64(orcafleet.MaxPatchBytes))
	}
	l.Verified = true
	l.Allowed = p.AllowedPaths
	report, e := p.OrcaDelivery.Snapshot()
	if e != nil {
		return l, e
	}
	for _, n := range report.Nodes {
		if n.State == "ready" && n.SyncCapable && (s.Run == "" || n.Run == s.Run) && (s.Node == "" || s.Node == n.Name) {
			l.Ready++
		}
	}
	return l, nil
}
func (p Pipeline) matchRoute(s domain.OrcaRouteScope) error {
	if p.OrcaDelivery == nil {
		return fmt.Errorf("managed Orca delivery required")
	}
	r := p.OrcaDelivery.Route()
	if s.Installation.String() != r.Installation || s.Provider != r.Provider || s.Repository != r.Name || s.APIBase != r.APIBase || s.Profile != r.Agent {
		return fmt.Errorf("Orca route mismatch")
	}
	return nil
}
func (p Pipeline) CheckOrcaRoute(ctx context.Context, s domain.OrcaRouteScope) error {
	if e := p.matchRoute(s); e != nil {
		return e
	}
	if err := p.OrcaDelivery.ReadyForTarget(s.Run, s.Node); err != nil {
		return err
	}
	return p.CheckOrcaExecutionReady(ctx)
}
