//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentnode"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Compare equal work with an identical synthetic peer. This measures local
// process overhead, not the throughput of a model or an installed Codex CLI.
func TestLocalThreadMatrix(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input string }
		var msg struct {
			SHA string `json:"source_sha"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal([]byte(req.Input), &msg) != nil {
			w.WriteHeader(400)
			return
		}
		time.Sleep(50 * time.Millisecond)
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, msg.SHA)
	}))
	defer upstream.Close()
	for _, instances := range []int{1, 4} {
		t.Run(fmt.Sprint(instances), func(t *testing.T) {
			var peers []*exec.Cmd
			var pools []*agentnode.Pool
			start := time.Now()
			for range instances {
				pool, e := agentnode.StartPatch(agentnode.Model{BaseURL: upstream.URL, Name: "fixture", Key: "local", Client: upstream.Client()}, "", func(token string, args []string) *exec.Cmd {
					cmd := exec.Command(os.Args[0], "-test.run=^TestProposalPeer$")
					for _, a := range args {
						if strings.Contains(a, ".base_url=") {
							cmd.Env = []string{"TEST_PROPOSAL_PEER=1", "TEST_PROPOSAL_TOKEN=" + token, "TEST_PROPOSAL_URL=" + strings.Trim(strings.SplitN(a, "=", 2)[1], "\"")}
						}
					}
					peers = append(peers, cmd)
					return cmd
				})
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(pool.Close)
				pools = append(pools, pool)
			}
			cold := time.Since(start)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			ready := time.Now()
			for lane := range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := lane; i < 32; i += 4 {
						id := uuid.NewString()
						state, out := pools[lane%instances].Run(ctx, domain.AnalysisJob{Purpose: "patch", Plan: "{}", BaseSHA: id, SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}}, func(string, string) error { return nil })
						if state != "completed" || out != id {
							t.Errorf("crossed or lost reply %d %s", i, state)
							return
						}
					}
				}()
			}
			wg.Wait()
			duration := time.Since(ready)
			var rss int
			var cpu time.Duration
			for i, cmd := range peers {
				out, e := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(cmd.Process.Pid)).Output()
				if e != nil {
					t.Fatal(e)
				}
				n, e := strconv.Atoi(strings.TrimSpace(string(out)))
				if e != nil {
					t.Fatal(e)
				}
				rss += n
				pools[i].Close()
				cpu += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
			}
			t.Logf("synthetic turns=32 concurrent=4 processes=%d startup_ms=%d rps=%.2f peer_rss_mib=%.1f cpu_ms=%d", instances, cold.Milliseconds(), 32/duration.Seconds(), float64(rss)/1024, cpu.Milliseconds())
		})
	}
}
