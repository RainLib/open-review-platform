package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestPersonalTerminal(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(string(b), e)
		}
	}
	git("init", "-b", "employee/local")
	git("remote", "add", "origin", "git@github.com:team/repo.git")
	commit := func() {
		git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "fixture")
	}
	commit()
	task, tenant, handoff := uuid.New(), uuid.New(), uuid.New()
	actions := make(chan map[string]any, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tenants/lab/personal-orca" || r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(403)
			return
		}
		var m map[string]any
		raw, _ := io.ReadAll(r.Body)
		if json.Unmarshal(raw, &m) != nil || strings.Contains(string(raw), root) || strings.Contains(string(raw), "fixture") {
			t.Error("private local data in receipt")
			w.WriteHeader(400)
			return
		}
		if m["action"] == "list" {
			fmt.Fprintf(w, `{"subject":"employee","tenant":"%s","tasks":[{"id":"%s","api_base_url":"https://api.github.com","repository":"team/repo","revision":8,"handoff":"%s","transfer":"ready"}]}`, tenant, task, handoff)
			return
		}
		actions <- m
		fmt.Fprint(w, `{"action":"ok"}`)
	}))
	defer server.Close()
	p := personalProfile{API: server.URL, Workspace: "lab", Token: "fixture"}
	for _, cmd := range [][]string{{"request", task.String(), "7"}, {"bind", task.String()}, {"report", task.String()}} {
		if cmd[0] == "report" {
			commit()
		}
		if _, e := personal(t.Context(), p, cmd); e != nil {
			t.Fatal(e)
		}
	}
	if len(actions) != 3 {
		t.Fatal(len(actions))
	}
	ask, bind, report := <-actions, <-actions, <-actions
	if ask["revision"] != float64(7) || bind["workspace"] != report["workspace"] || bind["head"] == report["head"] || bind["branch"] != "employee/local" {
		t.Fatal("wrong correlation")
	}
	git("remote", "set-url", "origin", "https://github.com/team/unrelated.git")
	if _, e := personal(t.Context(), p, []string{"bind", task.String()}); e == nil {
		t.Fatal("accepted unrelated repo")
	}
	p.API = "http://example.invalid"
	if _, e := personal(t.Context(), p, []string{"list"}); e == nil {
		t.Fatal("accepted plaintext remote")
	}
}
