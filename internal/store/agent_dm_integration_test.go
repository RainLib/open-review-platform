package store

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/notification"
	"github.com/google/uuid"
)

func replyApp(t *testing.T, s *PostgresStore, slug string) domain.NotificationDestination {
	t.Helper()
	ctx := t.Context()
	n, err := s.CreateNotificationDestination(ctx, "owner", slug, domain.NotificationDestinationInput{Name: "inbox", Provider: "slack_dm", SecretRef: "env:REPLY_TEST", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for member, address := range map[string]string{"owner": "U00000001", "reviewer": "U00000002"} {
		if err = s.ChangeNotificationIdentity(ctx, "owner", slug, n.ID, domain.IdentityChange{Subject: member, Recipient: address, DestinationRevision: n.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = s.CreateNotificationRoute(ctx, "owner", slug, domain.NotificationRouteInput{DestinationID: n.ID, RepositoryGlob: "team/*", BranchGlob: "main", MinSeverity: "low", EventTypes: []string{"agent.task.assigned", "agent.task.reminder", "agent.task.escalated"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func claimReplies(t *testing.T, s *PostgresStore, slug string, n domain.NotificationDestination) map[string]domain.DirectReply {
	t.Helper()
	ctx := t.Context()
	result := map[string]domain.DirectReply{}
	for {
		item, ok, err := s.ClaimDuty(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if len(item.ReplyCode) != 12 {
			t.Fatal("missing code")
		}
		if err = s.FinishDuty(ctx, item.ID, item.Attempt, 200, true); err != nil {
			t.Fatal(err)
		}
		result[item.Recipient] = domain.DirectReply{Sender: item.Recipient, Tenant: slug, Provider: n.Provider, DestinationID: n.ID, DestinationRevision: n.Revision, Code: item.ReplyCode, EventID: uuid.NewString(), Decisions: true}
	}
	if result["U00000001"].Code == "" {
		t.Fatal("owner never received a code", result)
	}
	return result
}

func TestDMCallbackAndOrcaDispatch(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, _, exec, must := sessionFixture(t)
	n := replyApp(t, s, slug)
	t.Setenv("REPLY_TEST", fmt.Sprintf(`{"dm":{"tenant":"%s","provider":"slack_dm","bot_token":"local","app_id":"A1","replies":{"workspace":"T1","signing_secret":"fixture","decisions":true}}}`, slug))
	view := func() domain.AgentTaskDetail { d, e := s.GetAgentTask(ctx, "owner", slug, task.ID); must(e); return d }
	exec(`UPDATE agent_duties SET remind_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	msgs := make(chan string, 24)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Channel, Text string }
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			t.Error("payload")
		}
		if p.Channel == "U00000001" {
			msgs <- p.Text
		}
		fmt.Fprint(w, `{"ok":true,"channel":"D1"}`)
	}))
	defer srv.Close()
	sender := notification.Sender{Resolver: notification.EnvResolver{}, EnableReplies: true, Client: &http.Client{Transport: dmLoopback{srv.Client(), srv.Listener.Addr().String()}}}
	worker := notification.DutyWorker{Store: s, Sender: sender}
	feedback := notification.FeedbackWorker{Store: s, Sender: sender}
	deliver := func(command string) string {
		for {
			ok, e := worker.DeliverOne(ctx)
			must(e)
			if !ok {
				break
			}
		}
		if len(msgs) != 1 {
			t.Fatal("expected handler DM")
		}
		text := <-msgs
		_, rest, found := strings.Cut(text, "\n"+command+" ")
		if !found || strings.Contains(text, "private-question") {
			t.Fatal("invalid DM")
		}
		return strings.Fields(rest)[0]
	}
	handler := notification.ReplyHandler{Store: s, Resolver: notification.EnvResolver{}}.Routes()
	send := func(event, user, text string) {
		body, _ := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T1", "api_app_id": "A1", "event_id": event, "event": map[string]string{"type": "message", "channel": "D01", "channel_type": "im", "user": user, "text": text}})
		req := httptest.NewRequest("POST", "/v1/dm/"+n.ID.String(), strings.NewReader(string(body)))
		ts := fmt.Sprint(time.Now().Unix())
		mac := hmac.New(sha256.New, []byte("fixture"))
		mac.Write(append([]byte("v0:"+ts+":"), body...))
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatal("callback", rec.Code)
		}
	}
	code := deliver("批准计划")
	send("foreign", "U00000002", "批准计划 "+code)
	if view().Task.State != "awaiting_approval" {
		t.Fatal("wrong sender")
	}
	send("approve", "U00000001", "批准计划 "+code)
	send("approve", "U00000001", "批准计划 "+code)
	if view().Task.State != "execution_queued" {
		t.Fatal("plan not approved")
	}
	ok, e := feedback.DeliverOne(ctx)
	must(e)
	if !ok || len(msgs) != 1 || !strings.Contains(<-msgs, "已批准计划") {
		t.Fatal("missing approval receipt")
	}
	if ok, e = feedback.DeliverOne(ctx); e != nil || ok {
		t.Fatal("duplicate receipt", e)
	}
	a, err := s.ClaimAgentTaskAttempt(ctx, "test", domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: view().Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}, time.Minute)
	must(err)
	exec(`INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_lab','task_lab',$2,'east')`, a.ID, "ctx_"+a.ID.String())
	q := uuid.New()
	exec(`INSERT INTO agent_orca_questions(id,attempt_id,task_revision,question,expires_at) VALUES($1,$2,$3,'private-question',now()+interval '55 seconds')`, q, a.ID, view().Task.Revision)
	current := deliver("答复")
	send("old", "U00000001", "答复 "+code+" wrong")
	send("answer", "U00000001", "答复 "+current+" private-choice")
	send("answer", "U00000001", "答复 "+current+" altered")
	var answer, actor string
	must(s.pool.QueryRow(ctx, "SELECT answer,answered_by FROM agent_orca_questions WHERE id=$1 AND state='answered'", q).Scan(&answer, &actor))
	if answer != "private-choice" || actor != "owner" {
		t.Fatal("wrong question or actor")
	}
	for _, want := range []string{"过期", "已记录答复"} {
		ok, e = feedback.DeliverOne(ctx)
		must(e)
		if !ok || len(msgs) != 1 || !strings.Contains(<-msgs, want) {
			t.Fatal("wrong receipt", want)
		}
	}
	raw, _ := json.Marshal(view().Assignments)
	if strings.Contains(string(raw), "private-choice") || strings.Contains(string(raw), current) || !strings.Contains(string(raw), `"feedback":"delivered"`) {
		t.Fatal("unsafe history")
	}
}

func TestDMFollowupAndHandoff(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	n := replyApp(t, s, slug)
	exec(`UPDATE agent_duties SET remind_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	codes := claimReplies(t, s, slug, n)
	developer := codes["U00000002"]
	handler := codes["U00000001"]
	send := func(in domain.DirectReply, cmd, text, want string) {
		in.EventID = uuid.NewString()
		in.Command, in.Text = cmd, text
		must(s.ApplyDirectReply(ctx, in))
		var got string
		must(s.pool.QueryRow(ctx, `SELECT result FROM agent_dm_replies ORDER BY created_at DESC LIMIT 1`).Scan(&got))
		if got != want {
			t.Fatal(cmd, want, got)
		}
	}
	send(developer, "ack", "", "applied")
	send(developer, "note", "local-only note", "applied")
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'observer','viewer',true)`, task.TenantID)
	for _, who := range []string{"owner", "reviewer", "observer"} {
		page, e := s.ListAssignments(ctx, who, slug, task.ID, 0)
		must(e)
		body, _ := json.Marshal(page)
		if strings.Contains(string(body), "local-only note") != (who != "observer") {
			t.Fatal("note visibility", who)
		}
	}
	send(developer, "approve_plan", "", "forbidden")
	handler.Decisions = false
	send(handler, "approve_plan", "", "forbidden")
	send(developer, "request_takeover", "", "applied")
	current := claimReplies(t, s, slug, n)
	send(current["U00000001"], "decline_takeover", "", "applied")
	send(developer, "ack", "", "stale")
	// Revoking a binding drops pending feedback and invalidates old codes.
	list, e := s.ListNotificationIdentities(ctx, "owner", slug, n.ID)
	must(e)
	for _, m := range list {
		if m.Subject == "reviewer" {
			must(s.ChangeNotificationIdentity(ctx, "owner", slug, n.ID, domain.IdentityChange{Subject: m.Subject, ExpectedVersion: m.Version, DestinationRevision: n.Revision, Revoke: true}))
		}
	}
	developer.Command = "ack"
	must(s.ApplyDirectReply(ctx, developer))
	var count int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM agent_dm_replies").Scan(&count))
	if count != 7 {
		t.Fatal(count)
	}
	for {
		item, ok, e := s.ClaimReplyFeedback(ctx)
		must(e)
		if !ok {
			break
		}
		if item.ReplyFeedback != nil {
			if item.Recipient != "U00000001" {
				t.Fatal("stale recipient")
			}
			must(s.FinishReplyFeedback(ctx, item.ID, item.Attempt, true))
		}
	}
}

func TestDMClarify(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, node, _, must := sessionFixture(t)
	n := replyApp(t, s, slug)
	_, e := s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()})
	must(e)
	job, e := s.ClaimAnalysis(ctx, node)
	must(e)
	must(s.BindAnalysis(ctx, node, job, "origin", "first"))
	must(s.FinishAnalysis(ctx, node, job, "completed", `{"question":"private clarification?","analysis":"summary"}`))
	reply := claimReplies(t, s, slug, n)["U00000001"]
	reply.Command = "answer"
	reply.Text = "keep three years"
	must(s.ApplyDirectReply(ctx, reply))
	var content string
	must(s.pool.QueryRow(ctx, `SELECT v.instruction FROM agent_session_questions q JOIN agent_session_turns v ON v.id=q.answer_turn WHERE q.plan_id=$1 AND q.state='answered' AND q.answered_by='owner'`, plan.ID).Scan(&content))
	if content != reply.Text {
		t.Fatal("missing analysis response")
	}
}

func TestDMTimeAndRecipientFences(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	n := replyApp(t, s, slug)
	exec(`UPDATE agent_duties SET remind_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	code := claimReplies(t, s, slug, n)["U00000001"]
	send := func(want string) {
		code.Command = "ack"
		code.EventID = uuid.NewString()
		must(s.ApplyDirectReply(ctx, code))
		var result string
		must(s.pool.QueryRow(ctx, "SELECT result FROM agent_dm_replies ORDER BY created_at DESC LIMIT 1").Scan(&result))
		if result != want {
			t.Fatal(result, want)
		}
	}
	exec(`UPDATE agent_duties SET due_at=now(),next_check=now() WHERE task_id=$1`, task.ID)
	must(s.TickDuties(ctx))
	send("applied")
	latest := claimReplies(t, s, slug, n)["U00000001"]
	send("stale")
	code = latest
	exec(`UPDATE agent_duty_deliveries SET updated_at=now()-interval '25 hours' WHERE reply_code=$1`, code.Code)
	send("stale")
	var stale int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM agent_dm_replies WHERE result='stale'").Scan(&stale))
	if stale != 2 {
		t.Fatal(stale)
	}
}

func TestDMApproveHandoffAndFeedbackRetry(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	n := replyApp(t, s, slug)
	request := uuid.New()
	_, err := s.ManageAgentSession(ctx, "reviewer", slug, task.ID, domain.SessionAction{Action: "request_takeover", RequestID: request, Revision: task.Revision})
	must(err)
	in := claimReplies(t, s, slug, n)["U00000001"]
	in.Command = "approve_takeover"
	must(s.ApplyDirectReply(ctx, in))
	first, ok, err := s.ClaimReplyFeedback(ctx)
	must(err)
	if !ok || first.ReplyFeedback == nil || first.ReplyFeedback.Result != "applied" || first.Attempt != 1 {
		t.Fatal("missing approval receipt")
	}
	must(s.FinishReplyFeedback(ctx, first.ID, first.Attempt, false))
	if _, ok, err = s.ClaimReplyFeedback(ctx); err != nil || ok {
		t.Fatal("backoff skipped", err)
	}
	exec(`UPDATE agent_dm_replies SET next_attempt=now() WHERE id=$1`, first.ID)
	retry, ok, err := s.ClaimReplyFeedback(ctx)
	must(err)
	if !ok || retry.ID != first.ID || retry.Attempt != 2 {
		t.Fatal("unexpected retry")
	}
	must(s.FinishReplyFeedback(ctx, retry.ID, retry.Attempt, true))
	must(s.ApplyDirectReply(ctx, in))
	var count int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM agent_dm_replies").Scan(&count))
	d, err := s.GetAgentTask(ctx, "reviewer", slug, task.ID)
	must(err)
	if count != 1 || d.Task.Flow.Action != "reconcile" || d.Task.State != "cancelled" {
		t.Fatal("handoff must await reconciliation and issue only one receipt")
	}
}
