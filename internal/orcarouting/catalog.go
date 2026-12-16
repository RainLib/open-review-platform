package orcarouting

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
)

type Route struct {
	domain.OrcaRouteScope
	store.OrcaBudget
	Endpoint  string `json:"endpoint"`
	SecretEnv string `json:"secret_env"`
}
type Catalog map[domain.OrcaRouteScope]*Route

func Load(file string) (Catalog, error) {
	if file == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var rows []Route
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 1<<20 || dec.Decode(&rows) != nil || dec.Decode(new(any)) != io.EOF || len(rows) == 0 {
		return nil, errors.New("invalid Orca route catalog")
	}
	routes := Catalog{}
	keys := map[string]bool{}
	accounts := map[string]store.OrcaBudget{}
	for i := range rows {
		r := &rows[i]
		if r.Tenant == uuid.Nil || r.Installation == uuid.Nil || !r.Provider.Valid() || r.Repository == "" || !strings.HasPrefix(r.APIBase, "https://") || r.Node != "" || r.Run != "" || r.Profile != "codex" && r.Profile != "claude" || routes[r.OrcaRouteScope] != nil || r.Account == "" || r.Limit < 1 || r.Tokens < 1 || r.Tokens > r.DailyTokens || r.Micros < 1 || r.Micros > r.DailyMicros || !strings.HasPrefix(r.SecretEnv, "AGENT_TASK_ADAPTER_SECRET_") {
			return nil, fmt.Errorf("invalid or duplicate Orca route %d", i)
		}
		if a, ok := accounts[r.Account]; ok && (a.Limit != r.Limit || a.DailyTokens != r.DailyTokens || a.DailyMicros != r.DailyMicros) {
			return nil, errors.New("inconsistent Orca account limits")
		}
		accounts[r.Account] = r.OrcaBudget
		identity, _ := json.Marshal(r.OrcaRouteScope)
		r.Binding = fmt.Sprintf("%x", sha256.Sum256(append(identity, []byte(r.Endpoint+"\n"+r.Account)...)))
		secret := os.Getenv(r.SecretEnv)
		if len(secret) < 32 || keys[secret] {
			return nil, errors.New("each Orca route needs a distinct scoped adapter secret")
		}
		keys[secret] = true
		routes[r.OrcaRouteScope] = r
	}
	return routes, nil
}
