package agentnode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestInstalledPool(t *testing.T) {
	bin := os.Getenv("OPENREVIEW_TEST_CODEX_BINARY")
	if bin == "" {
		t.Skip("set OPENREVIEW_TEST_CODEX_BINARY to run against installed codex")
	}
	arrived := make(chan string, 8)
	release := make(chan struct{})
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string
			Tools []any
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Tools) != 0 || r.Header.Get("Authorization") != "Bearer fixture" || r.URL.Path != "/v1/responses" {
			t.Error("invalid upstream request")
			return
		}
		var in struct {
			Source   string `json:"source_sha"`
			Previous string `json:"previous_analysis"`
		}
		if json.Unmarshal([]byte(req.Input), &in) != nil {
			t.Error("bad input")
			return
		}
		arrived <- in.Source
		if in.Source == "0" {
			<-r.Context().Done()
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer%s%s"}]}]}`, in.Source, in.Previous)
	}))
	defer model.Close()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	start := func() *Pool {
		p, e := Start(bin, home, Model{model.URL + "/v1", "gpt-6-sol", "fixture", model.Client()})
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	p := start()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	target, stop := context.WithCancel(ctx)
	defer stop()
	type outcome struct {
		job         domain.AnalysisJob
		state, text string
	}
	results := make(chan outcome, 4)
	run := func(ctx context.Context, j domain.AnalysisJob) {
		state, text := p.Run(ctx, j, func(thread, turn string) error { j.ThreadID = thread; return nil })
		results <- outcome{j, state, text}
	}
	for i := range 4 {
		j := domain.AnalysisJob{SessionReceipt: domain.SessionReceipt{SessionID: uuid.New()}, BaseSHA: fmt.Sprint(i), Plan: "{}", Purpose: "analysis"}
		c := ctx
		if i == 0 {
			c = target
		}
		go run(c, j)
	}
	seen := map[string]bool{}
	for range 4 {
		select {
		case id := <-arrived:
			seen[id] = true
		case result := <-results:
			cancel()
			p.Close()
			t.Fatalf("early result: %+v", result)
		case <-ctx.Done():
			p.Close()
			t.Fatal("requests did not overlap", seen)
		}
	}
	if len(seen) != 4 {
		t.Fatal(seen)
	}
	stop()
	close(release)
	var next domain.AnalysisJob
	for range 4 {
		r := <-results
		if r.job.BaseSHA == "0" {
			if r.state != "interrupted" || r.text != "" {
				t.Error("interrupt", r)
			}
			continue
		}
		if r.state != "completed" || r.text != "answer"+r.job.BaseSHA {
			t.Error("route", r)
		}
		next = r.job
		next.Previous = r.text
	}
	p.Close()
	p = start()
	defer p.Close()
	next.Purpose = "verification"
	run(ctx, next)
	r := <-results
	if r.state != "completed" || r.job.ThreadID != next.ThreadID || !strings.HasSuffix(r.text, next.Previous) {
		t.Fatal("resume", r)
	}
}
