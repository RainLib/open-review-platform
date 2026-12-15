package agentnode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agentplan"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Run only against a disposable database with current migrations.
func TestNodeWithPostgresAndCodex(t *testing.T) {
	dsn := os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL")
	bin := os.Getenv("OPENREVIEW_TEST_CODEX_BINARY")
	if dsn == "" || bin == "" || os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" {
		t.Skip("requires disposable migrated PostgreSQL and Codex")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.Connect(ctx, dsn)
	must(err)
	defer conn.Close(context.Background())
	s, err := store.Open(ctx, dsn)
	must(err)
	defer s.Close()
	tenant, installation := uuid.New(), uuid.New()
	slug := "node-" + tenant.String()[:8]
	exec := func(query string, args ...any) { t.Helper(); _, e := conn.Exec(ctx, query, args...); must(e) }
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Node fixture')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'owner','owner',true),($1,'reviewer','reviewer',true)`, tenant)
	exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state) VALUES($1,$2,'github',$3,'team/repo','https://api.github.com','fixture','verified')`, installation, tenant, installation.String())
	workflow := domain.AgentWorkflowPolicy{Enabled: true, RequireCriterionEvidence: true, MaxRepairCycles: 2, MaxTaskAttempts: 3}
	_, err = s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", Mode: "manual", DecisionBackend: "deterministic", Workflow: &workflow})
	must(err)
	issue := domain.AgentTaskIssueSnapshot{Title: "Fix retry status in the worker", Body: "Observed behavior: final failures disappear. Expected behavior: retain the final failure.\n## Acceptance criteria\n- Retry exactly twice\n- Show the final failure"}
	input := domain.AgentTaskInput{Provider: domain.ProviderGitHub, APIBaseURL: "https://api.github.com", Repository: "team/repo", OriginKind: "issue", OriginNumber: 18, Intent: "implement"}
	input.OriginRevision = domain.AgentIssueRevision(input.Provider, input.APIBaseURL, input.Repository, 18, issue.Title, issue.Body)
	issue.Revision = input.OriginRevision
	task, err := s.CreateAgentTask(ctx, "reviewer", slug, input)
	must(err)
	snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "main", BaseSHA: strings.Repeat("a", 40), Issue: &issue}
	sections, err := (agentplan.Planner{}).Generate(ctx, task, snapshot)
	must(err)
	snapshot.GeneratedPlan = &sections
	_, err = s.RecordAgentTaskSourceSnapshot(ctx, task.ID, snapshot)
	must(err)

	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || !strings.Contains(in.Input, "Retry exactly twice") || !strings.Contains(in.Input, snapshot.BaseSHA) {
			t.Error("missing frozen evidence")
			return
		}
		text := "finding"
		if strings.Contains(in.Input, `"clarification":"clarify"`) {
			text = `{"question":"which period?","analysis":"pending"}`
		}
		if strings.Contains(in.Input, `"clarification":"three years"`) && strings.Contains(in.Input, "which period?") {
			text = "confirmed"
		}
		if strings.Contains(in.Input, `"previous_analysis":"finding"`) {
			text = "checklist"
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":%q}]}]}`, text)
	}))
	defer model.Close()
	cfg := Config{Scope: domain.AnalysisNode{Name: slug, TenantID: tenant, InstallationID: installation, Repository: task.Repository, Capacity: 2}, Binary: bin, Root: t.TempDir(), Account: "fixture", Model: Model{model.URL + "/v1", "gpt-6-sol", "dummy", model.Client()}}
	finished := make(chan error, 1)
	go func() { finished <- Serve(ctx, s, cfg) }()
	defer func() {
		cancel()
		select {
		case e := <-finished:
			if e != nil && e != context.Canceled {
				t.Error(e)
			}
		case <-time.After(10 * time.Second):
			t.Error("node did not exit")
		}
	}()
	wait := func(ready func(domain.AgentTaskDetail) bool) domain.AgentTaskDetail {
		for {
			d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
			must(e)
			if ready(d) {
				return d
			}
			if len(d.Sessions) > 0 && len(d.Sessions[0].Turns) > 0 {
				turn := d.Sessions[0].Turns[0]
				if turn.FinishedAt != nil && turn.State != "completed" {
					t.Fatal(turn)
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	d := wait(func(d domain.AgentTaskDetail) bool { return d.AnalysisAvailable })
	a := domain.SessionAction{Action: "analysis", PlanID: d.Plans[0].ID, RequestID: uuid.New()}
	for _, expected := range []string{"finding", "checklist", `{"question":"which period?","analysis":"pending"}`, "confirmed"} {
		receipt, err := s.ManageAgentSession(ctx, "owner", slug, task.ID, a)
		must(err)
		d = wait(func(d domain.AgentTaskDetail) bool {
			return len(d.Sessions) > 0 && d.Sessions[0].Turns[0].ID == receipt.TurnID && d.Sessions[0].Turns[0].State == "completed"
		})
		if len(d.Sessions) != 1 || d.Sessions[0].Turns[0].Result != expected || len(d.Attempts) != 0 || d.Task.State != "awaiting_approval" {
			t.Fatal(d.Sessions)
		}
		a.Action = "verification"
		if expected == "checklist" {
			a.Action = "followup"
			a.Text = "clarify"
		}
		if d.Sessions[0].Question != nil {
			a.Action = "answer"
			a.Text = "three years"
			a.QuestionID = d.Sessions[0].Question.ID
		}
		a.RequestID = uuid.New()
		a.SessionID = receipt.SessionID
	}
}
