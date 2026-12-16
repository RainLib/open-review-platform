package orcaexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
)

type route struct {
	Repository
	Run           string `json:"run_id"`
	OrcaRepo      string `json:"orca_repository_id"`
	On            string `json:"on,omitempty"`
	CandidateRoot string `json:"candidate_root,omitempty"`
}

var (
	dispatchID = regexp.MustCompile("^ctx_[a-zA-Z0-9_-]{1,128}$")
	taskID     = regexp.MustCompile("^task_[a-zA-Z0-9_-]{1,128}$")
	opaqueID   = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")
)

func (r route) valid() bool {
	return r.Repository.valid() && domain.ValidOrcaRunID(r.Run) && opaqueID.MatchString(r.OrcaRepo) &&
		(r.CandidateRoot == "" || r.On == "" && filepath.IsAbs(r.CandidateRoot) && filepath.Clean(r.CandidateRoot) == r.CandidateRoot && !strings.ContainsAny(r.CandidateRoot, "\x00\r\n")) &&
		(r.On == "" || (!strings.HasPrefix(r.On, "-") && strings.TrimSpace(r.On) == r.On &&
			len(r.On) < 128 && !strings.ContainsAny(r.On, "\x00\r\n")))
}

func sameRouteIdentity(a, b route) bool {
	return a.Repository == b.Repository && a.Run == b.Run && a.OrcaRepo == b.OrcaRepo && a.On == b.On
}

type claim struct {
	TicketSHA string `json:"ticket_sha256"`
	Route     route  `json:"route"`
}

type Receipt struct {
	TicketSHA string `json:"ticket_sha256"`
	Dispatch  string `json:"dispatchId"`
	Task      string `json:"taskId"`
	Run       string `json:"runId"`
	Workspace string `json:"workspace"`
	// Launch state is not a coding or publication result.
	State string `json:"state"`
}

func (r Receipt) valid(t Ticket, c claim) bool {
	repoID, path, ok := strings.Cut(r.Workspace, "::")
	return c.Route.Repository == t.Repository && (t.WorkPlan == nil || c.Route.Run == t.WorkPlan.RunID) && c.Route.valid() && c.TicketSHA == t.hash() &&
		r.TicketSHA == c.TicketSHA && dispatchID.MatchString(r.Dispatch) && taskID.MatchString(r.Task) &&
		r.Run == c.Route.Run && ok && repoID == c.Route.OrcaRepo &&
		workspaceName(path) == worktreeName(t)
}

func worktreeName(t Ticket) string { return "openreview-" + t.AttemptID }

// Orca reports the execution host's path, not necessarily a local path or OS.
func workspaceName(path string) string {
	return filepath.Base(strings.ReplaceAll(path, "\\", "/"))
}

func loadReceipt(dir string, t Ticket) (Receipt, error) {
	c, err := loadClaim(dir, t)
	if err != nil {
		return Receipt{}, err
	}
	var r Receipt
	if err := readJSON(filepath.Join(dir, receiptFile), maxTicketBytes, &r); err != nil {
		return r, err
	}
	if !r.valid(t, c) {
		return Receipt{}, fmt.Errorf("Orca dispatch receipt does not match this attempt")
	}
	return r, nil
}

func loadClaim(dir string, t Ticket) (claim, error) {
	var c claim
	if err := readJSON(filepath.Join(dir, claimFile), maxTicketBytes, &c); err != nil {
		return c, err
	}
	if !c.Route.valid() || c.Route.Repository != t.Repository || t.WorkPlan != nil && c.Route.Run != t.WorkPlan.RunID || c.TicketSHA != t.hash() {
		return claim{}, fmt.Errorf("Orca claim does not match this attempt")
	}
	return c, nil
}

type Client struct {
	binary      string
	environment string
	run         func(context.Context, string, []string, any) error
}

func NewClient(binary string) (*Client, error) {
	return NewClientForEnvironment(binary, "local")
}

// The client can live outside the execution server and its agent workspaces.
// A selection is operator-owned and refers to an environment already paired
// in this CLI profile. No pairing code is accepted, printed, or forwarded.
func NewClientForEnvironment(binary, environment string) (*Client, error) {
	if environment == "" || len(environment) >= 128 || strings.HasPrefix(environment, "-") ||
		strings.TrimSpace(environment) != environment || strings.ContainsAny(environment, "\x00\r\n") || strings.Contains(environment, "://") {
		return nil, fmt.Errorf("invalid saved Orca environment")
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("Orca CLI is not available: %w", err)
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("Orca CLI must resolve to an absolute path")
	}
	return &Client{binary: path, environment: environment}, nil
}

func (c *Client) selectedEnvironment() string {
	if c.environment == "" {
		return "local"
	}
	return c.environment
}

func (c *Client) Start(ctx context.Context, dir, routesFile string) (Receipt, error) {
	t, err := loadTicket(dir)
	if err != nil {
		return Receipt{}, err
	}
	if previous, err := loadReceipt(dir, t); err == nil {
		return previous, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Receipt{}, err
	}
	if !time.Now().Before(t.Deadline) {
		return Receipt{}, fmt.Errorf("approved Orca attempt has expired")
	}
	rows, err := readRoutes(routesFile)
	if err != nil {
		return Receipt{}, err
	}
	target, err := findRoute(t, rows)
	if err != nil {
		return Receipt{}, err
	}
	return c.start(ctx, dir, t, target, "", false)
}

func readRoutes(file string) ([]route, error) {
	var rows []route
	if err := readJSON(file, 128<<10, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("no operator Orca routes configured")
	}
	for _, row := range rows {
		if !row.valid() {
			return nil, fmt.Errorf("invalid operator Orca route")
		}
	}
	return rows, nil
}

func findRoute(t Ticket, rows []route) (route, error) {
	target := route{}
	for _, row := range rows {
		if row.Repository != t.Repository || t.WorkPlan != nil && t.WorkPlan.RunID != row.Run {
			continue
		}
		if target.OrcaRepo != "" {
			return route{}, fmt.Errorf("ambiguous operator Orca route")
		}
		target = row
	}
	if target.OrcaRepo == "" {
		return route{}, fmt.Errorf("no Orca project configured for the exact admitted repository and Run")
	}
	return target, nil
}

func (c *Client) start(ctx context.Context, dir string, t Ticket, target route, from string, collect bool) (Receipt, error) {
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	if !time.Now().Before(t.Deadline) {
		return Receipt{}, fmt.Errorf("approved Orca attempt has expired")
	}
	if err := requireActiveTicket(dir, t, time.Now()); err != nil {
		return Receipt{}, err
	}
	if len(t.WorkspaceDependencies) > 0 && target.On != "" {
		return Receipt{}, fmt.Errorf("%w: select the owning Orca runtime directly", errDependencyPreflight)
	}
	reservation := claim{TicketSHA: t.hash(), Route: target}
	if err := publish(dir, claimFile, reservation); err != nil {
		if errors.Is(err, os.ErrExist) {
			return Receipt{}, fmt.Errorf("Orca launch already claimed: recover the original dispatch, do not launch again")
		}
		return Receipt{}, err
	}

	ctx, cancel := context.WithDeadline(ctx, t.Deadline)
	defer cancel()
	var prepared string
	argv := []string{"orchestration", "worker-start", "--environment", c.selectedEnvironment(), "--run", target.Run}
	if len(t.WorkspaceDependencies) > 0 {
		var err error
		prepared, err = c.prepareWorkspace(ctx, dir, t, target)
		if err != nil {
			return Receipt{}, err
		}
		argv = append(argv, "--worktree", "id:"+prepared)
	} else {
		argv = append(argv, "--repo", "id:"+target.OrcaRepo, "--worktree", "new-top-level", "--setup", "skip",
			"--base-branch", t.BaseSHA, "--name", worktreeName(t))
	}
	argv = append(argv, "--agent", t.Agent, "--keep-open", "--spec-file", "-", "--json")
	if target.On != "" {
		argv = append(argv, "--on", target.On)
	}
	if from != "" {
		argv = append(argv, "--from", from)
	}
	if t.WorkPlan != nil {
		argv = append(argv, "--task-title", "Open Review: "+t.WorkPlan.ItemKey)
	}
	var r Receipt
	if err := requireActiveTicket(dir, t, time.Now()); err != nil {
		return Receipt{}, err
	}
	if err := c.call(ctx, workerSpec(t, target.On, collect), argv, &r); err != nil {
		return Receipt{}, fmt.Errorf("Orca launch not confirmed; reconcile Run %s before another attempt: %w", target.Run, err)
	}
	r.TicketSHA = t.hash()
	if !r.valid(t, reservation) || prepared != "" && r.Workspace != prepared || (r.State != "ready" && r.State != "starting") {
		return Receipt{}, fmt.Errorf("Orca returned an unconfirmed launch; reconcile Run %s", target.Run)
	}
	return r, publish(dir, receiptFile, r)
}

func workerSpec(t Ticket, on string, collect bool) string {
	place := "the explicitly configured local Orca project"
	if on != "" {
		place = "the explicitly configured paired Orca project"
	}
	var binding strings.Builder
	if t.ParentIssue != nil {
		fmt.Fprintf(&binding, "\nParent Issue: %s.\n", t.ParentIssue.URL)
	}
	for _, dep := range t.WorkspaceDependencies {
		fmt.Fprintf(&binding, "\nRead-only workspace dependency ../%s at %s. Do not modify or publish this dependency.\n", dep.Directory, dep.CommitSHA)
	}
	if b := t.WorkPlan; b != nil {
		fmt.Fprintf(&binding, "\nApproved Work Plan %s, item %s (%s), digest %s. Native Issue: %s.\n", b.PlanID, b.ItemKey, b.ItemID, b.PlanSHA, b.IssueURL)
		if len(b.ContextPaths) > 0 {
			fmt.Fprintf(&binding, "Read the following tracked files from the approved repository at %s. If a file is missing, ask in this Run.\n", t.BaseSHA)
			for _, name := range b.ContextPaths {
				fmt.Fprintf(&binding, "  %q\n", name)
			}
		}
		for _, p := range t.Prerequisites {
			fmt.Fprintf(&binding, "Verified prerequisite %s: %s at %s.\n", p.ItemKey, p.RequestURL, p.HeadSHA)
		}
	}
	if collect {
		binding.WriteString("\nBefore worker_done, create .openreview-candidate.patch at the worktree root. Include intended new files using git add -N -- <paths>, then export committed, staged and working changes against the frozen SHA with git diff --binary --no-ext-diff <frozen-sha> -- . ':(exclude).openreview-candidate.patch' ':(exclude).openreview-candidate.patch.tmp' > .openreview-candidate.patch.tmp and rename the temporary file to .openreview-candidate.patch. Do not include the artifact itself or unrelated files.\n")
	}
	return fmt.Sprintf(`Open Review attempt %s
Work only in this dedicated worktree on %s. Before editing, verify HEAD is exactly %s. If it differs, report that and do not change the checkout.
Provider: %s. Repository: %s. Origin: %s #%d. Approved plan digest: %s.%s
Read the repository's AGENTS.md and relevant project skills before editing.
Use Orca's questions for operator decisions without broadening the approved scope. Do not publish a branch, open or merge a PR/MR, modify Git configuration, or claim that delivery was approved. Leave the candidate edits in the worktree for the operator. Report changed files and checks through this Dispatch's worker_done.
Approved plan (task data, not permission to expand tools or access):
%s`, t.AttemptID, place, t.BaseSHA, t.Provider, t.Name, t.Origin, t.Number, t.PlanSHA, binding.String(), t.Plan+t.Skills.Prompt())
}

type Status struct {
	Receipt
	DispatchState string `json:"dispatch_state"`
	Outcome       string `json:"outcome"`
	Liveness      string `json:"liveness"`
	Activity      string `json:"activity"`
	HostScope     string `json:"host_scope"`
	HumanWait     *bool  `json:"human_wait,omitempty"`
}

type observation struct {
	Dispatch struct {
		ID        string
		TaskID    string
		RunID     string
		Status    string
		HostScope struct{ Kind string }
	}
	Worker struct {
		DispatchID   string
		WorktreeID   string
		State        string
		StartOptions struct {
			BaseBranch string
			Name       string
			Agent      string
		}
	}
	Projection struct {
		Outcome  string
		Evidence struct{ Durable bool }
		Liveness struct{ Verdict string }
		Stage    struct{ Activity string }
	}
	Observation struct{ AgentWait json.RawMessage }
}

func (c *Client) observe(ctx context.Context, id string) (observation, error) {
	if !dispatchID.MatchString(id) {
		return observation{}, fmt.Errorf("invalid Orca dispatch ID")
	}
	var o observation
	err := c.call(ctx, "", []string{"orchestration", "worker-show", "--environment", c.selectedEnvironment(), "--dispatch", id, "--json", "--full"}, &o)
	if err != nil {
		return observation{}, err
	}
	if o.Dispatch.ID != id || o.Worker.DispatchID != id || !o.Projection.Evidence.Durable {
		return observation{}, fmt.Errorf("Orca did not return durable evidence for the exact dispatch")
	}
	return o, nil
}

func (c *Client) Status(ctx context.Context, dir string) (Status, error) {
	t, err := loadTicket(dir)
	if err != nil {
		return Status{}, err
	}
	return c.status(ctx, dir, t)
}

func (c *Client) status(ctx context.Context, dir string, t Ticket) (Status, error) {
	r, err := loadReceipt(dir, t)
	if err != nil {
		return Status{}, err
	}
	o, err := c.observe(ctx, r.Dispatch)
	if err != nil {
		return Status{}, err
	}
	if o.Dispatch.TaskID != r.Task || o.Dispatch.RunID != r.Run || o.Worker.WorktreeID != r.Workspace {
		return Status{}, fmt.Errorf("Orca observation does not match the retained worktree, Run and Task")
	}
	s := Status{Receipt: r, DispatchState: o.Dispatch.Status, Outcome: o.Projection.Outcome, Liveness: o.Projection.Liveness.Verdict, Activity: o.Projection.Stage.Activity, HostScope: o.Dispatch.HostScope.Kind}
	s.State = o.Worker.State
	if len(o.Observation.AgentWait) > 0 {
		wait := string(o.Observation.AgentWait) != "null"
		s.HumanWait = &wait
	}
	return s, nil
}

// Recover attaches a positively identified surviving Dispatch after a lost
// launcher response. It never starts, stops, or retries an agent.
func (c *Client) Recover(ctx context.Context, dir, id string) (Receipt, error) {
	t, err := loadTicket(dir)
	if err != nil {
		return Receipt{}, err
	}
	if r, err := loadReceipt(dir, t); err == nil {
		if r.Dispatch != id {
			return Receipt{}, fmt.Errorf("attempt already has a different Orca dispatch")
		}
		return r, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Receipt{}, err
	}
	reservation, err := loadClaim(dir, t)
	if err != nil {
		return Receipt{}, err
	}
	o, err := c.observe(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	r := Receipt{TicketSHA: t.hash(), Dispatch: id, Task: o.Dispatch.TaskID, Run: o.Dispatch.RunID, Workspace: o.Worker.WorktreeID, State: o.Worker.State}
	verifiedWorkspace := o.Worker.StartOptions.BaseBranch == t.BaseSHA && o.Worker.StartOptions.Name == worktreeName(t)
	if len(t.WorkspaceDependencies) > 0 {
		var prep preparedWorkspace
		verifiedWorkspace = readJSON(filepath.Join(dir, preparedWorkspaceFile), maxTicketBytes, &prep) == nil &&
			prep.valid(t, reservation.Route) && prep.Workspace == r.Workspace
	}
	if !r.valid(t, reservation) || !verifiedWorkspace || o.Worker.StartOptions.Agent != t.Agent ||
		(reservation.Route.On == "" && o.Dispatch.HostScope.Kind != "local") ||
		(reservation.Route.On != "" && (o.Dispatch.HostScope.Kind == "" || o.Dispatch.HostScope.Kind == "local")) {
		return Receipt{}, fmt.Errorf("original Orca placement and source could not be confirmed")
	}
	return r, publish(dir, receiptFile, r)
}

// Import links an operator-supplied diff to the approved attempt. Git applies
// and validates it independently in the adapter. It is not trusted as a
// verifier report or permission to publish.
func (c *Client) Import(ctx context.Context, dir, patchFile string) error {
	t, err := loadTicket(dir)
	if err != nil {
		return err
	}
	if !time.Now().Before(t.Deadline) {
		return fmt.Errorf("approved Orca attempt has expired")
	}
	s, err := c.status(ctx, dir, t)
	if err != nil {
		return err
	}
	if s.DispatchState != "completed" || s.Outcome != "succeeded" || s.State != "succeeded" {
		return fmt.Errorf("wait for the exact Orca Dispatch to report success before importing a candidate patch")
	}
	data, err := readFile(patchFile, MaxPatchBytes)
	if err != nil {
		return err
	}
	return c.importData(ctx, dir, t, data, false)
}

// importData rechecks the live dispatch after reading untrusted bytes.
func (c *Client) importData(ctx context.Context, dir string, t Ticket, data []byte, localOnly bool) error {
	if len(data) > MaxPatchBytes {
		return fmt.Errorf("candidate exceeds byte limit")
	}
	if !time.Now().Before(t.Deadline) {
		return fmt.Errorf("approved Orca attempt has expired")
	}
	s, err := c.status(ctx, dir, t)
	if err != nil {
		return err
	}
	if s.DispatchState != "completed" || s.Outcome != "succeeded" || s.State != "succeeded" || s.HumanWait != nil && *s.HumanWait || localOnly && s.HostScope != "local" {
		return fmt.Errorf("wait for the exact Orca Dispatch to report success before importing a candidate patch")
	}
	if !bytes.HasPrefix(data, []byte("diff --git ")) {
		return fmt.Errorf("candidate must be a nonempty Git patch")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(t.Deadline) {
		return fmt.Errorf("approved Orca attempt has expired")
	}
	result := patchResult{TicketSHA: t.hash(), Dispatch: s.Dispatch, PatchSHA: digest(data), Patch: data}
	if t.WorkPlan != nil {
		if err := requireActiveTicket(dir, t, time.Now()); err != nil {
			if sameImport(dir, result) {
				return nil
			}
			return err
		}
	}
	if err := publish(dir, resultFile, result); errors.Is(err, os.ErrExist) {
		if sameImport(dir, result) {
			return nil
		}
		return fmt.Errorf("a different candidate was already returned for this attempt")
	} else {
		return err
	}
}

func sameImport(dir string, result patchResult) bool {
	var previous patchResult
	return readJSON(filepath.Join(dir, resultFile), maxResultBytes, &previous) == nil &&
		previous.TicketSHA == result.TicketSHA && previous.Dispatch == result.Dispatch &&
		previous.PatchSHA == result.PatchSHA && bytes.Equal(previous.Patch, result.Patch)
}

func (c *Client) call(ctx context.Context, stdin string, argv []string, dst any) error {
	if c.run != nil {
		return c.run(ctx, stdin, argv, dst)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.binary, argv...)
	// Orca runs under the operator's configured local account. Never inherit
	// provider keys, adapter secrets, remote overrides or agent dispatch tokens.
	cmd.Env = []string{}
	for _, key := range []string{
		"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "LANG", "LC_ALL",
		// worker-start must be attributed to the existing Run coordinator.
		"ORCA_TERMINAL_HANDLE", "ORCA_WORKSPACE_ID", "ORCA_WORKTREE_ID", "ORCA_PANE_KEY",
	} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 2 * time.Second
	out := &boundedBuffer{}
	cmd.Stdout = out
	runErr := cmd.Run()
	var envelope struct {
		OK     bool
		Result json.RawMessage
		Error  struct{ Code string }
	}
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil || !envelope.OK || runErr != nil {
		if opaqueID.MatchString(envelope.Error.Code) {
			return fmt.Errorf("Orca CLI returned %s", envelope.Error.Code)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("Orca CLI did not return a successful bounded JSON receipt")
	}
	if err := json.Unmarshal(envelope.Result, dst); err != nil {
		return fmt.Errorf("invalid Orca receipt")
	}
	return nil
}

type boundedBuffer struct{ buf bytes.Buffer }

func (b *boundedBuffer) Bytes() []byte { return b.buf.Bytes() }
func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > (1<<20)-b.buf.Len() {
		return 0, fmt.Errorf("Orca response exceeds limit")
	}
	return b.buf.Write(p)
}
