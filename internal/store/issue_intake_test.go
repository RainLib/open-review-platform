package store

import (
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestIssueIntakeShadowAndWithdrawal(t *testing.T) {
	ctx := t.Context()
	db, slug, manual, _, n, exec, must := sessionFixture(t)
	exec(`UPDATE agent_task_policies SET auto_admission_enabled=true,auto_admission_label='cloud' WHERE tenant_id=$1`, manual.TenantID)
	exec(`INSERT INTO agent_issue_intake(policy_id,installation_id,reconcile) SELECT id,$2,true FROM agent_task_policies WHERE tenant_id=$1`, manual.TenantID, n.InstallationID)
	now := time.Now().UTC()
	e := domain.ProviderIssueEvent{Provider: "github", APIBaseURL: manual.APIBaseURL, InstallationExternalID: n.InstallationID.String(), Repository: n.Repository, IssueNumber: 381, Title: "Fix retry handling", Body: "Retry requests in a bounded way. Acceptance criteria: show the error after two retries.", Author: "alice", Labels: []string{"cloud"}, Action: "labeled", AddedLabel: "cloud", ReceivedAt: now, SourceTime: now, EventName: "issues"}
	send := func() domain.AgentTaskCommandOutcome {
		e.DeliveryID = uuid.NewString()
		r, err := db.ProcessAutomaticAgentTask(ctx, e)
		must(err)
		return r
	}
	if send().Accepted {
		t.Fatal("shadow created a task")
	}
	scan, err := db.ClaimIssueScan(ctx)
	must(err)
	if scan.ID == uuid.Nil || scan.Page != 1 {
		t.Fatal(scan.ID)
	}
	e.ScanClaimID = scan.ID
	if send().Accepted {
		t.Fatal("shadow scan created task")
	}
	must(db.FinishIssueScan(ctx, scan.ID, true, true))
	if _, err := db.ProcessAutomaticAgentTask(ctx, e); err != ErrConflict {
		t.Fatal("stale scan applied", err)
	}
	e.ScanClaimID = uuid.Nil
	if db.FinishIssueScan(ctx, scan.ID, false, true) == nil {
		t.Fatal("stale cursor advanced")
	}
	exec(`UPDATE agent_issue_intake SET shadow=false WHERE installation_id=$1`, n.InstallationID)
	exec(`INSERT INTO work_plan_repository_groups(tenant_id,parent_installation_id,parent_repository,parent_provider_repository_id,members)
 VALUES($1,$2,$3,'parent','[]')`, manual.TenantID, n.InstallationID, n.Repository)
	e.Assigned = true
	if send().Accepted {
		t.Fatal("assigned Issue must stay with employee")
	}
	e.Assigned = false
	e.Labels = []string{"cloud", "openreview:plan"}
	if send().Accepted {
		t.Fatal("aggregate parent was also admitted to coding")
	}
	for i, action := range []string{"unlabeled", "closed", "labeled"} {
		e.Action = "labeled"
		e.Labels = []string{"cloud"}
		e.IssueNumber += i
		e.SourceTime = now.Add(time.Second)
		r := send()
		if !r.Accepted || r.TaskID == nil {
			t.Fatal(r)
		}
		e.Action = action
		e.RemovedLabel = "cloud"
		e.Labels = nil
		if action == "labeled" {
			e.AddedLabel = "openreview:plan"
			e.Labels = []string{"cloud", "openreview:plan"}
		}
		e.SourceTime = now.Add(time.Minute)
		send()
		d, err := db.GetAgentTask(ctx, "owner", slug, *r.TaskID)
		must(err)
		if d.Task.State != "cancelled" {
			t.Fatal(d.Task.State)
		}
		e.Action = "labeled"
		e.Labels = []string{"cloud"}
		e.AddedLabel = "cloud"
		e.SourceTime = now
		if send().Accepted {
			t.Fatal("out of order delivery admitted")
		}
	}
}
