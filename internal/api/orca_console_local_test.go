package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/RainLib/open-review-platform/internal/agentadapter"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/botlink"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/identity"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Opt-in. The browser and server are children of this test, and all their
// mutations are verified against an isolated, disposable PostgreSQL database.
func TestLocalOrcaBrowser(t *testing.T) { runLocalOrca(t, false) }
func TestLocalOrcaWatch(t *testing.T) {
	if os.Getenv("ORCA_TEST_CLI") == "" {
		t.Skip("requires disposable local CLI")
	}
	runLocalOrca(t, true)
}
func TestLocalOrcaRepository(t *testing.T) {
	if os.Getenv("ORCA_TEST_CLI") == "" {
		t.Skip("requires disposable local CLI")
	}
	runLocalOrca(t, true)
}
func TestLocalOrcaCollaboration(t *testing.T) {
	if os.Getenv("ORCA_TEST_CLI") == "" {
		t.Skip("requires disposable local CLI")
	}
	runLocalOrca(t, true)
}
func runLocalOrca(t *testing.T, watchOnly bool) {
	web := os.Getenv("ORCA_BROWSER_BUILD")
	if web == "" && !watchOnly {
		t.Skip("requires a disposable local Next build")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := isolatedIssueLabelDatabase(t)
	db, e := store.Open(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	sql, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer sql.Close(ctx)
	tenant := uuid.New()
	batch := &pgx.Batch{}
	batch.Queue("INSERT INTO tenants(id,slug,name) VALUES($1,'xingye','Xingye')", tenant)
	batch.Queue("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'operator','owner',true)", tenant)
	batch.Queue("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'engineer','reviewer',true)", tenant)
	batch.Queue(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'approver','admin',true)`, tenant)
	batch.Queue(`INSERT INTO provider_installations(tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,'gitlab','second','team/repo','https://gitlab.example.invalid/api/v4','fixture','verified')`, tenant)
	batch.Queue(`INSERT INTO agent_task_policies(tenant_id,provider,api_base_url,repository,updated_by) VALUES($1,'github','https://api.github.com','team/repo','operator')`, tenant)
	if err := sql.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const slug = "xingye"
	const owner = "operator"
	grants := setupBotCatalog(t, tenant, "team/repo")
	app := grants[2].Profile
	_, err := db.BotConsole(ctx, owner, slug, botlink.Command{Action: "connect", ID: app.ID, Reason: "browser integration", Policy: &botlink.Policy{Issues: true, Reviews: true, Commands: []string{"implement", "status", "review", "takeover"}}}, []botlink.Profile{app})
	must(err)
	_, err = db.BotSync(ctx, app, &botlink.Receipt{Revision: 1, Login: app.Login, Result: "ready", Hook: 312, Project: 411, Branch: "main"})
	must(err)
	policy, err := db.GetAgentTaskPolicy(ctx, owner, slug, domain.ProviderGitHub, "https://api.github.com", "team/repo")
	must(err)
	_, err = db.SaveAgentTaskPolicy(ctx, owner, slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", Mode: "manual", Revision: policy.Revision, DecisionBackend: "deterministic", Workflow: &domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxTaskAttempts: 3, MaxRepairCycles: 2}})
	must(err)
	skill, err := db.SkillConsole(ctx, owner, slug, store.SkillCommand{Action: "submit", Name: "fixture-retry", Files: map[string]string{"SKILL.md": "Check retry handling."}, Stages: []string{"review", "develop"}})
	must(err)
	version := skill.(map[string]any)["id"].(uuid.UUID)
	_, err = db.SkillConsole(ctx, "approver", slug, store.SkillCommand{Action: "approve", ID: version, Note: "local review"})
	must(err)
	for _, stage := range []string{"review", "develop"} {
		b := store.SkillCommand{Action: "bind", VersionID: version, Stage: stage, Provider: domain.ProviderGitHub, API: "https://api.github.com", Repo: "team/repo", Branch: "main"}
		if stage == "review" {
			b.Pattern = "src/**"
		}
		_, err = db.SkillConsole(ctx, owner, slug, b)
		must(err)
	}
	issue := domain.AgentTaskIssueSnapshot{Title: "Retain the final failure", Body: "Observed behavior: final failures disappear. Expected behavior: retain the final failure and retry exactly twice.\n## Acceptance criteria\n- Retry exactly twice\n- Show the final failure"}
	in := domain.AgentTaskInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", OriginKind: "issue", OriginNumber: 18, Intent: "implement"}
	in.OriginRevision = domain.AgentIssueRevision(in.Provider, in.APIBaseURL, in.Repository, in.OriginNumber, issue.Title, issue.Body)
	issue.Revision = in.OriginRevision
	_, err = db.BotConsole(ctx, owner, slug, botlink.Command{Action: "map", ID: app.ID, Revision: 1, Actor: "14", Subject: "engineer", Reason: "console mapping"}, []botlink.Profile{app})
	must(err)
	body, err := json.Marshal(map[string]any{"action": "created", "repository": map[string]string{"full_name": in.Repository, "clone_url": "https://github.com/team/repo.git"}, "issue": map[string]any{"number": 18, "title": issue.Title, "body": issue.Body}, "comment": map[string]any{"id": 314, "body": "@openreview implement", "user": map[string]int{"id": 14}}})
	must(err)
	hook := httptest.NewRequest("POST", "/v1/bot-connectors/"+app.ID.String()+"/hook", bytes.NewReader(body))
	hook.Header.Set("Authorization", "Bearer "+grants[2].Key)
	hook.Header.Set("X-GitHub-Event", "issue_comment")
	hook.Header.Set("X-GitHub-Delivery", "fixture-github-18")
	mac := hmac.New(sha256.New, []byte(grants[2].Secret(1)))
	mac.Write(body)
	hook.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	ingress := http.NewServeMux()
	New(db, fixedAuthenticator{}, "", "").Register(ingress)
	receipt := httptest.NewRecorder()
	ingress.ServeHTTP(receipt, hook)
	if receipt.Code != 202 {
		t.Fatal("Bot command", receipt.Code, receipt.Body.String())
	}
	var admitted uuid.UUID
	must(sql.QueryRow(ctx, "SELECT id FROM agent_tasks WHERE installation_id=$1 AND origin_number=18 AND requested_by='engineer'", app.ID).Scan(&admitted))
	accepted, err := db.GetAgentTask(ctx, owner, slug, admitted)
	must(err)
	task := accepted.Task
	snap := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat("a", 40), Issue: &issue}
	sections, err := (agentplan.Planner{}).Generate(ctx, task, snap)
	must(err)
	snap.GeneratedPlan = &sections
	_, err = db.RecordAgentTaskSourceSnapshot(ctx, task.ID, snap)
	must(err)
	detail, err := db.GetAgentTask(ctx, owner, slug, task.ID)
	must(err)
	plan := detail.Plans[0]
	node := domain.AnalysisNode{Name: "east", TenantID: tenant, InstallationID: task.InstallationID, Repository: task.Repository, Profile: "isolated", PoolKey: "east", InstanceID: uuid.New(), Capacity: 3}
	must(db.RegisterAnalysisNode(ctx, node))
	must(db.HeartbeatAnalysis(ctx, node, false))
	_, err = db.ManageAgentSession(ctx, owner, slug, task.ID, domain.SessionAction{Action: "analysis", PlanID: plan.ID, RequestID: uuid.New()})
	must(err)
	job, err := db.ClaimAnalysis(ctx, node)
	must(err)
	thread := uuid.NewString()
	must(db.BindAnalysis(ctx, node, job, thread, ""))
	must(db.BindAnalysis(ctx, node, job, thread, uuid.NewString()))
	must(db.FinishAnalysis(ctx, node, job, "completed", "Synthetic local analysis"))
	_, err = db.ApproveAgentTaskPlan(ctx, owner, slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(err)
	var frozen bool
	must(sql.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_task_plans p, jsonb_array_elements(p.skill_manifest) v WHERE p.id=$1 AND v->>'stage'='develop' AND v->>'id'=$2)`, plan.ID, version.String()).Scan(&frozen))
	if !frozen {
		t.Fatal("expected frozen development skill")
	}
	var req domain.AgentTaskExecutionRequest
	must(sql.QueryRow(ctx, `SELECT payload FROM outbox_messages WHERE aggregate_id=$1 AND topic='agent.task.execute.requested'`, task.ID).Scan(&req))
	attempt, err := db.ClaimRoutedAttempt(ctx, "local", req, time.Minute, &store.OrcaBudget{Binding: "fixture", Account: "lab", Limit: 1, DailyTokens: 10, DailyMicros: 10, Tokens: 1, Micros: 1})
	must(err)
	if _, err = db.ClaimAgentTaskAttempt(ctx, "duplicate", req, time.Minute); err != store.ErrNoQueuedAgentTask {
		t.Fatal("duplicate claim", err)
	}
	must(db.AttachAgentTaskAdapterJob(ctx, attempt.ID, "local", "fixture-job"))
	must(db.ClaimAgentTaskAdapterStart(ctx, attempt.ID, "fixture-job"))
	_, err = sql.Exec(ctx, `INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_lab','task_lab',$2,'east')`, attempt.ID, "ctx_"+attempt.ID.String())
	must(err)
	host := store.ProposalHost{ID: uuid.New(), Installation: task.InstallationID, Provider: "github", API: "https://api.github.com", Repo: task.Repository, Run: "run_lab", Capacity: 3}
	must(db.RegisterProposals(ctx, host))
	must(db.ClaimProposal(ctx, host.ID, attempt.ID, "ctx_"+attempt.ID.String()))
	must(db.BindProposal(ctx, host.ID, attempt.ID, "thread_lab", "turn_lab"))
	must(db.FinishProposal(ctx, host.ID, attempt.ID, true))
	event := domain.AgentTaskAdapterEvent{AttemptID: attempt.ID, AdapterJobID: "fixture-job", DeliveryID: "fixture-checkpoint", Kind: "publication_checkpoint", BranchName: task.ExecutionBranch, HeadSHA: strings.Repeat("b", 40), PatchSHA256: strings.Repeat("c", 64), ChangedFileCount: 1, DiffBytes: 100, VerificationProfileSHA256: strings.Repeat("d", 64), VerificationOutputSHA256: strings.Repeat("e", 64), VerificationOutputBytes: 42}
	for _, criterion := range sections.AcceptanceCriteria {
		event.VerificationCriteria = append(event.VerificationCriteria, domain.AgentCriterionResult{Criterion: criterion, Status: "passed", Evidence: "local verification fixture"})
	}
	_, _, err = db.RecordAgentTaskAdapterEvent(ctx, event, time.Minute)
	must(err)
	event.Kind = "completed"
	event.Summary = "Local fixture"
	event.DeliveryID = "fixture-draft"
	event.PullRequestNumber = 42
	event.PullRequestURL = "https://github.com/team/repo/pull/42"
	_, _, err = db.RecordAgentTaskAdapterEvent(ctx, event, time.Minute)
	must(err)
	nodeRepo := t.TempDir()
	if cli := os.Getenv("ORCA_TEST_CLI"); cli != "" {
		exercisePersonalCLI(t, ctx, db, sql, in, cli, grants[2], issue, nodeRepo, watchOnly)
		if watchOnly {
			return
		}
	}
	runConsoleBrowser(t, ctx, db, web, version.String(), false)
	if os.Getenv("ORCA_TEST_RETURN") == "1" {
		var id, planID uuid.UUID
		must(sql.QueryRow(ctx, `SELECT t.id,p.id FROM agent_tasks t JOIN agent_handoff_requests h ON h.task_id=t.id JOIN agent_task_plans p ON p.id=h.cloud_plan_id
  JOIN orca_personal_receipts r ON r.handoff_id=h.id AND r.decision='cloud'
  WHERE t.tenant_id=$1 AND t.origin_number=19 AND h.state='cloud' AND p.state='awaiting_approval' AND t.state='awaiting_approval'
  AND position(r.head_sha in p.summary)>0 AND EXISTS(SELECT FROM agent_task_attempts a WHERE a.task_id=t.id AND a.state='superseded')`, tenant).Scan(&id, &planID))
		view, e := db.GetAgentTask(ctx, "approver", slug, id)
		must(e)
		_, e = db.ApproveAgentTaskPlan(ctx, "approver", slug, id, planID, domain.AgentTaskPlanApprovalInput{Revision: view.Plans[0].Revision})
		must(e)
		var req domain.AgentTaskExecutionRequest
		must(sql.QueryRow(ctx, "SELECT payload FROM outbox_messages WHERE aggregate_id=$1 AND topic='agent.task.execute.requested' ORDER BY created_at DESC LIMIT 1", id).Scan(&req))
		if req.PlanID != planID {
			t.Fatal("not the return plan")
		}
		routed, e := db.ClaimRoutedAttempt(ctx, "return19", req, time.Minute, &store.OrcaBudget{Binding: "fixture", Account: "lab", Limit: 1, DailyTokens: 10, DailyMicros: 10, Tokens: 1, Micros: 1})
		must(e)
		target, e := db.LoadAgentTaskAttemptTarget(ctx, routed.ID, "return19")
		must(e)
		secret := strings.Repeat("z", 40)
		var delivery agentadapter.Submission
		adapter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || !agentadapter.Verify(secret, r.Header.Get(agentadapter.HeaderTimestamp), r.Header.Get(agentadapter.HeaderSignature), body, time.Now(), time.Minute) || json.Unmarshal(body, &delivery) != nil {
				w.WriteHeader(400)
				return
			}
			io.WriteString(w, `{"job_id":"fixture-sync"}`)
		}))
		defer adapter.Close()
		client, e := agentadapter.NewClient(adapter.URL, secret, adapter.URL, time.Second, true)
		must(e)
		_, e = client.Submit(ctx, target)
		must(e)
		snap := delivery.Snapshot
		if snap == nil || !strings.Contains(delivery.Plan.Summary, snap.Marker()) || delivery.Task.SourceBaseSHA != snap.Base {
			t.Fatal("snapshot lost in signed handoff")
		}
		for _, f := range []string{"worktree_snapshot", "pending personal change"} {
			raw, _ := json.Marshal(view)
			if bytes.Contains(raw, []byte(f)) {
				t.Fatal("snapshot exposed to console")
			}
		}
		git := func(args ...string) string {
			c := exec.CommandContext(ctx, "git", args...)
			c.Dir = nodeRepo
			c.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL="}
			b, err := c.Output()
			must(err)
			return strings.TrimSpace(string(b))
		}
		if git("rev-list", "--all") != snap.Base {
			t.Fatal("node already has personal history")
		}
		seed, e := snap.Prepare(ctx, nodeRepo, delivery.Task.APIBaseURL, delivery.Task.Repository)
		must(e)
		worker := filepath.Join(t.TempDir(), "openreview-"+delivery.AttemptID)
		git("worktree", "add", "--detach", worker, seed)
		for _, name := range []string{"仓库.sql", "变更 39.ts"} {
			data, e := os.ReadFile(filepath.Join(worker, name))
			must(e)
			if len(data) != 7201 || len(snap.Committed) != 61 {
				t.Fatal("expanded snapshot incomplete")
			}
		}
		t.Log("61 files from personal CLI through mirror, approval and Worker including SQL and Unicode")
		contents, err := os.ReadFile(filepath.Join(worker, "retry.go"))
		must(err)
		if string(contents) != "package retry\n// pending personal change\n" || git("rev-parse", "HEAD") != snap.Base || git("status", "--porcelain") != "" || git("-C", worker, "status", "--porcelain") != "" {
			t.Fatal("incorrect restored checkout")
		}
		t.Log("Verified signed snapshot transfer and clean isolated worker checkout from base-only node")
		t.Log("Personal CLI -> browser return -> new plan -> independent approval -> Orca routed attempt")
		return
	}
	if os.Getenv("ORCA_TEST_CLI") != "" {
		var accepted bool
		must(sql.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_handoff_requests h JOIN agent_tasks t ON h.task_id=t.id JOIN orca_personal_receipts r ON r.handoff_id=h.id WHERE t.tenant_id=$1 AND t.origin_number=19 AND h.state='accepted' AND r.decision='accepted' AND r.review_number=3)`, tenant).Scan(&accepted))
		if !accepted {
			t.Fatal("personal review not archived")
		}
	}
	var saved bool
	if err := sql.QueryRow(ctx, `SELECT p.orca_required AND i.shadow AND i.reconcile AND l.max_turns=4 AND NOT p.incident_notifications
 FROM agent_task_policies p JOIN agent_issue_intake i ON i.policy_id=p.id JOIN orca_tenant_limits l USING(tenant_id) WHERE p.tenant_id=$1`, tenant).Scan(&saved); err != nil || !saved {
		t.Fatal("settings not saved", err)
	}
}

type localEmployee struct{}

func (localEmployee) Authenticate(_ context.Context, r *http.Request) (identity.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer local-fixture" {
		return identity.Principal{}, errors.New("missing fixture identity")
	}
	return identity.Principal{Subject: "engineer"}, nil
}

// Run the built CLI from an isolated HOME and real Git working tree. No remote
// is contacted. Only the identity provider and administrator UI are replaced.
func exercisePersonalCLI(t *testing.T, ctx context.Context, db *store.PostgresStore, sql *pgx.Conn, in domain.AgentTaskInput, cli string, grant botlink.Grant, issue domain.AgentTaskIssueSnapshot, nodeRepo string, watchOnly bool) {
	t.Helper()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	const slug = "xingye"
	in.OriginNumber = 19
	issue.Revision = domain.AgentIssueRevision(in.Provider, in.APIBaseURL, in.Repository, 19, issue.Title, issue.Body)
	tenant := grant.Tenant
	_, err := db.BotConsole(ctx, "operator", slug, botlink.Command{Action: "map", ID: grant.ID, Revision: 2, Actor: "15", Subject: "operator", Reason: "handoff admin"}, []botlink.Profile{grant.Profile})
	must(err)
	send := func(user int, command string) {
		body, e := json.Marshal(map[string]any{"action": "created", "repository": map[string]string{"full_name": in.Repository, "clone_url": "https://github.com/team/repo.git"}, "issue": map[string]any{"number": 19, "title": issue.Title, "body": issue.Body}, "comment": map[string]any{"id": 400 + user, "body": "@openreview " + command, "user": map[string]int{"id": user}}})
		must(e)
		hook := httptest.NewRequest("POST", "/v1/bot-connectors/"+grant.ID.String()+"/hook", bytes.NewReader(body))
		hook.Header.Set("Authorization", "Bearer "+grant.Key)
		hook.Header.Set("X-GitHub-Event", "issue_comment")
		hook.Header.Set("X-GitHub-Delivery", fmt.Sprintf("fixture-19-%d", user))
		mac := hmac.New(sha256.New, []byte(grant.Secret(1)))
		mac.Write(body)
		hook.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		ingress := http.NewServeMux()
		New(db, fixedAuthenticator{}, "", "").Register(ingress)
		w := httptest.NewRecorder()
		ingress.ServeHTTP(w, hook)
		if w.Code != 202 || !strings.Contains(w.Body.String(), `"accepted":true`) {
			t.Fatal("Bot command", w.Code, w.Body.String())
		}
	}
	send(14, "implement")
	var taskID uuid.UUID
	must(sql.QueryRow(ctx, "SELECT id FROM agent_tasks WHERE installation_id=$1 AND origin_number=19", grant.ID).Scan(&taskID))
	mux := http.NewServeMux()
	New(db, localEmployee{}, "", "").Register(mux)
	var offline atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer api.Close()
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "openreview")
	must(os.MkdirAll(dir, 0700))
	must(os.WriteFile(filepath.Join(dir, "personal.json"), []byte(`{"api":"`+api.URL+`","workspace":"xingye"}`), 0600))
	run := func(fail bool, bin string, args ...string) string {
		t.Helper()
		c := exec.CommandContext(ctx, bin, args...)
		c.Dir = home
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		if bin == cli {
			c.Env = append(c.Env, "OPENREVIEW_USER_TOKEN=local-fixture")
		}
		out, err := c.CombinedOutput()
		if (err != nil) != fail {
			t.Fatalf("%s %v %v %s", bin, args, err, out)
		}
		return string(out)
	}
	run(false, "git", "init", "-b", "employee/issue-19")
	must(os.WriteFile(filepath.Join(home, ".git", "info", "exclude"), []byte("/.config/\n"), 0600))
	run(false, "git", "remote", "add", "origin", "git@github.com:team/repo.git")
	commit := func() {
		run(false, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "local")
	}
	if t.Name() == "TestLocalOrcaRepository" || t.Name() == "TestLocalOrcaCollaboration" {
		must(os.WriteFile(filepath.Join(home, "tracked.go"), []byte("package original\n"), 0600))
		run(false, "git", "add", "tracked.go")
	}
	commit()
	base := strings.TrimSpace(run(false, "git", "rev-parse", "HEAD"))
	if watchOnly || os.Getenv("ORCA_TEST_RETURN") == "1" {
		run(false, "git", "clone", "--no-local", "--no-hardlinks", home, nodeRepo)
		run(false, "git", "-C", nodeRepo, "remote", "set-url", "origin", "git@github.com:team/repo.git")
	}
	d, err := db.GetAgentTask(ctx, "operator", slug, taskID)
	must(err)
	snap := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: base, Issue: &issue}
	sections, err := (agentplan.Planner{}).Generate(ctx, d.Task, snap)
	must(err)
	snap.GeneratedPlan = &sections
	_, err = db.RecordAgentTaskSourceSnapshot(ctx, taskID, snap)
	must(err)
	d, err = db.GetAgentTask(ctx, "operator", slug, taskID)
	must(err)
	plan := d.Plans[0]
	_, err = db.ApproveAgentTaskPlan(ctx, "operator", slug, taskID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision})
	must(err)
	var req domain.AgentTaskExecutionRequest
	must(sql.QueryRow(ctx, "SELECT payload FROM outbox_messages WHERE aggregate_id=$1 AND topic='agent.task.execute.requested'", taskID).Scan(&req))
	attempt, err := db.ClaimRoutedAttempt(ctx, "local19", req, time.Minute, &store.OrcaBudget{Binding: "fixture", Account: "lab", Limit: 1, DailyTokens: 10, DailyMicros: 10, Tokens: 1, Micros: 1})
	must(err)
	must(db.AttachAgentTaskAdapterJob(ctx, attempt.ID, "local19", "fixture-job19"))
	must(db.ClaimAgentTaskAdapterStart(ctx, attempt.ID, "fixture-job19"))
	_, err = sql.Exec(ctx, `INSERT INTO agent_orca_dispatches(attempt_id,run_id,task_id,dispatch_id,node_name) VALUES($1,'run_personal','task_19',$2,'east')`, attempt.ID, "ctx_"+attempt.ID.String())
	must(err)
	d, err = db.GetAgentTask(ctx, "operator", slug, taskID)
	must(err)
	task := d.Task
	id := task.ID.String()
	if !strings.Contains(run(false, cli, "personal", "list"), id) {
		t.Fatal("personal inbox missing own task")
	}
	if t.Name() == "TestLocalOrcaCollaboration" {
		_, err = sql.Exec(ctx, "UPDATE agent_orca_dispatches SET node_name='' WHERE attempt_id=$1", attempt.ID)
		must(err)
		exerciseCollaboration(t, ctx, db, sql, cli, home, nodeRepo, task, attempt.ID, run)
		return
	}
	rev := strconv.Itoa(task.Revision)
	run(false, cli, "personal", "request", id, rev)
	if !strings.Contains(run(false, cli, "personal", "request", id, rev), "replayed") {
		t.Fatal("request was not deduplicated")
	}
	d, err = db.GetAgentTask(ctx, "operator", slug, task.ID)
	must(err)
	if d.HandoffRequest == nil {
		t.Fatal("no handoff")
	}
	h := domain.SessionAction{Action: "approve_takeover", Revision: d.Task.Revision, HandoffID: d.HandoffRequest.ID, RequestID: uuid.New()}
	send(15, "takeover "+id+" "+rev)
	if !strings.Contains(run(true, cli, "personal", "bind", id), "confirmation") {
		t.Fatal("wrong bind failure")
	}
	d, err = db.GetAgentTask(ctx, "operator", slug, task.ID)
	must(err)
	h.Action = "confirm_takeover"
	h.RequestID = uuid.New()
	h.Revision = d.Task.Revision
	h.Text = "Fixture stopped, no pending publications"
	_, err = db.ManageAgentSession(ctx, "operator", slug, task.ID, h)
	must(err)
	if !strings.Contains(run(false, cli, "personal", "show", id), h.Text) {
		t.Fatal("missing reconciliation")
	}
	run(false, cli, "personal", "bind", id)
	if t.Name() == "TestLocalOrcaRepository" {
		issue, err := db.DesktopDevices(ctx, "engineer", slug, store.DesktopAction{Action: "pair", Label: "Isolated Orca"})
		must(err)
		payload, err := json.Marshal(map[string]any{"workspace": slug, "api": api.URL, "code": issue.(map[string]any)["code"]})
		must(err)
		run(false, "git", "-C", nodeRepo, "checkout", "-qb", "cloud/desktop-19")
		c := exec.CommandContext(ctx, "node", "--experimental-strip-types", "../../scripts/orca-isolated-desktop.mjs", "--loopback", id, nodeRepo)
		c.Stdin = bytes.NewReader(payload)
		c.Env = []string{"HOME=" + home, "PATH=" + filepath.Dir(cli) + string(os.PathListSeparator) + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("desktop bridge %v %s", err, out)
		}
		t.Log(string(out))
	}
	if watchOnly {
		run(false, "git", "-C", nodeRepo, "checkout", "-qb", "cloud/personal-19")
		exerciseWatchCLI(t, ctx, cli, home, nodeRepo, id, &offline, run, func() {
			if os.Getenv("ORCA_WATCH_UI") == "1" {
				runConsoleBrowser(t, ctx, db, os.Getenv("ORCA_BROWSER_BUILD"), "", true)
			}
		})
		return
	}
	if !strings.Contains(run(true, cli, "personal", "report", id), "409") {
		t.Fatal("unchanged receipt")
	}
	must(os.WriteFile(filepath.Join(home, "retry.go"), []byte("package retry\n"), 0600))
	run(false, "git", "add", "retry.go")
	if os.Getenv("ORCA_TEST_RETURN") == "1" {
		names := []string{"git", "add", "--"}
		for i := 0; i < 60; i++ {
			name := fmt.Sprintf("变更 %d.ts", i)
			if i == 0 {
				name = "仓库.sql"
			}
			must(os.WriteFile(filepath.Join(home, name), []byte(strings.Repeat(" ", 7200)+"\n"), 0600))
			names = append(names, name)
		}
		run(false, names[0], names[1:]...)
	}
	commit()
	run(false, cli, "personal", "report", id)
	if !strings.Contains(run(false, cli, "personal", "report", id), "replayed") {
		t.Fatal("duplicate report")
	}
	var n int
	must(sql.QueryRow(ctx, "SELECT count(*) FROM orca_operations_events WHERE task_id=$1 AND kind='personal'", task.ID).Scan(&n))
	if n != 3 {
		t.Fatal("receipt count", n)
	}
	var source store.MirrorSource
	source.Tenant = tenant
	source.APIBaseURL = in.APIBaseURL
	source.Repository = in.Repository
	source.Provider = in.Provider
	source.Local = home
	mirror := t.TempDir()
	for _, want := range []string{"matched", "head_mismatch", "matched"} {
		if want == "head_mismatch" {
			commit()
		}
		must(store.SyncOrcaMirror(ctx, mirror, source, true, db))
		var got string
		must(sql.QueryRow(ctx, `SELECT r.mirror_state FROM orca_personal_receipts r WHERE r.handoff_id=$1 AND r.action='report'`, h.HandoffID).Scan(&got))
		if got != want {
			t.Fatal("mirror", want, got)
		}
		if want == "head_mismatch" {
			run(false, "git", "branch", "-f", "saved-local", "HEAD")
			run(false, "git", "checkout", "-q", "saved-local")
			run(false, "git", "branch", "-f", "employee/issue-19", "HEAD~")
		}
	}
	must(sql.QueryRow(ctx, "SELECT count(*) FROM bot_deliveries WHERE task_id=$1 AND outcome='accepted'", taskID).Scan(&n))
	if n != 2 {
		t.Fatal("missing linked bot commands", n)
	}
	// Synthetic platform records, linked to this actual CLI report.
	var head string
	must(sql.QueryRow(ctx, "SELECT head_sha FROM orca_personal_receipts WHERE handoff_id=$1 AND action='report'", h.HandoffID).Scan(&head))
	if os.Getenv("ORCA_TEST_RETURN") == "1" {
		run(false, "git", "checkout", "-q", "employee/issue-19")
		must(os.WriteFile(filepath.Join(home, "retry.go"), []byte("package retry\n// pending personal change\n"), 0600))
		run(true, cli, "personal", "handback", id, "--confirm", head)
		run(false, cli, "personal", "handback", id, "--confirm", head, "--include-worktree")
		if !strings.Contains(run(false, cli, "personal", "handback", id, "--confirm", head, "--include-worktree"), "replayed") {
			t.Fatal("return replay")
		}
	}
	review := uuid.New()
	seed := func(query string, args ...any) { _, e := sql.Exec(ctx, query, args...); must(e) }
	del, job, reqID := uuid.New(), uuid.New(), uuid.New()
	seed("INSERT INTO webhook_deliveries(id,provider,delivery_id,event_name,payload,received_at) VALUES($1,'github',$2,'pull_request','{}',now()-interval '9 minutes')", del, del.String())
	seed(`INSERT INTO review_jobs(id,tenant_id,installation_id,delivery_id,provider,api_base_url,repository,clone_url,review_number,base_ref,base_sha,head_ref,head_sha,state) VALUES($1,$2,$3,$4,'github','https://api.github.com','team/repo','https://github.com/team/repo.git',3,'main',$5,'employee/issue-19',$6,'succeeded')`, job, tenant, grant.ID, del, strings.Repeat("a", 40), head)
	seed(`INSERT INTO review_requests(id,tenant_id,installation_id,provider,api_base_url,repository,review_number) VALUES($1,$2,$3,'github','https://api.github.com','team/repo',3)`, reqID, tenant, grant.ID)
	seed(`INSERT INTO review_runs(id,request_id,legacy_job_id,revision,state,trigger_kind,review_mode,head_sha,base_sha,finished_at) VALUES($1,$2,$3,1,'completed','pull_request','standard',$4,$5,now())`, review, reqID, job, head, strings.Repeat("a", 40))
	seed("UPDATE review_requests SET current_run_id=$2 WHERE id=$1", reqID, review)
	// Make the missing platform check old enough for a delivery incident.
	seed("UPDATE review_runs SET revision=3,created_at=now()-interval '8 minutes' WHERE id=$1", review)
	for index, phase := range []string{"acknowledged", "admitted"} {
		message := uuid.New()
		seed(`INSERT INTO outbox_messages(id,aggregate_type,aggregate_id,topic,dedupe_key,payload,publish_attempts,created_at,published_at)
 VALUES ($1,'review_run',$2,$3,$4,jsonb_build_object('revision',$5::int),1,now()-interval '7 minutes'+$5*interval '1 second',now()-interval '6 minutes'+$5*interval '1 second')`, message, review, "review.run."+phase, message.String(), index+1)
		seed(`INSERT INTO inbox_messages(consumer,message_id,state,attempt,updated_at,completed_at) VALUES ('fixture',$1,'completed',1,now()-interval '5 minutes',now()-interval '5 minutes')`, message)
	}
	seed(`INSERT INTO review_merge_gate_decisions(run_id,enabled,threshold,conclusion,blocking_findings,finding_count,configuration_content_sha256,origin_scope_kind,origin_revision,evaluation_version) VALUES($1,true,'high','success',0,0,repeat('e',64),'tenant',1,'fixture')`, review)
	seed(`INSERT INTO review_provider_check_observations(run_id,head_sha,state,observed_at,checks) VALUES($1,$2,'observed',now(),'[{"origin":"independent","kind":"check_run","state":"success","review_number":3,"name":"unit"}]') ON CONFLICT(run_id) DO UPDATE SET state='observed',observed_at=now(),checks=excluded.checks`, review, head)
	t.Log("Signed Issue #19 -> approved task -> routed attempt -> simulated Run -> CLI request -> signed takeover -> reconciliation -> CLI bind/report -> mirror matched, changed and matched again")
}

func runConsoleBrowser(t *testing.T, ctx context.Context, db *store.PostgresStore, web, version string, watch bool) {
	t.Helper()
	mux := http.NewServeMux()
	New(db, fixedAuthenticator{}, "", "").Register(mux)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && (r.URL.Path == "/v1/tenants/xingye/orca-devices" || r.URL.Path == "/v1/tenants/xingye/personal-orca" && r.Header.Get("X-OpenReview-Device") != "") {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("X-Development-Subject") != "fixture" || (r.Method != "GET" && r.URL.Path != "/v1/tenants/xingye/orca-operations" && r.URL.Path != "/v1/tenants/xingye/skill-console" && r.URL.Path != "/v1/tenants/xingye/bots" && !(r.Method == http.MethodPut && r.URL.Path == "/v1/tenants/xingye/agent-task-policies")) {
			w.WriteHeader(403)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer api.Close()
	cmd := exec.CommandContext(ctx, "node", "../../apps/web/scripts/orca-local-browser.mjs", web, api.URL)
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "NODE_PATH=" + os.Getenv("NODE_PATH"), "ORCA_SHOTS=" + os.Getenv("ORCA_SHOTS"), "ORCA_TEST_VERSION=" + version, "NEXT_TELEMETRY_DISABLED=1"}
	if os.Getenv("ORCA_COLLAB_UI") == "1" {
		cmd.Env = append(cmd.Env, "ORCA_COLLAB_UI=1")
	}
	if watch {
		cmd.Env = append(cmd.Env, "ORCA_WATCH_UI=1")
	}
	if os.Getenv("ORCA_TEST_CLI") != "" {
		cmd.Env = append(cmd.Env, "ORCA_TEST_PERSONAL=1", "ORCA_TEST_CLI="+os.Getenv("ORCA_TEST_CLI"), "ORCA_DEVICE_HOME="+t.TempDir())
	}
	if os.Getenv("ORCA_TEST_RETURN") == "1" {
		cmd.Env = append(cmd.Env, "ORCA_TEST_RETURN=1")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}
