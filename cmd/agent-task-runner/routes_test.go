package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcarouting"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

func TestRouteCatalogIsolation(t *testing.T) {
	t.Setenv("AGENT_TASK_ADAPTER_SECRET_A", strings.Repeat("x", 36))
	t.Setenv("AGENT_TASK_ADAPTER_SECRET_B", strings.Repeat("y", 36))
	t.Setenv("AGENT_TASK_CALLBACK_URL", "https://control.invalid/events")
	a := orcarouting.Route{OrcaRouteScope: domain.OrcaRouteScope{Tenant: uuid.New(), Installation: uuid.New(), Profile: "codex", Provider: "github", Repository: "team/a", APIBase: "https://api.github.com"}, OrcaBudget: store.OrcaBudget{Account: "team", Limit: 2, DailyMicros: 10, DailyTokens: 100, Tokens: 20, Micros: 2}, SecretEnv: "AGENT_TASK_ADAPTER_SECRET_A", Endpoint: "https://one.invalid"}
	b := a
	b.Repository = "team/b"
	b.Endpoint = "https://two.invalid"
	b.SecretEnv = "AGENT_TASK_ADAPTER_SECRET_B"
	path := filepath.Join(t.TempDir(), "routes.json")
	write := func() {
		raw, e := json.Marshal([]orcarouting.Route{a, b})
		if e != nil || os.WriteFile(path, raw, 0600) != nil {
			t.Fatal(e)
		}
	}
	write()
	routes, e := loadRoutes(path)
	if e != nil {
		t.Fatal(e)
	}
	ra, rb := routes.lookup(a.OrcaRouteScope, ""), routes.lookup(b.OrcaRouteScope, "")
	if ra == nil || rb == nil || ra.client == rb.client || routes.lookup(a.OrcaRouteScope, rb.Binding) != nil {
		t.Fatal("crossed endpoints")
	}
	scope := a.OrcaRouteScope
	scope.Tenant = uuid.New()
	if routes.lookup(scope, "") != nil {
		t.Fatal("tenant fallback")
	}
	b.Limit++
	write()
	if _, e = loadRoutes(path); e == nil {
		t.Fatal("inconsistent shared budget")
	}
}
