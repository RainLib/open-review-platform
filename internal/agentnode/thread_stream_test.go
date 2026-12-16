package agentnode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Local JSON-RPC peer. Delay both turn/start replies so the two threads
// necessarily overlap. Flood just one while its consumer is awaiting the ID.
func TestFixtureThreadPeer(t *testing.T) {
	if os.Getenv("ORCA_THREAD_FIXTURE") != "1" {
		return
	}
	decoder := json.NewDecoder(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	pending := map[string]json.RawMessage{}
	for {
		var q packet
		if decoder.Decode(&q) != nil {
			os.Exit(0)
		}
		if len(q.ID) == 0 {
			continue
		}
		name := q.Params.ThreadID
		result := map[string]any{}
		switch q.Method {
		case "thread/resume":
			result["thread"] = map[string]string{"id": name}
		case "turn/start":
			pending[name] = q.ID
			if len(pending) < 2 {
				continue
			}
			for _, thread := range []string{"busy", "quiet"} {
				count := 1
				if thread == "busy" {
					count = 32
				}
				for i := 0; i < count; i++ {
					fmt.Fprintf(os.Stdout, `{"method":"item/completed","params":{"threadId":%q,"turnId":"turn","item":{"type":"agentMessage","text":%q}}}`+"\n", thread, thread)
				}
				fmt.Fprintf(os.Stdout, `{"method":"turn/completed","params":{"threadId":%q,"turn":{"id":"turn","status":"completed"}}}`+"\n", thread)
				encoder.Encode(map[string]any{"id": pending[thread], "result": map[string]any{"turn": map[string]string{"id": "turn"}}})
			}
			continue
		}
		encoder.Encode(map[string]any{"id": q.ID, "result": result})
	}
}

func TestConcurrentThreadOverflowIsolation(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFixtureThreadPeer$")
	cmd.Env = []string{"ORCA_THREAD_FIXTURE=1"}
	b, err := newBroker(Model{BaseURL: "https://fixture.invalid", Key: "fixture", Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := startWithBroker(b, t.TempDir(), "", cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	results := make(chan string, 2)
	for _, id := range []string{"busy", "quiet"} {
		go func() {
			j := domain.AnalysisJob{SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}, ThreadID: id, Purpose: "analysis", Plan: "{}"}
			state, text := pool.Run(ctx, j, func(string, string) error { return nil })
			results <- id + " " + state + " " + text
		}()
	}
	expected := map[string]bool{"busy lost ": true, "quiet completed quiet": true}
	for range 2 {
		select {
		case r := <-results:
			if !expected[r] {
				t.Fatal(r)
			}
			delete(expected, r)
		case <-ctx.Done():
			t.Fatal("shared runtime stalled")
		}
	}
	select {
	case <-pool.Done():
		t.Fatal("pool died")
	default:
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.permits) > 0 {
		t.Fatal("turn permits retained")
	}
}
