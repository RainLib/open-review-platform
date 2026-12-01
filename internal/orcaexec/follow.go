package orcaexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	linked := map[string]string{}
	last := map[string]FollowEvent{}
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
			type result struct {
				event             FollowEvent
				linked, automatic bool
			}
			results := make([]result, len(batch))
			var group sync.WaitGroup
			for i, next := range batch {
				attached := linked[next.ticket.AttemptID]
				group.Go(func() {
					e, ok, automatic := c.followTicket(ctx, next.dir, next.ticket, routes, opts.From, opts.CollectRoot, opts.CollectRepo, attached)
					results[i] = result{e, ok, automatic}
				})
			}
			group.Wait()
			for _, result := range results {
				event := result.event
				if result.linked && event.Receipt != nil {
					linked[event.AttemptID] = event.Receipt.Dispatch
				}
				if !result.automatic && event.State == "dispatched" || result.automatic && event.State == "candidate_imported" {
					seen[event.AttemptID] = true
				}
				if prev, ok := last[event.AttemptID]; !ok || !reflect.DeepEqual(prev, event) {
					if err := emit(event); err != nil {
						return err
					}
					last[event.AttemptID] = event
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

func (c *Client) followTicket(ctx context.Context, dir string, t Ticket, routes []route, from, legacyRoot, legacyRepo, attached string) (FollowEvent, bool, bool) {
	event := FollowEvent{AttemptID: t.AttemptID, Item: t.WorkPlan.ItemKey, State: "recovery_required"}
	target, err := findRoute(t, routes)
	if err != nil || target.On != "" {
		event.State = "route_unavailable"
		return event, false, false
	}
	root := target.CandidateRoot
	if legacyRoot != "" && target.OrcaRepo == legacyRepo {
		if root != "" && root != legacyRoot {
			event.State = "collection_mapping_required"
			return event, false, true
		}
		root = legacyRoot
	}
	automatic := root != ""
	if automatic && c.selectedEnvironment() != "local" {
		event.State = "collection_mapping_required"
		return event, false, true
	}
	receipt, err := loadReceipt(dir, t)
	if errors.Is(err, os.ErrNotExist) {
		receipt, err = c.start(ctx, dir, t, target, from, automatic)
	}
	if err != nil {
		if errors.Is(err, errDependencyPreflight) {
			event.State = "dependency_preflight_failed"
		}
		return event, false, automatic
	}
	event.Receipt = &receipt
	bound, err := loadClaim(dir, t)
	if err != nil || !sameRouteIdentity(bound.Route, target) {
		event.State = "reference_pending"
		return event, false, automatic
	}
	if attached != receipt.Dispatch {
		var result struct{}
		refs := []string{"reference", "add", t.WorkPlan.IssueURL}
		if t.ParentIssue != nil && t.ParentIssue.URL != t.WorkPlan.IssueURL {
			refs = append(refs, t.ParentIssue.URL)
		}
		if err := c.call(ctx, "", append(refs, "--worktree", "id:"+receipt.Workspace,
			"--environment", c.selectedEnvironment(), "--json"), &result); err != nil {
			event.State = "reference_pending"
			return event, false, automatic
		}
	}
	event.State = "dispatched"
	if automatic {
		event.State = c.collect(ctx, dir, t, target, receipt, root, target.OrcaRepo)
	}
	return event, true, automatic
}
