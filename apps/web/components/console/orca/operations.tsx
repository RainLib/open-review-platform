"use client";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useContext, useState } from "react";
import {
  Bot,
  Building2,
  Users,
  Route,
  MessageSquareText,
  Server,
  ArrowRight,
  Boxes,
  Workflow,
  ShieldCheck,
  Activity,
  RefreshCw,
  Search,
  GitBranch,
  BookOpen,
  Inbox,
  Settings,
  Pause,
} from "lucide-react";
import type {
  WorkspaceDirectory,
  MemberData,
  NotificationData,
  AgentTaskData,
  PoolNode,
} from "@/lib/control-api";
import { taskURL } from "@/lib/agent-flow";
import { agentInstallationForPolicy } from "@/lib/agent-task-data";
import { formatTime } from "@/lib/format";
import { useUiLanguage } from "../ui-language-context";
import {
  Empty,
  Notice,
  Tag,
  taskName,
  useCopy,
  useRefresh,
  useAdmin,
  OrcaRole,
} from "./shared";
import { Identity, Routing, Callback } from "./messages";
import { Bots } from "./bots";
import { Runtime } from "./runtime";
import { PolicyForm } from "../agent-work-manager";

type Props = {
  org: string;
  view: string;
  directory?: WorkspaceDirectory;
  members?: MemberData;
  notifications?: NotificationData;
  nodes?: PoolNode[];
  data?: AgentTaskData;
};
export function Operations(props: Props) {
  const { org, view, directory, members, notifications, nodes, data } = props;
  const tr = useCopy(),
    root = taskURL(org, ""),
    href = (key: string) => root + "?view=" + key;
  const pages = [
    [
      "workspace",
      Building2,
      tr("工作区管理", "Workspaces"),
      tr(
        "管理组织归属、工作区权限和共享资源。",
        "Manage membership, access and resources.",
      ),
    ],
    [
      "people",
      Users,
      tr("成员与身份", "Members & identities"),
      tr(
        "核对工作区成员与个人私信应用的收件账号。",
        "Check membership and direct message recipients.",
      ),
    ],
    [
      "routes",
      Route,
      tr("消息路由", "Message routing"),
      tr(
        "按仓库和目标分支分发派单、催办与升级事件。",
        "Route assignments, reminders and escalations by repository and branch.",
      ),
    ],
    [
      "callback",
      MessageSquareText,
      tr("私信回复设置", "DM replies"),
      tr(
        "核对应用回调路径、命令范围和处理结果。",
        "Inspect callbacks, supported commands and receipts.",
      ),
    ],
    [
      "bots",
      Bot,
      tr("Bot 连接", "Bot connections"),
      tr(
        "管理代码平台身份、仓库事件和成员命令权限。",
        "Manage provider identities, repository events and member commands.",
      ),
    ],
    [
      "nodes",
      Server,
      tr("节点与容量", "Nodes & capacity"),
      tr(
        "按仓库查看节点并发与最新心跳。排空中的节点不再接收新任务。",
        "Monitor concurrency and heartbeats. Draining prevents new placements.",
      ),
    ],
    [
      "runtime",
      Activity,
      tr("运行中心", "Operations"),
      tr(
        "查看执行事件、跨仓依赖、灰度结果和工作区配额。",
        "Inspect execution events, dependencies, rollouts and workspace limits.",
      ),
    ],
    [
      "policy",
      Workflow,
      tr("Issue 自动分发", "Issue routing"),
      tr(
        "设置仓库准入和触发标签。执行仍受计划审批与节点容量约束。",
        "Configure repository admission. Approval and capacity checks still apply.",
      ),
    ],
  ] as const;
  const page = pages.find((x) => x[0] === view)!;
  const active = directory?.workspaces.find((w) => w.slug === org);
  const apps =
    notifications?.destinations.filter((x) => x.provider.endsWith("_dm")) || [];
  const operational = useAdmin() && notifications?.source === "live";
  return (
    <>
      <div className="oq-head">
        <div>
          <h1>{page[2]}</h1>
          <p>{page[3]}</p>
        </div>
        <Link className="oq-btn" href={root}>
          <Inbox />
          {tr("返回任务中心", "Task center")}
        </Link>
      </div>
      <nav className="oq-tabs">
        {pages.map(([k, I, l]) => (
          <Link
            key={k}
            href={href(k)}
            aria-current={k === view ? "page" : undefined}
          >
            <I />
            {l}
          </Link>
        ))}
      </nav>
      {view === "bots" && <Bots org={org} />}
      {view === "runtime" && <Runtime org={org} />}
      {view === "policy" && (
        <div className="oq-actions">
          <Link className="oq-btn primary" href={href("governance")}>
            <GitBranch />
            {tr("仓库策略", "Repository policies")}
          </Link>
          <Link className="oq-btn" href={href("governance") + "&tab=skills"}>
            <Boxes />
            {tr("Skills 中心", "Skills")}
          </Link>
          <Link className="oq-btn" href={href("governance") + "&tab=preview"}>
            <Search />
            {tr("匹配预览", "Match preview")}
          </Link>
        </div>
      )}
      {view === "workspace" && (
        <div className="oq-grid oq-workspace">
          <section className="oq-panel oq-stack">
            <h3>
              <Building2 />
              {tr("你的工作区", "Your workspaces")}
            </h3>
            {directory?.workspaces.map((w) => (
              <Link
                key={w.slug}
                className="oq-tile"
                aria-current={w.slug === org ? "page" : undefined}
                href={
                  w.initialization.status === "ready"
                    ? taskURL(w.slug, "") + "?view=workspace"
                    : "/setup?" +
                      new URLSearchParams({
                        tenant: w.slug,
                        next: taskURL(w.slug, ""),
                      })
                }
              >
                <Boxes />
                <span>
                  <strong>{w.name}</strong>
                  <small>
                    {w.role} ·{" "}
                    {w.initialization.status === "ready"
                      ? w.slug
                      : tr("待初始化", "Setup required")}
                  </small>
                </span>
                <ArrowRight />
              </Link>
            ))}
            {!active && (
              <Notice>
                {tr("工作区列表暂不可用", "Workspace list unavailable")}
              </Notice>
            )}
            <Link className="oq-btn" href="/workspaces/new">
              {tr("创建工作区", "New workspace")}
            </Link>
            <hr />
            <h3>
              <ShieldCheck />
              {tr("组织隔离", "Workspace isolation")}
            </h3>
            <p>
              {tr(
                "切换工作区后，重新核对成员、应用和仓库权限。",
                "Membership, applications and repositories are checked for each workspace.",
              )}
            </p>
          </section>
          <section className="oq-panel oq-stack">
            <div className="oq-between">
              <h2>{active?.name || org}</h2>
              <code>{org}</code>
            </div>
            <hr />
            <h3>{tr("资源与权限", "Resources")}</h3>
            <div className="oq-tiles">
              {(
                [
                  [
                    Users,
                    "people",
                    members?.source === "live"
                      ? members.members.filter((m) => m.active).length
                      : "—",
                    tr("有效成员", "Active members"),
                  ],
                  [
                    GitBranch,
                    "policy",
                    data?.availability.policies ? data.policies.length : "—",
                    tr("仓库策略", "Repository policies"),
                  ],
                  [
                    Server,
                    "nodes",
                    nodes?.length ?? "—",
                    tr("节点绑定", "Node bindings"),
                  ],
                  [
                    MessageSquareText,
                    "routes",
                    operational ? apps.length : "—",
                    tr("私信应用", "DM apps"),
                  ],
                ] as const
              ).map(([I, k, n, label]) => (
                <Link className="oq-tile" key={k} href={href(k)}>
                  <I />
                  <span>
                    <strong>{n}</strong>
                    <small>{label}</small>
                  </span>
                  <ArrowRight />
                </Link>
              ))}
            </div>
            <hr />
            <h3>{tr("工作区规则", "Workspace settings")}</h3>
            <Link
              className="oq-tile"
              href={`/${encodeURIComponent(org)}/rules/bindings`}
            >
              <BookOpen />
              {tr("仓库审查规则绑定", "Repository review bindings")}
              <ArrowRight />
            </Link>
            <Link className="oq-tile" href={`/${org}/settings/approvals`}>
              <ShieldCheck />
              {tr("独立审批与权限", "Approval policy")}
              <ArrowRight />
            </Link>
            <Link className="oq-tile" href={`/${org}/connect`}>
              <Settings />
              {tr("代码平台与仓库范围", "Connections & repository scope")}
              <ArrowRight />
            </Link>
          </section>
        </div>
      )}
      {view === "nodes" && <Nodes {...props} />}
      {view === "policy" && data && (
        <Policy org={org} data={data} nodes={nodes} />
      )}
      {["people", "routes", "callback"].includes(view) && !operational && (
        <Notice>
          {tr(
            "通知配置不可用，请检查管理权限和控制面连接。",
            "Notification data unavailable. Check admin access and connection.",
          )}
        </Notice>
      )}
      {view === "people" && (
        <Identity org={org} members={members} apps={operational ? apps : []} />
      )}
      {view === "routes" && operational && notifications && (
        <Routing org={org} notifications={notifications} />
      )}
      {view === "callback" && operational && <Callback org={org} apps={apps} />}
    </>
  );
}

function Nodes({ org, nodes, data }: Props) {
  const tr = useCopy(),
    lang = useUiLanguage(),
    router = useRouter(),
    [selected, select] = useState(""),
    [search, setSearch] = useState(""),
    [filter, setFilter] = useState(""),
    [busy, setBusy] = useState(false),
    [notice, setNotice] = useState("");
  useRefresh(!!nodes);
  const key = (n: PoolNode) =>
    JSON.stringify([n.policy, n.installation, n.node, n.run]);
  const visible =
    nodes?.filter(
      (n) =>
        (!filter || n.state === filter) &&
        [n.node, n.run, n.repository].some((v) =>
          v.toLowerCase().includes(search.trim().toLowerCase()),
        ),
    ) || [];
  const n = visible.find((n) => key(n) === selected) || visible[0];
  const tasks = data?.tasks.filter(
    (t) =>
      n &&
      t.installation_id === n.installation &&
      t.repository === n.repository &&
      t.flow?.node === n.node &&
      t.state === "executing",
  );
  async function command(node: PoolNode, action: string) {
    if (
      !confirm(
        tr("确认提交节点操作？", "Submit node command?") +
          " " +
          node.repository +
          " / " +
          node.node +
          " / " +
          node.run +
          " · " +
          action,
      )
    )
      return;
    setBusy(true);
    try {
      const { policy, installation, node: name, run } = node;
      const response = await fetch(
        `/api/tenants/${encodeURIComponent(org)}/orca-nodes`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            policy,
            installation,
            node: name,
            run,
            action,
          }),
        },
      );
      if (!response.ok) throw Error();
      setNotice(
        tr("请求已排队，等待执行主机确认。", "Queued. Waiting for the host."),
      );
    } catch {
      setNotice(
        tr(
          "未能提交，请核对最新节点状态与运行编号。",
          "Not submitted. Check the current node and Run.",
        ),
      );
    } finally {
      setBusy(false);
      router.refresh();
    }
  }
  const fresh = visible.filter((n) => n.state !== "stale");
  const stateNames: Record<string, string> = {
    ready: tr("可接单", "Ready"),
    thread_limit: tr("会话已满", "Thread limit"),
    waiting_limit: tr("等待答复已满", "Waiting limit"),
    test_limit: tr("测试槽已满", "Test limit"),
    resource_limit: tr("资源不足", "Resource limit"),
    rate_limit: tr("达到请求上限", "Rate limit"),
    account_full: tr("账号并发已满", "Account limit"),
    full: tr("并发已满", "Full"),
    budget: tr("预算不足", "Budget limit"),
    stale: tr("报告已过期", "Stale report"),
    metrics_missing: tr("缺少指标", "Missing metrics"),
    model_unavailable: tr("模型不可用", "Model unavailable"),
    paused: tr("已暂停", "Paused"),
    draining: tr("排空中", "Draining"),
    offline: tr("离线", "Offline"),
  };
  return (
    <div className="oq-stack">
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>
            <Activity />
            {tr("调度容量", "Scheduling capacity")}
          </h3>
          <Link className="oq-btn" href={taskURL(org, "") + "?view=runtime"}>
            {tr("运行中心", "Operations")}
            <ArrowRight />
          </Link>
          <button className="oq-btn" onClick={() => router.refresh()}>
            <RefreshCw />
            {tr("刷新", "Refresh")}
          </button>
        </div>
        {nodes ? (
          <div className="oq-stats">
            {[
              tr("可调度绑定", "Ready bindings"),
              tr("并发占用", "Occupied slots"),
              tr("排空中", "Draining"),
              tr("过期报告", "Stale reports"),
            ].map((v, i) => (
              <div key={v}>
                <small>{v}</small>
                <h2>
                  {
                    [
                      fresh.filter((n) => n.state === "ready").length,
                      fresh.reduce((a, n) => a + n.active, 0) +
                        " / " +
                        fresh.reduce(
                          (a, n) => a + (n.effective_capacity ?? n.capacity),
                          0,
                        ),
                      fresh.filter((n) => n.state === "draining").length,
                      visible.length - fresh.length,
                    ][i]
                  }
                </h2>
              </div>
            ))}
          </div>
        ) : (
          <Notice>
            {tr(
              "需要管理员权限和节点报告服务。",
              "Admin role and pool reports required.",
            )}
          </Notice>
        )}
      </section>
      {fresh.length > 0 && (
        <section className="oq-panel oq-stack">
          <h3>
            <Activity />
            {tr("节点并发占用", "Concurrency by node")}
          </h3>
          <div className="oq-capacity">
            {fresh.map((x) => (
              <button
                key={key(x)}
                onClick={() => select(key(x))}
                className="oq-usage"
                aria-current={x === n ? "true" : undefined}
                title={x.repository + " / " + x.run}
              >
                <small>
                  {x.node} · {x.active} / {x.effective_capacity ?? x.capacity}
                </small>
                <progress
                  max={x.effective_capacity || x.capacity || 1}
                  value={x.active}
                />
              </button>
            ))}
          </div>
        </section>
      )}
      {notice && <Notice>{notice}</Notice>}
      <div className="oq-grid">
        <section className="oq-panel oq-stack">
          <div className="oq-filters expanded">
            <label>
              <Search />
              <input
                placeholder={tr(
                  "搜索节点、运行编号或仓库",
                  "Node, Run or repository",
                )}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
            </label>
            <select
              aria-label={tr("节点状态", "Node state")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            >
              <option value="">{tr("全部状态", "All states")}</option>
              {[...new Set(nodes?.map((x) => x.state))].map((s) => (
                <option key={s} value={s}>
                  {stateNames[s] ?? s}
                </option>
              ))}
            </select>
          </div>
          {!visible.length && (
            <Empty>
              {tr("暂无匹配的节点报告", "No matching node reports")}
            </Empty>
          )}
          {visible.map((x) => (
            <button
              className="oq-tile"
              key={key(x)}
              onClick={() => select(key(x))}
              aria-current={x === n ? "true" : undefined}
            >
              <Server />
              <span>
                <b>{x.node}</b>
                <small>
                  {x.repository} · {x.run}
                </small>
              </span>
              <Tag tone={x.state === "ready" ? "green" : "gold"}>
                {stateNames[x.state] ?? x.state}
              </Tag>
              <span>
                {x.active} / {x.effective_capacity ?? x.capacity}
                <progress
                  value={x.active}
                  max={x.effective_capacity || x.capacity || 1}
                />
              </span>
            </button>
          ))}
        </section>
        {n && (
          <section className="oq-panel oq-sheet">
            <h2>{n.node}</h2>
            <dl className="oq-dl oq-node-metrics">
              <dt>Run</dt>
              <dd>{n.run}</dd>
              <dt>{tr("当前上限 / 配置上限", "Current / configured limit")}</dt>
              <dd>
                {n.state === "stale"
                  ? "—"
                  : (n.effective_capacity ?? n.capacity)}{" "}
                / {n.capacity}
              </dd>
              {n.state !== "stale" && (
                <>
                  <dt>
                    {tr("进程 / 已加载 Thread", "Processes / loaded threads")}
                  </dt>
                  <dd>
                    {n.processes ?? "—"} / {n.threads ?? "—"}
                  </dd>
                  <dt>{tr("等待答复 / 测试中", "Waiting / testing")}</dt>
                  <dd>
                    {n.waiting ?? "—"} / {n.tests ?? "—"}
                  </dd>
                  <dt>{tr("每分钟请求", "Requests per minute")}</dt>
                  <dd>{n.rpm ?? "—"}</dd>
                  <dt>{tr("资源压力", "Resource pressure")}</dt>
                  <dd>{n.pressure == null ? "—" : n.pressure + "%"}</dd>
                </>
              )}
              <dt>CPU</dt>
              <dd>
                {n.state === "stale" || n.cpu == null ? "—" : n.cpu + "%"}
              </dd>
              <dt>{tr("心跳", "Heartbeat")}</dt>
              <dd>{formatTime(n.heartbeat, lang)}</dd>
            </dl>
            <h3>{tr("本批执行任务", "Active tasks in batch")}</h3>
            {tasks?.map((t) => (
              <Link
                key={t.id}
                className="oq-tile"
                href={taskURL(org, "", undefined, t.id) + "&view=trace"}
              >
                #{t.origin_number} {taskName(t)}
                <ArrowRight />
              </Link>
            ))}
            {!tasks?.length && <small>—</small>}
            {n.pending ? (
              <Notice>
                {tr("待应用", "Pending")} ·{" "}
                {n.pending === "drain"
                  ? tr("排空节点", "Drain")
                  : tr("暂停", "Pause")}
              </Notice>
            ) : (
              <div className="oq-actions">
                {["pause", "drain"].map((action) => (
                  <button
                    className="oq-btn"
                    key={action}
                    onClick={() => command(n, action)}
                    disabled={
                      busy ||
                      !n.run ||
                      ["stale", "offline", "paused", "draining"].includes(
                        n.state,
                      )
                    }
                  >
                    <Pause />
                    {action === "drain"
                      ? tr("排空节点", "Drain")
                      : tr("暂停", "Pause")}
                  </button>
                ))}
              </div>
            )}
          </section>
        )}
      </div>
    </div>
  );
}

function Policy({
  org,
  data,
  nodes,
}: {
  org: string;
  data: AgentTaskData;
  nodes?: PoolNode[];
}) {
  const tr = useCopy(),
    router = useRouter(),
    [id, setId] = useState(""),
    [label, setLabel] = useState(""),
    [saved, setSaved] = useState(false);
  const p = data.policies.find((p) => p.id === id) || data.policies[0];
  const installed = p && agentInstallationForPolicy(p, data.installations);
  const owner = useContext(OrcaRole) === "owner";
  const live =
    useAdmin() && (data.source === "live" || data.source === "partial");
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <h3>
          <Workflow />
          {tr("仓库准入、风险与合并", "Admission, risk and merging")}
        </h3>
        {!live && (
          <Notice>
            {tr(
              "只读预览。需要工作区管理员权限和有效连接才能保存。",
              "Read-only. Saving requires administrator access and a live connection.",
            )}
          </Notice>
        )}
        {!data.availability.policies || !data.availability.installations ? (
          <Notice>
            {tr(
              "缺少策略或安装数据，无法保存。",
              "Missing policy or installation data.",
            )}
          </Notice>
        ) : !data.installations.length ? (
          <Link href={`/${org}/connect`}>
            {tr("请先连接代码平台", "Connect provider first")}
          </Link>
        ) : (
          <PolicyForm
            owner={owner}
            org={org}
            disabled={!live}
            installations={data.installations}
            policies={data.policies}
            onSaved={() => {
              setSaved(true);
              router.refresh();
            }}
          />
        )}
        {saved && <Notice>{tr("已保存仓库策略", "Policy saved")}</Notice>}
      </section>
      <section className="oq-panel oq-sheet">
        <h3>
          <ShieldCheck />
          {tr("已保存规则匹配预览", "Saved rule preview")}
        </h3>
        {!p ? (
          <Empty>{tr("暂无策略", "No saved policies")}</Empty>
        ) : (
          <>
            <select
              aria-label={tr("仓库策略", "Repository policy")}
              value={p.id}
              onChange={(e) => {
                setId(e.target.value);
                setLabel("");
              }}
            >
              {data.policies.map((p) => (
                <option value={p.id} key={p.id}>
                  {p.provider} · {p.repository}
                </option>
              ))}
            </select>
            <code>
              {p.api_base_url} · v{p.revision}
            </code>
            <label>
              Issue Label
              <input
                className="oq-input"
                value={label}
                placeholder={p.auto_admission_label}
                onChange={(e) => setLabel(e.target.value)}
              />
            </label>
            {(
              [
                [tr("已验证仓库连接", "Verified connection"), !!installed],
                [
                  tr("已启用标签准入", "Label admission enabled"),
                  p.mode === "manual" && p.auto_admission_enabled,
                ],
                [
                  tr("触发标签匹配", "Matching trigger label"),
                  !!label.trim() &&
                    label.trim().toLowerCase() ===
                      p.auto_admission_label.trim().toLowerCase(),
                ],
              ] as const
            ).map(([name, pass]) => (
              <div className="oq-between" key={name}>
                {name}
                <Tag tone={pass ? "green" : "gold"}>
                  {pass ? tr("通过", "Pass") : tr("未满足", "Not met")}
                </Tag>
              </div>
            ))}
            <hr />
            <small>
              {tr(
                "仅核对已保存的准入条件，不创建任务。实际分配以 Orca 调度结果为准。",
                "Checks saved admission criteria only. No task starts.",
              )}
            </small>
            {nodes
              ?.filter((n) => n.policy === p.id)
              .map((n) => (
                <code key={n.node}>
                  {n.node} · {n.run} · {n.state}
                </code>
              ))}
          </>
        )}
        <Link className="oq-btn" href={taskURL(org, "") + "?view=nodes"}>
          {tr("查看执行节点", "View nodes")}
          <ArrowRight />
        </Link>
        <hr />
        <h3>
          <BookOpen />
          {tr("PR / MR 审查规则", "PR / MR review rules")}
        </h3>
        <small>
          {tr(
            "在规则库发布版本，再按仓库和目标分支绑定。审查规则与 Issue 分发条件分别生效。",
            "Publish a rule set, then bind it by repository and target branch. Review rules apply independently of Issue routing.",
          )}
        </small>
        <nav
          className="oq-actions"
          aria-label={tr("审查策略", "Review policies")}
        >
          {[
            ["rules", tr("规则库", "Rule library")],
            ["rules/bindings", tr("仓库绑定", "Bindings")],
            ["rules/test-lab", tr("规则测试", "Test lab")],
            ["review-config/general", tr("审查配置", "Review settings")],
          ].map(([path, label]) => (
            <Link
              key={path}
              className="oq-btn"
              href={`/${encodeURIComponent(org)}/${path}`}
            >
              {label}
            </Link>
          ))}
        </nav>
      </section>
    </div>
  );
}
