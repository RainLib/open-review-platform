package orcaexec

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const preparedWorkspaceFile = "prepared-workspace.json"

var errDependencyPreflight = errors.New("Orca workspace dependency preflight failed")

type preparedWorkspace struct {
	TicketSHA string `json:"ticket_sha256"`
	Workspace string `json:"workspace"`
	HeadSHA   string `json:"head_sha"`
}

func (p preparedWorkspace) valid(t Ticket, target route) bool {
	repo, path, ok := strings.Cut(p.Workspace, "::")
	return p.TicketSHA == t.hash() && p.HeadSHA == t.BaseSHA && ok && repo == target.OrcaRepo &&
		filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\r\n") && workspaceName(path) == worktreeName(t)
}

// The native worker-start cannot place a nested path or run a caller-owned
// setup command. Create the exact native worktree first, verify its mounted
// siblings on the same runtime, then launch into the existing worktree.
func (c *Client) prepareWorkspace(ctx context.Context, dir string, t Ticket, target route) (string, error) {
	var result struct{ Worktree struct{ ID, Head string } }
	args := []string{"worktree", "create", "--environment", c.selectedEnvironment(), "--repo", "id:" + target.OrcaRepo,
		"--name", worktreeName(t), "--base-branch", t.BaseSHA, "--no-parent", "--setup", "skip", "--json"}
	if err := c.call(ctx, "", args, &result); err != nil {
		return "", fmt.Errorf("%w: create native worktree: %v", errDependencyPreflight, err)
	}
	p := preparedWorkspace{TicketSHA: t.hash(), Workspace: result.Worktree.ID, HeadSHA: result.Worktree.Head}
	if !p.valid(t, target) {
		return "", fmt.Errorf("%w: checkout is not at the frozen base", errDependencyPreflight)
	}
	// Directory names and full SHA values were validated when loading the
	// ticket. Neither the Issue nor the submitted plan controls this command.
	var command strings.Builder
	command.WriteString("sleep 1; exec /usr/local/bin/orca-check-workspace-dependencies")
	for _, dep := range t.WorkspaceDependencies {
		fmt.Fprintf(&command, " %s %s", dep.Directory, dep.CommitSHA)
	}
	var terminal struct {
		Terminal struct{ Handle, WorktreeID string }
	}
	args = []string{"terminal", "create", "--environment", c.selectedEnvironment(), "--worktree", "id:" + p.Workspace,
		"--title", "Open Review dependency check", "--command", command.String(), "--json"}
	if err := c.call(ctx, "", args, &terminal); err != nil || !opaqueID.MatchString(terminal.Terminal.Handle) || terminal.Terminal.WorktreeID != p.Workspace {
		return "", fmt.Errorf("%w: unable to check the native sibling layout", errDependencyPreflight)
	}
	var resultWait struct {
		Wait struct {
			Handle, Status string
			Satisfied      bool
			ExitCode       *int
		}
	}
	args = []string{"terminal", "wait", "--environment", c.selectedEnvironment(), "--terminal", terminal.Terminal.Handle,
		"--for", "exit", "--timeout-ms", "10000", "--json"}
	if err := c.call(ctx, "", args, &resultWait); err != nil || resultWait.Wait.Handle != terminal.Terminal.Handle ||
		!resultWait.Wait.Satisfied || resultWait.Wait.Status != "exited" || resultWait.Wait.ExitCode == nil || *resultWait.Wait.ExitCode != 0 {
		return "", fmt.Errorf("%w: a pinned read-only sibling is missing or mismatched", errDependencyPreflight)
	}
	if err := publish(dir, preparedWorkspaceFile, p); err != nil {
		return "", err
	}
	return p.Workspace, nil
}
