package credentials

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/httpguard"
	"github.com/google/uuid"
)

type botStore interface {
	BotCredential(context.Context, uuid.UUID, domain.ReviewJob) (botlink.Profile, error)
}
type BotIdentity struct {
	botlink.Profile
	AppID          string `json:"app_id"`
	PrivateKeyFile string `json:"private_key_file"`
	Token          string `json:"token"`
}

// Workers re-read the exact private mapping and verify the publishing principal.
// No fallback to personal OAuth, global PATs or another installation.
func BotToken(ctx context.Context, p botlink.Profile, client *http.Client) (string, error) {
	var list []BotIdentity
	if !p.Valid() || botlink.Read(os.Getenv("OPEN_REVIEW_BOT_IDENTITIES"), &list) != nil {
		return "", botlink.ErrProfile
	}
	var found *BotIdentity
	for i := range list {
		if list[i].ID == p.ID {
			if found != nil || list[i].Profile != p {
				return "", botlink.ErrProfile
			}
			found = &list[i]
		}
	}
	if found == nil {
		return "", botlink.ErrProfile
	}
	return verifiedToken(ctx, found, client)
}
func verifiedToken(ctx context.Context, found *BotIdentity, client *http.Client) (string, error) {
	p := found.Profile
	if p.Provider == domain.ProviderGitHub {
		if found.Token != "" {
			return "", botlink.ErrProfile
		}
		b, e := NewGitHubAppBrokerFromFile(found.AppID, found.PrivateKeyFile, p.API)
		if e != nil {
			return "", botlink.ErrProfile
		}
		if client != nil {
			b.client = client
		}
		cfg, e := b.Configuration(ctx)
		if e != nil || cfg.Slug+"[bot]" != p.Login {
			return "", botlink.ErrProfile
		}
		return b.InstallationToken(ctx, p.External)
	}
	if found.Token == "" || found.PrivateKeyFile != "" || found.AppID != "" {
		return "", botlink.ErrProfile
	}
	req, e := http.NewRequestWithContext(ctx, "GET", p.API+"/user", nil)
	if e != nil {
		return "", botlink.ErrProfile
	}
	req.Header.Set("PRIVATE-TOKEN", found.Token)
	resp, e := httpguard.NoRedirects(client, 10*time.Second).Do(req)
	if e != nil {
		return "", botlink.ErrProfile
	}
	defer resp.Body.Close()
	var actor struct {
		Username string
		State    string
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&actor) != nil || actor.Username != p.Login || actor.State != "active" {
		return "", botlink.ErrProfile
	}
	return found.Token, nil
}
func (r *ProviderResolver) managedToken(ctx context.Context, job domain.ReviewJob) (string, error) {
	db, ok := r.OAuthStore.(botStore)
	id, e := uuid.Parse(strings.TrimPrefix(job.CredentialRef, "bot:"))
	if !ok || e != nil {
		return "", botlink.ErrProfile
	}
	p, e := db.BotCredential(ctx, id, job)
	if e != nil {
		return "", botlink.ErrProfile
	}
	return BotToken(ctx, p, nil)
}

// ResolveMerge is deliberately separate from Resolve. Only the merge worker
// receives this operator-owned file. No ordinary bot identity is a fallback.
func (r *ProviderResolver) ResolveMerge(ctx context.Context, job domain.ReviewJob) (string, error) {
	db, ok := r.OAuthStore.(botStore)
	if !ok || job.InstallationID == uuid.Nil || job.CredentialRef != "bot:"+job.InstallationID.String() {
		return "", botlink.ErrProfile
	}
	scope, e := db.BotCredential(ctx, job.InstallationID, job)
	if e != nil {
		return "", e
	}
	path := os.Getenv("OPEN_REVIEW_BOT_MERGE_IDENTITIES")
	return mergeToken(ctx, path, scope, nil)
}
func mergeToken(ctx context.Context, path string, scope botlink.Profile, client *http.Client) (string, error) {
	var list []BotIdentity
	if !scope.Valid() || botlink.Read(path, &list) != nil {
		return "", botlink.ErrProfile
	}
	var found *BotIdentity
	for i := range list {
		m := &list[i]
		if m.ID != scope.ID {
			continue
		}
		if found != nil || !m.Valid() || m.Tenant != scope.Tenant || m.Provider != scope.Provider || m.API != scope.API || m.Repository != scope.Repository || strings.EqualFold(m.Login, scope.Login) {
			return "", botlink.ErrProfile
		}
		if (m.Provider == domain.ProviderGitLab) != (m.External == scope.External) {
			return "", botlink.ErrProfile
		}
		found = m
	}
	if found == nil {
		return "", botlink.ErrProfile
	}
	return verifiedToken(ctx, found, client)
}
