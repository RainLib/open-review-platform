package credentials

import (
	"encoding/json"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

type mergeTransport struct{}

func (mergeTransport) RoundTrip(*http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	_, _ = w.WriteString(`{"username":"project_77_bot_release","state":"active"}`)
	return w.Result(), nil
}
func TestManagedMergePrincipal(t *testing.T) {
	p := botlink.Profile{ID: uuid.New(), Tenant: uuid.New(), Provider: "gitlab", External: "77", Repository: "team/repo", API: "https://git.invalid/api/v4", Login: "project_77_bot_review"}
	path := t.TempDir() + "/grant"
	m := BotIdentity{Profile: p, Token: "fixture"}
	check := func(valid bool) {
		b, _ := json.Marshal([]BotIdentity{m})
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		v, e := mergeToken(t.Context(), path, p, &http.Client{Transport: mergeTransport{}})
		if valid != (e == nil && v == m.Token) {
			t.Fatal(valid, e)
		}
	}
	check(false)
	m.Login = "project_77_bot_release"
	check(true)
	m.Tenant = uuid.New()
	check(false)
}
