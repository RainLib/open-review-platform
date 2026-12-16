"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import {
  Bot,
  GitBranch,
  RefreshCw,
  Webhook,
  Users,
  Network,
  ArrowUpRight,
} from "lucide-react";
import { useAdmin, useCopy, Tag, Empty } from "./shared";
import "./bots.css";

type Profile = {
  id: string;
  login: string;
  repository: string;
  external: string;
  api: string;
  provider: string;
};
type Policy = { issues: boolean; reviews: boolean; commands: string[] };
type Connection = Profile & {
  revision: number;
  generation: number;
  enabled: boolean;
  policy: Policy;
  result: string;
  hook: number;
  pending_policy?: boolean;
  queue_depth?: number;
  queue_failed?: number;
  received_at?: string;
  checked_at?: string;
  members: { subject: string; actor: string }[];
  deliveries: {
    delivery: string;
    outcome: string;
    reason?: string;
    attempts: number;
    task_id?: string;
    run_id?: string;
    event: string;
    command: string;
    result: number;
    received_at: string;
  }[];
  tasks: {
    id: string;
    origin_number: number;
    state: string;
    requested_by: string;
    run?: string;
    employee?: string;
    head?: string;
    mirror?: string;
    transfer?: string;
    checked?: string;
  }[];
};
type Data = {
  available: Profile[];
  commands: string[];
  report: { connections: Connection[] };
};
type Change = {
  action: string;
  policy?: Policy;
  actor?: string;
  subject?: string;
};

export function Bots({ org }: { org: string }) {
  const tr = useCopy(),
    admin = useAdmin(),
    [data, setData] = useState<Data>(),
    [selected, select] = useState(""),
    [delivery, filterDelivery] = useState(""),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState("");
  const [change, confirm] = useState<Change>(),
    modal = useRef<HTMLDialogElement>(null);
  const locale = tr("zh-CN", "en-US");
  const date = (d?: string) =>
    d ? new Date(d).toLocaleString(locale, { hour12: false }) : "—";
  const endpoint = "/api/tenants/" + encodeURIComponent(org) + "/bots";
  const refresh = useCallback(
    async (signal?: AbortSignal) => {
      try {
        const r = await fetch(endpoint + (delivery ? "?delivery=" + encodeURIComponent(delivery) : ""), { cache: "no-store", signal });
        if (!r.ok) throw Error();
        const result: Data = await r.json();
        if (!signal?.aborted) {
          setData(result);
          setMessage("");
        }
      } catch {
        if (!signal?.aborted) {
          setData(undefined);
          setMessage("failed");
        }
      }
    },
    [endpoint, delivery],
  );
  useEffect(() => {
    const c = new AbortController();
    if (admin) void Promise.resolve().then(() => refresh(c.signal));
    return () => c.abort();
  }, [refresh, admin]);
  useEffect(() => {
    if (change) modal.current?.showModal();
    else modal.current?.close();
  }, [change]);
  const outcomes: Record<string,string> = {
    accepted: tr("已受理", "Accepted"),
    rejected: tr("已拒绝", "Rejected"),
    failed: tr("失败", "Failed"),
    duplicate: tr("重复投递", "Duplicate"),
    ignored: tr("已忽略", "Ignored"),
    deferred: tr("等待处理", "Deferred"),
  };
  const mirrors: Record<string,string> = {
    stale: tr("核对已过期","Verification expired"),
    matched: tr("分支和基线已核对，待代码验收", "Head and base matched, review pending"),
    head_mismatch: tr("分支提交不符", "Branch head mismatch"),
    base_mismatch: tr("提交未继承基线", "Base mismatch"),
    base_unknown: tr("未确定基线", "Unknown base"),
  };
  const labels: Record<string, string> = {
    connect: tr("连接仓库", "Connect repository"),
    policy: tr("保存策略", "Save policy"),
    enable: tr("重新启用", "Enable"),
    disable: tr("停用连接", "Disable"),
    rotate: tr("轮换 Webhook 密钥", "Rotate webhook secret"),
    sync: tr("重新检查", "Reconcile"),
    map: tr("绑定成员", "Link member"),
    unmap: tr("解除绑定", "Unlink"),
    ready: tr("运行正常", "Healthy"),
    pending: tr("等待同步", "Pending"),
    offline: tr("心跳超时", "Offline"),
    identity_failed: tr("身份校验失败", "Identity failed"),
    hook_failed: tr("Webhook 异常", "Webhook error"),
    disabled: tr("已停用", "Disabled"),
    new: tr("可接入", "Available"),
  };
  if (!admin)
    return (
      <Empty>
        {tr("仅工作区管理员可管理连接。", "Workspace administrators only.")}
      </Empty>
    );
  const rows = data?.report.connections ?? [];
  const profiles = [
    ...rows,
    ...(data?.available ?? []).filter((p) => !rows.some((c) => c.id === p.id)),
  ];
  const p = profiles.find((x) => x.id === selected) ?? profiles[0];
  const c = rows.find((x) => x.id === p?.id);
  const policy = c?.policy ?? {
    issues: false,
    reviews: false,
    commands: ["review", "status", "help"],
  };
  const configured = data?.available.some((x) => x.id === p?.id);
  const status = (x?: Connection) => {
    const state = x?.result ?? "new";
    return (
      <Tag
        tone={
          state === "ready"
            ? "green"
            : state.endsWith("failed") || state === "offline"
              ? "red"
              : state === "pending"
                ? "gold"
                : "blue"
        }
      >
        {labels[state] ?? state}
      </Tag>
    );
  };
  const root = "/" + encodeURIComponent(org) + "/agent-work";
  async function save(reason: string) {
    if (!p || !change || busy || !reason.trim()) return;
    setBusy(true);
    try {
      const r = await fetch(endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          ...change,
          id: p.id,
          revision: c?.revision ?? 0,
          reason,
        }),
      });
      if (!r.ok) {
        setMessage(r.status === 409 ? "conflict" : "failed");
        return;
      }
      select(p.id);
      await refresh();
    } catch {
      setMessage("failed");
    } finally {
      setBusy(false);
      confirm(undefined);
    }
  }
  return (
    <section className="ob-center oq-stack">
      <div className="ob-line">
        <h2>
          {tr("代码平台", "Code providers")} · {profiles.length}
        </h2>
        <button
          className="oq-btn"
          disabled={busy}
          onClick={() => void refresh()}
        >
          <RefreshCw />
          {tr("刷新状态", "Refresh")}
        </button>
      </div>
      {message && (
        <p role="alert">
          {message === "conflict"
            ? tr(
                "连接已变更或成员已绑定，请刷新后重试。",
                "Connection changed or member already linked. Refresh to retry.",
              )
            : tr(
                "读取或保存失败，请检查连接目录和权限。",
                "Cannot load or save. Check the catalog and permissions.",
              )}
        </p>
      )}
      {!data && !message && (
        <p>{tr("正在加载连接…", "Loading connections…")}</p>
      )}
      {data && !p && (
        <Empty>
          {tr(
            "尚无可接入仓库。请先在连接器目录中登记工作区和项目。",
            "No authorized repositories. Register this workspace and project in the connector catalog first.",
          )}
        </Empty>
      )}
      {p && data && (
        <div className="ob-layout">
          <aside className="oq-panel ob-list">
            {profiles.map((x) => (
              <button
                key={x.id}
                aria-pressed={p.id === x.id}
                onClick={() => {
                  select(x.id);
                  setMessage("");
                }}
              >
                <span className="ob-line">
                  <strong>
                    {x.provider === "github" ? "GitHub" : "GitLab"}
                  </strong>
                  {status(rows.find((a) => a.id === x.id))}
                </span>
                <b>{x.repository}</b>
                <small>{x.api}</small>
              </button>
            ))}
          </aside>
          <div className="oq-stack" key={p.id + "." + (c?.revision ?? 0)}>
            <section className="oq-panel oq-stack">
              <div className="ob-line">
                <h2>
                  <Bot />
                  {p.login}
                </h2>
                {status(c)}
              </div>
              <div>
                <b>{p.repository}</b> · {p.api}
                <small>
                  {tr("平台项目或安装", "Project or installation")} #
                  {p.external} · {p.id}
                </small>
              </div>
              {!configured && (
                <p role="alert">
                  {tr(
                    "授权目录中已找不到此连接。",
                    "This connection is missing from the catalog.",
                  )}
                </p>
              )}
              {c && (
                <>
                  <div className="ob-stats">
                    <div>
                      <small>Webhook</small> {c.hook ? "#" + c.hook : "—"} · v
                      {c.generation}
                    </div>
                    <div>
                      <small>{tr("连接器检查", "Checked")}</small>
                      {date(c.checked_at)}
                    </div>
                    <div>
                      <small>{tr("最近事件", "Latest event")}</small>
                      {date(c.received_at)}
                    </div>
                    <div>
                      <small>{tr("待重投 / 隔离", "Queued / quarantined")}</small>
                      {c.queue_depth ?? 0} / {c.queue_failed ?? 0}
                    </div>
                    {c.pending_policy && <b>{tr("等待同步订阅", "Subscription sync pending")}</b>}
                  </div>
                  <div className="ob-buttons">
                    {(c.enabled
                      ? ["sync", "rotate", "disable"]
                      : ["enable"]
                    ).map((action) => (
                      <button
                        className="oq-btn"
                        key={action}
                        disabled={!configured && action !== "disable"}
                        onClick={() => confirm({ action })}
                      >
                        {labels[action]}
                      </button>
                    ))}
                  </div>
                </>
              )}
            </section>
            {configured && (!c || c.enabled) && (
              <form
                className="oq-panel oq-stack"
                onSubmit={(e) => {
                  e.preventDefault();
                  const f = new FormData(e.currentTarget);
                  const next = {
                    issues: f.has("issues"),
                    reviews: f.has("reviews"),
                    commands: f.getAll("commands").map(String),
                  };
                  if (!next.issues && !next.reviews && !next.commands.length) {
                    setMessage("failed");
                    return;
                  }
                  confirm({ action: c ? "policy" : "connect", policy: next });
                }}
              >
                <h3>
                  <Webhook />
                  {tr("事件与触发规则", "Events and triggers")}
                </h3>
                <div className="ob-buttons">
                  <label>
                    <input
                      name="issues"
                      type="checkbox"
                      defaultChecked={policy.issues}
                    />
                    {tr("Issue 事件", "Issue events")}
                  </label>
                  <label>
                    <input
                      name="reviews"
                      type="checkbox"
                      defaultChecked={policy.reviews}
                    />
                    {tr("PR / MR 自动审查", "Automatic PR / MR reviews")}
                  </label>
                  <Link href={root + "?view=policy"}>
                    {tr("Issue 分发条件", "Issue routing")} ↗
                  </Link>
                </div>
                <div>
                  <b>@openreview</b>
                  <small>
                    {tr(
                      "仅允许勾选的命令。执行仍需成员映射、仓库授权和审批。",
                      "Only selected commands are accepted. Member mapping, repository permissions and approvals still apply.",
                    )}
                  </small>
                </div>
                <div className="ob-commands">
                  {data.commands.map((k) => (
                    <label key={k}>
                      <input
                        type="checkbox"
                        name="commands"
                        value={k}
                        defaultChecked={policy.commands.includes(k)}
                      />
                      <span>{k}
                        <small>
                          {["help","status","cancel"].includes(k) ? "Issue · PR/MR"
                            : ["review","retry","explain","revise"].includes(k) ? "PR/MR" : "Issue"}
                          {["approve","takeover","answer","followup","analyze"].includes(k) && tr(" · 管理员", " · Admin")}
                        </small>
                      </span>
                    </label>
                  ))}
                </div>
                <div>
                  <button className="oq-btn primary">
                    {labels[c ? "policy" : "connect"]}
                  </button>
                </div>
              </form>
            )}
            {c && (
              <>
                <section className="oq-panel oq-stack">
                  <h3>
                    <Users />
                    {tr("本仓库成员映射", "Repository member mapping")}
                  </h3>
                  {c.members.map((m) => (
                    <div className="ob-line" key={m.actor}>
                      <b>
                        #{m.actor} → {m.subject}
                      </b>
                      <button
                        className="oq-btn"
                        onClick={() => confirm({ action: "unmap", ...m })}
                      >
                        {labels.unmap}
                      </button>
                    </div>
                  ))}
                  {c.enabled && configured && (
                    <form
                      className="ob-buttons"
                      onSubmit={(e) => {
                        e.preventDefault();
                        const f = new FormData(e.currentTarget);
                        confirm({
                          action: "map",
                          actor: String(f.get("actor")),
                          subject: String(f.get("subject")).trim(),
                        });
                      }}
                    >
                      <input
                        name="actor"
                        required
                        pattern="[1-9][0-9]*"
                        placeholder={tr("平台用户数字 ID", "Provider user ID")}
                        aria-label={tr("平台用户数字 ID", "Provider user ID")}
                      />
                      <input
                        name="subject"
                        required
                        placeholder={tr("工作区成员标识", "Member subject")}
                        aria-label={tr("工作区成员标识", "Member subject")}
                      />
                      <button className="oq-btn">{labels.map}</button>
                    </form>
                  )}
                </section>
                <section className="oq-panel oq-stack">
                  <h3>
                    <Network />
                    {tr("云端与个人任务", "Cloud and personal tasks")}
                  </h3>
                  {!c.tasks.length && (
                    <small>{tr("尚无关联任务", "No linked tasks yet")}</small>
                  )}
                  {c.tasks.map((t) => (
                    <div key={t.id} className="ob-line">
                      <div>
                        <Link href={root + "?task=" + t.id}>
                          #{t.origin_number} ·{" "}
                          {t.transfer==="accepted" ? tr("已验收归档","Accepted") : t.employee
                            ? tr("已转交个人", "Handed over")
                            : t.state === "completed"
                              ? tr("已完成", "Completed")
                              : t.state}
                        </Link>
                        <small>
                          {tr("发起人", "Requested by")} {t.requested_by}{" "}
                          {t.run && " · Orca " + t.run}
                          {t.employee && " → " + t.employee}
                          {t.checked && " · " + new Date(t.checked).toLocaleString()}
                          {t.transfer && <Link href={root+"?view=runtime&section=handoffs&task="+t.id}>{tr("交接与验收","Handoffs")}</Link>}
                          {t.head &&
                            " · " +
                              t.head.slice(0, 12) +
                              " · " +
                              (mirrors[t.mirror || ""] || tr(
                                "个人回执待验收",
                                "Unverified personal receipt",
                              ))}
                        </small>
                      </div>
                      <Link
                        href={
                          root + "?view=runtime&section=events&task=" + t.id
                        }
                      >
                        {tr("执行链路", "Trace")} <ArrowUpRight />
                      </Link>
                    </div>
                  ))}
                </section>
                <section className="oq-panel oq-stack">
                  <h3>
                    <GitBranch />
                    {tr("最近的 Webhook", "Recent webhooks")}
                  </h3>
                  <form className="ob-buttons" onSubmit={(e) => {
                    e.preventDefault();
                    filterDelivery(String(new FormData(e.currentTarget).get("delivery") || "").trim());
                  }}>
                    <input name="delivery" maxLength={512} placeholder={tr("平台投递 ID 或摘要", "Provider delivery ID or digest")} aria-label={tr("查找投递", "Find delivery")} />
                    <button className="oq-btn">{tr("查找投递","Find delivery")}</button>
                    {delivery && <button type="reset" className="oq-btn" onClick={() => filterDelivery("")}>{tr("清除","Clear")}</button>}
                  </form>
                  {!c.deliveries.length && (
                    <small>{delivery ? tr("未找到对应投递", "Delivery not found") : tr("尚未收到事件", "No events yet")}</small>
                  )}
                  {c.deliveries.map((d, i) => (
                    <div className="ob-line" key={i}>
                      <b>
                        {d.event} {d.command}
                      </b>
                      <small title={d.delivery}>
                        {date(d.received_at)} · HTTP {d.result} · {outcomes[d.outcome] || "—"} · ×{d.attempts || 1}
                        {d.reason && <span> · {d.reason}</span>}
                      </small>
                      {d.task_id && <Link href={root+"?view=runtime&section=events&task="+d.task_id}>
                        {tr("追踪任务", "Trace task")} <ArrowUpRight />
                      </Link>}
                      {d.run_id && <Link href={"/"+encodeURIComponent(org)+"/reviews/"+d.run_id}>
                        {tr("查看审查", "View review")} <ArrowUpRight />
                      </Link>}
                    </div>
                  ))}
                </section>
              </>
            )}
          </div>
        </div>
      )}
      <dialog
        ref={modal}
        onCancel={(e) => {
          e.preventDefault();
          if (!busy) confirm(undefined);
        }}
      >
        {change && (
          <form
            className="oq-stack"
            onSubmit={(e) => {
              e.preventDefault();
              void save(String(new FormData(e.currentTarget).get("reason")));
            }}
          >
            <h2>{labels[change.action]}</h2>
            <p>
              {p?.repository} · {p?.api}
            </p>
            {change.subject && (
              <b>
                #{change.actor} → {change.subject}
              </b>
            )}
            <label>
              {tr("操作原因", "Reason")}
              <input required name="reason" maxLength={160} />
            </label>
            <div className="ob-buttons">
              <button
                className="oq-btn"
                type="button"
                disabled={busy}
                onClick={() => confirm(undefined)}
              >
                {tr("取消", "Cancel")}
              </button>
              <button className="oq-btn primary" disabled={busy}>
                {tr("确认执行", "Confirm")}
              </button>
            </div>
          </form>
        )}
      </dialog>
    </section>
  );
}
