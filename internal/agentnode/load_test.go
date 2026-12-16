//go:build darwin || linux

package agentnode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

// Opt-in local load matrix. Each upstream response takes 100ms. No provider
// credentials, tools, or real model endpoints are used.
func TestPoolLoadMatrix(t *testing.T) {
	bin := os.Getenv("OPENREVIEW_TEST_CODEX_BINARY")
	if bin == "" || os.Getenv("OPENREVIEW_LOAD_MATRIX") != "1" {
		t.Skip("local load matrix disabled")
	}
	var active, peak, calls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string
			Tools []any
		}
		var in struct {
			Source string `json:"source_sha"`
		}
		if r.URL.Path != "/v1/responses" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Tools) > 0 || json.Unmarshal([]byte(req.Input), &in) != nil {
			t.Error("unexpected input")
			w.WriteHeader(400)
			return
		}
		n := active.Add(1)
		defer active.Add(-1)
		calls.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(100 * time.Millisecond)
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"reply-%s"}]}]}`, in.Source)
	}))
	defer upstream.Close()
	for _, width := range []int{1, 2, 4, 8} {
		for _, instances := range []int{1, width} {
			t.Run(fmt.Sprintf("turns-%d/processes-%d", width, instances), func(t *testing.T) {
				peak.Store(0)
				calls.Store(0)
				var pools []*Pool
				var pids []string
				start := time.Now()
				for i := 0; i < instances; i++ {
					home := t.TempDir()
					if err := os.Chmod(home, 0700); err != nil {
						t.Fatal(err)
					}
					p, e := Start(bin, home, Model{upstream.URL + "/v1", "gpt-6-sol", "fixture", upstream.Client()})
					if e != nil {
						t.Fatal(e)
					}
					defer p.Close()
					pools = append(pools, p)
					pids = append(pids, strconv.Itoa(p.cmd.Process.Pid))
				}
				cold := time.Since(start)
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				var wg sync.WaitGroup
				var waits, first [16]time.Duration
				var peakRSS int
				ready := time.Now()
				for lane := range width {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for i := lane; i < len(waits); i += width {
							waits[i] = time.Since(ready)
							state, out := pools[lane%instances].Run(ctx, domain.AnalysisJob{SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}, BaseSHA: fmt.Sprint(i), Plan: "{}", Purpose: "analysis"}, func(thread, turn string) error { return nil })
							first[i] = time.Since(ready)
							if state != "completed" || out != fmt.Sprintf("reply-%d", i) {
								t.Errorf("turn %d %s", i, state)
								return
							}
						}
					}()
				}
				done := make(chan struct{})
				go func() { wg.Wait(); close(done) }()
				for {
					raw, e := exec.Command("ps", "-o", "rss=", "-p", strings.Join(pids, ",")).Output()
					if e != nil {
						t.Fatal(e)
					}
					sum := 0
					for _, s := range strings.Fields(string(raw)) {
						n, _ := strconv.Atoi(s)
						sum += n
					}
					peakRSS = max(peakRSS, sum)
					select {
					case <-time.After(25 * time.Millisecond):
						continue
					case <-done:
					}
					break
				}
				slices.Sort(first[:])
				slices.Sort(waits[:])
				if peak.Load() < int32(width) || calls.Load() != 16 || peakRSS == 0 {
					t.Errorf("peak=%d requests=%d rss=%d", peak.Load(), calls.Load(), peakRSS)
				}
				t.Logf("width=%d processes=%d cold_ms=%d first_result_ms=%d queue_p95_ms=%d turns_per_sec=%.2f rss_mib=%.1f requests=%d", width, instances, cold.Milliseconds(), (cold + first[0]).Milliseconds(), waits[15].Milliseconds(), 16/first[15].Seconds(), float64(peakRSS)/1024, calls.Load())
			})
			if width == 1 {
				break
			}
		}
	}
}
