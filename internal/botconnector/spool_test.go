package botconnector

import (
	"bytes"
	"context"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type localTransport func(*http.Request) (*http.Response, error)

func (f localTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDurableConnectorReplay(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Grant: botlink.Grant{Profile: botlink.Profile{ID: uuid.New(), Tenant: uuid.New(), Provider: "gitlab", API: "https://example.invalid/api/v4", Repository: "team/repo", Login: "project_77_bot_me", External: "77"}, Key: uuid.NewString()}, Control: "https://control.invalid", Callback: "https://hook.invalid"}
	status, count := 503, 0
	body := "fixture-event"
	client := &http.Client{Transport: localTransport(func(r *http.Request) (*http.Response, error) {
		count++
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != body || r.Header.Get("X-Gitlab-Token") != cfg.Secret(1) || r.Header.Get("X-Gitlab-Event-UUID") != "event-14" {
			t.Fatal("replay changed")
		}
		w := httptest.NewRecorder()
		w.WriteHeader(status)
		return w.Result(), nil
	})}
	start := func() *Connector {
		c, e := New(cfg, client)
		if e != nil {
			t.Fatal(e)
		}
		c.current = botlink.Desired{Profile: cfg.Profile, Enabled: true, Generation: 1}
		c.last = time.Now()
		if e = c.EnableQueue(root); e != nil {
			t.Fatal(e)
		}
		return c
	}
	c := start()
	post := func() {
		r := httptest.NewRequest("POST", c.Path(), strings.NewReader(body))
		r.Header.Set("X-Gitlab-Token", cfg.Secret(1))
		r.Header.Set("X-Gitlab-Event-UUID", "event-14")
		r.Header.Set("X-Gitlab-Event", "Note Hook")
		w := httptest.NewRecorder()
		c.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatal(w.Code)
		}
	}
	post()
	post()
	entries, err := os.ReadDir(c.queue.dir)
	if err != nil || len(entries) != 1 || count != 1 {
		t.Fatal("dedupe", count, err)
	}
	raw, err := os.ReadFile(filepath.Join(c.queue.dir, entries[0].Name()))
	if err != nil || bytes.Contains(raw, []byte(body)) || bytes.Contains(raw, []byte(cfg.Secret(1))) {
		t.Fatal("queue plaintext")
	}
	c = start()
	status = 202
	c.replay(context.Background(), 1)
	c.replay(t.Context(), 1)
	if n, f := c.queue.counts(); n+f != 0 || count != 2 {
		t.Fatal(n, f, count)
	}
	status = 503
	post()
	c.replay(t.Context(), 2)
	if n, f := c.queue.counts(); n != 0 || f != 1 || count != 3 {
		t.Fatal("replayed revoked item", n, f, count)
	}
}

func TestQueueFairReplay(t *testing.T) {
	cfg := Config{Grant: botlink.Grant{Profile: botlink.Profile{ID: uuid.New(), Tenant: uuid.New(), Provider: "gitlab", API: "https://example.invalid/api/v4", Repository: "team/repo", Login: "project_77_bot_me", External: "77"}, Key: uuid.NewString()}, Control: "https://control.invalid", Callback: "https://hook.invalid"}
	calls := map[string]int{}
	names := map[string]string{}
	bad := ""
	client := &http.Client{Transport: localTransport(func(r *http.Request) (*http.Response, error) {
		id := r.Header.Get("X-Gitlab-Event-UUID")
		calls[id]++
		w := httptest.NewRecorder()
		if id == bad {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(202)
		}
		return w.Result(), nil
	})}
	c, err := New(cfg, client)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.EnableQueue(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"A", "B", "C"} {
		name, _, e := c.queue.put(queued{Body: []byte(id), Event: "Note Hook", Delivery: id, Generation: 1})
		if e != nil {
			t.Fatal(e)
		}
		names[name] = id
		c.queue.finish(name, 503)
	}
	entries, e := os.ReadDir(c.queue.dir)
	if e != nil {
		t.Fatal(e)
	}
	bad = names[entries[0].Name()]
	for range 5 {
		c.flush(t.Context(), 1)
	}
	n, _ := c.queue.counts()
	if n != 1 || calls["A"] != 1 || calls["B"] != 1 || calls["C"] != 1 {
		t.Fatal(n, calls)
	}
	t.Logf("5 replay cycles, only %s returns 503: calls A=%d B=%d C=%d pending=%d", bad, calls["A"], calls["B"], calls["C"], n)
	clear(c.queue.retry)
	bad = ""
	c.flush(t.Context(), 1)
	n, _ = c.queue.counts()
	if n != 0 {
		t.Fatal(n)
	}
	t.Logf("once 503 resolves: pending=%d", n)
}
