"use client";
import { useRouter, useSearchParams } from "next/navigation";
import Link from "next/link";
import { useState, useRef } from "react";
import {
  Activity,
  BookOpen,
  Boxes,
  GitBranch,
  GitPullRequest,
  ScanSearch,
  Workflow,
  Plus,
  Search,
  ArrowRight,
  History,
  FileText,
  RefreshCw,
} from "lucide-react";
import { useUiLanguage } from "../ui-language-context";
import { Notice, Tag, Empty, useCopy } from "./shared";
import { SkillScreens } from "./skill-screens";
import { RuleScreens } from "./rule-screens";
import {
  type ConsoleData,
  type Command,
  type ScreenProps,
  type Repo,
  type Group,
  repoKey,
  stageLabel,
  statusLabel,
} from "./policy-types";
import "./governance.css";

export function Governance({ org, data: initial }: { org: string; data?: ConsoleData }) {
  const tr = useCopy(),
    router = useRouter(),
    params = useSearchParams(),
    [message, setMessage] = useState(""),
    [busy, setBusy] = useState(false),
    lock = useRef(false);
  const [pages, setPages] = useState<Partial<ConsoleData>>({});
  const data = initial ? { ...initial, ...pages } : undefined;
  const tab = params.get("tab") || "repos",
    id = params.get("id") || "",
    branch = params.get("branch") ?? "main";
  const root = "/" + encodeURIComponent(org),
    base = root + "/agent-work?view=governance";
  const key = params.get("repo"),
    repo = key ? data?.repos.find((r) => repoKey(r) === key) : data?.repos[0];
  const skill = data?.skills.find((s) => s.id === id),
    binding = data?.bindings.find((b) => b.id === params.get("binding"));
  const url = (target: string, item = "", bind = "", r = repo, b = branch) =>
    base +
    "&" +
    new URLSearchParams({
      tab: target,
      ...(r ? { repo: repoKey(r) } : {}),
      branch: b,
      ...(item ? { id: item } : {}),
      ...(bind ? { binding: bind } : {}),
    });
  const go = (target: string, item = "", bind = "") => {
    setMessage("");
    router.push(url(target, item, bind));
  };
  const run: Command = async (payload, endpoint = "skill-console") => {
    if (lock.current) return;
    lock.current = true;
    setBusy(true);
    setMessage("");
    try {
      const res = await fetch("/api/tenants/" + encodeURIComponent(org) + "/" + endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      if (!res.ok) {
        setMessage(
          res.status === 409
            ? tr(
                "版本或绑定冲突。请检查现有绑定、审批人和版本，再刷新重试。",
                "Conflict. Check bindings, reviewer and revision before retrying.",
              )
            : res.status === 403
              ? tr("当前账号无操作权限。", "Insufficient permissions.")
              : payload.action === "import"
                ? tr(
                    "无法读取镜像。核对仓库授权、提交和 Skill 目录。",
                    "Check the mirror, commit and Skill directory.",
                  )
                : tr(
                    "未完成操作，请检查输入、仓库权限或服务状态。",
                    "Check input, repository access and service status.",
                  ),
        );
        return;
      }
      const result = await res.json();
      if (payload.action === "list" && data) {
        const key = String(payload.collection) as keyof ConsoleData,
          rows = data[key];
        if (Array.isArray(rows) && Array.isArray(result[key])) {
          const items = [...rows, ...result[key]];
          const unique = new Map(
            items.map((x) => [
              x.id ||
                x.seq ||
                JSON.stringify([x.provider, x.api_base_url, x.repository, x.skill_id, x.stage]),
              x,
            ]),
          );
          setPages({
            ...pages,
            [key]: [...unique.values()],
            more: { ...data.more, [key]: !!result.more[key] },
          });
        }
      } else if (!["preview", "import", "score", "batchPreview"].includes(String(payload.action))) {
        setPages({});
        router.refresh();
        setMessage(tr("已保存", "Saved"));
      }
      return result;
    } catch {
      setMessage(tr("连接失败，请刷新核对操作结果。", "Connection failed. Refresh to check the result."));
    } finally {
      lock.current = false;
      setBusy(false);
    }
  };
  const tabs = [
    ["repos", GitBranch, tr("仓库策略", "Repositories"), ["repos", "bind", "attach"]],
    ["rules", BookOpen, tr("规则库", "Rules"), ["rules", "edit"]],
    ["skills", Boxes, tr("Skills 中心", "Skills"), ["skills", "author", "import", "published"]],
    ["preview", ScanSearch, tr("匹配预览", "Preview"), ["preview"]],
    ["approvals", GitPullRequest, tr("版本与审批", "Approvals"), ["approvals", "decision", "rollback"]],
    ["runs", Activity, tr("执行记录", "Execution"), ["runs", "review", "dispatch"]],
  ] as const;
  const active = tabs.find(([, , , items]) => (items as readonly string[]).includes(tab)) || tabs[0];
  if (!data)
    return (
      <div className="oq-stack">
        <Notice>
          {tr(
            "策略数据不可用。需要规则管理员或工作区管理权限及有效的服务连接。",
            "Policy data unavailable. Check your management permissions and service connection.",
          )}
        </Notice>
        <Link href={root + "/agent-work?view=policy"}>{tr("返回分发策略", "Back to routing")}</Link>
      </div>
    );
  const props = { data, org, tab, id, skill, binding, repo, branch, run, go };
  return (
    <div className="oq-gov">
      <header className="oq-head">
        <div>
          <h1>{active[2]}</h1>
          <p>
            {active[0] === "repos"
              ? tr(
                  "选择仓库，查看继承的规则、关联的 Skills 和实际使用的版本。",
                  "Inspect rules, pinned Skills and executions for a repository.",
                )
              : tr(
                  "工作区内发布，按仓库和执行阶段应用。",
                  "Publish in the workspace and apply by repository and stage.",
                )}
          </p>
        </div>
        <div className="oq-actions">
          <button
            type="button"
            className="oq-btn"
            aria-label={tr("刷新", "Refresh")}
            onClick={() => {
              setPages({});
              router.refresh();
            }}
          >
            <RefreshCw />
          </button>
          {active[0] === "skills" ? (
            <>
              <button className="oq-btn" onClick={() => go("author")}>
                <Plus />
                {tr("自建 Skill", "New Skill")}
              </button>
              <button className="oq-btn primary" onClick={() => go("import")}>
                {tr("导入 Skill", "Import Skill")}
              </button>
            </>
          ) : (
            <button className="oq-btn primary" onClick={() => go("preview")}>
              <ScanSearch />
              {tr("预览匹配", "Preview")}
            </button>
          )}
        </div>
      </header>
      <nav className="oq-tabs">
        {tabs.map(([k, I, label]) => (
          <Link
            key={k}
            href={url(k)}
            onClick={() => setMessage("")}
            aria-current={active[0] === k ? "page" : undefined}
          >
            <I />
            {label}
          </Link>
        ))}
        <Link href={root + "/agent-work?view=policy"}>
          <Workflow />
          {tr("Issue 自动分发", "Issue routing")}
        </Link>
      </nav>
      {tab !== "repos" && (
        <form
          className="oq-actions gp-target"
          key={repoKeyOrEmpty(repo) + branch}
          onSubmit={(e) => {
            e.preventDefault();
            const f = new FormData(e.currentTarget);
            router.push(
              url(
                tab,
                id,
                "",
                data.repos.find((r) => repoKey(r) === f.get("repo")),
                String(f.get("branch")).trim(),
              ),
            );
          }}
        >
          <GitBranch />
          <select
            aria-label={tr("切换仓库", "Repository")}
            name="repo"
            value={repoKeyOrEmpty(repo)}
            onChange={(e) =>
              router.push(
                url(
                  tab === "import" ? "import" : "repos",
                  "",
                  "",
                  data.repos.find((r) => repoKey(r) === e.target.value),
                ),
              )
            }
          >
            {!repo && <option value="">—</option>}
            {data.repos.map((r) => (
              <option key={repoKey(r)} value={repoKey(r)}>
                {r.repository} · {r.api_base_url}
              </option>
            ))}
          </select>
          <input
            aria-label={tr("目标分支", "Target branch")}
            name="branch"
            required
            pattern="[^ ]+"
            defaultValue={branch}
          />
          <button className="oq-btn">{tr("切换分支", "Set branch")}</button>
        </form>
      )}
      {message && (
        <p role="status" className="gp-result">
          {message}
        </p>
      )}
      <fieldset disabled={busy} key={[tab, id, binding?.id, repoKeyOrEmpty(repo), branch].join("|")}>
        {tab === "repos" ? (
          <Repositories {...props} select={(r) => router.push(url("repos", "", "", r))} />
        ) : ["rules", "edit", "bind", "preview"].includes(tab) ? (
          <RuleScreens {...props} />
        ) : active[0] === "runs" ? (
          <Runs {...props} />
        ) : (
          <SkillScreens {...props} />
        )}
      </fieldset>
      <div className="oq-actions gp-pages">
        {Object.keys(data.more)
          .filter((k) => data.more[k])
          .map((k) => {
            const items = data[k as keyof ConsoleData];
            const names: Record<string, string> = {
              skills: "Skill 版本",
              rules: "规则",
              bindings: "绑定",
              scopes: "范围",
              rollbacks: "回退记录",
              events: "操作",
              reviews: "审查",
              attempts: "派单",
              turns: "分析记录",
              usage: "使用统计",
            };
            return Array.isArray(items) ? (
              <button
                key={k}
                disabled={busy}
                className="oq-btn"
                onClick={() => run({ action: "list", collection: k, offset: items.length })}
              >
                {tr("加载更多" + names[k], "Load more " + k)} · {items.length}
              </button>
            ) : null;
          })}
      </div>
    </div>
  );
}
function repoKeyOrEmpty(r?: Repo) {
  return r ? repoKey(r) : "";
}
function Repositories({ data, repo, go, branch, select, org }: ScreenProps & { select: (r: Repo) => void }) {
  const tr = useCopy(),
    zh = useUiLanguage() === "zh-CN",
    [q, filter] = useState("");
  const bindings = data.bindings.filter(
    (b) =>
      b.active &&
      repo &&
      (!b.repository || repoKey(b) === repoKey(repo)) &&
      (!b.branch || b.branch === branch),
  );
  const rules = data.scopes.filter(
    (b) =>
      b.scope_kind === "tenant" ||
      (repo &&
        b.scope_ref === repo.repository &&
        (!b.scope_provider ||
          (b.scope_provider === repo.provider && b.scope_api_base_url === repo.api_base_url))),
  );
  return (
    <div className="oq-grid gp-repos">
      <section className="oq-panel oq-stack">
        <h3>
          <GitBranch />
          {tr("已接入仓库", "Repositories")} · {data.repos.length}
        </h3>
        <label className="oq-actions">
          <Search />
          <input
            placeholder={tr("搜索仓库", "Find repository")}
            value={q}
            onChange={(e) => filter(e.target.value)}
          />
        </label>
        <div className="gp-list">
          {data.repos
            .filter((r) => repoKey(r).toLowerCase().includes(q.toLowerCase()))
            .map((r) => (
              <button
                className="oq-tile"
                key={repoKey(r)}
                onClick={() => select(r)}
                aria-current={repo && repoKey(r) === repoKey(repo) ? "true" : undefined}
              >
                <GitBranch />
                <span>
                  <strong>{r.repository}</strong>
                  <small>
                    {r.provider} · {r.api_base_url}
                  </small>
                </span>
                <ArrowRight />
              </button>
            ))}
        </div>
        <Link href={"/" + encodeURIComponent(org) + "/connect"}>{tr("管理仓库授权", "Manage access")} →</Link>
      </section>
      <section className="oq-panel oq-stack">
        {!repo ? (
          <Empty>
            {tr("请选择已授权仓库，或先同步仓库清单。", "Select a repository or sync the inventory.")}
          </Empty>
        ) : (
          <>
            <div className="oq-between">
              <h2>{repo.repository}</h2>
              <button className="oq-btn" onClick={() => go("bind")}>
                {tr("编辑绑定", "Edit bindings")}
              </button>
            </div>
            <small>
              {repo.api_base_url}　/　{branch}
            </small>
            <hr />
            <div className="oq-between">
              <h3>
                <BookOpen />
                {tr("审查规则", "Review rules")}
              </h3>
              <button onClick={() => go("rules")}>{tr("管理规则", "Manage rules")} →</button>
            </div>
            <small>
              {tr(
                "下表包含所有分支的配置。通过匹配预览核对实际生效的版本。",
                "All branches shown. Use preview to verify effective versions.",
              )}
            </small>
            <div className="gp-table">
              <table>
                <thead>
                  <tr>
                    {[
                      tr("规则集", "Rules"),
                      tr("来源", "Scope"),
                      tr("分支 / 路径", "Branch / path"),
                      tr("状态", "Status"),
                    ].map((t) => (
                      <th key={t}>{t}</th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {rules.map((b) => {
                    const v = data.rules.find((r) => r.id === b.rule_version_id);
                    return (
                      <tr key={b.id}>
                        <td>
                          <button onClick={() => go("rules", b.rule_version_id)}>
                            {v ? v.name + " v" + v.version : b.rule_version_id}
                          </button>
                        </td>
                        <td>
                          {b.scope_kind === "tenant"
                            ? tr("工作区继承", "Workspace")
                            : tr("仓库新增", "Repository")}
                        </td>
                        <td>
                          {b.target_branch_glob || "*"} · {b.path_include_glob || "**"}
                          {b.path_exclude_glob ? " − " + b.path_exclude_glob : ""}
                        </td>
                        <td>
                          <Tag tone={b.state === "active" ? "green" : "gold"}>{statusLabel(b.state, zh)}</Tag>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
            {!rules.length && <small>{tr("尚未绑定规则集", "No rule bindings")}</small>}
            <div className="oq-between">
              <h3>
                <Boxes />
                {tr("阶段与 Skills", "Skills by stage")}
              </h3>
              <button onClick={() => go("attach")}>＋ {tr("关联 Skill", "Attach Skill")}</button>
            </div>
            <div className="oq-tiles">
              {bindings.map((b) => (
                <button className="oq-tile" key={b.id} onClick={() => go("attach", b.skill_id, b.id)}>
                  <Boxes />
                  <span>
                    <strong>
                      {b.name} v{data.skills.find((s) => s.id === b.skill_id)?.version}
                    </strong>
                    <small>
                      {!b.repository && <Tag>{tr("工作区继承", "Inherited")}</Tag>} {stageLabel(b.stage, zh)}{" "}
                      · {b.required ? tr("必需", "Required") : tr("可选", "Optional")} {b.rule_key}
                    </small>
                  </span>
                  <ArrowRight />
                </button>
              ))}
            </div>
            {!bindings.length && (
              <small>{tr("当前分支没有已启用的 Skill", "No active Skills for this branch")}</small>
            )}
            <button className="oq-tile gp-callout" onClick={() => go("runs")}>
              <History />
              <span>{tr("查看本仓库的分组审查和 Orca 分发记录", "View grouped reviews and dispatches")}</span>
              <ArrowRight />
            </button>
          </>
        )}
      </section>
    </div>
  );
}
export function Groups({ groups }: { groups: Group[] }) {
  const tr = useCopy(),
    zh = useUiLanguage() === "zh-CN";
  return (
    <>
      {groups.map((g, i) => (
        <article key={i} className="gp-group oq-stack">
          <div className="oq-between">
            <h3>
              {g.paths.length
                ? String.fromCharCode(65 + i) + " · " + g.paths.length + " " + tr("个文件", "files")
                : tr("仓库级", "Repository scope")}
            </h3>
            <Tag tone={g.status === "completed" ? "green" : "gold"}>{statusLabel(g.status, zh)}</Tag>
          </div>
          {g.paths.length > 0 && <pre>{g.paths.join("\n")}</pre>}
          {g.paths.length > 0 && (
            <span>
              {tr("规则", "Rules")}　{g.rules.join(" · ") || tr("系统默认", "System defaults")}
            </span>
          )}
          {g.reason && (
            <Notice>
              {g.reason === "executor"
                ? tr("执行器失败", "Executor failed")
                : g.reason === "criteria"
                  ? tr("必需检查项超过验证器的 20 项上限", "More than 20 required checks")
                  : tr(
                      "必需资料不可用或超过 48 KiB / 16 份上限",
                      "Required material unavailable or over the 48 KiB / 16 item budget",
                    )}
            </Notice>
          )}
          {!g.skills.length && <small>{tr("未匹配 Skill", "No matching Skills")}</small>}
          {g.skills.map((s) => (
            <div key={s.name}>
              {s.workspace && <Tag>{tr("工作区继承", "Inherited")}</Tag>}{" "}
              <strong>
                {s.name} v{s.version}
              </strong>{" "}
              · {s.reference || "SKILL.md"}
              <small>SHA256　{s.digest}</small>
              {s.checks?.map((c) => (
                <small key={c.key}>
                  {s.required ? tr("必查", "Required") : tr("可选", "Optional")} · {c.key} → {c.contains}
                </small>
              ))}
            </div>
          ))}
          {g.proofs?.map((p) => (
            <small key={p.label}>
              ✓ {p.label} · {p.path} L{p.line}
              {p.observation && <span> · {p.observation}</span>}
            </small>
          ))}
          {g.missing?.length ? (
            <Notice>
              {tr("缺少证据", "Missing evidence")} · {g.missing.join(", ")}
            </Notice>
          ) : null}
          {g.skipped?.length ? (
            <small>
              {tr("已跳过", "Skipped")} {g.skipped.join(", ")}
            </small>
          ) : null}
          {g.status === "completed" && (
            <span>
              {tr("返回问题", "Findings")}　{g.evidence}
            </span>
          )}
        </article>
      ))}
    </>
  );
}
function Runs({ data, repo, go, org, id, tab, run }: ScreenProps) {
  const tr = useCopy(),
    root = "/" + encodeURIComponent(org),
    match = (r: Repo) => repo && repoKey(r) === repoKey(repo);
  const reviews = data.reviews.filter(match),
    attempts = data.attempts.filter(match);
  const review = tab === "dispatch" ? undefined : id ? reviews.find((r) => r.id === id) : reviews[0],
    attempt = review ? undefined : id ? attempts.find((a) => a.id === id) : attempts[0];
  return (
    <div className="oq-grid gp-repos">
      <section className="oq-panel oq-stack">
        <h3>
          <FileText />
          {tr("分组审查", "Reviews")}
        </h3>
        {reviews.map((r) => (
          <button
            className="oq-tile"
            key={r.id}
            onClick={() => go("review", r.id)}
            aria-current={review === r ? "true" : undefined}
          >
            #{r.review_number} · {r.head_sha.slice(0, 8)}
            <ArrowRight />
          </button>
        ))}
        <h3>
          <Workflow />
          {tr("任务分发", "Dispatches")}
        </h3>
        {attempts.map((a) => (
          <button
            className="oq-tile"
            key={a.id}
            onClick={() => go("dispatch", a.id)}
            aria-current={attempt === a ? "true" : undefined}
          >
            #{a.origin_number} · {a.state} · {a.id.slice(0, 8)}
            <ArrowRight />
          </button>
        ))}
        {data.turns.filter(match).map((t) => (
          <article key={t.id} className="gp-group">
            <strong>
              #{t.origin_number} · {t.purpose} · {t.state}
            </strong>
            {t.skill_missing.length > 0 && (
              <Notice>
                {tr("缺少证据", "Missing evidence")} · {t.skill_missing.join(", ")}
              </Notice>
            )}
            {t.skill_skipped.length > 0 && (
              <small>
                {tr("超限或不可用，已跳过", "Unavailable or over budget")} · {t.skill_skipped.join(", ")}
              </small>
            )}
          </article>
        ))}
        <Link href={root + "/agent-work?view=nodes"}>{tr("查看节点容量", "View capacity")} →</Link>
      </section>
      <section className="oq-panel oq-stack">
        {review ? (
          <>
            <h2>PR / MR #{review.review_number}</h2>
            <Groups groups={review.groups} />
            <Link className="oq-btn primary" href={root + "/reviews/" + review.id + "?tab=findings"}>
              {tr("核对审查证据", "Review findings")}
            </Link>
          </>
        ) : attempt ? (
          <>
            <h2>
              #{attempt.origin_number} · {attempt.task_state}
            </h2>
            <Tag>{attempt.state}</Tag>
            {attempt.retry_node && (
              <Notice>
                {tr("已提交改派，目标节点", "Retry queued for")} {attempt.retry_node} · {attempt.retry_note}
              </Notice>
            )}
            {!attempt.retry_node &&
              attempt.task_state === "needs_attention" &&
              attempt.state === "needs_attention" &&
              [
                "required_skill_unavailable",
                "agent_adapter_dispatch_failed",
                "agent_executor_not_configured",
              ].includes(attempt.error_code) &&
              data.nodes && (
                <form
                  className="oq-stack gp-group"
                  onSubmit={async (e) => {
                    e.preventDefault();
                    const f = new FormData(e.currentTarget);
                    const [node, runID] = JSON.parse(String(f.get("node")));
                    await run({
                      action: "retry",
                      id: attempt.id,
                      revision: attempt.revision,
                      node,
                      run: runID,
                      note: f.get("note"),
                    });
                  }}
                >
                  <h3>{tr("人工改派", "Reassign before launch")}</h3>
                  <label>
                    {tr("选择可用节点", "Target node")}
                    <select name="node" required defaultValue="">
                      <option value="">—</option>
                      {data.nodes
                        .filter(
                          (n) =>
                            n.repository === attempt.repository &&
                            n.installation === attempt.installation_id &&
                            n.active < (n.effective_capacity ?? n.capacity) &&
                            n.state === "ready" &&
                            !n.pending,
                        )
                        .map((n) => (
                          <option key={n.node + n.run} value={JSON.stringify([n.node, n.run])}>
                            {n.node} / {n.run} · {n.active}/{n.effective_capacity ?? n.capacity}
                          </option>
                        ))}
                    </select>
                  </label>
                  <label>
                    {tr("处理说明", "Reason")}
                    <textarea name="note" required />
                  </label>
                  <small>
                    {tr(
                      "仅限执行器未启动且仍有尝试额度的任务，保留原计划及版本。",
                      "Only unstarted attempts within budget can be retried. Keeps the approved plan and versions.",
                    )}
                  </small>
                  <button className="oq-btn primary">{tr("确认并重试", "Confirm retry")}</button>
                </form>
              )}
            <pre>
              {[attempt.node_name, attempt.run_id, attempt.dispatch_id].filter(Boolean).join(" / ") ||
                tr("尚无 Orca 分发回执", "No Orca receipt")}
            </pre>
            {!!attempt.skill_skipped?.length && (
              <Notice>
                {tr("超限或不可用，已跳过", "Unavailable or over budget")} ·{" "}
                {attempt.skill_skipped.join(", ")}
              </Notice>
            )}
            {attempt.error_code && <Notice>{attempt.error_code}</Notice>}
            <h3>{tr("计划冻结的版本", "Pinned at plan time")}</h3>
            {attempt.skill_manifest?.map((s) => (
              <div key={s.name + s.stage}>
                {s.name} v{s.version} · {s.stage}
                <small>{s.digest}</small>
              </div>
            ))}
            <Link className="oq-btn primary" href={root + "/agent-work?view=trace&task=" + attempt.task}>
              {tr("查看执行链路与人工处理", "Trace & human actions")}
            </Link>
          </>
        ) : (
          <Empty>{tr("本仓库暂无可显示的运行记录", "No runs for this repository")}</Empty>
        )}
      </section>
    </div>
  );
}
