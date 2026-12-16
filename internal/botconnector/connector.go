// Package botconnector runs at the provider boundary. Its control protocol
// carries only desired policy, reconciliation receipts and signed webhooks.
package botconnector

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/httpguard"
	"github.com/RainLib/open-review-platform/internal/webhook"
)

type Config struct {
	botlink.Grant
	Control  string `json:"control"`
	Callback string `json:"callback"`
}
type Connector struct {
	queue   *spool
	cfg     Config
	client  *http.Client
	mu      sync.RWMutex
	current botlink.Desired
	last    time.Time
}

func New(cfg Config, client *http.Client) (*Connector, error) {
	if !cfg.Valid() || len(cfg.Key) < 32 {
		return nil, botlink.ErrProfile
	}
	for _, base := range []string{cfg.Control, cfg.Callback} {
		u, e := url.Parse(base)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || strings.HasSuffix(base, "/") {
			return nil, botlink.ErrProfile
		}
	}
	return &Connector{cfg: cfg, client: httpguard.NoRedirects(client, 12*time.Second)}, nil
}
func (c *Connector) endpoint(action string) string {
	return c.cfg.Control + "/v1/bot-connectors/" + c.cfg.ID.String() + "/" + action
}
func (c *Connector) Path() string { return "/hooks/" + c.cfg.ID.String() }

var errRequest = errors.New("bot request failed")

func (c *Connector) call(ctx context.Context, method, address, token string, input, out any) error {
	var b []byte
	if input != nil {
		var e error
		b, e = json.Marshal(input)
		if e != nil {
			return errRequest
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(b))
	if e != nil {
		return errRequest
	}
	if token == "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
	} else if c.cfg.Provider == domain.ProviderGitHub {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.client.Do(req)
	if e != nil {
		return errRequest
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("bot request HTTP %d", resp.StatusCode)
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out) != nil {
		return errRequest
	}
	return nil
}

type project struct {
	ID       int64
	Name     string `json:"full_name"`
	Path     string `json:"path_with_namespace"`
	Branch   string `json:"default_branch"`
	Archived bool
}
type hook struct {
	ID     int64
	URL    string
	Active bool
	Events []string
	Issues bool `json:"issues_events"`
	Notes  bool `json:"note_events"`
	Merges bool `json:"merge_requests_events"`
	Push   bool `json:"push_events"`
	Verify bool `json:"enable_ssl_verification"`
	Config struct {
		URL      string
		Content  string `json:"content_type"`
		Insecure string `json:"insecure_ssl"`
	}
}

func (c *Connector) reconcile(ctx context.Context, d botlink.Desired) botlink.Receipt {
	r := botlink.Receipt{Revision: d.Revision, Result: "identity_failed"}
	gh := d.Provider == domain.ProviderGitHub
	token, e := credentials.BotToken(ctx, d.Profile, c.client)
	if e != nil || token == "" {
		return r
	}
	address := d.API + "/projects/" + url.PathEscape(d.Repository)
	if gh {
		address = d.API + "/repos/" + d.Repository
	}
	var repo project
	if c.call(ctx, "GET", address, token, nil, &repo) != nil || repo.ID <= 0 || repo.Archived || gh && repo.Name != d.Repository || !gh && (repo.Path != d.Repository || strconv.FormatInt(repo.ID, 10) != d.External) {
		return r
	}
	r.Project = repo.ID
	r.Branch = repo.Branch
	r.Login = d.Login
	r.Result = "hook_failed"
	callback := c.cfg.Callback + c.Path()
	hooks := address + "/hooks"
	var match, prior int64
	var existing hook
	for page := 1; page <= 10; page++ {
		var list []hook
		if c.call(ctx, "GET", hooks+"?per_page=100&page="+strconv.Itoa(page), token, nil, &list) != nil || list == nil {
			return r
		}
		for _, h := range list {
			target := h.URL
			if gh {
				target = h.Config.URL
			}
			if target != callback && d.Hook > 0 && h.ID == d.Hook {
				u, e := url.Parse(target)
				if e != nil || u.Scheme != "https" || !strings.HasSuffix(u.Path, c.Path()) {
					return r
				}
				prior = h.ID
			}
			if target == callback {
				if match != 0 || h.ID <= 0 {
					return r
				}
				match = h.ID
				existing = h
			}
		}
		if len(list) < 100 {
			break
		}
		if page == 10 {
			return r
		}
	}
	collection := hooks
	cleanup := func() bool {
		return prior == 0 || c.call(ctx, "DELETE", collection+"/"+strconv.FormatInt(prior, 10), token, nil, nil) == nil
	}
	if !d.Enabled {
		if !cleanup() {
			return r
		}
		if match != 0 && c.call(ctx, "DELETE", hooks+"/"+strconv.FormatInt(match, 10), token, nil, nil) != nil {
			return r
		}
		r.Result = "disabled"
		return r
	}
	// Health polls only mutate on drift, initial enrollment or explicit resync.
	current := d.Ready && !d.Pending && prior == 0 && match > 0 && match == d.Hook
	if !gh && current && existing.Issues == d.Issues && existing.Notes == (len(d.Commands) > 0) && existing.Merges == d.Reviews && !existing.Push && existing.Verify {
		r.Result = "ready"
		r.Hook = match
		return r
	}
	secret := c.cfg.Secret(d.Generation)
	payload := map[string]any{"url": callback, "token": secret, "enable_ssl_verification": true, "issues_events": d.Issues, "merge_requests_events": d.Reviews, "note_events": len(d.Commands) > 0, "push_events": false}
	if gh {
		events := []string{}
		if d.Issues {
			events = append(events, "issues")
		}
		if d.Reviews {
			events = append(events, "pull_request")
		}
		if len(d.Commands) > 0 {
			events = append(events, "issue_comment")
		}
		slices.Sort(events)
		slices.Sort(existing.Events)
		if current && existing.Active && existing.Config.Insecure == "0" && existing.Config.Content == "json" && slices.Equal(existing.Events, events) {
			r.Result = "ready"
			r.Hook = match
			return r
		}
		payload = map[string]any{"active": true, "events": events, "config": map[string]any{"url": callback, "content_type": "json", "insecure_ssl": "0", "secret": secret}}
	}
	method := "POST"
	if match > 0 {
		method = "PUT"
		if gh {
			method = "PATCH"
		}
		hooks += "/" + strconv.FormatInt(match, 10)
	} else if gh {
		payload["name"] = "web"
	}
	var applied hook
	if c.call(ctx, method, hooks, token, payload, &applied) != nil || applied.ID <= 0 || match != 0 && applied.ID != match {
		return r
	}
	if gh && applied.Config.URL != callback || !gh && applied.URL != callback {
		return r
	}
	if !cleanup() {
		return r
	}
	r.Result = "ready"
	r.Hook = applied.ID
	return r
}

func (c *Connector) Sync(ctx context.Context) error {
	var d botlink.Desired
	if err := c.call(ctx, "POST", c.endpoint("sync"), "", struct{}{}, &d); err != nil {
		return err
	}
	if d.Profile != c.cfg.Profile || !d.Policy.Valid() || d.Revision <= 0 || d.Generation <= 0 {
		return botlink.ErrProfile
	}
	c.mu.Lock()
	c.current = d
	c.last = time.Now()
	c.mu.Unlock()
	receipt := c.reconcile(ctx, d)
	if c.queue != nil {
		receipt.Queued, receipt.Failed = c.queue.counts()
	}
	if e := c.call(ctx, "POST", c.endpoint("sync"), "", map[string]any{"receipt": receipt}, nil); e != nil {
		return e
	}
	if receipt.Result != "ready" && receipt.Result != "disabled" {
		return errors.New(receipt.Result)
	}
	if d.Enabled {
		c.flush(ctx, d.Generation)
	} else {
		c.flush(ctx, 0)
	}
	return nil
}
func (c *Connector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != c.Path() {
		w.WriteHeader(404)
		return
	}
	c.mu.RLock()
	d, at := c.current, c.last
	c.mu.RUnlock()
	if !d.Enabled || (c.queue == nil && time.Since(at) > 3*time.Minute) {
		w.WriteHeader(503)
		return
	}
	body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if e != nil {
		w.WriteHeader(413)
		return
	}
	headers := []string{"X-Gitlab-Event", "X-Gitlab-Event-UUID", "X-Gitlab-Token"}
	secret := c.cfg.Secret(d.Generation)
	if d.Provider == domain.ProviderGitHub {
		headers = []string{"X-GitHub-Event", "X-GitHub-Delivery", "X-Hub-Signature-256"}
		e = webhook.VerifyGitHubSignature(secret, body, r.Header.Get(headers[2]))
	} else {
		e = webhook.VerifyGitLabToken(secret, r.Header.Get(headers[2]))
	}
	if e != nil {
		w.WriteHeader(401)
		return
	}
	q := queued{Body: body, Event: r.Header.Get(headers[0]), Delivery: r.Header.Get(headers[1]), Generation: d.Generation}
	if c.queue == nil {
		w.WriteHeader(c.forward(r.Context(), q))
		return
	}
	name, send, e := c.queue.put(q)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	if !send {
		w.WriteHeader(202)
		return
	}
	code := 503
	if time.Since(at) <= 3*time.Minute {
		code = c.forward(r.Context(), q)
	}
	w.WriteHeader(c.queue.finish(name, code))
}
func (c *Connector) forward(ctx context.Context, q queued) int {
	req, e := http.NewRequestWithContext(ctx, "POST", c.endpoint("hook"), bytes.NewReader(q.Body))
	if e != nil {
		return 502
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
	secret := c.cfg.Secret(q.Generation)
	if c.cfg.Provider == domain.ProviderGitHub {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(q.Body)
		req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		req.Header.Set("X-GitHub-Delivery", q.Delivery)
		req.Header.Set("X-GitHub-Event", q.Event)
	} else {
		req.Header.Set("X-Gitlab-Token", secret)
		req.Header.Set("X-Gitlab-Event-UUID", q.Delivery)
		req.Header.Set("X-Gitlab-Event", q.Event)
	}
	resp, e := c.client.Do(req)
	if e != nil {
		return 502
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 502
	}
	return resp.StatusCode
}
func (c *Connector) Matches(cfg Config) bool { return c.cfg == cfg }
