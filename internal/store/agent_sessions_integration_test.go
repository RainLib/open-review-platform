package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func sessionFixture(t *testing.T) (*PostgresStore, string, domain.AgentTask, domain.AgentTaskPlan, domain.AnalysisNode, func(string, ...any), func(error)) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, isolatedQueueDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	tenant, installation := uuid.New(), uuid.New()
	slug := "preflight-" + tenant.String()[:8]
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Preflight fixture')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true),($1,'reviewer','reviewer',true)`, tenant)
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github',$3,'team/repo','https://api.github.com','fixture','verified')`, installation, tenant, installation.String())
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 2, MaxTaskAttempts: 3}
	if _, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow}); err != nil {
		t.Fatal(err)
	}
	task, plan := sessionTask(t, s, slug, 18)
	n := domain.AnalysisNode{Name: "pool1", TenantID: tenant, InstallationID: installation, Repository: task.Repository, Profile: "fixed", PoolKey: "compatible", InstanceID: uuid.New(), Capacity: 2}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(s.RegisterAnalysisNode(ctx, n))
	if !errors.Is(s.RegisterAnalysisNode(ctx, n), ErrConflict) {
		t.Fatal("duplicate runtime")
	}
	must(s.HeartbeatAnalysis(ctx, n, false))
	return s, slug, task, plan, n, exec, must
}
func TestAgentSessions(t *testing.T) {
	ctx := context.Background()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	a := domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()}
	act := func() (domain.SessionReceipt, error) { return s.ManageAgentSession(ctx, "owner", slug, task.ID, a) }
	if _, e := s.ManageAgentSession(ctx, "reviewer", slug, task.ID, a); !errors.Is(e, ErrForbidden) {
		t.Fatal(e)
	}
	r, e := act()
	must(e)
	replay, e := act()
	must(e)
	if r != replay {
		t.Fatal("duplicated")
	}
	a.RequestID = uuid.New()
	if _, e = act(); !errors.Is(e, ErrConflict) {
		t.Fatal("parallel analysis")
	}
	j, e := s.ClaimAnalysis(ctx, n)
	must(e)
	if j.SessionReceipt != r || j.ThreadID != "" || !strings.Contains(j.Plan, "retry") {
		t.Fatal(j)
	}
	if _, e = s.ClaimAnalysis(ctx, n); !errors.Is(e, ErrNoQueuedAgentTask) {
		t.Fatal(e)
	}
	must(s.BindAnalysis(ctx, n, j, "thread1", ""))
	must(s.BindAnalysis(ctx, n, j, "thread1", "native1"))
	stats, e := s.AnalysisStatus(ctx, n)
	must(e)
	if len(stats) != 1 || stats[0].Active != 1 || stats[0].Threads != 1 || !stats[0].Online || stats[0].Capacity != 2 {
		t.Fatal(stats)
	}
	other := n
	other.TenantID = uuid.New()
	stats, e = s.AnalysisStatus(ctx, other)
	must(e)
	if len(stats) != 0 {
		t.Fatal("tenant boundary")
	}
	must(s.FinishAnalysis(ctx, n, j, "completed", "finding"))
	a.Action = "verification"
	a.SessionID = r.SessionID
	r, e = act()
	must(e)
	j, e = s.ClaimAnalysis(ctx, n)
	must(e)
	if j.ThreadID != "thread1" || j.Previous != "finding" {
		t.Fatal("lost thread")
	}
	must(s.BindAnalysis(ctx, n, j, "thread1", "native2"))
	a.Action = "interrupt"
	a.TurnID = r.TurnID
	_, e = act()
	must(e)
	active, e := s.AnalysisActive(ctx, n, j)
	must(e)
	if active {
		t.Fatal("not stopped")
	}
	must(s.FinishAnalysis(ctx, n, j, "completed", "late"))
	d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if len(d.Sessions) != 1 || len(d.Sessions[0].Turns) != 2 || d.Sessions[0].Turns[0].Result != "" || d.Sessions[0].Turns[0].State != "interrupted" || d.Sessions[0].Turns[1].Result != "finding" || len(d.Attempts) != 0 || !d.AnalysisAvailable {
		t.Fatal(d.Sessions)
	}
	a = domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()}
	_, e = act()
	must(e)
	j, e = s.ClaimAnalysis(ctx, n)
	must(e)
	exec("UPDATE agent_session_nodes SET heartbeat=now()-interval '1 minute'")
	next := n
	next.InstanceID = uuid.New()
	must(s.RegisterAnalysisNode(ctx, next))
	must(s.HeartbeatAnalysis(ctx, next, false))
	if !errors.Is(s.FinishAnalysis(ctx, n, j, "completed", "late"), ErrAgentTaskClaimLost) {
		t.Fatal("lost lease")
	}
	a.RequestID = uuid.New()
	_, e = act()
	must(e)
	j, e = s.ClaimAnalysis(ctx, next)
	must(e)
	must(s.BindAnalysis(ctx, next, j, "thread3", "turn3"))
	_, e = s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(e)
	must(s.FinishAnalysis(ctx, next, j, "completed", "late"))
	d, e = s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if d.Sessions[0].Turns[0].State != "obsolete" || d.Sessions[1].Turns[0].State != "lost" || d.AnalysisAvailable {
		t.Fatal(d.Sessions)
	}
	must(s.HeartbeatAnalysis(ctx, next, true))
	b := OrcaBinding{Native: "orca-chat", Worktree: "project-private-path"}
	wrong := next
	wrong.Repository = "wrong"
	if _, e = s.AttachOrca(ctx, wrong, task.ID, b, "working"); !errors.Is(e, ErrConflict) {
		t.Fatal("wrong repo")
	}
	b.ID, e = s.AttachOrca(ctx, next, task.ID, b, "working")
	must(e)
	bs, e := s.OrcaBindings(ctx, next)
	must(e)
	if len(bs) != 1 || bs[0] != b {
		t.Fatal(bs)
	}
	must(s.RecordOrca(ctx, b, "waiting"))
	must(s.RecordOrca(ctx, b, "waiting"))
	var count int
	must(s.pool.QueryRow(ctx, "SELECT count(*) FROM agent_session_events WHERE session_id=$1", b.ID).Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
	d, e = s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if d.Sessions[0].Observation != "waiting" {
		t.Fatal(d.Sessions)
	}
	_, e = s.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "detach", SessionID: b.ID})
	must(e)
	must(s.RecordOrca(ctx, b, "done"))
	bs, e = s.OrcaBindings(ctx, next)
	must(e)
	if len(bs) != 0 {
		t.Fatal("detached session still observed")
	}
	d, e = s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	for _, session := range d.Sessions {
		if session.ID == b.ID && (!session.Detached || session.Observation != "waiting") {
			t.Fatal(session)
		}
	}
}

func TestSessionQuestionsAndTakeover(t *testing.T) {
	ctx := context.Background()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	exec(`INSERT INTO provider_actor_mappings(tenant_id,provider,external_id,subject) VALUES($1,'github','coord-owner','owner'),($1,'github','coord-reviewer','reviewer')`, task.TenantID)
	event := domain.AgentTaskCommandEvent{Provider: "github", APIBaseURL: task.APIBaseURL, InstallationExternalID: n.InstallationID.String(), Repository: n.Repository, IssueNumber: task.OriginNumber, IssueTitle: "Fix bounded retry status in the worker", IssueBody: "Observed behavior: final failures disappear. Expected behavior: retain the final failure and retry exactly twice.\n## Acceptance criteria\n- Retry exactly twice\n- Show the final failure", IssueRevision: task.OriginRevision, ActorExternalID: "coord-owner", DeliveryID: uuid.NewString(), CommentExternalID: "1001", Body: "@openreview status"}
	_, err := s.ProcessAgentTaskCommand(ctx, event, "status", event.Body)
	must(err)
	event.Body = "@openreview analyze " + plan.ID.String()
	event.DeliveryID = uuid.NewString()
	event.CommentExternalID = "1009"
	intent, norm, valid := domain.ParseSessionCommand(event.Body)
	if !valid {
		t.Fatal("analysis command")
	}
	ack, err := s.ProcessAgentTaskCommand(ctx, event, intent.Action, norm)
	must(err)
	if !ack.Accepted {
		t.Fatal(ack)
	}
	j, err := s.ClaimAnalysis(ctx, n)
	must(err)
	r := j.SessionReceipt
	must(s.BindAnalysis(ctx, n, j, "origin", "first"))
	result := `{"question":"private clarification?","analysis":"summary"}`
	must(s.FinishAnalysis(ctx, n, j, "completed", result))
	d, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	q := d.Sessions[0].Question
	if d.Task.Flow == nil || d.Task.Flow.Action != "clarify" || d.Task.Flow.Due == nil {
		t.Fatalf("clarification did not take priority over approval: %+v", d.Task.Flow)
	}
	if q == nil || q.Text != "private clarification?" {
		t.Fatal(q)
	}
	var notice string
	must(s.pool.QueryRow(ctx, `SELECT payload->>'body' FROM outbox_messages WHERE aggregate_id=$1`, q.ID).Scan(&notice))
	if strings.Contains(notice, q.Text) || !strings.Contains(notice, q.ID.String()) {
		t.Fatal("unsafe notice", notice)
	}
	if _, e := s.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision}); !errors.Is(e, ErrConflict) {
		t.Fatal("pending question approval", e)
	}
	event.Body = "@openreview answer " + q.ID.String() + " keep three years"
	act, safe, ok := domain.ParseSessionCommand(event.Body)
	if !ok || strings.Contains(safe, "three") {
		t.Fatal(safe)
	}
	send := func() domain.AgentTaskCommandOutcome {
		t.Helper()
		o, e := s.ProcessAgentTaskCommand(ctx, event, act.Action, safe)
		must(e)
		return o
	}
	event.ActorExternalID = "coord-reviewer"
	event.DeliveryID = uuid.NewString()
	event.CommentExternalID = "1002"
	if send().Accepted {
		t.Fatal("wrong role")
	}
	event.ActorExternalID = "coord-owner"
	event.DeliveryID = uuid.NewString()
	event.CommentExternalID = "1003"
	title := event.IssueTitle
	event.IssueTitle += " changed"
	event.IssueRevision = domain.AgentIssueRevision(event.Provider, event.APIBaseURL, event.Repository, event.IssueNumber, event.IssueTitle, event.IssueBody)
	if send().Accepted {
		t.Fatal("wrong revision")
	}
	event.IssueTitle = title
	event.IssueRevision = task.OriginRevision
	event.DeliveryID = uuid.NewString()
	event.CommentExternalID = "1004"
	if !send().Accepted || !send().Duplicate {
		t.Fatal("receipt")
	}
	event.DeliveryID = uuid.NewString()
	if !send().Duplicate {
		t.Fatal("duplicate comment")
	}
	event.DeliveryID = uuid.NewString()
	event.CommentExternalID = "1005"
	if send().Accepted {
		t.Fatal("answered twice")
	}
	j, err = s.ClaimAnalysis(ctx, n)
	must(err)
	if j.SessionID != r.SessionID || j.ThreadID != "origin" || j.Instruction != "keep three years" || j.Previous != result {
		t.Fatal(j)
	}
	must(s.BindAnalysis(ctx, n, j, "origin", "second"))
	must(s.FinishAnalysis(ctx, n, j, "completed", "clarified"))
	a := domain.SessionAction{Action: "followup", PlanID: plan.ID, SessionID: r.SessionID, RequestID: uuid.New(), Text: "review constraints"}
	_, err = s.ManageAgentSession(ctx, "owner", slug, task.ID, a)
	must(err)
	j, err = s.ClaimAnalysis(ctx, n)
	must(err)
	must(s.BindAnalysis(ctx, n, j, "origin", "third"))
	a = domain.SessionAction{Action: "takeover", Revision: task.Revision + 1, RequestID: uuid.New()}
	if _, err = s.ManageAgentSession(ctx, "owner", slug, task.ID, a); !errors.Is(err, ErrConflict) {
		t.Fatal("stale takeover")
	}
	a.Revision = task.Revision
	_, err = s.ManageAgentSession(ctx, "owner", slug, task.ID, a)
	must(err)
	active, err := s.AnalysisActive(ctx, n, j)
	must(err)
	if active {
		t.Fatal("late job active")
	}
	must(s.FinishAnalysis(ctx, n, j, "completed", "late"))
	d, err = s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	if d.Handoff == nil || d.Handoff.Actor != "owner" || d.Task.State != "cancelled" || d.Sessions[0].Turns[0].Result != "" {
		t.Fatal("takeover failed")
	}
}

func TestSessionFailover(t *testing.T) {
	ctx := context.Background()
	s, slug, task, plan, n, exec, must := sessionFixture(t)
	enqueue := func(a domain.SessionAction) domain.SessionReceipt {
		t.Helper()
		r, e := s.ManageAgentSession(ctx, "owner", slug, task.ID, a)
		must(e)
		return r
	}
	r := enqueue(domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()})
	j, err := s.ClaimAnalysis(ctx, n)
	must(err)
	must(s.BindAnalysis(ctx, n, j, "first", "a"))
	must(s.FinishAnalysis(ctx, n, j, "completed", "retained"))
	r = enqueue(domain.SessionAction{Action: "followup", PlanID: plan.ID, SessionID: r.SessionID, Text: "preserve", RequestID: uuid.New()})
	j, err = s.ClaimAnalysis(ctx, n)
	must(err)
	must(s.BindAnalysis(ctx, n, j, "first", "b"))
	second := n
	second.Name = "second"
	second.Profile = "second"
	second.InstanceID = uuid.New()
	third := second
	third.Name = "third"
	third.InstanceID = uuid.New()
	wrong := second
	wrong.Name = "wrong"
	wrong.InstanceID = uuid.New()
	wrong.PoolKey = "incompatible"
	for _, node := range []domain.AnalysisNode{second, third, wrong} {
		must(s.RegisterAnalysisNode(ctx, node))
		must(s.HeartbeatAnalysis(ctx, node, false))
	}
	exec("UPDATE agent_session_nodes SET heartbeat=now()-interval '1 minute' WHERE node_id=$1", n.Name)
	must(s.HeartbeatAnalysis(ctx, wrong, false))
	if _, err = s.ClaimAnalysis(ctx, wrong); !errors.Is(err, ErrNoQueuedAgentTask) {
		t.Fatal("profile leak", err)
	}
	ch := make(chan error, 2)
	for _, node := range []domain.AnalysisNode{second, third} {
		go func() { ch <- s.HeartbeatAnalysis(ctx, node, false) }()
	}
	must(<-ch)
	must(<-ch)
	if e := s.FinishAnalysis(ctx, n, j, "completed", "old"); !errors.Is(e, ErrAgentTaskClaimLost) {
		t.Fatal("old write accepted", e)
	}
	var replacement domain.AnalysisJob
	var owner domain.AnalysisNode
	count := 0
	for _, node := range []domain.AnalysisNode{second, third} {
		next, e := s.ClaimAnalysis(ctx, node)
		if errors.Is(e, ErrNoQueuedAgentTask) {
			continue
		}
		must(e)
		count++
		replacement = next
		owner = node
	}
	if count != 1 || replacement.SessionID == r.SessionID || replacement.Previous != "retained" || replacement.Instruction != "preserve" || replacement.ThreadID != "" {
		t.Fatal(count, replacement)
	}
	must(s.PauseNode(ctx, owner, true))
	active, e := s.AnalysisActive(ctx, owner, replacement)
	must(e)
	if !active {
		t.Fatal("drain interrupted active turn")
	}
	must(s.BindAnalysis(ctx, owner, replacement, "new", "c"))
	must(s.FinishAnalysis(ctx, owner, replacement, "completed", "new"))
	must(s.PauseNode(ctx, owner, false))
	d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if len(d.Sessions) != 2 || d.Sessions[0].ParentID == nil || *d.Sessions[0].ParentID != r.SessionID || d.Sessions[0].Turns[0].RetryOf == nil || *d.Sessions[0].Turns[0].RetryOf != r.TurnID {
		t.Fatal(d.Sessions)
	}
}

func TestSessionEmployeeTakeover(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	in := domain.SessionAction{Action: "request_takeover", Revision: task.Revision, RequestID: uuid.New()}
	act := func(actor string) error { _, err := s.ManageAgentSession(ctx, actor, slug, task.ID, in); return err }
	queue := func(want string) {
		t.Helper()
		page, err := s.ListAgentTasksWaiting(ctx, "owner", slug, 10, uuid.Nil)
		must(err)
		if want == "" {
			if len(page.Tasks) != 0 {
				t.Fatalf("unexpected pending tasks: %d", len(page.Tasks))
			}
			return
		}
		if len(page.Tasks) != 1 || page.Tasks[0].ID != task.ID || page.Tasks[0].Flow == nil || page.Tasks[0].Flow.Action != want {
			t.Fatalf("expected %q: %+v", want, page.Tasks)
		}
	}
	if _, err := s.ListAgentTasksWaiting(ctx, "outsider", slug, 10, uuid.Nil); err == nil {
		t.Fatal("non-member could read queue")
	}
	queue("approve")
	request := PersonalCommand{Action: "request", Task: task.ID, Revision: in.Revision, Request: in.RequestID}
	_, err := s.PersonalOrca(ctx, "reviewer", slug, request)
	must(err)
	_, err = s.PersonalOrca(ctx, "reviewer", slug, request)
	must(err)
	queue("handoff")
	req, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	if req.HandoffRequest == nil || req.HandoffRequest.State != "requested" || req.Task.State != task.State {
		t.Fatal("request changed writer")
	}
	in.HandoffID = in.RequestID
	in.RequestID = uuid.New()
	in.Action = "approve_takeover"
	if !errors.Is(act("reviewer"), ErrForbidden) {
		t.Fatal("reviewer approved own request")
	}
	exec(`UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='reviewer'`, task.TenantID)
	if !errors.Is(act("owner"), ErrConflict) {
		t.Fatal("inactive employee")
	}
	exec(`UPDATE memberships SET active=true,deactivated_at=NULL,deactivated_by='' WHERE tenant_id=$1 AND subject='reviewer'`, task.TenantID)
	must(act("owner"))
	must(act("owner"))
	req, err = s.GetAgentTask(ctx, "reviewer", slug, task.ID)
	must(err)
	if req.Handoff == nil || req.Handoff.Actor != "reviewer" || req.HandoffRequest.State != "reconciling" || req.Task.State != "cancelled" {
		t.Fatal("automation not revoked")
	}
	queue("reconcile")
	early := PersonalCommand{Action: "bind", Task: task.ID, Revision: req.Task.Revision, Handoff: req.HandoffRequest.ID, Workspace: strings.Repeat("c", 64), Branch: "employee/fix", Head: strings.Repeat("b", 40)}
	if _, err = s.PersonalOrca(ctx, "reviewer", slug, early); !errors.Is(err, ErrConflict) {
		t.Fatal("premature bind", err)
	}
	in.Revision = req.Task.Revision
	in.RequestID = uuid.New()
	in.Action = "confirm_takeover"
	if !errors.Is(act("owner"), ErrInvalidAgentTask) {
		t.Fatal("missing checks accepted")
	}
	in.Text = "Worker stopped, no remote branch or draft, local recovery at approved base."
	must(act("owner"))
	req, err = s.GetAgentTask(ctx, "reviewer", slug, task.ID)
	must(err)
	if req.HandoffRequest.State != "ready" || req.HandoffRequest.Evidence != in.Text || len(req.Receipts) != 3 {
		t.Fatal("missing handoff receipt")
	}
	queue("")
	bind := early
	bind.Revision = req.Task.Revision
	for _, actor := range []string{"owner", "foreign"} {
		if _, err = s.PersonalOrca(ctx, actor, slug, bind); err == nil {
			t.Fatal("bound other user's handoff")
		}
	}
	_, err = s.PersonalOrca(ctx, "reviewer", slug, bind)
	must(err)
	_, err = s.PersonalOrca(ctx, "reviewer", slug, bind)
	must(err)
	bind.Action = "report"
	if _, err = s.PersonalOrca(ctx, "reviewer", slug, bind); !errors.Is(err, ErrConflict) {
		t.Fatal("unchanged", err)
	}
	bind.Head = strings.Repeat("d", 40)
	bind.Branch = "employee/unrelated"
	if _, err = s.PersonalOrca(ctx, "reviewer", slug, bind); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong branch", err)
	}
	bind.Branch = "employee/fix"
	_, err = s.PersonalOrca(ctx, "reviewer", slug, bind)
	must(err)
	_, err = s.PersonalOrca(ctx, "reviewer", slug, PersonalCommand{Action: "list"})
	must(err)
}

func TestAnalysisPermit(t *testing.T) {
	ctx := t.Context()
	db, slug, task, plan, node, _, must := sessionFixture(t)
	d, e := db.GetAgentTask(ctx, "reviewer", slug, task.ID)
	must(e)
	if d.Automation == nil || d.Automation.Analysis == nil || d.Automation.Analysis.Outcome != "eligible" {
		t.Fatalf("expected low risk analysis: %+v %+v", d.Automation, d.Classifications)
	}
	cmd := domain.SessionAction{Action: "permit_analysis", Revision: d.Task.Revision, PlanID: plan.ID, PermitID: plan.ID, RequestID: uuid.New(), Digest: plan.PlanSHA256}
	call := func(user string) error { _, e := db.ManageAgentSession(ctx, user, slug, task.ID, cmd); return e }
	if !errors.Is(call("reviewer"), ErrForbidden) {
		t.Fatal("reviewer authorized itself")
	}
	must(call("owner"))
	cmd.PermitID = cmd.RequestID
	cmd.RequestID = uuid.New()
	cmd.Action = "use_analysis"
	cmd.Digest = "bad"
	if !errors.Is(call("reviewer"), ErrConflict) {
		t.Fatal("wrong digest")
	}
	cmd.Digest = plan.PlanSHA256
	must(call("reviewer"))
	cmd.RequestID = uuid.New()
	if !errors.Is(call("reviewer"), ErrConflict) {
		t.Fatal("duplicate")
	}
	j, e := db.ClaimAnalysis(ctx, node)
	must(e)
	if j.Purpose != "analysis" {
		t.Fatal(j.Purpose)
	}
	cmd.Action = "revoke_analysis"
	must(call("owner"))
	live, e := db.AnalysisActive(ctx, node, j)
	must(e)
	if live {
		t.Fatal("revoked permit remained live")
	}
	d, e = db.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if d.Task.State != "awaiting_approval" || len(d.Attempts) > 0 {
		t.Fatal("analysis approved coding")
	}
}

func TestAnalysisPermitFences(t *testing.T) {
	for _, reason := range []string{"expired", "policy", "operator", "reviewer"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			db, slug, task, plan, node, exec, must := sessionFixture(t)
			id := uuid.New()
			cmd := domain.SessionAction{Action: "permit_analysis", RequestID: id, PermitID: plan.ID, PlanID: plan.ID, Digest: plan.PlanSHA256, Revision: task.Revision}
			_, e := db.ManageAgentSession(ctx, "owner", slug, task.ID, cmd)
			must(e)
			cmd.Action = "use_analysis"
			cmd.RequestID = uuid.New()
			cmd.PermitID = id
			_, e = db.ManageAgentSession(ctx, "reviewer", slug, task.ID, cmd)
			must(e)
			switch reason {
			case "expired":
				exec(`UPDATE agent_analysis_permits SET expires_at=now()-interval '1 minute' WHERE id=$1`, id)
			case "policy":
				exec(`UPDATE agent_task_policies SET revision=revision+1 WHERE tenant_id=$1`, node.TenantID)
			case "operator":
				exec(`UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='admin' WHERE tenant_id=$1 AND subject='owner'`, node.TenantID)
			case "reviewer":
				exec(`UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='admin' WHERE tenant_id=$1 AND subject='reviewer'`, node.TenantID)
			}
			if _, e = db.ClaimAnalysis(ctx, node); !errors.Is(e, ErrNoQueuedAgentTask) {
				t.Fatal("stale preauthorization executed", e)
			}
		})
	}
}

func sessionTask(t *testing.T, s *PostgresStore, slug string, number int) (domain.AgentTask, domain.AgentTaskPlan) {
	t.Helper()
	return sessionTaskForRepository(t, s, slug, "team/repo", number)
}
func sessionTaskForRepository(t *testing.T, s *PostgresStore, slug, repository string, number int) (domain.AgentTask, domain.AgentTaskPlan) {
	t.Helper()
	ctx := t.Context()
	issue := domain.AgentTaskIssueSnapshot{Title: "Fix bounded retry status in the worker", Body: "Observed behavior: final failures disappear. Expected behavior: retain the final failure and retry exactly twice.\n## Acceptance criteria\n- Retry exactly twice\n- Show the final failure"}
	input := domain.AgentTaskInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: repository, OriginKind: "issue", OriginNumber: number, Intent: "implement"}
	input.OriginRevision = domain.AgentIssueRevision(input.Provider, input.APIBaseURL, input.Repository, number, issue.Title, issue.Body)
	issue.Revision = input.OriginRevision
	task, err := s.CreateAgentTask(ctx, "reviewer", slug, input)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat("a", 40), Issue: &issue}
	sections, err := (agentplan.Planner{}).Generate(ctx, task, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.GeneratedPlan = &sections
	if _, err = s.RecordAgentTaskSourceSnapshot(ctx, task.ID, snapshot); err != nil {
		t.Fatal(err)
	}
	detail, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan := detail.Plans[0]

	return detail.Task, plan
}

func TestAnalysisConcurrentAdmission(t *testing.T) {
	ctx := t.Context()
	db, slug, task, plan, n, _, must := sessionFixture(t)
	for i := 0; i < 3; i++ {
		if i > 0 {
			task, plan = sessionTask(t, db, slug, 18+i)
		}
		_, err := db.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()})
		must(err)
	}
	n.Capacity = 32 // A caller cannot raise a two-slot registration.
	type result struct {
		job domain.AnalysisJob
		err error
	}
	ch := make(chan result, 8)
	for range cap(ch) {
		go func() { j, e := db.ClaimAnalysis(ctx, n); ch <- result{j, e} }()
	}
	var jobs []domain.AnalysisJob
	for range cap(ch) {
		r := <-ch
		if errors.Is(r.err, ErrNoQueuedAgentTask) {
			continue
		}
		must(r.err)
		jobs = append(jobs, r.job)
	}
	if len(jobs) != 2 || jobs[0].SessionID == jobs[1].SessionID {
		t.Fatalf("expected two distinct active sessions, got %d", len(jobs))
	}
	must(db.FinishAnalysis(ctx, n, jobs[0], "failed", ""))
	next, err := db.ClaimAnalysis(ctx, n)
	must(err)
	if next.TurnID == jobs[0].TurnID || next.TurnID == jobs[1].TurnID {
		t.Fatal("duplicate claim")
	}
}
