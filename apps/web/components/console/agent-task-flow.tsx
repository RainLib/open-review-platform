"use client";

import Link from "next/link";
import { useState } from "react";
import { ArrowUpRight, Clock3, GitBranch, Milestone, Search, Server, UserRound } from "lucide-react";
import { useUiLanguage, useWorkflowStatus } from "./ui-language-context";
import { assignmentLabel, flowLabel, nextStep, taskLane, taskTrace, taskURL } from "@/lib/agent-flow";
import type { AgentTask, AgentTaskDetail, AssignmentPage, TaskQueue } from "@/lib/control-api";
import { formatTime } from "@/lib/format";
import { cn } from "@/lib/utils";

const lanes = [
  ["queue", "待调度", "Queue", "bg-slate-400"],
  ["active", "执行中", "Running", "bg-sky-500"],
  ["human", "待人工", "Needs input", "bg-amber-500"],
  ["delivery", "交付跟进", "Delivery", "bg-violet-500"],
  ["closed", "已结束", "Closed", "bg-emerald-500"],
] as const;

function Assignment({task, expanded = false}: { task: AgentTask; expanded?: boolean }) {
  const language = useUiLanguage();
  const zh = language === "zh-CN";
  const f = task.flow;
  if (!f?.action) return null;
  const source = assignmentLabel(f.assignment_reason, zh);
  const handlerSource = assignmentLabel(f.handler_reason, zh);
  const same = f.assignee && f.handler === f.assignee;
  return <div className="space-y-1 text-xs leading-5 wrap-anywhere text-[var(--ls-text-secondary)]">
    {f.assignee && <p>
      {same ? (zh ? "负责人" : "Owner") : (zh ? "跟进" : "Following")} · <strong className="text-[var(--ls-text)]">{f.assignee}</strong>
      {expanded && source && <> · {source}</>}
    </p>}
    {!same && (f.handler ? <p>
      {zh ? "处理" : "Handler"} · <strong className="text-[var(--ls-text)]">{f.handler}</strong>
      {expanded && handlerSource && <> · {handlerSource}</>}
    </p> : <p className="font-semibold text-[var(--ls-warning-text)]">
      {zh ? "缺少合格处理人" : "No eligible handler"}
      {expanded && (zh ? "，请管理员核对成员权限和独立审批要求。" : ". Check active roles and independent approval requirements.")}
    </p>)}
    {f.escalated_at ? <p className="font-semibold text-[var(--ls-critical-text)]">
      {zh ? "已升级" : "Escalated"} · {f.escalated_to || (zh ? "缺少协调人" : "No coordinator")}
      {expanded && <> · {formatTime(f.escalated_at, language)}</>}
    </p> : f.escalate_at && <p>{zh ? "升级时间" : "Escalates"} · {formatTime(f.escalate_at, language)}</p>}
    {expanded && f.reminded_at && <p>{zh ? "生成催办" : "Reminder created"} · {formatTime(f.reminded_at, language)}</p>}
    {f.viewer_role && <span className="inline-flex rounded-md bg-[var(--ls-surface-muted)] px-2 font-semibold text-[var(--ls-accent)]">
      {f.viewer_role === "supervisor" ? (zh ? "由我协调" : "Coordinating") :
        f.viewer_role === "handler" ? (zh ? "由我处理" : "My action") : (zh ? "由我跟进" : "Following")}
    </span>}
  </div>;
}

export function TaskBoard({ tasks, org, cursor, waiting }: {
  tasks: AgentTask[]; org: string; cursor?: string; waiting: TaskQueue;
}) {
  const human = waiting !== "";
  const language = useUiLanguage();
  const zh = language === "zh-CN";
  const status = useWorkflowStatus();
  const [search, setSearch] = useState("");
  const query = search.trim().toLowerCase();
  const visible = tasks.filter(t => [t.id, t.repository, t.requested_by, t.flow?.node, t.flow?.assignee, t.flow?.handler, t.flow?.escalated_to,
    nextStep(t, zh)?.label, "#" + t.origin_number].some(s => s?.toLowerCase().includes(query)));
  const placeholder = zh ? "本页搜索仓库、编号、人员或节点" : "Find repo, number, person or node on this page";

  return <div className="@container p-4">
    <label className="mb-4 flex max-w-md items-center gap-2 rounded-lg border border-[var(--ls-line)] px-3 py-2 text-sm text-[var(--ls-text-secondary)] focus-within:border-[var(--ls-accent)]">
      <Search aria-hidden className="size-4 shrink-0" />
      <input type="search" aria-label={placeholder} placeholder={placeholder} value={search}
        onChange={e => setSearch(e.target.value)} className="min-w-0 flex-1 bg-transparent outline-none" />
    </label>
    {!visible.length ? <p role="status" className="py-6 text-center text-sm">{zh ? "本页没有匹配任务" : "No matches on this page"}</p> :
      <div className={cn("grid items-start gap-3", !human && "@md:grid-cols-2 @3xl:grid-cols-3 @5xl:grid-cols-5")}>
        {lanes.map(([key, name, en, color]) => {
          if (human && key !== "human") return null;
          const cards = visible.filter(t => taskLane(t) === key);
          return <section key={key} className={cn("min-w-0 rounded-xl p-2", key === "human" ? "bg-amber-500/8" : "bg-[var(--ls-surface-muted)]")}>
            <h3 className="mb-2 flex items-center gap-2 px-1 py-1.5 text-sm font-semibold">
              <span className={cn("size-2 rounded-full", color)} />{zh ? name : en}
              <span className="ml-auto text-xs tabular-nums text-[var(--ls-text-secondary)]">{cards.length}</span>
            </h3>
            <div className={cn("grid gap-2", human && "@md:grid-cols-2 @3xl:grid-cols-3 @5xl:grid-cols-4")}>
              {!cards.length && <p className="rounded-lg border border-dashed border-[var(--ls-line)] py-5 text-center text-xs text-[var(--ls-text-tertiary)]">{zh ? "暂无任务" : "Empty"}</p>}
              {cards.map(t => {
                const step = nextStep(t, zh);
                return <Link key={t.id} href={taskURL(org, waiting, cursor, t.id)} prefetch={false}
                  className="luminous-focus group min-w-0 space-y-2 rounded-lg border border-[var(--ls-line)] bg-[var(--ls-surface)] p-3 text-xs text-[var(--ls-text-secondary)] shadow-xs hover:border-[var(--ls-accent)]">
                  <div className="flex items-start justify-between gap-1 font-mono text-[11px]">
                    <span>{t.origin_kind === "campaign" ? "Campaign" : t.origin_kind === "issue" ? "Issue" : "PR/MR"} #{t.origin_number}</span>
                    <ArrowUpRight className="size-3.5 group-hover:text-[var(--ls-accent)]" />
                  </div>
                  <div className="text-sm font-semibold wrap-anywhere text-[var(--ls-text)]">{t.repository}</div>
                  <div className={cn("font-medium wrap-anywhere", step && "text-[var(--ls-warning-text)]")}>
                    {step?.label ?? flowLabel(t.flow?.delivery || t.state, zh, status)}
                  </div>
                  <Assignment task={t} />
                  {t.flow?.waiting && <p className="wrap-anywhere">{flowLabel(t.flow.waiting, zh, status)}</p>}
                  <div className="flex items-center gap-1.5 border-t border-[var(--ls-line)] pt-2">
                    {t.flow?.node ? <Server className="size-3 shrink-0" /> : <UserRound className="size-3 shrink-0" />}
                    <span className="truncate">{t.flow?.node || t.requested_by}</span>
                    <span className="ml-auto">{t.flow?.node ? "Orca · " : ""}{t.executor_profile}</span>
                  </div>
                  <div className="flex items-center gap-1.5 text-[11px]">
                    <Clock3 className="size-3 shrink-0" />
                    {t.flow?.due && (zh ? "截止 " : "Due ")}{formatTime(t.flow?.due ?? t.updated_at, language)}
                  </div>
                </Link>;
              })}
            </div>
          </section>;
        })}
      </div>}
  </div>;
}

export function TaskPath({ detail, org, onView }: {
  detail: AgentTaskDetail; org: string; onView: (view: string) => void;
}) {
  const language = useUiLanguage();
  const zh = language === "zh-CN";
  const status = useWorkflowStatus();
  const { task } = detail;
  const step = nextStep(task, zh);
  const trace = taskTrace(detail, zh);
  const orca = detail.attempts[0]?.orca;
  const stages = zh ? ["接收", "计划", "调度执行", "交付", "复审验收", "合并"] :
    ["Intake", "Plan", "Execution", "Delivery", "Review", "Merge"];
  const canAct = step?.key === "approve" ? detail.plan_permissions?.can_approve_plan :
    step?.key === "plan" ? detail.plan_permissions?.can_create_plan :
    step?.key === "investigate" ? detail.manage_sessions || detail.can_request_handoff || detail.plan_permissions?.can_create_plan :
    step?.key === "accept" ? detail.acceptance?.can_decide : detail.manage_sessions;
  function open(panel: string) {
    onView(panel);
    requestAnimationFrame(() => {
      const tab = document.getElementById("task-tab-" + panel);
      tab?.focus({ preventScroll: true });
      tab?.scrollIntoView({ block: "center" });
    });
  }

  return <section className="@container space-y-3 border-b border-[var(--ls-line)] px-5 py-4 text-xs text-[var(--ls-text-secondary)]">
    <div className="flex flex-wrap items-center gap-3">
      <h3 className="flex items-center gap-2 text-sm font-semibold text-[var(--ls-text)]"><GitBranch className="size-4" />{zh ? "执行链路" : "Execution path"}</h3>
      {task.parent_task_id && <Link className="text-[var(--ls-accent)]" href={taskURL(org,"",undefined,task.parent_task_id)}>← {zh ? "上游任务" : "Parent"}</Link>}
      {detail.acceptance?.remediation_task_id && <Link className="text-[var(--ls-accent)]" href={taskURL(org,"",undefined,detail.acceptance.remediation_task_id)}>{zh ? "修复任务" : "Repair"} →</Link>}
      <span className="ml-auto">{zh ? "数字为记录数" : "Numbers show receipt counts"}</span>
    </div>
    <ol className="grid grid-cols-3 gap-1.5 @lg:grid-cols-6">
      {stages.map((name, i) => {
        const records = trace.filter(e => e.step === i);
        return <li key={name}>
          <button type="button" onClick={() => open(["source","plan","execution","execution","overview","execution"][i])}
            className={cn("luminous-focus w-full rounded-b-lg border-t-2 py-2 text-center hover:underline",
              records.length ? "border-[var(--ls-accent)] bg-[var(--ls-surface-muted)] text-[var(--ls-text)]" : "border-[var(--ls-line)]")}>
            {name} · {records.length}
          </button>
        </li>;
      })}
    </ol>
    {orca && <div className="flex flex-wrap gap-x-4 gap-y-1 rounded-lg bg-[var(--ls-surface-muted)] p-3 font-mono wrap-anywhere">
      <strong>Orca{orca.node && " · " + orca.node}</strong><span>Run {orca.run_id}</span><span>Task {orca.task_id}</span><span>Dispatch {orca.dispatch_id}</span>
    </div>}
    {task.flow?.waiting && <p className="wrap-anywhere">{zh ? "调度等待" : "Scheduler hold"} · {flowLabel(task.flow.waiting, zh, status)}</p>}
    {step && <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/30 bg-amber-500/8 p-3">
      <div className="space-y-1">
        <strong className="text-sm text-[var(--ls-text)]">{zh ? "待人工处理" : "Needs input"} · {step.label}</strong>
        <Assignment task={task} expanded />
        {task.flow?.due && <p>{zh ? "答复截止" : "Reply by"} {formatTime(task.flow.due, language)}</p>}
        {detail.handoff_request && ["handoff","reconcile"].includes(step.key) && <p>{zh ? "申请人" : "Requested by"} · {detail.handoff_request.requester}</p>}
        {step.key === "reconcile" && <p>{zh ? "核对完成前请勿在个人工作区写入。" : "Wait for confirmation before editing in a personal workspace."}</p>}
        {step.key === "expired" && <p>{zh ? "请核对原 Dispatch 的进度和写入记录，避免重复派发。" : "Inspect the original dispatch and writes before retrying."}</p>}
        {!canAct && task.flow?.handler && <p>{task.flow.viewer_role === "assignee" ?
          (zh ? "请与处理人确认下一步，分配任务不会改变你的操作权限。" : "Coordinate with the handler. Assignment preserves existing permissions.") :
          (zh ? "请联系项目负责人或管理员核对权限和处理条件。" : "Ask an owner or admin to check permissions and prerequisites.")}</p>}
      </div>
      <button className="luminous-focus rounded-lg border border-[var(--ls-line-strong)] bg-[var(--ls-surface)] px-3 py-2 font-semibold" onClick={() => open(step.panel)} type="button">
        {zh ? "查看处理步骤" : "View next steps"} →
      </button>
    </div>}
    {detail.assignments && <AssignmentHistory key={task.id + (detail.assignments.before ?? "")} first={detail.assignments} org={org} task={task} />}
    <details>
      <summary className="luminous-focus cursor-pointer font-medium">{zh ? "按时间查看记录" : "View chronological receipts"} · {trace.length}</summary>
      <ol className="mt-3 max-h-80 space-y-3 overflow-y-auto border-l border-[var(--ls-line)] pl-3">
        {trace.map((event, index) => <li key={index}>
          <div className="flex flex-wrap items-center gap-2">
            <Milestone className="size-3 text-[var(--ls-accent)]" />
            <strong>{event.title}</strong><time dateTime={event.at} title={event.at}>{formatTime(event.at, language)}</time>
          </div>
          <code className="mt-1 block break-all">{event.ref}</code>
        </li>)}
      </ol>
    </details>
  </section>;
}

export function AssignmentHistory({ first, task, org, expanded }: { expanded?: boolean; first: AssignmentPage; task: AgentTask; org: string }) {
  const language = useUiLanguage();
  const zh = language === "zh-CN";
  const [older, setOlder] = useState<AssignmentPage[]>([]);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const cursor = (older.at(-1) ?? first).before;
  const events = [first, ...older].flatMap(page => page.events);
  if (!events.length) return null;

  async function loadMore() {
    if (!cursor || busy) return;
    setBusy(true);
    setFailed(false);
    try {
      const response = await fetch(`/api/tenants/${encodeURIComponent(org)}/agent-tasks/${encodeURIComponent(task.id)}/assignments?before=${encodeURIComponent(cursor)}`, {cache: "no-store"});
      if (!response.ok) throw new Error();
      const page: AssignmentPage = await response.json();
      if (!Array.isArray(page.events)) throw new Error();
      setOlder(previous => [...previous, page]);
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }
  const labels = zh ? {
    assigned: "派单", reassigned: "改派", reminder: "催办", escalated: "升级", closed: "待办结束",
    unmapped: "未绑定私信账号", pending: "待发送", sending: "发送中", delivered: "已送达", failed: "发送失败", cancelled: "已撤销",
  } : {
    assigned: "Assigned", reassigned: "Reassigned", reminder: "Reminder", escalated: "Escalated", closed: "Closed",
    unmapped: "Missing DM identity", pending: "Pending", sending: "Sending", delivered: "Delivered", failed: "Failed", cancelled: "Cancelled",
  };

  const actions = zh ? {
    ack: "确认收到", note: "补充说明", answer: "答复", request_takeover: "申请接管", approve_plan: "批准计划",
    approve_takeover: "同意接管", decline_takeover: "拒绝接管", unknown: "未知命令",
  } : {
    ack: "Acknowledgement", note: "Note", answer: "Answer", request_takeover: "Request takeover", approve_plan: "Approve plan",
    approve_takeover: "Approve takeover", decline_takeover: "Decline takeover", unknown: "Unknown command",
  };
  const results = zh ? {
    applied: "已受理", stale: "待办已变化或过期", forbidden: "操作未获授权", invalid: "命令格式错误", blocked: "未满足处理条件",
  } : {
    applied: "Applied", stale: "Changed or expired", forbidden: "Not authorized", invalid: "Invalid command", blocked: "Preconditions failed",
  };
  return <details open={expanded} className="rounded-xl border border-[var(--ls-line)] p-3">
    <summary className="luminous-focus cursor-pointer font-semibold text-[var(--ls-text)]">
      {zh ? "派单历史与消息回执" : "Assignment history and delivery receipts"} · {events.length}{cursor ? "+" : ""}
    </summary>
    <ol className={cn("mt-2 divide-y divide-[var(--ls-line)] overflow-y-auto",!expanded && "max-h-96")}>
      {events.map(event => {
        const a = event.assignment;
        return <li key={event.seq} className="space-y-1 py-3 leading-5 wrap-anywhere">
          <div className="flex flex-wrap items-center gap-x-3">
            <strong className={event.kind === "escalated" ? "text-[var(--ls-critical-text)]" : "text-[var(--ls-text)]"}>
              {labels[event.kind]} · {nextStep({...task, flow: a}, zh)?.label}
            </strong>
            <time dateTime={event.at} title={event.at}>{formatTime(event.at, language)}</time>
          </div>
          <p>{zh ? "跟进" : "Following"} · {a.assignee ?? "—"} {assignmentLabel(a.assignment_reason, zh)}
            {" / "}{zh ? "处理" : "Handler"} · {a.handler ?? "—"} {assignmentLabel(a.handler_reason, zh)}
            {event.supervisor && <> / {zh ? "协调" : "Coordinator"} · {event.supervisor}</>}</p>
          {event.kind !== "closed" && <p>{zh ? "期限" : "Due"} · {formatTime(event.due_at, language)}</p>}
          {event.notes?.map((note,i) => <p key={i} className="my-2 whitespace-pre-wrap rounded-lg bg-[var(--ls-surface-muted)] p-3">{note.actor} · {formatTime(note.at,language)} · {note.body}</p>)}
          {event.deliveries.map((receipt, i) => <div key={i}>
            <p className={receipt.state === "failed" ? "text-[var(--ls-critical-text)]" : receipt.state === "unmapped" ? "text-[var(--ls-warning-text)]" : undefined}>
            {receipt.subject ? <>{zh ? "私信" : "DM"} · {receipt.subject} · {receipt.provider.replace(/_dm$/, "")}</> : receipt.provider} · {labels[receipt.state]} · {zh ? "尝试" : "Attempts"} {receipt.attempt}
            {receipt.code && <> · HTTP {receipt.code}</>} · {formatTime(receipt.updated_at, language)}
            </p>
            {receipt.replies?.map((reply, j) => <div key={j} className="my-2 rounded-lg bg-[var(--ls-surface-muted)] px-3 py-2">
              <div className="flex flex-wrap items-center gap-x-2">
                <strong className="text-[var(--ls-text)]">{receipt.subject} · {actions[reply.command]}</strong>
                <span className={reply.result === "applied" ? "text-[var(--ls-success-text)]" : "text-[var(--ls-warning-text)]"}>{results[reply.result]}</span>
                <time dateTime={reply.at} title={reply.at}>{formatTime(reply.at, language)}</time>
              </div>
              {reply.note && <p className="my-1 whitespace-pre-wrap text-[var(--ls-text)]">{reply.note}</p>}
              <p className={reply.feedback === "failed" ? "text-[var(--ls-critical-text)]" : undefined}>
                {zh ? "结果通知" : "Result DM"} · {labels[reply.feedback]}
              </p>
            </div>)}
          </div>)}
          {!event.deliveries.length && event.kind !== "closed" && <p>{zh ? "未生成外部投递" : "No external delivery queued"}</p>}
        </li>;
      })}
    </ol>
    {failed && <p role="alert">{zh ? "读取失败，请重试。" : "Could not load history. Try again."}</p>}
    {cursor && <button type="button" disabled={busy} onClick={loadMore} className="luminous-focus py-2 font-semibold text-[var(--ls-accent)]">
      {zh ? "查看更早的派单" : "Load earlier assignments"}
    </button>}
  </details>;
}
