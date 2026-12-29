package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLocalOrcaDesktop(t *testing.T) {
	cli := os.Getenv("ORCA_TEST_CLI")
	if cli == "" {
		t.Skip("requires isolated CLI")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dsn := isolatedIssueLabelDatabase(t)
	db, e := store.Open(ctx, dsn)
	must(e)
	defer db.Close()
	sql, e := pgx.Connect(ctx, dsn)
	must(e)
	defer sql.Close(ctx)
	seed := func(query string, args ...any) { t.Helper(); _, e := sql.Exec(ctx, query, args...); must(e) }
	for _, slug := range []string{"alpha", "beta"} {
		id := uuid.New()
		seed("INSERT INTO tenants(id,slug,name) VALUES($1,$2,$2)", id, slug)
		seed("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'engineer','reviewer',true),($1,'other','owner',true)", id)
	}
	mux := http.NewServeMux()
	New(db, localEmployee{}, "", "").Register(mux)
	var offline atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() && strings.HasSuffix(r.URL.Path, "personal-orca") {
			w.WriteHeader(503)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer api.Close()
	post := func(path, body, token string, want int) map[string]string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/tenants/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token == "" {
			r.Header.Set("Authorization", "Bearer local-fixture")
		} else {
			r.Header.Set("X-OpenReview-Device", token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d want %d", path, w.Code, want)
		}
		var reply map[string]string
		if want == 200 {
			must(json.Unmarshal(w.Body.Bytes(), &reply))
		}
		return reply
	}
	home := t.TempDir()
	run := func(fail bool, input string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Dir = home
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OPENREVIEW_DESKTOP=1"}
		cmd.Stdin = strings.NewReader(input)
		out, e := cmd.CombinedOutput()
		if (e != nil) != fail || bytes.Contains(out, []byte("ord1_")) || bytes.Contains(out, []byte("code")) {
			t.Fatalf("unexpected CLI result %s %v", args, e)
		}
		return string(out)
	}
	pair := func(slug string, expired bool) string {
		t.Helper()
		issue := post(slug+"/orca-devices", `{"action":"pair","label":"Lab"}`, "", 200)
		if expired {
			seed("update orca_desktop_devices set expires_at=now()-interval '1 second' where id=$1", issue["id"])
		}
		input := `{"api":"` + api.URL + `","workspace":"` + slug + `","code":"` + issue["code"] + `"}`
		run(expired, input, "desktop", "pair")
		run(true, input, "desktop", "pair")
		return issue["id"]
	}
	pair("alpha", true)
	a := pair("alpha", false)
	b := pair("beta", false)
	if !strings.Contains(run(false, "", "desktop", "switch", a), `"active":"`+a+`"`) {
		t.Fatal("switch")
	}
	run(false, "", "desktop", "pulse")
	run(false, "", "personal", "list")
	path := filepath.Join(home, ".config", "openreview", "desktop.json")
	st, e := os.Stat(path)
	must(e)
	if st.Mode().Perm() != 0600 {
		t.Fatal("private file required")
	}
	raw, e := os.ReadFile(path)
	must(e)
	var conf struct {
		Profiles map[string]struct{ Token string }
	}
	must(json.Unmarshal(raw, &conf))
	token := conf.Profiles[a].Token
	post("beta/personal-orca", `{"action":"list"}`, token, 403)
	post("alpha/orca-devices", `{"action":"list"}`, token, 401)
	if _, e = db.DesktopDevices(ctx, "other", "alpha", store.DesktopAction{Action: "revoke", ID: uuid.MustParse(a)}); e == nil {
		t.Fatal("different actor")
	}
	state := func(want string) {
		t.Helper()
		x, e := db.DesktopDevices(ctx, "engineer", "alpha", store.DesktopAction{Action: "list"})
		must(e)
		s := string(x.(json.RawMessage))
		if !strings.Contains(s, want) || strings.Contains(s, "hash") || strings.Contains(s, token) {
			t.Fatalf("expected %s", want)
		}
	}
	state("online")
	offline.Store(true)
	issue := post("alpha/orca-devices", `{"action":"pair","label":"Retry"}`, "", 200)
	input := `{"api":"` + api.URL + `","workspace":"alpha","code":"` + issue["code"] + `"}`
	run(true, input, "desktop", "pair")
	run(true, input, "desktop", "pair")
	state("confirming")
	id := issue["id"]
	local := run(false, "", "desktop", "profiles")
	if !strings.Contains(local, `"active":"`+a+`"`) || !strings.Contains(local, `"pending":true`) || !strings.Contains(local, id) {
		t.Fatal("pending state lost")
	}
	raw, e = os.ReadFile(path)
	must(e)
	must(json.Unmarshal(raw, &conf))
	tmp := conf.Profiles[id].Token
	post("alpha/personal-orca", `{"action":"list"}`, tmp, 403)
	post("alpha/personal-orca", `{"action":"pulse","expected_subject":"other"}`, tmp, 403)
	var short bool
	must(sql.QueryRow(ctx, "select last_seen_at is null and expires_at<=created_at+interval '5 minutes' from orca_desktop_devices where id=$1", id).Scan(&short))
	if !short {
		t.Fatal("premature activation")
	}
	offline.Store(false)
	run(false, "", "desktop", "switch", id)
	run(false, "", "desktop", "pulse")
	run(false, "", "personal", "list")
	must(sql.QueryRow(ctx, "select last_seen_at is not null and expires_at>now()+interval '29 days' from orca_desktop_devices where id=$1", id).Scan(&short))
	if !short {
		t.Fatal("activation")
	}
	run(false, "", "desktop", "switch", a)
	run(false, "", "desktop", "forget", id)
	// Simulate a local persistence failure after redemption but before any pulse.
	lost := post("alpha/orca-devices", `{"action":"pair","label":"Lost"}`, "", 200)
	orphan, e := db.DesktopDevices(ctx, "", "alpha", store.DesktopAction{Action: "redeem", Code: lost["code"]})
	must(e)
	orphanToken := orphan.(map[string]any)["token"].(string)
	post("alpha/personal-orca", `{"action":"list"}`, orphanToken, 403)
	seed("update orca_desktop_devices set expires_at=now()-interval '1 second' where id=$1", lost["id"])
	if _, _, e = db.DesktopIdentity(ctx, "alpha", orphanToken); e == nil {
		t.Fatal("expired pending device")
	}
	t.Log("first pulse 503, pending only, restart retry, repeat pulse, abandoned credential expiry")
	seed("update orca_desktop_devices set last_seen_at=now()-interval '3 minutes' where id=$1", a)
	state("offline")
	run(false, "", "desktop", "pulse")
	state("online")
	post("alpha/orca-devices", `{"action":"revoke","id":"`+a+`"}`, "", 200)
	state("revoked")
	run(true, "", "desktop", "pulse")
	run(true, "", "personal", "list")
	run(false, "", "desktop", "forget", a)
	run(false, "", "desktop", "switch", b)
	seed("update memberships set active=false,deactivated_at=now(),deactivated_by='other' where subject='engineer'")
	seed("update memberships set active=true,deactivated_at=NULL,deactivated_by='' where subject='engineer'")
	run(true, "", "desktop", "pulse")
	run(false, "", "desktop", "forget", b)
	t.Log("paired, replay/expiry denied, switched, device isolated, heartbeat restored, revoked, disabled and forgotten")
}
