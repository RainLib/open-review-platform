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
	base, _ := gitValue(t.Context(), "rev-parse", "HEAD")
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
		if m["action"] == "limits" {
			fmt.Fprint(w, `{"max_files":100,"max_bytes":2097152,"allowed":["*.go"],"verified":true,"ready_nodes":1}`)
			return
		}
		if m["action"] == "list" {
			head, _ := gitValue(r.Context(), "rev-parse", "HEAD")
			fmt.Fprintf(w, `{"subject":"employee","tenant":"%s","tasks":[{"id":"%s","branch":"employee/local","head_sha":"%s","base_sha":"%s","sync_available":true,"mirror":"matched","receipt":"report","api_base_url":"https://api.github.com","repository":"team/repo","revision":8,"handoff":"%s","transfer":"ready"}]}`, tenant, task, head, base, handoff)
			return
		}
		actions <- m
		fmt.Fprint(w, `{"action":"ok"}`)
	}))
	defer server.Close()
	p := personalProfile{API: server.URL, Workspace: "lab", Token: "fixture"}
	for _, cmd := range [][]string{{"request", task.String(), "7"}, {"bind", task.String()}, {"report", task.String()}} {
		if cmd[0] == "report" {
			if err := os.WriteFile("local.go", []byte("package local\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git("add", "local.go")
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
	back := []string{"handback", task.String(), "--confirm", report["head"].(string)}
	if _, err := personal(t.Context(), p, back); err != nil {
		t.Fatal(err)
	}
	if got := <-actions; got["snapshot"] == nil || got["action"] != "handback" || got["workspace"] != bind["workspace"] || got["expected_subject"] != "employee" {
		t.Fatal(got)
	}
	if err := os.WriteFile("pending", []byte("change"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := personal(t.Context(), p, back); err == nil {
		t.Fatal("dirty checkout returned")
	}
	if _, e := personal(t.Context(), p, append(back, "--include-worktree")); e == nil {
		t.Fatal("accepted unknown untracked file")
	}
	if err := os.Remove("pending"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("local.go", []byte("package local\n// personal edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, e := personal(t.Context(), p, append(back, "--include-worktree")); e != nil {
		t.Fatal(e)
	}
	if len((<-actions)["snapshot"].(map[string]any)["pending"].([]any)) != 1 {
		t.Fatal("missing pending source")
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

func TestPersonalLoginRefresh(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tenant, task := uuid.New(), uuid.New()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		subject := "employee"
		if r.Header.Get("Authorization") == "Bearer changed" {
			subject = "someone-else"
		}
		if in["action"] == "request" {
			if in["expected_subject"] != "employee" || in["expected_tenant"] != tenant.String() {
				t.Error("not bound")
			}
			fmt.Fprintf(w, `{"id":%q}`, task)
			return
		}
		fmt.Fprintf(w, `{"tenant":%q,"subject":%q,"tasks":[{"id":%q,"revision":2}]}`, tenant, subject, task)
	}))
	defer server.Close()
	ctx := t.Context()
	if e := personalLogin(ctx, []string{"login", server.URL, "lab"}, strings.NewReader("first")); e != nil {
		t.Fatal(e)
	}
	if e := personalLogin(ctx, []string{"refresh"}, strings.NewReader("changed")); e == nil {
		t.Fatal("identity drift")
	}
	if e := personalLogin(ctx, []string{"refresh"}, strings.NewReader("second")); e != nil {
		t.Fatal(e)
	}
	p, e := loadPersonalProfile()
	if e != nil || p.Token != "second" {
		t.Fatal("refresh not persisted")
	}
	if _, e = personal(ctx, p, []string{"claim", task.String(), "2", personalKey("employee", tenant, task, "2")}); e != nil {
		t.Fatal(e)
	}
	if _, e = personal(ctx, p, []string{"claim", task.String(), "2", personalKey("other", tenant, task, "2")}); e == nil {
		t.Fatal("stale account")
	}
	if e = personalLogin(ctx, []string{"logout"}, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = loadPersonalProfile(); e == nil {
		t.Fatal("logout failed")
	}
}

func TestPersonalDraft(t *testing.T) {
	for _, api := range []string{"https://api.github.com", "https://gitlab.com/api/v4", "https://forge.local/api/v4", "https://forge.local/group-a/api/v4/", "https://forge.local/group-b/api/v4"} {
		head := strings.Repeat("b", 40)
		task := personalTask{ID: uuid.New(), API: api, Provider: "gitlab", Repository: "team/service", Transfer: "ready", Receipt: "report", Mirror: "matched", BaseRef: "main", Branch: "employee/fix", Head: head}
		if api == "https://api.github.com" {
			task.Provider = "github"
		}
		calls := 0
		mock := func(tool string, args ...string) ([]byte, error) {
			calls++
			if task.Provider == "gitlab" {
				base := strings.TrimSuffix(api, "/")
				web := strings.TrimSuffix(base, "/api/v4") + "/team/service/-/"
				endpoint := base + "/projects/team%2Fservice"
				want := []string{"/repository/branches/employee%2Ffix", "/merge_requests", "/merge_requests/4"}[calls-1]
				if tool != "glab" || args[0] != "api" || args[1] != "--hostname" || !strings.HasPrefix(base, "https://"+args[2]+"/") {
					t.Fatal("wrong instance")
				}
				if calls == 2 {
					if args[3] != "--method" || args[4] != "POST" || args[5] != endpoint+want {
						t.Fatal("create", args)
					}
				} else if len(args) != 4 || args[3] != endpoint+want {
					t.Fatal("read", args)
				}
				if calls == 1 {
					return []byte(fmt.Sprintf(`{"name":"employee/fix","commit":{"id":%q,"web_url":%q}}`, head, web+"commit/"+head)), nil
				}
				return []byte(fmt.Sprintf(`{"iid":4,"sha":%q,"draft":true,"source_branch":"employee/fix","target_branch":"main","web_url":%q}`, head, web+"merge_requests/4")), nil
			}
			if calls == 1 {
				return []byte(fmt.Sprintf(`{"object":{"sha":%q},"commit":{"id":%q}}`, head, head)), nil
			}
			if !strings.Contains(strings.Join(args, " "), "POST") {
				t.Fatal("wrong method")
			}
			return []byte(fmt.Sprintf(`{"number":4,"iid":4,"head":{"sha":%q},"sha":%q,"draft":true,"target_branch":"main","base":{"ref":"main"}}`, head, head)), nil
		}
		task.CloudRequested = "2026-12-17T08:00:00Z"
		if _, e := draftRequest(task, task.Branch, head, head, mock); e == nil || calls != 0 {
			t.Fatal("publication during cloud return")
		}
		task.CloudRequested = ""
		if _, e := draftRequest(task, task.Branch, head, "stale", mock); e == nil || calls != 0 {
			t.Fatal("unexpected publication")
		}
		if _, e := draftRequest(task, task.Branch, head, head, mock); e != nil || calls != map[string]int{"github": 2, "gitlab": 3}[task.Provider] {
			t.Fatalf("%s %v", api, e)
		}
	}
}

func TestPersonalDraftInstanceMismatch(t *testing.T) {
	head := strings.Repeat("a", 40)
	task := personalTask{ID: uuid.New(), Provider: "gitlab", Repository: "team/service", Transfer: "ready", Receipt: "report", Mirror: "matched", BaseRef: "main", Branch: "employee/fix", Head: head}
	for _, prefix := range []string{"/a/..", "/a//b", "/a%2fb", "/a/.", "/a"} {
		task.API = "https://forge.local" + prefix + "/api/v4"
		for wrong := 1; wrong <= 3; wrong++ {
			calls := 0
			mock := func(tool string, args ...string) ([]byte, error) {
				calls++
				web := "https://forge.local/a/team/service/-/"
				if calls == wrong {
					web = strings.Replace(web, "/a/", "/b/", 1)
				}
				if calls == 1 {
					return []byte(fmt.Sprintf(`{"name":"employee/fix","commit":{"id":%q,"web_url":%q}}`, head, web+"commit/"+head)), nil
				}
				return []byte(fmt.Sprintf(`{"iid":4,"sha":%q,"draft":true,"source_branch":"employee/fix","target_branch":"main","web_url":%q}`, head, web+"merge_requests/4")), nil
			}
			_, err := draftRequest(task, task.Branch, head, head, mock)
			if err == nil || prefix == "/a" && calls != wrong || prefix != "/a" && calls != 0 {
				t.Fatal(prefix, calls, err)
			}
		}
	}
}
