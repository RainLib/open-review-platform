"use client";

import Link from "next/link";
import { taskURL } from "@/lib/agent-flow";
import { Empty, Tag, useCopy } from "./shared";

export type DeliveryReport = {
  tasks: number;
  repairs: number;
  takeovers: number;
  destinations: number;
  merged: number;
  reverted: number;
  merges: {
    attempt_id: string;
    repository: string;
    provider_sha: string;
    api_base_url: string;
    revert_sha?: string;
  }[];
  recovery?: { revision: number; enabled: boolean };
  feedback: number;
  rejected: number;
  first_pass: number;
  reviewed: number;
  watches: {
    api_base_url: string;
    id: string;
    repository: string;
    review_number: number;
    head_sha: string;
    created_at: string;
  }[];
  reviews: {
    api_base_url: string;
    repository: string;
    provider: string;
    review_number: number;
    state: string;
    diagnosis: string;
    replayable?: boolean;
    received_at?: string;
    observed_at?: string;
    revision: number;
    head_sha: string;
    id: string;
    delivery_id?: string;
    finished_at?: string;
    messages: {
      id: string;
      topic: string;
      revision: string;
      created_at: string;
      published_at?: string;
      publish_attempts: number;
      consumer?: string;
      seen_at?: string;
    }[];
    observation?: string;
    status_at?: string;
    failure_code?: string;
  }[];
  setup: {
    id: string;
    repository: string;
    provider: string;
    active: boolean;
    api_base_url: string;
    verification: string;
    bot?: string;
    checked_at?: string;
    received_at?: string;
    nodes: number;
    pools: number;
  }[];
  stages: {
    api_base_url: string;
    item_id: string;
    repository: string;
    item_key: string;
    head_sha: string;
    source_id: string;
    proof_id?: string;
    created_at?: string;
    revoked_at?: string;
    inactive: boolean;
    stage: string;
    actor?: string;
  }[];
  releases: {
    api_base_url: string;
    item_id: string;
    repository: string;
    item_key: string;
    head_sha: string;
    eligible: boolean;
    accepted: boolean;
    active_release?: string;
    receipt: string;
    actor: string;
    names?: string[];
  }[];
  bridges: {
    api_base_url: string;
    repository: string;
    run_id: string;
    epoch: number;
    active: boolean;
  }[];
  stats: {
    executor_profile: string;
    mode: string;
    skills: boolean;
    attempts: number;
    succeeded: number;
    finished: number;
    mean_seconds?: number;
    reserved_tokens?: number;
    reported_tokens?: number;
    metered: number;
  }[];
};
export function Delivery({
  focused,
  org,
  d,
  launch,
}: {
  focused: boolean;
  org: string;
  d: DeliveryReport;
  launch: (
    cmd: Record<string, string | number | boolean>,
    label: string,
  ) => void;
}) {
  const tr = useCopy(),
    root = taskURL(org, "") + "?view=";
  const rate = (a: number, b: number) =>
    b ? Math.round((1000 * a) / b) / 10 + "%" : "—";
  const stamp = (v?: string) =>
    v ? new Date(v).toLocaleString(tr("zh-CN", "en-US")) : "—";
  const diagnosis: Record<string, string> = {
    analysis_not_observed: "未观察到预期检查",
    processing: "处理中",
    reported: "已有状态回执",
    closed: "已结束",
    consumer_missing: "消息投递后未消费",
    no_dispatch: "无派发消息",
    relay_wait: "等待消息投递",
    publication_failed: "回写失败",
    missing_receipt: "缺少状态回执",
    check_unconfirmed: "尚未确认检查回执",
    review_failed: "审查异常",
  };
  return (
    <div className="oq-stack or-delivery">
      {!focused && (
        <>
          <section className="oq-panel oq-stack">
            <div className="oq-between">
              <h3>{tr("交付效能 · 近 30 天", "Delivery · last 30 days")}</h3>
              <Link href={root + "runtime&section=skills"}>
                {tr("比较 Skill 灰度效果", "Skill trials")} →
              </Link>
            </div>
            <div className="or-kpis">
              {[
                [tr("任务", "Tasks"), d.tasks],
                [tr("返工任务", "Repairs"), d.repairs],
                [tr("申请过接管", "Handoff requests"), d.takeovers],
                [
                  tr("首轮检查通过", "First gate pass"),
                  rate(d.first_pass, d.reviewed),
                ],
                [tr("受管合并", "Managed merges"), d.merged],
                [
                  tr("已登记回退占比", "Recorded reversions"),
                  rate(d.reverted, d.merged),
                ],
                [
                  tr("接管申请占比", "Handoff share"),
                  rate(d.takeovers, d.tasks),
                ],
                [
                  tr("误报反馈占比", "False positive feedback"),
                  rate(d.rejected, d.feedback),
                ],
              ].map(([label, v]) => (
                <div key={label}>
                  <small>{label}</small>
                  <strong>{v}</strong>
                </div>
              ))}
            </div>
            <small>
              {tr(
                "首轮通过率按首次有门禁结论的 PR / MR 计算。误报占比只统计有效反馈。",
                "First recorded gate per PR / MR. Feedback excludes retractions.",
              )}{" "}
              · {d.reviewed} PR / MR · {d.feedback} {tr("条反馈", "reactions")}
            </small>
            {d.merges.length > 0 && (
              <details>
                <summary>
                  {tr("受管合并与回退登记", "Merge and revert records")}
                </summary>
                {d.merges.map((x) => (
                  <form
                    className="or-actions"
                    key={x.attempt_id}
                    onSubmit={(e) => {
                      e.preventDefault();
                      launch(
                        {
                          action: "record_revert",
                          id: x.attempt_id,
                          fingerprint: x.provider_sha,
                          subject: String(
                            new FormData(e.currentTarget).get("revert"),
                          ),
                        },
                        tr("记录已发生的回退", "Record existing revert"),
                      );
                    }}
                  >
                    <span>
                      {x.api_base_url} · {x.repository} · {x.provider_sha}
                    </span>
                    {x.revert_sha ? (
                      <small>{x.revert_sha}</small>
                    ) : (
                      <>
                        <label>
                          {tr("回退提交", "Revert SHA")}
                          <input
                            required
                            pattern="[a-f0-9]{40}"
                            name="revert"
                          />
                        </label>
                        <button className="oq-btn">
                          {tr("登记回退", "Record")}
                        </button>
                      </>
                    )}
                  </form>
                ))}
              </details>
            )}
            {d.stats.map((x) => (
              <div
                key={[x.executor_profile, x.mode, x.skills].join("/")}
                className="oq-between"
              >
                <b>
                  {x.executor_profile} · {x.mode} ·{" "}
                  {x.skills
                    ? tr("含 Skill 清单", "Skill manifest")
                    : tr("无清单", "No manifest")}
                </b>
                <span>
                  {x.succeeded}/{x.finished}{" "}
                  {tr("已结束尝试成功", "finished attempts succeeded")} ·{" "}
                  {x.mean_seconds ?? "—"}s ·{" "}
                  {tr("预留 Token", "Reserved tokens")}{" "}
                  {x.reserved_tokens ?? "—"} ·{" "}
                  {tr("已上报 Token", "Reported tokens")}{" "}
                  {x.reported_tokens ?? "—"} ({x.metered}/{x.attempts})
                </span>
              </div>
            ))}
          </section>
          <section className="oq-panel oq-stack">
            <h3>{tr("接入检查", "Setup checklist")}</h3>
            <div className="or-actions">
              {[
                [root + "bots", tr("1 连接仓库", "1 Connect")],
                [root + "runtime&section=routes", tr("2 配置路由", "2 Routes")],
                [root + "runtime&section=threads", tr("3 查看节点", "3 Nodes")],
                [root + "governance", tr("4 绑定规则", "4 Policy")],
                [
                  "/" +
                    encodeURIComponent(org) +
                    "/notifications?tab=destinations",
                  tr("5 消息渠道", "5 Notifications") +
                    " (" +
                    d.destinations +
                    ")",
                ],
              ].map(([href, label]) => (
                <Link className="oq-btn" key={href} href={href}>
                  {label}
                </Link>
              ))}
            </div>
            {!d.setup.length && (
              <Empty>
                {tr("尚无平台安装，请先连接仓库", "Connect a repository first")}
              </Empty>
            )}
            {d.setup.map((s) => (
              <div className="oq-between" key={s.id}>
                <div>
                  <b>
                    {s.provider} · {s.repository}
                  </b>
                  <small>
                    {s.api_base_url} · {tr("最后检测", "Checked")}{" "}
                    {stamp(s.checked_at)} · {tr("最后收件", "Received")}{" "}
                    {stamp(s.received_at)}
                  </small>
                </div>
                <div>
                  {s.verification} · Bot {s.bot ?? "—"} · {s.nodes}{" "}
                  {tr("在线分析节点", "analysis nodes")} · {s.pools} Thread{" "}
                  {tr("池", "pools")} {!s.active && tr("已停用", "Disabled")}
                </div>
              </div>
            ))}
            {d.bridges.map((b, i) => (
              <div key={i}>
                {b.api_base_url} · {b.repository} · {b.run_id} ·{" "}
                {tr("调度代次", "Epoch")} {b.epoch} ·{" "}
                {b.active
                  ? tr("租约有效", "Lease active")
                  : tr("等待接管", "Awaiting takeover")}
              </div>
            ))}
          </section>
        </>
      )}
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>{tr("Review 投递追踪", "Review delivery")}</h3>
          {focused ? (
            <Link href={root + "runtime&section=delivery"}>
              {tr("查看全部投递", "All deliveries")}
            </Link>
          ) : (
            <button
              className="oq-btn"
              onClick={() =>
                launch(
                  {
                    action: "review_recovery",
                    revision: d.recovery?.revision ?? 0,
                    notify: !d.recovery?.enabled,
                  },
                  d.recovery?.enabled
                    ? tr("停用自动重投", "Disable replay")
                    : tr("启用自动重投", "Enable replay"),
                )
              }
            >
              {d.recovery?.enabled
                ? tr("停用自动重投", "Disable replay")
                : tr("启用自动重投", "Enable replay")}
            </button>
          )}
        </div>
        {!focused && (
          <>
            <small>
              {tr(
                "启用后仅对新的审查生效。已投递五分钟且没有消费记录的消息可自动重投一次。",
                "New reviews only. Replay once after five minutes without a consumer receipt.",
              )}
            </small>
            <small>
              {tr(
                "仅显示已入库的 PR / MR。未收件时先核对平台投递与 Bot 订阅。",
                "Only ingested reviews appear. Check webhook delivery and subscriptions for missing requests.",
              )}
            </small>
            <form
              className="or-actions"
              onSubmit={(e) => {
                e.preventDefault();
                const f = new FormData(e.currentTarget);
                launch(
                  {
                    action: "watch_review",
                    id: String(f.get("installation")),
                    subject: String(f.get("repo")).trim(),
                    number: Number(f.get("number")),
                    fingerprint: String(f.get("head")),
                  },
                  tr("跟踪此提交 24 小时", "Watch this commit for 24 hours"),
                );
              }}
            >
              <label>
                {tr("已验证安装", "Verified installation")}
                <select name="installation" required>
                  {d.setup
                    .filter((x) => x.verification === "verified" && x.active)
                    .map((x) => (
                      <option value={x.id} key={x.id}>
                        {x.provider} · {x.api_base_url} · {x.repository} ·{" "}
                        {x.id.slice(0, 8)}
                      </option>
                    ))}
                </select>
              </label>
              <label>
                {tr("仓库", "Repository")}
                <input
                  name="repo"
                  placeholder="org/repo"
                  required
                  maxLength={512}
                />
              </label>
              <label>
                PR / MR
                <input type="number" min={1} name="number" required />
              </label>
              <label>
                HEAD
                <input
                  name="head"
                  required
                  pattern="[a-f0-9]{40}"
                  placeholder={tr("完整 SHA", "Full SHA")}
                />
              </label>
              <button className="oq-btn">
                {tr("跟踪收件", "Watch delivery")}
              </button>
            </form>
          </>
        )}
        {d.watches.map((w) => (
          <div key={w.id}>
            {w.api_base_url} · {w.repository} #{w.review_number} · {w.head_sha}{" "}
            · {tr("等待收件", "Awaiting receipt")} · {stamp(w.created_at)}
          </div>
        ))}
        {!d.reviews.length && !d.watches.length && (
          <Empty>
            {focused
              ? tr(
                  "此记录已不在当前列表，请查看全部投递。",
                  "This entry is no longer current. Check all deliveries.",
                )
              : tr("没有已接收的审查", "No reviews received")}
          </Empty>
        )}
        {d.reviews.map((r) => (
          <details key={r.id} open={focused || undefined}>
            <summary>
              {r.provider} · {r.api_base_url} · {r.repository} #
              {r.review_number} · {r.head_sha.slice(0, 10)} ·{" "}
              {tr(diagnosis[r.diagnosis] ?? r.diagnosis, r.diagnosis)}
            </summary>
            <ol className="or-trace">
              <li>
                <b>{tr("接收 Webhook", "Webhook receipt")}</b>
                <span>{stamp(r.received_at)}</span>
                <small>
                  {r.delivery_id || tr("无平台投递编号", "No delivery ID")}
                </small>
              </li>
              {!r.messages.length && (
                <li>
                  <b>{tr("投递与消费", "Delivery and consumption")}</b>
                  <span>
                    {tr(
                      "未找到此 Run 的消息记录",
                      "No messages recorded for this run",
                    )}
                  </span>
                </li>
              )}
              {r.messages.map((m) => (
                <li key={m.id}>
                  <b>
                    {m.topic} · v{m.revision}
                  </b>
                  <span>
                    {m.published_at
                      ? stamp(m.published_at)
                      : tr("尚未投递", "Not yet sent")}
                  </span>
                  <small>
                    {tr("投递次数", "Publish attempts")} {m.publish_attempts} ·{" "}
                    {tr("消费状态", "Consumer")}{" "}
                    {m.consumer || tr("未收到回执", "No receipt")}{" "}
                    {m.seen_at && stamp(m.seen_at)}
                  </small>
                </li>
              ))}
              <li>
                <b>
                  {tr("审查执行", "Review run")} · {r.state} {r.failure_code}
                </b>
                <span>{stamp(r.finished_at)}</span>
                <small>
                  Run {r.id} · HEAD {r.head_sha}
                </small>
              </li>
              <li>
                <b>{tr("平台状态回执", "Provider status")}</b>
                <span>
                  {r.status_at
                    ? stamp(r.status_at)
                    : tr("暂未确认", "Unconfirmed")}
                </span>
              </li>
              <li>
                <b>
                  {tr("独立检查采集", "Check observation")} ·{" "}
                  {r.observation || tr("暂无观测", "No observation")}
                </b>
                <span>{stamp(r.observed_at)}</span>
              </li>
            </ol>
            {r.replayable && (
              <button
                className="oq-btn"
                onClick={() =>
                  launch(
                    {
                      action: "replay_review",
                      id: r.id,
                      revision: r.revision,
                      fingerprint: r.head_sha,
                    },
                    tr("重投原审查消息", "Replay original message"),
                  )
                }
              >
                {tr("重投原消息", "Replay")}
              </button>
            )}
          </details>
        ))}
      </section>
      {!focused && (
        <section className="oq-panel oq-stack">
          <h3>{tr("跨仓放行", "Dependency gates")}</h3>
          {!d.releases.length && !d.stages.length && (
            <Empty>
              {tr("暂无人工交付或阶段凭证", "No human receipts or milestones")}
            </Empty>
          )}
          {d.releases.map((r) => (
            <div className="oq-between" key={r.item_id}>
              <div>
                <b>
                  {r.api_base_url} · {r.repository} · {r.item_key}
                </b>
                <small>
                  {r.actor} · {r.head_sha} · CI {r.names?.join(", ") || "—"}
                </small>
              </div>
              <Tag tone={r.accepted ? "green" : "gold"}>
                {r.accepted
                  ? tr("已放行", "Released")
                  : r.eligible
                    ? tr("待核验", "Pending approval")
                    : tr("证据未就绪", "Evidence missing")}
              </Tag>
              <button
                className="oq-btn"
                disabled={!r.active_release && !r.eligible}
                onClick={() =>
                  launch(
                    {
                      action: r.active_release
                        ? "revoke_dependency"
                        : "release_dependency",
                      id: r.item_id,
                      receipt: r.active_release || r.receipt,
                      fingerprint: r.head_sha,
                    },
                    r.active_release
                      ? tr("撤销下游授权", "Revoke release")
                      : tr("独立确认人工交付", "Approve human delivery"),
                  )
                }
              >
                {r.active_release
                  ? tr("撤销授权", "Revoke")
                  : tr("确认交付", "Approve")}
              </button>
            </div>
          ))}
          {d.stages.map((s) => (
            <div className="oq-between" key={s.item_id + "/" + s.source_id}>
              <div>
                <b>
                  {s.api_base_url} · {s.repository} · {s.item_key} · {s.stage}
                </b>
                <small>{s.head_sha}</small>
                {s.actor && (
                  <small>
                    {s.actor} · {stamp(s.created_at)}
                  </small>
                )}
                {s.inactive && (
                  <Tag tone="gold">
                    {tr("来源已失效", "Source no longer current")}
                  </Tag>
                )}
                {s.revoked_at && (
                  <small>
                    {tr("上次撤销", "Last withdrawn")} · {stamp(s.revoked_at)}
                  </small>
                )}
              </div>
              <button
                className="oq-btn"
                onClick={() =>
                  launch(
                    {
                      action: s.actor ? "revoke_stage" : "attest_stage",
                      id: s.item_id,
                      receipt: s.source_id,
                      ...(s.proof_id ? { candidate: s.proof_id } : {}),
                      fingerprint: s.head_sha,
                      phase: s.stage,
                    },
                    (s.actor
                      ? tr(
                          "撤销阶段凭证并阻止下游新执行",
                          "Withdraw evidence and block new dependent runs",
                        )
                      : tr(
                          "核对阶段并填写外部凭证",
                          "Confirm milestone and record external evidence",
                        )) +
                      " · " +
                      s.stage +
                      " · " +
                      s.repository +
                      " · " +
                      s.head_sha.slice(0, 12),
                  )
                }
              >
                {s.actor
                  ? tr("撤销阶段凭证", "Withdraw evidence")
                  : tr("登记阶段凭证", "Record evidence")}
              </button>
            </div>
          ))}
        </section>
      )}
    </div>
  );
}
