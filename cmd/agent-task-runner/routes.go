package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/orcarouting"
	"github.com/RainLib/open-review-platform/internal/store"
)

type adapterRoute struct {
	*orcarouting.Route
	client *agentadapter.Client
}
type routeMap map[domain.OrcaRouteScope]*adapterRoute

func loadRoutes(file string) (routeMap, error) {
	catalog, err := orcarouting.Load(file)
	if err != nil || catalog == nil {
		return nil, err
	}
	routes := routeMap{}
	for scope, r := range catalog {
		c, e := agentadapter.NewClient(r.Endpoint, os.Getenv(r.SecretEnv), os.Getenv("AGENT_TASK_CALLBACK_URL"), durationEnv("AGENT_TASK_ADAPTER_TIMEOUT", 15*time.Second), false)
		if e != nil {
			return nil, e
		}
		routes[scope] = &adapterRoute{r, c}
	}
	return routes, nil
}
func (routes routeMap) lookup(s domain.OrcaRouteScope, binding string) *adapterRoute {
	s.Node, s.Run = "", ""
	r := routes[s]
	if r == nil || binding != "" && binding != r.Binding {
		return nil
	}
	return r
}

// Recovery of an attached job precedes readiness. A new task must pass
// signed installation, repository, model, and hard Run checks before claim.
func (routes routeMap) claim(ctx context.Context, s *store.PostgresStore, worker string, req domain.AgentTaskExecutionRequest, lease time.Duration) (*domain.AgentTaskAttempt, *agentadapter.Client, error) {
	scope, pin, err := s.OrcaScope(ctx, req.TaskID)
	if err != nil {
		return nil, nil, err
	}
	var client *agentadapter.Client
	var budget *store.OrcaBudget
	if r := routes.lookup(scope, pin); r != nil {
		client, budget = r.client, &r.OrcaBudget
	}
	if client == nil {
		return nil, nil, s.DeferOrca(ctx, req, "route_unavailable")
	}
	if pending, e := s.PendingAgentTaskAdapterStart(ctx, worker, req); e == nil {
		if pin == "" {
			return nil, nil, errors.New("attached job lacks original route binding")
		}
		return nil, nil, client.Start(ctx, pending.ID, pending.AdapterJobID)
	} else if !errors.Is(e, store.ErrNoQueuedAgentTask) {
		return nil, nil, e
	}
	if client.CheckOrcaRoute(ctx, scope) != nil {
		return nil, nil, s.DeferOrca(ctx, req, "run_model_or_capacity_unavailable")
	}
	a, err := s.ClaimRoutedAttempt(ctx, worker, req, lease, budget)
	if errors.Is(err, store.ErrOrcaCapacity) {
		return nil, nil, s.DeferOrca(ctx, req, "account_budget")
	}
	if errors.Is(err, store.ErrNoQueuedAgentTask) {
		return nil, nil, nil
	}
	return a, client, err
}
