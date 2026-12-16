package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/botconnector"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/credentials"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type botTransport func(*http.Request) (*http.Response, error)

func (f botTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func setupBotCatalog(t *testing.T, tenant uuid.UUID, repository string) []botlink.Grant {
	t.Helper()
	var grants []botlink.Grant
	for i, api := range []string{"https://gitlab.com/api/v4", "https://git.example.invalid/sub/api/v4", "https://api.github.com"} {
		p := botlink.Profile{ID: uuid.New(), Tenant: tenant, Provider: domain.ProviderGitLab, API: api, Repository: repository, Login: "project_77_bot_local", External: "77"}
		if i == 2 {
			p.Provider = domain.ProviderGitHub
			p.Login = "fixture[bot]"
		}
		grants = append(grants, botlink.Grant{Profile: p, Key: uuid.NewString()})
	}
	f := t.TempDir() + "/catalog.json"
	raw, _ := json.Marshal(grants)
	if err := os.WriteFile(f, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPEN_REVIEW_BOT_CATALOG", f)
	return grants
}

func TestIsolatedBotConnectors(t *testing.T) {
	ctx := t.Context()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dsn := isolatedIssueLabelDatabase(t)
	db, err := store.Open(ctx, dsn)
	must(err)
	defer db.Close()
	q, err := pgx.Connect(ctx, dsn)
	must(err)
	defer q.Close(ctx)
	tenant := uuid.New()
	_, err = q.Exec(ctx, `INSERT INTO tenants(id,slug,name) VALUES($1,'lab','Bot lab')`, tenant)
	must(err)
	_, err = q.Exec(ctx, `INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'operator','owner'),($1,'other','admin'),($1,'viewer','reviewer')`, tenant)
	must(err)
	grants := setupBotCatalog(t, tenant, "team/widgets")
	if _, e := db.BotConsole(ctx, "viewer", "lab", botlink.Command{Action: "list"}, nil); e != store.ErrForbidden {
		t.Fatal(e)
	}
	// A second workspace has the same administrator but no delegated profile.
	foreign := uuid.New()
	_, err = q.Exec(ctx, `INSERT INTO tenants(id,slug,name) VALUES($1,'other-org','Unrelated')`, foreign)
	must(err)
	_, err = q.Exec(ctx, `INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'operator','owner')`, foreign)
	must(err)
	delegated := []botlink.Profile{grants[0].Profile}
	listing, err := db.BotConsole(ctx, "operator", "other-org", botlink.Command{Action: "list"}, delegated)
	must(err)
	data, _ := json.Marshal(listing)
	if bytes.Contains(data, []byte(grants[0].ID.String())) {
		t.Fatal("foreign profile listed")
	}
	if _, e := db.BotConsole(ctx, "operator", "other-org", botlink.Command{Action: "connect", ID: grants[0].ID, Reason: "foreign", Policy: &botlink.Policy{Commands: []string{"review"}}}, delegated); e != store.ErrForbidden {
		t.Fatal("foreign connection", e)
	}
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	must(e)
	dir := t.TempDir()
	must(os.WriteFile(dir+"/bot.pem", pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600))
	var ids []credentials.BotIdentity
	for _, g := range grants {
		i := credentials.BotIdentity{Profile: g.Profile, Token: "local-" + g.ID.String()}
		if g.Provider == "github" {
			i.Token = ""
			i.AppID = "82"
			i.PrivateKeyFile = dir + "/bot.pem"
		}
		ids = append(ids, i)
	}
	raw, _ := json.Marshal(ids)
	must(os.WriteFile(dir+"/identities", raw, 0600))
	t.Setenv("OPEN_REVIEW_BOT_IDENTITIES", dir+"/identities")
	mux := http.NewServeMux()
	New(db, fixedAuthenticator{}, "oldgithub", "oldgitlab").Register(mux)
	console := func(method string, in botlink.Command, want int) string {
		t.Helper()
		raw, _ := json.Marshal(in)
		req := httptest.NewRequest(method, "/v1/tenants/lab/bots", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d %s", in.Action, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	policy := botlink.Policy{Reviews: true, Issues: true, Commands: []string{"implement", "status", "review"}}
	for idx, g := range grants {
		actor := "operator"
		if idx == 1 {
			actor = "other"
		}
		in := botlink.Command{Action: "connect", ID: g.ID, Policy: &policy, Reason: "fixture enrollment"}
		console("POST", in, 200)
		console("POST", in, 409)
		in.Action = "map"
		in.Actor = "14"
		in.Subject = actor
		in.Revision = 1
		console("POST", in, 200)
		console("POST", in, 409)
		in.Revision = 2
		callback := "https://hooks.example.invalid/hooks/" + g.ID.String()
		gh := g.Provider == "github"
		created, removed, updated := 0, 0, 0
		var registered, previous map[string]any
		var deletes []string
		var secret string
		client := &http.Client{Transport: botTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if r.URL.Host == "control.invalid" {
				mux.ServeHTTP(w, r)
				return w.Result(), nil
			}
			if !strings.HasPrefix(r.URL.String(), g.API+"/") {
				t.Fatalf("unexpected endpoint %s", r.URL)
			}
			path := strings.TrimPrefix(r.URL.Path, strings.TrimPrefix(g.API, "https://"+r.URL.Host))
			if previous != nil && r.Method == "DELETE" {
				deletes = append(deletes, path)
				if len(deletes) == 1 {
					w.WriteHeader(503)
				} else if strings.HasSuffix(path, "/hooks/99") {
					previous = nil
					w.WriteHeader(204)
				} else {
					w.WriteHeader(404)
				}
				return w.Result(), nil
			}
			switch path {
			case "/app":
				fmt.Fprint(w, `{"slug":"fixture"}`)
			case "/app/installations/77/access_tokens":
				fmt.Fprint(w, `{"token":"local-app","expires_at":"2050-01-01T00:00:00Z"}`)
			case "/user":
				if r.Header.Get("PRIVATE-TOKEN") != ids[idx].Token {
					t.Fatal("wrong principal")
				}
				fmt.Fprint(w, `{"username":"project_77_bot_local","state":"active"}`)
			case "/projects/team/widgets", "/repos/team/widgets":
				fmt.Fprint(w, `{"id":77,"path_with_namespace":"team/widgets","full_name":"team/widgets","default_branch":"main"}`)
			case "/projects/team/widgets/hooks", "/repos/team/widgets/hooks", "/projects/team/widgets/hooks/99", "/repos/team/widgets/hooks/99", "/repos/team/widgets/hooks/100", "/projects/team/widgets/hooks/100":
				switch r.Method {
				case "GET":
					if registered != nil && previous != nil {
						must(json.NewEncoder(w).Encode([]any{previous, registered}))
					} else if registered == nil && previous != nil {
						must(json.NewEncoder(w).Encode([]any{previous}))
					} else if registered == nil {
						fmt.Fprint(w, "[]")
					} else {
						must(json.NewEncoder(w).Encode([]any{registered}))
					}
				case "DELETE":
					removed++
					registered = nil
					w.WriteHeader(204)
				default:
					if r.Method == "POST" {
						created++
					}
					if r.Method != "POST" {
						updated++
					}
					var v map[string]any
					must(json.NewDecoder(r.Body).Decode(&v))
					if gh {
						cfg := v["config"].(map[string]any)
						secret = cfg["secret"].(string)
						if cfg["url"] != callback {
							t.Fatal("callback")
						}
						delete(cfg, "secret")
					} else {
						secret = v["token"].(string)
						if v["url"] != callback || v["push_events"] != false {
							t.Fatal("callback")
						}
						delete(v, "token")
					}
					registered = v
					if previous != nil {
						v["id"] = 100
					} else {
						v["id"] = 99
					}
					must(json.NewEncoder(w).Encode(v))
				}
			default:
				t.Fatalf("unexpected path %s", path)
			}
			return w.Result(), nil
		})}
		c, e := botconnector.New(botconnector.Config{Grant: g, Control: "https://control.invalid", Callback: "https://hooks.example.invalid"}, client)
		must(e)
		must(c.Sync(ctx))
		must(c.Sync(ctx))
		if created != 1 || updated != 0 || secret != g.Secret(1) {
			t.Fatal("duplicate hooks")
		}
		if _, e = db.ClaimProviderHealthProbe(ctx, "legacy-probe", time.Minute, &g.ID); e != store.ErrNoProviderHealthProbe {
			t.Fatal("competing health probes", e)
		}
		_, e = db.SaveAgentTaskPolicy(ctx, "operator", "lab", domain.AgentTaskPolicyInput{Provider: g.Provider, APIBaseURL: g.API, Repository: g.Repository, Mode: "manual", DecisionBackend: "deterministic"})
		must(e)
		job := domain.ReviewJob{TenantID: tenant, Provider: g.Provider, APIBaseURL: g.API, Repository: g.Repository, CredentialRef: "bot:" + g.ID.String(), InstallationExternalID: "77"}
		_, e = db.BotCredential(ctx, g.ID, job)
		must(e)
		commentID := "13"
		send := func(secret, command, repo string) int {
			t.Helper()
			body := fmt.Sprintf(`{"project":{"id":77,"path_with_namespace":"%s","git_http_url":"%s/team/widgets.git"},"issue":{"iid":42,"project_id":77,"title":"Retry loses state","description":"Expected one result."},"object_attributes":{"action":"create","id":13,"project_id":77,"note":"@openreview %s","noteable_type":"Issue"},"user":{"id":14}}`, repo, strings.TrimSuffix(g.API, "/api/v4"), command)
			if gh {
				body = fmt.Sprintf(`{"action":"created","repository":{"full_name":"%s","clone_url":"https://github.com/team/widgets.git"},"issue":{"number":42,"title":"Retry loses state","body":"Expected one result."},"comment":{"id":13,"body":"@openreview %s","user":{"id":14}}}`, repo, command)
			}
			body = strings.ReplaceAll(body, `"id":13`, `"id":`+commentID)
			req := httptest.NewRequest("POST", callback, strings.NewReader(body))
			if gh {
				mac := hmac.New(sha256.New, []byte(secret))
				mac.Write([]byte(body))
				req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
				req.Header.Set("X-GitHub-Delivery", "shared-"+commentID+"-"+command)
				req.Header.Set("X-GitHub-Event", "issue_comment")
			} else {
				req.Header.Set("X-Gitlab-Event-UUID", "shared-"+commentID+"-"+command)
				req.Header.Set("X-Gitlab-Event", "Note Hook")
				req.Header.Set("X-Gitlab-Token", secret)
			}
			w := httptest.NewRecorder()
			c.ServeHTTP(w, req)
			return w.Code
		}
		if send(secret, "cancel", g.Repository) != 204 || send(secret, "implement", "team/unrelated") != 403 {
			t.Fatal("scope or command policy")
		}
		for range 2 {
			if code := send(secret, "implement", g.Repository); code != 202 {
				t.Fatalf("%d command status %d", idx, code)
			}
		}
		var n int
		must(q.QueryRow(ctx, "SELECT count(*) FROM agent_tasks WHERE installation_id=$1 AND requested_by=$2", g.ID, actor).Scan(&n))
		if n != 1 {
			t.Fatalf("task mapping %d count %d", idx, n)
		}
		personal, e := db.PersonalOrca(ctx, actor, "lab", store.PersonalCommand{Action: "list"})
		must(e)
		view, _ := json.Marshal(personal)
		if !bytes.Contains(view, []byte(g.API)) || !bytes.Contains(view, []byte(g.Login)) {
			t.Fatal("personal route", string(view))
		}
		foreignJob := job
		foreignJob.TenantID = uuid.New()
		if _, e = db.BotCredential(ctx, g.ID, foreignJob); e == nil {
			t.Fatal("foreign tenant credential")
		}
		if _, e = db.BotSync(ctx, g.Profile, &botlink.Receipt{Revision: 1, Result: "hook_failed"}); e != store.ErrConflict {
			t.Fatal("stale connector receipt", e)
		}
		if _, e = db.BotSync(ctx, g.Profile, &botlink.Receipt{Revision: 2, Result: "identity_failed"}); e != nil {
			t.Fatal(e)
		}
		if _, e = db.BotCredential(ctx, g.ID, job); e == nil || send(secret, "status", g.Repository) != 503 {
			t.Fatal("unverified bot admitted")
		}
		must(c.Sync(ctx))
		_, e = q.Exec(ctx, "UPDATE bot_connections SET checked_at=now()-interval '4 minutes' WHERE id=$1", g.ID)
		must(e)
		if _, e = db.BotCredential(ctx, g.ID, job); e == nil || !strings.Contains(console("GET", botlink.Command{}, 200), "offline") {
			t.Fatal("stale heartbeat admitted")
		}
		must(c.Sync(ctx))
		if _, e = db.BotCredential(ctx, g.ID, job); e != nil {
			t.Fatal("recovery failed", e)
		}
		old := secret
		in.Action = "rotate"
		console("POST", in, 200)
		must(c.Sync(ctx))
		if secret == old || send(old, "implement", g.Repository) != 401 {
			t.Fatal("rotation")
		}
		report := console("GET", botlink.Command{}, 200)
		if strings.Contains(report, g.Key) || strings.Contains(report, secret) || !strings.Contains(report, "implement") || !strings.Contains(report, actor) {
			t.Fatal("unsafe or incomplete report")
		}
		in.Revision++
		in.Action = "disable"
		console("POST", in, 200)
		if _, e = db.BotCredential(ctx, g.ID, job); e == nil {
			t.Fatal("disabled provider credential")
		}
		must(c.Sync(ctx))
		if removed != 1 || send(secret, "implement", g.Repository) != 503 {
			t.Fatal("disable")
		}
		in.Revision++
		in.Action = "enable"
		console("POST", in, 200)
		must(c.Sync(ctx))
		if created != 2 {
			t.Fatal("failed to register after re-enable")
		}
		if gh {
			p := g.Profile
			p.ID = uuid.New()
			p.Repository = "team/second"
			_, e = db.BotConsole(ctx, "operator", "lab", botlink.Command{Action: "connect", ID: p.ID, Policy: &policy, Reason: "second repo"}, []botlink.Profile{p})
			must(e)
			p.ID = uuid.New()
			p.Tenant = foreign
			p.Repository = "team/third"
			_, err = db.BotConsole(ctx, "operator", "other-org", botlink.Command{Action: "connect", ID: p.ID, Policy: &policy, Reason: "cross tenant"}, []botlink.Profile{p})
			if err != store.ErrConflict {
				t.Fatal("shared external installation across tenants", err)
			}
			t.Logf("second repository under same GitHub installation: %v", e)
		}
		in.Revision++
		in.Action = "policy"
		newPolicy := policy
		newPolicy.Commands = append(newPolicy.Commands, "help", "takeover")
		in.Policy = &newPolicy
		console("POST", in, 200)
		code := send(secret, "status", g.Repository)
		var receipts int
		must(q.QueryRow(ctx, "SELECT count(*) FROM bot_deliveries WHERE connection_id=$1 AND command='status'", g.ID).Scan(&receipts))
		_, credErr := db.BotCredential(ctx, g.ID, job)
		must(c.Sync(ctx))
		again := send(secret, "status", g.Repository)
		if code != 202 || receipts != 1 || credErr != nil || again != 202 {
			t.Fatal("interrupted policy transition")
		}
		t.Logf("platform=%s after saving policy, still-enabled status HTTP=%d, receipt count=%d, worker=%v, manual redelivery after Sync HTTP=%d", g.API, code, receipts, credErr, again)

		commentID = fmt.Sprint(7610 + idx)
		helpCode := send(secret, "help", g.Repository)
		var helpResult string
		must(q.QueryRow(ctx, "SELECT command||'/'||result FROM agent_task_interactions WHERE tenant_id=$1 AND comment_external_id=$3 AND provider=$2 AND actor_external_id='14' ORDER BY created_at DESC LIMIT 1", tenant, g.Provider, commentID).Scan(&helpResult))
		if helpCode != 202 || helpResult != "help/accepted" {
			t.Fatal("issue help rejected")
		}
		t.Logf("platform=%s Issue help HTTP=%d actual=%s", g.API, helpCode, helpResult)
		commentID = "762"
		var taskID uuid.UUID
		var rev int
		must(q.QueryRow(ctx, "SELECT id,revision FROM agent_tasks WHERE installation_id=$1", g.ID).Scan(&taskID, &rev))
		action := fmt.Sprintf("takeover %s %d", taskID, rev)
		observe := func(code int) {
			var state string
			var oldH, newH int
			must(q.QueryRow(ctx, "SELECT state,(SELECT count(*) FROM agent_task_handoffs WHERE task_id=$1),(SELECT count(*) FROM agent_handoff_requests WHERE task_id=$1) FROM agent_tasks WHERE id=$1", taskID).Scan(&state, &oldH, &newH))
			if code != 202 || state != "cancelled" || oldH != 1 || newH != 1 {
				t.Fatal("coordination", state, oldH, newH)
			}
			if state == "cancelled" {
				var liveRev int
				must(q.QueryRow(ctx, "SELECT revision FROM agent_tasks WHERE id=$1", taskID).Scan(&liveRev))
				_, rr := db.PersonalOrca(ctx, actor, "lab", store.PersonalCommand{Action: "request", Task: taskID, Revision: liveRev, Request: uuid.New()})
				must(rr)
				t.Logf("platform=%s new personal request on latest revision after Bot takeover: conflict=%v", g.API, rr == store.ErrConflict)
			}
			t.Logf("platform=%s takeover comment=%s HTTP=%d actual task=%s legacy handoff=%d personal handoff=%d", g.API, commentID, code, state, oldH, newH)
		}
		observe(send(secret, action, g.Repository))
		if idx == 1 {
			commentID = "763"
			observe(send(secret, action, g.Repository))
		}
		commentID = fmt.Sprint(8520 + idx)
		_, e = q.Exec(ctx, "ALTER TABLE bot_deliveries ADD CONSTRAINT simulate_receipt_loss CHECK(command <> 'help') NOT VALID")
		must(e)
		deliveryStatus := send(secret, "help", g.Repository)
		_, e = q.Exec(ctx, "ALTER TABLE bot_deliveries DROP CONSTRAINT simulate_receipt_loss")
		must(e)
		if deliveryStatus != 503 || send(secret, "help", g.Repository) != 202 {
			t.Fatal("receipt failure was acknowledged or not retried")
		}
		var business, delivered int
		must(q.QueryRow(ctx, "SELECT (SELECT count(*) FROM agent_task_interactions WHERE tenant_id=$1 AND comment_external_id=$2 AND result='accepted'),(SELECT count(*) FROM bot_deliveries WHERE connection_id=$3 AND command='help')", tenant, commentID, g.ID).Scan(&business, &delivered))
		if business != 1 || delivered != 2 {
			t.Fatal("non-idempotent replay", business, delivered)
		}
		t.Logf("platform=%s receipt insert error: HTTP=%d accepted=%d new receipts=%d", g.API, deliveryStatus, business, delivered-1)
		previous = registered
		registered = nil
		callback = "https://new.example.invalid/hooks/" + g.ID.String()
		c, e = botconnector.New(botconnector.Config{Grant: g, Control: "https://control.invalid", Callback: "https://new.example.invalid"}, client)
		must(e)
		e1 := c.Sync(ctx)
		e2 := c.Sync(ctx)
		e3 := c.Sync(ctx)
		state, er := db.BotSync(ctx, g.Profile, nil)
		must(er)
		if e1 == nil || e2 != nil || e3 != nil || !state.Ready || len(deletes) != 2 || deletes[0] != deletes[1] || created != 3 {
			t.Fatal("cleanup retry", deletes, created)
		}
		t.Logf("platform=%s injected one failed DELETE: sync=%v,%v,%v delete paths=%v ready=%v", g.API, e1, e2, e3, deletes, state.Ready)
	}
}
