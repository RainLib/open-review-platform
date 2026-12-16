package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/skillset"
	"github.com/google/uuid"
)

func TestOperationsQuotaTraceAndDrill(t *testing.T) {
	ctx := t.Context()
	db, slug, task, plan, n, exec, must := sessionFixture(t)
	run := func(c OperationsCommand) string {
		t.Helper()
		v, e := db.OrcaOperations(ctx, "owner", slug, c)
		must(e)
		b, e := json.Marshal(v)
		must(e)
		return string(b)
	}
	for _, user := range []string{"reviewer", "foreign"} {
		if _, e := db.OrcaOperations(ctx, user, slug, OperationsCommand{Action: "health"}); !errors.Is(e, ErrForbidden) {
			t.Fatal(user, e)
		}
	}
	quota := OperationsCommand{Action: "quota", Attempts: 1, Turns: 1, Daily: 1, Reason: "local capacity"}
	run(quota)
	if _, e := db.OrcaOperations(ctx, "owner", slug, quota); !errors.Is(e, ErrConflict) {
		t.Fatal("stale overwrite", e)
	}
	other, p := sessionTask(t, db, slug, 23)
	enqueue := func(tk domain.AgentTask, pl domain.AgentTaskPlan) {
		_, e := db.ManageAgentSession(ctx, "owner", slug, tk.ID, domain.SessionAction{Action: "analysis", PlanID: pl.ID, RequestID: uuid.New()})
		must(e)
	}
	enqueue(task, plan)
	enqueue(other, p)
	job, err := db.ClaimAnalysis(ctx, n)
	must(err)
	if _, err = db.ClaimAnalysis(ctx, n); !errors.Is(err, ErrNoQueuedAgentTask) {
		t.Fatal("tenant turn overcommit", err)
	}
	must(db.FinishAnalysis(ctx, n, job, "failed", ""))
	job, err = db.ClaimAnalysis(ctx, n)
	must(err)
	must(db.FinishAnalysis(ctx, n, job, "failed", ""))
	prepare := func(tk domain.AgentTask, pl domain.AgentTaskPlan) domain.AgentTaskExecutionRequest {
		_, e := db.ApproveAgentTaskPlan(ctx, "owner", slug, tk.ID, pl.ID, domain.AgentTaskPlanApprovalInput{Revision: pl.Revision})
		must(e)
		detail, e := db.GetAgentTask(ctx, "owner", slug, tk.ID)
		must(e)
		return domain.AgentTaskExecutionRequest{TaskID: tk.ID, PlanID: pl.ID, TaskRevision: detail.Task.Revision, PlanRevision: pl.Revision, PlanSHA256: pl.PlanSHA256}
	}
	first, second := prepare(task, plan), prepare(other, p)
	queue := OperationsCommand{Action: "requeue", ID: task.ID, Revision: first.TaskRevision, Reason: "lost broker notification"}
	run(queue)
	attempt, err := db.ClaimAgentTaskAttempt(ctx, "fixture", first, time.Minute)
	must(err)
	if _, e := db.OrcaOperations(ctx, "owner", slug, queue); !errors.Is(e, ErrConflict) {
		t.Fatal("running replay", e)
	}
	blocked := func(reason string) {
		t.Helper()
		if _, e := db.ClaimAgentTaskAttempt(ctx, "fixture", second, time.Minute); !errors.Is(e, ErrNoQueuedAgentTask) {
			t.Fatal("quota", e)
		}
		events := run(OperationsCommand{Action: "events", Task: other.ID})
		if !strings.Contains(events, reason) || strings.Contains(events, task.ID.String()) {
			t.Fatal("scope or reason", events)
		}
	}
	blocked("workspace_attempt_limit")
	exec("UPDATE outbox_messages SET published_at=now()-interval '9 minutes' WHERE topic='agent.task.execute.requested' AND aggregate_id=$1", other.ID)
	exec("UPDATE agent_task_policies SET incident_notifications=true WHERE tenant_id=$1", task.TenantID)
	h := run(OperationsCommand{Action: "health"})
	if !strings.Contains(h, "workspace_attempt_limit") || strings.Contains(h, "delivery_stalled") {
		t.Fatal(h)
	}
	exec("UPDATE orca_waiting SET since_at=now()-interval '46 minutes' WHERE task_id=$1", other.ID)
	var cases int
	must(db.pool.QueryRow(ctx, "SELECT count(*) FROM orca_response_cases WHERE tenant_id=$1 AND action='quota_wait' AND kind='escalated'", task.TenantID).Scan(&cases))
	if cases != 1 {
		t.Fatal("escalation", cases)
	}
	exec("UPDATE outbox_messages SET published_at=now() WHERE topic='agent.task.execute.requested' AND aggregate_id=$1", other.ID)
	exec("UPDATE orca_waiting SET since_at=now() WHERE task_id=$1", other.ID)
	exec(`INSERT INTO agent_task_adapter_events(attempt_id,delivery_id,kind,payload_sha256) SELECT $1,gen_random_uuid()::text,'heartbeat',repeat('a',64) FROM generate_series(1,3)`, attempt.ID)
	trace := run(OperationsCommand{Action: "events", Task: task.ID})
	if strings.Count(trace, "heartbeat") != 1 || !strings.Contains(trace, "lease_until") {
		t.Fatal("bad heartbeat trace", trace)
	}
	exec(`INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload,available_at) VALUES('agent_task',$1,'fixture','stalled-test','{}',now()-interval '3 minutes')`, task.ID)
	if !strings.Contains(run(OperationsCommand{Action: "health"}), "delivery_stalled") {
		t.Fatal("stalled message not detected")
	}
	exec(`UPDATE outbox_messages SET published_at=now() WHERE dedupe_key='stalled-test'`)
	if strings.Contains(run(OperationsCommand{Action: "health"}), "delivery_stalled") {
		t.Fatal("stalled message not cleared")
	}
	exec("UPDATE agent_task_attempts SET locked_until=now()-interval '1 second' WHERE id=$1", attempt.ID)
	health := run(OperationsCommand{Action: "health"})
	if !strings.Contains(health, "lease_expired") {
		t.Fatal(health)
	}
	var result struct {
		Alerts []struct {
			Fingerprint string
			Kind        string
		}
	}
	must(json.Unmarshal([]byte(health), &result))
	for _, a := range result.Alerts {
		if a.Kind == "lease_expired" {
			run(OperationsCommand{Action: "ack", Fingerprint: a.Fingerprint, Reason: "investigating"})
		}
	}
	if !strings.Contains(run(OperationsCommand{Action: "health"}), "owner") {
		t.Fatal("ack missing")
	}
	exec("UPDATE agent_task_attempts SET locked_until=now()+interval '1 minute' WHERE id=$1", attempt.ID)
	if strings.Contains(run(OperationsCommand{Action: "health"}), "lease_expired") {
		t.Fatal("incident still active")
	}
	must(db.MarkAgentTaskAttemptNeedsAttention(ctx, attempt.ID, "fixture", "step_failed", "private-output-do-not-log"))
	exec("UPDATE orca_waiting SET checked_at=now()-interval '11 seconds' WHERE task_id=$1", other.ID)
	blocked("workspace_daily_limit")
	if strings.Contains(run(OperationsCommand{Action: "events", Task: task.ID}), "private-output") {
		t.Fatal("raw logs exposed")
	}
	quota.FullQuota = true
	quota.Revision = 1
	quota.Daily = 0
	quota.Paused = true
	run(quota)
	exec("UPDATE orca_waiting SET checked_at=now()-interval '11 seconds' WHERE task_id=$1", other.ID)
	blocked("workspace_paused")
	quota.Revision++
	quota.Paused = false
	run(quota)
	_, err = db.ClaimAgentTaskAttempt(ctx, "fixture", second, time.Minute)
	must(err)
}

func TestSkillTrialLifecycle(t *testing.T) {
	ctx := t.Context()
	db, slug, task, _, n, exec, must := sessionFixture(t)
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'admin','admin',true)", n.TenantID)
	write := func(actor string, c SkillCommand) uuid.UUID {
		t.Helper()
		v, e := db.SkillConsole(ctx, actor, slug, c)
		must(e)
		return v.(map[string]any)["id"].(uuid.UUID)
	}
	publish := func(text string) uuid.UUID {
		id := write("owner", SkillCommand{Action: "submit", Name: "check-plan", Files: map[string]string{"SKILL.md": text}, Stages: []string{"plan"}, Samples: []skillset.Sample{{Check: skillset.Check{Key: "tests", Contains: "unit"}, Positive: "run unit tests", Negative: "not checked"}}})
		write("admin", SkillCommand{Action: "approve", ID: id, Note: "verified"})
		return id
	}
	base, candidate := publish("baseline"), publish("replacement")
	bind := SkillCommand{Action: "bind", VersionID: base, Stage: "plan", Branch: "main", Repo: task.Repository, Provider: task.Provider, API: task.APIBaseURL, Required: true}
	bid := write("owner", bind)
	op := OperationsCommand{Action: "trial", ID: bid, Revision: 1, Candidate: candidate, Percent: 50, Reason: "compare"}
	launch := func() uuid.UUID {
		out, e := db.OrcaOperations(ctx, "owner", slug, op)
		must(e)
		return out.(map[string]any)["id"].(uuid.UUID)
	}
	trial := launch()
	direct := bind
	direct.ID = bid
	direct.Revision = 1
	direct.VersionID = candidate
	if _, e := db.SkillConsole(ctx, "owner", slug, direct); !errors.Is(e, ErrConflict) {
		t.Fatal("bypassed active trial", e)
	}
	sibling := bind
	sibling.Branch = ""
	if _, e := db.SkillConsole(ctx, "owner", slug, sibling); !errors.Is(e, ErrConflict) {
		t.Fatal("overlapping trial", e)
	}
	_, err := db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "stop", ID: trial, Reason: "hold"})
	must(err)
	trial = launch()
	promote := OperationsCommand{Action: "promote", ID: trial, Reason: "reviewed"}
	if _, e := db.OrcaOperations(ctx, "admin", slug, promote); !errors.Is(e, ErrConflict) {
		t.Fatal("no evidence", e)
	}
	pick := func(i int) skillset.Ref {
		tx, e := db.pool.Begin(ctx)
		must(e)
		defer tx.Rollback(ctx)
		refs, e := stageSkillRefs(ctx, tx, task.TenantID, bind.scope(), "main", "plan", i)
		must(e)
		if len(refs) != 1 {
			t.Fatal("selection", refs)
		}
		return refs[0]
	}
	seen := false
	completed := 0
	for i := 30; i < 150 && (!seen || completed < 3); i++ {
		ref := pick(i)
		if ref.Trial != trial.String() || pick(i).ID != ref.ID {
			t.Fatal("unstable trial")
		}
		if ref.ID == base && seen {
			continue
		}
		if ref.ID != base && ref.ID != candidate {
			t.Fatal("unapproved version")
		}
		if completed >= 3 && ref.ID == candidate {
			continue
		}
		tk, pl := sessionTask(t, db, slug, i)
		repeats := 1
		if ref.ID == candidate && completed == 0 {
			repeats = 3
		}
		for range repeats {
			_, e := db.ManageAgentSession(ctx, "owner", slug, tk.ID, domain.SessionAction{Action: "analysis", PlanID: pl.ID, RequestID: uuid.New()})
			must(e)
			j, e := db.ClaimAnalysis(ctx, n)
			must(e)
			if ref.ID == candidate && !strings.Contains(j.Instruction, "replacement") {
				t.Fatal("selection not used")
			}
			thread := uuid.NewString()
			must(db.BindAnalysis(ctx, n, j, thread, ""))
			must(db.BindAnalysis(ctx, n, j, thread, uuid.NewString()))
			must(db.FinishAnalysis(ctx, n, j, "completed", "[skill:check-plan:tests] run unit tests"))
		}
		if repeats == 3 {
			if _, e := db.OrcaOperations(ctx, "admin", slug, promote); !errors.Is(e, ErrConflict) {
				t.Fatal("single subject promoted", e)
			}
		}
		if ref.ID == base {
			seen = true
		} else {
			completed++
		}
	}
	if !seen || completed != 3 {
		t.Fatal("cohorts")
	}
	view, err := db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "skills"})
	must(err)
	if !strings.Contains(string(view.(json.RawMessage)), trial.String()) {
		t.Fatal("comparison missing")
	}
	if _, e := db.OrcaOperations(ctx, "owner", slug, promote); !errors.Is(e, ErrConflict) {
		t.Fatal("self promotion", e)
	}
	_, err = db.OrcaOperations(ctx, "admin", slug, promote)
	must(err)
	if r := pick(42); r.ID != candidate || r.Trial != "" {
		t.Fatal("promotion drift", r)
	}
}

func TestTenantAdmissionRace(t *testing.T) {
	ctx := t.Context()
	db, slug, _, _, node, exec, must := sessionFixture(t)
	install := uuid.New()
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github',$3,'team/client','https://api.github.com','fixture','verified')`, install, node.TenantID, install.String())
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 2, MaxTaskAttempts: 3}
	_, e := db.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/client", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow})
	must(e)
	_, err := db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "quota", Attempts: 2, Reason: "two independent slots"})
	must(err)
	requests := make([]domain.AgentTaskExecutionRequest, 5)
	for i := range requests {
		tk, p := sessionTaskForRepository(t, db, slug, []string{"team/repo", "team/client"}[i%2], 100+i)
		_, e := db.ApproveAgentTaskPlan(ctx, "owner", slug, tk.ID, p.ID, domain.AgentTaskPlanApprovalInput{Revision: p.Revision})
		must(e)
		d, e := db.GetAgentTask(ctx, "owner", slug, tk.ID)
		must(e)
		requests[i] = domain.AgentTaskExecutionRequest{TaskID: tk.ID, TaskRevision: d.Task.Revision, PlanID: p.ID, PlanRevision: p.Revision, PlanSHA256: p.PlanSHA256}
	}
	ready := make(chan struct{})
	results := make(chan error, len(requests))
	for _, req := range requests {
		go func() {
			<-ready
			_, e := db.ClaimAgentTaskAttempt(ctx, "runner", req, time.Minute)
			results <- e
		}()
	}
	close(ready)
	started := 0
	for range requests {
		err := <-results
		if err == nil {
			started++
		} else if !errors.Is(err, ErrNoQueuedAgentTask) {
			t.Fatal(err)
		}
	}
	if started != 2 {
		t.Fatalf("tenant allowed %d of five claims", started)
	}
}

func TestSuspendedReclaimAndSkillUsage(t *testing.T) {
	ctx := t.Context()
	db, slug, task, plan, n, exec, must := sessionFixture(t)
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'admin','admin',true)", n.TenantID)
	do := func(actor string, c SkillCommand) map[string]any {
		v, e := db.SkillConsole(ctx, actor, slug, c)
		must(e)
		return v.(map[string]any)
	}
	id := do("owner", SkillCommand{Action: "submit", Name: "audit-code", Files: map[string]string{"SKILL.md": "use me"}, Stages: []string{"develop"}})["id"].(uuid.UUID)
	do("admin", SkillCommand{Action: "approve", ID: id, Note: "approved"})
	do("owner", SkillCommand{Action: "bind", Workspace: true, VersionID: id, Stage: "develop"})
	exec("UPDATE agent_tasks SET max_attempts=2 WHERE id=$1", task.ID)
	task.MaxAttempts = 2
	_, e := db.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(e)
	d, e := db.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, PlanID: plan.ID, TaskRevision: d.Task.Revision, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	a, e := db.ClaimAgentTaskAttempt(ctx, "first", req, time.Minute)
	must(e)
	exec("UPDATE agent_task_attempts SET locked_until=now()-interval '1 second' WHERE id=$1", a.ID)
	_, e = db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "quota", Attempts: 1, Turns: 1, Daily: 1, Paused: true, Reason: "suspend"})
	must(e)
	b, e := db.ClaimAgentTaskAttempt(ctx, "second", req, time.Minute)
	if b != nil || !errors.Is(e, ErrNoQueuedAgentTask) {
		t.Fatal("paused reclaim", b, e)
	}
	quota := OperationsCommand{Action: "quota", FullQuota: true, Attempts: 1, Daily: 1, Revision: 1, Reason: "resume"}
	_, e = db.OrcaOperations(ctx, "owner", slug, quota)
	must(e)
	b, e = db.ClaimAgentTaskAttempt(ctx, "second", req, time.Minute)
	must(e)
	must(db.AttachAgentTaskAdapterJob(ctx, b.ID, "second", "audit-job"))
	quota.Paused = true
	quota.Revision++
	_, e = db.OrcaOperations(ctx, "owner", slug, quota)
	must(e)
	if !errors.Is(db.ClaimAgentTaskAdapterStart(ctx, b.ID, "audit-job"), ErrAgentTaskClaimLost) {
		t.Fatal("paused start")
	}
	exec("UPDATE agent_task_attempts SET state='succeeded',finished_at=now(),locked_until=NULL WHERE id=$1", a.ID)
	out, _ := json.Marshal(do("owner", SkillCommand{Action: "list", Collection: "usage"})["usage"])
	if !strings.Contains(string(out), `"completed":1`) {
		t.Fatal(string(out))
	}
	_, e = db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: "quota", Revision: 3, Daily: 5, Reason: "partial"})
	if !errors.Is(e, ErrOperationsInput) {
		t.Fatal("incomplete quota", e)
	}
}

func TestMandatoryRoutingAndIncidents(t *testing.T) {
	ctx := t.Context()
	db, slug, task, plan, node, exec, must := sessionFixture(t)
	var id uuid.UUID
	must(db.pool.QueryRow(ctx, "SELECT id FROM agent_task_policies WHERE tenant_id=$1", task.TenantID).Scan(&id))
	yes := true
	command := OperationsCommand{Action: "routing", ID: id, Scan: &yes, Required: &yes, Shadow: &yes, Notify: &yes, Reason: "isolate"}
	_, err := db.OrcaOperations(ctx, "owner", slug, command)
	must(err)
	if _, e := db.OrcaOperations(ctx, "owner", slug, command); !errors.Is(e, ErrConflict) {
		t.Fatal("stale update", e)
	}
	report := func(section string) string {
		v, e := db.OrcaOperations(ctx, "owner", slug, OperationsCommand{Action: section})
		must(e)
		return string(v.(json.RawMessage))
	}
	if !strings.Contains(report("routes"), `"required": true`) {
		t.Fatal(report("routes"))
	}
	exec("UPDATE agent_task_policies SET routing_changed_at=now()-interval '1 minute' WHERE id=$1", id)
	if !strings.Contains(report("health"), "missing_report") {
		t.Fatal(report("health"))
	}
	exec(`INSERT INTO orca_pool_reports(policy_id,installation_id,report) VALUES($1,$2,'{"Nodes":[]}')`, id, node.InstallationID)
	exec("UPDATE orca_pool_reports SET unavailable_since=now()-interval '1 minute' WHERE policy_id=$1", id)
	if !strings.Contains(report("health"), "pool_unavailable") {
		t.Fatal(report("health"))
	}
	exec(`UPDATE orca_pool_reports SET report='{"Nodes":[{"State":"ready"}]}' WHERE policy_id=$1`, id)
	if strings.Contains(report("health"), "pool_unavailable") {
		t.Fatal("did not recover")
	}
	_, err = db.ManageAgentSession(ctx, "owner", slug, task.ID, domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()})
	must(err)
	control := OperationsCommand{Action: "instance", ID: node.InstanceID, Paused: true, Limit: 1, Reason: "drain"}
	_, e := db.OrcaOperations(ctx, "owner", slug, control)
	must(e)
	if _, e := db.ClaimAnalysis(ctx, node); !errors.Is(e, ErrNoQueuedAgentTask) {
		t.Fatal("paused process", e)
	}
	control.Paused = false
	if _, e := db.OrcaOperations(ctx, "owner", slug, control); !errors.Is(e, ErrConflict) {
		t.Fatal("stale process revision", e)
	}
	control.Revision++
	_, e = db.OrcaOperations(ctx, "owner", slug, control)
	must(e)
	job, e := db.ClaimAnalysis(ctx, node)
	must(e)
	if !strings.Contains(report("threads"), node.InstanceID.String()) {
		t.Fatal(report("threads"))
	}
	must(db.FinishAnalysis(ctx, node, job, "failed", ""))
	plan, e = db.ApproveAgentTaskPlan(ctx, "owner", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(e)
	d, e := db.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	req := domain.AgentTaskExecutionRequest{TaskID: task.ID, TaskRevision: d.Task.Revision, PlanID: plan.ID, PlanRevision: plan.Revision, PlanSHA256: plan.PlanSHA256}
	if _, e = db.ClaimAgentTaskAttempt(ctx, "fallback", req, time.Minute); !errors.Is(e, ErrOrcaCapacity) {
		t.Fatal("unrouted attempt", e)
	}
	a, e := db.ClaimRoutedAttempt(ctx, "routed", req, time.Minute, &OrcaBudget{Binding: "orca", Account: "fixture", Limit: 1, DailyTokens: 10, DailyMicros: 20, Tokens: 1, Micros: 2})
	must(e)
	if a.Attempt != 1 {
		t.Fatal(a.Attempt)
	}
}
