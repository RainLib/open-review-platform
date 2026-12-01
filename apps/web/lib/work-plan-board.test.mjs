import test from "node:test";
import assert from "node:assert/strict";
import { workPlanStage, workPlanNextAction } from "./work-plan-board.ts";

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
