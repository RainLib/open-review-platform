package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/RainLib/open-review-platform/internal/botconnector"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/google/uuid"
)

func TestBotCatalogReload(t *testing.T) {
	var reg registry
	file := t.TempDir() + "/config.json"
	grant := botlink.Grant{Profile: botlink.Profile{ID: uuid.New(), Tenant: uuid.New(), Provider: "gitlab", External: "7", Login: "project_7_bot_fixture", API: "https://git.invalid/root/api/v4", Repository: "group/repo"}, Key: uuid.NewString()}
	cfg := botconnector.Config{Grant: grant, Control: "https://app.invalid", Callback: "https://gate.invalid"}
	path := "/hooks/" + grant.ID.String()
	write := func(list ...botconnector.Config) error {
		b, e := json.Marshal(list)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(file, b, 0600); e != nil {
			t.Fatal(e)
		}
		return reg.reload(file)
	}
	if write(cfg) != nil || reg.routes[path] == nil {
		t.Fatal("no local route")
	}
	first := reg.routes[path]
	if write(cfg) != nil || reg.routes[path] != first {
		t.Fatal("lost healthy connector on reload")
	}
	cfg.Key = uuid.NewString()
	if write(cfg) != nil || reg.routes[path] == first {
		t.Fatal("credential change ignored")
	}
	if write(cfg, cfg) == nil {
		t.Fatal("duplicate connector")
	}
	w := httptest.NewRecorder()
	reg.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
	if w.Code != 404 {
		t.Fatal("invalid configuration retained stale route")
	}
	cfg.Control = "http://example.invalid"
	if write(cfg) == nil {
		t.Fatal("untrusted endpoint")
	}
}
