package api

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"net/http"
)

func (s *Server) notificationIdentities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := s.authenticateUser(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("destinationID"))
	if err != nil || id == uuid.Nil {
		writeJSON(w, 400, map[string]string{"error": "invalid destination"})
		return
	}
	db, ok := s.store.(interface {
		ListNotificationIdentities(context.Context, string, string, uuid.UUID) ([]domain.NotificationIdentity, error)
		ChangeNotificationIdentity(context.Context, string, string, uuid.UUID, domain.IdentityChange) error
	})
	if !ok {
		writeJSON(w, 503, map[string]string{"error": "identity management unavailable"})
		return
	}
	slug := r.PathValue("slug")
	if r.Method == http.MethodPut {
		var change domain.IdentityChange
		if !decodeJSON(w, r, &change) {
			return
		}
		err = db.ChangeNotificationIdentity(r.Context(), principal.Subject, slug, id, change)
		if err == nil {
			w.WriteHeader(204)
			return
		}
	} else {
		var rows []domain.NotificationIdentity
		rows, err = db.ListNotificationIdentities(r.Context(), principal.Subject, slug, id)
		if err == nil {
			writeJSON(w, 200, map[string]any{"members": rows})
			return
		}
	}
	switch {
	case errors.Is(err, store.ErrForbidden):
		writeJSON(w, 403, map[string]string{"error": "administrator required"})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, 404, map[string]string{"error": "application or member unavailable"})
	case errors.Is(err, store.ErrInvalidNotification):
		writeJSON(w, 400, map[string]string{"error": "invalid direct message identity"})
	case errors.Is(err, store.ErrRevisionConflict), errors.Is(err, store.ErrConflict):
		writeJSON(w, 409, map[string]string{"error": "identity changed or already bound"})
	default:
		writeJSON(w, 500, map[string]string{"error": "identity request failed"})
	}
}
