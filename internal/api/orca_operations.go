package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func (s *Server) orcaOperations(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	service, ok := s.store.(interface {
		OrcaOperations(context.Context, string, string, store.OperationsCommand) (any, error)
	})
	if !ok {
		w.WriteHeader(503)
		return
	}
	var in store.OperationsCommand
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		in.Action = q.Get("section")
		switch in.Action {
		case "manifest", "delivery", "handoffs", "routes", "threads", "plans", "health", "events", "skills":
		default:
			w.WriteHeader(400)
			return
		}
		for name, dst := range map[string]*uuid.UUID{"receipt": &in.Receipt, "task": &in.Task, "plan": &in.Plan, "incident": &in.ID} {
			if q.Has(name) {
				v, e := uuid.Parse(q.Get(name))
				if e != nil || v == uuid.Nil {
					w.WriteHeader(400)
					return
				}
				*dst = v
			}
		}
		var err error
		if q.Has("before") {
			in.Before, err = strconv.ParseInt(q.Get("before"), 10, 64)
			if err != nil {
				w.WriteHeader(400)
				return
			}
		}
		if q.Has("offset") {
			in.Offset, err = strconv.Atoi(q.Get("offset"))
			if err != nil {
				w.WriteHeader(400)
				return
			}
		}
	} else {
		var body struct {
			store.OperationsCommand
			Attempts *int  `json:"attempts"`
			Daily    *int  `json:"daily"`
			Turns    *int  `json:"turns"`
			Paused   *bool `json:"paused"`
		}
		if !decodeJSONLimit(w, r, &body, 8192) {
			return
		}
		in = body.OperationsCommand
		if body.Paused != nil {
			in.Paused = *body.Paused
		}
		if in.Action == "quota" {
			if body.Attempts == nil || body.Daily == nil || body.Turns == nil || body.Paused == nil {
				w.WriteHeader(422)
				return
			}
			in.FullQuota = true
			in.Attempts, in.Turns, in.Daily = *body.Attempts, *body.Turns, *body.Daily
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	data, err := service.OrcaOperations(r.Context(), p.Subject, r.PathValue("slug"), in)
	switch {
	case err == nil:
		writeJSON(w, 200, data)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		w.WriteHeader(403)
	case errors.Is(err, store.ErrCheckpointBudget):
		writeJSON(w, 422, map[string]string{"error": "plan_budget"})
	case errors.Is(err, store.ErrOperationsInput):
		w.WriteHeader(422)
	case errors.Is(err, store.ErrConflict):
		w.WriteHeader(409)
	default:
		w.WriteHeader(500)
	}
}
