export type BoardStage = "pending" | "attention" | "executing" | "acceptance" | "accepted";

export type BoardItem = {
  issue_state: string;
  agent_task_state?: string;
  agent_task_id?: string;
  acceptance_state?: string;
  error_code?: string;
  dependencies_ready: boolean;
  decision_handling?: string;
  node: { depends_on: string[]; handling?: "human" | "automation" | "triage" };
};

// Only the control plane's current acceptance state can place work in Accepted.
export function workPlanStage(item: BoardItem): BoardStage {
  const acceptance = item.acceptance_state ?? "";
  const task = item.agent_task_state ?? "";
  if (item.error_code || item.issue_state === "failed" ||
      ["stale_acceptance", "checks_failed", "changes_requested", "needs_attention", "superseded"].includes(acceptance) ||
      ["needs_attention", "failed", "cancelled", "rejected"].includes(task)) return "attention";
  if (acceptance === "accepted") return "accepted";
  if (item.node.depends_on.length > 0 && !item.dependencies_ready) return "attention";
  if (["awaiting_acceptance", "reviewing", "awaiting_checks", "checks_pending"].includes(acceptance) || task === "completed") return "acceptance";
  if (["executing", "running", "execution_queued"].includes(task)) return "executing";
  return "pending";
}

export function workPlanNextAction(item: BoardItem, planState: string, zh: boolean): string {
  const stage = workPlanStage(item);
  if (item.acceptance_state === "stale_acceptance") return zh ? "刷新验收凭据并重新核对提交" : "Refresh acceptance evidence and check the current commit";
  if (item.error_code || item.issue_state === "failed") return zh ? "查看发单错误，核对后重试" : "Inspect the publication error and retry after checking";
  if (["checks_failed", "changes_requested", "needs_attention", "superseded"].includes(item.acceptance_state ?? "")) return zh ? "打开 Agent 任务，处理验收或检查问题" : "Open Agent work to resolve acceptance or check issues";
  if (["needs_attention", "failed", "cancelled", "rejected"].includes(item.agent_task_state ?? "")) return zh ? "打开 Agent 任务，检查状态并处理" : "Open Agent work to inspect and resolve the task state";
  if (item.node.depends_on.length > 0 && !item.dependencies_ready) return zh ? "等待上游任务验收" : "Wait for prerequisite acceptance";
  if (stage === "accepted") return zh ? "查看已验收的交付" : "View the accepted delivery";
  if (item.acceptance_state === "awaiting_acceptance") return zh ? "在 Agent 任务中逐项验收" : "Review acceptance criteria in Agent work";
  if (stage === "acceptance") return zh ? "查看审核、检查和验收进度" : "Inspect review, checks and acceptance progress";
  if (stage === "executing") return zh ? "在 Agent 任务中查看执行进度" : "Follow execution in Agent work";
  if (planState === "draft") return zh ? "审阅计划并等待批准发单" : "Review the plan and await approval to publish";
  if (item.issue_state === "queued" || item.issue_state === "unpublished") return zh ? "等待发单" : "Wait for Issue publication";
  if (item.node.handling === "triage" && (!item.decision_handling || item.decision_handling === "returned")) return zh ? "决定处理方式或退回澄清" : "Decide handling or return for clarification";
  if (item.decision_handling === "human") return zh ? "由负责人处理；人工交付证据尚无法在此验收" : "Assigned to a person; human delivery evidence cannot yet be accepted here";
  if (item.node.handling === "human") return zh ? "由负责人处理；人工交付证据尚无法在此验收" : "Assigned to a person; human delivery evidence cannot yet be accepted here";
  if (item.agent_task_id) return zh ? "打开 Agent 任务，准备或审批执行计划" : "Open Agent work to prepare or approve an execution plan";
  return zh ? "查看详情，确认任务接收状态" : "View details and confirm task intake status";
}
