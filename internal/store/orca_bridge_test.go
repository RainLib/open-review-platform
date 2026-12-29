package store

import (
	"errors"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestBridgeLeaseTakeover(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	_, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(e)
	v, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	a, e := s.ClaimAgentTaskAttempt(ctx, "worker", domain.AgentTaskExecutionRequest{TaskID: task.ID, PlanID: plan.ID, TaskRevision: v.Task.Revision, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}, time.Minute)
	must(e)
	b := BridgeLease{Installation: n.InstallationID, Holder: uuid.New(), Repository: "team/repo", Run: "run_failover"}
	first, e := s.AcquireBridge(ctx, b)
	must(e)
	b.Holder = uuid.New()
	if _, e = s.AcquireBridge(ctx, b); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	must(s.BridgePulse(ctx, first, a.ID))
	exec("UPDATE orca_bridge_leaders SET expires_at=now()-interval '1 second' WHERE holder=$1", first.Holder)
	second, e := s.AcquireBridge(ctx, b)
	must(e)
	if first.Epoch >= second.Epoch || !errors.Is(s.BridgePulse(ctx, first, uuid.Nil), ErrConflict) || !errors.Is(s.BridgePulse(ctx, second, a.ID), ErrConflict) {
		t.Fatal("invalid fencing or duplicate execution")
	}
	must(s.BridgePulse(ctx, second, uuid.Nil))
}
