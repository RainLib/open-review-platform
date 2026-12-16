"use client";
import Link from "next/link";
import { useEffect, useState } from "react";
import { useRouter } from "next/navigation";
import {
  Route as RouteIcon,
  Send,
  Copy,
  ShieldCheck,
  MessageSquareText,
  Users,
  Search,
  ArrowRight,
  Smartphone,
} from "lucide-react";
import type {
  NotificationData,
  NotificationDestination,
  NotificationRoutePreview,
  MemberData,
} from "@/lib/control-api";
import { taskURL } from "@/lib/agent-flow";
import { Tag, Person, Empty, Notice, useCopy } from "./shared";

type AppProps = { org: string; apps: NotificationDestination[] };
type Binding = { subject: string; recipient?: string; version?: string };
const base = (org: string) => "/api/tenants/" + encodeURIComponent(org);
async function send(url: string, data: object, method = "POST") {
  const res = await fetch(url, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
  if (!res.ok) throw Error();
  return res;
}
function Apps({
  apps,
  id,
  change,
}: {
  apps: NotificationDestination[];
  id: string;
  change: (v: string) => void;
}) {
  const tr = useCopy();
  return (
    <select aria-label={tr("私信应用", "DM app")} value={id} onChange={(e) => change(e.target.value)}>
      {apps.map((a) => (
        <option key={a.id} value={a.id}>
          {a.name} · {a.provider}
        </option>
      ))}
    </select>
  );
}
function NoApps({ org }: { org: string }) {
  const tr = useCopy();
  return (
    <Notice>
      {tr("尚未配置私信应用。", "No direct message apps.")}{" "}
      <Link href={`/${org}/notifications?tab=destinations`}>{tr("管理目的地", "Manage destinations")} →</Link>
    </Notice>
  );
}
export function Identity({ org, members, apps }: AppProps & { members?: MemberData }) {
  const tr = useCopy(),
    [id, setId] = useState(apps[0]?.id || ""),
    app = apps.find((a) => a.id === id) || apps[0];
  return (
    <>
      <div className="oq-between">
        <Link className="oq-btn" href={`/${org}/settings/members`}>
          <Users />
          {tr("邀请与角色管理", "Invitations & roles")}
        </Link>
        {app ? <Apps apps={apps} id={app.id} change={setId} /> : <NoApps org={org} />}
      </div>
      <Roster key={app?.id + ":" + app?.revision} org={org} members={members} app={app} />
    </>
  );
}
function Roster({ org, members, app }: { org: string; members?: MemberData; app?: NotificationDestination }) {
  const tr = useCopy(),
    [rows, update] = useState<Binding[]>(),
    [search, filter] = useState(""),
    [role, setRole] = useState(""),
    [selected, select] = useState(""),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState(""),
    [revision, refresh] = useState(0);
  const url = base(org) + "/notification-destinations/" + encodeURIComponent(app?.id || "") + "/identities";
  const loadFailure = tr("无法读取身份映射，请检查权限。", "Cannot load bindings. Check access.");
  useEffect(() => {
    if (!app) return;
    const ctrl = new AbortController();
    fetch(url, { cache: "no-store", signal: ctrl.signal })
      .then(async (r) => {
        if (!r.ok) throw Error();
        const data = await r.json();
        if (!Array.isArray(data.members)) throw Error();
        if (!ctrl.signal.aborted) update(data.members);
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setMessage(loadFailure);
      });
    return () => ctrl.abort();
  }, [url, revision, app, loadFailure]);
  const roles = new Map(members?.members.map((m) => [m.subject, m.role]));
  const visible = (
    rows ||
    members?.members.filter((m) => m.active).map(({ subject }): Binding => ({ subject })) ||
    []
  ).filter(
    (m) =>
      m.subject.toLowerCase().includes(search.trim().toLowerCase()) &&
      (!role || role === roles.get(m.subject)),
  );
  const current = visible.find((m) => m.subject === selected) || visible[0];
  const identity = members?.members.find((m) => m.subject === current?.subject);
  async function save(member: Binding, recipient: string, revoke: boolean) {
    if (
      !app ||
      !rows ||
      busy ||
      (revoke && !confirm(tr("确认解绑并撤销待发私信？", "Unbind and revoke queued messages?")))
    )
      return;
    setBusy(true);
    try {
      await send(
        url,
        {
          subject: member.subject,
          recipient,
          revoke,
          expected_version: member.version || "",
          destination_revision: app.revision,
        },
        "PUT",
      );
      update(undefined);
      refresh((n) => n + 1);
      setMessage(tr("映射已更新", "Binding updated"));
    } catch {
      setMessage(
        tr(
          "保存失败。请检查账号是否重复或映射已改变。",
          "Could not save. Check for a duplicate or changed binding.",
        ),
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>
            <Users />
            {tr("团队成员", "Members")} · {visible.length}
          </h3>
          {rows && (
            <small>
              {tr("已绑定", "Bound")} {rows.filter((r) => r.recipient).length} / {rows.length}
            </small>
          )}
        </div>
        <div className="oq-filters">
          <label>
            <Search />
            <input
              type="search"
              placeholder={tr("搜索成员标识", "Member ID")}
              value={search}
              onChange={(e) => filter(e.target.value)}
            />
          </label>
          <select aria-label={tr("角色", "Role")} value={role} onChange={(e) => setRole(e.target.value)}>
            <option value="">{tr("全部角色", "All roles")}</option>
            {[...new Set(roles.values())].map((v) => (
              <option key={v}>{v}</option>
            ))}
          </select>
        </div>
        <div>
          {visible.map((m) => (
            <button
              className="oq-tile"
              key={m.subject}
              aria-current={m === current ? "true" : undefined}
              onClick={() => select(m.subject)}
            >
              <Person name={m.subject} />
              <small>{roles.get(m.subject)}</small>
              {rows && (
                <Tag tone={m.recipient ? "green" : "gold"}>
                  {m.recipient ? tr("已绑定", "Bound") : tr("未绑定", "Unbound")}
                </Tag>
              )}
              <ArrowRight />
            </button>
          ))}
        </div>
        {!visible.length && <Empty>{tr("没有可显示的成员", "No members to show")}</Empty>}
      </section>
      <section className="oq-panel oq-sheet">
        <h3>
          <MessageSquareText />
          {tr("个人私信映射", "Direct message identity")}
        </h3>
        {message && <Notice>{message}</Notice>}
        {current && <Person name={current.subject} />}
        {identity && (
          <dl className="oq-dl">
            <dt>GitHub ID</dt>
            <dd>{identity.github_id || "—"}</dd>
            <dt>GitLab ID</dt>
            <dd>{identity.gitlab_id || "—"}</dd>
          </dl>
        )}
        {current && app && rows && (
          <form
            className="oq-form"
            key={current.subject + current.version}
            onSubmit={(e) => {
              e.preventDefault();
              const v = String(new FormData(e.currentTarget).get("recipient") || "").trim();
              if (v && v !== current.recipient) void save(current, v, false);
            }}
          >
            <strong>{app.name}</strong>
            <label>
              {app.provider === "feishu_dm"
                ? "Feishu open_id"
                : app.provider === "slack_dm"
                  ? "Slack User ID"
                  : "DingTalk userId"}
              <input
                className="oq-input"
                name="recipient"
                required
                autoComplete="off"
                maxLength={128}
                defaultValue={current.recipient}
              />
            </label>
            <small>
              {tr(
                "换绑或解绑会撤销旧账号的待发私信。",
                "Changing the recipient revokes pending messages for the old account.",
              )}
            </small>
            <div className="oq-actions">
              {current.version && (
                <button
                  className="oq-btn"
                  type="button"
                  disabled={busy}
                  onClick={() => save(current, "", true)}
                >
                  {tr("解绑", "Remove")}
                </button>
              )}
              <button className="oq-btn primary" disabled={busy}>
                {tr("保存映射", "Save binding")}
              </button>
            </div>
          </form>
        )}
        <Link href={taskURL(org, "") + "?view=callback"}>{tr("回复设置", "Reply settings")} →</Link>
      </section>
    </div>
  );
}

export function Routing({ org, notifications: n }: { org: string; notifications: NotificationData }) {
  const tr = useCopy(),
    router = useRouter(),
    [id, choose] = useState(n.destinations[0]?.id || ""),
    [busy, setBusy] = useState(false),
    [message, setMessage] = useState(""),
    [preview, setPreview] = useState<NotificationRoutePreview>();
  const url = base(org) + "/notification-routes",
    dest = n.destinations.find((x) => x.id === id);
  const topics = [
    ["agent.task.assigned", tr("派单与改派", "Assignments")],
    ["agent.task.reminder", tr("催办", "Reminders")],
    ["agent.task.escalated", tr("超时或无人处理升级", "Escalations")],
  ];
  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setMessage("");
    setPreview(undefined);
    try {
      await fn();
    } catch {
      setMessage(tr("请求失败，请核对范围、权限与配置版本。", "Check scope, permissions and revision."));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>
            <Send />
            {tr("通知目的地", "Destinations")}
          </h3>
          <Link href={`/${org}/notifications?tab=destinations`}>
            {tr("管理目的地", "Manage destinations")} →
          </Link>
        </div>
        <div>
          {n.destinations.map((a) => (
            <button
              className="oq-tile"
              key={a.id}
              onClick={() => choose(a.id)}
              aria-current={dest === a ? "true" : undefined}
            >
              <MessageSquareText />
              <span>
                <b>{a.name}</b>
                <small>{a.provider}</small>
              </span>
              <Tag tone={a.enabled ? "green" : "gold"}>
                {a.enabled ? tr("已启用", "Enabled") : tr("已暂停", "Paused")}
              </Tag>
            </button>
          ))}
        </div>
        <hr />
        <h3>{tr("已保存路由匹配预览", "Preview saved routes")}</h3>
        <form
          className="oq-form"
          onChange={() => setPreview(undefined)}
          onSubmit={(e) => {
            e.preventDefault();
            const input = Object.fromEntries(new FormData(e.currentTarget));
            void run(async () => {
              const res = await send(url + "/preview", {
                ...input,
                highest_severity: "none",
                finding_count: 0,
              });
              setPreview((await res.json()).notification_route_preview);
            });
          }}
        >
          <div className="oq-pair">
            <label>
              {tr("测试仓库", "Repository")}
              <input className="oq-input" name="repository" required placeholder="team/repo" />
            </label>
            <label>
              {tr("目标分支", "Target branch")}
              <input className="oq-input" name="target_branch" required defaultValue="main" />
            </label>
          </div>
          <select name="event_type" aria-label={tr("预览事件", "Preview event")}>
            {topics.map(([k, v]) => (
              <option key={k} value={k}>
                {v}
              </option>
            ))}
          </select>
          <button className="oq-btn" disabled={busy}>
            {tr("预览匹配", "Preview matches")}
          </button>
        </form>
        {preview && (
          <>
            <small>{tr("仅预览，不发送通知。", "Preview only. No notification sent.")}</small>
            {!preview.matches.length && <Empty>{tr("没有匹配", "No matches")}</Empty>}
            {preview.matches.map((m) => (
              <p key={m.route_id}>
                {m.destination_name} · {m.disposition} · {m.reason}
              </p>
            ))}
          </>
        )}
        <Link href={`/${org}/notifications?tab=deliveries`}>{tr("查看投递记录", "Delivery log")} →</Link>
      </section>
      <section className="oq-panel oq-sheet">
        <h3>
          <RouteIcon />
          {tr("新增待办路由", "New assignment route")}
        </h3>
        {message && <Notice>{message}</Notice>}
        {dest && (
          <form
            className="oq-form"
            key={id}
            onSubmit={(e) => {
              e.preventDefault();
              const form = new FormData(e.currentTarget);
              void run(async () => {
                await send(url, {
                  destination_id: id,
                  repository_glob: form.get("repo"),
                  branch_glob: form.get("branch"),
                  event_types: form.getAll("topics"),
                  enabled: true,
                  min_severity: "low",
                });
                setMessage(tr("新路由已保存", "Route saved"));
                router.refresh();
              });
            }}
          >
            <strong>{dest.name}</strong>
            <div className="oq-pair">
              <label>
                {tr("仓库范围", "Repository glob")}
                <input className="oq-input" name="repo" defaultValue="*/*" required />
              </label>
              <label>
                {tr("目标分支", "Branch glob")}
                <input className="oq-input" name="branch" defaultValue="*" required />
              </label>
            </div>
            {topics.map(([k, v]) => (
              <label key={k}>
                <input type="checkbox" name="topics" value={k} defaultChecked />　{v}
              </label>
            ))}
            <button className="oq-btn primary" disabled={busy || !dest.enabled}>
              {tr("保存路由", "Save route")}
            </button>
          </form>
        )}
        <hr />
        <h3>{tr("当前目的地的路由", "Existing routes")}</h3>
        {n.routes
          .filter((r) => r.destination_id === id)
          .map((r) => (
            <div key={r.id} className="oq-proof">
              <code>
                {r.repository_glob} / {r.branch_glob}
              </code>
              <p>{r.event_types.join(" · ")}</p>
              <button
                className="oq-btn"
                disabled={busy}
                onClick={() =>
                  run(async () => {
                    await send(
                      url + "/" + encodeURIComponent(r.id),
                      { enabled: !r.enabled, expected_revision: r.revision },
                      "PATCH",
                    );
                    router.refresh();
                  })
                }
              >
                {r.enabled ? tr("暂停", "Pause") : tr("启用", "Enable")}
              </button>
            </div>
          ))}
      </section>
    </div>
  );
}

export function Callback({ org, apps }: AppProps) {
  const tr = useCopy(),
    [id, setId] = useState(""),
    [copied, copy] = useState(""),
    app = apps.find((a) => a.id === id) || apps[0];
  if (!app) return <NoApps org={org} />;
  const path = "/v1/dm/" + app.id;
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>
            <ShieldCheck />
            {tr("回调与命令范围", "Callback and scope")}
          </h3>
          <Apps
            id={app.id}
            change={(x) => {
              setId(x);
              copy("");
            }}
            apps={apps}
          />
        </div>
        <small>{tr("回调路径", "Callback path")}</small>
        <button
          className="oq-tile"
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(path);
              copy(tr("已复制", "Copied"));
            } catch {
              copy(tr("请手动复制路径", "Select and copy the path"));
            }
          }}
        >
          <code>{path}</code>
          <Copy />
        </button>
        {copied && <Notice>{copied}</Notice>}
        <p>
          {tr(
            "请在通知服务启用回复监听并配置应用验证。此处不显示密钥或推断监听状态。",
            "Enable and verify the callback on the notifier. Listener state is not reported here.",
          )}
        </p>
        {[
          [tr("收到、补充", "Acknowledge, note"), tr("本条私信的收件人", "Recipient")],
          [tr("申请接管", "Request takeover"), tr("有效任务参与者", "Participant")],
          [tr("答复", "Answer"), tr("当前指定处理人", "Handler")],
          [
            tr("批准计划、处理接管", "Approval, takeover"),
            tr("指定管理员，需另外开启", "Assigned admin, opt-in"),
          ],
        ].map(([label, desc]) => (
          <div key={label} className="oq-tile">
            <strong>{label}</strong>
            <small>{desc}</small>
          </div>
        ))}
        <Link href={taskURL(org, "") + "?view=people"}>{tr("成员身份绑定", "Member identities")} →</Link>
      </section>
      <section className="oq-panel oq-sheet">
        <h3>
          <Smartphone />
          {tr("私信格式示例", "Example conversation")}
        </h3>
        <strong>{app.name}</strong>
        <div className="oq-proof">
          {tr("Orca · 新的人工待办", "Orca · New assignment")}
          <p>{tr("请使用最新私信中的专属待办码。", "Use the latest personal code.")}</p>
        </div>
        <div className="oq-notice">
          {tr("补充 <待办码> 请保留离线编辑内容", "note <code> Preserve offline edits")}
        </div>
        <p>{tr("说明已记录，待办仍保留。", "Note recorded. The item stays open.")}</p>
        <Link className="oq-btn" href={taskURL(org, "mine")}>
          {tr("我的待办", "My inbox")} →
        </Link>
      </section>
    </div>
  );
}
