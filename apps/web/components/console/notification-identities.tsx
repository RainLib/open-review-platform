"use client";

import { useState } from "react";
import type { NotificationDestination } from "@/lib/control-api";
import { useUiLanguage } from "./ui-language-context";

type Member = { subject: string; recipient?: string; version?: string };

const field = "luminous-focus min-w-0 w-full rounded-lg border border-[var(--ls-line-strong)] bg-[var(--ls-surface)] px-3 py-2 text-sm";
const secondary = "luminous-focus rounded-lg border border-[var(--ls-line)] px-3 py-2 text-xs font-semibold disabled:opacity-40";

export function NotificationIdentities({ org, apps }: { org: string; apps: NotificationDestination[] }) {
  const zh = useUiLanguage() === "zh-CN";
  const [id, setID] = useState("");
  const current = apps.find(app => app.id === id) ?? apps[0];
  if (!current) return null;
  return <section className="min-w-0 space-y-4 rounded-[20px] border border-[var(--ls-line)] bg-[var(--ls-surface)] p-5 text-[var(--ls-text)] sm:p-6">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h2 className="text-base font-semibold">{zh ? "开发人员私信映射" : "Developer DM identities"}</h2>
      <label className="min-w-0 max-w-full text-xs">
        <span className="sr-only">{zh ? "私信应用" : "DM application"}</span>
        <select className={field} value={current.id} onChange={e => setID(e.target.value)}>
          {apps.map(app => <option key={app.id} value={app.id}>{app.name} · {app.provider.replace(/_dm$/, "")}</option>)}
        </select>
      </label>
    </div>
    <p className="text-xs leading-5 text-[var(--ls-text-secondary)]">
      {zh ? "仅管理员可管理映射。请核对应用和成员身份，再绑定平台用户 ID。换绑或解绑会撤销旧账号的待发私信。"
        : "Admins only. Verify the app and member before binding a user ID. Replacing or removing a binding cancels pending DMs for the old account."}
    </p>
    <details className="rounded-lg border border-[var(--ls-line)] px-3 py-2 text-xs leading-5">
      <summary className="cursor-pointer font-medium">{zh ? "私信回复与回调配置" : "DM replies and callback setup"}</summary>
      <p className="mt-2">{zh ? "在 notifier 启用回复监听和本应用的回调验证后，将以下路径接到 HTTPS 入口。" : "Enable the notifier reply listener and app verification. Serve this path over HTTPS."}</p>
      <code className="my-2 block select-all wrap-anywhere text-[var(--ls-accent)]">/v1/dm/{current.id}</code>
      <p>{zh ? "按最新私信中的示例回复，一次一条命令。确认收到和补充说明不会结束待办。只有指定处理人可答复，审批命令需额外启用。" : "Send one command from the latest DM. Acknowledgements and notes leave the duty open. Only the handler may answer. Decisions require separate opt-in."}</p>
    </details>
    {!current.enabled && <p className="text-xs text-[var(--ls-warning-text)]">{zh ? "应用已暂停，暂不投递私信。" : "App paused. DMs are disabled."}</p>}
    <Roster key={org + "/" + current.id + "/" + current.revision} org={org} app={current} zh={zh} />
  </section>;
}

function Roster({ org, app, zh }: { org: string; app: NotificationDestination; zh: boolean }) {
  const [members, setMembers] = useState<Member[]>();
  const [search, setSearch] = useState("");
  const [limit, setLimit] = useState(20);
  const [selected, setSelected] = useState<Member>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const url = `/api/tenants/${encodeURIComponent(org)}/notification-destinations/${encodeURIComponent(app.id)}/identities`;
  const address = app.provider === "slack_dm" ? "Slack User ID" : app.provider === "feishu_dm" ? "Feishu open_id" : "DingTalk userId";
  const mapped = members?.filter(m => m.recipient).length ?? 0;
  const filtered = members?.filter(m => m.subject.toLowerCase().includes(search.trim().toLowerCase()));
  const rows = filtered?.slice(0, limit);

  async function load(change?: { member: Member; recipient: string; revoke: boolean }) {
    if (busy) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      if (change) {
        const response = await fetch(url, {
          method: "PUT", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            subject: change.member.subject, recipient: change.recipient, revoke: change.revoke,
            expected_version: change.member.version ?? "", destination_revision: app.revision,
          }),
        });
        if (!response.ok) throw response.status;
        setNotice(change.revoke ? (zh ? "已解绑" : "Binding removed") : (zh ? "已保存映射" : "Binding saved"));
      }
      setSelected(undefined);
      setMembers(undefined);
      const response = await fetch(url, { cache: "no-store" });
      if (!response.ok) throw response.status;
      const data = await response.json();
      if (!Array.isArray(data.members)) throw 500;
      setMembers(data.members);
    } catch (code) {
      if (code === 403 || code === 404) { setMembers(undefined); setSelected(undefined); }
      setError(code === 403 ? (zh ? "需要 Owner 或 Admin 权限。" : "Owner or Admin required.") :
        code === 409 ? (zh ? "账号已绑定或配置已变更，请刷新后核对。" : "Account in use or configuration changed. Refresh and check.") :
        code === 400 ? (zh ? "请填写该平台的个人用户 ID。" : "Enter a valid personal user ID.") :
        (zh ? "无法完成请求，请刷新核对结果。" : "Request failed. Refresh to verify the result."));
    } finally { setBusy(false); }
  }

  return <div className="space-y-3">
    <div className="flex flex-wrap items-center gap-3">
      <button type="button" disabled={busy} className={secondary} onClick={() => load()}>
        {busy ? (zh ? "处理中…" : "Working…") : members ? (zh ? "刷新名单" : "Refresh members") : (zh ? "查看成员映射" : "View member bindings")}
      </button>
      {members && <>
        <span className="text-xs font-medium">{zh ? "已绑定" : "Bound"} {mapped} / {members.length}</span>
        <div className="min-w-0 grow sm:max-w-xs">
          <input className={field} type="search" placeholder={zh ? "搜索成员标识" : "Search member ID"} aria-label={zh ? "搜索成员标识" : "Search member ID"} value={search} onChange={e => { setSearch(e.target.value); setLimit(20); }} />
        </div>
      </>}
    </div>
    {notice && <p role="status" className="text-xs text-[var(--ls-success-text)]">{notice}</p>}
    {error && <p role="alert" className="text-xs text-[var(--ls-critical-text)]">{error}</p>}
    {selected && <form className="space-y-3 rounded-xl bg-[var(--ls-surface-muted)] p-4" key={selected.subject}
      onSubmit={e => {
        e.preventDefault();
        const recipient = String(new FormData(e.currentTarget).get("recipient") ?? "").trim();
        if (recipient && recipient !== selected.recipient) void load({ member: selected, recipient, revoke: false });
      }}>
      <label className="block space-y-2 text-xs font-medium">
        <span className="block wrap-anywhere">{selected.subject} · {address}</span>
        <input name="recipient" className={field} autoComplete="off" defaultValue={selected.recipient ?? ""} required maxLength={128} placeholder={address}/>
      </label>
      <div className="flex flex-wrap gap-2">
        <button className="luminous-focus rounded-lg bg-[var(--ls-accent)] px-4 py-2 text-xs font-semibold text-white disabled:opacity-40" type="submit" disabled={busy}>{zh ? "保存映射" : "Save binding"}</button>
        <button type="button" className={secondary} disabled={busy} onClick={() => setSelected(undefined)}>{zh ? "取消" : "Cancel"}</button>
        {selected.version && <button type="button" className={secondary + " text-[var(--ls-critical-text)]"} disabled={busy} onClick={() => {
          if (window.confirm(zh ? "确认解绑并撤销待发私信？" : "Remove binding and cancel queued DMs?")) void load({ member: selected, recipient: "", revoke: true });
        }}>{zh ? "解绑" : "Unbind"}</button>}
      </div>
    </form>}
    {rows && <ul className="divide-y divide-[var(--ls-line)]">
      {rows.map(member => <li key={member.subject} className="flex items-center justify-between gap-3 py-3">
        <div className="min-w-0 grow space-y-1 wrap-anywhere">
          <p className="text-sm font-medium">{member.subject}</p>
          <p className={member.recipient ? "font-mono text-xs text-[var(--ls-text-secondary)]" : "text-xs text-[var(--ls-warning-text)]"}>
            {member.recipient ? address + " · " + member.recipient : (zh ? "未绑定" : "Unbound")}
          </p>
        </div>
        <button type="button" disabled={busy} className={secondary + " shrink-0"} onClick={() => { setSelected(member); setError(""); setNotice(""); }}>
          {member.recipient ? (zh ? "管理" : "Manage") : (zh ? "绑定" : "Bind")}
        </button>
      </li>)}
      {!rows.length && <li className="py-3 text-sm">{zh ? "没有匹配的成员" : "No matching members"}</li>}
    </ul>}
    {filtered && filtered.length > limit && <button type="button" className={secondary} onClick={() => setLimit(n => n + 20)}>
      {zh ? "显示更多成员" : "Show more members"} · {limit} / {filtered.length}
    </button>}
  </div>;
}
