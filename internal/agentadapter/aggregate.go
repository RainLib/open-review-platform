package agentadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type AggregateProfile struct {
	VerificationProfile
	Members []domain.AggregateRepository `json:"members"`
}

// AggregateCoordinator is local to the same isolated Adapter instance. The
// control plane owns every lease and receives the exact commit-set receipt.
// A lost instance never re-runs a started group from its unfinished state.
type AggregateCoordinator struct {
	profiles []AggregateProfile
	mu       sync.Mutex
	runs     map[string]*aggregateRun
}

func OpenAggregateCoordinator(path string) (*AggregateCoordinator, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("aggregate verifier catalog requires an absolute clean path")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 64<<10 {
		return nil, fmt.Errorf("aggregate verifier catalog must be a private, bounded regular file")
	}
	var config struct {
		Version int                `json:"version"`
		Entries []AggregateProfile `json:"entries"`
	}
	decoder := json.NewDecoder(io.LimitReader(f, (64<<10)+1))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&config); err != nil || decoder.Decode(new(any)) != io.EOF || config.Version != 1 ||
		len(config.Entries) == 0 || len(config.Entries) > 100 {
		return nil, fmt.Errorf("invalid aggregate verifier catalog")
	}
	for i, profile := range config.Entries {
		parent := aggregateProfileParent(profile)
		if err = profile.VerificationProfile.valid(); err != nil || !parent.Valid() ||
			len(profile.Members) < 2 || len(profile.Members) > domain.MaxAggregateRepositories {
			return nil, fmt.Errorf("invalid aggregate verifier profile %d", i+1)
		}
		seen := map[domain.AggregateRepository]bool{parent: true}
		for _, repo := range profile.Members {
			if !repo.Valid() || seen[repo] {
				return nil, fmt.Errorf("invalid member in aggregate verifier profile %d", i+1)
			}
			seen[repo] = true
		}
	}
	return &AggregateCoordinator{profiles: config.Entries, runs: make(map[string]*aggregateRun)}, nil
}

func aggregateProfileParent(p AggregateProfile) domain.AggregateRepository {
	return domain.AggregateRepository{Provider: p.Provider, APIBaseURL: p.APIBaseURL, Repository: p.Repository}
}

func aggregateTaskRepository(s Submission) domain.AggregateRepository {
	return domain.AggregateRepository{Provider: s.Task.Provider, APIBaseURL: s.Task.APIBaseURL, Repository: s.Task.Repository}
}

func validAggregateSubmission(s Submission) bool {
	if s.Task.Aggregate == nil {
		return true
	}
	return s.Task.OriginKind == "issue" && s.Task.Campaign == nil && s.Task.Feedback == nil &&
		s.Limits.Workflow.Enabled && s.Limits.Workflow.RequireCriterionEvidence && len(s.Limits.Workflow.RequiredChecks) != 0 &&
		s.Task.Aggregate.ValidFor(aggregateTaskRepository(s), s.Task.OriginNumber, s.Task.SourceBaseSHA, s.Plan.Revision, s.Plan.SHA256)
}

func (c *AggregateCoordinator) profileFor(b domain.AgentAggregateBinding) (AggregateProfile, error) {
	var match AggregateProfile
	matches := 0
	for _, profile := range c.profiles {
		if aggregateProfileParent(profile) != b.Parent.AggregateRepository || len(profile.Members) != len(b.Members) {
			continue
		}
		hit := 0
		for _, m := range b.Members {
			for _, repo := range profile.Members {
				if repo == m.AggregateRepository {
					hit++
				}
			}
		}
		if hit == len(profile.Members) {
			match = profile
			matches++
		}
	}
	if matches != 1 {
		return match, fmt.Errorf("aggregate requires one deployment-owned joint verifier for this exact repository set")
	}
	return match, nil
}

type aggregateExecutionFailure struct{ cause error }

func (e *aggregateExecutionFailure) Error() string {
	return "aggregate workspace did not produce a verified commit set"
}
func (e *aggregateExecutionFailure) Unwrap() error { return e.cause }

type aggregateSlot struct {
	workspace  string
	submission Submission
}

type aggregateCandidate struct {
	patch  string
	digest string
}

type aggregateRun struct {
	ctx     context.Context
	cancel  context.CancelFunc
	expires time.Time

	mu          sync.Mutex
	binding     domain.AgentAggregateBinding
	profile     AggregateProfile
	executor    string
	slots       map[string]aggregateSlot
	candidates  map[string]aggregateCandidate
	heads       map[string]domain.AgentAggregateHead
	proof       *domain.AgentAggregateProof
	coded       chan struct{}
	tested      chan struct{}
	released    chan struct{}
	checkpoints map[string]bool
	err         error
}

func (c *AggregateCoordinator) join(p Pipeline, workspace string, s Submission, deadline time.Time) (*aggregateRun, bool, error) {
	if c == nil || !validAggregateSubmission(s) || s.Task.Aggregate == nil {
		return nil, false, fmt.Errorf("aggregate handoff requires an enabled joint verifier and approved workspace")
	}
	b := *s.Task.Aggregate
	key := b.GroupSHA()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, existing := range c.runs {
		if !time.Now().Before(existing.expires) {
			delete(c.runs, id)
		}
	}
	g := c.runs[key]
	if g == nil {
		profile, err := c.profileFor(b)
		if err != nil {
			return nil, false, err
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		g = &aggregateRun{ctx: ctx, cancel: cancel, expires: deadline, binding: b, profile: profile, executor: p.ExecutorKind,
			slots: make(map[string]aggregateSlot), heads: make(map[string]domain.AgentAggregateHead),
			coded: make(chan struct{}), tested: make(chan struct{}), released: make(chan struct{}), checkpoints: make(map[string]bool)}
		c.runs[key] = g
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil || g.ctx.Err() != nil || g.executor != p.ExecutorKind || g.slots[b.Role].workspace != "" {
		return nil, false, fmt.Errorf("aggregate group is terminal or already has this role")
	}
	g.slots[b.Role] = aggregateSlot{workspace: workspace, submission: s}
	return g, len(g.slots) == len(b.Members), nil
}

func (g *aggregateRun) fail(err error) {
	if err == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err == nil && len(g.checkpoints) != len(g.binding.Members) {
		g.err = err
		g.cancel()
	}
}

// Each stage runs once, in the last local entrant's goroutine. Other
// participants do not hold a sandbox identity while waiting for peers.
func (g *aggregateRun) code(p Pipeline) {
	candidates, err := g.buildCandidates(p)
	if err != nil {
		g.fail(err)
		return
	}
	g.mu.Lock()
	g.candidates = candidates
	close(g.coded)
	g.mu.Unlock()
}

func (g *aggregateRun) candidate(ctx context.Context, role string) (aggregateCandidate, error) {
	select {
	case <-ctx.Done():
		g.fail(ctx.Err())
	case <-g.ctx.Done():
	case <-g.coded:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return aggregateCandidate{}, g.err
	}
	if c, ok := g.candidates[role]; ok && ctx.Err() == nil && g.ctx.Err() == nil {
		return c, nil
	}
	return aggregateCandidate{}, fmt.Errorf("approved aggregate did not finish its coding phase within the lease")
}

func (g *aggregateRun) verify(ctx context.Context, p Pipeline, head domain.AgentAggregateHead) (*domain.AgentAggregateProof, error) {
	g.mu.Lock()
	if g.err != nil || g.ctx.Err() != nil || g.heads[head.Key].AttemptID != uuid.Nil || g.slots[head.Key].workspace == "" {
		g.mu.Unlock()
		return nil, fmt.Errorf("aggregate candidate is stale or duplicated")
	}
	g.heads[head.Key] = head
	last := len(g.heads) == len(g.binding.Members)
	g.mu.Unlock()
	if last {
		proof, err := g.testCommitSet(p)
		if err != nil {
			g.fail(err)
		} else {
			g.mu.Lock()
			if g.err == nil && g.ctx.Err() == nil {
				g.proof = proof
				g.candidates, g.slots, g.heads = nil, nil, nil
				close(g.tested)
			}
			g.mu.Unlock()
		}
	}
	select {
	case <-ctx.Done():
		g.fail(ctx.Err())
	case <-g.ctx.Done():
	case <-g.tested:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return nil, g.err
	}
	if g.proof == nil || ctx.Err() != nil {
		return nil, fmt.Errorf("joint verifier did not attest the approved commit set within the lease")
	}
	return g.proof, nil
}

// Before any provider write, all participants must have successfully
// re-read their origins and recorded their own control-plane checkpoint.
// An outage during an actual provider push is still not an atomic failure.
func (g *aggregateRun) awaitPublication(ctx context.Context, role string) error {
	g.mu.Lock()
	if g.proof == nil || g.err != nil || g.ctx.Err() != nil || g.checkpoints[role] || ctx.Err() != nil {
		g.mu.Unlock()
		return fmt.Errorf("aggregate publication checkpoint is unavailable")
	}
	g.checkpoints[role] = true
	if len(g.checkpoints) == len(g.binding.Members) {
		close(g.released)
		g.cancel()
	}
	g.mu.Unlock()
	select {
	case <-ctx.Done():
		g.fail(ctx.Err())
	case <-g.ctx.Done():
	case <-g.released:
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	if len(g.checkpoints) != len(g.binding.Members) || ctx.Err() != nil {
		return fmt.Errorf("all prepared aggregate publication checkpoints were not retained")
	}
	return nil
}

func (g *aggregateRun) buildCandidates(p Pipeline) (map[string]aggregateCandidate, error) {
	root, err := os.MkdirTemp(p.WorkspaceRoot, "agent-aggregate-edit-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	configs := make(map[string][32]byte)
	var plan strings.Builder
	plan.WriteString("This is one coordinated change across the approved child repositories. Each directory below is an independent checkout. Edit only the listed child directories. The adapter will verify and publish a separate patch per repository. Do not create or edit files in the shared root itself.\n")
	for _, member := range g.binding.Members {
		slot := g.slots[member.Key]
		dir := filepath.Join(root, member.Key)
		if err = cloneAggregateMember(g.ctx, p, slot.workspace, dir, member.BaseSHA, slot.submission.Task.BranchName); err != nil {
			return nil, err
		}
		config, err := trustedGitConfig(dir)
		if err != nil {
			return nil, err
		}
		configs[member.Key] = config
		fmt.Fprintf(&plan, "\n### Directory `%s/` (%s)\n%s\n", member.Key, member.Repository, slot.submission.Plan.Summary)
	}
	if plan.Len() > 384<<10 {
		return nil, fmt.Errorf("combined approved coding plans exceed the shared workspace budget")
	}
	s := g.slots[g.binding.Members[0].Key].submission
	s.Plan.Summary = plan.String()
	s.Task.WorkPlanPrerequisites = nil
	run := p.runAgent
	if p.aggregateAgent != nil {
		run = p.aggregateAgent
	}
	if err = run(g.ctx, root, s); err != nil {
		return nil, err
	}
	dirents, err := os.ReadDir(root)
	if err != nil || len(dirents) != len(g.slots) {
		return nil, fmt.Errorf("coding Agent changed the aggregate workspace layout")
	}
	for _, entry := range dirents {
		if !entry.IsDir() || g.slots[entry.Name()].workspace == "" {
			return nil, fmt.Errorf("coding Agent changed the aggregate workspace layout")
		}
	}
	candidates := make(map[string]aggregateCandidate, len(g.slots))
	for _, member := range g.binding.Members {
		slot := g.slots[member.Key]
		dir := filepath.Join(root, member.Key)
		if err = p.verifyGitState(g.ctx, dir, configs[member.Key], slot.submission.Task.BranchName, member.BaseSHA); err != nil {
			return nil, fmt.Errorf("aggregate member %s changed Git metadata: %w", member.Key, err)
		}
		if _, err = p.git(g.ctx, dir, noGitCredential, "reset"); err != nil {
			return nil, err
		}
		files, _, digest, err := p.validatePatch(g.ctx, dir, slot.submission)
		if err != nil || len(files) == 0 {
			return nil, fmt.Errorf("aggregate member %s did not produce a publishable patch", member.Key)
		}
		patch, err := p.git(g.ctx, dir, noGitCredential, "diff", "--binary")
		if err != nil {
			return nil, err
		}
		candidates[member.Key] = aggregateCandidate{patch: patch, digest: digest}
	}
	return candidates, nil
}

func (g *aggregateRun) testCommitSet(p Pipeline) (*domain.AgentAggregateProof, error) {
	root, err := os.MkdirTemp(p.WorkspaceRoot, "agent-aggregate-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	configs := make(map[string][32]byte)
	proof := &domain.AgentAggregateProof{GroupSHA: g.binding.GroupSHA()}
	for _, m := range g.binding.Members {
		slot, head := g.slots[m.Key], g.heads[m.Key]
		dir := filepath.Join(root, m.Key)
		if err = cloneAggregateMember(g.ctx, p, slot.workspace, dir, head.HeadSHA, slot.submission.Task.BranchName); err != nil {
			return nil, err
		}
		config, err := trustedGitConfig(dir)
		if err != nil {
			return nil, err
		}
		configs[m.Key] = config
		proof.Heads = append(proof.Heads, head)
	}
	p.verificationCriteria = nil
	verify := p.runVerification
	if p.verifyCommand != nil {
		verify = p.verifyCommand
	}
	evidence, err := verify(g.ctx, root, g.profile.VerificationProfile)
	if err != nil {
		return nil, err
	}
	for _, m := range g.binding.Members {
		dir := filepath.Join(root, m.Key)
		slot, head := g.slots[m.Key], g.heads[m.Key]
		if err = p.verifyGitState(g.ctx, dir, configs[m.Key], slot.submission.Task.BranchName, head.HeadSHA); err != nil {
			return nil, fmt.Errorf("joint verifier changed Git state in %s", m.Key)
		}
		if _, err = p.git(g.ctx, dir, noGitCredential, "diff", "--quiet", "HEAD", "--"); err != nil {
			return nil, fmt.Errorf("joint verifier modified tracked files in %s", m.Key)
		}
	}
	proof.ProfileSHA, proof.OutputSHA, proof.OutputBytes = evidence.ProfileSHA256, evidence.OutputSHA256, evidence.OutputBytes
	if !proof.Valid() {
		return nil, fmt.Errorf("joint verifier returned invalid evidence")
	}
	return proof, nil
}

func cloneAggregateMember(ctx context.Context, p Pipeline, source, target, head, branch string) error {
	if _, err := p.git(ctx, p.WorkspaceRoot, noGitCredential, "clone", "--no-hardlinks", "--no-checkout", "--", source, target); err != nil {
		return fmt.Errorf("isolate aggregate checkout: %w", err)
	}
	// Remove the local clone origin. The shared coding/verifier container
	// sees the prepared files, never a provider write URL with credentials.
	if _, err := p.git(ctx, target, noGitCredential, "remote", "remove", "origin"); err != nil {
		return err
	}
	if _, err := p.git(ctx, target, noGitCredential, "switch", "--force-create", branch, head); err != nil {
		return fmt.Errorf("pin aggregate checkout to exact commit: %w", err)
	}
	return nil
}
