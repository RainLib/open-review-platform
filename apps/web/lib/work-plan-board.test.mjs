import test from "node:test";
import assert from "node:assert/strict";
import { workPlanStage, workPlanNextAction, workPlanHandlingLabel, workPlanAssigneeLabel } from "./work-plan-board.ts";

const item = { issue_state: "published", dependencies_ready: true, node: { depends_on: [] } };
test("board uses explicit current acceptance, not a successful attempt or Draft", () => {
  assert.equal(workPlanStage({ ...item, agent_task_state: "completed", draft_url: "https://example.test" }), "acceptance");
  assert.equal(workPlanStage({ ...item, acceptance_state: "accepted" }), "accepted");
  assert.equal(workPlanStage({ ...item, acceptance_state: "stale_acceptance", agent_task_state: "completed" }), "attention");
  assert.equal(workPlanStage({ ...item, acceptance_state: "checks_failed", agent_task_state: "completed" }), "attention");
  assert.equal(workPlanStage({ ...item, acceptance_state: "accepted", error_code: "failed" }), "attention");
});
test("board distinguishes blocked, running and pending work and gives an action", () => {
  const blocked = { ...item, dependencies_ready: false, node: { depends_on: ["upstream"] } };
  assert.equal(workPlanStage(blocked), "attention");
  assert.match(workPlanNextAction(blocked, "approved", false), /prerequisite/);
  assert.equal(workPlanStage({ ...item, agent_task_state: "executing" }), "executing");
  assert.equal(workPlanStage({ ...item, issue_state: "unpublished" }), "pending");
  assert.equal(workPlanStage({ ...item, agent_task_state: "needs_attention" }), "attention");
  assert.match(workPlanNextAction({ ...item, acceptance_state: "awaiting_acceptance" }, "approved", true), /验收/);
});

test("human items remain visible without implying acceptance", () => {
  const human = { ...item, node: { depends_on: [], handling: "human" } };
  assert.equal(workPlanStage(human), "pending");
  assert.match(workPlanNextAction(human, "approved", false), /human delivery evidence/);
});

test("published Issues can be triaged while prerequisites are pending", () => {
  const triage = { ...item, dependencies_ready: false, node: { handling: "triage", depends_on: ["api"] } };
  assert.match(workPlanNextAction(triage, "approved", true), /选择员工/);
  const returned = { ...triage, decision_handling: "returned" };
  assert.equal(workPlanStage(returned), "attention");
  assert.equal(workPlanHandlingLabel(returned, true), "已退回");
  assert.match(workPlanNextAction(returned, "approved", true), /再次分流/);
  const pending = { ...triage, decision_handling: "human", error_code: "provider_assignee_unconfirmed" };
  assert.match(workPlanNextAction(pending, "approved", true), /核对原 Issue 的负责人/);
  assert.match(workPlanNextAction({ ...triage, decision_handling: "automation" }, "approved", true), /等待上游/);
});

test("card owner reflects post-Issue selection and confirmation", () => {
  assert.equal(workPlanAssigneeLabel(item, true), undefined);
  const selected = { ...item, decision_assignee_id: "12345", node: { depends_on: [], assignee_id: "123" } };
  assert.match(workPlanAssigneeLabel(selected, true).text, /12345.*待确认/);
  assert.equal(workPlanAssigneeLabel({ ...selected, confirmed_assignee_id: "12345" }, true).text, "12345");
});
