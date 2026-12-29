package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func exerciseCollaboration(t *testing.T, parent context.Context, db *store.PostgresStore, sql *pgx.Conn, cli, personal, clone string, task domain.AgentTask, attempt uuid.UUID, run func(bool, string, ...string) string) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	home, e := filepath.EvalSymlinks(t.TempDir())
	must(e)
	root := filepath.Join(home, "worktrees")
	must(os.Mkdir(root, 0700))
	name := "openreview-" + attempt.String()
	cloud := filepath.Join(root, name)
	must(os.Rename(clone, cloud))
	exchange := filepath.Join(home, "exchange")
	must(os.Mkdir(exchange, 0700))
	route := orcafleet.Route{Repository: orcafleet.Repository{Provider: "github", APIBase: "https://api.github.com", Name: "team/repo"}, Installation: task.InstallationID.String(), Environment: "fixture", Run: "run_personal", Coordinator: "local", OrcaRepo: "registered", WorktreeRoot: root, Agent: "codex", Model: "fake", Verifier: strings.Repeat("b", 64)}
	config := filepath.Join(home, "route.json")
	raw, e := json.Marshal(route)
	must(e)
	must(os.WriteFile(config, raw, 0600))
	q, e := orcafleet.OpenQueue(exchange, config)
	must(e)
	dispatch := "ctx_" + attempt.String()
	base := task.SourceBaseSHA
	binary := filepath.Join(home, "fixture-orca")
	// Only the native Orca executable is simulated. Bridge, queue, personal
	// CLI, membership checks and database transactions use production code.
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cd "$(dirname "$0")"
case "$2" in
run-show) result='{"run":{"id":"run_personal","coordinator_handle":"local"}}';;
list) result='{"repos":[{"id":"registered","kind":"git","gitRemoteIdentity":{"canonicalKey":"github.com/team/repo"}}]}';;
add) result='{}';;
worker-start)
 cat >spec
 result='{"dispatchId":"%[1]s","taskId":"task_19","runId":"run_personal","workspace":"registered::%[2]s","state":"ready"}';;
worker-show)
 status=dispatched; state=running; outcome=working
 if test -f done; then status=completed;state=succeeded;outcome=succeeded;fi
 result='{"dispatch":{"id":"%[1]s","taskId":"task_19","runId":"run_personal","status":"'"$status"'","hostScope":{"kind":"local"}},"worker":{"dispatchId":"%[1]s","worktreeId":"registered::%[2]s","state":"'"$state"'","startOptions":{"baseBranch":"%[3]s","name":"%[4]s","agent":"codex","launch":{"effective":{"agent":"codex","model":"fake"}}}},"projection":{"outcome":"'"$outcome"'","evidence":{"durable":true}}}';;
*) exit 1;;
esac
echo '{"ok":true,"result":'"$result"'}'
`, dispatch, cloud, base, name)
	must(os.WriteFile(binary, []byte(script), 0700))
	log := filepath.Join(home, "process.log")
	start := func(dir string, args ...string) *exec.Cmd {
		f, e := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		must(e)
		defer f.Close()
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Dir = dir
		cmd.Stdout = f
		cmd.Stderr = f
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		if dir == personal {
			cmd.Env = append(cmd.Env, "OPENREVIEW_USER_TOKEN=local-fixture")
		} else {
			cmd.Env = append(cmd.Env, "CONTROL_DATABASE_URL="+sql.Config().ConnString())
		}
		must(cmd.Start())
		return cmd
	}
	bridge := start(home, "serve", "--collaborate", "--mount", root, "--exchange", exchange, "--route", config, "--orca", binary)
	defer func() { cancel(); _ = bridge.Wait() }()
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	wait := func(label string, ok func() bool) {
		t.Helper()
		for until := time.Now().Add(14 * time.Second); time.Now().Before(until); {
			if ok() {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
		t.Fatal(label, read(log))
	}
	wait("bridge registration", func() bool { return q.Ready() == nil })
	plan := "Change tracked.go with developer"
	tk := orcafleet.Ticket{Repository: route.Repository, AttemptID: attempt.String(), Origin: "issue", Number: 19, Revision: "fixture", BaseRef: "main", BaseSHA: base, Plan: plan, PlanSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(plan))), Agent: "codex", Deadline: time.Now().Add(time.Minute), Criteria: []string{"tests pass"}}
	result := make(chan string, 1)
	go func() {
		patch, e := q.AwaitPatch(ctx, tk, func(r orcafleet.Receipt) error { return nil })
		if e != nil {
			result <- e.Error()
			return
		}
		result <- string(patch)
	}()
	id := task.ID.String()
	status := func() string { return run(false, cli, "personal", "show", id) }
	wait("worker advertised", func() bool { return strings.Contains(strings.ReplaceAll(status(), " ", ""), `"worker_available":true`) })
	if !strings.Contains(read(filepath.Join(home, "spec")), "concurrent developer saves") {
		t.Fatal("missing worker instructions")
	}
	if _, e = db.WorkerExchange(ctx, worktreesync.DispatchBinding{Attempt: attempt, Installation: task.InstallationID, Run: route.Run, Dispatch: dispatch, NativeTask: "task_19", Node: "other", Base: base, Head: base, Repository: route.Name, API: route.APIBase}, uuid.Nil, 0, nil); e == nil {
		t.Fatal("wrong node")
	}
	file := func(dir string) string { return filepath.Join(dir, "tracked.go") }
	must(os.WriteFile(file(personal), []byte("package developer\n"), 0600))
	watcher := start(personal, "personal", "watch", id, "--repo", "--worker", "--interval", "250ms")
	defer func() { _ = watcher.Process.Signal(os.Interrupt); _ = watcher.Wait() }()
	synced := func() bool { return strings.Contains(strings.ReplaceAll(status(), " ", ""), `"live_converged":true`) }
	wait("developer to managed Worker", func() bool { return read(file(cloud)) == "package developer\n" && synced() })
	must(os.WriteFile(file(cloud), []byte("package developer\n// worker\n"), 0600))
	wait("Worker to developer", func() bool { return strings.Contains(read(file(personal)), "// worker") && synced() })
	var info struct {
		Tasks []struct {
			Session string `json:"live_session"`
		} `json:"tasks"`
	}
	must(json.Unmarshal([]byte(status()), &info))
	session := info.Tasks[0].Session
	_ = watcher.Process.Signal(os.Interrupt)
	_ = watcher.Wait()
	must(os.WriteFile(file(personal), []byte("package mine\n"), 0600))
	must(os.WriteFile(file(cloud), []byte("package theirs\n"), 0600))
	watcher = start(personal, "personal", "watch", id, "--repo", "--worker", "--session", session, "--interval", "250ms")
	token := regexp.MustCompile(`--resolve-local ([0-9a-f]{64})`)
	wait("simultaneous modifications", func() bool { return token.MatchString(read(log)) })
	if read(file(personal)) != "package mine\n" || read(file(cloud)) != "package theirs\n" {
		t.Fatal("lost a conflicting edit")
	}
	if !strings.Contains(run(true, cli, "personal", "watch-stop", id, "--session", session), "409") {
		t.Fatal("released a conflicting candidate")
	}
	if os.Getenv("ORCA_COLLAB_UI") == "1" {
		runConsoleBrowser(t, ctx, db, os.Getenv("ORCA_BROWSER_BUILD"), "", true)
	}
	digest := token.FindStringSubmatch(read(log))[1]
	review := run(false, cli, "personal", "watch-review", id, "--conflict", digest)
	if !strings.Contains(review, "package mine") || !strings.Contains(review, "package theirs") || strings.Contains(status(), "package mine") {
		t.Fatal("conflict review scope")
	}

	_ = watcher.Process.Signal(os.Interrupt)
	_ = watcher.Wait()
	watcher = start(personal, "personal", "watch", id, "--repo", "--worker", "--session", session, "--interval", "250ms", "--resolve-remote", digest)
	wait("confirmed worker copy", func() bool { return read(file(personal)) == "package theirs\n" && synced() })
	if !strings.Contains(run(true, cli, "personal", "watch-review", id, "--conflict", digest), "409") {
		t.Fatal("resolved copies still readable")
	}
	patch := run(false, "git", "-C", cloud, "diff", "--binary", base)
	must(os.WriteFile(filepath.Join(cloud, ".openreview-candidate.patch"), []byte(patch), 0600))
	must(os.WriteFile(filepath.Join(home, "done"), nil, 0600))
	wait("freeze candidate", func() bool {
		return strings.Contains(strings.ReplaceAll(status(), " ", ""), `"worker_available":false`)
	})
	if read(filepath.Join(q.AttemptDir(attempt.String()), "patch.json")) != "" {
		t.Fatal("published while editing")
	}
	_ = watcher.Process.Signal(os.Interrupt)
	_ = watcher.Wait()
	must(os.WriteFile(file(personal), []byte("package unsent\n"), 0600))
	if !strings.Contains(run(true, cli, "personal", "watch-stop", id, "--session", session), "409") {
		t.Fatal("last unobserved save bypassed confirmation")
	}
	must(os.WriteFile(file(personal), []byte(read(file(cloud))), 0600))
	run(false, cli, "personal", "watch-stop", id, "--session", session)
	select {
	case got := <-result:
		if got != patch {
			t.Fatal("candidate mismatch", got, read(log))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no candidate", read(log))
	}
	t.Log("Approved Issue, real bridge and personal CLI, simulated native Worker, both directions, wrong node, concurrent edit conflict, release refusal, resolution, last save guard, export freeze and exact verified patch passed")
}
