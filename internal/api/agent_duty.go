package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func (s *Server) getAssignments(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("taskID"))
	var before int64
	if v, has := r.URL.Query()["before"]; has && err == nil {
		before, err = strconv.ParseInt(v[0], 10, 64)
		if before <= 0 || len(v) != 1 {
			err = store.ErrInvalidAgentTask
		}
	}
	if id == uuid.Nil || err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid assignment history cursor or task"})
		return
	}
	db, ok := s.store.(interface {
		ListAssignments(context.Context, string, string, uuid.UUID, int64) (domain.AssignmentPage, error)
	})
	if !ok {
		writeJSON(w, 503, map[string]string{"error": "assignment history unavailable"})
		return
	}
	page, err := db.ListAssignments(r.Context(), principal.Subject, r.PathValue("slug"), id, before)
	if errors.Is(err, store.ErrForbidden) || errors.Is(err, store.ErrNotFound) {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not load assignment history"})
		return
	}
	writeJSON(w, 200, page)
}

func consoleWriteResult(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrInvalidAgentTask), errors.Is(err, store.ErrForbidden):
		writeJSON(w, 409, map[string]string{"error": "scope or state changed"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "operation unavailable"})
	default:
		writeJSON(w, 200, map[string]bool{"recorded": true})
	}
}
func (s *Server) consoleNote(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	db, ok := s.store.(interface {
		AddConsoleNote(context.Context, string, string, uuid.UUID, store.ConsoleNoteInput) error
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	id, err := uuid.Parse(r.PathValue("taskID"))
	if err != nil {
		w.WriteHeader(400)
		return
	}
	var in store.ConsoleNoteInput
	if !decodeJSON(w, r, &in) {
		return
	}
	consoleWriteResult(w, db.AddConsoleNote(r.Context(), p.Subject, r.PathValue("slug"), id, in))
}
func (s *Server) consoleNodes(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	db, ok := s.store.(interface {
		ConsoleNodes(context.Context, string, string) ([]store.PoolNode, error)
		QueuePoolCommand(context.Context, string, string, store.PoolCommand) error
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	slug := r.PathValue("slug")
	if r.Method == "POST" {
		var in store.PoolCommand
		if !decodeJSON(w, r, &in) {
			return
		}
		consoleWriteResult(w, db.QueuePoolCommand(r.Context(), p.Subject, slug, in))
		return
	}
	nodes, err := db.ConsoleNodes(r.Context(), p.Subject, slug)
	if errors.Is(err, store.ErrForbidden) {
		w.WriteHeader(403)
		return
	}
	if err != nil {
		w.WriteHeader(500)
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": nodes})
}
