package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/google/uuid"
)

var errWorktree = errors.New("requires the clean, matching Orca worktree and an active proposal")

func workerGit(ctx context.Context, dir string, in []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_LITERAL_PATHSPECS=1", "GIT_TERMINAL_PROMPT=0"}
	cmd.Stdin = bytes.NewReader(in)
	return cmd.Output()
}
func workerReady(ctx context.Context, dir, attempt, base string, files map[string]string, create ...string) error {
	id, err := uuid.Parse(attempt)
	if err != nil || id == uuid.Nil || filepath.Base(dir) != "openreview-"+id.String() {
		return errWorktree
	}
	head, err := workerGit(ctx, dir, nil, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != base {
		return errWorktree
	}
	// A diff against HEAD alone misses untracked files and staged changes
	// cancelled out by later edits. Check both the index and the checkout.
	prefix, err := workerGit(ctx, dir, nil, "rev-parse", "--show-prefix")
	if err != nil || len(bytes.TrimSpace(prefix)) != 0 {
		return errWorktree
	}
	status, err := workerGit(ctx, dir, nil, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil || len(status) != 0 {
		return errWorktree
	}
	for _, path := range create {
		if !agentadapter.ProposalSource(path) {
			return errWorktree
		}
		if _, e := os.Lstat(filepath.Join(dir, path)); !os.IsNotExist(e) {
			return errWorktree
		}
		for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
			v, e := os.Lstat(filepath.Join(dir, parent))
			if e != nil && !os.IsNotExist(e) || e == nil && !v.IsDir() {
				return errWorktree
			}
		}
		if data, err := workerGit(ctx, dir, nil, "ls-files", "-z", "--", path); err != nil || len(data) > 0 {
			return errWorktree
		}
	}
	for path, content := range files {
		if !agentadapter.ProposalSource(path) {
			return errWorktree
		}
		original, e := workerGit(ctx, dir, nil, "show", base+":"+path)
		if e != nil || string(original) != content {
			return errWorktree
		}
	}
	return nil
}

// Build the diff in a disposable, config-free repository. git apply changes
// the worker checkout atomically on context match, never commits or publishes.
func implement(dir, attempt, base, op string, files map[string]string, text string, create ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	changes, e := agentadapter.ProposalBatch(files, create, op, text)
	if e != nil {
		return e
	}
	if e = workerReady(ctx, dir, attempt, base, files, create...); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp("", "orca-patch-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	if _, e = workerGit(ctx, tmp, nil, "init", "-q", "--template="); e != nil {
		return e
	}
	for path := range changes {
		f := filepath.Join(tmp, path)
		if e = os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			return e
		}
		if _, exists := files[path]; !exists {
			continue
		}
		if e = os.WriteFile(f, []byte(files[path]), 0600); e != nil {
			return e
		}
	}
	if _, e = workerGit(ctx, tmp, nil, "add", "-f", "--", "."); e != nil {
		return e
	}
	for path, v := range changes {
		if e = os.WriteFile(filepath.Join(tmp, path), []byte(v), 0600); e != nil {
			return e
		}
	}
	for _, path := range create {
		if _, ok := changes[path]; ok {
			if _, e = workerGit(ctx, tmp, nil, "add", "-N", "-f", "--", path); e != nil {
				return e
			}
		}
	}
	patch, e := workerGit(ctx, tmp, nil, "diff", "--no-ext-diff", "--no-textconv", "--")
	if e != nil || len(patch) == 0 || len(patch) > 256<<10 {
		return errWorktree
	}
	if e = workerReady(ctx, dir, attempt, base, files, create...); e != nil {
		return e
	}
	_, e = workerGit(ctx, dir, patch, "apply", "--whitespace=error", "-")
	return e
}
