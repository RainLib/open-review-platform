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
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, text)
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
	s := service{q, pool, map[string]bool{"x.go": true}, make(chan struct{}, 2), control, uuid.New()}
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
		body, _ := json.Marshal(request{id, ticket.BaseSHA, map[string]string{"x.go": src}})
		go func() {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/propose", bytes.NewReader(body)))
			result <- w.Code == 200 && strings.Contains(w.Body.String(), `"before":"`+src+`"`)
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
	if control.claims.Load() != 2 || control.binds.Load() != 4 || control.completed.Load() != 2 {
		t.Fatal("missing lifecycle receipts")
	}
	t.Log("two native dispatches overlapped on one isolated stdio peer and returned separate edits")
}

type mockProposalControl struct{ claims, binds, completed atomic.Int32 }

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
