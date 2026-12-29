"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { Laptop } from "lucide-react";
import { useCopy } from "./shared";

type Device = {
  id: string;
  label: string;
  last_seen_at?: string;
  expires_at: string;
  state: "pending" | "confirming" | "online" | "offline" | "revoked" | "expired";
};
export function OrcaDevices({ org, initiallyOpen, publicAPI }: { org: string; initiallyOpen?: boolean; publicAPI?: string }) {
  const tr = useCopy();
  const [open, setOpen] = useState(initiallyOpen === true);
  const [name, setName] = useState("");
  const [confirm, setConfirm] = useState("");
  const [devices, setDevices] = useState<Device[]>([]);
  const [pair, setPair] = useState<{ id: string; code: string }>();
  const [error, setError] = useState(false);
  const [busy, setBusy] = useState(false);
  const generation = useRef(0);
  const request = useCallback(
    async (action = "list", fields: Record<string, string> = {}) => {
      const seq = ++generation.current;
      setBusy(true);
      try {
        const post = async (body: object) => {
          const r = await fetch(
            "/api/tenants/" + encodeURIComponent(org) + "/orca-devices",
            {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify(body),
            },
          );
          if (!r.ok) throw Error();
          return r.json();
        };
        if (action !== "list") {
          const result = await post({ action, ...fields });
          if (seq !== generation.current) return;
          if (action === "pair") {
            setPair(result);
            setName("");
          } else {
            setConfirm("");
            setPair((current) =>
              current?.id === fields.id ? undefined : current,
            );
          }
        }
        const list: Device[] = (await post({ action: "list" })).devices;
        if (seq !== generation.current) return;
        setDevices(list);
        setPair((current) =>
          list.some((d) => d.id === current?.id && d.state === "pending")
            ? current
            : undefined,
        );
        setError(false);
      } catch {
        if (seq === generation.current) setError(true);
      } finally {
        if (seq === generation.current) setBusy(false);
      }
    },
    [org],
  );
  useEffect(() => {
    if (!open) return;
    const timer = setInterval(() => {
      if (!document.hidden && !busy) void request();
    }, 15000);
    return () => clearInterval(timer);
  }, [open, request, busy]);
  useEffect(() => {
    if (!pair) return;
    const timeout = setTimeout(() => setPair(undefined), 300000);
    return () => clearTimeout(timeout);
  }, [pair]);
  const states = {
    pending: tr("等待配对", "Pending"),
    confirming: tr("等待客户端确认", "Awaiting confirmation"),
    online: tr("在线", "Online"),
    offline: tr("离线", "Offline"),
    revoked: tr("已撤销", "Revoked"),
    expired: tr("已过期", "Expired"),
  };
  return (
    <details
      id="orca-devices"
      open={open}
      className="oq-panel"
      style={{
        padding: "12px 16px",
        marginBottom: 14,
        overflowWrap: "anywhere",
      }}
      onToggle={(e) => {
        const show = e.currentTarget.open;
        setOpen(show);
        if (show) void request();
        else {
          generation.current++;
          setPair(undefined);
          setDevices([]);
          setConfirm("");
          setBusy(false);
        }
      }}
    >
      <summary style={{ cursor: "pointer", fontWeight: 600 }}>
        <Laptop size={16} style={{ display: "inline", marginRight: 8 }} />
        <span>{tr("我的 Orca 设备", "My Orca devices")}</span>　<small>{tr("关联或切换账号", "Pair or switch accounts")}</small>
      </summary>
      {open && (
        <div className="oq-stack" style={{ marginTop: 12 }}>
          <div className="oq-proof">
            <b>{tr("将当前网页账号关联到 Orca", "Pair the account signed in here")}</b>
            <p>{tr("1. 确认已登录目标账号，填写便于识别的设备名，生成配对码。", "1. Sign in with the intended account, name your device and generate a code.")}</p>
            <p>{tr("2. 在「我的任务 → 切换账号 → 添加账号或工作区」填写以下内容和配对码。", "2. In My tasks → Switch account → Add account or workspace, enter these values and your code.")}</p>
            <dl className="oq-dl">
              <dt>{tr("控制面 API", "Control API")}</dt><dd><code>{publicAPI || tr("请向管理员确认外部 API 地址", "Ask your operator for the public API URL")}</code></dd>
              <dt>{tr("工作区标识", "Workspace")}</dt><dd><code>{org}</code></dd>
            </dl>
            <p>{tr("3. 点击「配对并登录」。授权有效期为 30 天。已关联的账号可直接切换，无需重复配对。", "3. Pair and sign in. Access lasts 30 days. Switch saved accounts without pairing again.")}</p>
          </div>
          <form
            style={{ display: "flex", gap: 8, flexWrap: "wrap" }}
            onSubmit={(e) => {
              e.preventDefault();
              void request("pair", { label: name.trim() });
            }}
          >
            <input
              aria-label={tr("设备名称", "Device name")}
              style={{
                border: "1px solid var(--ls-border, #d7d9e4)",
                borderRadius: 8,
                padding: "6px 12px",
                maxWidth: "100%",
              }}
              placeholder="MacBook Pro"
              value={name}
              maxLength={26}
              onChange={(e) => setName(e.target.value)}
            />
            <button className="oq-btn" disabled={busy || !name.trim()}>
              {tr("生成配对码", "Generate code")}
            </button>
            <button
              type="button"
              className="oq-btn"
              disabled={busy}
              onClick={() => void request()}
            >
              {tr("刷新设备", "Refresh devices")}
            </button>
          </form>
          {pair && (
            <p role="status">
              <code>{pair.code}</code> ·{" "}
              {tr(
                "仅使用一次，5 分钟有效。请勿分享。",
                "Single use, valid for 5 minutes. Keep private.",
              )}
            </p>
          )}
          {error && (
            <p role="alert">
              {tr(
                "操作未确认，请刷新设备并检查登录状态。",
                "Action unconfirmed. Refresh devices and check your login.",
              )}
            </p>
          )}
          {!error && !busy && !devices.length && (
            <p>{tr("暂无设备", "No paired devices")}</p>
          )}
          {devices.map((d) => (
            <div
              key={d.id}
              style={{
                display: "flex",
                alignItems: "center",
                gap: 12,
                flexWrap: "wrap",
                borderTop: "1px solid var(--ls-border, #d7d9e4)",
                paddingTop: 10,
              }}
            >
              <b>{d.label}</b>
              <small>{d.id.slice(0, 8)}</small>
              <strong>{states[d.state]}</strong>
              {d.last_seen_at && (
                <span>
                  {tr("最后在线", "Last seen")} ·{" "}
                  {new Date(d.last_seen_at).toLocaleString()}
                </span>
              )}
              {!["expired", "revoked"].includes(d.state) && (
                <>
                  <small>
                    {tr("到期", "Expires")} ·{" "}
                    {new Date(d.expires_at).toLocaleString()}
                  </small>
                  <button
                    className="oq-btn"
                    disabled={busy}
                    onClick={() =>
                      confirm === d.id
                        ? void request("revoke", { id: d.id })
                        : setConfirm(d.id)
                    }
                  >
                    {confirm === d.id
                      ? tr("确认撤销", "Confirm revocation")
                      : tr("撤销设备", "Revoke device")}
                  </button>
                  {confirm === d.id && (
                    <button className="oq-btn" onClick={() => setConfirm("")}>
                      {tr("取消", "Cancel")}
                    </button>
                  )}
                </>
              )}
            </div>
          ))}
        </div>
      )}
    </details>
  );
}
