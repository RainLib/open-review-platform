package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/agenttasksource/identity"
	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/webhook"
	"github.com/google/uuid"
)

func TestNativeIssueAdmissionSeparatesProvidersAndInstancesAndDeduplicates(t *testing.T) {
	dsn := os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL")
	if dsn == "" || os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" {
		t.Skip("native Issue admission needs an isolated PostgreSQL database")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const repository, number = "team/project", 42
	const title = "Retries lose their result"
	const body = "Observed behavior: retries duplicate work. Expected behavior: one durable result. Acceptance criteria: a regression test proves retries produce one result."
	tenant, modelConfig := uuid.New(), uuid.New()
	tag := tenant.String()[:8]
	slug := "native-issues-" + tag
	lifecycleID, commandID := "lifecycle-"+tag, "comment-"+tag
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Native Issue admission fixtures')`, tenant, slug)
	exec(`INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'owner','owner')`, tenant)
	exec(`INSERT INTO provider_actor_mappings(tenant_id,provider,external_id,subject) VALUES($1,'github','14','owner'),($1,'gitlab','14','owner')`, tenant)
	route, err := json.Marshal(domain.ModelRouteConfig{
		Enabled: true, Provider: "openai-compatible", Protocol: "openai-chat", BaseURL: "https://models.example/v1/chat/completions", Model: "fixture",
		CredentialRef: "env://OPEN_REVIEW_MODEL_SECRET_PRIMARY", Effort: "low", MaxPromptTokens: 8000, TokenBudget: 128000, SubtaskTimeoutMinutes: 2, MaxConcurrentRuns: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO review_configurations(id,tenant_id,section,scope_kind,scope_ref,active) VALUES($1,$2,'models','tenant','',TRUE)`, modelConfig, tenant)
	exec(`INSERT INTO review_configuration_versions(configuration_id,revision,content,content_sha256,created_by) VALUES($1,1,$2::jsonb,'fixture-route-sha','owner')`, modelConfig, route)

	taskIDs, jobIDs := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	var priorIssueRevision string
	for index, fixture := range []struct {
		provider domain.Provider
		webBase  string
		draft    string
	}{
		{domain.ProviderGitHub, "https://ghe-" + tag + ".example", "/pull/96"},
		{domain.ProviderGitLab, "https://gitlab-" + tag + ".example/first", "/-/merge_requests/96"},
		{domain.ProviderGitLab, "https://gitlab-" + tag + ".example/second", "/-/merge_requests/96"},
	} {
		var event domain.ProviderIssueEvent
		var command domain.AgentTaskCommandEvent
		clone := fixture.webBase + "/" + repository + ".git"
		if fixture.provider == domain.ProviderGitHub {
			repo := fmt.Sprintf(`"repository":{"full_name":%q,"clone_url":%q},"installation":{"id":77}`, repository, clone)
			issue := fmt.Sprintf(`"issue":{"number":%d,"title":%q,"body":%q,"labels":[{"name":"bug"}],"user":{"login":"author","type":"User"}}`, number, title, body)
			event, _, err = webhook.NormalizeGitHubIssue(lifecycleID, []byte(`{"action":"opened",`+repo+","+issue+"}"), time.Now())
			if err == nil {
				command, _, err = webhook.NormalizeGitHubAgentTaskIssueComment(commandID, []byte(`{"action":"created",`+repo+","+issue+`,"comment":{"id":13,"user":{"id":14},"body":"@openreview implement"}}`))
			}
		} else {
			project := fmt.Sprintf(`"project":{"id":77,"path_with_namespace":%q,"git_http_url":%q}`, repository, clone)
			fields := fmt.Sprintf(`"iid":%d,"project_id":77,"title":%q,"description":%q`, number, title, body)
			event, _, err = webhook.NormalizeGitLabIssue(lifecycleID, []byte(`{"object_kind":"issue",`+project+`,"object_attributes":{"action":"open",`+fields+`},"user":{"username":"author"},"labels":[{"title":"bug"}]}`), time.Now())
			if err == nil {
				command, _, err = webhook.NormalizeGitLabAgentTaskIssueNote(commandID, []byte("{"+project+`,"issue":{`+fields+`,"labels":[{"title":"bug"}]},"object_attributes":{"action":"create","id":13,"project_id":77,"noteable_type":"Issue","note":"@openreview implement"},"user":{"id":14}}`))
			}
		}
		if err != nil || !event.Valid() || !command.Valid() || event.APIBaseURL != command.APIBaseURL {
			t.Fatalf("%s Issue fixture normalization: event=%#v command=%#v err=%v", fixture.webBase, event, command, err)
		}
		install := uuid.New()
		exec(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state,automatic_reviews)
			VALUES($1,$2,$3,'77',$4,$5,'fixture','verified',TRUE)`, install, tenant, event.Provider, repository, event.APIBaseURL)
		if _, err := s.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{
			Provider: event.Provider, APIBaseURL: event.APIBaseURL, Repository: repository, Mode: "manual", DecisionBackend: "deterministic", AutoAdmissionEnabled: true, AutoAdmissionLabel: "bug",
		}); err != nil {
			t.Fatal(err)
		}
		admit, err := s.EnqueueProviderIssueAnalysis(ctx, event)
		if err != nil || admit.Duplicate || admit.Skipped || admit.Job.ID == uuid.Nil || admit.Job.InstallationID != install || jobIDs[admit.Job.ID] {
			t.Fatalf("%s Issue analysis=%#v err=%v", fixture.webBase, admit, err)
		}
		jobIDs[admit.Job.ID] = true
		task, err := s.CreateAgentTaskFromProviderIssue(ctx, "owner", slug, admit.Job.ID, admit.Job.Revision)
		if err != nil || task.ID == uuid.Nil || taskIDs[task.ID] || task.InstallationID != install ||
			task.Provider != event.Provider || task.APIBaseURL != event.APIBaseURL || task.Repository != repository || task.OriginNumber != number || task.OriginRevision != command.IssueRevision {
			t.Fatalf("%s Issue task=%#v err=%v", fixture.webBase, task, err)
		}
		taskIDs[task.ID] = true
		if _, err := s.CreateAgentTaskFromProviderIssue(ctx, "owner", slug, admit.Job.ID, admit.Job.Revision); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate console request should not create a task: %v", err)
		}
		if auto, err := s.ProcessAutomaticAgentTask(ctx, event); err != nil || !auto.Accepted || auto.TaskID == nil || *auto.TaskID != task.ID {
			t.Fatalf("%s auto candidate did not reuse its task: %#v err=%v", fixture.webBase, auto, err)
		}
		commandTask, err := s.ProcessAgentTaskCommand(ctx, command, "implement", command.Body)
		if err != nil || !commandTask.Accepted || commandTask.TaskID == nil || *commandTask.TaskID != task.ID {
			t.Fatalf("%s Issue command attached to wrong task: %#v err=%v", fixture.webBase, commandTask, err)
		}
		if index == 1 {
			// Simulate Issue rows written before instance-qualified delivery IDs.
			// They must still suppress a replay here but not the second instance.
			exec(`UPDATE webhook_deliveries SET delivery_id=$1 WHERE id=(SELECT last_delivery_id FROM provider_issue_analysis_jobs WHERE id=$2)`, lifecycleID, admit.Job.ID)
			exec(`UPDATE agent_task_interactions SET provider_delivery_id=$1 WHERE task_id=$2 AND command='implement'`, commandID, task.ID)
		}
		if replay, err := s.EnqueueProviderIssueAnalysis(ctx, event); err != nil || !replay.Duplicate {
			t.Fatalf("repeated lifecycle delivery was admitted: %#v err=%v", replay, err)
		}
		if replay, err := s.ProcessAgentTaskCommand(ctx, command, "implement", command.Body); err != nil || !replay.Duplicate {
			t.Fatalf("repeated command delivery was admitted: %#v err=%v", replay, err)
		}
		command.DeliveryID += "-redelivered"
		if replay, err := s.ProcessAgentTaskCommand(ctx, command, "implement", command.Body); err != nil || !replay.Accepted || replay.TaskID == nil || *replay.TaskID != task.ID {
			t.Fatalf("same Issue under a new delivery ID created a task: %#v err=%v", replay, err)
		}
		if priorIssueRevision != "" {
			foreign := command
			foreign.IssueRevision = priorIssueRevision
			if _, err := s.ProcessAgentTaskCommand(ctx, foreign, "implement", command.Body); !errors.Is(err, ErrInvalidAgentTask) {
				t.Fatalf("a different API instance's Issue revision was accepted: %v", err)
			}
		}
		priorIssueRevision = task.OriginRevision

		exec(`UPDATE provider_installations SET repository_scope='other/project' WHERE id=$1`, install)
		if _, err := s.LoadAgentTaskSourceTarget(ctx, task.ID); !errors.Is(err, ErrNoQueuedAgentTask) {
			t.Fatalf("revoked repository scope could still resolve source: %v", err)
		}
		exec(`UPDATE provider_installations SET repository_scope=$2 WHERE id=$1`, install, repository)
		snapshot := domain.AgentTaskSourceSnapshot{BaseRef: "trunk", TargetBranch: "other-branch", BaseSHA: strings.Repeat("a", 40), Issue: &domain.AgentTaskIssueSnapshot{Title: title, Body: body, Revision: task.OriginRevision}}
		if _, err := s.RecordAgentTaskSourceSnapshot(ctx, task.ID, snapshot); !errors.Is(err, ErrInvalidAgentTask) {
			t.Fatalf("different delivery base was frozen: %v", err)
		}
		snapshot.TargetBranch = snapshot.BaseRef
		task, err = s.RecordAgentTaskSourceSnapshot(ctx, task.ID, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		target, err := identity.DeliveryTargetForIssue(task)
		if err != nil || target.Provider != event.Provider || target.APIBaseURL != event.APIBaseURL || target.Repository != repository || target.TargetBranch != snapshot.BaseRef {
			t.Fatalf("durable delivery target=%#v err=%v", target, err)
		}
		native := fixture.webBase + "/" + repository + fixture.draft
		if got, err := canonicalAgentResultURL(task, native, 96, domain.AgentDraftURLPolicy{}); err != nil || got != native {
			t.Fatalf("native result URL=%q err=%v", got, err)
		}
		if _, err := canonicalAgentResultURL(task, strings.Replace(native, repository, "other/project", 1), 96, domain.AgentDraftURLPolicy{}); err == nil {
			t.Fatal("cross-repository PR/MR receipt was accepted")
		}
		if index == 2 {
			edited := []byte(strings.Replace(strings.Replace(string(event.Payload), `"action":"open"`, `"action":"update"`, 1), body, body+" Updated reproduction.", 1))
			edit, accepted, err := webhook.NormalizeGitLabIssue(lifecycleID+"-edited", edited, time.Now())
			if err != nil || !accepted {
				t.Fatalf("edit fixture: accepted=%t err=%v", accepted, err)
			}
			if changed, err := s.EnqueueProviderIssueAnalysis(ctx, edit); err != nil || changed.Job.Revision != 2 || changed.Job.ID != admit.Job.ID {
				t.Fatalf("Issue edit did not advance its own job revision: %#v err=%v", changed, err)
			}
			if _, err := s.CreateAgentTaskFromProviderIssue(ctx, "owner", slug, admit.Job.ID, 1); !errors.Is(err, ErrRevisionConflict) {
				t.Fatalf("stale retained Issue revision was admitted: %v", err)
			}
		}
	}
	var tasks, sourceRequests, executionRequests int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM agent_tasks WHERE tenant_id=$1`, tenant).Scan(&tasks); err != nil || tasks != 3 {
		t.Fatalf("want exactly three native tasks, got %d (%v)", tasks, err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT
			count(*) FILTER(WHERE o.topic='agent.task.source.resolve.requested'),
			count(*) FILTER(WHERE o.topic='agent.task.execute.requested')
		FROM outbox_messages o JOIN agent_tasks t ON t.id=o.aggregate_id WHERE t.tenant_id=$1`, tenant).Scan(&sourceRequests, &executionRequests); err != nil || sourceRequests != 3 || executionRequests != 0 {
		t.Fatalf("source=%d execution=%d err=%v, want one source dispatch per task and no execution before approval", sourceRequests, executionRequests, err)
	}
}
