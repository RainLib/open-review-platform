package agentnode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/store"
)

func TestObserverRejectsMissingOrAmbiguousWorkspace(t *testing.T) {
	b := store.OrcaBinding{Native: "chat-id", Worktree: "expected"}
	p := place{OrcaSessionID: b.Native, Kind: "chat", State: "working", WorktreeID: b.Worktree}
	if observed(b, []place{p}) != "working" || observed(b, nil) != "unavailable" || observed(b, []place{p, p}) != "ambiguous" {
		t.Fatal("ambiguous observation")
	}
	p.WorktreeID = "moved"
	if observed(b, []place{p}) != "ambiguous" {
		t.Fatal("moved workspace")
	}
}

func TestInstalledOrcaStatus(t *testing.T) {
	if os.Getenv("OPENREVIEW_TEST_ORCA_STATUS") != "1" {
		t.Skip("opt in to read current local session status")
	}
	binary := os.Getenv("ORCA_CLI_COMMAND")
	id := os.Getenv("ORCA_AGENT_SESSION_ID")
	if !selector.MatchString(id) {
		t.Fatal("must run within Orca")
	}
	list, err := readOrca(context.Background(), binary, "list")
	if err != nil {
		t.Fatal(err)
	}
	show, err := readOrca(context.Background(), binary, "show", id)
	if err != nil || show.Result.OrcaSessionID != id || len(show.Result.Places) != 1 {
		t.Fatal("current session is not uniquely bound", err)
	}
	binding := store.OrcaBinding{Native: id, Worktree: show.Result.Places[0].WorktreeID}
	if binding.Worktree == "" || observed(binding, show.Result.Places) == "ambiguous" || !list.Result.Truncated && observed(binding, list.Result.Agents) == "unavailable" {
		t.Fatal("session status mismatch")
	}
}

func TestAnalysisRejectsToolsAndReplayedPermits(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","name":"not_allowed"}]}`)
	}))
	defer upstream.Close()
	b, err := newBroker(Model{upstream.URL, "model", "fixture", upstream.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.server.Close()
	id, revoke := b.allow(context.Background(), "frozen plan")
	defer revoke()
	send := func(token string) int {
		req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(fmt.Sprintf(`{"input":[{"role":"user","content":[{"type":"input_text","text":%q}]}]}`, id)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), "not_allowed") {
			t.Fatal("relayed tool")
		}
		return rec.Code
	}
	if send("wrong") != 403 || send(b.token) != 422 || send(b.token) != 403 || calls.Load() != 1 {
		t.Fatal("unexpected broker response")
	}
}
