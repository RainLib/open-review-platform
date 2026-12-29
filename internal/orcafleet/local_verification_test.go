package orcafleet

import (
	"context"
	"strings"
	"testing"
	"time"
)

func localVerificationFleet(t *testing.T) Fleet {
	t.Helper()
	q, _, _, _, _ := fixture(t)
	r := q.route
	r.Environment = "local"
	n := Node{Name: "orca-local-verify", Account: "local", Capacity: 1, AccountLimit: 1,
		DailyTokens: 100, ReserveTokens: 10, DailyMicros: 100, ReserveMicros: 10, Route: r}
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("ORCA_LOCAL_VERIFICATION", "true")
	t.Setenv("ORCA_LOCAL_VERIFICATION_REPOSITORY", r.Name)
	return Fleet{Mode: "fixed", MaxPlacements: 1, Nodes: []Node{n}}
}

func TestLocalVerificationIsExplicitAndSerial(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *Fleet){
		"no environment":       func(t *testing.T, f *Fleet) { t.Setenv("ENVIRONMENT", "") },
		"production":           func(t *testing.T, f *Fleet) { t.Setenv("ENVIRONMENT", "production") },
		"disabled":             func(t *testing.T, f *Fleet) { t.Setenv("ORCA_LOCAL_VERIFICATION", "") },
		"no repository pin":    func(t *testing.T, f *Fleet) { t.Setenv("ORCA_LOCAL_VERIFICATION_REPOSITORY", "") },
		"different repository": func(t *testing.T, f *Fleet) { f.Nodes[0].Route.Name = "another/project" },
		"different API":        func(t *testing.T, f *Fleet) { f.Nodes[0].Route.APIBase = "https://example.org/api/v3" },
		"different provider":   func(t *testing.T, f *Fleet) { f.Nodes[0].Route.Provider = "gitlab" },
		"different node":       func(t *testing.T, f *Fleet) { f.Nodes[0].Name = "other" },
		"parallel capacity":    func(t *testing.T, f *Fleet) { f.Nodes[0].Capacity = 2 },
		"account limit":        func(t *testing.T, f *Fleet) { f.Nodes[0].AccountLimit = 2 },
		"no placement limit":   func(t *testing.T, f *Fleet) { f.MaxPlacements = 0 },
		"active":               func(t *testing.T, f *Fleet) { f.Mode = "active" },
		"shadow":               func(t *testing.T, f *Fleet) { f.Mode = "shadow" },
		"mixed fleet": func(t *testing.T, f *Fleet) {
			other := f.Nodes[0]
			other.Name, other.Route.Environment, other.Route.Run = "other", "server", "run_other"
			f.Nodes = append(f.Nodes, other)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := localVerificationFleet(t)
			change(t, &f)
			if _, err := newFleet(t.TempDir(), f); err == nil {
				t.Fatal("unexpected local execution binding")
			}
		})
	}
}

func TestFleetWorkerPlacement(t *testing.T) {
	for _, env := range []string{"local", "server"} {
		t.Run(env, func(t *testing.T) {
			f := localVerificationFleet(t)
			n := &f.Nodes[0]
			n.Route.Environment = env
			if env != "local" {
				t.Setenv("ENVIRONMENT", "production")
			}
			fleet, err := newFleet(t.TempDir(), f)
			if err != nil {
				t.Fatal(err)
			}
			q, err := fleet.NodeQueue(n.Name)
			if err != nil {
				t.Fatal(err)
			}
			_, ticket, dir, receipt, _ := fixture(t)
			ticket.RouteSHA = q.route.hash()
			if err := renewActiveTicket(dir, ticket, time.Now()); err != nil {
				t.Fatal(err)
			}
			c := Client{environment: env, run: func(_ context.Context, spec string, args []string, dst any) error {
				if args[1] != "worker-start" || args[2] != "--environment" || args[3] != env {
					t.Fatalf("unexpected worker launch: %v", args)
				}
				if strings.Contains(spec, "Placement: this machine (local)") != (env == "local") {
					t.Fatal("incorrect local placement")
				}
				*dst.(*Receipt) = receipt
				return nil
			}}
			if _, err := c.start(t.Context(), dir, ticket, q); err != nil {
				t.Fatal(err)
			}
		})
	}
}
