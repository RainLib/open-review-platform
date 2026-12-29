package agentadapter

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/worktreesync"
)

func TestSnapshotScope(t *testing.T) {
	var s Submission
	s.Task.SourceBaseSHA = strings.Repeat("b", 40)
	s.Task.OriginKind = "issue"
	s.Limits.Workflow.Enabled = true
	s.Snapshot = &worktreesync.Snapshot{Base: s.Task.SourceBaseSHA, Head: strings.Repeat("c", 40), Committed: []worktreesync.File{{Path: "outside.go", Data: []byte("package x")}}}
	s.Plan.Summary = s.Snapshot.Marker()
	p := Pipeline{AllowedPaths: []string{"src/**"}}
	if !validOrcaSubmission(s) {
		t.Fatal("valid snapshot")
	}
	if _, e := p.useOrcaExecution(s); e == nil {
		t.Fatal("local executor fallback")
	}
	err := p.importDeliveryCandidate(t.Context(), t.TempDir(), s, time.Now())
	if failure, ok := err.(*orcaDeliveryFailure); !ok || !strings.Contains(failure.cause.Error(), "path not approved") {
		t.Fatal("unapproved scope", err)
	}
	s.Snapshot.Committed[0].Data = bytes.Repeat([]byte("a"), worktreesync.MaxBytes)
	s.Plan.Summary = s.Snapshot.Marker()
	dir := t.TempDir()
	receipts, e := openReceiptStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.AttemptID = uuid.NewString()
	raw, e := json.Marshal(s)
	if e != nil {
		t.Fatal(e)
	}
	data := persistedReceipt{Digest: fmt.Sprintf("%x", sha256.Sum256(raw)), JobID: "fixture", AttemptID: s.AttemptID, Status: "reserved", Submission: s, CreatedAt: time.Now()}
	if e = receipts.save(data); e != nil {
		t.Fatal(e)
	}
	if e = receipts.close(); e != nil {
		t.Fatal(e)
	}
	receipts, e = openReceiptStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer receipts.close()
	items, e := receipts.load()
	if e != nil || len(items) != 1 || items[0].Submission.Snapshot.Digest() != s.Snapshot.Digest() {
		t.Fatal("large receipt failed to reload", e)
	}
	s.Snapshot.Committed[0].Data = []byte("package changed")
	if validOrcaSubmission(s) {
		t.Fatal("unapproved contents")
	}
}

func TestPersonalPreflightAdapterLimits(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_ALLOW_PROTOCOL=", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatal(string(out), e)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=")
	commit := func() string {
		git("add", "--", ".")
		git("-c", "user.name=Fixture", "-c", "user.email=local@example.invalid", "commit", "-qm", "test", "--allow-empty")
		return git("rev-parse", "HEAD")
	}
	base := commit()
	if e := os.Mkdir(filepath.Join(dir, "src"), 0700); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 101; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("src/f%03d.go", i)), []byte("package test\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	head := commit()
	tree := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: dir, Head: head}, Base: base}
	report, e := tree.Preflight(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if len(report.Issues) != 1 || report.Paths != 101 || report.Estimate <= 0 {
		t.Fatal(report)
	}
	limits := worktreesync.Limits{Verified: true, Files: 200, Bytes: 2 << 20, Allowed: []string{"docs/**"}}
	report, e = tree.WithLimits(t.Context(), limits)
	if e != nil || !report.Truncated || len(report.Issues) != 32 || !strings.Contains(report.Issues[0], "src/f000.go") {
		t.Fatal(report, e)
	}
	limits.Allowed = []string{"src/**"}
	report, e = tree.WithLimits(t.Context(), limits)
	if e != nil || len(report.Issues) != 0 || report.Estimate <= 0 {
		t.Fatal(report, e)
	}
	limits.Bytes = 4
	report, e = tree.WithLimits(t.Context(), limits)
	if e != nil || len(report.Issues) != 1 || !report.EstimateUnknown {
		t.Fatal(report, e)
	}
	snap, e := worktreesync.Capture(t.Context(), dir, base, head, false)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("preflight issues=%v committed=%d snapshot valid=%v", report.Issues, report.Committed, snap.Valid())
	var s Submission
	s.Task.SourceBaseSHA = base
	s.Task.OriginKind = "issue"
	s.Limits.Workflow.Enabled = true
	s.Snapshot = snap
	s.Plan.Summary = snap.Marker()
	if !validOrcaSubmission(s) {
		t.Fatal("invalid submission")
	}
	for _, p := range []Pipeline{{AllowedPaths: []string{"src/**"}, MaxChangedFiles: 100}, {AllowedPaths: []string{"docs/**"}, MaxChangedFiles: 200}} {
		e = p.importDeliveryCandidate(t.Context(), dir, s, time.Now())
		failure, ok := e.(*orcaDeliveryFailure)
		if !ok {
			t.Fatal(e)
		}
		t.Logf("adapter budget=%d allowed=%v rejected before dispatch: %v", p.MaxChangedFiles, p.AllowedPaths, failure.cause)
	}
}
