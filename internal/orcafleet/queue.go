// Package orcafleet exchanges approved, attempt-scoped patch requests with
// operators on an Orca host. It does not own provider credentials, Git
// publication, approval, or acceptance.
package orcafleet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

const (
	TicketFile     = "ticket.json"
	receiptFile    = "dispatch.json"
	claimFile      = "dispatch-claim.json"
	resultFile     = "patch.json"
	liveFile       = "active.json"
	MaxPatchBytes  = 2 << 20
	maxTicketBytes = 512 << 10
	maxResultBytes = 3 << 20
)

type Repository struct {
	Provider domain.Provider `json:"provider"`
	APIBase  string          `json:"api_base_url"`
	Name     string          `json:"repository"`
}

func (r Repository) valid() bool {
	if !r.Provider.Valid() || len(r.Name) > 512 || len(r.APIBase) > 512 {
		return false
	}
	u, err := url.Parse(r.APIBase)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(r.APIBase, "/") {
		return false
	}
	// Development GitLab instances can use loopback HTTP. Neither the
	// connector nor the handoff performs an HTTP request using this value.
	if u.Scheme != "https" && (r.Provider != domain.ProviderGitLab || u.Scheme != "http" ||
		(u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1")) {
		return false
	}
	parts := strings.Split(r.Name, "/")
	if len(parts) < 2 || r.Provider == domain.ProviderGitHub && len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || !segment.MatchString(part) {
			return false
		}
	}
	return true
}

var segment = regexp.MustCompile("^[A-Za-z0-9_.-]+$")
var sha = regexp.MustCompile("^[a-f0-9]{40}([a-f0-9]{24})?$")

// Ticket contains no provider or callback credentials. It is created by the
// sandbox adapter only after its ordinary signed Start gate.
type Ticket struct {
	Snapshot      *worktreesync.Snapshot        `json:"worktree_snapshot,omitempty"`
	SyncStart     string                        `json:"sync_start,omitempty"`
	PreferredNode string                        `json:"preferred_node,omitempty"`
	RequiredNode  string                        `json:"required_node,omitempty"`
	Skills        skillset.Bundle               `json:"skills,omitempty"`
	Diagnostics   string                        `json:"repair_diagnostics,omitempty"`
	Run           string                        `json:"required_run,omitempty"`
	ContextPaths  []string                      `json:"context_paths,omitempty"`
	Prerequisites []domain.WorkPlanPrerequisite `json:"prerequisites,omitempty"`
	Repository
	RouteSHA  string    `json:"route_sha256"`
	Criteria  []string  `json:"acceptance_criteria"`
	AttemptID string    `json:"attempt_id"`
	Origin    string    `json:"origin"`
	Number    int       `json:"number"`
	Revision  string    `json:"revision"`
	BaseRef   string    `json:"base_ref"`
	BaseSHA   string    `json:"base_sha"`
	PlanSHA   string    `json:"plan_sha256"`
	Plan      string    `json:"approved_plan"`
	Agent     string    `json:"agent"`
	Deadline  time.Time `json:"deadline"`
}

func (t Ticket) StartSHA() string {
	if t.Snapshot != nil {
		return t.SyncStart
	}
	return t.BaseSHA
}
func (t Ticket) valid() bool {
	if t.Snapshot == nil && t.SyncStart != "" || t.Snapshot != nil && (t.Origin != "issue" || !t.Snapshot.Valid() || t.Snapshot.Base != t.BaseSHA || len(t.SyncStart) != 40 || !sha.MatchString(t.SyncStart) || !strings.Contains(t.Plan, t.Snapshot.Marker())) {
		return false
	}
	if !t.Skills.Valid() || t.PreferredNode != "" && !nodeID.MatchString(t.PreferredNode) {
		return false
	}
	id, err := uuid.Parse(t.AttemptID)
	return err == nil && id != uuid.Nil && id.String() == t.AttemptID && t.Repository.valid() &&
		(t.Origin == "issue" && t.Diagnostics == "" || t.Origin == "pull_request" && t.BaseSHA == t.Revision && strings.HasPrefix(t.BaseRef, "agent/") && len(t.Diagnostics) <= 12000) && t.Number > 0 && (t.Run == "" || domain.ValidOrcaRunID(t.Run)) && domain.ValidWorkPlanPrerequisites(t.Prerequisites) &&
		len(t.Revision) > 0 && len(t.Revision) <= 200 && len(t.BaseRef) > 0 && len(t.BaseRef) <= 500 &&
		!strings.ContainsAny(t.Revision+t.BaseRef, "\x00\r\n") && sha.MatchString(t.BaseSHA) &&
		strings.TrimSpace(t.Plan) != "" && len(t.Plan) <= 96<<10 && digest([]byte(t.Plan)) == t.PlanSHA &&
		(t.Agent == "claude" || t.Agent == "codex") && !t.Deadline.IsZero() && len(t.RouteSHA) == 64 && len(t.Criteria) > 0
}

func (t Ticket) hash() string {
	raw, _ := json.Marshal(t)
	return digest(raw)
}
func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

type Queue struct {
	fleet  *Fleet
	node   *Node
	parent string
	root   string
	route  Route
}

func (q *Queue) AwaitPatch(ctx context.Context, t Ticket, bind func(Receipt) error) ([]byte, error) {
	if q.fleet != nil {
		return q.schedule(ctx, t, bind)
	}
	t.RouteSHA = q.route.hash()
	if t.RequiredNode != "" && (q.node == nil || q.node.Name != t.RequiredNode) {
		return nil, fmt.Errorf("required node mismatch")
	}
	if t.Run != "" && t.Run != q.route.Run {
		return nil, fmt.Errorf("approved Run mismatch")
	}
	if t.Snapshot != nil && !q.syncReady() {
		return nil, fmt.Errorf("selected Orca node has no active worktree sync bridge")
	}
	if (q.node == nil && q.Ready() != nil) || !q.assigned(t) || q.route.Repository != t.Repository || q.route.Agent != t.Agent || !t.valid() || !time.Now().Before(t.Deadline) {
		return nil, fmt.Errorf("invalid or expired approved Orca handoff")
	}
	ctx, cancel := context.WithDeadline(ctx, t.Deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(q.root, t.AttemptID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		// An approved adapter job has a one-use Start gate. Do not recreate a
		// previous exchange even if its provider outcome is unknown.
		return nil, fmt.Errorf("reserve Orca handoff attempt: %w", err)
	}
	defer os.Remove(filepath.Join(dir, liveFile))
	if err := renewActiveTicket(dir, t, time.Now()); err != nil {
		return nil, err
	}
	renewAt := time.Now().Add(ticketRenewEvery)
	if err := publishTicket(dir, t); err != nil {
		return nil, fmt.Errorf("write approved Orca ticket: %w", err)
	}
	var boundReceipt Receipt
	var nextPoll time.Time
	bound := false
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !time.Now().Before(renewAt) {
			if err := requireActiveTicket(dir, t, time.Now()); err != nil {
				return nil, err
			}
			if err := renewActiveTicket(dir, t, time.Now()); err != nil {
				return nil, err
			}
			renewAt = time.Now().Add(ticketRenewEvery)
		}

		if q.node != nil && !bound && (q.Ready() != nil || exists(q.root, "drain")) && !exists(dir, claimFile) {
			// This marker competes atomically with worker-start's immutable claim.
			if publish(dir, claimFile, "withdrawn") == nil {
				if err := publish(dir, "settled.json", "withdrawn"); err != nil {
					return nil, err
				}
				return nil, errUnclaimed
			}
		}
		if !bound && exists(dir, receiptFile) {
			r, err := loadReceipt(dir, t)
			if err != nil {
				return nil, err
			}
			if q.node != nil {
				r.Node = q.node.Name
			}
			if err = bind(r); err != nil {
				return nil, err
			}
			boundReceipt = r
			bound = true
		}
		if bound && q.enabled() && time.Now().After(nextPoll) && exists(dir, currentQuestion) {
			if err := pollQuestion(ctx, dir, t, boundReceipt); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			nextPoll = time.Now().Add(2 * time.Second)
		}
		if exists(dir, "worker-failed.json") {
			return nil, fmt.Errorf("Orca worker did not succeed")
		}
		var result patchResult
		err := readJSON(filepath.Join(dir, resultFile), maxResultBytes, &result)
		if err == nil {
			receipt, err := loadReceipt(dir, t)
			if err != nil || requireActiveTicket(dir, t, time.Now()) != nil || result.TicketSHA != t.hash() || result.Dispatch != receipt.Dispatch ||
				len(result.Patch) == 0 || len(result.Patch) > MaxPatchBytes || result.PatchSHA != digest(result.Patch) {
				return nil, fmt.Errorf("Orca patch does not match this approved attempt")
			}
			if !bound {
				continue
			}
			return result.Patch, ctx.Err()
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Orca patch receipt: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

const ticketRenewEvery = 2 * time.Second
const ticketActiveFor = 8 * time.Second

type activeTicket struct {
	TicketSHA string    `json:"ticket_sha256"`
	Until     time.Time `json:"until"`
}

func renewActiveTicket(dir string, t Ticket, now time.Time) error {
	until := now.Add(ticketActiveFor)
	if t.Deadline.Before(until) {
		until = t.Deadline
	}
	f, err := os.CreateTemp(dir, ".active-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(activeTicket{TicketSHA: t.hash(), Until: until})
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, liveFile))
}

func requireActiveTicket(dir string, t Ticket, now time.Time) error {

	var a activeTicket
	if err := readJSON(filepath.Join(dir, liveFile), 2048, &a); err != nil || a.TicketSHA != t.hash() ||
		!now.Before(a.Until) || a.Until.After(t.Deadline) || a.Until.After(now.Add(ticketActiveFor)) {
		return fmt.Errorf("approved Orca handoff is not live")
	}
	return nil
}

type patchResult struct {
	TicketSHA string `json:"ticket_sha256"`
	Dispatch  string `json:"dispatch_id"`
	PatchSHA  string `json:"patch_sha256"`
	Patch     []byte `json:"patch"`
}

func loadTicket(dir string) (Ticket, error) {
	var t Ticket
	if err := privateDirectory(dir); err != nil {
		return t, err
	}
	if err := readJSON(filepath.Join(dir, TicketFile), worktreesync.SubmissionBody, &t); err != nil {
		return t, err
	}
	if err := hydrateTicket(dir, &t); err != nil {
		return Ticket{}, err
	}
	if !t.valid() || filepath.Base(dir) != t.AttemptID {
		return Ticket{}, fmt.Errorf("invalid approved Orca ticket")
	}
	return t, nil
}

func privateDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("Orca handoff directory must be a private, non-symlink directory")
	}
	return nil
}

func readFile(name string, limit int64) ([]byte, error) {
	entry, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !entry.Mode().IsRegular() || entry.Size() > limit {
		return nil, fmt.Errorf("expected bounded regular file")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(entry, opened) {
		return nil, fmt.Errorf("file changed before it was opened")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeded byte limit")
	}
	return data, nil
}

func readJSON(name string, limit int64, dst any) error {
	data, err := readFile(name, limit)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}

// publish never overwrites existing evidence. Link publishes a complete,
// fsynced file atomically and fails if a competing operator already wrote it.
func publish(dir, name string, data any) error {
	f, err := os.CreateTemp(dir, ".openreview-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if closeErr := f.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	if err := os.Link(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
