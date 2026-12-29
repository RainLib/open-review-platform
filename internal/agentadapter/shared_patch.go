package agentadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

// Only proposals are multiplexed. The process sees no checkout mount, Git
// credentials, verifier or editor. The adapter applies a bounded data format
// in the existing private workspace under its original publication lease.
type SharedPatches struct {
	installation, repository string
	files                    []string
	slots                    chan struct{}
	mu                       sync.Mutex
	pool                     *agentnode.Pool
	name                     string
}

func (p *Pipeline) EnableSharedPatches(installation, repository string, files []string, capacity int) error {
	id, err := uuid.Parse(installation)
	if err != nil || id == uuid.Nil || id.String() != installation || repository == "" || len(files) < 1 || len(files) > 32 || capacity < 1 || capacity > 16 || p.ExecutorKind != "codex" || p.DockerSandbox == nil || p.VerificationProfileFile == "" || p.CodeModelBroker.valid() != nil {
		return errors.New("shared patches require exact installation, repository, files, Docker, Codex and independent verification")
	}
	seen := map[string]bool{}
	for _, f := range files {
		if !p.allowedPath(f) || !filepath.IsLocal(f) || strings.ContainsAny(f, "*?[]:") || seen[f] || !sourcePath(f) {
			return errors.New("shared patch file must be a distinct allowed source path")
		}
		seen[f] = true
	}
	p.Shared = &SharedPatches{installation: installation, repository: repository, files: append([]string(nil), files...), slots: make(chan struct{}, capacity)}
	return nil
}
func sourcePath(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	switch filepath.Ext(path) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".java", ".kt", ".rs", ".py", ".cs", ".vue", ".css", ".md", ".html", ".swift", ".rb", ".cpp", ".h":
		return true
	}
	return false
}
func (p Pipeline) sharedTask(s Submission) bool {
	return p.Shared != nil && s.Task.InstallationID == p.Shared.installation && s.Task.Repository == p.Shared.repository && s.Task.Campaign == nil && s.Task.ExecutorProfile == "codex"
}
func (p Pipeline) patchCommand(name, token string, flags []string) *exec.Cmd {
	c := p.DockerSandbox
	args := []string{"run", "--interactive", "--rm", "--pull", "never", "--name", name, "--label", sandboxOwnerLabel + "=" + c.WorkspaceVolume,
		"--network", c.InternalNetwork, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--pids-limit", "256", "--memory", "2g", "--cpus", "2", "--user", "10001:10001",
		"--tmpfs", "/tmp:rw,nosuid,nodev,size=268435456,mode=1777", "--workdir", "/tmp",
		"--env", "HOME=/tmp", "--env", "CODEX_HOME=/tmp", "--env", "OPENREVIEW_MODEL_CAPABILITY", "--entrypoint", "codex", c.ImageID}
	cmd := exec.Command(c.DockerBinary, append(args, flags...)...)
	cmd.Env = append(dockerClientEnvironment(), "OPENREVIEW_MODEL_CAPABILITY="+token)
	return cmd
}
func (p Pipeline) patchServer(ctx context.Context) (*agentnode.Pool, error) {
	sh := p.Shared
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sh.pool != nil {
		select {
		case <-sh.pool.Done():
			sh.pool.Close()
			p.removePatchServer(sh.name)
			sh.pool = nil
		default:
			return sh.pool, nil
		}
	}
	c := p.CodeModelBroker
	sh.name = "openreview-agent-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	pool, err := agentnode.StartPatch(agentnode.Model{BaseURL: c.APIBaseURL, Key: c.APIKey, Name: c.Model, Client: c.HTTPClient}, p.DockerSandbox.AdapterHost, func(token string, args []string) *exec.Cmd { return p.patchCommand(sh.name, token, args) })
	if err != nil {
		p.removePatchServer(sh.name)
		return nil, err
	}
	sh.pool = pool
	return pool, nil
}
func (p Pipeline) removePatchServer(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = p.dockerOutput(ctx, "rm", "--force", name)
}
func (p Pipeline) CloseSharedPatches() {
	if p.Shared == nil {
		return
	}
	p.Shared.mu.Lock()
	defer p.Shared.mu.Unlock()
	if p.Shared.pool != nil {
		p.Shared.pool.Close()
		p.removePatchServer(p.Shared.name)
		p.Shared.pool = nil
	}
}

type patchEdit struct{ Path, Before, After string }
type patchProposal struct {
	Operation string
	Edits     []patchEdit
}

var invalidPatch = errors.New("invalid bounded patch proposal")

func readSources(root *os.Root, paths []string) (map[string]string, error) {
	sources := map[string]string{}
	total := 0
	for _, path := range paths {
		if !filepath.IsLocal(path) || !sourcePath(path) {
			return nil, invalidPatch
		}
		current := ""
		for _, part := range strings.Split(path, "/") {
			current = filepath.Join(current, part)
			info, err := root.Lstat(current)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || current == path && !info.Mode().IsRegular() {
				return nil, invalidPatch
			}
		}
		f, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(f, 65537))
		f.Close()
		total += len(raw)
		if err != nil || len(raw) > 65536 || total > 96<<10 || !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) || agentPatchContainsSecret("+ "+strings.ReplaceAll(string(raw), "\n", "\n+ ")) {
			return nil, invalidPatch
		}
		sources[path] = string(raw)
	}
	return sources, nil
}

// Reject the whole proposal before editing any file. A failed write aborts
// the job and the disposable checkout is discarded by Pipeline.Execute.
func applyProposal(ctx context.Context, root *os.Root, files map[string]string, operation, raw string) error {
	changes, err := checkProposal(files, operation, raw)
	if err != nil {
		return err
	}
	for path, content := range changes {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := readSources(root, []string{path})
		if err != nil || current[path] != files[path] {
			return invalidPatch
		}
		// Replace the directory entry instead of truncating a potential hard link.
		tmp := filepath.Join(filepath.Dir(path), ".openreview-"+uuid.NewString())
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		f, err := root.OpenFile(tmp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, info.Mode().Perm()&0755)
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, content)
		closeErr := f.Close()
		if err != nil || closeErr != nil || root.Rename(tmp, path) != nil {
			return invalidPatch
		}
	}
	return nil
}
func (p Pipeline) runSharedPatch(ctx context.Context, workspace string, s Submission) error {
	if !s.Limits.Workflow.Enabled || !s.Limits.Workflow.RequireCriterionEvidence || s.Plan.SHA256 == "" || s.AttemptID == "" {
		return errors.New("shared patches require a governed attempt with criterion evidence")
	}
	select {
	case p.Shared.slots <- struct{}{}:
		defer func() { <-p.Shared.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := p.CheckSandboxReady(ctx); err != nil {
		return err
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := readSources(root, p.Shared.files)
	if err != nil {
		return err
	}
	pool, err := p.patchServer(ctx)
	if err != nil {
		return err
	}
	return propose(ctx, pool, root, files, s, p.repairFeedback)
}
func proposalInput(op string, files map[string]string, s Submission, diagnostics string) ([]byte, error) {
	if !s.Skills.Valid() {
		return nil, invalidPatch
	}
	criteria, _ := skillset.DeliveryCriteria(s.Skills.Refs(), s.Plan.AcceptanceCriteria)
	return json.Marshal(map[string]any{"operation": op, "requirements": s.Plan.Summary + s.Skills.Prompt(), "criteria": criteria, "files": files, "diagnostics": diagnostics, "plan_sha256": s.Plan.SHA256})
}
func propose(ctx context.Context, pool *agentnode.Pool, root *os.Root, files map[string]string, s Submission, diagnostics string) error {
	op := uuid.NewString()
	payload, err := proposalInput(op, files, s, diagnostics)
	if err != nil || len(payload) > 128<<10 {
		return invalidPatch
	}
	j := domain.AnalysisJob{SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}, Purpose: "patch", BaseSHA: s.Task.SourceBaseSHA, Plan: string(payload)}
	state, text := pool.Run(ctx, j, func(string, string) error { return ctx.Err() })
	if state != "completed" {
		return fmt.Errorf("bounded patch generation %s", state)
	}
	return applyProposal(ctx, root, files, op, text)
}

func checkProposal(files map[string]string, operation, raw string) (map[string]string, error) {
	return boundedEdits(files, nil, operation, raw)
}

// Resolve every anchor in the original source. Output from one change is
// never searched for another anchor. Overlapping spans fail as a unit.
func boundedEdits(files map[string]string, create []string, operation, raw string) (map[string]string, error) {
	var prop patchProposal
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 16384 || d.Decode(&prop) != nil || d.Decode(new(any)) != io.EOF || prop.Operation != operation || len(prop.Edits) == 0 || len(prop.Edits) > 32 {
		return nil, invalidPatch
	}
	fresh := map[string]bool{}
	for _, path := range create {
		if _, ok := files[path]; ok || fresh[path] || !ProposalSource(path) {
			return nil, invalidPatch
		}
		fresh[path] = true
	}
	type change struct {
		start, end  int
		replacement string
	}
	grouped := map[string][]change{}
	changes := map[string]string{}
	for _, edit := range prop.Edits {
		if edit.Before == edit.After || strings.ContainsRune(edit.After, 0) {
			return nil, invalidPatch
		}
		if fresh[edit.Path] {
			if edit.Before != "" || changes[edit.Path] != "" || strings.TrimSpace(edit.After) == "" {
				return nil, invalidPatch
			}
			changes[edit.Path] = edit.After
			continue
		}
		src, ok := files[edit.Path]
		start := strings.Index(src, edit.Before)
		if !ok || edit.Before == "" || start < 0 || strings.LastIndex(src, edit.Before) != start {
			return nil, invalidPatch
		}
		grouped[edit.Path] = append(grouped[edit.Path], change{start, start + len(edit.Before), edit.After})
	}
	for path, group := range grouped {
		sort.Slice(group, func(i, j int) bool { return group[i].start < group[j].start })
		var out strings.Builder
		at := 0
		for _, item := range group {
			if item.start < at {
				return nil, invalidPatch
			}
			out.WriteString(files[path][at:item.start])
			out.WriteString(item.replacement)
			at = item.end
		}
		out.WriteString(files[path][at:])
		if out.Len() > 65536 || out.String() == files[path] {
			return nil, invalidPatch
		}
		changes[path] = out.String()
	}
	return changes, nil
}

// ProposalFiles is shared by the worker client and the local adapter.
func ProposalFiles(paths []string) (map[string]string, error) {
	root, e := os.OpenRoot(".")
	if e != nil {
		return nil, e
	}
	defer root.Close()
	return readSources(root, paths)
}
func ValidProposal(files map[string]string, operation, text string) bool {
	_, err := checkProposal(files, operation, text)
	return err == nil
}
func ProposalSource(path string) bool {
	return sourcePath(path) && filepath.IsLocal(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "*?[]:\\")
}

// ProposalChanges resolves only edits to the exact pre-authorized source set.
// A worker can build a patch from the result. No pool process gets an fs handle.
func ProposalChanges(files map[string]string, operation, text string) (map[string]string, error) {
	return ProposalBatch(files, nil, operation, text)
}

// ProposalBatch accepts additions only when explicitly named by the worker and the pool.
func ProposalBatch(files map[string]string, create []string, operation, text string) (map[string]string, error) {
	if len(files)+len(create) > 32 {
		return nil, invalidPatch
	}
	if _, e := uuid.Parse(operation); e != nil {
		return nil, invalidPatch
	}
	for path := range files {
		if !ProposalSource(path) {
			return nil, invalidPatch
		}
	}
	changes, e := boundedEdits(files, create, operation, text)
	if e != nil {
		return nil, e
	}
	for _, s := range changes {
		if len(s) > 65536 || agentPatchContainsSecret("+ "+strings.ReplaceAll(s, "\n", "\n+ ")) {
			return nil, invalidPatch
		}
	}
	return changes, nil
}
