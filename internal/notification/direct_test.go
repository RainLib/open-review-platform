package notification

import (
	"fmt"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Only the loopback test server is reachable. Preserve the intended provider
// host so both the authentication and message paths can be asserted locally.
type dmTransport struct {
	local *http.Client
	host  string
}

func (c dmTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.Clone(r.Context())
	q.Host = q.URL.Host
	q.URL.Host = c.host
	return c.local.Transport.RoundTrip(q)
}

func TestDirectProviders(t *testing.T) {
	for _, tc := range []struct {
		provider                     domain.NotificationProvider
		address, host, path, ok, bad string
	}{
		{"slack_dm", "U12345678", "slack.com", "/api/chat.postMessage", `{"ok":true,"channel":"D001"}`, `{"ok":false,"error":"private-error"}`},
		{"feishu_dm", "ou_test123456", "open.feishu.cn", "/open-apis/im/v1/messages", `{"code":0,"data":{"message_id":"m"}}`, `{"code":99,"msg":"private-error"}`},
		{"dingtalk_dm", "employee_12", "api.dingtalk.com", "/v1.0/robot/oToMessages/batchSend", `{"processQueryKey":"ok"}`, `{"processQueryKey":"ok","invalidStaffIdList":["employee_12"]}`},
	} {
		t.Run(string(tc.provider), func(t *testing.T) {
			d := domain.NotificationDelivery{ID: uuid.New(), Recipient: tc.address, TenantSlug: "lab", Destination: domain.NotificationDestination{Provider: tc.provider, SecretRef: "env:TEST_DM"},
				Event: domain.NotificationEvent{Duty: &domain.DutyNotice{Action: "answer", Kind: "assigned", Repository: "team/repo", URL: "https://console.invalid/task"}}}
			t.Setenv("TEST_DM", fmt.Sprintf(`{"dm":{"provider":"%s","tenant":"lab","bot_token":"local","app_id":"app","app_secret":"local","robot_code":"robot"}}`, tc.provider))
			var sends atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				body := string(raw)
				if r.Host != tc.host || r.Method != "POST" {
					t.Error("unexpected destination")
				}
				switch r.URL.Path {
				case "/v1.0/oauth2/accessToken":
					if !strings.Contains(body, `"appKey":"app"`) {
						t.Error("app key missing")
					}
					fmt.Fprint(w, `{"accessToken":"local"}`)
				case "/open-apis/auth/v3/tenant_access_token/internal":
					if !strings.Contains(body, `"app_id":"app"`) {
						t.Error("app ID missing")
					}
					fmt.Fprint(w, `{"code":0,"tenant_access_token":"local"}`)
				case tc.path:
					if r.Header.Get("Idempotency-Key") != d.ID.String() || !strings.Contains(body, tc.address) || !strings.Contains(body, "team/repo") || strings.Contains(body, "local") {
						t.Error("unexpected private payload")
					}
					if tc.provider == "dingtalk_dm" {
						if r.Header.Get("x-acs-dingtalk-access-token") != "local" || !strings.Contains(body, `"userIds":["employee_12"]`) {
							t.Error("expected single staff member")
						}
					} else if r.Header.Get("Authorization") != "Bearer local" {
						t.Error("missing token")
					}
					if tc.provider == "feishu_dm" && r.URL.Query().Get("receive_id_type") != "open_id" {
						t.Error("missing ID type")
					}
					if sends.Add(1) == 1 {
						fmt.Fprint(w, tc.ok)
					} else {
						fmt.Fprint(w, tc.bad)
					}
				default:
					t.Error("unknown endpoint")
				}
			}))
			defer server.Close()
			s := Sender{Resolver: EnvResolver{}, Client: &http.Client{Transport: dmTransport{server.Client(), server.Listener.Addr().String()}}}
			if status, err := s.Send(t.Context(), d); err != nil || status != 200 {
				t.Fatal(status, err)
			}
			if status, err := s.Send(t.Context(), d); err != errDirect || status != 200 {
				t.Fatal("did not reject provider error", status, err)
			}
			d.TenantSlug = "foreign"
			if _, err := s.Send(t.Context(), d); err == nil {
				t.Error("foreign tenant accepted")
			}
			d.TenantSlug = "lab"
			d.Recipient = ""
			if _, err := s.Send(t.Context(), d); err == nil || sends.Load() != 2 {
				t.Error("invalid recipient delivered")
			}
		})
	}
}
