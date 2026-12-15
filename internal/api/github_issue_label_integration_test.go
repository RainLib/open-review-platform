package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/RainLib/open-review-platform/internal/migrate"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestSignedGitHubIssueLabelAdmission(t *testing.T) {
	dsn := isolatedIssueLabelDatabase(t)
	ctx := t.Context()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	postgres, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer postgres.Close()

	const repository, secret = "acme/widgets", "fixture-secret"
	const title, body = "Retries lose state", "Observed: retries lose state. Expected: one result. Acceptance: a regression test covers retries."
	const admissionLabel = "Ready for Dev"
	tenant, installation := uuid.New(), uuid.New()
	slug := "label-" + tenant.String()
	host := "https://" + slug + ".example"
	apiBase := host + "/api/v3"
	setup := &pgx.Batch{}
	setup.Queue(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,'Label admission')`, tenant, slug)
	setup.Queue(`INSERT INTO memberships(tenant_id,subject,role) VALUES($1,'owner','owner')`, tenant)
	setup.Queue(`INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,automatic_reviews,verification_state)
		VALUES($1,$2,'github','77',$3,$4,'fixture',TRUE,'verified')`, installation, tenant, repository, apiBase)
	if err := db.SendBatch(ctx, setup).Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_LLM_URL", "https://model.example/v1/chat/completions")
	t.Setenv("OCR_LLM_MODEL", "fixture")

	mux := http.NewServeMux()
	New(postgres, nil, secret, "").Register(mux)
	payload := func(action, added string, number int, text string, labels ...string) []byte {
		t.Helper()
		names := make([]map[string]string, 0, len(labels))
		for _, name := range labels {
			names = append(names, map[string]string{"name": name})
		}
		event := map[string]any{
			"action": action, "installation": map[string]int{"id": 77},
			"repository": map[string]string{"full_name": repository, "clone_url": host + "/" + repository + ".git"},
			"issue": map[string]any{"number": number, "state": "open", "title": title, "body": text,
				"user": map[string]string{"login": "alice", "type": "User"}, "labels": names},
		}
		if added != "" {
			event["label"] = map[string]string{"name": added}
		}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	deliver := func(id, key string, raw []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(raw))
		req.Header.Set("X-GitHub-Event", "issues")
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("X-Hub-Signature-256", githubSignature(key, raw))
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("delivery %s: status=%d want=%d body=%s", id, res.Code, status, res.Body)
		}
		return res
	}
	labelReceipt := func(id string, raw []byte) domain.AgentTaskCommandOutcome {
		t.Helper()
		response := deliver(id, secret, raw, http.StatusAccepted)
		var outcome domain.AgentTaskCommandOutcome
		if err := json.Unmarshal(response.Body.Bytes(), &outcome); err != nil {
			t.Fatal(err)
		}
		return outcome
	}

	var triage struct {
		JobID uuid.UUID `json:"job_id"`
	}
	opened := deliver("open", secret, payload("opened", "", 17, body, "bug"), http.StatusAccepted)
	if err := json.Unmarshal(opened.Body.Bytes(), &triage); err != nil || triage.JobID == uuid.Nil {
		t.Fatalf("opened Issue triage: body=%s err=%v", opened.Body, err)
	}
	labeled := payload("labeled", admissionLabel, 17, body, "bug", admissionLabel)
	deliver("no-policy", secret, labeled, http.StatusNoContent)
	_, err = postgres.SaveAgentTaskPolicy(ctx, "owner", slug, domain.AgentTaskPolicyInput{
		Provider: domain.ProviderGitHub, APIBaseURL: apiBase, Repository: repository, Mode: "manual",
		AutoAdmissionEnabled: true, AutoAdmissionLabel: strings.ToLower(admissionLabel), DecisionBackend: "deterministic",
	})
	if err != nil {
		t.Fatal(err)
	}
	deliver("bad-signature", "wrong-key", labeled, http.StatusUnauthorized)
	deliver("wrong-installation", secret, bytes.ReplaceAll(labeled, []byte(`"id":77`), []byte(`"id":78`)), http.StatusNoContent)
	deliver("outside-scope", secret, bytes.ReplaceAll(labeled, []byte(repository), []byte("acme/other")), http.StatusNoContent)
	deliver("other-label", secret, payload("labeled", "urgent", 17, body, admissionLabel, "urgent"), http.StatusNoContent)
	deliver("removed", secret, payload("unlabeled", "urgent", 17, body, admissionLabel), http.StatusNoContent)
	deliver("missing-from-issue", secret, payload("labeled", admissionLabel, 17, body, "bug"), http.StatusNoContent)

	first := labelReceipt("label", labeled)
	if !first.Accepted || first.Duplicate || first.TaskID == nil {
		t.Fatalf("first label receipt=%+v", first)
	}
	taskID := *first.TaskID
	frozen := domain.AgentAutomaticIssueRevision(domain.ProviderGitHub, apiBase, repository, 17, title, body, []string{"bug", admissionLabel})
	task, err := postgres.GetAgentTask(ctx, "owner", slug, taskID)
	if err != nil || task.Task.InstallationID != installation || task.Task.RequestedBy != "policy:auto" || task.Task.OriginRevision != frozen ||
		task.Task.State != "received" || task.Task.SourceState != "pending" || len(task.Classifications) != 1 || len(task.Plans) != 0 || len(task.Attempts) != 0 {
		t.Fatalf("candidate=%+v err=%v", task, err)
	}
	analysis, err := postgres.GetProviderIssueAnalysis(ctx, "owner", slug, triage.JobID)
	if err != nil || analysis.Revision != 1 || strings.Join(analysis.Labels, ",") != "bug" ||
		analysis.AgentAdmission.ExistingTaskID == nil || *analysis.AgentAdmission.ExistingTaskID != taskID || analysis.AgentAdmission.CanRequest {
		t.Fatalf("existing Issue analysis=%+v err=%v", analysis, err)
	}
	if _, err := postgres.CreateAgentTaskFromProviderIssue(ctx, "owner", slug, triage.JobID, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("manual request from pre-label triage: err=%v, want conflict", err)
	}

	// A newer lifecycle snapshot arrives before the delayed/redelivered label.
	const editedBody = "Updated acceptance criteria after the label was removed."
	deliver("edit", secret, payload("edited", "", 17, editedBody, "bug"), http.StatusAccepted)
	const report = "Analysis of the updated acceptance criteria."
	if err := postgres.MarkProviderIssueAcknowledged(ctx, triage.JobID, 2, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.StageProviderIssueAnalysis(ctx, triage.JobID, 2, 1, report); err != nil {
		t.Fatal(err)
	}
	if err := postgres.CompleteProviderIssueAnalysis(ctx, triage.JobID, 2, 1, report); err != nil {
		t.Fatal(err)
	}
	if retry := labelReceipt("label", labeled); !retry.Duplicate || !retry.Accepted || retry.TaskID == nil || *retry.TaskID != taskID {
		t.Fatalf("redelivery of a lost response=%+v", retry)
	}
	if retry := labelReceipt("another-delivery", labeled); !retry.Accepted || retry.TaskID == nil || *retry.TaskID != taskID {
		t.Fatalf("distinct delivery of the same snapshot=%+v", retry)
	}
	_, err = postgres.RecordAgentTaskSourceSnapshot(ctx, taskID, domain.AgentTaskSourceSnapshot{
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
		Issue: &domain.AgentTaskIssueSnapshot{Title: title, Body: body, Labels: []string{"bug"}, Revision: frozen},
	})
	if !errors.Is(err, store.ErrNoQueuedAgentTask) {
		t.Fatalf("source capture after opt-in removal: err=%v, expected revoked task", err)
	}
	task, err = postgres.GetAgentTask(ctx, "owner", slug, taskID)
	if err != nil || task.Task.State != "cancelled" || len(task.Attempts) != 0 {
		t.Fatalf("delayed label revived a withdrawn task: %s, err=%v", task.Task.State, err)
	}
	analysis, err = postgres.GetProviderIssueAnalysis(ctx, "owner", slug, triage.JobID)
	if err != nil || analysis.Revision != 2 || analysis.Action != "edited" || analysis.State != domain.ProviderIssueAnalysisCompleted || analysis.Analysis != report ||
		analysis.ReceiptCount != 2 || analysis.AgentAdmission.ExistingTaskID != nil {
		t.Fatalf("newer analysis after old label deliveries=%+v err=%v", analysis, err)
	}
	var tasks, receipts, deliveries, acknowledgements, otherMessages int
	err = db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM agent_tasks WHERE tenant_id=$1),
		(SELECT count(*) FROM agent_task_interactions WHERE task_id=$2 AND command='auto'),
		(SELECT count(*) FROM webhook_deliveries WHERE provider='github' AND payload=$3::jsonb),
		count(*) FILTER (WHERE topic='review.interaction.response'), count(*) FILTER (WHERE topic<>'review.interaction.response')
		FROM outbox_messages WHERE aggregate_id=$2`, tenant, taskID, string(labeled)).Scan(&tasks, &receipts, &deliveries, &acknowledgements, &otherMessages)
	if err != nil || tasks != 1 || receipts != 2 || deliveries != 2 || acknowledgements != 1 || otherMessages != 0 {
		t.Fatalf("tasks=%d receipts=%d deliveries=%d acknowledgements=%d other messages=%d err=%v", tasks, receipts, deliveries, acknowledgements, otherMessages, err)
	}

	// The opened webhook may have been lost or predated the installation.
	anotherIssue := payload("labeled", admissionLabel, 18, body, admissionLabel)
	if collision := labelReceipt("label", anotherIssue); !collision.Duplicate || collision.Accepted || collision.TaskID != nil {
		t.Fatalf("same delivery ID for a different Issue returned a candidate: %+v", collision)
	}
	firstSeen := labelReceipt("label-only", anotherIssue)
	if !firstSeen.Accepted || firstSeen.TaskID == nil || *firstSeen.TaskID == taskID {
		t.Fatalf("first delivery for an existing Issue=%+v", firstSeen)
	}
	var triaged bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM provider_issue_analysis_jobs WHERE tenant_id=$1 AND issue_number=18)`, tenant).Scan(&triaged); err != nil || triaged {
		t.Fatalf("triage for label-only Issue=%t err=%v", triaged, err)
	}
}

// Completing analysis queues a globally claimable feedback poll. Give the
// webhook fixture its own database for the entire lifetime of that work.
func isolatedIssueLabelDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("OPEN_REVIEW_TEST_DATABASE_URL")
	if base == "" || os.Getenv("OPEN_REVIEW_TEST_ISOLATED_DATABASE") != "true" {
		t.Skip("signed label admission requires a disposable PostgreSQL server")
	}
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "openreview_label_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if _, err := admin.Exec(ctx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop label fixture database: %v", err)
		}
		admin.Close(ctx)
	})
	target.Path = "/" + name
	query := target.Query()
	query.Del("dbname")
	query.Del("database")
	target.RawQuery = query.Encode()
	dsn := target.String()
	if err := migrate.Apply(ctx, dsn, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	return dsn
}
