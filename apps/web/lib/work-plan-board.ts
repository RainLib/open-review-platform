export type BoardStage = "pending" | "attention" | "executing" | "acceptance" | "accepted";

export type BoardItem = {
  issue_state: string;
  agent_task_state?: string;
  agent_task_id?: string;
  acceptance_state?: string;
  error_code?: string;
  dependencies_ready: boolean;
  decision_handling?: string;
  decision_assignee_id?: string;
  confirmed_assignee_id?: string;
  node: { depends_on: string[]; handling?: "human" | "automation" | "triage"; assignee_id?: string };
};

// Only the control plane's current acceptance state can place work in Accepted.
export function workPlanStage(item: BoardItem): BoardStage {
  const acceptance = item.acceptance_state ?? "";
  const task = item.agent_task_state ?? "";
  if (item.error_code || item.issue_state === "failed" || item.decision_handling === "returned" ||
      ["stale_acceptance", "checks_failed", "changes_requested", "needs_attention", "superseded"].includes(acceptance) ||
      ["needs_attention", "failed", "cancelled", "rejected"].includes(task)) return "attention";
  if (acceptance === "accepted") return "accepted";
  if (item.node.depends_on.length > 0 && !item.dependencies_ready) return "attention";
  if (["awaiting_acceptance", "reviewing", "awaiting_checks", "checks_pending"].includes(acceptance) || task === "completed") return "acceptance";
  if (["executing", "running", "execution_queued"].includes(task)) return "executing";
  return "pending";
}

export function workPlanHandlingLabel(item: BoardItem, zh: boolean): string {
  switch (item.decision_handling || item.node.handling) {
    case "returned": return zh ? "已退回" : "Returned";
    case "triage": return zh ? "待分流" : "Awaiting triage";
    case "human": return zh ? "人工处理" : "Human handling";
    default: return zh ? "受控自动化" : "Governed automation";
  }
}

export function workPlanAssigneeLabel(item: BoardItem, zh: boolean) {
  const selected = item.decision_assignee_id;
  if (selected && selected !== item.confirmed_assignee_id) {
    return { text: selected + (zh ? " · 待确认" : " · pending"), title: zh ? "等待平台确认指派" : "Awaiting provider confirmation" };
  }
  if (item.confirmed_assignee_id) {
    return { text: item.confirmed_assignee_id, title: zh ? "平台已确认负责人" : "Provider-confirmed assignee" };
  }
  return item.node.assignee_id ? { text: item.node.assignee_id, title: zh ? "计划负责人" : "Planned assignee" } : undefined;
}

export function workPlanNextAction(item: BoardItem, planState: string, zh: boolean): string {
  const stage = workPlanStage(item);
  if (item.acceptance_state === "stale_acceptance") return zh ? "刷新验收凭据并重新核对提交" : "Refresh acceptance evidence and check the current commit";
  if (item.error_code === "provider_assignee_unconfirmed") return zh ? "核对原 Issue 的负责人并重试确认" : "Check the Issue assignee and retry confirmation";
  if (item.decision_handling === "returned") return zh ? "按退回原因补充信息，再次分流" : "Clarify the returned Issue and choose its handler";
  if (item.error_code || item.issue_state === "failed") return zh ? "查看发单错误，核对后重试" : "Inspect the publication error and retry after checking";
  if (["checks_failed", "changes_requested", "needs_attention", "superseded"].includes(item.acceptance_state ?? "")) return zh ? "打开 Agent 任务，处理验收或检查问题" : "Open Agent work to resolve acceptance or check issues";
  if (["needs_attention", "failed", "cancelled", "rejected"].includes(item.agent_task_state ?? "")) return zh ? "打开 Agent 任务，检查状态并处理" : "Open Agent work to inspect and resolve the task state";
  if (item.issue_state === "published" && item.node.handling === "triage" && !item.decision_handling) return zh ? "选择员工、机器人或退回澄清" : "Choose a person, automation, or return for clarification";
  if (item.issue_state === "published" && (item.decision_handling || item.node.handling) === "human") return zh ? "前往原生 Issue 查看人工交付" : "Open the Issue to review human delivery evidence";
  if (item.node.depends_on.length > 0 && !item.dependencies_ready) return zh ? "等待上游任务验收" : "Wait for prerequisite acceptance";
  if (stage === "accepted") return zh ? "查看已验收的交付" : "View the accepted delivery";
  if (item.acceptance_state === "awaiting_acceptance") return zh ? "在 Agent 任务中逐项验收" : "Review acceptance criteria in Agent work";
  if (stage === "acceptance") return zh ? "查看审核、检查和验收进度" : "Inspect review, checks and acceptance progress";
  if (stage === "executing") return zh ? "在 Agent 任务中查看执行进度" : "Follow execution in Agent work";
  if (planState === "draft") return zh ? "审阅计划并等待批准发单" : "Review the plan and await approval to publish";
  if (item.issue_state === "queued" || item.issue_state === "unpublished") return zh ? "等待发单" : "Wait for Issue publication";
  if (item.agent_task_id) return zh ? "打开 Agent 任务，准备或审批执行计划" : "Open Agent work to prepare or approve an execution plan";
  return zh ? "查看详情，确认任务接收状态" : "View details and confirm task intake status";
}
