package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/notification"
)

type localInbox struct{ received []string }

func (l *localInbox) Send(_ context.Context, d domain.NotificationDelivery) (int, error) {
	l.received = append(l.received, d.Recipient)
	return 200, nil
}

func TestDirectDutyMapping(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	dest, err := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "private", SecretRef: "env:LOCAL_DM", Provider: "slack_dm", Enabled: true})
	must(err)
	bind := func(actor, subject, address, version string) error {
		return s.ChangeNotificationIdentity(ctx, actor, slug, dest.ID, domain.IdentityChange{DestinationRevision: dest.Revision, Subject: subject, Recipient: address, ExpectedVersion: version, Revoke: address == ""})
	}
	lookup := func(subject string) domain.NotificationIdentity {
		list, e := s.ListNotificationIdentities(ctx, "owner", slug, dest.ID)
		must(e)
		for _, m := range list {
			if m.Subject == subject {
				return m
			}
		}
		return domain.NotificationIdentity{}
	}
	if _, e := s.ListNotificationIdentities(ctx, "reviewer", slug, dest.ID); !errors.Is(e, ErrForbidden) {
		t.Fatal(e)
	}
	if e := bind("reviewer", "reviewer", "U00000001", ""); !errors.Is(e, ErrForbidden) {
		t.Fatal(e)
	}
	if e := bind("owner", "reviewer", "C00000001", ""); !errors.Is(e, ErrInvalidNotification) {
		t.Fatal(e)
	}
	if e := bind("owner", "unknown", "U00000001", ""); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	must(bind("owner", "reviewer", "U00000001", ""))
	if e := bind("owner", "owner", "U00000001", ""); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if e := bind("owner", "reviewer", "U00000002", ""); !errors.Is(e, ErrRevisionConflict) {
		t.Fatal(e)
	}
	route := domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: "team/*", BranchGlob: "*", MinSeverity: "low", EventTypes: []string{"review.run.completed"}, Enabled: true}
	if _, e := s.CreateNotificationRoute(ctx, "owner", slug, route); !errors.Is(e, ErrInvalidNotification) {
		t.Fatal(e)
	}
	route.EventTypes = []string{"agent.task.assigned", "agent.task.reminder", "agent.task.escalated"}
	for i := 0; i < 2; i++ {
		_, e := s.CreateNotificationRoute(ctx, "owner", slug, route)
		must(e)
	}
	history := func() domain.AssignmentEvent {
		p, e := s.ListAssignments(ctx, "reviewer", slug, task.ID, 0)
		must(e)
		b, _ := json.Marshal(p)
		if strings.Contains(string(b), "U000000") {
			t.Fatal("external address in history")
		}
		return p.Events[0]
	}
	inbox := &localInbox{}
	worker := notification.DutyWorker{Store: s, Sender: inbox}
	deliver := func(want string) {
		worked, e := worker.DeliverOne(ctx)
		must(e)
		if !worked || len(inbox.received) != 1 || inbox.received[0] != want {
			t.Fatalf("expected %s got %v", want, inbox.received)
		}
		inbox.received = nil
		if worked, e = worker.DeliverOne(ctx); worked || e != nil {
			t.Fatal("duplicate delivery", e)
		}
	}
	exec(`UPDATE agent_tasks SET state='needs_attention' WHERE id=$1`, task.ID)
	deliver("U00000001")
	if got := history().Deliveries; len(got) != 1 || got[0].Subject != "reviewer" || got[0].State != "delivered" {
		t.Fatal(got)
	}
	exec(`UPDATE agent_duties SET due_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	e := history()
	if e.Supervisor != "owner" || len(e.Deliveries) != 2 {
		t.Fatal(e)
	}
	states := map[string]string{}
	for _, x := range e.Deliveries {
		states[x.Subject] = x.State
	}
	if states["owner"] != "unmapped" || states["reviewer"] != "pending" {
		t.Fatal(states)
	}
	must(bind("owner", "owner", "U00000002", ""))
	deliver("U00000001") // no backfill to newly bound coordinator
	exec(`UPDATE agent_tasks SET requested_by='owner' WHERE id=$1`, task.ID)
	old := lookup("owner")
	must(bind("owner", "owner", "U00000003", old.Version))
	if got := history().Deliveries; len(got) != 1 || got[0].State != "cancelled" {
		t.Fatal(got)
	}
	if worked, e := worker.DeliverOne(ctx); worked || e != nil {
		t.Fatal("stale binding reached", e)
	}
	if e := bind("owner", "owner", "", old.Version); !errors.Is(e, ErrRevisionConflict) {
		t.Fatal(e)
	}
	must(bind("owner", "owner", "", lookup("owner").Version))
	if lookup("owner").Recipient != "" {
		t.Fatal("revoke failed")
	}
	exec(`UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='reviewer'`, task.TenantID)
	exec(`UPDATE memberships SET active=true,deactivated_at=NULL,deactivated_by='' WHERE tenant_id=$1 AND subject='reviewer'`, task.TenantID)
	if lookup("reviewer").Recipient != "" {
		t.Fatal("disabled member retained address")
	}
	must(bind("owner", "reviewer", "U00000004", ""))
	exec(`UPDATE notification_destinations SET secret_ref='env:OTHER' WHERE id=$1`, dest.ID)
	if lookup("reviewer").Recipient != "" {
		t.Fatal("application changed but binding remained")
	}
}

type dmLoopback struct {
	local *http.Client
	host  string
}

func (c dmLoopback) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "slack.com" || r.URL.Path != "/api/chat.postMessage" {
		return nil, errors.New("unexpected request")
	}
	q := r.Clone(r.Context())
	q.URL.Host = c.host
	return c.local.Transport.RoundTrip(q)
}

func TestDirectAssignmentToLocalInbox(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	dest, err := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "private", SecretRef: "env:LOCAL_INBOX", Provider: "slack_dm", Enabled: true})
	must(err)
	_, err = s.CreateNotificationRoute(ctx, "owner", slug, domain.NotificationRouteInput{DestinationID: dest.ID, RepositoryGlob: "team/*", BranchGlob: "main", MinSeverity: "critical", EventTypes: []string{"agent.task.assigned", "agent.task.reminder"}, Enabled: true})
	must(err)
	for subject, recipient := range map[string]string{"owner": "U00000002", "reviewer": "U00000001"} {
		must(s.ChangeNotificationIdentity(ctx, "owner", slug, dest.ID, domain.IdentityChange{Subject: subject, Recipient: recipient, DestinationRevision: dest.Revision}))
	}
	t.Setenv("LOCAL_INBOX", `{"dm":{"tenant":"`+slug+`","provider":"slack_dm","bot_token":"fixture"}}`)
	var reviewer, owner atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Channel, Text string }
		if json.NewDecoder(r.Body).Decode(&payload) != nil || !strings.Contains(payload.Text, "https://console.invalid/"+slug+"/agent-work?task="+task.ID.String()) || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong message")
		}
		switch payload.Channel {
		case "U00000001":
			if reviewer.Add(1) == 1 {
				w.Write([]byte(`{"ok":false,"error":"rejected"}`))
				return
			}
		case "U00000002":
			owner.Add(1)
		default:
			t.Error("unmapped recipient")
		}
		w.Write([]byte(`{"ok":true,"channel":"D01234567"}`))
	}))
	defer srv.Close()
	worker := notification.DutyWorker{Store: s, AppURL: "https://console.invalid", Sender: notification.Sender{Resolver: notification.EnvResolver{}, Client: &http.Client{Transport: dmLoopback{srv.Client(), srv.Listener.Addr().String()}}}}
	// The open approval predates the route. A reminder targets both its developer
	// and the separate approver. A rejected DM must not retry the other person's.
	exec(`UPDATE agent_duties SET remind_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	for range 2 {
		worked, e := worker.DeliverOne(ctx)
		must(e)
		if !worked {
			t.Fatal("missing recipient")
		}
	}
	if owner.Load() != 1 || reviewer.Load() != 1 {
		t.Fatal("separate recipients not reached")
	}
	exec(`UPDATE agent_duty_deliveries SET next_attempt=now() WHERE destination_id=$1 AND state='pending'`, dest.ID)
	worked, e := worker.DeliverOne(ctx)
	must(e)
	if !worked || owner.Load() != 1 || reviewer.Load() != 2 {
		t.Fatal("retry reached wrong recipient")
	}
	p, e := s.ListAssignments(ctx, "reviewer", slug, task.ID, 0)
	must(e)
	if len(p.Events[0].Deliveries) != 2 {
		t.Fatal(p)
	}
	for _, x := range p.Events[0].Deliveries {
		if x.State != "delivered" || x.Attempt != map[string]int{"reviewer": 2, "owner": 1}[x.Subject] {
			t.Fatal(x)
		}
	}
}
