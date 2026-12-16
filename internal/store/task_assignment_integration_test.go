package store

import (
	"errors"
	"testing"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

func TestHumanAssignmentRouting(t *testing.T) {
	ctx := t.Context()
	s, slug, task, plan, node, exec, must := sessionFixture(t)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'developer','reviewer',true),($1,'observer','viewer',true)`, task.TenantID)
	exec(`INSERT INTO provider_actor_mappings(tenant_id,provider,external_id,subject) VALUES($1,'github','35','developer'),($1,'gitlab','36','developer'),($1,'github','77','observer')`, task.TenantID)
	page := func(actor, queue string, want int) {
		t.Helper()
		p, e := s.ListAgentTasksAssigned(ctx, actor, slug, 1, uuid.Nil, queue)
		must(e)
		if len(p.Tasks) != want || want == 1 && (p.Tasks[0].ID != task.ID || queue == "mine" && p.Tasks[0].Flow.ViewerRole == "") {
			t.Fatalf("%s %s expected %d, got %+v", actor, queue, want, p)
		}
	}
	check := func(assigned, handler, reason string) {
		t.Helper()
		d, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
		must(e)
		f := d.Task.Flow
		if f == nil || f.Assignee != assigned || f.Handler != handler || f.AssignmentReason != reason {
			t.Fatalf("wanted %s/%s (%s) got %+v", assigned, handler, reason, f)
		}
	}
	check("reviewer", "owner", "requester")
	page("reviewer", "mine", 1)
	page("owner", "mine", 1)
	page("observer", "mine", 0)
	page("developer", "mine", 0)
	page("owner", "unassigned", 0)
	if _, e := s.ListAgentTasksAssigned(ctx, "outsider", slug, 5, uuid.Nil, "mine"); !errors.Is(e, ErrForbidden) {
		t.Fatal("nonmember", e)
	}
	now := time.Now().UTC()
	send := func(at int, ids ...string) {
		t.Helper()
		e := domain.ProviderIssueEvent{Provider: task.Provider, APIBaseURL: task.APIBaseURL, InstallationExternalID: node.InstallationID.String(), Repository: task.Repository, IssueNumber: task.OriginNumber, Title: "Issue", Author: "someone", ReceivedAt: now, SourceTime: now.Add(time.Duration(at) * time.Second), DeliveryID: uuid.NewString(), EventName: "issues", Action: "assigned", Assigned: len(ids) > 0, AssigneeIDs: ids}
		if !e.Assigned {
			e.Action = "unassigned"
		}
		_, err := s.ProcessAutomaticAgentTask(ctx, e)
		must(err)
	}
	// Reject an observer, unmapped ID and same ID on the wrong provider.
	send(1, "36", "77", "99")
	check("reviewer", "owner", "requester")
	send(3, "35", "77")
	send(2)
	check("developer", "owner", "issue")
	page("reviewer", "mine", 0)
	page("developer", "mine", 1)
	if _, e := s.ApproveAgentTaskPlan(ctx, "developer", slug, task.ID, plan.ID, domain.AgentTaskPlanApprovalInput{Revision: plan.Revision}); !errors.Is(e, ErrForbidden) {
		t.Fatalf("assignment incorrectly granted approval: %v", e)
	}
	exec(`UPDATE memberships SET active=false,deactivated_at=now(),deactivated_by='owner' WHERE tenant_id=$1 AND subject='developer'`, task.TenantID)
	check("reviewer", "owner", "requester")
	exec(`UPDATE memberships SET active=true,deactivated_at=NULL,deactivated_by='' WHERE tenant_id=$1 AND subject='developer'`, task.TenantID)
	check("developer", "owner", "issue")
	send(4)
	check("reviewer", "owner", "requester")
	exec(`UPDATE agent_task_plans SET created_by='owner' WHERE id=$1`, plan.ID)
	check("reviewer", "", "requester")
	page("owner", "unassigned", 1)
	page("owner", "mine", 1)
	page("owner", "escalated", 1)
	detail, e := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(e)
	if detail.Task.Flow.ViewerRole != "supervisor" || detail.PlanPermissions.CanApprovePlan {
		t.Fatal("escalation must not grant self approval")
	}
	exec(`UPDATE tenants SET allow_agent_plan_self_approval=true WHERE id=$1`, task.TenantID)
	check("reviewer", "owner", "requester")
	page("owner", "escalated", 0)
	page("owner", "unassigned", 0)
	exec(`UPDATE agent_tasks SET state='needs_attention' WHERE id=$1`, task.ID)
	check("reviewer", "reviewer", "requester")
	exec(`UPDATE agent_tasks SET requested_by='policy:auto',intake_actor_id='35' WHERE id=$1`, task.ID)
	check("developer", "developer", "intake")
	// An unrelated newer card must not hide the first personal task.
	exec(`INSERT INTO agent_tasks(tenant_id,installation_id,provider,api_base_url,repository,origin_kind,origin_number,origin_revision,intent,requested_by,execution_branch,state,created_at)
 SELECT tenant_id,installation_id,provider,api_base_url,repository,origin_kind,origin_number+1,origin_revision,intent,'owner','agent/'||gen_random_uuid()::text,'needs_attention',now()+interval '1 day' FROM agent_tasks WHERE id=$1`, task.ID)
	page("developer", "mine", 1)
	exec(`UPDATE agent_tasks SET state='cancelled' WHERE id=$1`, task.ID)
	check("", "", "")
	page("developer", "mine", 0)
}

func TestAssignmentFollowsEmployeeHandoff(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, _, exec, must := sessionFixture(t)
	exec(`INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'employee','reviewer',true)`, task.TenantID)
	id := uuid.New()
	in := domain.SessionAction{Action: "request_takeover", RequestID: id, Revision: task.Revision}
	for _, stage := range []string{"handoff", "reconcile", ""} {
		actor := "owner"
		if stage == "handoff" {
			actor = "employee"
		}
		_, err := s.ManageAgentSession(ctx, actor, slug, task.ID, in)
		must(err)
		d, err := s.GetAgentTask(ctx, "employee", slug, task.ID)
		must(err)
		f := d.Task.Flow
		if f.Action != stage || stage != "" && (f.Assignee != "employee" || f.Handler != "owner" || f.AssignmentReason != "handoff") || stage == "" && f.Assignee != "" {
			t.Fatalf("%s: %+v", stage, f)
		}
		in = domain.SessionAction{Action: "approve_takeover", HandoffID: id, Revision: d.Task.Revision, RequestID: uuid.New()}
		if stage == "reconcile" {
			in.Action = "confirm_takeover"
			in.Text = "Worker stopped, no Draft, verified base."
		}
	}
}
