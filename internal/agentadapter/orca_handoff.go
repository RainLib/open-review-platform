package agentadapter

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcaexec"
)

type orcaBindingKey struct{}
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
		Criteria: submission.Plan.AcceptanceCriteria, Agent: submission.Task.ExecutorProfile, Deadline: deadline.UTC(),
	}
	patch, err := pipeline.OrcaHandoff.AwaitPatch(ctx, ticket, func(r orcaexec.Receipt) error {
		o := &domain.OrcaDispatch{Run: r.Run, Task: r.Task, Dispatch: r.Dispatch}
		return requirePublicationLease(context.WithValue(ctx, orcaBindingKey{}, o), "orca-dispatched")
	})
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

// An Orca adapter serves one scope exclusively, including repair and recovery.
// Never fall through to a local model when the bridge is unavailable.
func (p Pipeline) ValidateOrca() error {
	if p.OrcaHandoff == nil {
		return nil
	}
	r := p.OrcaHandoff.Route()
	profiles, err := readVerificationProfiles(p.VerificationProfileFile)
	if err != nil || len(profiles) != 1 || p.Shared != nil || p.ExecutorKind != r.Agent || p.CredentialSource == nil || p.DockerSandbox == nil || p.ExecutorIdentityPool == nil || p.GitHubToken != "" || p.GitLabToken != "" || p.GitLabAllowHTTP || len(p.AllowedPaths) == 0 || p.CodeModelBroker.APIBaseURL != "" || p.CodeModelBroker.APIKey != "" || p.ClaudeModelBroker.APIBaseURL != "" || p.ClaudeModelBroker.APIKey != "" {
		return fmt.Errorf("Orca requires a dedicated single-repository adapter, isolated verifier and scoped credentials without local coding")
	}
	return p.checkVerifier(profiles[0])
}

func (p Pipeline) checkVerifier(v VerificationProfile) error {
	r := p.OrcaHandoff.Route()
	h, err := v.evidenceHash()
	if err != nil || h != r.Verifier || !v.CriterionReportRequired || v.ImageID != p.DockerSandbox.ImageID || v.Provider != r.Provider || v.APIBaseURL != r.APIBase || v.Repository != r.Name {
		return fmt.Errorf("Orca independent verification binding changed")
	}
	return nil
}

func (p Pipeline) checkOrcaTask(s Submission) error {
	r := p.OrcaHandoff.Route()
	if r.Repository != orcaRepository(s) || s.Task.InstallationID != r.Installation || s.Task.ExecutorProfile != r.Agent || s.Task.OriginKind != "issue" || s.Task.Campaign != nil || s.Task.Feedback != nil || !s.Limits.Workflow.Enabled || !s.Limits.Workflow.RequireCriterionEvidence || len(s.Plan.AcceptanceCriteria) == 0 {
		return &orcaHandoffFailure{fmt.Errorf("Orca route does not cover this installation, repository, task or plan")}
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

func (p Pipeline) CheckDispatchReady() error {
	if p.OrcaHandoff == nil {
		return nil
	}
	entries, err := readVerificationProfiles(p.VerificationProfileFile)
	if err != nil || len(entries) != 1 || p.checkVerifier(entries[0]) != nil {
		return fmt.Errorf("verification binding changed")
	}
	return p.OrcaHandoff.Ready()
}
