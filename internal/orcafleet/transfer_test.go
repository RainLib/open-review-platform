package orcafleet

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNodeUploadRecoveryAndFinal(t *testing.T) {
	q, a, src, r, _ := fixture(t)
	v, e := NewVault(strings.Repeat("ae", 32))
	if e != nil {
		t.Fatal(e)
	}
	token := strings.Repeat("q", 36)
	makeCollector := func(q *Queue, ticket Ticket, dir string, r Receipt) Collector {
		r.TicketSHA = ticket.hash()
		if publish(dir, claimFile, claim{TicketSHA: r.TicketSHA, Route: q.route}) != nil || publish(dir, receiptFile, r) != nil {
			t.Fatal("receipt")
		}
		h, e := v.Receiver(q, token)
		if e != nil {
			t.Fatal(e)
		}
		srv := httptest.NewTLSServer(h)
		t.Cleanup(srv.Close)
		root, e := filepath.EvalSymlinks(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		c := Collector{Endpoint: srv.URL, Root: root, Client: srv.Client(), Token: token}
		if os.Mkdir(filepath.Join(c.Root, worktreeName(ticket)), 0700) != nil {
			t.Fatal("tree")
		}
		return c
	}
	c := makeCollector(q, a, src, r)
	raw := []byte("diff --git a/a b/a\n+first checkpoint\n")
	if os.WriteFile(filepath.Join(c.Root, worktreeName(a), candidateFile), raw, 0600) != nil {
		t.Fatal("patch")
	}
	for range 2 {
		if e = c.Collect(t.Context()); e != nil {
			t.Fatal(e)
		}
	}
	h, e := head(src)
	if e != nil || h.Generation != 1 || h.SHA != digest(raw) || h.Final {
		t.Fatal(h, e)
	}
	if _, e = v.save(q, transfer{Attempt: a.AttemptID, Ticket: a.hash(), Generation: 1, Patch: append(raw, 'x')}); e == nil {
		t.Fatal("overwritten generation")
	}
	if e = os.WriteFile(filepath.Join(c.Root, worktreeName(a), ".openreview-progress.json"), []byte(`{"decisions":["bounded change"],"checks":["unit tests"],"next":"verify"}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e = c.Collect(t.Context()); e != nil {
		t.Fatal(e)
	}
	h, e = head(src)
	if e != nil || h.Generation != 2 {
		t.Fatal(e, h)
	}
	other := &Queue{root: t.TempDir(), route: q.route}
	other.route.Run = "run_other"
	other.route.Environment = "other"
	b := a
	b.AttemptID = uuid.NewString()
	b.RouteSHA = other.route.hash()
	dst := other.AttemptDir(b.AttemptID)
	if os.Mkdir(dst, 0700) != nil || publish(dst, TicketFile, b) != nil || renewActiveTicket(dst, b, time.Now()) != nil {
		t.Fatal("destination")
	}
	r.Workspace = other.route.workspace(b)
	r.Run = other.route.Run
	r.Dispatch = "ctx_other"
	c2 := makeCollector(other, b, dst, r)
	if v.Restore(q, other, a.AttemptID, b.AttemptID, h.SHA) == nil {
		t.Fatal("live takeover")
	}
	if os.Remove(filepath.Join(src, liveFile)) != nil || publish(src, "settled.json", "revoked") != nil {
		t.Fatal("revoke")
	}
	if _, e = v.save(q, transfer{Attempt: a.AttemptID, Ticket: a.hash(), Generation: 2, Patch: raw}); e == nil {
		t.Fatal("stale lease")
	}
	// A recovered exchange must retain both the authenticated object and its receipt.
	backup := &Queue{root: t.TempDir(), route: q.route}
	backupDir := backup.AttemptDir(a.AttemptID)
	if e = os.Mkdir(backupDir, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.CopyFS(backupDir, os.DirFS(src)); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(filepath.Join(backupDir, h.name())); e != nil {
		t.Fatal(e)
	}
	if v.Restore(backup, other, a.AttemptID, b.AttemptID, h.SHA) == nil {
		t.Fatal("accepted orphan manifest")
	}
	obj, e := os.ReadFile(filepath.Join(src, h.name()))
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(backupDir, h.name()), obj, 0600); e != nil {
		t.Fatal(e)
	}
	if e = v.Restore(backup, other, a.AttemptID, b.AttemptID, h.SHA); e != nil {
		t.Fatal(e)
	}
	if e = c2.Collect(t.Context()); e != nil {
		t.Fatal(e)
	}
	tree := filepath.Join(c2.Root, worktreeName(b))
	notes, e := os.ReadFile(filepath.Join(tree, ".openreview-recovery.json"))
	if e != nil || !bytes.Contains(notes, []byte("bounded change")) {
		t.Fatal("missing notes", e)
	}
	got, e := os.ReadFile(filepath.Join(tree, ".openreview-recovery.patch"))
	if e != nil || !bytes.Equal(raw, got) || exists(dst, resultFile) {
		t.Fatal("recovery bypass or data mismatch")
	}
	if e = os.WriteFile(filepath.Join(tree, candidateFile), raw, 0600); e != nil {
		t.Fatal(e)
	}
	if got, e = v.final(dst, b, r.Dispatch); e != nil || got != nil {
		t.Fatal("early final")
	}
	if e = c2.Collect(t.Context()); e != nil {
		t.Fatal(e)
	}
	if got, e = v.final(dst, b, r.Dispatch); e != nil || !bytes.Equal(got, raw) {
		t.Fatal("final", e)
	}
	if os.WriteFile(filepath.Join(src, h.name()), []byte("{}"), 0600) != nil {
		t.Fatal("corrupt")
	}
	if _, e = v.read(src, h); e == nil {
		t.Fatal("accepted corrupted snapshot")
	}
}

func TestFleetModelReadiness(t *testing.T) {
	q, tk, a, b := fleetFixture(t, "active")
	healthy := false
	for _, node := range []*Queue{a, b} {
		node.node.RequireModel = true
		if e := replaceJSON(node.root, "metrics.json", Metrics{At: time.Now().UTC(), Model: node.route.Model, ModelReady: &healthy}); e != nil {
			t.Fatal(e)
		}
		healthy = true
	}
	chosen, e := q.choose(tk, nil)
	if e != nil || chosen.Node != b.node.Name || q.ReadyForRun(a.route.Run) == nil {
		t.Fatal(chosen, e)
	}
}
