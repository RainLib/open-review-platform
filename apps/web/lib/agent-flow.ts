import type { AgentTask, AgentTaskDetail, TaskQueue } from "./control-api";

type TaskAction = NonNullable<NonNullable<AgentTask["flow"]>["action"]>;
type Panel = "overview" | "plan" | "execution" | "source";

const actions: Record<TaskAction, [Panel, string, string]> = {
  plan: ["plan", "拟定计划", "Prepare plan"],
  approve: ["plan", "审批计划", "Approve plan"],
  clarify: ["execution", "澄清需求", "Clarify requirements"],
  answer: ["execution", "答复 Orca", "Answer Orca"],
  expired: ["execution", "答复超时，核对执行状态", "Expired · inspect execution"],
  investigate: ["execution", "排查阻塞", "Investigate task"],
  handoff: ["execution", "审批接管", "Review takeover"],
  reconcile: ["execution", "核对交接", "Confirm handoff"],
  accept: ["overview", "验收交付", "Accept delivery"],
  review: ["overview", "核对检查结果", "Inspect checks"],
  merge_check: ["execution", "核对平台合并条件", "Check provider rules"],
  merge: ["execution", "核准发布操作", "Authorize provider action"],
};

export function nextStep(task: AgentTask, zh: boolean) {
  const key = task.flow?.action;
  if (!key || !actions[key]) return;
  const [panel, cn, en] = actions[key];
  return {
    key, label: zh ? cn : en,
    panel: key === "investigate" && task.source_state === "failed" ? "source" : panel,
  };
}

export function taskLane(task: AgentTask) {
  if (task.flow?.action) return "human";
  if (task.flow?.delivery === "merged" || ["cancelled","superseded","rejected"].includes(task.state)) return "closed";
  if (task.state === "completed") {
    return task.flow?.delivery && task.flow.delivery !== "changes_requested" ? "delivery" : "closed";
  }
  if (["failed","needs_attention","awaiting_approval"].includes(task.state)) return "human";
  return task.state === "executing" ? "active" : "queue";
}

export function assignmentLabel(reason: string | undefined, zh: boolean) {
  const sources: Record<string, [string, string]> = {
    handoff: ["接管申请人", "Takeover requester"],
    issue: ["Issue 指派人", "Issue assignee"],
    requester: ["任务发起人", "Task requester"],
    origin: ["原任务发起人", "Original requester"],
    intake: ["准入事件操作人", "Intake actor"],
    author: ["计划拟定人", "Plan author"],
    approver: ["计划批准人", "Plan approver"],
    policy: ["仓库策略维护人", "Repository policy editor"],
    admin: ["工作区管理员", "Workspace administrator"],
  };
  return sources[reason ?? ""]?.[zh ? 0 : 1];
}

export function taskURL(org: string, waiting: TaskQueue, cursor?: string, task?: string) {
  const params = new URLSearchParams();
  if (waiting) params.set("waiting", waiting);
  if (cursor) params.set("cursor", cursor);
  if (task) params.set("task", task);
  return `/${encodeURIComponent(org)}/agent-work${params.size ? "?" + params : ""}`;
}

const receiptLabels: Record<string, [string, string]> = {
  dispatch: ["Orca 分发回执", "Orca dispatch recorded"],
  question: ["Orca 请求答复", "Orca question received"],
  answer: ["已记录答复", "Answer recorded"],
  sent: ["答复已送达", "Answer delivered"],
  resumed: ["确认原任务继续执行", "Execution resumed"],
  requested: ["员工申请接管", "Takeover requested"],
  declined: ["接管申请被拒绝", "Takeover declined"],
  approved: ["接管申请获批", "Takeover approved"],
  confirmed: ["交接核对完成", "Handoff confirmed"],
  handback: ["开发者申请交回云端", "Cloud return requested"],
  handoff_cloud: ["管理员确认回交云端", "Cloud return confirmed"],
};

export function flowLabel(value: string, zh: boolean, status: (value: string) => string) {
  const labels: Record<string, [string,string]> = {
    merged: ["已合并", "Merged"],
    accepted: ["已验收", "Accepted"],
    changes_requested: ["已要求修改", "Changes requested"],
    route_unavailable: ["等待仓库路由", "Waiting for repository route"],
    run_model_or_capacity_unavailable: ["等待 Run、模型或可用容量", "Waiting for Run, model or capacity"],
    account_budget: ["等待账户配额", "Waiting for account budget"],
  };
  return labels[value]?.[zh ? 0 : 1] ?? status(value);
}

// A receipt is evidence of an observation. No stage implies that a later
// review passed or that a provider write succeeded.
export function taskTrace(detail: AgentTaskDetail, zh: boolean) {
  const events: { at: string; title: string; ref: string; step: number }[] = [];
  const add = (step: number, at: string | undefined, title: string, ...refs: (string | undefined)[]) => {
    if (at) events.push({ step, at, title, ref: refs.filter(Boolean).join(" · ") });
  };
  const { task, acceptance, merge } = detail;
  add(0, task.created_at, zh ? "接收任务" : "Received", task.requested_by, task.id);
  add(0, task.source_captured_at, zh ? "冻结来源" : "Source captured", task.source_base_ref, task.source_base_sha);
  for (const c of detail.classifications ?? []) {
    add(0, c.created_at, zh ? "准入评估" : "Admission assessed", c.decision, c.risk_level, c.classifier_version);
  }
  for (const r of detail.receipts ?? []) {
    add(2, r.at, receiptLabels[r.kind]?.[zh ? 0 : 1] ?? r.kind, r.actor, r.id);
  }
  for (const plan of detail.plans ?? []) {
    add(1, plan.created_at, zh ? "生成计划" : "Plan created", "v" + plan.revision, plan.created_by, plan.plan_sha256);
    add(1, plan.approved_at, zh ? "批准计划" : "Plan approved", "v" + plan.revision, plan.approved_by);
  }
  for (const session of detail.sessions ?? []) {
    for (const turn of session.turns ?? []) {
      add(2, turn.created_at, zh ? "会话轮次" : "Session turn", session.node, session.controller, turn.purpose, turn.state, turn.id);
    }
  }
  for (const a of detail.attempts ?? []) {
    const n = "#" + a.attempt;
    add(2, a.created_at, zh ? "执行入队" : "Enqueued", n, "v" + a.plan_revision, a.id);
    add(2, a.started_at, zh ? "开始执行" : "Started", n, a.orca?.node, a.worker_id);
    add(a.state === "succeeded" ? 3 : 2, a.finished_at, zh ? "执行结束" : "Finished", n, a.state, a.error_code, a.head_sha,
      a.pull_request_number ? "PR/MR #" + a.pull_request_number : undefined, a.verification_output_sha256);
  }
  for (const c of detail.publication_checkpoints ?? []) {
    add(3, c.recorded_at, zh ? "发布检查点" : "Publication checkpoint", "#" + c.attempt_number, c.branch_name, c.head_sha);
  }
  for (const r of detail.linked_reviews ?? []) {
    add(4, r.created_at, zh ? "发起复审" : "Review opened", r.run_id, r.head_sha, r.state, r.merge_gate?.conclusion);
  }
  add(2, detail.execution_block?.recorded_at, zh ? "执行暂停" : "Execution held", detail.execution_block?.code);
  add(2, detail.handoff?.created_at, zh ? "自动执行已撤权" : "Automation revoked", detail.handoff?.actor);
  add(4, acceptance?.updated_at, zh ? "验收更新" : "Acceptance updated", acceptance?.state, acceptance?.decided_by, acceptance?.head_sha);
  add(5, merge?.updated_at, zh ? "合并更新" : "Merge updated", merge?.state, merge?.provider_sha ?? merge?.head_sha);
  return events.sort((a,b) => Date.parse(a.at) - Date.parse(b.at));
}
