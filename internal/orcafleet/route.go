package orcafleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const candidateFile = ".openreview-candidate.patch"

// Route is deployment-owned. Both processes hash the entire binding before
// accepting any work. No part of a provider comment can select the runtime.
type Route struct {
	Repository
	Installation string `json:"installation_id"`
	Environment  string `json:"environment"`
	Run          string `json:"run_id"`
	Coordinator  string `json:"coordinator"`
	OrcaRepo     string `json:"orca_repository_id"`
	WorktreeRoot string `json:"worktree_root"`
	Agent        string `json:"agent"`
	Model        string `json:"model"`
	Verifier     string `json:"verification_profile_sha256"`
}

var runID = regexp.MustCompile("^run_[A-Za-z0-9_-]{1,128}$")
var modelID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")
var profileHash = regexp.MustCompile("^[0-9a-f]{64}$")

func (r Route) valid() bool {
	id, err := uuid.Parse(r.Installation)
	return err == nil && id != uuid.Nil && id.String() == r.Installation && r.Repository.valid() && strings.HasPrefix(r.APIBase, "https://") &&
		opaqueID.MatchString(r.Environment) && runID.MatchString(r.Run) && len(r.Coordinator) > 0 && len(r.Coordinator) < 512 && !strings.HasPrefix(r.Coordinator, "-") && !strings.ContainsAny(r.Coordinator, " \t\n\r\x00") &&
		opaqueID.MatchString(r.OrcaRepo) && filepath.IsAbs(r.WorktreeRoot) && r.WorktreeRoot != "/" && filepath.Clean(r.WorktreeRoot) == r.WorktreeRoot &&
		(r.Agent == "codex" || r.Agent == "claude") && modelID.MatchString(r.Model) && profileHash.MatchString(r.Verifier)
}

func (r Route) hash() string { raw, _ := json.Marshal(r); return digest(raw) }
func (r Route) workspace(t Ticket) string {
	return r.OrcaRepo + "::" + filepath.Join(r.WorktreeRoot, worktreeName(t))
}
func (r Route) issue(number int) string {
	base := strings.TrimSuffix(r.APIBase, "/api/v3")
	if r.Provider == "gitlab" {
		return fmt.Sprintf("%s/%s/-/issues/%d", strings.TrimSuffix(base, "/api/v4"), r.Name, number)
	}
	if base == "https://api.github.com" {
		base = "https://github.com"
	}
	return fmt.Sprintf("%s/%s/issues/%d", base, r.Name, number)
}
func (r Route) remote() string {
	u, _ := url.Parse(r.APIBase)
	host := u.Hostname()
	if host == "api.github.com" {
		host = "github.com"
	}
	return host + "/" + r.Name
}

func OpenQueue(root, file string) (*Queue, error) {
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(root) || root != canonical || privateDirectory(root) != nil {
		return nil, fmt.Errorf("private canonical Orca exchange directory required")
	}
	info, e := os.Lstat(file)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("private Orca route file required")
	}
	var r Route
	if !filepath.IsAbs(file) {
		return nil, fmt.Errorf("absolute route file required")
	}
	if readJSON(file, 16384, &r) != nil || !r.valid() {
		var f Fleet
		if readJSON(file, 256<<10, &f) == nil {
			return newFleet(root, f)
		}
		return nil, fmt.Errorf("invalid Orca route file")
	}
	return &Queue{root: root, route: r}, nil
}

func (q *Queue) Route() Route { return q.route }
func (q *Queue) enabled() bool {
	if q.parent != "" && exists(q.parent, "paused") {
		return false
	}
	_, err := os.Lstat(filepath.Join(q.root, "paused"))
	return errors.Is(err, os.ErrNotExist)
}
func (q *Queue) Pause() error {
	err := publish(q.root, "paused", time.Now().UTC())
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}
func (q *Queue) Resume() error {
	if err := os.Remove(filepath.Join(q.root, "drain")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	err := os.Remove(filepath.Join(q.root, "paused"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type pulse struct {
	SyncCapable bool `json:"worktree_sync,omitempty"`
	RouteSHA    string
	At          time.Time
}

func (q *Queue) Ready() error {
	return q.ReadyForRun("")
}
func (q *Queue) ReadyForRun(run string) error {
	return q.ReadyForTarget(run, "")
}

// ReadyForTarget runs the same placement checks as reservation, without
// consuming capacity. A retry pin must identify both the node and its Run.
func (q *Queue) ReadyForTarget(run, node string) error {
	if node != "" && (run == "" || !nodeID.MatchString(node)) {
		return errors.New("invalid Orca target")
	}
	if q.fleet != nil {
		_, err := q.choose(Ticket{Run: run, RequiredNode: node}, nil)
		return err
	}
	if node != "" && (q.node == nil || q.node.Name != node) || run != "" && q.route.Run != run {
		return errors.New("Orca Run unavailable")
	}
	var p pulse
	if !q.enabled() || readJSON(filepath.Join(q.root, "bridge.json"), 1024, &p) != nil || p.RouteSHA != q.route.hash() || time.Since(p.At) < 0 || time.Since(p.At) > 30*time.Second {
		return fmt.Errorf("Orca route paused, mismatched or offline")
	}
	return nil
}

// Register records a verified identity only. Capacity also requires a live Serve heartbeat.
func (c *Client) Register(ctx context.Context, q *Queue) error {
	if q.fleet != nil {
		return errors.New("select a node")
	}
	if err := c.Preflight(ctx, q.route); err != nil {
		return err
	}
	return replaceJSON(q.root, "registered.json", pulse{RouteSHA: q.route.hash(), At: time.Now().UTC()})
}

func (q *Queue) heartbeat() error { return q.beat(false) }
func (q *Queue) beat(sync bool) error {
	return replaceJSON(q.root, "bridge.json", pulse{RouteSHA: q.route.hash(), At: time.Now().UTC(), SyncCapable: sync})
}
func (c *Client) heartbeat(ctx context.Context, q *Queue) error {
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return q.beat(worktreesync.RepositoryReady(check, c.SyncRepository, q.route.APIBase, q.route.Name))
}
func (q *Queue) syncReady() bool {
	var p pulse
	return readJSON(filepath.Join(q.root, "bridge.json"), 1024, &p) == nil && p.RouteSHA == q.route.hash() && p.SyncCapable && time.Since(p.At) >= 0 && time.Since(p.At) <= 30*time.Second
}
func replaceJSON(root, name string, value any) error {
	f, err := os.CreateTemp(root, ".pulse-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(root, name))
}

func (c *Client) Preflight(ctx context.Context, r Route) error {
	if !r.valid() || c.selectedEnvironment() != r.Environment {
		return fmt.Errorf("invalid route")
	}
	var run struct {
		Run struct {
			ID          string
			Coordinator string `json:"coordinator_handle"`
		}
	}
	if err := c.call(ctx, "", []string{"orchestration", "run-show", "--id", r.Run, "--environment", r.Environment, "--full", "--json"}, &run); err != nil || run.Run.ID != r.Run || run.Run.Coordinator != r.Coordinator {
		return fmt.Errorf("Orca Run coordinator not confirmed")
	}
	var repos struct {
		Repos []struct {
			ID, Kind          string
			GitRemoteIdentity struct{ CanonicalKey string }
		}
	}
	if err := c.call(ctx, "", []string{"repo", "list", "--environment", r.Environment, "--json"}, &repos); err != nil {
		return err
	}
	for _, repo := range repos.Repos {
		if repo.ID == r.OrcaRepo && repo.Kind == "git" && repo.GitRemoteIdentity.CanonicalKey == r.remote() {
			return nil
		}
	}
	return fmt.Errorf("Orca repository identity not confirmed")
}

func (r Route) reference(t Ticket) string {
	link := r.issue(t.Number)
	if t.Origin == "pull_request" {
		segment := "/pull/"
		if r.Provider == "gitlab" {
			segment = "/merge_requests/"
		}
		return strings.TrimSuffix(link, fmt.Sprintf("/issues/%d", t.Number)) + segment + fmt.Sprint(t.Number)
	}
	return link
}
