package orcafleet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// Serve runs outside the editor. Only this trusted process can request a
// worker. The isolated Orca host sees a spec and writes to its own worktree.
func (c *Client) Serve(ctx context.Context, q *Queue, mount string) error {
	canonical, err := filepath.EvalSymlinks(mount)
	if c.Vault == nil && (err != nil || canonical != mount || !filepath.IsAbs(mount) || mount == "/" || mount == q.root || strings.HasPrefix(q.root, mount+"/") || strings.HasPrefix(mount, q.root+"/")) {
		return fmt.Errorf("canonical candidate mount required")
	}
	lock, err := os.Open(q.root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return fmt.Errorf("Orca exchange already supervised")
	}
	defer os.Remove(filepath.Join(q.root, "bridge.json"))
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	if err := c.Register(ctx, q); err != nil {
		return err
	}
	if err := c.heartbeat(ctx, q); err != nil {
		return err
	}
	next := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(next) {
			if err := c.Preflight(ctx, q.route); err != nil {
				return err
			}
			if err := c.heartbeat(ctx, q); err != nil {
				return err
			}
			next = time.Now().Add(10 * time.Second)
		}
		entries, err := os.ReadDir(q.root)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return nil
			}
			if !entry.IsDir() {
				continue
			}
			if _, err := uuid.Parse(entry.Name()); err != nil {
				continue
			}
			dir := filepath.Join(q.root, entry.Name())
			if exists(dir, "settled.json") || exists(dir, resultFile) || !exists(dir, TicketFile) {
				continue
			}
			if err := c.advance(ctx, q, mount, dir); err != nil && ctx.Err() == nil {
				if q.enabled() {
					log.Printf("Orca attempt %s requires reconciliation: %v", entry.Name(), err)
				}
				if pauseErr := q.Pause(); pauseErr != nil {
					return pauseErr
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func exists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return !errors.Is(err, os.ErrNotExist)
}

func (c *Client) advance(ctx context.Context, q *Queue, mount, dir string) error {
	t, err := loadTicket(dir)
	if err != nil || t.RouteSHA != q.route.hash() || t.Repository != q.route.Repository || t.Agent != q.route.Agent {
		return fmt.Errorf("ticket route mismatch")
	}
	live := requireActiveTicket(dir, t, time.Now()) == nil
	if !exists(dir, receiptFile) {
		if exists(dir, claimFile) {
			var marker string
			if readJSON(filepath.Join(dir, claimFile), 128, &marker) == nil && marker == "withdrawn" {
				return nil
			}
			return fmt.Errorf("unconfirmed launch, inspect Run and recover the original Dispatch")
		}
		if !live {
			return publish(dir, "settled.json", "expired_before_launch")
		}
		if !q.enabled() || exists(q.root, "drain") {
			return nil
		}
		if !q.assigned(t) {
			return errors.New("missing or superseded fleet assignment")
		}
		if err := q.Ready(); err != nil {
			return err
		}
		if _, err := c.start(ctx, dir, t, q); err != nil {
			var marker string
			if readJSON(filepath.Join(dir, claimFile), 128, &marker) == nil && marker == "withdrawn" {
				return nil
			}
			return err
		}
		return nil
	}
	s, err := c.status(ctx, dir, t)
	if err != nil {
		return fmt.Errorf("cannot confirm Orca worker identity or outcome")
	}
	if !live {
		if s.DispatchState != "completed" && s.DispatchState != "cancelled" && s.DispatchState != "failed" {
			// Never repeat an ambiguous worker-stop after a lost CLI response.
			if err := publish(dir, "stop-request.json", s.Dispatch); err != nil {
				return fmt.Errorf("check previous worker stop")
			}
			var result struct{}
			if err := c.call(ctx, "", []string{"orchestration", "worker-stop", "--environment", q.route.Environment, "--dispatch", s.Dispatch, "--json"}, &result); err != nil {
				return fmt.Errorf("stop not confirmed")
			}
		}
		return publish(dir, "settled.json", "revoked")
	}
	if !q.enabled() {
		return nil
	}
	// A reference links the native worktree to the Issue or original Draft.
	// It is added only after the immutable placement has been observed.
	if !exists(dir, "issue-linked.json") {
		var result struct{}
		if err := c.call(ctx, "", []string{"reference", "add", q.route.reference(t), "--worktree", "id:" + s.Workspace, "--environment", q.route.Environment, "--json"}, &result); err != nil {
			return fmt.Errorf("Orca Issue reference unavailable")
		}
		if err := publish(dir, "issue-linked.json", s.Dispatch); err != nil {
			return err
		}
	}
	if s.Outcome == "failed" || s.DispatchState == "failed" || s.DispatchState == "cancelled" || s.State == "failed" || s.State == "stopped" {
		if err := publish(dir, "worker-failed.json", s.Dispatch); err != nil {
			return err
		}
		return fmt.Errorf("Orca worker did not succeed")
	}
	if s.State == "lost" || s.Outcome == "lost" {
		return fmt.Errorf("Orca worker unavailable")
	}
	waitingForSync, expected, err := c.collaborate(ctx, q, mount, dir, t, s)
	if err != nil {
		return err
	}
	if waiting, e := c.coordinate(ctx, q, dir, t, s); waiting || e != nil {
		return e
	}
	if waitingForSync || s.DispatchState != "completed" || s.State != "succeeded" || s.Outcome != "succeeded" || s.HumanWait != nil && *s.HumanWait {
		return nil
	}
	if c.Vault != nil {
		data, e := c.Vault.final(dir, t, s.Dispatch)
		if e != nil || data == nil {
			return e
		}
		return c.importData(ctx, dir, t, data, false)
	}
	data, err := readCandidate(mount, worktreeName(t))
	if err != nil {
		return fmt.Errorf("missing or unsafe Orca candidate")
	}
	if !q.enabled() {
		return nil
	}
	if err = verifyCollaboration(ctx, mount, t, data, expected); err != nil {
		return err
	}
	return c.importData(ctx, dir, t, data, true)
}
