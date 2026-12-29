package orcafleet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func fleetFixture(t *testing.T, mode string) (*Queue, Ticket, *Queue, *Queue) {
	t.Helper()
	single, ticket, _, _, _ := fixture(t)
	one := Node{Name: "alpha", Account: "team", Capacity: 2, AccountLimit: 3, DailyTokens: 300, ReserveTokens: 100, DailyMicros: 30, ReserveMicros: 10, Route: single.route}
	two := one
	two.Name = "beta"
	two.Route.Environment = "second"
	two.Route.Run = "run_second"
	q, err := newFleet(t.TempDir(), Fleet{Mode: mode, Nodes: []Node{one, two}})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := q.NodeQueue(one.Name)
	b, _ := q.NodeQueue(two.Name)
	if a.heartbeat() != nil || b.heartbeat() != nil {
		t.Fatal("pulse")
	}
	return q, ticket, a, b
}

func TestFleetConcurrentReservationAndQuota(t *testing.T) {
	q, tk, _, _ := fleetFixture(t, "active")
	winners := make(chan bool, 16)
	for i := 0; i < 16; i++ {
		go func() { _, err := q.reserve(tk, nil); winners <- err == nil }()
	}
	count := 0
	for i := 0; i < 16; i++ {
		if <-winners {
			count++
		}
	}
	aQueue, _ := q.NodeQueue("alpha")
	bQueue, _ := q.NodeQueue("beta")
	if !aQueue.assigned(tk) || bQueue.assigned(tk) {
		t.Fatal("assignment scope lost")
	}
	changed := tk
	changed.Number++
	if aQueue.assigned(changed) {
		t.Fatal("replaced ticket accepted")
	}
	if count != 1 {
		t.Fatal(count)
	}
	for _, want := range []string{"beta", "alpha"} {
		tk.AttemptID = uuid.NewString()
		c, err := q.reserve(tk, nil)
		if err != nil || c.node.Name != want {
			t.Fatal(want, err)
		}
	}
	if q.Ready() == nil {
		t.Fatal("shared account overcommitted")
	}
	a, _ := q.NodeQueue("alpha")
	dir := a.AttemptDir(tk.AttemptID)
	if os.Mkdir(dir, 0700) != nil || publish(dir, "settled.json", "revoked") != nil {
		t.Fatal("settle")
	}
	snap, err := q.Snapshot()
	if err != nil || snap.Nodes[0].State != "budget" || snap.Nodes[1].ReservedTokens != 300 {
		t.Fatal(snap, err)
	}
}

func TestFleetShadowAndHardRun(t *testing.T) {
	q, tk, a, b := fleetFixture(t, "shadow")
	if _, err := q.reserve(tk, nil); err != nil {
		t.Fatal(err)
	}
	tk.AttemptID = uuid.NewString()
	p, err := q.choose(tk, nil)
	if err != nil || p.Recommended != "beta" || p.Node != "alpha" {
		t.Fatal(p, err)
	}
	if a.Drain() != nil || q.Ready() == nil {
		t.Fatal("shadow changed the actual node")
	}
	q.fleet.Mode = "active"
	tk.Run = a.route.Run
	if _, err = q.reserve(tk, nil); err == nil {
		t.Fatal("approved run reassigned")
	}
	if b.Pause() != nil || q.Ready() == nil {
		t.Fatal("paused bridge picked")
	}
	if b.Resume() != nil || q.Ready() != nil {
		t.Fatal("resume")
	}
	if q.Pause() != nil || b.Ready() == nil {
		t.Fatal("global pause ignored")
	}
}

func TestFleetWithdrawBeforeLaunchOnly(t *testing.T) {
	for _, claimed := range []bool{true, false} {
		q, tk, a, b := fleetFixture(t, "active")
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		done := make(chan error, 1)
		go func() { _, err := q.AwaitPatch(ctx, tk, func(Receipt) error { return nil }); done <- err }()
		first := a.AttemptDir(tk.AttemptID)
		next := b.AttemptDir(tk.AttemptID)
		wait := func(dir string) {
			t.Helper()
			for !exists(dir, TicketFile) {
				if ctx.Err() != nil {
					t.Fatal("no ticket")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		wait(first)
		if claimed && publish(first, claimFile, "unknown") != nil {
			t.Fatal("claim")
		}
		if err := a.Drain(); err != nil {
			t.Fatal(err)
		}
		if claimed {
			time.Sleep(450 * time.Millisecond)
			if exists(next, TicketFile) || exists(q.ledger(), tk.AttemptID+".retry") {
				t.Fatal("replayed unconfirmed launch")
			}
			if _, err := q.reserve(tk, a); err == nil {
				t.Fatal("unfenced retry")
			}
		} else {
			wait(next)
			var marker string
			if readJSON(filepath.Join(first, claimFile), 128, &marker) != nil || marker != "withdrawn" || !errors.Is(publish(first, claimFile, claim{}), os.ErrExist) {
				t.Fatal("first node not fenced")
			}
			if !exists(first, "settled.json") || !exists(q.ledger(), tk.AttemptID+".retry") {
				t.Fatal("retry not durable")
			}
		}
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("cancellation lost")
		}
		if exists(first, liveFile) || exists(next, liveFile) {
			t.Fatal("lease retained")
		}
	}
}

func TestFleetResourceLimits(t *testing.T) {
	q, tk, a, b := fleetFixture(t, "active")
	a.node.MaxCPU = 90
	if b.Drain() != nil || q.Ready() == nil {
		t.Fatal("missing telemetry accepted")
	}
	file := filepath.Join(t.TempDir(), "sample")
	for _, cpu := range []int{90, 30} {
		if replaceJSON(filepath.Dir(file), "sample", Metrics{At: time.Now().UTC(), CPU: cpu}) != nil || a.UpdateMetrics(file) != nil {
			t.Fatal("metrics")
		}
		if (q.Ready() == nil) != (cpu < 90) {
			t.Fatal(cpu)
		}
	}
	if replaceJSON(a.root, "bridge.json", pulse{RouteSHA: a.route.hash(), At: time.Now().Add(-time.Minute)}) != nil || q.Ready() == nil {
		t.Fatal("stale node accepted")
	}
	if q.PublicationReady(tk.AttemptID) == nil {
		t.Fatal("publication without confirmed worker")
	}
	f := *q.fleet
	f.Nodes[1].Route.Installation = uuid.NewString()
	if _, err := newFleet(t.TempDir(), f); err == nil {
		t.Fatal("cross installation")
	}
}

func TestFleetConcurrentCandidatesStayOnAssignedNodes(t *testing.T) {
	q, base, a, b := fleetFixture(t, "active")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		ticket  Ticket
		receipt Receipt
		patch   string
		err     error
	}
	done := make(chan result, 2)
	tasks := map[string]Ticket{}
	for i, c := range []*Queue{a, b} {
		tk := base
		tk.AttemptID = uuid.NewString()
		tk.Number = i + 1
		tk.ContextPaths = []string{"docs/" + c.node.Name + ".md"}
		tasks[c.node.Name] = tk
		go func() {
			var r Receipt
			data, err := q.AwaitPatch(ctx, tk, func(bound Receipt) error { r = bound; return nil })
			done <- result{tk, r, string(data), err}
		}()
		for !exists(c.AttemptDir(tk.AttemptID), TicketFile) {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	for node, tk := range tasks {
		c, _ := q.NodeQueue(node)
		_, _, _, r, o := fixture(t)
		name := c.node.Name
		r.Dispatch = "ctx_" + name
		r.Task = "task_" + name
		r.Workspace = c.route.workspace(tk)
		r.Run = c.route.Run
		o.Dispatch.ID, o.Dispatch.TaskID, o.Dispatch.RunID = r.Dispatch, r.Task, r.Run
		o.Worker.StartOptions.Name = worktreeName(tk)
		o.Worker.WorktreeID, o.Worker.DispatchID = r.Workspace, r.Dispatch
		client := Client{environment: c.route.Environment, run: func(_ context.Context, spec string, args []string, out any) error {
			switch args[1] {
			case "worker-start":
				if !strings.Contains(spec, tk.ContextPaths[0]) || strings.Count(spec, "Read tracked context") != 1 {
					t.Fatal("context mixup")
				}
				*out.(*Receipt) = r
			case "worker-show":
				*out.(*observation) = o
			case "add":
			default:
				t.Fatal(args)
			}
			return nil
		}}
		mount := t.TempDir()
		tree := filepath.Join(mount, worktreeName(tk))
		if os.Mkdir(tree, 0700) != nil || os.WriteFile(filepath.Join(tree, candidateFile), []byte("diff --git a/"+name+" b/"+name+"\n"), 0600) != nil {
			t.Fatal("candidate")
		}
		dir := c.AttemptDir(tk.AttemptID)
		if err := client.advance(ctx, c, mount, dir); err != nil {
			t.Fatal(err)
		}
		if err := c.Drain(); err != nil {
			t.Fatal(err)
		}
		if err := client.advance(ctx, c, mount, dir); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		got := <-done
		c, err := q.NodeQueue(got.receipt.Node)
		if got.err != nil || err != nil || tasks[got.receipt.Node].AttemptID != got.ticket.AttemptID || got.patch != "diff --git a/"+got.receipt.Node+" b/"+got.receipt.Node+"\n" || got.receipt.Run != c.route.Run || got.receipt.Dispatch != "ctx_"+got.receipt.Node {
			t.Fatal(got, err)
		}
		if err = q.PublicationReady(got.ticket.AttemptID); err != nil {
			t.Fatal("drain blocked current result", err)
		}
		if c.Pause() != nil || q.PublicationReady(got.ticket.AttemptID) == nil {
			t.Fatal("paused node allowed publication")
		}
	}
}
func TestFleetReadinessChecksBoundRun(t *testing.T) {
	q, _, a, b := fleetFixture(t, "active")
	if e := a.Drain(); e != nil {
		t.Fatal(e)
	}
	if q.ReadyForRun(a.route.Run) == nil || q.ReadyForRun(b.route.Run) != nil {
		t.Fatal("preflight ignored required run")
	}
}

func TestFleetPressureAndSoftAffinity(t *testing.T) {
	q, tk, a, b := fleetFixture(t, "active")
	tk.PreferredNode = "beta"
	choose := func(want string) {
		t.Helper()
		p, err := q.choose(tk, nil)
		if err != nil || p.Node != want {
			t.Fatalf("want %s got %s: %v", want, p.Node, err)
		}
	}
	choose("beta")
	tk.RequiredNode = "alpha"
	choose("alpha")
	tk.RequiredNode = ""
	tk.Run = a.route.Run
	choose("alpha")
	tk.Run = ""
	b.node.MaxThreads = 10
	b.node.MaxWaiting = 5
	b.node.MaxTests = 2
	b.node.Adaptive = true
	choose("alpha")
	for state, m := range map[string]Metrics{
		"test_limit": {Tests: 2}, "thread_limit": {Threads: 10}, "waiting_limit": {Waiting: 5},
		"full": {CPU: 90, Active: 1}, "ready": {CPU: 60}, "metrics_missing": {At: time.Now().Add(-time.Minute)},
	} {
		if m.At.IsZero() {
			m.At = time.Now()
		}
		if err := replaceJSON(b.root, "metrics.json", m); err != nil {
			t.Fatal(err)
		}
		snap, err := q.Snapshot()
		if err != nil || snap.Nodes[1].State != state || state == "full" && snap.Nodes[1].EffectiveCapacity != 1 {
			t.Fatal(state, snap, err)
		}
		choose("alpha")
	}
	if err := replaceJSON(b.root, "metrics.json", Metrics{At: time.Now(), CPU: 5}); err != nil {
		t.Fatal(err)
	}
	choose("beta")
	if err := b.Drain(); err != nil {
		t.Fatal(err)
	}
	choose("alpha")
}

func TestElasticRegion(t *testing.T) {
	q, task, a, b := fleetFixture(t, "active")
	q.fleet.WarmNodes = 1
	q.fleet.PreferredRegion = "east"
	q.fleet.Nodes[0].Region = "west"
	q.fleet.Nodes[1].Region = "east"
	p, e := q.choose(task, nil)
	if e != nil || p.Node != "beta" {
		t.Fatal("wrong region", p.Node, e)
	}
	if e = b.Drain(); e != nil {
		t.Fatal(e)
	}
	p, e = q.choose(task, nil)
	if e != nil || p.Node != "alpha" {
		t.Fatal("failed to expand", p.Node, e)
	}
	task.Run = b.route.Run
	if _, e = q.choose(task, nil); e == nil {
		t.Fatal("pinned run escaped drain")
	}
	if e = a.Pause(); e != nil {
		t.Fatal(e)
	}
	task.Run = ""
	if _, e = q.choose(task, nil); e == nil {
		t.Fatal("overrode pause")
	}
	nodes := []NodeStatus{{State: "ready", Region: "west", Active: 1}, {State: "ready", Region: "east"}}
	q.fleet.scale(nodes)
	if nodes[0].Standby {
		t.Fatal("busy node removed")
	}
	nodes[0].Active = 0
	q.fleet.scale(nodes)
	if !nodes[0].Standby || nodes[1].Standby {
		t.Fatal("did not scale in")
	}
}

func TestFleetThreeWayHandoff(t *testing.T) {
	initial, tk, _, _ := fleetFixture(t, "active")
	f := *initial.fleet
	extra := f.Nodes[1]
	extra.Name = "gamma"
	extra.Route.Run = "run_third"
	extra.Route.Environment = "third"
	f.Nodes = append(f.Nodes, extra)
	f.MaxPlacements = 3
	q, e := newFleet(t.TempDir(), f)
	if e != nil {
		t.Fatal(e)
	}
	nodes := make([]*Queue, 3)
	for i, node := range f.Nodes {
		nodes[i], e = q.NodeQueue(node.Name)
		if e != nil || nodes[i].heartbeat() != nil {
			t.Fatal("heartbeat", e)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := q.AwaitPatch(ctx, tk, func(Receipt) error { return nil }); done <- err }()
	for i, node := range nodes {
		for !exists(node.AttemptDir(tk.AttemptID), TicketFile) {
			select {
			case err := <-done:
				t.Fatalf("stopped at %d: %v", i, err)
			case <-ctx.Done():
				t.Fatal("timeout")
			case <-time.After(10 * time.Millisecond):
			}
		}
		var actual Ticket
		for j, other := range nodes[:i+1] {
			actual, e = loadTicket(other.AttemptDir(tk.AttemptID))
			if e != nil || other.assigned(actual) != (j == i) {
				t.Fatal("wrong assignment", e, i, j)
			}
		}
		if i == 1 {
			if e = nodes[0].heartbeat(); e != nil {
				t.Fatal(e)
			}
			changed := tk
			changed.Number++
			if _, e = q.reserve(changed, nodes[0]); e == nil {
				t.Fatal("replaced immutable ticket")
			}
		}
		if i < 2 {
			if e = node.Drain(); e != nil {
				t.Fatal(e)
			}
		}
	}
	report, e := q.Snapshot()
	if e != nil || report.LastDecision == nil || report.LastDecision.Sequence != 3 || report.LastDecision.PreviousNode != "beta" || report.Nodes[2].AccountActive != 1 || report.Nodes[2].ReservedTokens != 100 {
		t.Fatal("reservation or history", report, e)
	}
	if _, err := q.reserve(tk, nodes[2]); err == nil {
		t.Fatal("exceeded maximum placements")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
