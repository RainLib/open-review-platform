package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
)

// A single local stdio peer drives two concurrent ephemeral turns through the
// real broker. It has no checkout, CLI profile or upstream credentials.
func TestProposalPeer(t *testing.T) {
	if os.Getenv("TEST_PROPOSAL_PEER") != "1" {
		return
	}
	var mu sync.Mutex
	send := func(v any) { mu.Lock(); defer mu.Unlock(); _ = json.NewEncoder(os.Stdout).Encode(v) }
	d := json.NewDecoder(os.Stdin)
	for {
		var msg struct {
			ID     json.RawMessage
			Method string
			Params struct {
				ThreadID string
				Input    []struct{ Text string }
			}
		}
		if d.Decode(&msg) != nil {
			os.Exit(0)
		}
		if len(msg.ID) == 0 {
			continue
		}
		m := map[string]any{}
		switch msg.Method {
		case "thread/start":
			m["thread"] = map[string]string{"id": uuid.NewString()}
		case "turn/start":
			thread := msg.Params.ThreadID
			m["turn"] = map[string]string{"id": "one"}
			go func(marker string) {
				data, _ := json.Marshal(map[string]any{"input": []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": marker}}}}})
				req, _ := http.NewRequest("POST", os.Getenv("TEST_PROPOSAL_URL")+"/responses", bytes.NewReader(data))
				req.Header.Set("Authorization", "Bearer "+os.Getenv("TEST_PROPOSAL_TOKEN"))
				resp, e := http.DefaultClient.Do(req)
				if e != nil {
					os.Exit(2)
				}
				defer resp.Body.Close()
				scan := bufio.NewScanner(resp.Body)
				for scan.Scan() {
					var event struct {
						Item struct{ Content []struct{ Text string } }
					}
					if !strings.HasPrefix(scan.Text(), "data: ") || json.Unmarshal([]byte(strings.TrimPrefix(scan.Text(), "data: ")), &event) != nil || len(event.Item.Content) != 1 {
						continue
					}
					send(map[string]any{"method": "item/completed", "params": map[string]any{"threadId": thread, "turnId": "one", "item": map[string]string{"type": "agentMessage", "text": event.Item.Content[0].Text}}})
					send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": thread, "turn": map[string]string{"id": "one", "status": "completed"}}})
					return
				}
			}(msg.Params.Input[0].Text)
		}
		send(map[string]any{"id": msg.ID, "result": m})
	}
}

func TestConcurrentNativeProposals(t *testing.T) {
	var calls atomic.Int32
	barrier := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input string }
		var v struct {
			Plan struct {
				Operation string
				Files     map[string]string
				Create    []string
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal([]byte(req.Input), &v) != nil {
			w.WriteHeader(400)
			return
		}
		if calls.Add(1) == 2 {
			close(barrier)
		}
		select {
		case <-barrier:
		case <-time.After(3 * time.Second):
			w.WriteHeader(504)
			return
		}
		src := v.Plan.Files["x.go"]
		text := fmt.Sprintf(`{"operation":%q,"edits":[{"path":"x.go","before":%q,"after":"fixed"}]}`, v.Plan.Operation, src)
		if src == "two" && len(v.Plan.Create) == 1 && v.Plan.Create[0] == "new.go" {
			text = strings.TrimSuffix(text, "]}") + `,{"path":"new.go","before":"","after":"package example\n"}]}`
		}
		fmt.Fprintf(w, `{"status":"completed","usage":{"total_tokens":128},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, text)
	}))
	defer upstream.Close()
	pool, e := agentnode.StartPatch(agentnode.Model{BaseURL: upstream.URL, Name: "fixture", Key: "fixture", Client: upstream.Client()}, "", func(tok string, args []string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestProposalPeer$")
		for _, a := range args {
			if strings.Contains(a, ".base_url=") {
				cmd.Env = []string{"TEST_PROPOSAL_PEER=1", "TEST_PROPOSAL_TOKEN=" + tok, "TEST_PROPOSAL_URL=" + strings.Trim(strings.SplitN(a, "=", 2)[1], "\"")}
			}
		}
		return cmd
	})
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, v any) string {
		b, _ := json.Marshal(v)
		if e := os.WriteFile(filepath.Join(root, path), b, 0600); e != nil {
			t.Fatal(e)
		}
		return fmt.Sprintf("%x", sha256.Sum256(b))
	}
	route := orcafleet.Route{Repository: orcafleet.Repository{Provider: "github", Name: "team/project", APIBase: "https://api.github.com"}, Installation: uuid.NewString(), Run: "run_test", Environment: "fixture", Model: "fixture", Agent: "codex", OrcaRepo: "repo", Coordinator: "service", WorktreeRoot: "/work", Verifier: strings.Repeat("a", 64)}
	rh := write("route.json", route)
	q, e := orcafleet.OpenQueue(root, filepath.Join(root, "route.json"))
	if e != nil {
		t.Fatal(e)
	}
	control := &mockProposalControl{}
	s := service{q, pool, map[string]bool{"x.go": true}, make(chan struct{}, 2), control, uuid.New(), map[string]bool{"new.go": true}}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	result := make(chan bool, 2)
	for _, src := range []string{"one", "two"} {
		id := uuid.NewString()
		if e := os.Mkdir(filepath.Join(root, id), 0700); e != nil {
			t.Fatal(e)
		}
		ticket := orcafleet.Ticket{Repository: route.Repository, RouteSHA: rh, AttemptID: id, Origin: "issue", Revision: "source", BaseSHA: strings.Repeat("b", 40), BaseRef: "main", Number: 1, Plan: "draft", PlanSHA: fmt.Sprintf("%x", sha256.Sum256([]byte("draft"))), Criteria: []string{"verify"}, Agent: "codex", Deadline: time.Now().Add(time.Minute)}
		th := write(id+"/ticket.json", ticket)
		write(id+"/active.json", map[string]any{"ticket_sha256": th, "until": time.Now().Add(7 * time.Second)})
		write(id+"/dispatch-claim.json", map[string]any{"ticket_sha256": th, "route": route})
		write(id+"/dispatch.json", orcafleet.Receipt{TicketSHA: th, Dispatch: "ctx_" + src, Task: "task_" + src, Run: route.Run, Workspace: "repo::/work/openreview-" + id, State: "ready"})
		req := request{id, ticket.BaseSHA, map[string]string{"x.go": src}, []string{"unlisted.go"}}
		denied, _ := json.Marshal(req)
		test := httptest.NewRecorder()
		s.ServeHTTP(test, httptest.NewRequestWithContext(ctx, "POST", "/propose", bytes.NewReader(denied)))
		if test.Code != 403 {
			t.Fatal("unlisted creation not refused", test.Code)
		}
		req.Create = nil
		if src == "two" {
			req.Create = []string{"new.go"}
		}
		body, _ := json.Marshal(req)
		go func() {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/propose", bytes.NewReader(body)))
			result <- w.Code == 200 && strings.Contains(w.Body.String(), `"path":"new.go"`) == (src == "two") && strings.Contains(w.Body.String(), `"before":"`+src+`"`)
		}()
	}
	for range 2 {
		select {
		case ok := <-result:
			if !ok {
				t.Fatal("proposal isolation", calls.Load())
			}
		case <-ctx.Done():
			t.Fatal("concurrent dispatch stalled")
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	if control.claims.Load() != 2 || control.binds.Load() != 4 || control.completed.Load() != 2 || control.usage.Load() != 2 {
		t.Fatal("missing lifecycle receipts")
	}
	t.Log("two native dispatches overlapped on one isolated stdio peer and returned separate edits")
}

type mockProposalControl struct{ claims, binds, completed, usage atomic.Int32 }

func (m *mockProposalControl) ClaimProposal(_ context.Context, _, _ uuid.UUID, _ string) error {
	m.claims.Add(1)
	return nil
}
func (m *mockProposalControl) BindProposal(_ context.Context, _, _ uuid.UUID, _, _ string) error {
	m.binds.Add(1)
	return nil
}
func (m *mockProposalControl) FinishProposal(_ context.Context, _, _ uuid.UUID, ok bool) error {
	if ok {
		m.completed.Add(1)
	}
	return nil
}

func TestThreadWorkerEdits(t *testing.T) {
	id, op := uuid.NewString(), uuid.NewString()
	root := filepath.Join(t.TempDir(), "openreview-"+id)
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	git := func(args ...string) string {
		raw, e := workerGit(t.Context(), root, nil, args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q", "--template=")
	f := filepath.Join(root, "file.go")
	if err := os.WriteFile(f, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file.go")
	git("-c", "user.name=Local", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	files := map[string]string{"file.go": "before\n"}
	text := fmt.Sprintf(`{"operation":%q,"edits":[{"path":"file.go","before":"before","after":"after"}]}`, op)
	if implement(root, uuid.NewString(), base, op, files, text) == nil || implement(root, id, base, op, files, strings.Replace(text, "file.go", "../escape.go", 1)) == nil {
		t.Fatal("out of scope")
	}
	extra := filepath.Join(root, "untracked.go")
	if e := os.WriteFile(extra, []byte("pending"), 0600); e != nil {
		t.Fatal(e)
	}
	if implement(root, id, base, op, files, text) == nil {
		t.Fatal("accepted untracked changes")
	}
	if e := os.Remove(extra); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(f, []byte("staged\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", "file.go")
	if e := os.WriteFile(f, []byte(files["file.go"]), 0600); e != nil {
		t.Fatal(e)
	}
	if implement(root, id, base, op, files, text) == nil {
		t.Fatal("accepted conflicting index")
	}
	git("restore", "--staged", "file.go")
	if e := implement(root, id, base, op, files, text); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(git("diff"), "+after") || git("rev-parse", "HEAD") != base || implement(root, id, base, op, files, text) == nil {
		t.Fatal("context drift or duplicate write")
	}
}

func (m *mockProposalControl) RecordProposalUsage(_ context.Context, _, _ uuid.UUID, model string, tokens int64) error {
	if tokens == 128 && model == "fixture" {
		m.usage.Add(1)
	}
	return nil
}

func TestThreadBatchAndCreate(t *testing.T) {
	id, op := uuid.NewString(), uuid.NewString()
	root := filepath.Join(t.TempDir(), "openreview-"+id)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		raw, e := workerGit(t.Context(), root, nil, args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q", "--template=")
	files := map[string]string{"file.go": "first middle last\n"}
	if err := os.WriteFile(filepath.Join(root, "file.go"), []byte(files["file.go"]), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file.go")
	git("-c", "user.name=Local", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	raw := fmt.Sprintf(`{"operation":%q,"edits":[{"path":"file.go","before":"last","after":"new end"},{"path":"file.go","before":"first","after":"last"},{"path":"pkg/add.go","before":"","after":"package pkg\n"}]}`, op)
	run := func(s string, names ...string) error { return implement(root, id, base, op, files, s, names...) }
	if run(raw) == nil || run(raw, "file.go") == nil || run(strings.Replace(raw, `"first"`, `"middle last"`, 1), "pkg/add.go") == nil || git("status", "--porcelain") != "" {
		t.Fatal("accepted invalid batch or partially changed workspace")
	}
	only := fmt.Sprintf(`{"operation":%q,"edits":[{"path":"pkg/add.go","before":"","after":"package pkg\n"}]}`, op)
	if e := run(only, "pkg/add.go"); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(filepath.Join(root, "pkg/add.go")); e != nil {
		t.Fatal(e)
	}
	if e := run(raw, "pkg/add.go"); e != nil {
		t.Fatal(e)
	}
	for path, want := range map[string]string{"file.go": "last middle new end\n", "pkg/add.go": "package pkg\n"} {
		b, e := os.ReadFile(filepath.Join(root, path))
		if e != nil || string(b) != want {
			t.Fatalf("%q %v", b, e)
		}
	}
}
