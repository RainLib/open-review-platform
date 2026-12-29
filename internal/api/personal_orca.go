package api

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"net/http"
	"strings"
)

func (s *Server) personalOrca(w http.ResponseWriter, r *http.Request) {
	var subject string
	token := r.Header.Get("X-OpenReview-Device")
	var pending bool
	device, ok := s.store.(interface {
		DesktopIdentity(context.Context, string, string) (string, bool, error)
		DesktopPulse(context.Context, string, string, string) error
	})
	if token != "" {
		if !ok {
			w.WriteHeader(503)
			return
		}
		actor, first, e := device.DesktopIdentity(r.Context(), r.PathValue("slug"), token)
		if e != nil {
			w.WriteHeader(403)
			return
		}
		subject, pending = actor, first
	} else {
		p, ok := s.authenticateUser(w, r)
		if !ok {
			return
		}
		subject = p.Subject
	}
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.store.(interface {
		PersonalOrca(context.Context, string, string, store.PersonalCommand) (any, error)
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	var in store.PersonalCommand
	repo := strings.HasSuffix(r.URL.Path, "/repository")
	limit := int64(320 << 10)
	if repo {
		limit = worktreesync.RepoBody
	}
	handback := strings.HasSuffix(r.URL.Path, "/handback")
	if handback {
		limit = worktreesync.SnapshotBody
	}
	if !decodeJSONLimit(w, r, &in, limit) {
		return
	}
	if handback && (in.Action != "handback" || in.Live != nil || in.Snapshot == nil) || repo != (in.Live != nil && in.Live.Repository) || repo && (in.Snapshot != nil || !strings.HasPrefix(in.Action, "watch")) {
		w.WriteHeader(400)
		return
	}
	if pending && (in.Action != "pulse" || in.ExpectedSubject == "") {
		w.WriteHeader(403)
		return
	}
	out, err := svc.PersonalOrca(r.Context(), subject, r.PathValue("slug"), in)
	if err == nil && token != "" && in.Action == "pulse" {
		err = device.DesktopPulse(r.Context(), r.PathValue("slug"), token, subject)
	}
	switch {
	case err == nil:
		writeJSON(w, 200, out)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		w.WriteHeader(403)
	case errors.Is(err, store.ErrExecutionScope):
		writeJSON(w, 422, map[string]string{"error": "execution_scope"})
	case errors.Is(err, store.ErrCheckpointBudget):
		writeJSON(w, 422, map[string]string{"error": "plan_budget"})
	case errors.Is(err, store.ErrConflict):
		w.WriteHeader(409)
	case errors.Is(err, store.ErrOperationsInput), errors.Is(err, store.ErrInvalidAgentTask):
		w.WriteHeader(422)
	default:
		w.WriteHeader(500)
	}
}

func (s *Server) desktopDevices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.store.(interface {
		DesktopDevices(context.Context, string, string, store.DesktopAction) (any, error)
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	var in store.DesktopAction
	if !decodeJSONLimit(w, r, &in, 4096) {
		return
	}
	var actor string
	if in.Action != "redeem" {
		p, ok := s.authenticateUser(w, r)
		if !ok {
			return
		}
		actor = p.Subject
	}
	out, e := svc.DesktopDevices(r.Context(), actor, r.PathValue("slug"), in)
	switch {
	case e == nil:
		writeJSON(w, 200, out)
	case errors.Is(e, store.ErrForbidden), errors.Is(e, store.ErrNotFound):
		w.WriteHeader(403)
	case errors.Is(e, store.ErrOperationsInput):
		w.WriteHeader(422)
	default:
		w.WriteHeader(500)
	}
}
