"use client";
import { CheckpointFiles } from "./manifest";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import {
  ClipboardCheck as ClipboardTitle,
  ArrowLeft,
  Workflow,
  History,
  Inbox,
  Send,
  CheckCheck,
  ShieldCheck,
  Clock,
  MessagesSquare,
  ExternalLink,
} from "lucide-react";
import { taskTrace, taskURL } from "@/lib/agent-flow";
import { formatTime } from "@/lib/format";
import type { AgentTaskDetail } from "@/lib/control-api";
import { AssignmentHistory } from "../agent-task-flow";
import { PlanControls, TaskSessions, AcceptanceControls, AutomationControls } from "../agent-work-manager";
import { useUiLanguage } from "../ui-language-context";
import {
  Empty,
  Notice,
  Progress,
  Question,
  State,
  TaskRef,
  taskName,
  useCopy,
  useAdmin,
  Person,
  useRefresh,
  Tag,
} from "./shared";

export function WebNote({ org, detail: d }: { org: string; detail: AgentTaskDetail }) {
  const tr = useCopy(),
    router = useRouter(),
    [text, setText] = useState(""),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState(""),
    [request, setRequest] = useState("");
  const event = d.assignments?.events[0],
    task = d.task;
  if (
    !event ||
    event.kind === "closed" ||
    !task.flow?.action ||
    !["assignee", "handler"].includes(task.flow.viewer_role || "")
  )
    return null;
  return (
    <form
      className="oq-form"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy) return;
        setBusy(true);
        setMessage("");
        const key = request || crypto.randomUUID();
        setRequest(key);
        try {
          const response = await fetch(
            `/api/tenants/${encodeURIComponent(org)}/agent-tasks/${encodeURIComponent(task.id)}/notes`,
            {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({
                text: text.trim(),
                request_id: key,
                event: event.seq,
                revision: task.revision,
              }),
            },
          );
          if (!response.ok) throw Error();
          setText("");
          setRequest("");
          setMessage(tr("说明已记录，待办仍保留。", "Note saved. The item is still open."));
          router.refresh();
        } catch {
          setMessage(
            tr("提交失败，请刷新并核对当前派单。", "Could not save. Refresh and check the assignment."),
          );
        } finally {
          setBusy(false);
        }
      }}
    >
      <label>
        {tr("补充业务背景", "Add context")}
        <textarea
          rows={3}
          disabled={busy}
          required
          maxLength={2000}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            setRequest("");
          }}
        />
      </label>
      <small>
        {tr(
          "仅本人和管理员可见。补充说明不会改变执行内容。",
          "Only you and administrators can see this note. It does not change execution.",
        )}
      </small>
      {message && <Notice>{message}</Notice>}
      <button
        className="oq-btn primary"
        disabled={busy || !text.trim() || new TextEncoder().encode(text.trim()).length > 2000}
      >
        <Send />
        {tr("提交说明", "Submit note")}
      </button>
    </form>
  );
}

function Answer({ org, detail: d, done }: { org: string; detail: AgentTaskDetail; done: string }) {
  const tr = useCopy(),
    router = useRouter(),
    [text, setText] = useState(""),
    [busy, setBusy] = useState(false),
    [failed, setFailed] = useState(false);
  const t = d.task,
    q = d.attempts[0]?.orca_question;
  if (!q || q.state !== "open" || t.flow?.action !== "answer") return null;
  if (!d.manage_sessions || t.flow.viewer_role !== "handler")
    return <Notice>{tr("请由当前指定处理人答复。", "The assigned handler must reply.")}</Notice>;
  return (
    <form
      className="oq-form"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy) return;
        setBusy(true);
        setFailed(false);
        try {
          const res = await fetch(
            `/api/tenants/${encodeURIComponent(org)}/agent-tasks/${encodeURIComponent(t.id)}/sessions`,
            {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({
                action: "answer",
                request_id: crypto.randomUUID(),
                plan_id: d.plans[0]?.id,
                revision: t.revision,
                question_id: q.id,
                text: text.trim(),
              }),
            },
          );
          if (!res.ok) throw Error();
          router.replace(done);
          router.refresh();
        } catch {
          setBusy(false);
          setFailed(true);
        }
      }}
    >
      <label>
        {tr("你的答复", "Your answer")}
        <textarea
          value={text}
          required
          rows={4}
          disabled={busy}
          onChange={(e) => setText(e.target.value)}
          maxLength={2000}
        />
      </label>
      <small>
        {tr(
          "答复将发回原 Dispatch，不会授予工具权限。",
          "Replies go to the original dispatch. No tool permissions are granted.",
        )}
      </small>
      {failed && (
        <Notice>
          {tr(
            "未能确认答复。请刷新核对问题版本和截止时间。",
            "Answer not confirmed. Refresh and check the version and deadline.",
          )}
        </Notice>
      )}
      <button
        className="oq-btn primary"
        disabled={busy || !text.trim() || new TextEncoder().encode(text.trim()).length > 2000}
      >
        <Send />
        {tr("提交答复", "Submit answer")}
      </button>
    </form>
  );
}

export function TaskDetail({
  org,
  detail: d,
  tab,
  back,
  href,
}: {
  org: string;
  detail: AgentTaskDetail;
  tab: string;
  back: string;
  href: (v: string) => string;
}) {
  const tr = useCopy(),
    lang = useUiLanguage(),
    router = useRouter(),
    [message, setMessage] = useState("");
  const canOperate = useAdmin();
  const t = d.task,
    a = t.flow?.action,
    attempt = d.attempts[0],
    plan = d.plans[0],
    q = attempt?.orca_question,
    events = taskTrace(d, lang === "zh-CN").reverse(),
    root = taskURL(org, "");
  const history = tab === "history",
    result = tab === "result",
    approval = a === "approve" || a === "plan",
    handoff = a === "handoff" || a === "reconcile",
    release = !!d.acceptance && !approval && !handoff && a !== "answer";
  const title = history
    ? tr("派单与回执", "Assignments & receipts")
    : result
      ? tr("处理结果", "Result")
      : approval
        ? tr("计划审批", "Plan approval")
        : handoff
          ? tr("接管与交接", "Handoff")
          : release
            ? tr("交付验收", "Acceptance")
            : taskName(t);
  const controls = {
    detail: d,
    org,
    disabled: false,
    onChanged: (v: string) => {
      setMessage(v);
      router.refresh();
    },
  };
  const replies = d.assignments?.events.flatMap((e) => e.deliveries).filter((r) => r.subject) ?? [];
  const notes =
    d.assignments?.events.flatMap((e) => [
      ...(e.notes ?? []),
      ...e.deliveries.flatMap(
        (r) =>
          r.replies?.flatMap((x) => (x.note ? [{ actor: r.subject, at: x.at, body: x.note }] : [])) ?? [],
      ),
    ]) ?? [];
  const state = q?.state;
  useRefresh(true);
  const timeline = (
    <section className="oq-panel">
      <h3>
        <Clock />
        {tr("执行记录", "Timeline")}
      </h3>
      <ol className="oq-log">
        {events.map((event, i) => (
          <li key={i}>
            <div className="oq-between">
              <strong>{event.title}</strong>
              <small>{formatTime(event.at, lang)}</small>
            </div>
            {event.ref && <details><summary>{tr("查看记录标识","Record reference")}</summary><code>{event.ref}</code></details>}
          </li>
        ))}
      </ol>
    </section>
  );
  return (
    <>
      <div className={"oq-head " + (a === "answer" && !history ? "oq-answer-head" : "")}>
        <div>
          <h1>
            <Link href={back} aria-label={tr("返回队列", "Back")}>
              <ArrowLeft />
            </Link>
            {title}
          </h1>
          <p>
            <TaskRef task={t} />　{title !== taskName(t) && taskName(t)}
          </p>
        </div>
        <Link className="oq-btn" href={taskURL(org, "", undefined, t.id) + "&view=advanced"}>
          <ExternalLink />
          {tr("完整控制与证据", "Advanced controls")}
        </Link>
      </div>
      <nav className="oq-tabs">
        <Link aria-current={!history ? "page" : undefined} href={href("trace")}>
          <Workflow />
          {tr("执行链路", "Execution")}
        </Link>
        <Link aria-current={history ? "page" : undefined} href={href("history")}>
          <History />
          {tr("派单与回执", "History")}
        </Link>
        <Link href={taskURL(org, "mine")}>
          <Inbox />
          {tr("个人待办", "Inbox")}
        </Link>
      </nav>
      {message && <Notice>{message}</Notice>}
      {history ? (
        <div className="oq-grid oq-detail">
          <section className="oq-panel">
            <h3>
              <History />
              {tr("派单历史", "Assignment history")}
            </h3>
            {d.assignments?.events.length ? (
              <AssignmentHistory first={d.assignments} org={org} task={t} expanded />
            ) : (
              <Empty>{tr("暂无派单记录", "No assignments")}</Empty>
            )}
            {timeline}
          </section>
          <section className="oq-panel oq-sheet">
            <div className="oq-between">
              <h3>
                <MessagesSquare />
                {tr("私信回执", "DM receipts")}
              </h3>
              <Link href={root + "?view=callback"}>{tr("回复设置", "Reply setup")} →</Link>
            </div>
            {!replies.length && <Empty>{tr("没有个人投递记录", "No direct deliveries")}</Empty>}
            {replies.map((r, i) => (
              <div key={i}>
                <div className="oq-between">
                  <b>{r.subject}</b>
                  <Tag tone={r.state === "delivered" ? "green" : "gold"}>{r.state}</Tag>
                </div>
                <dl className="oq-dl">
                  <dt>{tr("渠道", "Channel")}</dt>
                  <dd>{r.provider}</dd>
                  <dt>{tr("投递尝试", "Attempts")}</dt>
                  <dd>{r.attempt}</dd>
                  <dt>{tr("最近更新", "Updated")}</dt>
                  <dd>{formatTime(r.updated_at, lang)}</dd>
                </dl>
                {r.replies?.map((x, j) => (
                  <p key={j}>
                    {x.command} · {x.result} · {tr("结果通知", "Feedback")} {x.feedback}
                  </p>
                ))}
                <hr />
              </div>
            ))}
            <Notice>
              {tr("结果通知失败时只重试私信，不重复执行操作。", "Feedback retries do not repeat a decision.")}
            </Notice>
          </section>
        </div>
      ) : (
        <div className={"oq-grid oq-detail " + (result ? "oq-result" : "")}>
          <div className="oq-stack">
            {result && (
              <section className="oq-panel oq-center">
                <CheckCheck />
                <h2>
                  {state === "resumed"
                    ? tr("Orca 已恢复执行", "Orca resumed")
                    : state === "sent"
                      ? tr("已送达，等待恢复", "Delivered, waiting for progress")
                      : state === "answered"
                        ? tr("已记录答复，等待派送", "Answer recorded, pending delivery")
                        : tr("尚未确认恢复执行", "Resumption not confirmed")}
                </h2>
                <Link className="oq-btn primary" href={back}>
                  {tr("返回待办", "Back to queue")}
                </Link>
              </section>
            )}
            <section className="oq-panel">
              <div className="oq-between">
                <h3>
                  <Workflow />
                  {tr("执行链路", "Execution path")}
                </h3>
                <State task={t} />
              </div>
              <Progress detail={d} />
              {canOperate && <Link className="oq-btn" href={root+"?view=runtime&section=events&task="+encodeURIComponent(t.id)}>{tr("查看实时事件", "Live events")}</Link>}
              {attempt?.orca && <p>{tr("执行节点","Node")} · {attempt.orca.node}</p>}
              {(attempt?.orca || !!d.sessions?.length) && <details>
                <summary>{tr("调度与会话详情","Dispatch and session details")}</summary>
                {attempt?.orca && <p><code>{attempt.orca.run_id} / {attempt.orca.dispatch_id}</code></p>}
                {d.sessions?.map(s=><p key={s.id}><code>{s.controller} · {s.node} · {s.id}</code></p>)}
              </details>}
              {d.execution_block && <Notice>{d.execution_block.message}</Notice>}
            </section>
            {approval && plan && (
              <section className="oq-panel">
                <h3>
                  <ClipboardTitle />
                  {tr("执行计划", "Plan")} · v{plan.revision}
                </h3>
                {!plan.sections?.objective && <p className="whitespace-pre-wrap">{plan.summary}</p>}
                {Object.entries(plan.sections || {}).map(([k, v]) => (
                  <div className="oq-proof scroll-mt-24" key={k} id={k === "personal_checkpoint" ? "personal-checkpoint" : undefined}>
                    <small>
                      {(
                        {
                          objective: tr("目标", "Objective"),
                          scope: tr("范围", "Scope"),
                          personal_checkpoint: tr("个人回交提交", "Personal checkpoint"),
                          verification: tr("验证方式", "Verification"),
                          unknowns: tr("待确认项", "Unknowns"),
                          risks: tr("风险", "Risks"),
                          acceptance_criteria: tr("验收条件", "Acceptance criteria"),
                          source_requirements: tr("需求原文", "Requirements"),
                          repository_evidence: tr("仓库证据", "Repository evidence"),
                        } as Record<string, string>
                      )[k] || k}
                    </small>
                    <p>{Array.isArray(v) ? v.join("\n") : v}</p>
                    {canOperate && k === "personal_checkpoint" && typeof v === "string" && <CheckpointFiles org={org} task={t.id} checkpoint={v}/> }
                  </div>
                ))}
                <details><summary>{tr("计划摘要值","Plan digest")}</summary><code>{plan.plan_sha256}</code></details>
              </section>
            )}
            {release && (
              <section className="oq-panel">
                <h3>Draft PR/MR #{attempt?.pull_request_number || "—"}</h3>
                <code>
                  {attempt?.branch_name} → {d.target_branch} · {d.acceptance?.head_sha}
                </code>
                {d.acceptance?.criterion_review?.map((c, i) => (
                  <div className="oq-proof" key={i}>
                    <Tag tone={c.status === "passed" ? "green" : "gold"}>{c.status}</Tag> {c.criterion}
                    <p>{c.evidence}</p>
                  </div>
                ))}
              </section>
            )}
            {d.acceptance && <AutomationControls {...controls} disabled={!canOperate}/>}
            {timeline}
          </div>
          {!result && (
            <section
              className="oq-panel oq-sheet"
              key={[t.revision, plan?.id, d.handoff_request?.state, d.acceptance?.revision, q?.id].join(":")}
            >
              <div className="oq-between">
                <h3>
                  <ShieldCheck />
                  {approval
                    ? tr("审批决策", "Decision")
                    : release
                      ? tr("验收决策", "Acceptance")
                      : handoff
                        ? title
                        : tr("处理任务", "Take action")}
                </h3>
                <State task={t} />
              </div>
              <dl className="oq-dl">
                <dt>{tr("跟进人", "Following")}</dt>
                <dd><Person name={t.flow?.assignee || t.requested_by} /></dd>
                <dt>{tr("指定处理人", "Handler")}</dt>
                <dd><Person name={t.flow?.handler}/></dd>
                {approval && (
                  <>
                    <dt>{tr("计划拟定人", "Author")}</dt>
                    <dd><Person name={plan?.created_by}/></dd>
                  </>
                )}
              </dl>
              {approval && plan?.sections?.personal_checkpoint && (
                <a className="oq-btn" href="#personal-checkpoint">
                  {tr("审批前核对个人提交", "Inspect personal commit before approval")}
                </a>
              )}
              <Question detail={d} />
              {notes.map((n, i) => (
                <div key={i} className="oq-proof">
                  <small>
                    {n.actor} · {formatTime(n.at, lang)}
                  </small>
                  <p>{n.body}</p>
                </div>
              ))}
              <Answer org={org} detail={d} done={href("result")} />
              {approval && <PlanControls {...controls} newestPlan={plan} compact />}
              {release && <AcceptanceControls {...controls} />}
              {a !== "answer" && !approval && <TaskSessions {...controls} />}
              {(a === "answer" || approval) && d.can_request_handoff && (
                <TaskSessions {...controls} requestOnly />
              )}
              {t.flow?.viewer_role === "assignee" && (
                <WebNote detail={d} org={org} key={d.assignments?.events[0]?.seq} />
              )}
              <Link href={href("history")}>{tr("查看派单与回执", "View receipts")} →</Link>
            </section>
          )}
        </div>
      )}
    </>
  );
}
