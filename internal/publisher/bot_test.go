package publisher

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type receiptScope domain.InteractionResponse

func (w receiptScope) Resolve(_ context.Context, j domain.ReviewJob) (string, error) {
	if j.Repository != w.Repository || j.Provider != w.Provider || j.TenantID != w.TenantID || j.APIBaseURL != w.APIBaseURL || j.InstallationExternalID != w.InstallationExternalID || j.CredentialRef != w.CredentialRef {
		return "", errors.New("lost routing scope")
	}
	return "local-fixture", nil
}
func TestBotReceiptRetainsConnection(t *testing.T) {
	for _, provider := range []domain.Provider{domain.ProviderGitHub, domain.ProviderGitLab} {
		t.Run(string(provider), func(t *testing.T) {
			var posted string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := "/sub/api/v4/projects/team/repo/issues/8/notes"
				if provider == domain.ProviderGitHub {
					path = "/sub/api/v4/repos/team/repo/issues/8/comments"
				}
				if r.URL.Path != path {
					t.Error(r.URL.Path)
					w.WriteHeader(400)
					return
				}
				switch r.Method {
				case "GET":
					io.WriteString(w, "[]")
				case "POST":
					b, _ := io.ReadAll(r.Body)
					posted = string(b)
					w.WriteHeader(201)
				default:
					w.WriteHeader(405)
				}
			}))
			defer srv.Close()
			response := domain.InteractionResponse{TenantID: uuid.New(), Provider: provider, APIBaseURL: srv.URL + "/sub/api/v4", Repository: "team/repo", ResourceKind: "issue", ReviewNumber: 8, Marker: "fixture-reply", Body: "Task received", InstallationExternalID: "77", CredentialRef: "bot:" + uuid.NewString()}
			p := &HTTPPublisher{client: srv.Client(), resolver: receiptScope(response)}
			if err := p.PublishInteractionResponse(t.Context(), response); err != nil || !strings.Contains(posted, response.Body) || strings.Contains(posted, response.CredentialRef) {
				t.Fatal("scoped receipt", err)
			}
		})
	}
}
