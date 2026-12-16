package api

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/store"
	"net/http"
)

func (s *Server) personalOrca(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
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
	if !decodeJSONLimit(w, r, &in, 4096) {
		return
	}
	out, err := svc.PersonalOrca(r.Context(), p.Subject, r.PathValue("slug"), in)
	switch {
	case err == nil:
		writeJSON(w, 200, out)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		w.WriteHeader(403)
	case errors.Is(err, store.ErrConflict):
		w.WriteHeader(409)
	case errors.Is(err, store.ErrOperationsInput), errors.Is(err, store.ErrInvalidAgentTask):
		w.WriteHeader(422)
	default:
		w.WriteHeader(500)
	}
}
