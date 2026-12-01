"use client";

import Link from "next/link";
import { ExternalLink, ListTree, Plus, RefreshCw } from "lucide-react";
import { useEffect, useState, type FormEvent } from "react";

import type { ProviderInstallation } from "@/lib/control-api";
import type { CampaignRepository } from "@/lib/agent-campaign";
import { workPlanNextAction, workPlanStage, type BoardStage } from "@/lib/work-plan-board";
import { useUiLanguage, useWorkflowStatus } from "./ui-language-context";

type Installation = Pick<ProviderInstallation, "id" | "provider" | "repository_scope">;
type Summary = { id: string; title: string; state: "draft" | "approved"; revision: number };
export type ParentDraftOrigin = {
  analysis_id: string; revision: number; repository: string; issue_number: number; title: string;
  members: { installation_id: string; repository: string }[];
};
type Node = {
  key: string; repository: string; assignee_id?: string; title: string; description: string; scope: string;
  acceptance_criteria: string[]; depends_on: string[];
};
type Item = {
  id: string; node: Node; provider: "github" | "gitlab"; issue_state: "unpublished" | "queued" | "failed" | "published";
  issue_number?: number; issue_url?: string; agent_task_id?: string; agent_task_state?: string;
  draft_url?: string; draft_head_sha?: string;
  acceptance_state?: string; dependencies_ready: boolean; blocked_by: string[]; error_code?: string;
};
type Detail = Summary & {
  draft: { requirement: string; concurrency: number; orca_run_id?: string }; plan_sha256: string;
  aggregate_source?: { repository: string; issue_number: number; issue_url: string };
  retired_shared_execution?: boolean;
  joint_verification?: { heads: { key: string; head_sha: string }[] };
  items: Item[]; can_edit: boolean; can_approve: boolean; can_retry: boolean;
};

const panel = "rounded-xl border border-[var(--ls-line)] bg-[var(--ls-surface)] p-4 sm:p-5";
const button = "luminous-focus inline-flex min-h-10 items-center justify-center gap-2 rounded-lg border border-[var(--ls-line)] px-3 py-2 text-sm disabled:opacity-40";
const secondary = "text-sm text-[var(--ls-text-secondary)]";
const link = "luminous-focus inline-flex items-center gap-1 text-sm font-medium text-[var(--ls-accent)]";

async function api<T>(path: string, method: "GET" | "POST" | "PUT" = "GET", body?: unknown, signal?: AbortSignal): Promise<T> {
  const result = await fetch(path, { method, signal, cache: "no-store",
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
  });
  const data = await result.json().catch(() => ({}));
  if (!result.ok) throw new Error(data.error ?? `HTTP ${result.status}`);
  return data as T;
}

function draftTemplate() {
  return JSON.stringify({
    idempotency_key: crypto.randomUUID(),
    title: "",
    requirement: "",
    concurrency: 2,
    items: [{
      key: "first-deliverable", installation_id: "", repository: "", assignee_id: "", title: "",
      description: "", scope: "", acceptance_criteria: [""], depends_on: [],
    }],
  }, null, 2);
}

function parentTemplate(origin: ParentDraftOrigin) {
  return JSON.stringify({
    parent_issue: { analysis_id: origin.analysis_id, revision: origin.revision },
    idempotency_key: crypto.randomUUID(), title: origin.title, requirement: "", concurrency: 2,
    items: Array.from({ length: 2 }, (_, i) => ({
      key: "", installation_id: origin.members.length === 2 ? origin.members[i].installation_id : "",
      repository: origin.members.length === 2 ? origin.members[i].repository : "",
      assignee_id: "", title: "", description: "", scope: "", acceptance_criteria: [""], depends_on: [],
    })),
  }, null, 2);
}

export function WorkPlanManager({ org, canDraft, installations, origin }: { org: string; canDraft: boolean; installations: Installation[]; origin?: ParentDraftOrigin }) {
  const zh = useUiLanguage() === "zh-CN";
  const workflowStatus = useWorkflowStatus();
  const endpoint = `/api/tenants/${encodeURIComponent(org)}/work-plans`;
  const [plans, setPlans] = useState<Summary[]>([]);
  const [detail, setDetail] = useState<Detail>();
  const [raw, setRaw] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(true);
  const [listLoaded, setListLoaded] = useState(false);
  const [error, setError] = useState("");
  const [installation, setInstallation] = useState(installations[0]?.id ?? "");
  const [catalog, setCatalog] = useState<{ repositories: CampaignRepository[]; complete: boolean }>();
  const saved = detail ? JSON.stringify(detail.draft, null, 2) : undefined;
  const dirty = raw !== undefined && raw !== saved;

  useEffect(() => {
    const controller = new AbortController();
    api<{ work_plans: Summary[] }>(endpoint, "GET", undefined, controller.signal)
      .then(async result => {
        if (controller.signal.aborted) return;
        setPlans(result.work_plans);
        setListLoaded(true);
        if (result.work_plans[0]) {
          const first = await api<Detail>(`${endpoint}/${result.work_plans[0].id}`, "GET", undefined, controller.signal);
          if (!controller.signal.aborted) { setDetail(first); setRaw(first.can_edit ? JSON.stringify(first.draft, null, 2) : undefined); }
        }
      })
      .catch((err: Error) => { if (!controller.signal.aborted) setError(err.message); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [endpoint]);

  async function perform(action: () => Promise<void>) {
    setBusy(true);
    setError("");
    try { await action(); }
    catch (err) { setError(err instanceof Error ? err.message : zh ? "操作失败" : "Operation failed"); }
    finally { setBusy(false); }
  }

  function show(next: Detail) {
    setDetail(next);
    setRaw(next.can_edit ? JSON.stringify(next.draft, null, 2) : undefined);
  }

  async function refresh() {
    const [list, next] = await Promise.all([
      api<{ work_plans: Summary[] }>(endpoint),
      detail ? api<Detail>(`${endpoint}/${detail.id}`) : Promise.resolve(undefined),
    ]);
    setPlans(list.work_plans);
    setListLoaded(true);
    if (next) show(next);
  }

  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void perform(async () => {
      let value: unknown;
      try { value = JSON.parse(raw ?? ""); }
      catch { throw new Error(zh ? "请输入有效的 JSON 工作计划。" : "Enter a valid JSON work plan."); }
      const next = detail
        ? await api<Detail>(`${endpoint}/${detail.id}`, "PUT", { revision: detail.revision, draft: value })
        : await api<Detail>(endpoint, "POST", value);
      setPlans(items => [next, ...items.filter(item => item.id !== next.id)]);
      show(next);
    });
  }

  function approve() {
    if (!detail?.can_approve || dirty) return;
    void perform(async () => {
      const next = await api<Detail>(`${endpoint}/${detail.id}/approve`, "POST", {
        revision: detail.revision, plan_sha256: detail.plan_sha256,
      });
      setPlans(items => items.map(item => item.id === next.id ? next : item));
      show(next);
    });
  }

  function retry(item: Item) {
    if (!detail?.can_retry) return;
    void perform(async () => {
      await api(`${endpoint}/${detail.id}/items/${item.id}/retry`, "POST", {});
      show(await api<Detail>(`${endpoint}/${detail.id}`));
    });
  }

  const issueLabel = zh
    ? { unpublished: "未发单", queued: "等待发单", failed: "发单待确认", published: "已发单" }
    : { unpublished: "Not published", queued: "Queued", failed: "Publication unconfirmed", published: "Published" };
  const planLabel = zh ? { draft: "草稿", approved: "已批准" } : { draft: "Draft", approved: "Approved" };
  const issueError: Record<string, string> = zh ? {
    publication_actor_unavailable: "批准人不再拥有发布权限。可由当前管理员重试。",
    repository_unavailable: "仓库连接、范围或 Agent 策略不可用。恢复配置后重试。",
    repository_changed: "仓库连接目标已变化。核对原计划后重试。",
    provider_issue_unconfirmed: "未确认 Issue 回执。重试会先查已创建的 Issue。",
    provider_assignee_unconfirmed: "尚未确认负责人。请核对平台账号。如已发单，请在原 Issue 上确认开放状态及人员指派，再重试此项。",
    agent_admission_blocked: "Issue 已保留，Agent 任务尚未接收。重试不会重复建单。",
  } : {
    publication_actor_unavailable: "The approving operator no longer has permission. A current admin can retry.",
    repository_unavailable: "Restore the repository connection, scope or Agent policy, then retry.",
    repository_changed: "The provider route changed. Verify the original target before retrying.",
    provider_issue_unconfirmed: "The Issue receipt is unconfirmed. A retry checks for an existing Issue first.",
    provider_assignee_unconfirmed: "Check the provider account. If the Issue exists, confirm it is open and assigned to the approved account, then retry this item.",
    agent_admission_blocked: "The Issue is retained, but Agent intake is blocked. A retry does not create another Issue.",
  };

  return (
    <div className="space-y-5">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-semibold"><ListTree className="size-5" aria-hidden="true" />{zh ? "跨仓工作计划" : "Cross-repository work plans"}</h1>
          <p className={`mt-2 max-w-3xl ${secondary}`}>{zh ? "导入拆单 Bot 的计划，审阅每个仓库的交付范围与依赖。批准后发单，上游验收后才启动依赖任务。" : "Import a planner draft and review delivery scope and dependencies by repository. Approval publishes Issues. Accepted prerequisites release dependent work."}</p>
        </div>
        <div className="flex flex-wrap gap-2">
          <button className={button} disabled={busy || loading || dirty} onClick={() => void perform(refresh)}><RefreshCw className="size-4" aria-hidden="true" />{zh ? "刷新状态" : "Refresh status"}</button>
          {canDraft && <button className={button} disabled={busy || loading || dirty} onClick={() => { setError(""); setDetail(undefined); setRaw(draftTemplate()); }}><Plus className="size-4" aria-hidden="true" />{zh ? "导入 Bot 草稿" : "Import planner draft"}</button>}
        </div>
      </header>

      {canDraft && origin && (
        <section className={panel}>
          <h2 className="font-semibold">{zh ? "从总 Issue 创建联动计划" : "Work Plan from parent Issue"}</h2>
          <p className={`mt-1 break-words ${secondary}`}>{origin.repository} #{origin.issue_number} · r{origin.revision} · {origin.title}</p>
          {origin.members.length >= 2 ? (
            <>
              <p className={`mt-2 ${secondary}`}>{zh ? "从已登记的子仓选择交付仓库，按仓填写范围、验收标准和任务依赖。" : "Choose registered target repositories and define the scope, acceptance criteria, and task dependencies for each."}</p>
              <ul className="my-2 max-h-40 overflow-auto break-all text-xs">
                {origin.members.map(member => <li key={`${member.installation_id}/${member.repository}`}><code>{member.repository} · {member.installation_id}</code></li>)}
              </ul>
              <button className={button} disabled={busy || loading || dirty} onClick={() => { setDetail(undefined); setError(""); setRaw(parentTemplate(origin)); }}>{zh ? "填入总 Issue 草稿" : "Fill a parent Issue draft"}</button>
            </>
          ) : <p className={`mt-2 ${secondary}`}>{zh ? "未找到可用的关联仓库。请让工作空间管理员登记至少两个已验证的子仓。" : "No eligible group was found. Ask a workspace administrator to register at least two verified child repositories."}</p>}
        </section>
      )}

      {error && <p role="alert" className="rounded-lg border border-red-500/30 bg-red-500/5 p-3 text-sm">{error}</p>}

      <div className="space-y-4">
        <aside className={panel} aria-label={zh ? "工作计划列表" : "Work plan list"}>
          <h2 className="mb-3 font-semibold">{zh ? "工作计划" : "Work plans"}</h2>
          {loading ? <p className={secondary}>{zh ? "加载中…" : "Loading…"}</p> : !listLoaded ? <p className={secondary}>{zh ? "无法加载计划，请刷新重试。" : "Could not load plans. Refresh to retry."}</p> : plans.length === 0 ? <p className={secondary}>{zh ? (canDraft ? "暂无计划。使用上方“导入 Bot 草稿”创建计划。" : "暂无计划。请联系管理员或审核员创建计划。") : (canDraft ? "No work plans yet. Use Import planner draft above to create one." : "No work plans yet. Ask an admin or reviewer to create one.")}</p> : (
            <ul className="grid max-h-60 gap-2 overflow-y-auto sm:grid-cols-2 xl:grid-cols-3">{plans.map(plan => (
              <li key={plan.id}>
                <button className="luminous-focus block w-full break-words rounded-lg p-2 text-left text-sm hover:bg-[var(--ls-surface-muted)] aria-pressed:bg-[var(--ls-accent-soft)]" aria-pressed={detail?.id === plan.id}
                  disabled={busy || dirty} onClick={() => void perform(async () => show(await api<Detail>(`${endpoint}/${plan.id}`)))}>
                  <span className="block font-medium">{plan.title}</span><span className={secondary}>{planLabel[plan.state]} · r{plan.revision}</span>
                </button>
              </li>
            ))}</ul>
          )}
        </aside>

        <div className="min-w-0 space-y-4">
          {detail && (() => {
            const columns: { key: BoardStage; title: string; color: string }[] = [
              { key: "pending", title: zh ? "待处理" : "To do", color: "var(--ls-text-tertiary)" },
              { key: "attention", title: zh ? "受阻 · 需处理" : "Blocked · Needs attention", color: "var(--ls-warning)" },
              { key: "executing", title: zh ? "执行中" : "In progress", color: "var(--ls-accent)" },
              { key: "acceptance", title: zh ? "待验收" : "Awaiting acceptance", color: "var(--ls-info)" },
              { key: "accepted", title: zh ? "已验收" : "Accepted", color: "var(--ls-success)" },
            ];
            return <section className={panel} aria-labelledby="work-plan-board-title">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div><h2 id="work-plan-board-title" className="break-words text-lg font-semibold">{zh ? "工作看板" : "Work board"} · {detail.title}</h2>
                  <p className={`mt-1 ${secondary}`}>{zh ? "按当前发单、执行和验收状态查看；验收仅以当前验收凭据为准。" : "Track current publication, execution and acceptance. Only current acceptance evidence marks work accepted."}</p></div>
                <a href="#work-plan-details" className={link}>{zh ? "查看计划详情和操作" : "View plan details and actions"}</a>
              </div>
              <div className="mt-4 grid gap-3 sm:grid-cols-2 xl:grid-cols-5">
                {columns.map(column => {
                  const items = detail.items.filter(item => workPlanStage(item) === column.key);
                  return <section key={column.key} className="min-w-0 rounded-lg border border-[var(--ls-line)] bg-[var(--ls-surface-muted)] p-3" aria-label={`${column.title} (${items.length})`}>
                    <h3 className="flex items-center justify-between gap-2 text-sm font-semibold">
                      <span className="flex items-center gap-2"><span aria-hidden="true" className="size-2 shrink-0 rounded-full" style={{ backgroundColor: column.color }} />{column.title}</span>
                      <span aria-label={zh ? `${items.length} 项` : `${items.length} items`}>{items.length}</span>
                    </h3>
                    {items.length === 0 ? <p className={`mt-3 ${secondary}`}>{zh ? "此阶段暂无任务" : "No items in this stage"}</p> : <ul className="mt-3 space-y-2">{items.map(item => <li key={item.id} className="rounded-lg border border-[var(--ls-line)] bg-[var(--ls-surface)] p-3">
                      <h4 className="break-words text-sm font-semibold">{item.node.title}</h4>
                      <p className={`mt-1 break-all ${secondary}`}>{item.provider} / {item.node.repository}</p>
                      <p className={`mt-1 break-words ${secondary}`}>{issueLabel[item.issue_state]}{item.agent_task_state ? ` · ${workflowStatus(item.agent_task_state)}` : ""}{item.acceptance_state ? ` · ${item.acceptance_state === "stale_acceptance" ? (zh ? "验收凭据需刷新" : "Acceptance evidence needs refresh") : workflowStatus(item.acceptance_state)}` : ""}</p>
                      <p className={`mt-1 break-words ${secondary}`}>{zh ? "计划负责人" : "Planned assignee"} · {item.node.assignee_id ? `${item.provider === "github" ? "GitHub" : "GitLab"} ID ${item.node.assignee_id}` : (zh ? "未指派" : "Unassigned")}</p>
                      <p className="mt-2 text-sm"><span className="font-medium">{zh ? "下一步：" : "Next: "}</span>{workPlanNextAction(item, detail.state, zh)}</p>
                      <div className="mt-2 flex flex-wrap gap-x-3 gap-y-1">
                        <a className={link} href={`#work-plan-item-${item.id}`}>{zh ? "详情" : "Details"}</a>
                        {item.issue_url && <a className={link} href={item.issue_url} target="_blank" rel="noreferrer">Issue #{item.issue_number}<ExternalLink className="size-3" aria-hidden="true" /></a>}
                        {item.draft_url && <a className={link} href={item.draft_url} target="_blank" rel="noreferrer">Draft<ExternalLink className="size-3" aria-hidden="true" /></a>}
                        {item.agent_task_id && <Link className={link} href={`/${encodeURIComponent(org)}/agent-work?task=${encodeURIComponent(item.agent_task_id)}`}>{zh ? "Agent 任务" : "Agent work"}</Link>}
                      </div>
                    </li>)}</ul>}
                  </section>;
                })}
              </div>
            </section>;
          })()}
          {!detail && raw === undefined && !loading && plans.length > 0 && <p className={panel}>{zh ? "选择工作计划以查看看板。" : "Select a work plan to view its board."}</p>}

          {raw !== undefined && (
            <form className={`${panel} space-y-3`} onSubmit={save}>
              <div className="space-y-1">
                <label htmlFor="work-plan-draft" className="block font-semibold">{detail ? zh ? "编辑工作计划" : "Edit draft" : zh ? "粘贴 Bot 输出的 JSON" : "Paste the planner's JSON"}</label>
                <p className={secondary}>{zh ? "用 openreview-work-planner 生成草稿。需要指派员工时，在对应项的 assignee_id 填入目标平台的数字用户 ID（字符串）。保存后可预览，批准后发单。" : "Draft with openreview-work-planner. To assign an item, set assignee_id to the provider’s numeric user ID as a string. Save to preview and approve to publish."}</p>
              </div>
              <textarea id="work-plan-draft" spellCheck={false} rows={detail ? 8 : 14} value={raw} onChange={event => setRaw(event.target.value)}
                className="luminous-focus w-full rounded-lg border border-[var(--ls-line)] bg-[var(--ls-surface-muted)] p-3 font-mono text-xs" disabled={busy} />
              <div className="flex flex-wrap gap-2">
                <button type="submit" className={button} disabled={busy || !dirty}>{zh ? "保存草稿" : "Save draft"}</button>
                {dirty && <button type="button" className={button} disabled={busy} onClick={() => setRaw(saved)}>{zh ? "放弃未保存更改" : "Discard unsaved changes"}</button>}
              </div>
              {installations.length > 0 && (
                <details className={secondary}>
                  <summary className="cursor-pointer">{zh ? "查询已连接仓库及路由 ID" : "Look up connected repositories and routing IDs"}</summary>
                  <div className="my-2 flex flex-wrap gap-2">
                    <select aria-label={zh ? "连接" : "Installation"} value={installation} onChange={event => { setInstallation(event.target.value); setCatalog(undefined); }}
                      className="max-w-full rounded-lg border border-[var(--ls-line)] bg-[var(--ls-surface)] p-2" disabled={busy}>
                      {installations.map(item => <option key={item.id} value={item.id}>{item.provider} · {item.repository_scope}</option>)}
                    </select>
                    <button type="button" className={button} disabled={busy || !installation} onClick={() => void perform(async () => {
                      setCatalog(await api<{ repositories: CampaignRepository[]; complete: boolean }>(`/api/tenants/${encodeURIComponent(org)}/agent-campaign-repositories?installation_id=${encodeURIComponent(installation)}`));
                    })}>{zh ? "查询" : "Look up"}</button>
                  </div>
                  {catalog && <>
                    {!catalog.complete && <p>{zh ? "清单可能不完整，请刷新连接库存。" : "The inventory may be incomplete. Refresh the connection inventory."}</p>}
                    {catalog.repositories.length === 0 ? <p>{zh ? "没有可用仓库。" : "No repositories available."}</p> : <ul className="max-h-56 space-y-1 overflow-auto">{catalog.repositories.map(repo => <li key={repo.repository} className="break-all"><code>{repo.repository} · {repo.installation_id}</code></li>)}</ul>}
                  </>}
                </details>
              )}
            </form>
          )}

          {detail && (
            <section id="work-plan-details" className="space-y-3" aria-label={detail.title}>
              <div className={panel}>
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div>
                    <h2 className="break-words text-lg font-semibold">{detail.title}</h2>
                    <p className={secondary}>{planLabel[detail.state]} · r{detail.revision} · {zh ? "最大并行数" : "Concurrency"} {detail.draft.concurrency}</p>
                  </div>
                  {detail.can_approve && <button className={`${button} bg-[var(--ls-accent-soft)] text-[var(--ls-accent)]`} disabled={busy || dirty} onClick={approve}>
                    {zh ? `批准并发出 ${detail.items.length} 个 Issue` : `Approve and publish ${detail.items.length} Issues`}
                  </button>}
                </div>
                <p className={`mt-3 whitespace-pre-wrap break-words ${secondary}`}>{detail.draft.requirement}</p>
                {detail.draft.orca_run_id && (
                  <p className={`mt-3 break-all ${secondary}`}>
                    {zh ? "执行方式为 Orca 原生 Run" : "Execution uses native Orca Run"} <code>{detail.draft.orca_run_id}</code>
                  </p>
                )}
                {detail.retired_shared_execution && (
                  <p className={`mt-3 ${secondary}`}>
                    {zh ? "共享执行已停用。历史回执保留，不会继续派发。" : "Shared execution is retired. Historical receipts remain and no new dispatches will start."}
                  </p>
                )}
                {detail.aggregate_source && (
                  <div className={`mt-3 space-y-2 ${secondary}`}>
                    <a className={link} href={detail.aggregate_source.issue_url} target="_blank" rel="noreferrer">
                      {zh ? "总 Issue" : "Parent Issue"} · {detail.aggregate_source.repository} #{detail.aggregate_source.issue_number}
                      <ExternalLink className="size-3" aria-hidden="true" />
                    </a>
                    {detail.joint_verification ? (
                      <div>
                        <p>{zh ? "历史联调记录" : "Historical joint verification"}</p>
                        <ul>{detail.joint_verification.heads.map(head => <li key={head.key} className="break-all"><code>{head.key} · {head.head_sha}</code></li>)}</ul>
                        {!detail.joint_verification.heads.every(head => detail.items.some(item => item.node.key === head.key && item.draft_head_sha === head.head_sha)) && (
                          <p>{zh ? "凭据仅覆盖上述提交，不代表所有 Draft 已发布或通过验收。" : "This receipt covers only those commits. It does not imply every Draft was published or accepted."}</p>
                        )}
                      </div>
                    ) : !detail.retired_shared_execution && <p>{zh ? "各仓独立执行并分别交付，依赖按 Work Plan 放行。" : "Repositories execute and publish independently when their Work Plan prerequisites pass."}</p>}
                  </div>
                )}
              </div>
              {detail.items.map(item => (
                <article id={`work-plan-item-${item.id}`} className={panel} key={item.id}>
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0">
                      <p className={`break-all ${secondary}`}>{item.provider} / {item.node.repository} · <code>{item.node.key}</code></p>
                      <h3 className="mt-1 break-words font-semibold">{item.node.title}</h3>
                      {item.node.assignee_id && <p className={secondary}>{zh ? "计划负责人" : "Planned assignee"} · {item.provider === "github" ? "GitHub" : "GitLab"} ID {item.node.assignee_id}</p>}
                    </div>
                    <span className={secondary}>{issueLabel[item.issue_state]}</span>
                  </div>
                  {item.node.depends_on.length > 0 && (
                    <p className={`mt-2 break-words ${secondary}`}>
                      {item.dependencies_ready
                        ? (zh ? "上游验收通过" : "Prerequisites accepted")
                        : (zh ? "等待上游验收" : "Waiting on acceptance")} · {(item.dependencies_ready ? item.node.depends_on : item.blocked_by).join(", ")}
                    </p>
                  )}
                  <details className="mt-3 text-sm">
                    <summary className="cursor-pointer font-medium">{zh ? "实施范围和验收" : "Scope and acceptance"}</summary>
                    <p className="mt-2 whitespace-pre-wrap break-words">{item.node.description}</p>
                    <p className={`mt-1 whitespace-pre-wrap break-words ${secondary}`}>{item.node.scope}</p>
                    <ul className="mt-2 list-disc space-y-1 pl-5">{item.node.acceptance_criteria.map(criterion => <li key={criterion} className="break-words">{criterion}</li>)}</ul>
                  </details>
                  <div className="mt-3 flex flex-wrap items-center gap-3">
                    {item.issue_url && <a className={link} href={item.issue_url} target="_blank" rel="noreferrer">Issue #{item.issue_number} <ExternalLink className="size-3" aria-hidden="true" /></a>}
                    {item.draft_url && <a className={link} href={item.draft_url} target="_blank" rel="noreferrer">{zh ? "查看 Draft PR/MR" : "Open Draft PR/MR"} <ExternalLink className="size-3" aria-hidden="true" /></a>}
                    {item.agent_task_id && <Link className={link} href={`/${encodeURIComponent(org)}/agent-work?task=${encodeURIComponent(item.agent_task_id)}`}>{zh ? "Agent 任务" : "Agent task"} · {workflowStatus(item.agent_task_state ?? "")}</Link>}
                    {item.acceptance_state && <span className={secondary}>{item.acceptance_state === "stale_acceptance" ? (zh ? "验收凭据需刷新" : "Acceptance evidence needs refresh") : workflowStatus(item.acceptance_state)}</span>}
                    {detail.can_retry && !item.agent_task_id && item.error_code && <button className={button} disabled={busy} onClick={() => retry(item)}>{zh ? "重试此项" : "Retry this item"}</button>}
                  </div>
                  {item.error_code && <p className={`mt-2 ${secondary}`}>{issueError[item.error_code] ?? item.error_code}</p>}
                </article>
              ))}
            </section>
          )}
        </div>
      </div>
    </div>
  );
}
