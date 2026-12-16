package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestOrcaConsole(t *testing.T) {
	ctx := t.Context()
	s, slug, task, _, n, exec, must := sessionFixture(t)
	exec(`INSERT INTO orca_pool_reports(policy_id,installation_id,report) SELECT id,$1,'{"Nodes":[{"Name":"east","Run":"r","State":"ready","Active":1,"Capacity":3,"EffectiveCapacity":2,"Pressure":85,"Metrics":{"threads":7,"processes":1,"active":2,"waiting":3,"tests":1,"rpm":12}}]}' FROM agent_task_policies WHERE tenant_id=$2`, n.InstallationID, n.TenantID)
	exec("INSERT INTO provider_actor_mappings(tenant_id,provider,subject,external_id) VALUES($1,'github','owner','8123')", n.TenantID)
	members, err := s.ListMemberships(ctx, "owner", slug, 100)
	must(err)
	if len(members) < 2 || members[0].GitHubID != "8123" || members[1].GitHubID != "" {
		t.Fatal("unexpected provider identity mapping")
	}
	nodes, err := s.ConsoleNodes(ctx, "owner", slug)
	must(err)
	if len(nodes) != 1 || nodes[0].Capacity != 3 || nodes[0].Active != 2 || nodes[0].EffectiveCapacity != 2 || nodes[0].Threads == nil || *nodes[0].Threads != 7 || nodes[0].Pressure == nil || *nodes[0].Pressure != 85 {
		t.Fatal(nodes)
	}
	if _, err = s.ConsoleNodes(ctx, "reviewer", slug); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	c := PoolCommand{Policy: nodes[0].Policy, Installation: n.InstallationID, Node: "east", Run: "wrong", Action: "drain"}
	reject := func(e error) {
		t.Helper()
		if !errors.Is(e, ErrInvalidAgentTask) {
			t.Fatalf("expected stale/invalid, got %v", e)
		}
	}
	reject(s.QueuePoolCommand(ctx, "owner", slug, c))
	c.Run = "r"
	reject(s.QueuePoolCommand(ctx, "reviewer", slug, c))
	must(s.QueuePoolCommand(ctx, "owner", slug, c))
	reject(s.QueuePoolCommand(ctx, "owner", slug, c))
	exec("UPDATE orca_pool_reports SET updated_at=now()-interval '2 minutes'")
	nodes, err = s.ConsoleNodes(ctx, "owner", slug)
	must(err)
	if nodes[0].State != "stale" || nodes[0].Pending != "drain" {
		t.Fatal(nodes)
	}
	exec("UPDATE orca_pool_commands SET applied_at=now()")
	reject(s.QueuePoolCommand(ctx, "owner", slug, c))
	queue, err := s.ListAgentTasksAssigned(ctx, "owner", slug, 10, uuid.Nil, "delivery")
	must(err)
	if len(queue.Tasks) != 0 {
		t.Fatal("pending plan leaked into acceptance queue")
	}
	d, err := s.GetAgentTask(ctx, "owner", slug, task.ID)
	must(err)
	if d.Task.Flow == nil || d.Task.Flow.Title == "" {
		t.Fatal("missing task title")
	}
	a, err := s.ListAssignments(ctx, "owner", slug, task.ID, 0)
	must(err)
	if len(a.Events) == 0 {
		t.Fatal("no assignment")
	}
	in := ConsoleNoteInput{Request: uuid.New(), Event: a.Events[0].Seq, Revision: d.Task.Revision, Text: "Keep the draft"}
	actor := a.Events[0].Assignment.Assignee
	reject(s.AddConsoleNote(ctx, "other", slug, task.ID, in))
	must(s.AddConsoleNote(ctx, actor, slug, task.ID, in))
	must(s.AddConsoleNote(ctx, actor, slug, task.ID, in))
	in.Revision++
	reject(s.AddConsoleNote(ctx, actor, slug, task.ID, in))
	exec("INSERT INTO memberships(tenant_id,subject,role,active) VALUES($1,'observer','viewer',true)", n.TenantID)
	for user, want := range map[string]int{"owner": 1, "observer": 0} {
		page, err := s.ListAssignments(ctx, user, slug, task.ID, 0)
		must(err)
		if len(page.Events[0].Notes) != want {
			t.Fatal(user, page)
		}
	}
}
