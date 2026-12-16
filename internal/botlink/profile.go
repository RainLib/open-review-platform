// Package botlink defines the scoped control protocol shared with private connectors.
package botlink

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type Profile struct {
	ID         uuid.UUID       `json:"id"`
	Tenant     uuid.UUID       `json:"tenant"`
	Provider   domain.Provider `json:"provider"`
	API        string          `json:"api"`
	Repository string          `json:"repository"`
	External   string          `json:"external"`
	Login      string          `json:"login"`
}
type Grant struct {
	Profile
	Key string `json:"key"`
}
type Policy struct {
	Issues   bool     `json:"issues"`
	Reviews  bool     `json:"reviews"`
	Commands []string `json:"commands"`
}
type Delivery struct {
	Status          int
	Outcome, Reason string
	Task, Run, Job  uuid.UUID
}
type Desired struct {
	Pending bool `json:"pending"`

	Ready bool `json:"ready"`
	Profile
	Policy
	Enabled    bool  `json:"enabled"`
	Revision   int   `json:"revision"`
	Generation int   `json:"generation"`
	Hook       int64 `json:"hook"`
}
type Receipt struct {
	Queued   int    `json:"queued"`
	Failed   int    `json:"failed"`
	Project  int64  `json:"project"`
	Branch   string `json:"branch"`
	Revision int    `json:"revision"`
	Hook     int64  `json:"hook"`
	Login    string `json:"login"`
	Result   string `json:"result"`
}

var Commands = []string{"review", "retry", "explain", "implement", "status", "cancel", "approve", "revise", "answer", "followup", "takeover", "analyze", "help"}
var ErrProfile = errors.New("invalid or unavailable bot profile")
var name = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,150}(\[bot\])?$`)

func (p Profile) Valid() bool {
	id, e := strconv.ParseUint(p.External, 10, 63)
	return p.Tenant != uuid.Nil && p.ID != uuid.Nil && e == nil && id > 0 && strconv.FormatUint(id, 10) == p.External && name.MatchString(p.Login) && strings.HasPrefix(p.API, "https://") &&
		(identity.RepositoryIdentity{Provider: p.Provider, APIBaseURL: p.API, Repository: p.Repository}).Valid() &&
		((p.Provider == domain.ProviderGitLab && strings.HasSuffix(p.API, "/api/v4") && strings.HasPrefix(p.Login, "project_"+p.External+"_bot_") && p.Login != "project_"+p.External+"_bot_") || (p.Provider == domain.ProviderGitHub && (p.API == "https://api.github.com" || strings.HasSuffix(p.API, "/api/v3")) && strings.HasSuffix(p.Login, "[bot]")))
}
func (p Policy) Valid() bool {
	seen := map[string]bool{}
	for _, c := range p.Commands {
		if !slices.Contains(Commands, c) || seen[c] {
			return false
		}
		seen[c] = true
	}
	return p.Commands != nil && (p.Issues || p.Reviews || len(p.Commands) > 0)
}
func (g Grant) Secret(generation int) string {
	h := hmac.New(sha256.New, []byte(g.Key))
	h.Write([]byte("hook/" + g.ID.String() + "/" + strconv.Itoa(generation)))
	return hex.EncodeToString(h.Sum(nil))
}
func Read(path string, dest any) error {
	f, e := os.Lstat(path)
	if e != nil || !f.Mode().IsRegular() || f.Mode().Perm()&0077 != 0 || f.Size() > 4<<20 {
		return ErrProfile
	}
	b, e := os.ReadFile(path)
	if e != nil || json.Unmarshal(b, dest) != nil {
		return ErrProfile
	}
	return nil
}
func Catalog() ([]Grant, error) {
	path := os.Getenv("OPEN_REVIEW_BOT_CATALOG")
	if path == "" {
		return []Grant{}, nil
	}
	var list []Grant
	if Read(path, &list) != nil {
		return nil, ErrProfile
	}
	ids := map[uuid.UUID]bool{}
	keys := map[string]bool{}
	for _, g := range list {
		if !g.Valid() || ids[g.ID] || keys[g.Key] || len(g.Key) < 32 || strings.ContainsAny(g.Key, " \t\r\n") {
			return nil, ErrProfile
		}
		ids[g.ID] = true
		keys[g.Key] = true
	}
	return list, nil
}

type Command struct {
	Delivery string    `json:"delivery,omitempty"`
	Action   string    `json:"action"`
	ID       uuid.UUID `json:"id"`
	Revision int       `json:"revision"`
	Policy   *Policy   `json:"policy"`
	Actor    string    `json:"actor"`
	Subject  string    `json:"subject"`
	Reason   string    `json:"reason"`
}
