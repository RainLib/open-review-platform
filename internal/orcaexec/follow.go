package orcaexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Follow only relays active, approved execution tickets for one operator-bound
// Work Plan and native Run. It never opens Issues, owns dependencies, consumes
// Orca mail, or attempts to recover an ambiguous launch by starting again.
type FollowOptions struct {
	Root, Routes, Run, From  string
	CollectRoot, CollectRepo string
	Plan                     uuid.UUID
	Once                     bool
}

type FollowEvent struct {
	AttemptID string   `json:"attempt_id"`
	Item      string   `json:"item_key"`
	State     string   `json:"state"`
	Receipt   *Receipt `json:"receipt,omitempty"`
}

func (c *Client) Follow(ctx context.Context, opts FollowOptions, emit func(FollowEvent) error) error {
	if !filepath.IsAbs(opts.Root) || opts.Plan == uuid.Nil || !domain.ValidOrcaRunID(opts.Run) || !opaqueID.MatchString(opts.From) || emit == nil {
		return fmt.Errorf("an absolute private exchange, approved plan, Run and coordinator handle are required")
	}
	if (opts.CollectRoot == "") != (opts.CollectRepo == "") || opts.CollectRoot != "" && (!filepath.IsAbs(opts.CollectRoot) || !opaqueID.MatchString(opts.CollectRepo) || c.selectedEnvironment() != "local") {
		return fmt.Errorf("automatic collection requires an absolute local repository root and exact Orca repository ID")
	}
	if err := privateDirectory(opts.Root); err != nil {
		return err
	}
	routes, err := readRoutes(opts.Routes)
	if err != nil {
		return err
	}
	configured := false
	for _, r := range routes {
		if r.Run == opts.Run && r.On == "" {
			configured = true
		}
	}
	if !configured {
		return fmt.Errorf("no repository routes on the selected Run's Orca server")
	}
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		children, err := os.ReadDir(opts.Root)
		if err != nil {
			return err
		}
		type entry struct {
			dir    string
			ticket Ticket
		}
		var batch []entry
		flush := func() error {
			results := make([]FollowEvent, len(batch))
			var group sync.WaitGroup
			for i, next := range batch {
				group.Go(func() {
					results[i] = c.followTicket(ctx, next.dir, next.ticket, routes, opts.From, opts.CollectRoot, opts.CollectRepo)
				})
			}
			group.Wait()
			for _, event := range results {
				if err := emit(event); err != nil {
					return err
				}
			}
			batch = batch[:0]
			return nil
		}
		for _, child := range children {
			if !child.IsDir() || seen[child.Name()] {
				continue
			}
			if _, err := uuid.Parse(child.Name()); err != nil {
				continue
			}
			dir := filepath.Join(opts.Root, child.Name())
			t, err := loadTicket(dir)
			if err != nil || t.WorkPlan == nil || t.WorkPlan.PlanID != opts.Plan || t.WorkPlan.RunID != opts.Run {
				continue
			}
			if err := requireActiveTicket(dir, t, time.Now()); err != nil {
				// Do not touch a canceled, completed or expired adapter ticket.
				continue
			}
			if opts.CollectRoot == "" {
				seen[child.Name()] = true
			}
			batch = append(batch, entry{dir: dir, ticket: t})
			if len(batch) == 4 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if err := flush(); err != nil || opts.Once {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) followTicket(ctx context.Context, dir string, t Ticket, routes []route, from, collectRoot, collectRepo string) FollowEvent {
	event := FollowEvent{AttemptID: t.AttemptID, Item: t.WorkPlan.ItemKey, State: "recovery_required"}
	target, err := findRoute(t, routes)
	if err != nil || target.On != "" {
		event.State = "route_unavailable"
		return event
	}
	receipt, err := loadReceipt(dir, t)
	if errors.Is(err, os.ErrNotExist) {
		receipt, err = c.start(ctx, dir, t, target, from, collectRoot != "" && target.OrcaRepo == collectRepo)
	}
	if err != nil {
		if errors.Is(err, errDependencyPreflight) {
			event.State = "dependency_preflight_failed"
		}
		return event
	}
	event.Receipt = &receipt
	// An old manually recovered receipt may point to another host. Never
	// attach a link on a different server from the one that issued it.
	boundRoute, err := loadClaim(dir, t)
	if err != nil || boundRoute.Route.On != "" || boundRoute.Route.OrcaRepo != target.OrcaRepo {
		event.State = "reference_pending"
		return event
	}
	event.State = "dispatched"
	var result struct{}
	refs := []string{"reference", "add", t.WorkPlan.IssueURL}
	if t.ParentIssue != nil && t.ParentIssue.URL != t.WorkPlan.IssueURL {
		refs = append(refs, t.ParentIssue.URL)
	}
	if err := c.call(ctx, "", append(refs, "--worktree", "id:"+receipt.Workspace,
		"--environment", c.selectedEnvironment(), "--json"), &result); err != nil {
		event.State = "reference_pending"
	}
	if collectRoot != "" && event.State == "dispatched" {
		event.State = c.collect(ctx, dir, t, target, receipt, collectRoot, collectRepo)
	}
	return event
}
