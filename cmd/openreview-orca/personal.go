package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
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
	Pending   bool      `json:"pending,omitempty"`
	Device    string    `json:"device,omitempty"`
	Label     string    `json:"label,omitempty"`
	Subject   string    `json:"subject,omitempty"`
	Tenant    uuid.UUID `json:"tenant,omitempty"`
	API       string    `json:"api"`
	Workspace string    `json:"workspace"`
	Token     string    `json:"token"`
}
type personalTask struct {
	LiveRepository  bool      `json:"live_repository"`
	LiveWorker      bool      `json:"live_worker"`
	WorkerAvailable bool      `json:"worker_available"`
	WorkerAttempt   uuid.UUID `json:"worker_attempt"`
	LiveSelection   string    `json:"live_selection"`
	LiveSession     uuid.UUID `json:"live_session"`
	LiveVersion     int64     `json:"live_version"`

	Base           string    `json:"base_sha"`
	SyncAvailable  bool      `json:"sync_available"`
	Provider       string    `json:"provider"`
	BaseRef        string    `json:"base_ref"`
	Branch         string    `json:"branch"`
	Head           string    `json:"head_sha"`
	Decision       string    `json:"decision"`
	CloudRequested string    `json:"cloud_requested_at"`
	Receipt        string    `json:"receipt"`
	Mirror         string    `json:"mirror"`
	ID             uuid.UUID `json:"id"`
	Revision       int       `json:"revision"`
	Repository     string    `json:"repository"`
	API            string    `json:"api_base_url"`
	Handoff        uuid.UUID `json:"handoff"`
	Transfer       string    `json:"transfer"`
}
type personalPage struct {
	Subject string         `json:"subject"`
	Tenant  uuid.UUID      `json:"tenant"`
	Tasks   []personalTask `json:"tasks"`
}

func loadPersonalProfile() (personalProfile, error) {
	var p personalProfile
	if os.Getenv("OPENREVIEW_DESKTOP") == "1" {
		d, e := readDesktop()
		if e != nil {
			return p, e
		}
		if expected, ok := os.LookupEnv("OPENREVIEW_EXPECT_DEVICE"); ok && expected != d.Active {
			return p, errDevice
		}
		if d.Active != "" {
			return d.Profiles[d.Active], nil
		}
	}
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

func validPersonalEndpoint(base *url.URL, workspace string) bool {
	return !(base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && (base.Hostname() == "127.0.0.1" || base.Hostname() == "::1"))) ||
		!regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,99}$").MatchString(workspace) || base.Opaque != "" || base.ForceQuery)
}

func (p personalProfile) call(ctx context.Context, payload map[string]any) (json.RawMessage, error) {
	base, err := url.Parse(p.API)
	if err != nil || !validPersonalEndpoint(base, p.Workspace) || p.Token == "" || strings.ContainsAny(p.Token, " \t\r\n") {
		return nil, errors.New("invalid personal API, workspace or user login")
	}
	if p.Subject != "" {
		payload["expected_subject"] = p.Subject
		payload["expected_tenant"] = p.Tenant
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := base.JoinPath("v1", "tenants", p.Workspace, "personal-orca")
	limit := int64(1 << 20)
	if payload["action"] == "handback" && len(raw) > 320<<10 {
		endpoint = endpoint.JoinPath("handback")
	}
	if x, ok := payload["live"].(*worktreesync.LiveRequest); ok && x.Repository {
		endpoint = endpoint.JoinPath("repository")
		limit = worktreesync.RepoBody
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.Device != "" {
		req.Header.Set("X-OpenReview-Device", p.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+p.Token)
	}
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errOffline
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == 429 || resp.StatusCode == 408 {
		return nil, fmt.Errorf("HTTP %d: %w", resp.StatusCode, errOffline)
	}
	if resp.StatusCode == 422 {
		var detail struct{ Error string }
		if json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&detail) == nil {
			switch detail.Error {
			case "plan_budget":
				return nil, errors.New("handback cannot fit the existing plan. Shorten the plan and retry")
			case "execution_scope":
				return nil, errors.New("handback exceeds execution limits. Refresh personal preflight")
			}
		}
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("personal API returned %d; refresh task and verify membership", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, limit))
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
	return worktreesync.SameRemote(t.API, t.Repository, remote)
}

func personal(ctx context.Context, p personalProfile, args []string) (json.RawMessage, error) {
	usage := errors.New("personal preflight TASK | watch TASK (--repo [--worker] | --files PATHS) [--side cloud --session UUID] | watch-review TASK --conflict DIGEST | watch-stop TASK --session UUID | watch-abort TASK --session UUID [--discard] | list [offset] | show TASK | request TASK REVISION | bind TASK | report TASK | handback TASK --confirm HEAD [--include-worktree] | draft TASK --confirm HEAD")
	if len(args) < 1 {
		return nil, usage
	}
	if args[0] == "list" {
		offset := 0
		var focus []string
		var search string
		if len(args) == 5 && args[2] == "--filter" {
			if args[3] != "" {
				focus = strings.Split(args[3], ",")
			}
			search = args[4]
		} else if len(args) > 2 {
			return nil, usage
		}
		if len(args) >= 2 {
			n, e := strconv.Atoi(args[1])
			if e != nil || n < 0 {
				return nil, usage
			}
			offset = n
		}
		return p.call(ctx, map[string]any{"action": "list", "offset": offset, "focus": focus, "search": search})
	}
	if len(args) < 2 {
		return nil, usage
	}
	id, err := uuid.Parse(args[1])
	if err != nil || id == uuid.Nil {
		return nil, usage
	}
	if args[0] == "claim" && len(args) == 4 {
		raw, e := p.call(ctx, map[string]any{"action": "list", "task": id})
		var page personalPage
		if e != nil || json.Unmarshal(raw, &page) != nil || len(page.Tasks) != 1 || page.Tasks[0].ID != id || page.Subject == "" || page.Tenant == uuid.Nil || fmt.Sprint(page.Tasks[0].Revision) != args[2] || personalKey(page.Subject, page.Tenant, id, args[2]) != args[3] {
			return nil, errors.New("refresh the personal inbox before claiming")
		}
		p.Subject = page.Subject
		p.Tenant = page.Tenant
		return personal(ctx, p, []string{"request", id.String(), args[2]})
	}
	if args[0] == "request" && len(args) == 3 {
		rev, e := strconv.Atoi(args[2])
		if e != nil || rev < 1 {
			return nil, usage
		}
		key := uuid.NewSHA1(uuid.NameSpaceURL, []byte(p.API+"/"+p.Workspace+"/"+id.String()+"/"+args[2]))
		return p.call(ctx, map[string]any{"action": "request", "task": id, "revision": rev, "request": key})
	}
	draft := len(args) == 4 && args[0] == "draft" && args[2] == "--confirm"
	include := len(args) == 5 && args[4] == "--include-worktree"
	handback := (len(args) == 4 || include) && args[0] == "handback" && args[2] == "--confirm"
	if !(len(args) == 2 && args[0] == "preflight") && args[0] != "diff" && args[0] != "inspect" && args[0] != "watch" && args[0] != "watch-stop" && args[0] != "watch-abort" && args[0] != "watch-review" && !draft && !handback && (len(args) != 2 || (args[0] != "show" && args[0] != "bind" && args[0] != "report")) {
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
	if expected := os.Getenv("OPENREVIEW_EXPECT_TASK"); os.Getenv("OPENREVIEW_DESKTOP") == "1" && expected != "" && expected != personalKey(page.Subject, page.Tenant, id, strconv.Itoa(page.Tasks[0].Revision)) {
		return nil, errDevice
	}
	if args[0] == "show" {
		return raw, nil
	}
	t := page.Tasks[0]
	if expected, ok := os.LookupEnv("OPENREVIEW_EXPECT_SESSION"); ok && os.Getenv("OPENREVIEW_DESKTOP") == "1" && expected != t.LiveSession.String() {
		return nil, errDevice
	}
	workerMode := t.LiveWorker || t.WorkerAvailable && (args[0] == "watch" || args[0] == "diff" || args[0] == "preflight")
	if args[0] != "inspect" && !workerMode && (t.Transfer != "ready" || t.Handoff == uuid.Nil) {
		return nil, errors.New("wait for administrator confirmation and reconciliation")
	}
	if args[0] == "watch-review" {
		if len(args) != 4 || args[2] != "--conflict" || !t.LiveRepository || t.LiveSession == uuid.Nil {
			return nil, usage
		}
		p.Subject, p.Tenant = page.Subject, page.Tenant
		return p.call(ctx, map[string]any{"task": id, "revision": t.Revision, "attempt": t.WorkerAttempt, "handoff": t.Handoff, "action": "watch_review", "request": t.LiveSession, "live": &worktreesync.LiveRequest{Repository: true, Worker: t.LiveWorker, Side: "personal", Resolve: args[3]}})
	}
	stopping := args[0] == "watch-stop"
	if stopping || args[0] == "watch-abort" {
		abort := !stopping
		if t.LiveSession == uuid.Nil || len(args) < 4 || args[2] != "--session" || args[3] != t.LiveSession.String() {
			return nil, errors.New("confirm the current session UUID")
		}
		p.Subject, p.Tenant = page.Subject, page.Tenant
		if abort {
			if !t.LiveWorker && (len(args) != 5 || args[4] != "--discard") || t.LiveWorker && len(args) != 4 {
				return nil, errors.New("personal abort requires --session UUID --discard")
			}
			return p.call(ctx, map[string]any{"task": id, "revision": t.Revision, "handoff": t.Handoff, "attempt": t.WorkerAttempt, "action": "watch_abort", "request": t.LiveSession, "live": &worktreesync.LiveRequest{Repository: t.LiveRepository, Worker: t.LiveWorker, Side: "personal", Version: t.LiveVersion, Discard: true}})
		}
		if len(args) != 4 {
			return nil, usage
		}
	}
	if t.LiveSession != uuid.Nil && args[0] != "watch" && !stopping && args[0] != "inspect" && args[0] != "diff" {
		return nil, errors.New("stop the live session before reporting, drafting or handing back")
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
	if expected := os.Getenv("OPENREVIEW_EXPECT_HEAD"); os.Getenv("OPENREVIEW_DESKTOP") == "1" && expected != "" && expected != head {
		return nil, errDevice
	}
	if args[0] == "inspect" {
		if len(args) != 2 {
			return nil, usage
		}
		return json.Marshal(map[string]string{"branch": branch, "head": head, "root": root})
	}
	if expected := os.Getenv("OPENREVIEW_EXPECT_BRANCH"); os.Getenv("OPENREVIEW_DESKTOP") == "1" && expected != "" && expected != branch {
		return nil, errDevice
	}
	var limits worktreesync.Limits
	if args[0] == "preflight" || handback {
		data, e := p.call(ctx, map[string]any{"action": "limits", "task": id, "revision": t.Revision})
		if e != nil {
			return nil, e
		}
		if json.Unmarshal(data, &limits) != nil || limits.Files <= 0 || limits.Bytes <= 0 {
			return nil, errors.New("execution limits unavailable")
		}
	}
	if args[0] == "preflight" {
		if (!workerMode && branch != t.Branch) || branch == t.BaseRef || strings.HasPrefix(branch, "agent/") {
			return nil, usage
		}
		repo := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, Base: t.Base}
		report, e := repo.WithLimits(ctx, limits)
		if e != nil {
			return nil, e
		}
		return json.Marshal(report)
	}
	if args[0] == "diff" {
		if len(args) != 3 || (!workerMode && branch != t.Branch) || branch == t.BaseRef || strings.HasPrefix(branch, "agent/") {
			return nil, usage
		}
		n, e := strconv.Atoi(args[2])
		if e != nil {
			return nil, usage
		}
		repo := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, Base: t.Base}
		preview, e := repo.Preview(ctx, n)
		if e != nil {
			return nil, e
		}
		return json.Marshal(preview)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{page.Tenant.String(), page.Subject, t.Handoff.String(), root, branch}, "\x00"))))
	if stopping {
		if !t.LiveWorker {
			return stopPersonal(ctx, p, t, worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, fingerprint)
		}
		if head != t.Base {
			return nil, errors.New("return to the original collaboration branch")
		}
		repo := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, Base: t.Base}
		files, e := repo.Scan(ctx)
		if e != nil {
			return nil, e
		}
		p.Subject, p.Tenant = page.Subject, page.Tenant
		return p.call(ctx, map[string]any{"task": id, "revision": t.Revision, "workspace": fingerprint, "request": t.LiveSession, "action": "watch_stop", "attempt": t.WorkerAttempt, "live": &worktreesync.LiveRequest{Side: "personal", Worker: true, Repository: true, Version: t.LiveVersion, Confirm: worktreesync.RepoDigest(files)}})
	}
	if args[0] == "watch" {
		p.Subject, p.Tenant = page.Subject, page.Tenant
		return watchPersonal(ctx, p, t, worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, fingerprint, args[2:])
	}
	var snapshot *worktreesync.Snapshot
	if handback {
		status, e := gitValue(ctx, "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=none")
		if e != nil || !t.SyncAvailable || !include && status != "" || args[3] != head || t.Head != head || t.Branch != branch || t.Mirror != "matched" || t.Receipt != "report" || t.Decision != "" {
			return nil, errors.New("handback requires the matching snapshot-capable mirror report and clean checkout. Use --include-worktree for tracked changes only")
		}
		if include {
			untracked, e := gitValue(ctx, "ls-files", "--others", "--exclude-standard", "--full-name", ":/")
			unmerged, err := gitValue(ctx, "ls-files", "--unmerged", ":/")
			if e != nil || err != nil || untracked != "" || unmerged != "" {
				return nil, errors.New("stage intended new sources and resolve outstanding conflicts before handback")
			}
		}
		snapshot, e = worktreesync.Capture(ctx, root, t.Base, head, include)
		if e != nil {
			return nil, e
		}
		if e = limits.Check(snapshot.Paths()); e != nil {
			return nil, e
		}
		tree := worktreesync.RepoTree{WatchTree: worktreesync.WatchTree{Dir: root, API: t.API, Repository: t.Repository, Head: head, Branch: branch}, Base: t.Base}
		info, e := tree.WithLimits(ctx, limits)
		if e != nil {
			return nil, e
		}
		if len(info.Issues) > 0 {
			return nil, errors.New("handback preflight: " + info.Issues[0])
		}
		again, e := gitValue(ctx, "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=none")
		check, ce := gitValue(ctx, "rev-parse", "HEAD")
		ref, re := gitValue(ctx, "symbolic-ref", "--short", "HEAD")
		if e != nil || ce != nil || re != nil || check != head || ref != branch || again != status {
			return nil, errors.New("worktree changed while preparing snapshot")
		}
		if include {
			repeat, err := worktreesync.Capture(ctx, root, t.Base, head, true)
			if err != nil || repeat.Digest() != snapshot.Digest() {
				return nil, errors.New("worktree changed while preparing snapshot")
			}
		}
		p.Subject, p.Tenant = page.Subject, page.Tenant
	}
	if draft {
		return draftRequest(t, branch, head, args[3], forgeClient(ctx))
	}

	payload := map[string]any{"action": args[0], "task": id, "revision": t.Revision, "handoff": t.Handoff, "workspace": fingerprint, "branch": branch, "head": head}
	if snapshot != nil {
		payload["snapshot"] = snapshot
	}
	return p.call(ctx, payload)
}

func personalKey(subject string, tenant, id uuid.UUID, revision string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{subject, tenant.String(), id.String(), revision}, "\x00"))))
}
