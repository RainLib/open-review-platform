package main

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOperatorPanel(t *testing.T) {
	if os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" || os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL") == "" {
		t.Skip("isolated database only")
	}
	ctx := t.Context()
	db, e := pgxpool.New(ctx, os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	tenant, installation, policy := uuid.New(), uuid.New(), uuid.New()
	run := func(sql string, a ...any) {
		if _, e = db.Exec(ctx, sql, a...); e != nil {
			t.Fatal(e)
		}
	}
	run("INSERT INTO tenants(id,slug,name) VALUES ($1,$2,'ops')", tenant, "ops-"+tenant.String())
	defer db.Exec(ctx, "DELETE FROM tenants WHERE id=$1", tenant)
	run("INSERT INTO memberships(tenant_id,subject,role,active) VALUES ($1,'owner','owner',true)", tenant)
	run(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github',$3,'example/cloud-pilot','https://api.github.com','fixture','verified')`, installation, tenant, installation.String())
	run(`INSERT INTO agent_task_policies(id,tenant_id,provider,api_base_url,repository,updated_by) VALUES($1,$2,'github','https://api.github.com','example/cloud-pilot','owner')`, policy, tenant)
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile("../../deploy/orca/fleet.example.json")
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "routes")
	if e = os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), "00000000-0000-4000-8000-000000000001", installation.String())), 0600); e != nil {
		t.Fatal(e)
	}
	q, e := orcafleet.OpenQueue(root, path)
	if e != nil {
		t.Fatal(e)
	}
	o := operator{db: db, tenant: tenant, pools: []*orcafleet.Queue{q}, subject: "owner", host: "127.0.0.1:9098", password: "fixture"}
	call := func(method, origin, action string, expect int) string {
		form := url.Values{"policy": {policy.String()}, "node": {"east"}, "pool": {"0"}, "action": {action}, "shadow": {"on"}, "scan": {"on"}}
		if len(o.pools) == 0 {
			form.Set("pool", "-1")
			form.Set("run", "run_example_east")
		}
		req := httptest.NewRequest(method, "http://"+o.host+"/", strings.NewReader(form.Encode()))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(o.subject, o.password)
		res := httptest.NewRecorder()
		o.ServeHTTP(res, req)
		if res.Code != expect {
			t.Fatalf("status %d want %d", res.Code, expect)
		}
		return res.Body.String()
	}
	if !strings.Contains(call("GET", "", "", 200), "example/cloud-pilot") {
		t.Fatal("missing pool")
	}
	call("POST", "http://example.invalid", "settings", 403)
	call("POST", "http://"+o.host, "settings", 303)
	call("POST", "http://"+o.host, "drain", 303)
	if !strings.Contains(call("GET", "", "", 200), "draining") {
		t.Fatal("missing state")
	}
	var n int
	if e = db.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action LIKE 'orca.ops.%'`, tenant).Scan(&n); e != nil || n != 2 {
		t.Fatal(e, n)
	}
	if e = o.publish(ctx, q); e != nil {
		t.Fatal(e)
	}
	o.pools = nil
	if !strings.Contains(call("GET", "", "", 200), "draining") {
		t.Fatal("missing remote report")
	}
	call("POST", "http://"+o.host, "pause", 303)
	if e = o.publish(ctx, q); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(call("GET", "", "", 200), "paused") {
		t.Fatal("remote pause not applied")
	}
	o.subject = "stranger"
	call("GET", "", "", 403)
}
