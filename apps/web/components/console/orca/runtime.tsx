"use client";
import { Manifest } from "./manifest";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useEffect, useState, type FormEvent } from "react";
import { Activity, AlarmClock, GitBranch, FlaskConical, RefreshCw, ArrowRight } from "lucide-react";
import { taskURL } from "@/lib/agent-flow";
import { Empty, Notice, Tag, useAdmin, useCopy } from "./shared";
import { Delivery, type DeliveryReport } from "./delivery";
import "./runtime.css";

type Item = {
  id: string;
  item_key: string;
  repository: string;
  root_task_id?: string;
  agent_task_id?: string;
  issue_number?: number;
  issue_state: string;
  state?: string;
  accepted: boolean;
  dependencies: string[];
  blockers: string[];
  error_code: string;
  handling: string;
  retryable: boolean;
  generation: number;
};
type Plan = {
  id: string;
  title: string;
  slots: number;
  approved: number;
  revision: number;
  paused: boolean;
  items: Item[];
};
type Trial = {
  id: string;
  version: number;
  actor: string;
  percent: number;
  state: string;
  passed: number;
  total: number;
  base_passed: number;
  subjects: number;
  pending: number;
  base_total: number;
};
type Binding = {
  id: string;
  name: string;
  version: number;
  revision: number;
  stage: string;
  provider: string;
  api_base_url: string;
  repository: string;
  branch: string;
  pattern: string;
  rule_key: string;
  trial?: Trial;
  candidates: { id: string; version: number; checks: number }[];
};
type Incident = {
  api_base_url?: string;
  review_number?: number;
  head_sha?: string;
  published_at?: string;
  consumer_seen_at?: string;
  item_id?: string;
  generation?: number;
  plan_id?: string;
  fingerprint: string;
  kind: string;
  actor?: string;
  task_id?: string;
  object_id: string;
  since_at: string;
  repository?: string;
  state?: string;
  revision?: number;
};
type Event = {
  personal_head?: string;
  personal_branch?: string;
  run_id?: string;
  node_name?: string;
  dispatch_id?: string;
  pull_request_number?: number;
  lease_until?: string;
  seq: number;
  kind: string;
  state: string;
  task_id?: string;
  plan_id?: string;
  object_id: string;
  repository?: string;
  origin_number?: number;
  code?: string;
  actor?: string;
  recorded_at: string;
  revision?: number;
  current_state?: string;
};
type Route = {
  planner_domain: string;
  id: string;
  revision: number;
  provider: string;
  api_base_url: string;
  repository: string;
  mode: string;
  required: boolean;
  shadow: boolean;
  scan: boolean;
  notify: boolean;
  failures?: number;
  page_index?: number;
  last_success?: string;
  observed: {
    issue_number: number;
    action: string;
    shadow: boolean;
    selected: boolean;
    assigned: boolean;
    observed_at: string;
  }[];
};
type Report = {
  delivery?: DeliveryReport;
  waiting?: {task_id:string;repository:string;reason:string;since_at:string}[];
  proposals?: {attempt_id:string;task_id:string;repository:string;origin_number:number;run_id:string;dispatch_id:string;thread_id:string;turn_id:string;state:string;created_at:string}[];
  collaborations?: {task_id:string;repository:string;origin_number:number;run_id:string;node_name?:string;subject:string;version:number;file_count:number;
    conflicts:number;converged:boolean;personal_at:string;cloud_at?:string;accepting:boolean;online:boolean}[];
  handoffs?: {id:string;task_id:string;repository:string;api_base_url:string;origin_number:number;revision:number;requester:string;member_active:boolean;
    live_repository?:boolean;live_session?:string;live_version?:number;live_files?:number;live_conflicts?:number;live_converged?:boolean;live_personal_at?:string;live_cloud_at?:string;
    state:string;snapshot_sha256?:string;cloud_requested_at?:string;cloud_plan_id?:string;receipt?:string;branch?:string;head_sha?:string;mirror?:string;mirror_checked_at?:string;
    decision?:string;decision_note?:string;final_note?:string;review_run?:string;review_number?:number;
    reviews:{run:string;number:number;review:string;gate?:string;ci?:string;checked?:string}[]}[];
  instances?: {
    instance_id: string;
    proposal?: boolean;
    node_id: string;
    repository: string;
    profile: string;
    capacity: number;
    active: number;
    operator_limit: number;
    paused: boolean;
    draining: boolean;
    heartbeat: string;
    revision: number;
  }[];
  routes?: Route[];
  threads?: {
    id: string;
    task_id: string;
    repository: string;
    origin_number: number;
    controller: string;
    node_id: string;
    thread_id?: string;
    orca_session_id?: string;
    turn_id?: string;
    instance_id?: string;
    purpose: string;
    state: string;
    active: number;
    capacity?: number;
    heartbeat?: string;
    paused: boolean;
    draining: boolean;
    created_at?: string;
  }[];
  blocks?: {
    run_id: string;
    repository: string;
    review_number: number;
    assignee_subject: string;
    opened_at: string;
    blocked: number;
  }[];
  events?: Event[];
  plans?: Plan[];
  bindings?: Binding[];
  alerts?: Incident[];
  usage?: { running: number; turns: number; today: number };
  backlog: number;
  open: number;
  unacknowledged: number;
  limits?: { attempts: number; turns: number; daily: number; paused: boolean; revision: number };
};
type Action = Record<string, string | number | boolean | undefined>;
type Launch = (action: Action, title: string) => void;

function statusLabel(value: string, tr: ReturnType<typeof useCopy>) {
  const zh: Record<string, string> = {
    task: "任务",
    attempt: "执行尝试",
    placement: "调度",
    turn: "会话",
    dispatch: "派发",
    adapter: "执行回执",
    item: "计划节点",
    operator: "管理操作",
    active: "灰度中",
    proposal: "编码建议",
    proposal_instance: "建议池调度",
    handoff_reassign: "改派交接",
    handoff_end: "终止交接",
    repo_open: "开启仓库同步",
    worker_join: "加入 Worker 协同编辑",
    watch_review: "核对冲突内容",
    watch_abort: "中止协同并阻止交付",
    watch_open: "开启工作树同步",
    watch_join: "云端工作树已接入",
    watch_conflict: "工作树出现冲突",
    watch_resolved: "工作树冲突减少",
    watch_stop: "停止工作树同步",
    handback: "申请交回云端",
    handoff_cloud: "已交回云端",
    cloud: "已交回云端",
    handoff_return: "退回修改",
    handoff_accept: "验收归档",
    reconciling: "待核对交接",
    ready: "已转交个人",
    accepted: "已验收归档",
    reassigned: "已改派",
    terminated: "已终止",
    matched: "镜像匹配",
    stale: "核对已过期",
    head_mismatch: "提交不符",
    base_unknown: "基线未知",
    base_mismatch: "基线不符",
    observed: "已采集",
    pending: "等待核对",
    success: "通过",
    personal: "个人终端",
    bind: "绑定工作树",
    report: "回传提交",
    request: "申请接手",
    assignment: "人工派单",
    question: "问答",
    code_plan: "代码计划",
    acceptance: "验收",
    merge: "合并",
    routing: "更新接入",
    instance: "进程调度",
    assigned: "已分配",
    escalated: "已升级",
    closed: "已关闭",
    interrupted: "已中断",
    stopping: "停止中",
    detached: "已断开",
    attached: "已连接",
    promoted: "已全量",
    superseded: "已替换",
    stopped: "已停止",
    executing: "执行中",
    running: "运行中",
    queued: "已排队",
    execution_queued: "待执行",
    received: "已接收",
    dispatched: "已派发",
    waiting: "等待中",
    completed: "已完成",
    succeeded: "成功",
    failed: "失败",
    lost: "失联",
    cancelled: "已取消",
    heartbeat: "心跳",
    publication_checkpoint: "发布检查点",
    needs_attention: "需要介入",
    awaiting_approval: "待审批",
    linked: "已关联",
    automation: "自动执行",
    human: "人工处理",
    triage: "待分流",
    published: "已发布",
    unpublished: "未发布",
    provider_issue_unconfirmed: "Issue 发布待核对",
    quota: "更新配额",
    ack: "确认告警",
    control: "更新调度",
    trial: "启动灰度",
    promote: "全量启用",
    stop: "停止灰度",
    requeue: "补投消息",
  };
  return tr(zh[value] ?? value, value.replaceAll("_", " "));
}
export function Runtime({ org }: { org: string }) {
  const admin = useAdmin(),
    tr = useCopy(),
    q = useSearchParams();
  const tabs = [
    ["delivery", Activity, tr("交付与接入", "Delivery & setup")],
    ["health", AlarmClock, tr("告警与配额", "Health & limits")],
    ["events", Activity, tr("执行事件", "Live events")],
    ["handoffs", Activity, tr("交接与验收", "Handoffs")],
    ["plans", GitBranch, tr("跨仓编排", "Dependencies")],
    ["routes", GitBranch, tr("接入与路由", "Intake & routing")],
    ["threads", Activity, tr("会话与 Thread", "Threads")],
    ["skills", FlaskConical, tr("Skill 灰度", "Skill trials")],
  ] as const;
  const section = tabs.find(([key]) => key === q.get("section"))?.[0] ?? "health";
  const base = taskURL(org, "") + "?view=runtime&section=";
  const query = new URLSearchParams({ section });
  for (const key of ["offset", "before", "task", "plan", "incident"]) {
    const value = q.get(key);
    if (value) query.set(key, value);
  }
  const path = "/api/tenants/" + encodeURIComponent(org) + "/orca-operations";
  const url = path + "?" + query;
  if (!admin)
    return <Notice>{tr("需要工作区管理员权限。", "Workspace administrator access required.")}</Notice>;
  return (
    <div className="oq-stack oq-runtime">
      <nav className="or-tabs">
        {tabs.map(([key, I, text]) => (
          <Link key={key} href={base + key} aria-current={key === section ? "page" : undefined}>
            <I />
            {text}
          </Link>
        ))}
      </nav>
      <Section key={url} {...{ org, base, section, path, url, query }} />
    </div>
  );
}

function Section({
  org,
  base,
  section,
  path,
  url,
  query,
}: {
  org: string;
  base: string;
  section: string;
  path: string;
  url: string;
  query: URLSearchParams;
}) {
  const tr = useCopy(),
    locale = tr("zh-CN", "en-US"),
    [data, setData] = useState<Report>(),
    [error, setError] = useState(false),
    [updated, setUpdated] = useState(""),
    [refresh, bump] = useState(0),
    [busy, setBusy] = useState(false),
    [notice, setNotice] = useState(""),
    [confirm, setConfirm] = useState<{ command: Action; label: string }>();
  const before = query.get("before"),
    offset = Number(query.get("offset") || 0);
  const live = !before && !offset && section !== "skills" && !confirm;
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    let newest = 0;
    async function load() {
      try {
        const response = await fetch(url, { cache: "no-store", signal: controller.signal });
        if (!response.ok) throw Error();
        const body: Report = await response.json();
        if (live && body.events?.length) {
          // Walk backwards to the last observed page. Bound the DOM and leave
          // the existing cursor available for a longer disconnect.
          const head = body.events[0].seq;
          let page = body.events;
          while (
            newest &&
            page.length === 100 &&
            page[page.length - 1].seq > newest &&
            body.events.length < 500
          ) {
            const prev = await fetch(url + "&before=" + page[page.length - 1].seq, {
              cache: "no-store",
              signal: controller.signal,
            });
            if (!prev.ok) throw Error();
            page = (await prev.json()).events;
            body.events.push(...page);
          }
          newest = head;
        }
        if (!controller.signal.aborted) {
          setData(body);
          setUpdated(new Date().toLocaleTimeString(locale));
          setError(false);
        }
      } catch {
        if (!controller.signal.aborted) {
          setError(true);
          setData(undefined);
        }
      }
      if (live && !controller.signal.aborted) timer = setTimeout(load, 5000);
    }
    void load();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [url, refresh, live, locale]);
  const launch: Launch = (command, label) => {
    setNotice("");
    setConfirm({ command, label });
  };
  async function apply(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!confirm || busy) return;
    const reason = String(new FormData(e.currentTarget).get("reason") || "").trim();
    const cmd = confirm.command;
    const retry = cmd.action === "retry";
    if (!retry && !reason) return;
    setBusy(true);
    try {
      const resp = await fetch(
        retry
          ? "/api/tenants/" +
              encodeURIComponent(org) +
              "/work-plans/" +
              cmd.plan +
              "/items/" +
              cmd.id +
              "/retry"
          : path,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(retry ? {} : { ...cmd, reason }),
        },
      );
      setNotice(
        resp.ok
          ? tr("操作已记录，正在更新状态。", "Operation recorded. Refreshing.")
          : resp.status === 409
            ? tr(
                "版本已变化或未达到执行条件，请核对后重试。",
                "State changed or criteria not met. Review the latest state.",
              )
            : tr("操作未被接受，请核对权限和参数。", "Check permissions and inputs."),
      );
    } catch {
      setNotice(tr("响应中断，请先核对最新状态。", "Response lost. Check the latest status."));
    } finally {
      setBusy(false);
      setConfirm(undefined);
      bump((x) => x + 1);
    }
  }
  const events = (id: string) => base + "events&task=" + encodeURIComponent(id);
  const task = (id: string) => taskURL(org, "", undefined, id) + "&view=trace";
  const more = query.toString();
  const size = section === "health" ? 50 : section === "plans" ? 20 : 50;
  const actions: Record<string, string> = {
    review_not_received: tr("未收到预期 PR / MR，请核对 Bot 订阅及平台投递","Expected PR / MR missing. Verify webhook delivery."),
    analysis_not_observed: tr("平台未返回预期 Analysis 检查，请核对 App 与回写权限","Expected Analysis check missing. Verify app permissions."),
    consumer_missing: tr("审查消息无人消费，可在交付与接入中核对重投","Review not consumed. Inspect Delivery & setup."),
    no_dispatch: tr("审查尚无派发消息","No dispatch message"),
    relay_wait: tr("审查等待消息投递","Waiting for review relay"),
    publication_failed: tr("平台回写失败","Publication failed"),
    missing_receipt: tr("缺少检查回执","Missing status receipt"),
    check_unconfirmed: tr("尚未确认检查回执","Unconfirmed status receipt"),
    lease_expired: tr("执行租约已过期，等待回收并核对原作业", "Lease expired. Reconcile the original job."),
    missing_report: tr("尚未收到节点报告", "No node report received"),
    pool_unavailable: tr("节点池没有可用节点", "No available nodes"),
    stale_report: tr("节点报告已过期，请检查心跳", "Stale report. Check node heartbeat."),
    admission_stalled: tr("子单已创建，自动准入等待超时", "Issue created, admission overdue"),
    bot_offline: tr("Bot 连接器离线", "Bot connector offline"),
    bot_backlog: tr("Bot 事件积压或隔离", "Bot backlog or quarantined events"),
    bot_failure: tr("Bot 身份或订阅检查失败", "Bot identity or subscription failure"),
    plan_paused: tr("计划已暂停","Plan paused"),
    dependencies_pending: tr("等待上游验收","Waiting for upstream acceptance"),
    plan_capacity: tr("等待计划并发槽位","Waiting for plan capacity"),
    quota_wait: tr("配额等待超时，请核对并发和预算", "Quota wait overdue"),
    route_wait: tr("执行路由等待超时", "Route wait overdue"),
    capacity_wait: tr("节点容量等待超时", "Node capacity wait overdue"),
    route_unavailable: tr("等待可用执行路由", "Waiting for route"),
    bound_run_unavailable: tr("等待指定 Run", "Waiting for assigned run"),
    delivery_stalled: tr("消息投递积压，请检查投递服务", "Outbox backlog. Check the relay."),
    attention: tr("任务需要人工检查", "Task needs attention"),
    item_failed: tr("跨仓节点交付失败", "Work plan item failed"),
    turn_lost: tr("Thread 失联，检查恢复记录", "Thread lost. Check recovery."),
    workspace_attempt_limit: tr("工作区执行并发已满", "Attempt limit"),
    workspace_turn_limit: tr("工作区 Thread 已满", "Thread limit"),
    workspace_daily_limit: tr("工作区当日额度已用完", "Daily limit"),
    workspace_paused: tr("工作区已暂停", "Workspace paused"),
    plan_dependencies_or_capacity: tr(
      "等待计划恢复、依赖验收或空闲槽位",
      "Waiting for plan, prerequisites or a free slot",
    ),
    run_model_or_capacity_unavailable: tr("检查 Run、模型和节点容量", "Check run, model and capacity"),
    account_budget: tr("账号预算或并发不足", "Account limit"),
  };
  const latest = new URLSearchParams(query);
  latest.delete("before");
  latest.delete("offset");
  const older = new URLSearchParams(more);
  if (data?.events?.length) older.set("before", String(data.events.at(-1)?.seq));
  else older.set("offset", String(offset + size));
  const count =
    data?.plans?.length ??
    data?.bindings?.length ??
    data?.routes?.length ??
    Math.max(
      ...(["reviews","setup","stages","releases","bridges","watches","merges"] as const).map(k=>data?.delivery?.[k].length??0),
      data?.threads?.length ?? 0,
      data?.instances?.length ?? 0,
      data?.collaborations?.length ?? 0,
      data?.handoffs?.length ?? 0,
      data?.waiting?.length ?? 0,
      data?.proposals?.length ?? 0,
      data?.alerts?.length ?? 0,
      data?.blocks?.length ?? 0,
    );
  const next = data?.events ? data.events.length >= 100 : count === size;
  return (
    <>
      <div className="oq-between">
        <small>
          {live ? tr("每 5 秒刷新", "Updates every 5s") : tr("快照", "Snapshot")} · {updated || "—"}
        </small>
        <button className="oq-btn" onClick={() => bump((x) => x + 1)}>
          <RefreshCw />
          {tr("刷新数据", "Refresh")}
        </button>
      </div>
      {confirm && (
        <div className="or-overlay">
          <form
            className="oq-panel oq-stack"
            role="dialog"
            aria-modal="true"
            aria-label={confirm.label}
            onSubmit={apply}
          >
            <h3>{confirm.label}</h3>
            {confirm.command.action === "retry" ? (
              <p>
                {tr(
                  "仅重试所选节点。系统会先核对原 Issue，已确认的交付不会重复创建。",
                  "Retry only this item after reconciling its original Issue.",
                )}
              </p>
            ) : (
              <label>
                {tr("操作说明（写入审计）", "Audit reason")}
                <input name="reason" required maxLength={180} autoFocus />
              </label>
            )}
            <div className="or-actions">
              <button className="oq-btn" type="button" disabled={busy} onClick={() => setConfirm(undefined)}>
                {tr("取消", "Cancel")}
              </button>
              <button className="oq-btn primary" disabled={busy}>
                {tr("确认执行", "Confirm")}
              </button>
            </div>
          </form>
        </div>
      )}
      {notice && <Notice>{notice}</Notice>}
      {error ? (
        <Notice>
          {tr(
            "暂时无法读取运行数据，请检查权限和服务状态。",
            "Unable to load data. Check access and service status.",
          )}
        </Notice>
      ) : !data ? (
        <p>{tr("正在读取…", "Loading…")}</p>
      ) : null}
      {data?.waiting?.map(w=>(
        <div key={w.task_id} className="oq-panel oq-between">
          <div><strong>{w.repository} · {actions[w.reason] || w.reason}</strong>
          <small>{tr("等待开始","Waiting since")} {new Date(w.since_at).toLocaleString(locale)}</small></div>
          <Link href={events(w.task_id)}>{tr("定位事件","Inspect")}</Link>
        </div>
      ))}
      {data?.delivery && <Delivery focused={query.has("incident")} d={data.delivery} org={org} launch={launch} />}
      {data?.collaborations?.map(c=><article className="oq-panel oq-stack" key={c.task_id}>
        <div className="oq-between">
          <strong>{c.repository} #{c.origin_number} · {c.subject}</strong>
          <Tag tone={c.conflicts||!c.online ? "red" : c.converged ? "green" : "gold"}>
            {!c.online ? tr("节点失联","Node offline") : c.conflicts ? tr("同步冲突","Sync conflicts")+" · "+c.conflicts : c.converged ? tr("上次核对一致","Last check matched") : tr("等待双端确认","Awaiting confirmation")}
          </Tag>
        </div>
        <strong>{tr("Worker 协同编辑","Worker collaboration")} · v{c.version} · {c.file_count} {tr("个变更文件","changed files")}</strong>
        <small>{c.run_id} · {c.node_name||tr("本机节点","Local node")}</small>
        <small>{tr("个人端最后联系","Last personal contact")} · {new Date(c.personal_at).toLocaleString(locale)}
          {" · "}{tr("Worker 最后联系","Last Worker contact")} · {c.cloud_at ? new Date(c.cloud_at).toLocaleString(locale) : tr("等待首次同步","Awaiting first sync")}</small>
        <p>{!c.accepting ? tr("Worker 已结束，等待核对并停止同步后校验候选补丁。","Worker finished. Confirm and stop sync before patch verification.") : c.conflicts ? tr("两端副本均已保留，请开发者核对并解决冲突。","Both copies are retained. Resolve the conflict in the developer terminal.") : tr("协同期间暂停候选补丁交付。","Candidate delivery is paused during collaboration.")}</p>
        <div className="or-actions"><Link href={task(c.task_id)}>{tr("核对任务","Inspect task")}</Link><Link href={events(c.task_id)}>{tr("查看事件","Inspect")}</Link></div>
      </article>)}
      {data?.handoffs?.length===0 && !data?.collaborations?.length && <Empty>{tr("没有交接记录","No handoffs")}</Empty>}
      {data?.handoffs?.map(h=>{
        const active=h.state==="reconciling"||h.state==="ready";
        const cmd={task:h.task_id,id:h.id,revision:h.revision,phase:h.state,receipt:h.receipt||undefined};
        const canReview=!h.live_session && h.state==="ready" && h.receipt && !h.decision;
        return <article className="oq-panel oq-stack" key={h.id}>
          <div className="oq-between">
            <strong>{h.repository} #{h.origin_number} · {h.requester}</strong>
            <Tag tone={h.state==="accepted"?"green":"blue"}>{statusLabel(h.state,tr)}</Tag>
          </div>
          <small>{h.api_base_url} · {h.member_active ? tr("成员有效","Active member"):tr("接收人已停用，请改派","Recipient inactive")}</small>
          {h.head_sha && <div><strong>{h.branch} · {h.head_sha.slice(0,12)}</strong>
            <small>{statusLabel(h.mirror||"pending",tr)} {h.mirror_checked_at && new Date(h.mirror_checked_at).toLocaleString(locale)}</small></div>}
          {h.decision==="returned" && <p>{tr("已退回修改","Changes requested")} · {h.decision_note}</p>}
          {h.live_session && <div className="oq-stack">
            <div className="oq-between">
              <strong>{h.live_repository ? tr("仓库自动同步","Repository sync") : tr("工作树实时同步","Live worktree sync")} · v{h.live_version} · {h.live_files} {tr("个文件","files")}</strong>
              <Tag tone={h.live_conflicts ? "red" : h.live_converged ? "green" : "gold"}>
                {h.live_conflicts ? tr("同步冲突","Sync conflicts")+" · "+h.live_conflicts : h.live_converged ? tr("上次核对一致","Last check matched") : tr("等待双端确认","Awaiting confirmation")}
              </Tag>
            </div>
            <small>{tr("个人端最后联系","Last personal contact")} · {h.live_personal_at && new Date(h.live_personal_at).toLocaleString(locale)}
              {" · "}{tr("云端最后联系","Last cloud contact")} · {h.live_cloud_at ? new Date(h.live_cloud_at).toLocaleString(locale) : tr("尚未接入","Not connected")}</small>
            <small>{h.live_conflicts ? tr("请开发者在两端核对冲突文件，保留所需修改后再停止同步。","Compare both copies and keep the intended edits before stopping sync.") : tr("请开发者停止同步后再回传提交和验收。","Stop sync before reporting a commit and verifying it.")}</small>
          </div>}
          {h.snapshot_sha256 && <small>{tr("工作树快照已接收","Worktree snapshot received")} · SHA-256 {h.snapshot_sha256.slice(0,16)}</small>}
          {h.snapshot_sha256 && h.receipt && <Manifest key={org+h.receipt+h.snapshot_sha256} org={org} task={h.task_id} receipt={h.receipt} digest={h.snapshot_sha256}/>}
          {h.cloud_requested_at && canReview && <p>{h.snapshot_sha256 ? tr("请确认个人端已停止写入。新计划重新审批后，Orca 将在启动前还原工作树。","Confirm personal editing has stopped. Orca will restore the worktree after plan approval and before launch.") : tr("缺少工作树快照，请退回开发者重新回传。","Snapshot missing. Return to the developer for a new report.")}</p>}
          {h.cloud_plan_id && <Link href={task(h.task_id)}>{tr("查看回交计划","Inspect return plan")} · {h.cloud_plan_id}</Link>}
          {h.final_note && <p>{h.final_note}</p>}
          {h.review_run && <Link href={"/"+encodeURIComponent(org)+"/reviews/"+h.review_run}>PR / MR #{h.review_number} · {tr("验收记录","Accepted review")}</Link>}
          {canReview && !h.reviews.length && <small>{tr("尚未找到当前分支与提交对应的 Review。","No current review for this branch and commit.")}</small>}
          {canReview && h.reviews.map(r=><div className="or-actions" key={r.run}>
            <Link href={"/"+encodeURIComponent(org)+"/reviews/"+r.run}>PR / MR #{r.number}</Link>
            <span>Review · {statusLabel(r.gate||r.review,tr)}</span>
            <span>CI · {statusLabel(r.ci||"pending",tr)}</span>
            {r.checked && <small>{new Date(r.checked).toLocaleString(locale)}</small>}
            <button className="oq-btn primary" disabled={!h.member_active||h.mirror!=="matched"||r.review!=="completed"||r.gate!=="success"||r.ci!=="observed"}
              onClick={()=>launch({...cmd,action:"handoff_accept",run:r.run,number:r.number},tr("复核独立 CI 并验收归档","Verify independent CI and accept")+" #"+r.number)}>
              {tr("核验并归档","Verify & archive")}</button>
          </div>)}
          <div className="or-actions">
            <Link href={task(h.task_id)}>{tr("核对任务","Inspect task")}</Link>
            <Link href={events(h.task_id)}>{tr("查看事件","Inspect")}</Link>
            {canReview && h.cloud_requested_at && <button className="oq-btn" disabled={!h.member_active || !h.snapshot_sha256 || h.mirror!=="matched"}
              onClick={()=>launch({...cmd,action:"handoff_cloud",fingerprint:h.head_sha},tr("确认停止个人写入并创建新的 Orca 待审计划","Confirm personal writes stopped and create a new Orca plan for approval")+" · "+h.branch+" · "+h.head_sha)}>{tr("交回云端","Return to cloud")}</button>}
            {canReview && <button className="oq-btn" onClick={()=>launch({...cmd,action:"handoff_return"},tr("退回修改","Request changes"))}>{tr("退回修改","Request changes")}</button>}
            {active && <button className="oq-btn" onClick={()=>launch({...cmd,action:"handoff_end"},tr("终止交接，保持自动任务停止","End handoff and keep automation stopped"))}>{tr("终止交接","End handoff")}</button>}
          </div>
          {active && <form className="or-actions" onSubmit={e=>{
            e.preventDefault();
            const subject=String(new FormData(e.currentTarget).get("subject")||"").trim();
            if(subject)launch({...cmd,action:"handoff_reassign",subject},tr("改派后需重新核对","Reassign and reconcile")+" · "+subject);
          }}>
            <label>{tr("新接收人","New recipient")}<input name="subject" required maxLength={200} placeholder={tr("工作区成员标识","Workspace member ID")}/></label>
            <button className="oq-btn">{tr("改派交接","Reassign")}</button>
          </form>}
        </article>;
      })}
      {data?.routes?.map((r) => (
        <RouteControl key={r.id + ":" + r.revision} r={r} launch={launch} />
      ))}
      {data?.instances?.map((n) => (
        <form
          className="oq-panel oq-stack"
          key={n.instance_id + ":" + n.revision}
          onSubmit={(e) => {
            e.preventDefault();
            const f = new FormData(e.currentTarget);
            launch(
              {
                action: n.proposal ? "proposal_instance" : "instance",
                id: n.instance_id,
                limit: Number(f.get("slots")),
                paused: f.has("pause"),
                revision: n.revision,
              },
              (n.proposal ? tr("调整编码建议池","Update proposal pool") : tr("调整只读进程", "Update instance")) + " · " + n.node_id,
            );
          }}
        >
          <div className="oq-between">
            <strong>
              {n.proposal && tr("编码建议池 · ","Proposal pool · ")}{n.node_id} · {n.repository}
            </strong>
            <Tag tone={n.paused || n.draining ? "gold" : "green"}>
              {n.active} / {n.operator_limit || n.capacity} ·{" "}
              {n.paused ? tr("已暂停", "Paused") : n.draining ? tr("排空中", "Draining") : n.profile}
            </Tag>
          </div>
          <small>
            {n.instance_id} · {tr("心跳", "Heartbeat")} {new Date(n.heartbeat).toLocaleString(locale)}
          </small>
          <div className="or-actions">
            <label>
              {tr("并行上限", "Slots")}
              <input
                type="number"
                name="slots"
                required
                min="1"
                max={n.capacity}
                defaultValue={n.operator_limit || n.capacity}
              />{" "}
              / {n.capacity}
            </label>
            <label>
              <input type="checkbox" name="pause" defaultChecked={n.paused} />
              {tr("暂停新轮次", "Pause new turns")}
            </label>
            <button className="oq-btn">{n.proposal ? tr("应用建议池容量","Apply proposal capacity") : tr("应用容量", "Apply capacity")}</button>
          </div>
        </form>
      ))}
      {data?.proposals?.map((v)=>(
        <article key={v.attempt_id} className="oq-panel oq-stack">
          <div className="oq-between">
            <strong>{v.repository} #{v.origin_number} · {tr("编码建议","Patch proposal")}</strong>
            <Tag tone={v.state==="completed"?"green":"blue"}>{statusLabel(v.state,tr)}</Tag>
          </div>
          <small>{v.run_id} · {v.dispatch_id} · {new Date(v.created_at).toLocaleString(locale)}</small>
          <small>Thread · {v.thread_id || "—"}　Turn · {v.turn_id || "—"}</small>
          <Link href={events(v.task_id)}>{tr("查看事件","Inspect")}</Link>
        </article>
      ))}
      {data?.threads?.map((v) => (
        <article key={v.turn_id || v.id} className="oq-panel oq-stack">
          <div className="oq-between">
            <strong>
              {v.repository} #{v.origin_number} · {v.controller}
            </strong>
            <Tag tone={v.state === "running" ? "green" : "blue"}>{statusLabel(v.state, tr)}</Tag>
          </div>
          <div className="or-actions">
            <strong>{v.node_id}</strong>
            {v.capacity && (
              <span>
                {v.active} / {v.capacity}{" "}
                {v.paused
                  ? tr("暂停", "Paused")
                  : v.draining
                    ? tr("排空", "Draining")
                    : tr("活跃轮次", "Active turns")}
              </span>
            )}
            {v.heartbeat && (
              <small>
                {tr("心跳", "Heartbeat")} · {new Date(v.heartbeat).toLocaleString(locale)}
              </small>
            )}
          </div>
          <small>
            Thread · {v.thread_id || v.orca_session_id || "—"}　{v.purpose}{" "}
            {v.created_at && new Date(v.created_at).toLocaleString(locale)}
          </small>
          {v.instance_id && (
            <small>
              {tr("进程实例", "Instance")} · {v.instance_id}
            </small>
          )}
          <div className="or-actions">
            <Link href={task(v.task_id)}>{tr("任务与会话控制", "Task & session controls")}</Link>
            <Link href={events(v.task_id)}>{tr("查看事件", "Inspect")}</Link>
          </div>
        </article>
      ))}
      {(data?.routes?.length === 0 || (data?.threads?.length === 0 && !data.instances?.length)) && (
        <Empty>{tr("暂无记录", "No entries")}</Empty>
      )}
      {!!data?.blocks?.length && (
        <section className="oq-panel oq-stack">
          <h3>{tr("待处理的 Review 分组", "Blocked review groups")}</h3>
          {data.blocks.map((b) => (
            <div className="oq-between" key={b.run_id}>
              <div>
                <strong>
                  {b.repository} #{b.review_number} · {b.blocked} {tr("组", "groups")}
                </strong>
                <small>
                  {b.assignee_subject || tr("待派单", "Unassigned")} ·{" "}
                  {new Date(b.opened_at).toLocaleString(locale)}
                </small>
              </div>
              <Link href={"/" + encodeURIComponent(org) + "/reviews/" + b.run_id}>
                {tr("处理与复验", "Review & retry")} <ArrowRight />
              </Link>
            </div>
          ))}
        </section>
      )}
      {data?.usage && (
        <>
          <div className="or-stats">
            {[
              [tr("执行中", "Running"), data.usage.running, data.limits?.attempts],
              [tr("活跃 Thread", "Active threads"), data.usage.turns, data.limits?.turns],
              [tr("今日尝试 · UTC", "Attempts · UTC"), data.usage.today, data.limits?.daily],
              [tr("排队任务", "Queued"), data.backlog],
              [tr("待确认告警", "Unacknowledged"), data.unacknowledged],
              [tr("已确认未恢复", "Acknowledged"), data.open - data.unacknowledged],
            ].map(([name, num, limit]) => (
              <div key={name}>
                <small>{name}</small>
                <strong>
                  {num}
                  {!!limit && <small> / {limit}</small>}
                </strong>
              </div>
            ))}
          </div>
          <div className="or-split">
            <section className="oq-panel oq-stack">
              <h3>
                {tr("未恢复告警", "Open incidents")} · {data.open}
              </h3>
              {!data.alerts?.length && <Empty>{tr("当前页没有告警", "No incidents on this page")}</Empty>}
              {data.alerts?.map((a) => (
                <article className="or-row" key={a.fingerprint}>
                  <div>
                    <b>{a.kind === "delivery_stalled" && a.consumer_seen_at
                      ? tr("消息已消费，子单尚未创建", "Consumed, issue creation pending")
                      : a.kind === "delivery_stalled" && a.published_at
                      ? tr("已发布，等待领取或消费", "Published, waiting for claim or consumption")
                      : actions[a.kind] || a.kind}</b>
                    {a.item_id && <small>{a.item_id} · {tr("代次", "Generation")} {a.generation}</small>}
                    <small>
                      {a.repository || a.object_id}{a.review_number ? " #" + a.review_number : ""} · {new Date(a.since_at).toLocaleString(locale)}
                    </small>
                    {a.api_base_url && <small>{a.api_base_url} · {a.head_sha?.slice(0, 12)}</small>}
                  </div>
                  <div className="or-actions">
                    {a.review_number && <Link href={base + "delivery&incident=" + a.object_id}>{tr("定位投递", "Inspect delivery")}</Link>}
                    {a.kind.startsWith("bot_") && <Link href={taskURL(org,"")+"?view=bots"}>{tr("Bot 连接","Bot connections")}</Link>}
                    {a.task_id && <Link href={events(a.task_id)}>{tr("定位事件", "Inspect")}</Link>}
                    {(a.plan_id || a.kind === "item_failed") && (
                      <Link href={base + "plans" + (a.plan_id ? "&plan=" + a.plan_id : "")}>
                        {tr("查看计划", "Plans")}
                      </Link>
                    )}
                    {a.actor ? (
                      <Tag tone="gold">
                        {tr("已确认", "Acknowledged")} · {a.actor}
                      </Tag>
                    ) : (
                      <button
                        className="oq-btn"
                        onClick={() =>
                          launch(
                            { action: "ack", fingerprint: a.fingerprint },
                            tr("确认告警，保留故障状态", "Acknowledge without resolving"),
                          )
                        }
                      >
                        {tr("确认告警", "Acknowledge")}
                      </button>
                    )}
                  </div>
                </article>
              ))}
            </section>
            <Quota key={data.limits?.revision || 0} limits={data.limits} launch={launch} />
          </div>
        </>
      )}
      {data?.events && (
        <section className="oq-panel oq-stack">
          <div className="oq-between">
            <h3>{tr("事件时间线", "Event timeline")}</h3>
            {(query.has("task") || query.has("plan")) && (
              <Link href={base + "events"}>{tr("全部事件", "All events")}</Link>
            )}
          </div>
          {!data.events.length && <Empty>{tr("还没有状态变更记录", "No recorded transitions yet")}</Empty>}
          {data.events.map((e) => (
            <article key={e.seq} className="or-row">
              <div>
                <small>
                  {new Date(e.recorded_at).toLocaleString(locale)} · {statusLabel(e.kind, tr)} · #{e.seq}
                </small>
                <b>
                  {e.repository ? e.repository + " #" + e.origin_number : e.actor || e.object_id} ·{" "}
                  {statusLabel(e.state, tr)}
                </b>
                {e.personal_head && (
                  <small>
                    {e.personal_branch} · {e.personal_head} ·{" "}
                    {e.state === "matched"
                      ? tr("分支和基线已核对，仍需代码验收", "Head and base matched, code acceptance pending")
                      : e.state === "head_mismatch"
                        ? tr("镜像分支提交与回执不符", "Mirror head differs from the receipt")
                        : e.state === "base_mismatch" || e.state === "base_unknown"
                          ? tr("尚不能确认提交基线", "Cannot confirm the base")
                          : tr("个人回执，待独立验收", "Personal receipt, pending independent verification")}
                  </small>
                )}
                {e.code && <p>{actions[e.code] || e.code}</p>}
                {e.run_id && (
                  <small>{[e.node_name, e.run_id, e.dispatch_id].filter(Boolean).join(" · ")}</small>
                )}
                {e.lease_until && (
                  <small>
                    {tr("租约到期", "Lease expires")} · {new Date(e.lease_until).toLocaleString(locale)}
                  </small>
                )}
                {!!e.pull_request_number && <small>PR / MR #{e.pull_request_number}</small>}
                <small>{e.object_id}</small>
              </div>
              <div className="or-actions">
                {e.task_id && (
                  <>
                    <Link href={task(e.task_id)}>{tr("任务详情", "Task")}</Link>
                    {!query.has("task") && <Link href={events(e.task_id)}>{tr("仅此任务", "Filter")}</Link>}
                  </>
                )}
                {e.plan_id && <Link href={base + "plans&plan=" + e.plan_id}>{tr("依赖图", "Graph")}</Link>}
                {e.current_state === "execution_queued" &&
                  e.task_id &&
                  data.events?.find((x) => x.task_id === e.task_id) === e && (
                    <button
                      className="oq-btn"
                      onClick={() =>
                        launch(
                          { action: "requeue", id: e.task_id, revision: e.revision },
                          tr("重新投递已审批任务", "Requeue approved task"),
                        )
                      }
                    >
                      {tr("补投消息", "Requeue")}
                    </button>
                  )}
              </div>
            </article>
          ))}
        </section>
      )}
      {data?.plans?.map((p) => (
        <PlanControl key={p.id + ":" + p.revision} {...{ p, launch, events, base }} />
      ))}
      {data?.bindings?.map((b) => (
        <TrialControl key={b.id + ":" + b.revision + ":" + b.trial?.state} b={b} launch={launch} />
      ))}
      {(data?.plans?.length === 0 || data?.bindings?.length === 0) && (
        <Empty>{tr("当前页没有可管理的记录", "No records on this page")}</Empty>
      )}
      <div className="or-actions">
        {(before || offset > 0) && <Link href={"?view=runtime&" + latest}>{tr("回到最新", "Latest")}</Link>}
        {next && <Link href={"?view=runtime&" + older}>{tr("更早记录", "Older records")} →</Link>}
      </div>
    </>
  );
}

function Quota({ limits, launch }: { limits: Report["limits"]; launch: Launch }) {
  const tr = useCopy();
  return (
    <form
      className="oq-panel oq-stack"
      onSubmit={(e) => {
        e.preventDefault();
        const f = new FormData(e.currentTarget);
        launch(
          {
            action: "quota",
            revision: limits?.revision ?? 0,
            attempts: Number(f.get("attempts")),
            turns: Number(f.get("turns")),
            daily: Number(f.get("daily")),
            paused: f.has("pause"),
          },
          tr("更新工作区配额", "Update workspace limits"),
        );
      }}
    >
      <h3>{tr("工作区配额", "Workspace limits")}</h3>
      <small>
        {tr(
          "0 表示不另设上限。仅影响新领取的任务，现有任务继续执行。",
          "Zero leaves a limit unset. Running jobs continue.",
        )}
      </small>
      <label>
        {tr("执行并发", "Concurrent attempts")}
        <input
          type="number"
          name="attempts"
          min="0"
          max="32768"
          required
          defaultValue={limits?.attempts ?? 0}
        />
      </label>
      <label>
        {tr("分析 Thread 并发", "Concurrent analysis threads")}
        <input type="number" name="turns" min="0" max="32768" required defaultValue={limits?.turns ?? 0} />
      </label>
      <label>
        {tr("每日执行尝试", "Daily attempts")}
        <input type="number" name="daily" min="0" max="10000000" required defaultValue={limits?.daily ?? 0} />
      </label>
      <label>
        <input type="checkbox" name="pause" defaultChecked={limits?.paused} />
        {tr("暂停领取新任务", "Suspend new claims")}
      </label>
      <button className="oq-btn primary">{tr("保存配额", "Save limits")}</button>
    </form>
  );
}

function PlanControl({
  p,
  launch,
  events,
  base,
}: {
  p: Plan;
  launch: Launch;
  events: (id: string) => string;
  base: string;
}) {
  const tr = useCopy();
  const levels = new Map<string, number>();
  const byKey = new Map(p.items.map((i) => [i.item_key, i]));
  function depth(i: Item, visited = new Set<string>()): number {
    if (visited.has(i.item_key)) return 0;
    const cached = levels.get(i.item_key);
    if (cached !== undefined) return cached;
    const level = Math.max(
      0,
      ...i.dependencies.map((d) => {
        const parent = byKey.get(d);
        return parent ? 1 + depth(parent, new Set(visited).add(i.item_key)) : 0;
      }),
    );
    levels.set(i.item_key, level);
    return level;
  }
  const waves = Array.from(new Set(p.items.map((i) => depth(i)))).sort((a, b) => a - b);
  return (
    <section className="oq-panel oq-stack">
      <div className="oq-between">
        <h3>{p.title}</h3>
        <Tag tone={p.paused ? "gold" : "green"}>
          {p.paused ? tr("已暂停", "Paused") : tr("可调度", "Enabled")}
        </Tag>
      </div>
      <div className="or-stages">
        {waves.map((w) => (
          <div key={w}>
            <small>
              {tr("依赖层", "Layer")} {w + 1}
            </small>
            {p.items
              .filter((i) => depth(i) === w)
              .map((i) => (
                <article key={i.id} className="or-item">
                  <b>{i.item_key}</b>
                  <small>
                    {i.repository} {i.issue_number ? "#" + i.issue_number : ""}
                  </small>
                  <Tag
                    tone={i.error_code ? "red" : i.blockers.length ? "gold" : i.accepted ? "green" : "blue"}
                  >
                    {i.error_code
                      ? statusLabel(i.error_code, tr)
                      : i.accepted
                        ? tr("已验收", "Accepted")
                        : i.blockers.length
                          ? tr("等待依赖", "Blocked")
                          : statusLabel(i.state || i.issue_state || i.handling, tr)}
                  </Tag>
                  {i.dependencies.length > 0 && (
                    <small>
                      {tr("依赖", "Depends on")} · {i.dependencies.join(" / ")}
                    </small>
                  )}
                  {i.blockers.length > 0 && (
                    <strong>
                      {tr("待验收", "Pending")} · {i.blockers.join(" / ")}
                    </strong>
                  )}
                  {i.root_task_id && i.root_task_id !== i.agent_task_id && (
                    <Link href={events(i.root_task_id)}>{tr("原任务", "Original task")}</Link>
                  )}
                  {i.agent_task_id && (
                    <Link href={events(i.agent_task_id)}>
                      {tr("查看事件", "Inspect")} <ArrowRight />
                    </Link>
                  )}
                  {i.retryable && (
                    <button
                      className="oq-btn"
                      onClick={() =>
                        launch(
                          { action: "retry", plan: p.id, id: i.id },
                          tr("重试节点", "Retry item") + " · " + i.item_key,
                        )
                      }
                    >
                      {tr("重试节点", "Retry item")}
                    </button>
                  )}
                </article>
              ))}
          </div>
        ))}
      </div>
      <small>
        {tr(
          "依赖验收后即可进入下一步。暂停仅拦截新的编码领取，已派发的工作和 Issue 发布继续。",
          "Each item waits for its prerequisites. Pausing blocks new coding claims only.",
        )}
      </small>
      <form
        className="or-actions"
        onSubmit={(e) => {
          e.preventDefault();
          const f = new FormData(e.currentTarget);
          launch(
            {
              action: "control",
              id: p.id,
              revision: p.revision,
              limit: Number(f.get("limit")),
              paused: f.has("paused"),
            },
            tr("更新调度", "Update plan") + " · " + p.title,
          );
        }}
      >
        <label>
          {tr("执行并发", "Concurrency")}{" "}
          <input name="limit" type="number" min="1" max={p.approved} required defaultValue={p.slots} /> /{" "}
          {p.approved}
        </label>
        <label>
          <input name="paused" type="checkbox" defaultChecked={p.paused} />
          {tr("暂停新执行", "Pause claims")}
        </label>
        <button className="oq-btn">{tr("应用调度", "Apply schedule")}</button>
        <Link href={base + "events&plan=" + p.id}>{tr("计划事件", "History")}</Link>
      </form>
    </section>
  );
}

function TrialControl({ b, launch }: { b: Binding; launch: Launch }) {
  const tr = useCopy(),
    x = b.trial;
  return (
    <section className="oq-panel oq-stack">
      <div className="oq-between">
        <h3>
          {b.name} · v{b.version}
        </h3>
        <Tag tone="blue">{b.stage}</Tag>
      </div>
      <small>
        {[
          b.provider,
          b.api_base_url,
          b.repository || tr("工作区默认", "Default"),
          b.branch || "*",
          b.pattern,
          b.rule_key,
        ]
          .filter(Boolean)
          .join(" · ")}
      </small>
      {x && (
        <>
          <div className="or-stats">
            <div>
              <small>
                {tr("最近灰度", "Last trial")} · {statusLabel(x.state, tr)}
              </small>
              <strong>
                v{x.version} · {x.percent}%
              </strong>
            </div>
            <div>
              <small>{tr("基线通过 / 已完成", "Baseline passed / total")}</small>
              <strong>
                {x.base_passed} / {x.base_total}
              </strong>
            </div>
            <div>
              <small>{tr("候选通过 / 已完成", "Candidate passed / total")}</small>
              <strong>
                {x.passed} / {x.total}
                <small>
                  {tr("独立样本", "Distinct subjects")} {x.subjects} · {tr("在途", "Pending")} {x.pending}
                </small>
              </strong>
            </div>
          </div>
          <small>
            {tr(
              "至少 3 个独立候选任务全部通过，基线有结果且无在途样本后，由另一位管理员晋级。",
              "Require three distinct successful subjects, baseline data, no pending outcomes and independent approval.",
            )}
          </small>
        </>
      )}
      {x?.state === "active" ? (
        <div className="or-actions">
          <button
            className="oq-btn"
            onClick={() =>
              launch(
                { action: "stop", id: x.id },
                tr("停止灰度，新任务恢复基线", "Stop trial and restore baseline"),
              )
            }
          >
            {tr("停止灰度", "Stop trial")}
          </button>
          <button
            className="oq-btn primary"
            disabled={!(x.subjects >= 3 && x.base_total > 0 && x.pending === 0 && x.passed === x.total)}
            onClick={() =>
              launch(
                { action: "promote", id: x.id },
                tr("全量启用候选版本", "Promote candidate") + " v" + x.version,
              )
            }
          >
            {tr("全量启用", "Promote")}
          </button>
        </div>
      ) : b.candidates.length ? (
        <form
          className="or-actions"
          onSubmit={(e) => {
            e.preventDefault();
            const f = new FormData(e.currentTarget);
            launch(
              {
                action: "trial",
                id: b.id,
                revision: b.revision,
                candidate: String(f.get("candidate")),
                percent: Number(f.get("percent")),
              },
              tr("启动灰度", "Start trial") + " · " + b.name,
            );
          }}
        >
          <label>
            {tr("候选版本", "Candidate")}{" "}
            <select name="candidate">
              {b.candidates.map((c) => (
                <option key={c.id} value={c.id}>
                  v{c.version} · {c.checks} {tr("项检查", "checks")}
                </option>
              ))}
            </select>
          </label>
          <label>
            {tr("灰度比例", "Cohort")}{" "}
            <input name="percent" type="number" min="1" max="99" defaultValue="10" required /> %
          </label>
          <button className="oq-btn primary">{tr("启动灰度", "Start trial")}</button>
        </form>
      ) : (
        <small>
          {tr(
            "需要已发布的更高版本，并保留原检查项和关联参考文件。",
            "Publish a newer version with checks and the referenced file.",
          )}
        </small>
      )}
    </section>
  );
}

function RouteControl({ r, launch }: { r: Route; launch: Launch }) {
  const tr = useCopy();
  return (
    <form
      className="oq-panel oq-stack"
      onSubmit={(e) => {
        e.preventDefault();
        const f = new FormData(e.currentTarget);
        launch(
          {
            action: "routing",
            id: r.id,
            revision: r.revision,
            required: f.has("required"),
            scan: f.has("scan"),
            shadow: f.has("shadow"),
            notify: f.has("notify"),
            planner_domain: String(f.get("domain") || "").trim(),
          },
          tr("更新接入与路由", "Update routing") + " · " + r.repository,
        );
      }}
    >
      <div className="oq-between">
        <strong>{r.repository}</strong>
        <Tag tone="blue">
          {r.provider} · {r.mode}
        </Tag>
      </div>
      <small>{r.api_base_url}</small>
      <label>
        {tr("规划授权域", "Planning domain")}
        <input
          name="domain"
          defaultValue={r.planner_domain}
          maxLength={64}
          pattern="[a-zA-Z0-9][a-zA-Z0-9._\-]{0,63}"
          placeholder={tr("默认工作区域", "Workspace default")}
        />
      </label>
      <small>
        {tr("同一份计划只允许使用相同授权域的仓库。", "A plan may only use repositories in the same domain.")}
      </small>
      <div className="or-actions">
        {(["shadow", "scan", "required", "notify"] as const).map((key, i) => (
          <label key={key}>
            <input type="checkbox" name={key} defaultChecked={r[key]} />
            {
              [
                tr("影子观察", "Shadow intake"),
                tr("补偿扫描", "Reconcile"),
                tr("强制 Orca 路由", "Require Orca"),
                tr("按通知路由发送阻塞与故障提醒", "Route incident notices"),
              ][i]
            }
          </label>
        ))}
      </div>
      <small>
        {tr(
          "影子观察只记录命中。强制路由时，缺少可用 Orca 路由的任务保持排队。",
          "Shadow intake records only. Mandatory routing queues work until Orca is available.",
        )}
      </small>
      <div className="oq-between">
        <small>
          {tr("扫描页", "Page")} {r.page_index || 1} · {tr("连续失败", "Failures")} {r.failures || 0} ·{" "}
          {tr("上次成功", "Last success")} {r.last_success ? new Date(r.last_success).toLocaleString() : "—"}
        </small>
        <button className="oq-btn primary">{tr("保存路由", "Save routing")}</button>
      </div>
      {!!r.observed.length && (
        <details>
          <summary>{tr("最近选单记录", "Recent decisions")}</summary>
          {r.observed.map((o) => (
            <div className="oq-between" key={o.issue_number}>
              <span>
                #{o.issue_number} · {o.action} ·{" "}
                {o.assigned
                  ? tr("员工负责", "Assigned")
                  : o.selected
                    ? tr("命中", "Selected")
                    : tr("未选中", "Skipped")}{" "}
                {o.shadow ? tr("影子", "Shadow") : ""}
              </span>
              <small>{new Date(o.observed_at).toLocaleString()}</small>
            </div>
          ))}
        </details>
      )}
    </form>
  );
}
