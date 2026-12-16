package store

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/notification"
	"github.com/google/uuid"
)

func TestDutyLifecycle(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	notices := make(chan domain.DutyNotice, 12)
	var first atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n domain.DutyNotice
		raw, _ := io.ReadAll(r.Body)
		if json.Unmarshal(raw, &n) != nil || r.Header.Get("Idempotency-Key") != n.ID.String() || n.TaskID != task.ID ||
			strings.Contains(string(raw), "_ref") || strings.Contains(string(raw), "question") || !strings.HasPrefix(n.URL, "https://console.invalid/"+slug+"/agent-work?task=") {
			t.Error("wrong or unsafe payload")
		}
		notices <- n
		if !first.Swap(true) {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	t.Setenv("DUTY_TEST_ENDPOINT", server.URL)
	dest, e := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "local", Provider: "webhook", SecretRef: "env:DUTY_TEST_ENDPOINT", Enabled: true})
	must(e)
	for _, repo := range []string{"team/*", "team/repo"} {
		_, e = s.CreateNotificationRoute(ctx, "owner", slug, domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: repo, BranchGlob: "main", MinSeverity: "critical", EventTypes: []string{"agent.task.assigned", "agent.task.reminder", "agent.task.escalated"}, Enabled: true})
		must(e)
	}
	worker := notification.DutyWorker{Store: s, Sender: notification.Sender{Client: server.Client(), Resolver: notification.EnvResolver{}}, AppURL: "https://console.invalid"}
	history := func(kind string) domain.AssignmentEvent {
		t.Helper()
		p, e := s.ListAssignments(ctx, "owner", slug, task.ID, 0)
		must(e)
		if len(p.Events) == 0 || p.Events[0].Kind != kind {
			t.Fatalf("wanted %s: %+v", kind, p.Events)
		}
		return p.Events[0]
	}
	send := func(kind string) domain.DutyNotice {
		t.Helper()
		worked, e := worker.DeliverOne(ctx)
		must(e)
		if !worked || len(notices) != 1 {
			t.Fatalf("%s missing or duplicate reminder: worked=%t notices=%d", kind, worked, len(notices))
		}
		n := <-notices
		if n.Kind != kind {
			t.Fatalf("%s instead of %s", n.Kind, kind)
		}
		return n
	}
	history("assigned")
	// This transaction rolls back. No transient assignment or notification.
	tx, e := s.pool.Begin(ctx)
	must(e)
	_, e = tx.Exec(ctx, "UPDATE agent_tasks SET state='needs_attention' WHERE id=$1", task.ID)
	must(e)
	must(tx.Rollback(ctx))
	exec(`UPDATE agent_tasks SET state='needs_attention' WHERE id=$1`, task.ID)
	start := history("assigned")
	if len(start.Deliveries) != 1 || start.Assignment.Handler != "reviewer" {
		t.Fatal(start)
	}
	n := send("assigned")
	if worked, e := worker.DeliverOne(ctx); e != nil || worked {
		t.Fatal("failed delivery not backed off", e)
	}
	exec(`UPDATE agent_duty_deliveries SET next_attempt=now() WHERE id=$1`, n.ID)
	if send("assigned").ID != n.ID || history("assigned").Deliveries[0].Attempt != 2 {
		t.Fatal("retry changed id")
	}
	exec(`UPDATE agent_tasks SET requested_by='owner' WHERE id=$1`, task.ID)
	if !history("reassigned").DueAt.Equal(start.DueAt) {
		t.Fatal("reassignment reset timer")
	}
	send("reassigned")
	exec(`UPDATE memberships SET role='admin' WHERE tenant_id=$1 AND subject='reviewer'`, task.TenantID)
	exec(`UPDATE agent_duties SET remind_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	must(s.TickDuties(ctx))
	send("reminder")
	exec(`UPDATE agent_duties SET due_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	must(s.TickDuties(ctx))
	if n = send("escalated"); n.Supervisor != "reviewer" || n.Handler != "owner" {
		t.Fatalf("wrong supervisor %+v", n)
	}
	page, e := s.ListAgentTasksAssigned(ctx, "reviewer", slug, 5, uuid.Nil, "mine")
	must(e)
	if len(page.Tasks) != 1 || page.Tasks[0].Flow.ViewerRole != "supervisor" {
		t.Fatal("missing escalation in inbox")
	}
	if worked, e := worker.DeliverOne(ctx); worked || e != nil {
		t.Fatal("duplicate escalation", e)
	}
	if _, e = s.ListAssignments(ctx, "outsider", slug, task.ID, 0); !errors.Is(e, ErrForbidden) {
		t.Fatal("history visible to nonmember")
	}
	if _, e = s.ListAssignments(ctx, "owner", slug, task.ID, 9999999); !errors.Is(e, ErrNotFound) {
		t.Fatal("foreign cursor", e)
	}
	exec(`UPDATE agent_tasks SET state='cancelled' WHERE id=$1`, task.ID)
	history("closed")
	page, e = s.ListAgentTasksAssigned(ctx, "reviewer", slug, 5, uuid.Nil, "mine")
	must(e)
	if len(page.Tasks) != 0 {
		t.Fatal("closed duty remained active")
	}
}

func TestDutyLeaseAndStaleDestination(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	dest, e := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "local", Provider: "slack", SecretRef: "env:DUTY_LOCAL_ONLY", Enabled: true})
	must(e)
	_, e = s.CreateNotificationRoute(ctx, "owner", slug, domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: "team/*", BranchGlob: "*", MinSeverity: "low", EventTypes: []string{"agent.task.assigned"}, Enabled: true})
	must(e)
	exec(`UPDATE agent_tasks SET state='needs_attention' WHERE id=$1`, task.ID)
	first, ok, e := s.ClaimDuty(ctx)
	must(e)
	if !ok || first.Event.Duty == nil {
		t.Fatal("missing claim")
	}
	_, ok, e = s.ClaimDuty(ctx)
	must(e)
	if ok {
		t.Fatal("concurrent lease")
	}
	exec(`UPDATE agent_duty_deliveries SET next_attempt=now() WHERE id=$1`, first.ID)
	next, ok, e := s.ClaimDuty(ctx)
	must(e)
	if !ok || next.ID != first.ID || next.Attempt != 2 {
		t.Fatal("lease not recovered")
	}
	if e = s.FinishDuty(ctx, first.ID, first.Attempt, 200, true); !errors.Is(e, ErrConflict) {
		t.Fatal("late receipt accepted", e)
	}
	must(s.FinishDuty(ctx, next.ID, next.Attempt, 0, false))
	exec(`UPDATE notification_destinations SET enabled=false WHERE id=$1`, dest.ID)
	exec(`UPDATE agent_duty_deliveries SET next_attempt=now() WHERE id=$1`, first.ID)
	stale, _, e := s.ClaimDuty(ctx)
	must(e)
	if stale.Event.Duty != nil {
		t.Fatal("disabled destination reached")
	}
	p, e := s.ListAssignments(ctx, "owner", slug, task.ID, 0)
	must(e)
	if p.Events[0].Deliveries[0].State != "cancelled" {
		t.Fatal(p)
	}
	// Test history pagination with committed changes and no external sends.
	for i := 0; i < 52; i++ {
		exec(`UPDATE agent_tasks SET requested_by=CASE requested_by WHEN 'owner' THEN 'reviewer' ELSE 'owner' END WHERE id=$1`, task.ID)
	}
	p, e = s.ListAssignments(ctx, "owner", slug, task.ID, 0)
	must(e)
	if len(p.Events) != 50 || p.Before == "" {
		t.Fatal("first page")
	}
	tail, e := s.ListAssignments(ctx, "owner", slug, task.ID, p.Events[49].Seq)
	must(e)
	if len(tail.Events) == 0 || tail.Events[0].Seq >= p.Events[49].Seq {
		t.Fatal("missing historical events")
	}
}

func TestDutyRetryLimitAndClosure(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	dest, e := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "local", Provider: "webhook", SecretRef: "env:DUTY_LOCAL_ONLY", Enabled: true})
	must(e)
	_, e = s.CreateNotificationRoute(ctx, "owner", slug, domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: "team/repo", BranchGlob: "*", MinSeverity: "low", EventTypes: []string{"agent.task.assigned"}, Enabled: true})
	must(e)
	exec(`UPDATE agent_tasks SET state='needs_attention' WHERE id=$1`, task.ID)
	for attempt := 1; attempt <= 5; attempt++ {
		n, ok, err := s.ClaimDuty(ctx)
		must(err)
		if !ok || n.Event.Duty == nil || n.Attempt != attempt {
			t.Fatalf("missing attempt %d", attempt)
		}
		must(s.FinishDuty(ctx, n.ID, attempt, 503, false))
		exec(`UPDATE agent_duty_deliveries SET next_attempt=now() WHERE id=$1`, n.ID)
	}
	if _, ok, err := s.ClaimDuty(ctx); err != nil || ok {
		t.Fatal("exceeded retry cap", err)
	}
	exec(`UPDATE agent_tasks SET requested_by='owner' WHERE id=$1`, task.ID)
	exec(`UPDATE agent_tasks SET state='cancelled' WHERE id=$1`, task.ID)
	if _, ok, err := s.ClaimDuty(ctx); err != nil || ok {
		t.Fatal("closed duty still sends", err)
	}
	p, e := s.ListAssignments(ctx, "owner", slug, task.ID, 0)
	must(e)
	if len(p.Events) < 3 || p.Events[0].Kind != "closed" || len(p.Events[1].Deliveries) != 1 ||
		p.Events[1].Deliveries[0].State != "cancelled" || len(p.Events[2].Deliveries) != 1 {
		t.Fatal("lost closure or cancellation", p)
	}
	failed := p.Events[2].Deliveries[0]
	if failed.State != "failed" || failed.Attempt != 5 || failed.Code == nil || *failed.Code != 503 {
		t.Fatal("lost final receipt", failed)
	}
}
