package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/RainLib/open-review-platform/internal/store"
)

func (s *Server) skillConsole(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	db, ok := s.store.(interface {
		SkillConsole(context.Context, string, string, store.SkillCommand) (any, error)
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	in := store.SkillCommand{Action: "list"}
	if r.Method == "POST" {
		in.Action = ""
		if !decodeJSONLimit(w, r, &in, 128<<10) {
			return
		}
	}
	data, err := db.SkillConsole(r.Context(), p.Subject, r.PathValue("slug"), in)
	writeSkillResult(w, data, err)
}

func writeSkillResult(w http.ResponseWriter, data any, err error) {
	switch {
	case err == nil:
		writeJSON(w, 200, data)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		w.WriteHeader(403)
	case errors.Is(err, store.ErrSkillUnavailable), errors.Is(err, store.ErrConflict):
		w.WriteHeader(409)
	case errors.Is(err, store.ErrSkillPolicy), errors.Is(err, store.ErrInvalidReviewConfig):
		w.WriteHeader(422)
	default:
		w.WriteHeader(500)
	}
}

func (s *Server) workPlanSkills(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	db, ok := s.store.(interface {
		PlannerSkills(context.Context, string, string, []skillset.PlannerRepository) ([]skillset.PlannerContext, error)
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	var in []skillset.PlannerRepository
	if !decodeJSONLimit(w, r, &in, 128<<10) {
		return
	}
	data, err := db.PlannerSkills(r.Context(), p.Subject, r.PathValue("slug"), in)
	w.Header().Set("Cache-Control", "no-store")
	writeSkillResult(w, data, err)
}
