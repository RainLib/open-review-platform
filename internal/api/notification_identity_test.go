package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type identityTestStore struct {
	*recordingStore
	id uuid.UUID
}

func (s *identityTestStore) ListNotificationIdentities(_ context.Context, actor, slug string, id uuid.UUID) ([]domain.NotificationIdentity, error) {
	if actor != "operator" || slug != "lab" || s.id != id {
		return nil, store.ErrForbidden
	}
	return []domain.NotificationIdentity{{Subject: "developer", Recipient: "U00000001"}}, nil
}

func (s *identityTestStore) ChangeNotificationIdentity(ctx context.Context, actor, slug string, id uuid.UUID, in domain.IdentityChange) error {
	if _, err := s.ListNotificationIdentities(ctx, actor, slug, id); err != nil {
		return err
	}
	if in.ExpectedVersion != "current" {
		return store.ErrRevisionConflict
	}
	return nil
}

func TestDirectMappingAPI(t *testing.T) {
	db := &identityTestStore{&recordingStore{}, uuid.New()}
	mux := http.NewServeMux()
	New(db, fixedAuthenticator{}, "secret", "gitlab-secret").Register(mux)
	path := "/v1/tenants/lab/notification-destinations/" + db.id.String() + "/identities"
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", path + "?actor=someone", "", 200},
		{"GET", strings.Replace(path, "/lab/", "/other/", 1), "", 403},
		{"PUT", path, `{"subject":"developer","recipient":"U00000001","expected_version":"current","destination_revision":1}`, 204},
		{"PUT", path, `{"subject":"developer","expected_version":"stale","revoke":true}`, 409},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(rec, req)
		if rec.Code != tt.status || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "U00000001") != (tt.status == 200) {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
}
