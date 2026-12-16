package orcafleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

var errUnclaimed = errors.New("Orca placement withdrawn before launch")
var nodeID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

type Fleet struct {
	Mode  string `json:"mode"`
	Nodes []Node `json:"nodes"`
}
type Node struct {
	Name          string `json:"name"`
	Account       string `json:"account"`
	Capacity      int    `json:"capacity"`
	AccountLimit  int    `json:"account_limit"`
	DailyTokens   int64  `json:"daily_tokens"`
	ReserveTokens int64  `json:"reserve_tokens"`
	DailyMicros   int64  `json:"daily_micros"`
	ReserveMicros int64  `json:"reserve_micros"`
	MinFreeMB     int64  `json:"min_free_mb"`
	MinDiskMB     int64  `json:"min_disk_mb"`
	MaxCPU        int    `json:"max_cpu_percent"`
	MaxRPM        int    `json:"max_rpm"`
	MaxThreads    int    `json:"max_threads,omitempty"`
	MaxTests      int    `json:"max_tests,omitempty"`
	MaxWaiting    int    `json:"max_waiting,omitempty"`
	Adaptive      bool   `json:"adaptive,omitempty"`
	RequireModel  bool   `json:"require_model_health,omitempty"`
	Route         Route  `json:"route"`
}
type Metrics struct {
	Model      string    `json:"model,omitempty"`
	ModelReady *bool     `json:"model_ready,omitempty"`
	Waiting    int       `json:"waiting"`
	Tests      int       `json:"tests"`
	RPM        int       `json:"rpm"`
	At         time.Time `json:"at"`
	CPU        int       `json:"cpu_percent"`
	FreeMB     int64     `json:"free_mb"`
	DiskMB     int64     `json:"disk_mb"`
	Processes  int       `json:"processes"`
	Threads    int       `json:"threads"`
	Active     int       `json:"active"`
}

func (m Metrics) valid() bool {
	age := time.Since(m.At)
	return age >= 0 && age < 30*time.Second && m.FreeMB >= 0 && m.DiskMB >= 0 && m.CPU >= 0 && m.CPU <= 100 && m.Waiting >= 0 && m.Tests >= 0 && m.RPM >= 0 && m.Threads >= 0 && m.Processes >= 0 && m.Active >= 0
}

func newFleet(root string, f Fleet) (*Queue, error) {
	if len(f.Nodes) == 0 || len(f.Nodes) > 32 || f.Mode != "active" && f.Mode != "shadow" && f.Mode != "fixed" {
		return nil, errors.New("invalid Orca fleet")
	}
	first := f.Nodes[0].Route
	accounts := map[string]Node{}
	names, envs, runs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, n := range f.Nodes {
		r := n.Route
		if !r.valid() || r.Environment == "local" || len(r.Environment) >= 128 || r.Repository != first.Repository || r.Installation != first.Installation || r.Agent != first.Agent || r.Model != first.Model || r.Verifier != first.Verifier ||
			!nodeID.MatchString(n.Name) || !nodeID.MatchString(n.Account) || names[strings.ToLower(n.Name)] || runs[r.Run] || envs[r.Environment] || n.Capacity < 1 || n.Capacity > 1024 || n.AccountLimit < 1 || n.AccountLimit > 32768 || n.ReserveTokens <= 0 || n.ReserveTokens > n.DailyTokens || n.ReserveMicros <= 0 || n.ReserveMicros > n.DailyMicros || n.MaxThreads < 0 || n.MaxTests < 0 || n.MaxWaiting < 0 || n.MaxRPM < 0 || n.MaxCPU < 0 || n.MaxCPU > 100 || n.MinDiskMB < 0 || n.MinFreeMB < 0 {
			return nil, errors.New("invalid or inconsistent Orca node binding")
		}
		if other, ok := accounts[n.Account]; ok && (n.AccountLimit != other.AccountLimit || n.DailyTokens != other.DailyTokens || n.DailyMicros != other.DailyMicros) {
			return nil, errors.New("inconsistent shared account limits")
		}
		names[strings.ToLower(n.Name)], runs[r.Run], envs[r.Environment] = true, true, true
		accounts[n.Account] = n
	}
	paths := []string{"placements", "nodes"}
	for _, n := range f.Nodes {
		paths = append(paths, filepath.Join("nodes", n.Name))
	}
	for _, name := range paths {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if err := privateDirectory(dir); err != nil {
			return nil, err
		}
	}
	return &Queue{root: root, route: first, fleet: &f}, nil
}

func (q *Queue) NodeQueue(name string) (*Queue, error) {
	if q.fleet == nil && name == "" {
		return q, nil
	}
	if q.fleet != nil {
		for i := range q.fleet.Nodes {
			n := &q.fleet.Nodes[i]
			if n.Name == name {
				return &Queue{parent: q.root, root: filepath.Join(q.root, "nodes", name), node: n, route: n.Route}, nil
			}
		}
	}
	return nil, errors.New("select a configured fleet node with -node")
}
func (q *Queue) AttemptDir(id string) string { return filepath.Join(q.root, id) }
func (q *Queue) Drain() error {
	if q.node == nil {
		return errors.New("select a fleet node to drain")
	}
	err := publish(q.root, "drain", time.Now().UTC())
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}
func readMetrics(path string) *Metrics {
	m := Metrics{CPU: -1, FreeMB: -1, DiskMB: -1, Processes: -1, Threads: -1, Active: -1, RPM: -1, Tests: -1, Waiting: -1}
	if readJSON(path, 2048, &m) != nil || !m.valid() {
		return nil
	}
	return &m
}

func (q *Queue) UpdateMetrics(file string) error {
	m := readMetrics(file)
	if q.node == nil || m == nil {
		return errors.New("fresh node metrics required")
	}
	return replaceJSON(q.root, "metrics.json", m)
}

type Placement struct {
	Attempt, Node, Account, Recommended, Mode, RouteSHA, TicketSHA string
	At, Deadline                                                   time.Time
	Tokens, Micros                                                 int64
}
type NodeStatus struct {
	EffectiveCapacity                                        int
	Pressure                                                 int
	Run, Agent, Model                                        string
	RegisteredAt, HeartbeatAt                                *time.Time `json:",omitempty"`
	Name, Account, State                                     string
	Active, Capacity, AccountActive, AccountLimit            int
	ReservedTokens, DailyTokens, ReservedMicros, DailyMicros int64
	Metrics                                                  *Metrics `json:",omitempty"`
}
type Report struct {
	At           time.Time
	LastDecision *Placement `json:",omitempty"`
	Mode         string
	Nodes        []NodeStatus
}

func (q *Queue) ledger() string { return filepath.Join(q.root, "placements") }

// Snapshot is advisory. The scheduler always recomputes under an exclusive
// lock before publishing a placement, including reservations without tickets.
func (q *Queue) Snapshot() (Report, error) {
	var out Report
	if q.fleet == nil {
		return out, errors.New("fleet route required")
	}
	out.Mode = q.fleet.Mode
	entries, err := os.ReadDir(q.ledger())
	if err != nil {
		return out, err
	}
	nodes := map[string]int{}
	type usage struct {
		active         int
		tokens, micros int64
	}
	totals := map[string]usage{}
	now := time.Now().UTC()
	out.At = now
	day := now.Truncate(24 * time.Hour)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".openreview-") {
			continue
		}
		var p Placement
		if readJSON(filepath.Join(q.ledger(), e.Name()), 4096, &p) != nil || !validPlacement(p, e.Name()) {
			return out, errors.New("invalid fleet ledger")
		}
		if out.LastDecision == nil || out.LastDecision.At.Before(p.At) {
			out.LastDecision = &p
		}
		dir := filepath.Join(q.root, "nodes", p.Node, p.Attempt)
		var marker string
		if readJSON(filepath.Join(dir, claimFile), 128, &marker) == nil && marker == "withdrawn" {
			continue
		}
		u := totals[p.Account]
		if !exists(dir, resultFile) && !exists(dir, "settled.json") && (now.Before(p.Deadline) || exists(dir, claimFile)) {
			nodes[p.Node]++
			u.active++
		}
		if !p.At.Before(day) {
			if u.tokens+p.Tokens < 0 || u.micros+p.Micros < 0 {
				return out, errors.New("invalid account reservation")
			}
			u.tokens += p.Tokens
			u.micros += p.Micros
		}
		totals[p.Account] = u
	}
	for _, n := range q.fleet.Nodes {
		c, _ := q.NodeQueue(n.Name)
		u := totals[n.Account]
		s := NodeStatus{Name: n.Name, Account: n.Account, State: "ready", Active: nodes[n.Name], Capacity: n.Capacity, AccountActive: u.active, AccountLimit: n.AccountLimit, ReservedTokens: u.tokens, DailyTokens: n.DailyTokens, ReservedMicros: u.micros, DailyMicros: n.DailyMicros}
		s.Run, s.Agent, s.Model = n.Route.Run, n.Route.Agent, n.Route.Model
		var registration, beat pulse
		if readJSON(filepath.Join(c.root, "registered.json"), 1024, &registration) == nil && registration.RouteSHA == c.route.hash() {
			s.RegisteredAt = &registration.At
		}
		if readJSON(filepath.Join(c.root, "bridge.json"), 1024, &beat) == nil && beat.RouteSHA == c.route.hash() {
			s.HeartbeatAt = &beat.At
		}
		m := readMetrics(filepath.Join(c.root, "metrics.json"))
		s.Metrics = m
		s.measure(n)
		switch {
		case !c.enabled():
			s.State = "paused"
		case exists(c.root, "drain"):
			s.State = "draining"
		case c.Ready() != nil:
			s.State = "offline"
		case n.RequireModel && (m == nil || m.ModelReady == nil || m.Model != n.Route.Model) || m != nil && m.ModelReady != nil && (!*m.ModelReady || m.Model != n.Route.Model):
			s.State = "model_unavailable"
		case (n.Adaptive || n.MaxThreads > 0 || n.MaxWaiting > 0 || n.MaxTests > 0 || n.MinFreeMB > 0 || n.MinDiskMB > 0 || n.MaxRPM > 0 || n.MaxCPU > 0) && s.Metrics == nil:
			s.State = "metrics_missing"
		case s.Metrics != nil && (m.FreeMB < n.MinFreeMB || m.DiskMB < n.MinDiskMB || n.MaxCPU > 0 && m.CPU >= n.MaxCPU):
			s.State = "resource_limit"
		case m != nil && n.MaxRPM > 0 && m.RPM >= n.MaxRPM:
			s.State = "rate_limit"
		case m != nil && n.MaxThreads > 0 && m.Threads >= n.MaxThreads:
			s.State = "thread_limit"
		case m != nil && n.MaxWaiting > 0 && m.Waiting >= n.MaxWaiting:
			s.State = "waiting_limit"
		case m != nil && n.MaxTests > 0 && m.Tests >= n.MaxTests:
			s.State = "test_limit"
		case s.Active >= s.EffectiveCapacity || m != nil && m.Active >= s.EffectiveCapacity:
			s.State = "full"
		case u.active >= n.AccountLimit:
			s.State = "account_full"
		case n.DailyTokens-u.tokens < n.ReserveTokens || n.DailyMicros-u.micros < n.ReserveMicros:
			s.State = "budget"
		}
		out.Nodes = append(out.Nodes, s)
	}
	return out, nil
}

func validPlacement(p Placement, name string) bool {
	id, e := uuid.Parse(p.Attempt)
	return e == nil && id.String() == p.Attempt && (name == p.Attempt || name == p.Attempt+".retry") && nodeID.MatchString(p.Node) && nodeID.MatchString(p.Account) && p.Tokens > 0 && p.Micros > 0 && p.At.Before(p.Deadline) && profileHash.MatchString(p.RouteSHA) && profileHash.MatchString(p.TicketSHA)
}

func (q *Queue) choose(t Ticket, exclude *Queue) (Placement, error) {
	snap, err := q.Snapshot()
	if err != nil {
		return Placement{}, err
	}
	best := -1
	for i, s := range snap.Nodes {
		if t.RequiredNode != "" && s.Name != t.RequiredNode || s.State != "ready" || exclude != nil && s.Name == exclude.node.Name || t.Run != "" && t.Run != q.fleet.Nodes[i].Route.Run {
			continue
		}
		if best < 0 || s.score(t.PreferredNode) < snap.Nodes[best].score(t.PreferredNode) {
			best = i
		}
	}
	if best < 0 {
		return Placement{}, errors.New("no available Orca node for this Run and budget")
	}
	recommended := snap.Nodes[best].Name
	if q.fleet.Mode != "active" {
		if t.RequiredNode != "" && snap.Nodes[0].Name != t.RequiredNode || snap.Nodes[0].State != "ready" || exclude != nil || t.Run != "" && t.Run != q.route.Run {
			return Placement{}, errors.New("fixed Orca node unavailable")
		}
		best = 0
	}
	n := q.fleet.Nodes[best]
	t.RouteSHA = n.Route.hash()
	return Placement{TicketSHA: t.hash(), Attempt: t.AttemptID, Node: n.Name, Account: n.Account, Recommended: recommended, Mode: q.fleet.Mode, RouteSHA: n.Route.hash(), At: time.Now().UTC(), Deadline: t.Deadline, Tokens: n.ReserveTokens, Micros: n.ReserveMicros}, nil
}

func (q *Queue) reserve(t Ticket, previous *Queue) (*Queue, error) {
	lock, err := os.Open(q.ledger())
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	key := t.AttemptID
	if previous != nil {
		var first Placement
		var marker string
		if readJSON(filepath.Join(q.ledger(), key), 4096, &first) != nil || first.Node != previous.node.Name || readJSON(filepath.Join(previous.AttemptDir(key), claimFile), 128, &marker) != nil || marker != "withdrawn" {
			return nil, errors.New("original launch not fenced")
		}
		key += ".retry"
	}
	p, err := q.choose(t, previous)
	if err != nil {
		return nil, err
	}
	if !validPlacement(p, key) {
		return nil, errors.New("invalid or expired placement")
	}
	if err = publish(q.ledger(), key, p); err != nil {
		return nil, fmt.Errorf("reserve unique Orca placement: %w", err)
	}
	return q.NodeQueue(p.Node)
}

func (q *Queue) schedule(ctx context.Context, t Ticket, bind func(Receipt) error) ([]byte, error) {
	t.RouteSHA = q.route.hash()
	if !t.valid() || t.Repository != q.route.Repository || t.Agent != q.route.Agent {
		return nil, errors.New("invalid fleet ticket")
	}
	var prev *Queue
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c, err := q.reserve(t, prev)
		if err != nil {
			return nil, err
		}
		patch, err := c.AwaitPatch(ctx, t, bind)
		if !errors.Is(err, errUnclaimed) || prev != nil || q.fleet.Mode != "active" || t.Run != "" {
			return patch, err
		}
		prev = c
	}
}

// Check the node that actually produced the candidate. A drain allows this
// publication to finish even if all other nodes are full or unavailable.
func (q *Queue) PublicationReady(id string) error {
	if q.fleet == nil {
		return q.Ready()
	}
	u, err := uuid.Parse(id)
	if err != nil || id != u.String() {
		return errors.New("invalid attempt")
	}
	name := id
	if exists(q.ledger(), name+".retry") {
		name += ".retry"
	}
	var p Placement
	if readJSON(filepath.Join(q.ledger(), name), 4096, &p) != nil || !validPlacement(p, name) {
		return errors.New("missing placement")
	}
	c, err := q.NodeQueue(p.Node)
	if err != nil || c.route.hash() != p.RouteSHA || c.Ready() != nil {
		return errors.New("assigned node offline, paused or changed")
	}
	dir := c.AttemptDir(id)
	t, err := loadTicket(dir)
	if err != nil || t.RouteSHA != p.RouteSHA || p.TicketSHA != t.hash() {
		return errors.New("missing approved ticket")
	}
	r, err := loadReceipt(dir, t)
	var v patchResult
	if err != nil || readJSON(filepath.Join(dir, resultFile), maxResultBytes, &v) != nil || len(v.Patch) == 0 || v.TicketSHA != t.hash() || v.Dispatch != r.Dispatch || v.PatchSHA != digest(v.Patch) {
		return errors.New("missing confirmed dispatch evidence")
	}
	return nil
}

// Both sides verify the exact frozen ticket against the assignment. A stale
// directory copied into another node's queue cannot authorize a launch.
func (q *Queue) assigned(t Ticket) bool {
	if q.node == nil {
		return true
	}
	root := filepath.Join(q.parent, "placements")
	name := t.AttemptID
	if exists(root, name+".retry") {
		name += ".retry"
	}
	var p Placement
	return readJSON(filepath.Join(root, name), 4096, &p) == nil && validPlacement(p, name) && p.Node == q.node.Name && p.RouteSHA == q.route.hash() && p.TicketSHA == t.hash()
}
