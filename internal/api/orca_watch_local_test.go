package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func exerciseWatchCLI(t *testing.T, ctx context.Context, cli, personal, cloud, id string, offline *atomic.Bool, run func(bool, string, ...string) string, inspectConflict func()) {
	t.Helper()
	// Each watcher is a real foreground CLI with a synthetic login and a
	// distinct checkout. Logs use files so diagnostics are race-free.
	type watcher struct {
		cmd  *exec.Cmd
		name string
		done chan error
	}
	var workers []*watcher
	repoMode := t.Name() == "TestLocalOrcaRepository"
	start := func(root, side string, extra ...string) *watcher {
		args := []string{"personal", "watch", id, "--side", side, "--files", "retry.go,src/detail.ts", "--interval", "250ms"}
		if repoMode {
			args = []string{"personal", "watch", id, "--side", side, "--repo", "--interval", "250ms"}
		}
		c := exec.CommandContext(ctx, cli, append(args, extra...)...)
		c.Dir = root
		c.Env = []string{"HOME=" + personal, "PATH=" + os.Getenv("PATH"), "OPENREVIEW_USER_TOKEN=local-fixture", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		log, e := os.CreateTemp(t.TempDir(), side)
		if e != nil {
			t.Fatal(e)
		}
		c.Stdout = log
		c.Stderr = log
		if e = c.Start(); e != nil {
			t.Fatal(e)
		}
		log.Close()
		w := &watcher{c, log.Name(), make(chan error, 1)}
		workers = append(workers, w)
		go func() { w.done <- c.Wait(); close(w.done) }()
		return w
	}
	defer func() {
		for _, w := range workers {
			_ = w.cmd.Process.Signal(os.Interrupt)
			<-w.done
		}
	}()
	read := func(name string) string { b, _ := os.ReadFile(name); return string(b) }
	wait := func(label string, ok func() bool) {
		t.Helper()
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
			if ok() {
				return
			}
			time.Sleep(60 * time.Millisecond)
		}
		for _, w := range workers {
			t.Log(read(w.name))
		}
		t.Fatal("timeout", label)
	}
	write := func(root, name, body string) {
		if e := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	data := func(root, name string) string { return read(filepath.Join(root, name)) }
	type state struct {
		ID        string `json:"live_session"`
		Synced    bool   `json:"live_converged"`
		Conflicts int    `json:"live_conflicts"`
		Version   int    `json:"live_version"`
	}
	status := func() state {
		var page struct {
			Tasks []state `json:"tasks"`
		}
		out := run(false, cli, "personal", "show", id)
		if json.Unmarshal([]byte(out), &page) != nil || len(page.Tasks) != 1 || strings.Contains(out, "package local") {
			t.Fatal("invalid personal status")
		}
		return page.Tasks[0]
	}
	write(personal, "retry.go", "package local\n")
	if !repoMode {
		write(personal, "excluded.go", "package private\n")
	} else {
		write(personal, ".env", "not shared")
		write(personal, ".gitignore", "excluded.go\n")
		write(personal, "excluded.go", "package private\n")
		for i := 0; i < 45; i++ {
			write(personal, fmt.Sprintf("auto%d.ts", i), strings.Repeat("x", 6000))
		}
		write(personal, "tracked.go", "package changed\n")
	}
	local := start(personal, "personal")
	var session string
	wait("session open", func() bool { session = status().ID; return session != "" })
	if !repoMode {
		if !strings.Contains(run(true, cli, "personal", "watch", id, "--files", "retry.go,src/detail.ts"), "cannot lock") {
			t.Fatal("second watcher on same checkout")
		}
		if !strings.Contains(run(true, cli, "personal", "watch", id, "--files", "excluded.go"), "selected files differ") {
			t.Fatal("did not reject a mismatched allowlist at startup")
		}
	}
	remote := start(cloud, "cloud", "--session", session)
	wait("initial sync", func() bool { return data(cloud, "retry.go") == "package local\n" && status().Synced })
	if data(cloud, "excluded.go") != "" {
		t.Fatal("file outside selection")
	}
	if repoMode {
		if data(cloud, "tracked.go") != "package changed\n" || data(cloud, "auto44.ts") != strings.Repeat("x", 6000) || data(cloud, ".env") != "" {
			t.Fatal("incomplete or unsafe automatic discovery")
		}
		write(cloud, "tracked.go", "package original\n")
		if e := os.Rename(filepath.Join(personal, "auto44.ts"), filepath.Join(personal, "重命名.ts")); e != nil {
			t.Fatal(e)
		}
		wait("restore and rename", func() bool {
			return data(personal, "tracked.go") == "package original\n" && data(cloud, "auto44.ts") == "" && len(data(cloud, "重命名.ts")) == 6000 && status().Synced
		})
	}
	version := status().Version
	time.Sleep(700 * time.Millisecond)
	if status().Version != version {
		t.Fatal("feedback loop")
	}
	if !strings.Contains(run(true, cli, "personal", "report", id), "live session") {
		t.Fatal("report during sync")
	}
	if e := os.MkdirAll(filepath.Join(cloud, "src"), 0700); e != nil {
		t.Fatal(e)
	}
	write(cloud, "src/detail.ts", "export const value=1\n")
	write(personal, "retry.go", "package edited\n")
	wait("disjoint edits", func() bool {
		return data(personal, "src/detail.ts") != "" && data(cloud, "retry.go") == "package edited\n" && status().Synced
	})
	offline.Store(true)
	wait("both offline", func() bool {
		return strings.Contains(read(local.name), "sync paused") && strings.Contains(read(remote.name), "sync paused")
	})
	write(personal, "retry.go", "package mine\n")
	write(cloud, "retry.go", "package theirs\n")
	offline.Store(false)
	wait("concurrent edit", func() bool { return status().Conflicts == 1 })
	if data(personal, "retry.go") != "package mine\n" || data(cloud, "retry.go") != "package theirs\n" {
		t.Fatal("lost concurrent edit")
	}
	run(true, cli, "personal", "watch-stop", id, "--session", session)
	run(true, cli, "personal", "watch-abort", id, "--session", session)
	if x := status(); x.ID != session || x.Conflicts != 1 {
		t.Fatal("conflict lost after close attempt")
	}
	t.Logf("conflicted close and implicit discard refused, repository=%v", repoMode)
	inspectConflict()
	token := regexp.MustCompile(`--resolve-local ([0-9a-f]{64})`)
	var key, side, root string
	var conflict *watcher
	wait("conflict digest", func() bool {
		for _, w := range workers {
			if m := token.FindStringSubmatch(read(w.name)); len(m) == 2 {
				conflict = w
				key = m[1]
				return true
			}
		}
		return false
	})
	if conflict == local {
		side = "personal"
		root = personal
	} else {
		side = "cloud"
		root = cloud
	}
	kept := data(root, "retry.go")
	_ = conflict.cmd.Process.Signal(os.Interrupt)
	<-conflict.done
	start(root, side, "--session", session, "--resolve-local", key)
	wait("resolution after restart", func() bool {
		return data(personal, "retry.go") == kept && data(cloud, "retry.go") == kept && status().Synced
	})
	if e := os.Remove(filepath.Join(cloud, "src/detail.ts")); e != nil {
		t.Fatal(e)
	}
	wait("delete", func() bool {
		_, e := os.Stat(filepath.Join(personal, "src/detail.ts"))
		return errors.Is(e, os.ErrNotExist) && status().Synced
	})
	run(false, cli, "personal", "watch-stop", id, "--session", session)
	if status().ID != "" {
		t.Fatal("live data after close")
	}
	for _, w := range workers {
		select {
		case <-w.done:
		case <-time.After(4 * time.Second):
			t.Fatal("watcher not fenced")
		}
	}
	write(personal, "retry.go", "package stopped\n")
	if data(cloud, "retry.go") != kept {
		t.Fatal("revoked writer advanced")
	}
	t.Log("Two CLI watchers: scoped create, bidirectional edits, idle, outage, conflict, restart, resolution, delete and revocation passed")
}
