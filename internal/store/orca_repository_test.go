package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/worktreesync"
	"github.com/google/uuid"
)

func TestWorkerCollaboration(t *testing.T) {
	for _, abort := range []bool{false, true} {
		ctx := t.Context()
		s, slug, task, plan, n, exec, must := sessionFixture(t)
		_, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
		must(e)
		v, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
		must(e)
		a, e := s.ClaimAgentTaskAttempt(ctx, "worker", domain.AgentTaskExecutionRequest{TaskID: task.ID, PlanID: plan.ID, TaskRevision: v.Task.Revision, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}, time.Minute)
		must(e)
		exec(`INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_local','task_local','ctx_worker','east')`, a.ID)
		b := worktreesync.DispatchBinding{Attempt: a.ID, Installation: n.InstallationID, Run: "run_local", NativeTask: "task_local", Dispatch: "ctx_worker", Node: "east", API: "https://api.github.com", Base: task.SourceBaseSHA, Head: task.SourceBaseSHA, Repository: task.Repository}
		wrong := b
		wrong.Dispatch = "ctx_other"
		if _, e = s.WorkerExchange(ctx, wrong, uuid.Nil, 0, nil); !errors.Is(e, ErrConflict) {
			t.Fatal("unexpected dispatch", e)
		}
		in := PersonalCommand{Action: "watch_open", Task: task.ID, Attempt: a.ID, Revision: v.Task.Revision + 1, Branch: "dev/pair", Head: b.Head, Workspace: strings.Repeat("f", 64), Request: uuid.New(), Live: &worktreesync.LiveRequest{Side: "personal", Worker: true, Repository: true, Scan: true, Files: []worktreesync.File{{Path: "doc.md", Data: []byte("internal file contents")}}}}
		send := func(c PersonalCommand, want error) {
			t.Helper()
			_, err := s.PersonalOrca(ctx, "reviewer", slug, c)
			if !errors.Is(err, want) {
				t.Fatal(c.Action, err, want)
			}
		}
		send(in, ErrConflict)
		_, e = s.WorkerExchange(ctx, b, uuid.Nil, 0, nil)
		must(e)
		if _, e = s.PersonalOrca(ctx, "owner", slug, in); e == nil {
			t.Fatal("unassigned operator accessed live source")
		}
		exec("UPDATE orca_collaboration_hosts SET heartbeat=now()-interval '1 minute' WHERE attempt_id=$1", a.ID)
		send(in, ErrConflict)
		_, e = s.WorkerExchange(ctx, b, uuid.Nil, 0, nil)
		must(e)
		send(in, nil)
		send(in, nil)
		p, e := s.WorkerExchange(ctx, b, in.Request, 1, nil)
		must(e)
		if len(p.Apply) != 1 || p.Apply[0].Path != "doc.md" {
			t.Fatal("not scoped to the live copy")
		}
		report, e := s.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "handoffs"})
		must(e)
		raw, _ := json.Marshal(report)
		if !strings.Contains(string(raw), "run_local") || strings.Contains(string(raw), "doc.md") || strings.Contains(string(raw), "internal file contents") {
			t.Fatal("operations report must expose metadata only")
		}
		exec("UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='reviewer'", task.TenantID)
		if _, e = s.WorkerExchange(ctx, b, in.Request, p.Version, nil); !errors.Is(e, ErrForbidden) {
			t.Fatal("inactive developer", e)
		}
		exec("UPDATE memberships SET active=true,deactivated_at=NULL,deactivated_by='' WHERE tenant_id=$1 AND subject='reviewer'", task.TenantID)
		if abort {
			end := in
			end.Action = "watch_abort"
			send(end, nil)
			if _, e = s.WorkerExchange(ctx, b, uuid.Nil, 0, nil); e == nil {
				t.Fatal("aborted attempt still eligible")
			}
			send(in, ErrConflict)
		}
		exec("UPDATE agent_task_attempts SET state='failed',locked_until=NULL,finished_at=now() WHERE id=$1", a.ID)
		var remaining bool
		must(s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM orca_live_worktrees WHERE attempt_id=$1)", a.ID).Scan(&remaining))
		if remaining {
			t.Fatal("ended attempt retained source")
		}
		send(in, ErrConflict)
	}
}
