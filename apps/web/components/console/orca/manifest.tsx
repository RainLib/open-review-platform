"use client";
import { useState } from "react";
import { useCopy } from "./shared";

type Entry = {
  path: string;
  change: "add" | "delete" | "modify" | "write";
  layer: "pending" | "committed";
  size: number;
  sha256?: string;
};
type Page = {
  digest: string;
  receipt: string;
  paths: number;
  total: number;
  offset: number;
  entries: Entry[];
};

export function CheckpointFiles({
  org,
  task,
  checkpoint,
}: {
  org: string;
  task: string;
  checkpoint: string;
}) {
  const receipt = /^Personal handback ([0-9a-f-]{36})\./.exec(checkpoint)?.[1];
  const digest = /Worktree SHA-256 ([0-9a-f]{64})\./.exec(checkpoint)?.[1];
  return receipt && digest ? (
    <Manifest
      key={org + receipt + digest}
      org={org}
      task={task}
      receipt={receipt}
      digest={digest}
    />
  ) : null;
}

export function Manifest({
  org,
  task,
  receipt,
  digest,
}: {
  org: string;
  task: string;
  receipt: string;
  digest: string;
}) {
  const tr = useCopy();
  const [page, setPage] = useState<Page>();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const [open, setOpen] = useState(false);
  const actions = {
    add: tr("新增", "Added"),
    modify: tr("修改", "Modified"),
    delete: tr("删除", "Deleted"),
    write: tr("写入（旧快照）", "Write (legacy)"),
  };
  async function read(offset: number) {
    if (busy) return;
    setBusy(true);
    setFailed(false);
    try {
      const query = new URLSearchParams({
        section: "manifest",
        task,
        receipt,
        offset: String(offset),
      });
      const r = await fetch(
        "/api/tenants/" + encodeURIComponent(org) + "/orca-operations?" + query,
        { cache: "no-store" },
      );
      if (!r.ok) throw Error();
      const next: Page = await r.json();
      if (
        next.digest !== digest ||
        next.receipt !== receipt ||
        next.offset !== offset ||
        !Array.isArray(next.entries)
      )
        throw Error();
      setPage(next);
    } catch {
      setFailed(true);
      setPage(undefined);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="oq-stack" style={{ minWidth: 0, overflowWrap: "anywhere" }}>
      <div>
        <button
          type="button"
          className="oq-btn"
          aria-expanded={open}
          onClick={() => {
            setOpen(!open);
            if (!open) void read(0);
          }}
        >
          {open
            ? tr("收起文件清单", "Hide file list")
            : tr("查看全部回交文件", "Review all returned files")}
        </button>
      </div>
      {open && (
        <div className="oq-stack" aria-busy={busy}>
          {busy && <small>{tr("正在核对快照…", "Checking snapshot…")}</small>}
          {failed && (
            <button
              type="button"
              className="oq-btn"
              onClick={() => void read(0)}
            >
              {tr("读取失败，重新核对快照", "Could not load. Recheck snapshot")}
            </button>
          )}
          {page && (
            <>
              <strong>
                {page.paths} {tr("个路径", "paths")} · {page.total}{" "}
                {tr("条变更", "changes")}
              </strong>
              <small style={{ wordBreak: "break-all" }}>
                SHA-256 {page.digest}
              </small>
              <div
                style={{ maxHeight: "22rem", overflowY: "auto" }}
                key={page.offset}
              >
                {page.entries.map((row) => (
                  <div
                    key={row.layer + row.path}
                    style={{
                      borderTop: "1px solid #8883",
                      padding: "9px 2px",
                      display: "grid",
                      gap: 4,
                    }}
                  >
                    <small>
                      {row.layer === "pending"
                        ? tr("工作区", "Working tree")
                        : tr("已提交", "Committed")}{" "}
                      · {actions[row.change]}
                      {row.change !== "delete" ? " · " + row.size + " B" : ""}
                    </small>
                    <span style={{ whiteSpace: "pre-wrap" }}>{row.path}</span>
                    {row.sha256 && (
                      <details>
                        <summary style={{ cursor: "pointer" }}>
                          SHA-256 · {row.sha256.slice(0, 12)}
                        </summary>
                        <small style={{ wordBreak: "break-all" }}>
                          {row.sha256}
                        </small>
                      </details>
                    )}
                  </div>
                ))}
              </div>
              <div className="oq-between">
                <button
                  type="button"
                  className="oq-btn"
                  disabled={busy || !page.offset}
                  onClick={() => void read(Math.max(0, page.offset - 50))}
                >
                  {tr("上一页文件", "Previous files")}
                </button>
                <small>
                  {page.offset + 1}–{page.offset + page.entries.length} /{" "}
                  {page.total}
                </small>
                <button
                  type="button"
                  className="oq-btn"
                  disabled={
                    busy || page.offset + page.entries.length >= page.total
                  }
                  onClick={() => void read(page.offset + page.entries.length)}
                >
                  {tr("下一页文件", "Next files")}
                </button>
              </div>
            </>
          )}
        </div>
      )}
    </div>
  );
}
