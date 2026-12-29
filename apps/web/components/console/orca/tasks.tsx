"use client";
import {OrcaDevices} from "./devices";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState, useRef, useEffect, useSyncExternalStore } from "react";
import {
  Server,
  Workflow,
  ListFilter,
  Inbox,
  ArrowUpCircle,
  GitPullRequest,
  Search,
  RefreshCw,
  ChevronRight,
  ChevronLeft,
  ClipboardCheck,
  Activity,
  MessageSquareText,
  ArrowLeftRight,
  CircleAlert,
  Send,
  ArrowRight,
  Maximize2,
  CheckCheck,
  MessagesSquare,
  X,
  Clock3,
  SlidersHorizontal,
} from "lucide-react";
import { useUiLanguage } from "../ui-language-context";
import { formatTime } from "@/lib/format";
import type { AgentTask, AgentTaskData, AgentTaskDetail, TaskQueue } from "@/lib/control-api";
import { nextStep, taskURL, taskLane } from "@/lib/agent-flow";
import { TaskDetail, WebNote } from "./detail";
import {
  Empty,
  Notice,
  Person,
  Progress,
  Question,
  State,
  TaskRef,
  taskName,
  useCopy,
  useRefresh,
} from "./shared";

type Props = {
  devicesOpen?: boolean;
  publicAPI?: string;
  org: string;
  data: AgentTaskData;
  waiting: TaskQueue;
  view: string;
  explicit: boolean;
  delivery: boolean;
};
function taskIcon(t: AgentTask) {
  return t.flow?.escalated_at
    ? CircleAlert
    : (
        {
          answer: MessageSquareText,
          approve: ClipboardCheck,
          handoff: ArrowLeftRight,
          reconcile: ArrowLeftRight,
          accept: GitPullRequest,
        } as Record<string, typeof Activity>
      )[t.flow?.action || ""] || Activity;
}
function Picker({
  label,
  values,
  value,
  update,
}: {
  label: string;
  values: string[];
  value: string;
  update: (v: string) => void;
}) {
  return (
    <select aria-label={label} value={value} onChange={(e) => update(e.target.value)}>
      <option value="">{label}</option>
      {Array.from(new Set(values.filter(Boolean))).map((v) => (
        <option key={v}>{v}</option>
      ))}
    </select>
  );
}
function Drawer({ children, open, close }: { children: React.ReactNode; open: boolean; close: () => void }) {
  const ref = useRef<HTMLDialogElement>(null),
    tr = useCopy();
  useEffect(() => {
    const el = ref.current!,
      m = matchMedia("(max-width: 1149px)");
    const sync = () => {
      if (open && m.matches && !el.open) el.showModal();
      else if (!open || !m.matches) el.close();
    };
    sync();
    m.addEventListener("change", sync);
    return () => {
      m.removeEventListener("change", sync);
      el.close();
    };
  }, [open]);
  return (
    <dialog
      ref={ref}
      aria-label={tr("任务详情", "Task details")}
      className="oq-drawer"
      onCancel={close}
      onClick={(e) => {
        if (e.target === ref.current) close();
      }}
    >
      <button aria-label={tr("关闭详情", "Close details")} className="oq-x" onClick={close}>
        <X />
      </button>
      {open && children}
    </dialog>
  );
}

export function Tasks({ org, data, waiting, view, explicit, delivery, devicesOpen, publicAPI }: Props) {
  const tr = useCopy(),
    lang = useUiLanguage(),
    router = useRouter(),
    mine = waiting === "mine",
    escalated = waiting === "escalated";
  const [search, setSearch] = useState(""),
    [repo, setRepo] = useState(""),
    [member, setMember] = useState(""),
    [state, setState] = useState(""),
    [page, setPage] = useState(0),
    [filters, showFilters] = useState(false);
  const detail = data.selected,
    root = taskURL(org, ""),
    tasks = data.tasks,
    perPage = mine ? 5 : 9;
  const link = (id?: string, tab?: string) => {
    const url = taskURL(org, waiting, data.taskCursor, id);
    const suffix = [delivery && "filter=delivery", tab && "view=" + tab].filter(Boolean).join("&");
    return url + (suffix ? (url.includes("?") ? "&" : "?") + suffix : "");
  };
  const selected = detail?.task;
  const members = (t: AgentTask) => [
    t.requested_by,
    t.flow?.assignee || "",
    t.flow?.handler || "",
    t.flow?.escalated_to || "",
  ];
  const raw = tasks.filter((t) => !delivery || ["accept", "review"].includes(t.flow?.action || ""));
  const filtered = raw.filter(
    (t) =>
      (!repo || t.repository === repo) &&
      (!state || state === (t.flow?.action || t.state)) &&
      (!member || members(t).includes(member)) &&
      [taskName(t), t.id, "#" + t.origin_number, t.repository, t.flow?.node, ...members(t)].some((v) =>
        v?.toLowerCase().includes(search.trim().toLowerCase()),
      ),
  );
  const start = Math.min(page, Math.max(0, Math.ceil(filtered.length / perPage) - 1)) * perPage;
  const rows = filtered.slice(start, start + perPage);
  const active = rows.find((t) => t.id === selected?.id);
  const current = active || (explicit && !tasks.some((t) => t.id === selected?.id)) ? detail : undefined;
  useRefresh(data.source === "live" || data.source === "partial");
  if (["trace", "history", "result"].includes(view))
    return detail ? (
      <TaskDetail
        key={detail.task.id}
        org={org}
        detail={detail}
        tab={view}
        back={link()}
        href={(v) => link(detail.task.id, v)}
      />
    ) : (
      <div className="oq-panel">
        <Link className="oq-btn" href={link()}>
          ← {tr("返回队列", "Back to queue")}
        </Link>
        <Empty>
          {tr("任务不可用，请核对工作区和访问权限。", "Task unavailable. Check workspace and access.")}
        </Empty>
      </div>
    );
  const tabs = [
    ["", ListFilter, tr("全部任务", "All tasks")],
    ["mine", Inbox, tr("我的待办", "My inbox")],
    ["escalated", ArrowUpCircle, tr("已升级", "Escalated")],
    ["delivery", GitPullRequest, tr("交付验收", "Acceptance")],
  ] as const;
  const subtitle = mine
    ? tr("分别查看需要你处理和由你跟进的工作。", "See your decisions and follow-ups.")
    : escalated
      ? tr("核对升级原因与协调人，确认下一步处理权限。", "Check blockers and coordinators.")
      : tr(
          "查看各仓库的 Orca 任务，优先处理等待人工决策的工作。",
          "Monitor Orca across repositories and resolve pending decisions.",
        );
  const title = mine
    ? tr("我的待办", "My inbox")
    : escalated
      ? tr("升级处理", "Escalations")
      : delivery
        ? tr("交付验收", "Acceptance")
        : tr("任务中心", "Task center");
  const panel = current ? (
    <Inspector
      detail={current}
      org={org}
      mine={mine}
      escalated={escalated}
      href={(v) => link(current.task.id, v)}
    />
  ) : (
    <div className="oq-panel">
      <Empty>
        {explicit
          ? tr(
              "无法载入所选任务。请刷新或选择其他任务。",
              "Selected task unavailable. Refresh or choose another.",
            )
          : tr("选择一项任务查看详情", "Select a task for details")}
      </Empty>
    </div>
  );
  return (
    <>
      <div className="oq-head">
        <div>
          <h1>
            {title}{" "}
            <small>
              {data.availability.tasks &&
                raw.length + (data.nextTaskCursor ? "+" : "") + " " + tr("项任务", "tasks")}
            </small>
          </h1>
          <p>{subtitle}</p>
        </div>
        <div className="oq-actions">
          {mine ? (
            <Link className="oq-btn" href={root + "?view=callback"}>
              <MessagesSquare />
              {tr("私信通知", "DM settings")}
            </Link>
          ) : (
            <>
              <Link className="oq-btn" href={root + "?view=nodes"}>
                <Server />
                {tr("执行节点", "Nodes")}
              </Link>
              <Link className="oq-btn" href={root + "?view=policy"}>
                <Workflow />
                {tr("分发策略", "Policy")}
              </Link>
            </>
          )}
        </div>
      </div>
      <OrcaDevices key={org+String(devicesOpen)} org={org} initiallyOpen={devicesOpen} publicAPI={publicAPI} />
      {data.source !== "live" && (
        <Notice>
          {data.source === "demo"
            ? tr("演示环境未连接任务源。", "Preview has no task source.")
            : tr(
                "部分控制面数据不可用，请检查连接后刷新。",
                "Some data unavailable. Check connection and refresh.",
              )}
        </Notice>
      )}
      <div className={"oq-grid " + (mine ? "oq-mine" : "")}>
        <div>
          <nav className="oq-tabs">
            {tabs.map(([k, I, l]) => (
              <Link
                key={k}
                aria-current={(delivery ? "delivery" : waiting) === k ? "page" : undefined}
                href={k === "delivery" ? root + "?filter=delivery" : taskURL(org, k)}
              >
                <I />
                {l}
              </Link>
            ))}
          </nav>
          <div className={"oq-filters " + (filters ? "expanded" : "")}>
            <label>
              <Search />
              <input
                aria-label={tr("搜索任务", "Search tasks")}
                placeholder={tr("搜索标题、编号或仓库", "Title, number or repository")}
                type="search"
                value={search}
                onChange={(e) => {
                  setSearch(e.target.value);
                  setPage(0);
                }}
              />
            </label>
            <Picker
              value={repo}
              update={(v) => {
                setRepo(v);
                setPage(0);
              }}
              label={tr("全部仓库", "All repositories")}
              values={raw.map((t) => t.repository)}
            />
            <Picker
              value={state}
              update={(v) => {
                setState(v);
                setPage(0);
              }}
              label={tr("全部状态", "All states")}
              values={raw.map((t) => t.flow?.action || t.state)}
            />
            <Picker
              value={member}
              update={(v) => {
                setMember(v);
                setPage(0);
              }}
              label={tr("所有成员", "Members")}
              values={raw.flatMap(members)}
            />
            <button
              className="oq-btn"
              onClick={() => showFilters(!filters)}
              aria-expanded={filters}
              aria-label={tr("筛选队列", "Filter queue")}
            >
              <SlidersHorizontal />
            </button>
            <button className="oq-btn" aria-label={tr("刷新", "Refresh")} onClick={() => router.refresh()}>
              <RefreshCw />
            </button>
          </div>
          {filters && (
            <nav className="oq-tabs">
              {(["", "human", "unassigned"] as const).map((v, i) => (
                <Link key={v} href={taskURL(org, v)}>
                  {[tr("全部", "All"), tr("待人工", "Human"), tr("未分配", "Unassigned")][i]}
                </Link>
              ))}
              <Link href={root + "?view=advanced"}>{tr("高级控制台", "Advanced")}</Link>
            </nav>
          )}
          <section className="oq-panel oq-list">
            <div className="oq-row oq-columns">
              <span>{tr("任务 / 仓库", "Task / Repository")}</span>
              <span>{tr("状态", "State")}</span>
              <span>{tr("跟进人", "Follower")}</span>
              <span>{tr("最近更新", "Updated")}</span>
            </div>
            {!rows.length && (
              <Empty>
                {data.availability.tasks
                  ? tr("当前范围没有匹配的任务", "No matches in this batch")
                  : tr("任务队列暂不可用", "Queue unavailable")}
              </Empty>
            )}
            {rows.map((t) => {
              const I = taskIcon(t);
              return (
                <Link
                  className={"oq-row " + taskLane(t)}
                  data-task={t.id}
                  href={link(t.id)}
                  onClick={(e) => {
                    if (mine && matchMedia("(max-width:700px)").matches && !e.metaKey && !e.ctrlKey) {
                      e.preventDefault();
                      router.push(link(t.id, "trace"));
                    }
                  }}
                  prefetch={false}
                  scroll={false}
                  key={t.id}
                  aria-current={active?.id === t.id ? "true" : undefined}
                >
                  <span className="oq-rowtitle">
                    <I />
                    <span>
                      <strong>{taskName(t)}</strong>
                      <TaskRef task={t} />
                    </span>
                  </span>
                  <State task={t} />
                  <Person name={t.flow?.assignee || t.requested_by} />
                  <small>
                    {mine
                      ? t.flow?.viewer_role === "handler"
                        ? tr("由我处理", "My action")
                        : t.flow?.viewer_role === "supervisor"
                          ? tr("由我协调", "Coordinating")
                          : tr("由我跟进", "Following")
                      : formatTime(t.updated_at, lang)}
                  </small>
                  <ChevronRight />
                </Link>
              );
            })}
            <footer>
              <small>
                {filtered.length ? start + 1 : 0} – {start + rows.length} / {filtered.length}
                {data.nextTaskCursor ? "+" : ""}
              </small>
              {data.taskCursor && (
                <Link href={taskURL(org, waiting) + (delivery ? "?filter=delivery" : "")}>
                  {tr("回到首批", "First batch")}
                </Link>
              )}
              <button
                aria-label={tr("上一页", "Previous")}
                disabled={!start}
                onClick={() => {
                  setPage(start / perPage - 1);
                  if (explicit) router.replace(link(), { scroll: false });
                }}
              >
                <ChevronLeft />
              </button>
              <b>{start / perPage + 1}</b>
              <button
                aria-label={tr("下一页", "Next")}
                disabled={start + perPage >= filtered.length}
                onClick={() => {
                  setPage(start / perPage + 1);
                  if (explicit) router.replace(link(), { scroll: false });
                }}
              >
                <ChevronRight />
              </button>
              {data.nextTaskCursor && (
                <Link
                  href={taskURL(org, waiting, data.nextTaskCursor) + (delivery ? "&filter=delivery" : "")}
                >
                  {tr("下一批", "Next batch")}
                </Link>
              )}
            </footer>
          </section>
        </div>
        <div className="oq-side">{panel}</div>
        <Drawer open={explicit} close={() => router.replace(link(), { scroll: false })}>
          {panel}
        </Drawer>
      </div>
    </>
  );
}

function subscribeClock(update: () => void) {
  const timer = setInterval(update, 15000);
  return () => clearInterval(timer);
}
function EscalationClock({ due }: { due: string }) {
  const tr = useCopy(),
    lang = useUiLanguage();
  const now = useSyncExternalStore(
    subscribeClock,
    () => Math.floor(Date.now() / 15000),
    () => 0,
  );
  const minutes = Math.ceil((Date.parse(due) - now * 15000) / 60000);
  const absolute = formatTime(due, lang);
  return (
    <small title={absolute}>
      <Clock3 size={14} />
      {!now || minutes > 120
        ? tr("升级时间 ", "Escalates ") + absolute
        : minutes > 0
          ? tr("还剩 " + minutes + " 分钟升级", "Escalates in " + minutes + " min")
          : tr("等待升级确认", "Escalation due")}
    </small>
  );
}
function Inspector({
  detail: d,
  href,
  org,
  mine,
  escalated,
}: {
  detail: AgentTaskDetail;
  href: (v: string) => string;
  org: string;
  mine: boolean;
  escalated: boolean;
}) {
  const lang = useUiLanguage(),
    tr = useCopy(),
    t = d.task,
    f = t.flow,
    step = nextStep(t, lang === "zh-CN"),
    attempt = d.attempts[0];
  const sent = new Set(
    d.assignments?.events[0]?.deliveries
      .filter((r) => r.state === "delivered" && r.subject)
      .map((r) => r.subject),
  );
  return (
    <section className="oq-panel oq-sheet" key={t.id}>
      <div className="oq-between">
        <TaskRef task={t} />
        <Link className="oq-enlarge" aria-label={tr("打开任务", "Open task")} href={href("trace")}>
          <Maximize2 />
        </Link>
      </div>
      <h2>{taskName(t)}</h2>
      <div className="oq-actions">
        <State task={t} />
        {f?.escalate_at && !f.escalated_at && <EscalationClock due={f.escalate_at} />}
      </div>
      {!(mine && f?.viewer_role === "assignee") && (
        <>
          <hr />
          <div className="oq-between">
            <h3>{tr("执行链路", "Execution path")}</h3>
            <Link href={href("trace")}>
              {tr("查看详情", "Details")} <ArrowRight />
            </Link>
          </div>
          <Progress detail={d} />
        </>
      )}
      <hr />
      <dl className="oq-dl">
        <dt>{tr("跟进人", "Following")}</dt>
        <dd>
          <Person name={f?.assignee || t.requested_by} />
        </dd>
        <dt>{tr("处理人", "Handler")}</dt>
        <dd>
          <Person name={f?.handler} />
        </dd>
        {f?.escalated_to && (
          <>
            <dt>{tr("协调人", "Coordinator")}</dt>
            <dd>
              <Person name={f.escalated_to} />
            </dd>
          </>
        )}
        <dt>{tr("执行节点", "Node")}</dt>
        <dd>
          <code>
            {f?.node || attempt?.orca?.node || "—"}
          </code>
        </dd>
        {f?.due && (
          <>
            <dt>{tr("截止时间", "Due")}</dt>
            <dd>{formatTime(f.due, lang)}</dd>
          </>
        )}
        {f?.escalated_at && (
          <>
            <dt>{tr("升级时间", "Escalated")}</dt>
            <dd>{formatTime(f.escalated_at, lang)}</dd>
          </>
        )}
      </dl>
      {escalated || f?.escalated_at ? (
        <Notice>
          {!f?.handler
            ? tr(
                "缺少合格处理人。请核对成员资格与独立审批要求。",
                "No eligible handler. Check role and approval rules.",
              )
            : tr("已升级，请协调原处理人完成待办。", "Escalated. Coordinate with the current handler.")}{" "}
          <Link href={taskURL(org, "") + "?view=people"}>{tr("核对成员与权限", "Check members")}</Link>
        </Notice>
      ) : (
        <Question detail={d} />
      )}
      {mine && f?.viewer_role === "assignee" && (
        <WebNote key={d.assignments?.events[0]?.seq} org={org} detail={d} />
      )}
      <div className="oq-between">
        <span className="oq-ok">
          <CheckCheck />{" "}
          {sent.size
            ? tr("已送达 " + sent.size + " 人", "Delivered to " + sent.size)
            : tr("本次暂无送达回执", "No delivery confirmed")}
        </span>
        <Link href={href("history")}>
          {tr("派单与回执", "Receipts")} <ArrowRight />
        </Link>
      </div>
      <hr />
      <div className="oq-actions">
        <Link className="oq-btn" href={href("history")}>
          <MessagesSquare />
          {tr("查看私信", "Messages")}
        </Link>
        <Link className="oq-btn primary" href={href("trace")}>
          <Send />
          {step && f?.viewer_role !== "assignee" ? step.label : tr("查看执行链路", "Execution details")}
        </Link>
      </div>
    </section>
  );
}
