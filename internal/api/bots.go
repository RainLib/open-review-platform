package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/RainLib/open-review-platform/internal/webhook"
	"github.com/google/uuid"
)

type bots interface {
	BotConsole(context.Context, string, string, botlink.Command, []botlink.Profile) (any, error)
	BotSync(context.Context, botlink.Profile, *botlink.Receipt) (botlink.Desired, error)
	BotDelivery(context.Context, uuid.UUID, string, string, string, botlink.Delivery) error
}

func botResult(w http.ResponseWriter, out any, e error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case e == nil:
		writeJSON(w, 200, out)
	case errors.Is(e, store.ErrConflict):
		w.WriteHeader(409)
	case errors.Is(e, store.ErrForbidden):
		w.WriteHeader(403)
	case errors.Is(e, store.ErrNotFound):
		w.WriteHeader(404)
	case errors.Is(e, store.ErrOperationsInput):
		w.WriteHeader(422)
	default:
		w.WriteHeader(503)
	}
}
func (s *Server) botConsole(w http.ResponseWriter, r *http.Request) {
	user, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	svc, ok := s.store.(bots)
	if !ok {
		w.WriteHeader(503)
		return
	}
	var in botlink.Command
	if r.Method == "GET" {
		in.Action = "list"
		in.Delivery = strings.TrimSpace(r.URL.Query().Get("delivery"))
	} else if !decodeJSONLimit(w, r, &in, 8192) {
		return
	}
	catalog, e := botlink.Catalog()
	if e != nil && in.Action != "disable" && in.Action != "list" {
		w.WriteHeader(503)
		return
	}
	var profiles []botlink.Profile
	for _, g := range catalog {
		profiles = append(profiles, g.Profile)
	}
	out, e := svc.BotConsole(r.Context(), user.Subject, r.PathValue("slug"), in, profiles)
	botResult(w, out, e)
}
func (s *Server) botGrant(w http.ResponseWriter, r *http.Request) (bots, botlink.Grant, bool) {
	svc, ok := s.store.(bots)
	grants, e := botlink.Catalog()
	if e != nil || !ok {
		w.WriteHeader(503)
		return nil, botlink.Grant{}, false
	}
	for _, g := range grants {
		if g.ID.String() == r.PathValue("id") && hmac.Equal([]byte("Bearer "+g.Key), []byte(r.Header.Get("Authorization"))) {
			return svc, g, true
		}
	}
	w.WriteHeader(401)
	return nil, botlink.Grant{}, false
}
func (s *Server) botSync(w http.ResponseWriter, r *http.Request) {
	svc, g, ok := s.botGrant(w, r)
	if !ok {
		return
	}
	var in struct {
		Receipt *botlink.Receipt `json:"receipt"`
	}
	if !decodeJSONLimit(w, r, &in, 4096) {
		return
	}
	d, e := svc.BotSync(r.Context(), g.Profile, in.Receipt)
	botResult(w, d, e)
}

type botWriter struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (w *botWriter) Write(b []byte) (int, error) {
	if w.body.Len()+len(b) <= 8192 {
		w.body.Write(b)
	}
	return len(b), nil
}
func (w *botWriter) result() botlink.Delivery {
	var x struct {
		Accepted, Duplicate, Skipped, Deferred bool
		Reason                                 string
		Task                                   uuid.UUID `json:"task_id"`
		Run                                    uuid.UUID `json:"run_id"`
		Job                                    uuid.UUID `json:"job_id"`
	}
	_ = json.Unmarshal(w.body.Bytes(), &x)
	d := botlink.Delivery{Status: w.code, Task: x.Task, Run: x.Run, Job: x.Job, Reason: x.Reason}
	switch {
	case w.code >= 400:
		d.Outcome = "failed"
	case w.code == 204 || x.Skipped:
		d.Outcome = "ignored"
	case x.Duplicate:
		d.Outcome = "duplicate"
	case x.Deferred:
		d.Outcome = "deferred"
	case x.Accepted:
		d.Outcome = "accepted"
	default:
		d.Outcome = "rejected"
	}
	return d
}
func (w *botWriter) WriteHeader(c int) { w.code = c }
func (s *Server) botWebhook(w http.ResponseWriter, r *http.Request) {
	svc, g, ok := s.botGrant(w, r)
	if !ok {
		return
	}
	d, e := svc.BotSync(r.Context(), g.Profile, nil)
	if e != nil || !d.Enabled {
		w.WriteHeader(409)
		return
	}
	body, e := readWebhookBody(w, r)
	if e != nil {
		return
	}
	gh := g.Provider == domain.ProviderGitHub
	secret := g.Secret(d.Generation)
	event, delivery := r.Header.Get("X-Gitlab-Event"), r.Header.Get("X-Gitlab-Event-UUID")
	if gh {
		event, delivery = r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
		e = webhook.VerifyGitHubSignature(secret, body, r.Header.Get("X-Hub-Signature-256"))
	} else {
		e = webhook.VerifyGitLabToken(secret, r.Header.Get("X-Gitlab-Token"))
	}
	if e != nil {
		w.WriteHeader(401)
		return
	}
	if gh && event == "ping" {
		w.WriteHeader(204)
		return
	}

	var x struct {
		Project struct {
			ID     json.Number
			Path   string `json:"path_with_namespace"`
			HTTP   string `json:"git_http_url"`
			Legacy string `json:"http_url"`
		}
		Repository struct {
			Name string `json:"full_name"`
			URL  string `json:"clone_url"`
		}
		Installation struct{ ID json.Number }
		Comment      struct {
			Body string
			User struct{ Login string }
		}
		Attr struct{ Note string } `json:"object_attributes"`
		User struct{ Username string }
	}
	if json.Unmarshal(body, &x) != nil {
		w.WriteHeader(400)
		return
	}
	text, author := x.Attr.Note, x.User.Username
	if gh {
		if x.Repository.Name != d.Repository || !webhook.MatchesBotRepository(d.Provider, d.API, d.Repository, x.Repository.URL) || x.Installation.ID != "" && x.Installation.ID.String() != d.External {
			w.WriteHeader(403)
			return
		}
		// Repository-level hooks may omit App installation. Only enrich after
		// verifying the connection-specific signature and exact repository.
		if x.Installation.ID == "" {
			var raw map[string]json.RawMessage
			if json.Unmarshal(body, &raw) != nil {
				w.WriteHeader(400)
				return
			}
			raw["installation"] = json.RawMessage(`{"id":` + d.External + "}")
			body, e = json.Marshal(raw)
			if e != nil {
				w.WriteHeader(400)
				return
			}
		}
		text, author = x.Comment.Body, x.Comment.User.Login
	} else {
		clone := x.Project.HTTP
		if clone == "" {
			clone = x.Project.Legacy
		}
		if x.Project.ID.String() != d.External || x.Project.Path != d.Repository || !webhook.MatchesBotRepository(d.Provider, d.API, d.Repository, clone) {
			w.WriteHeader(403)
			return
		}
	}
	if delivery == "" {
		delivery = fmt.Sprintf("%x", sha256.Sum256(body))
	}
	delivery = fmt.Sprintf("%x", sha256.Sum256([]byte(d.ID.String()+"/"+delivery)))
	command := ""
	allowed := false
	switch event {
	case "issues", "Issue Hook":
		allowed = d.Issues
	case "pull_request", "Merge Request Hook":
		allowed = d.Reviews
	case "issue_comment", "Note Hook":
		f := strings.Fields(text)
		if len(f) > 0 && strings.EqualFold(f[0], "@openreview") && !strings.EqualFold(author, d.Login) {
			command = "help"
			if len(f) > 1 {
				command = strings.ToLower(f[1])
			}
			if command == "stop" {
				command = "cancel"
			}
			allowed = slices.Contains(d.Commands, command)
			if !slices.Contains(botlink.Commands, command) {
				command = "unknown"
			}
		}
	default:
		w.WriteHeader(204)
		return
	}
	out := &botWriter{ResponseWriter: w, code: 200}
	// The connector keeps its durable copy until the result is recorded.
	defer func() {
		if err := svc.BotDelivery(r.Context(), d.ID, delivery, event, command, out.result()); err != nil {
			w.Header().Del("Content-Length")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(out.code)
		if out.body.Len() > 0 {
			_, _ = w.Write(out.body.Bytes())
		}
	}()
	if !d.Ready {
		out.WriteHeader(503)
		return
	}
	if !allowed {
		out.WriteHeader(204)
		return
	}
	r = r.WithContext(store.WebhookContext(r.Context(), d.ID, d.Revision))
	if gh {
		r.Header.Set("X-GitHub-Delivery", delivery)
		s.githubEvent(out, r, body)
	} else {
		r.Header.Set("X-Gitlab-Event-UUID", delivery)
		s.gitlabEvent(out, r, body)
	}
}
