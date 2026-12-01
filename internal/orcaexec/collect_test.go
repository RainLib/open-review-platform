//go:build unix

package orcaexec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestFollowAutomaticCandidate(t *testing.T) {
	repo := Repository{Provider: domain.ProviderGitHub, APIBase: "https://api.github.com", Name: "team/fixture"}
	q := queueForTest(t, repo)
	ticket := bindFixture(testTicket(repo), uuid.New(), "run_collect", "code")
	dir := filepath.Join(q.root, ticket.AttemptID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := publish(dir, TicketFile, ticket); err != nil {
		t.Fatal(err)
	}
	if err := renewActiveTicket(dir, ticket, time.Now()); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, worktreeName(ticket))
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	target := route{Repository: repo, Run: ticket.WorkPlan.RunID, OrcaRepo: "repo-id"}
	if err := publish(q.root, "routes.json", []route{target}); err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{Dispatch: "ctx_collect", Task: "task_collect", Run: target.Run, Workspace: target.OrcaRepo + "::" + work, State: "ready"}
	starts := 0
	state := "ready"
	waiting := false
	c := Client{run: func(_ context.Context, spec string, argv []string, dst any) error {
		if argv[0] == "reference" {
			return nil
		}
		if argv[1] == "worker-start" {
			starts++
			if !strings.Contains(spec, candidateFile) || !strings.Contains(spec, "git add -N") {
				return fmt.Errorf("missing export instructions")
			}
			*dst.(*Receipt) = receipt
			return nil
		}
		if argv[1] == "worker-show" {
			o := testObservation(ticket, receipt, state, waiting)
			*dst.(*observation) = o
			return nil
		}
		return fmt.Errorf("unexpected command %v", argv)
	}}
	opts := FollowOptions{Root: q.root, Routes: filepath.Join(q.root, "routes.json"), Plan: ticket.WorkPlan.PlanID, Run: target.Run, From: "term_test", Once: true, CollectRoot: root, CollectRepo: target.OrcaRepo}
	follow := func(want string) {
		t.Helper()
		var events []FollowEvent
		if err := c.Follow(t.Context(), opts, func(e FollowEvent) error { events = append(events, e); return nil }); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0].State != want {
			t.Fatalf("want %s: %+v", want, events)
		}
	}
	follow("collection_waiting")
	state = "succeeded"
	follow("candidate_missing")
	artifact := filepath.Join(work, candidateFile)
	if err := os.Symlink(filepath.Join(q.root, "routes.json"), artifact); err != nil {
		t.Fatal(err)
	}
	follow("candidate_invalid")
	if err := os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	follow("collection_recovery_required")
	if err := os.WriteFile(artifact, []byte(candidateDiff), 0600); err != nil {
		t.Fatal(err)
	}
	waiting = true
	follow("collection_waiting")
	waiting = false
	follow("candidate_imported")
	follow("candidate_imported")
	state = "ready"
	if err := c.importData(t.Context(), dir, ticket, []byte(candidateDiff), true); err == nil {
		t.Fatal("dispatch recheck accepted incomplete worker")
	}
	state = "succeeded"
	expired := ticket
	expired.Deadline = time.Now().Add(-time.Second)
	if err := c.importData(t.Context(), dir, expired, []byte(candidateDiff), true); err == nil {
		t.Fatal("expired candidate accepted")
	}
	if starts != 1 {
		t.Fatalf("started %d workers", starts)
	}
	if err := os.WriteFile(artifact, []byte(candidateDiff+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	follow("collection_recovery_required")
	claim, err := loadClaim(dir, ticket)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := loadReceipt(dir, ticket)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.collect(t.Context(), dir, ticket, target, bound, root, "wrong-repo"); got != "collection_mapping_required" {
		t.Fatal(got)
	}
	remote := c
	remote.environment = "paired"
	if got := remote.collect(t.Context(), dir, ticket, target, bound, root, target.OrcaRepo); got != "collection_mapping_required" {
		t.Fatal(got)
	}
	if err := os.Remove(filepath.Join(dir, liveFile)); err != nil {
		t.Fatal(err)
	}
	if got := c.collect(t.Context(), dir, ticket, claim.Route, bound, root, target.OrcaRepo); got != "collection_inactive" {
		t.Fatal(got)
	}
	var result patchResult
	if err := readJSON(filepath.Join(dir, resultFile), maxResultBytes, &result); err != nil || !slices.Equal(result.Patch, []byte(candidateDiff)) {
		t.Fatalf("unexpected receipt %v", err)
	}
}

func TestCandidateFilesAreBoundedAndDoNotFollowLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "work", candidateFile)
	if err := os.WriteFile(artifact, make([]byte, MaxPatchBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCandidate(root, "work"); err == nil {
		t.Fatal("oversized candidate accepted")
	}
	if err := os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := readCandidate(root, "work"); err == nil {
		t.Fatal("hard link accepted")
	}
	if err := os.RemoveAll(filepath.Join(root, "work")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "work")); err != nil {
		t.Fatal(err)
	}
	if _, err := readCandidate(root, "work"); err == nil {
		t.Fatal("symlink worktree accepted")
	}
}
