package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type personalProfile struct {
	API       string `json:"api"`
	Workspace string `json:"workspace"`
	Token     string `json:"token"`
}
type personalTask struct {
	ID         uuid.UUID `json:"id"`
	Revision   int       `json:"revision"`
	Repository string    `json:"repository"`
	API        string    `json:"api_base_url"`
	Handoff    uuid.UUID `json:"handoff"`
	Transfer   string    `json:"transfer"`
}
type personalPage struct {
	Subject string         `json:"subject"`
	Tenant  uuid.UUID      `json:"tenant"`
	Tasks   []personalTask `json:"tasks"`
}

func loadPersonalProfile() (personalProfile, error) {
	var p personalProfile
	home, err := os.UserHomeDir()
	if err != nil {
		return p, err
	}
	path := filepath.Join(home, ".config", "openreview", "personal.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 32768 {
		return p, errors.New("configure ~/.config/openreview/personal.json (private file, mode 0600)")
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return p, errors.New("invalid personal profile")
	}
	if p.Token == "" {
		p.Token = os.Getenv("OPENREVIEW_USER_TOKEN")
	}
	return p, nil
}

func (p personalProfile) call(ctx context.Context, payload map[string]any) (json.RawMessage, error) {
	base, err := url.Parse(p.API)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && (base.Hostname() == "127.0.0.1" || base.Hostname() == "::1"))) ||
		!regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,99}$").MatchString(p.Workspace) || p.Token == "" || strings.ContainsAny(p.Token, " \t\r\n") {
		return nil, errors.New("invalid personal API, workspace or user login")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base.JoinPath("v1", "tenants", p.Workspace, "personal-orca").String(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.Token)
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("personal API unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("personal API returned %d; refresh task and verify membership", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || !json.Valid(out) {
		return nil, errors.New("invalid response")
	}
	return out, nil
}

func gitValue(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_OPTIONAL_LOCKS=0"}
	raw, err := cmd.Output()
	if err != nil {
		return "", errors.New("run from your personal worktree on a named branch")
	}
	return strings.TrimSpace(string(raw)), nil
}

func matchesRemote(t personalTask, remote string) bool {
	api, e := url.Parse(t.API)
	if e != nil || api.Host == "" {
		return false
	}
	if strings.HasPrefix(remote, "git@") {
		h, r, ok := strings.Cut(remote[4:], ":")
		if !ok {
			return false
		}
		remote = "ssh://git@" + h + "/" + r
	}
	u, e := url.Parse(remote)
	if e != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "ssh") {
		return false
	}
	host := api.Host
	if host == "api.github.com" {
		host = "github.com"
	}
	prefix := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(api.Path, "/"), "/api/v3"), "/api/v4")
	return strings.EqualFold(host, u.Host) && strings.TrimSuffix(u.Path, ".git") == prefix+"/"+t.Repository
}

func personal(ctx context.Context, p personalProfile, args []string) (json.RawMessage, error) {
	usage := errors.New("personal list [offset] | show TASK | request TASK REVISION | bind TASK | report TASK")
	if len(args) < 1 {
		return nil, usage
	}
	if args[0] == "list" {
		offset := 0
		if len(args) > 2 {
			return nil, usage
		}
		if len(args) == 2 {
			n, e := strconv.Atoi(args[1])
			if e != nil || n < 0 {
				return nil, usage
			}
			offset = n
		}
		return p.call(ctx, map[string]any{"action": "list", "offset": offset})
	}
	if len(args) < 2 {
		return nil, usage
	}
	id, err := uuid.Parse(args[1])
	if err != nil || id == uuid.Nil {
		return nil, usage
	}
	if args[0] == "request" && len(args) == 3 {
		rev, e := strconv.Atoi(args[2])
		if e != nil || rev < 1 {
			return nil, usage
		}
		key := uuid.NewSHA1(uuid.NameSpaceURL, []byte(p.API+"/"+p.Workspace+"/"+id.String()+"/"+args[2]))
		return p.call(ctx, map[string]any{"action": "request", "task": id, "revision": rev, "request": key})
	}
	if len(args) != 2 || (args[0] != "show" && args[0] != "bind" && args[0] != "report") {
		return nil, usage
	}
	raw, err := p.call(ctx, map[string]any{"action": "list", "task": id})
	if err != nil {
		return nil, err
	}
	var page personalPage
	if json.Unmarshal(raw, &page) != nil || page.Subject == "" || page.Tenant == uuid.Nil || len(page.Tasks) != 1 || page.Tasks[0].ID != id {
		return nil, errors.New("task not available to this identity")
	}
	if args[0] == "show" {
		return raw, nil
	}
	t := page.Tasks[0]
	if t.Transfer != "ready" || t.Handoff == uuid.Nil {
		return nil, errors.New("wait for administrator confirmation and reconciliation")
	}
	root, err := gitValue(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	remote, err := gitValue(ctx, "remote", "get-url", "origin")
	if err != nil || !matchesRemote(t, remote) {
		return nil, errors.New("origin does not match the approved repository")
	}
	branch, err := gitValue(ctx, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	head, err := gitValue(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{page.Tenant.String(), page.Subject, t.Handoff.String(), root, branch}, "\x00"))))
	return p.call(ctx, map[string]any{"action": args[0], "task": id, "revision": t.Revision, "handoff": t.Handoff, "workspace": fingerprint, "branch": branch, "head": head})
}
