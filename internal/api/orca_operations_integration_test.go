package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestOperationsHTTPIsolation(t *testing.T) {
	ctx := t.Context()
	dsn := isolatedIssueLabelDatabase(t)
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	a, b := uuid.New(), uuid.New()
	for slug, id := range map[string]uuid.UUID{"east": a, "west": b} {
		if _, err = db.Exec(ctx, "INSERT INTO tenants(id,slug,name) VALUES($1,$2,$2)", id, slug); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(ctx, "INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'operator','owner',true)", id); err != nil {
			t.Fatal(err)
		}
	}
	request := func(auth fixedAuthenticator, slug, query, body string, want int) string {
		t.Helper()
		mux := http.NewServeMux()
		New(database, auth, "", "").Register(mux)
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "/v1/tenants/"+slug+"/orca-operations"+query, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %d: %s", query, rec.Code, rec.Body)
		}
		if want == 200 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cached")
		}
		return rec.Body.String()
	}
	auth := fixedAuthenticator{}
	request(fixedAuthenticator{err: errors.New("not signed in")}, "east", "?section=events", "", 401)
	request(auth, "east", "?section=quota", "", 400)
	request(auth, "east", "?section=events&task=invalid", "", 400)
	for _, section := range []string{"health", "events", "plans", "skills", "threads", "routes"} {
		request(auth, "east", "?section="+section, "", 200)
	}
	body := `{"action":"quota","attempts":7,"turns":4,"daily":125,"reason":"test","paused":true}`
	request(auth, "east", "", body, 200)
	request(auth, "east", "", body, 409)
	request(auth, "east", "", `{"action":"quota","revision":1,"daily":5,"reason":"partial"}`, 422)
	if !strings.Contains(request(auth, "east", "?section=health", "", 200), `"daily":125`) {
		t.Fatal("quota not reflected")
	}
	if strings.Contains(request(auth, "west", "?section=health", "", 200), `"daily":125`) {
		t.Fatal("leaked quota")
	}
	if strings.Contains(request(auth, "west", "?section=events", "", 200), "quota") {
		t.Fatal("leaked audit")
	}
	if _, err = db.Exec(ctx, "UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='operator' WHERE tenant_id=$1", a); err != nil {
		t.Fatal(err)
	}
	request(auth, "east", "?section=events", "", 403)
	request(auth, "east", "", body, 403)
}
