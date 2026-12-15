package orcaexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const candidateFile = ".openreview-candidate.patch"

// collect accepts only a locally observed worktree at an operator-selected
// repository root. Remote paths are never treated as local mount paths.
func (c *Client) collect(ctx context.Context, dir string, t Ticket, target route, r Receipt, root, repo string) string {
	if c.selectedEnvironment() != "local" || target.On != "" || target.OrcaRepo != repo {
		return "collection_mapping_required"
	}
	claim, err := loadClaim(dir, t)
	if err != nil || !sameRouteIdentity(claim.Route, target) || !r.valid(t, claim) {
		return "recovery_required"
	}
	_, path, ok := strings.Cut(r.Workspace, "::")
	if !ok || !filepath.IsAbs(path) || filepath.Clean(path) != path || path != filepath.Join(root, worktreeName(t)) {
		return "collection_mapping_required"
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root || filepath.Clean(root) != root {
		return "collection_mapping_required"
	}
	if err := requireActiveTicket(dir, t, time.Now()); err != nil {
		return "collection_inactive"
	}
	o, err := c.observe(ctx, r.Dispatch)
	if err != nil || o.Dispatch.TaskID != r.Task || o.Dispatch.RunID != r.Run || o.Worker.WorktreeID != r.Workspace || o.Dispatch.HostScope.Kind != "local" {
		return "collection_observation_unknown"
	}
	if o.Dispatch.Status != "completed" || o.Projection.Outcome != "succeeded" || o.Worker.State != "succeeded" {
		return "collection_waiting"
	}
	if len(o.Observation.AgentWait) > 0 && string(o.Observation.AgentWait) != "null" {
		return "collection_waiting"
	}
	data, err := readCandidate(root, worktreeName(t))
	if errors.Is(err, os.ErrNotExist) {
		return "candidate_missing"
	}
	if err != nil {
		return "candidate_invalid"
	}
	if err := c.importData(ctx, dir, t, data, true); err != nil {
		return "collection_recovery_required"
	}
	return "candidate_imported"
}
