"use client";
import Link from "next/link";
import { useState } from "react";
import { BookOpen, ScanSearch, ArrowRight, Plus } from "lucide-react";
import { useUiLanguage } from "../ui-language-context";
import { type Group, type ScreenProps, scope, stageLabel, statusLabel } from "./policy-types";
import { Groups } from "./governance";
import { Notice, Tag, Empty, useCopy } from "./shared";
export function RuleScreens({ data, org, repo, branch, run, go, id, tab }: ScreenProps) {
  const zh = useUiLanguage() === "zh-CN",
    tr = useCopy(),
    [stage, choose] = useState("review"),
    [groups, set] = useState<Group[]>(),
    [pending, invalid] = useState(false);
  const root = "/" + encodeURIComponent(org) + "/rules",
    selected = data.rules.find((r) => r.id === id);
  if (tab === "preview")
    return (
      <div className="oq-grid oq-detail">
        <form
          className="oq-panel oq-stack"
          onChange={() => {
            set(undefined);
            invalid(false);
          }}
          onSubmit={async (e) => {
            e.preventDefault();
            if (!repo) return;
            const f = new FormData(e.currentTarget);
            const paths = String(f.get("paths"))
              .split("\n")
              .map((p) => p.trim())
              .filter(Boolean);
            const result = await run({
              action: "preview",
              stage,
              ...scope(repo),
              branch,
              paths,
              review: Number(f.get("review")),
            });
            set(result?.groups);
            invalid(!result);
          }}
        >
          <h2>{tr("策略匹配预览", "Preview effective policy")}</h2>
          <label>
            {tr("执行阶段", "Stage")}
            <select name="preview-stage" value={stage} onChange={(e) => choose(e.target.value)}>
              {["review", "plan", "develop", "verify", "repair"].map((k) => (
                <option key={k} value={k}>
                  {stageLabel(k, zh)}
                </option>
              ))}
            </select>
          </label>
          {stage === "review" ? (
            <>
              <label>
                {tr("PR / MR 编号（灰度分流）", "PR / MR number for rollout selection")}
                <input name="review" min={0} type="number" defaultValue={0} />
              </label>
              <label>
                {tr("变更路径，每行一个", "Changed paths, one per line")}
                <textarea name="paths" rows={6} required placeholder={"src/sync/retry.ts\ndocs/offline.md"} />
              </label>
            </>
          ) : (
            <small>
              {tr(
                "按仓库和目标分支解析该阶段，无需变更文件。",
                "This stage uses repository and target branch only.",
              )}
            </small>
          )}
          <Notice>
            {tr(
              "只预览已保存的配置，不创建任务，不调用模型。",
              "Preview saved policies without creating a task or invoking a model.",
            )}
          </Notice>
          <button className="oq-btn primary" disabled={!repo}>
            <ScanSearch />
            {tr("检查匹配", "Resolve matches")}
          </button>
        </form>
        <section className="oq-panel oq-stack">
          <h3>{stage === "review" ? tr("文件分组", "File groups") : stageLabel(stage, zh) + " · Skills"}</h3>
          {groups ? (
            <>
              <Groups groups={groups} />
              {data.bindings
                .filter(
                  (b) =>
                    repo &&
                    (!b.repository ||
                      (b.provider === repo.provider &&
                        b.repository === repo.repository &&
                        b.api_base_url === repo.api_base_url)) &&
                    b.active &&
                    b.stage === stage &&
                    !groups.some((g) => g.matched?.includes(b.id) || g.skills.some((s) => s.binding === b.id)),
                )
                .map((b) => (
                  <small key={b.id}>
                    {b.name} · {tr("未匹配", "Unmatched")} ·{" "}
                    {b.branch && b.branch !== branch
                      ? tr("目标分支", "Branch") + " " + b.branch
                      : [b.pattern, b.rule_key, b.rule_version_id].filter(Boolean).join(" · ")}
                  </small>
                ))}
            </>
          ) : (
            <Empty>
              {pending
                ? tr("检查分支、路径及规则冲突，再重新预览。", "Check the branch, paths and conflicts.")
                : tr("输入变更路径后检查命中范围", "Enter paths to inspect the result.")}
            </Empty>
          )}
          <button className="oq-btn" onClick={() => go("bind")}>
            {tr("调整仓库绑定", "Edit binding")}
          </button>
        </section>
      </div>
    );
  if (tab === "bind")
    return (
      <div className="oq-grid oq-detail">
        <form
          className="oq-stack oq-panel"
          onSubmit={async (e) => {
            e.preventDefault();
            if (!repo) return;
            const values = Object.fromEntries(new FormData(e.currentTarget));
            if (
              await run(
                {
                  ...values,
                  scope_kind: "repository",
                  scope_ref: repo.repository,
                  scope_provider: repo.provider,
                  scope_api_base_url: repo.api_base_url,
                  precedence: Number(values.precedence),
                },
                "rule-bindings",
              )
            )
              go("repos");
          }}
        >
          <h2>{tr("仓库审查范围", "Review scope")}</h2>
          <label>
            {tr("已发布的规则集", "Published rule set")}
            <select name="rule_version_id" required defaultValue={id}>
              <option value="">—</option>
              {data.rules
                .filter((v) => v.state === "published")
                .map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.name} v{v.version}
                  </option>
                ))}
            </select>
          </label>
          <div className="oq-tiles">
            <label>
              {tr("目标分支模式", "Branch pattern")}
              <input name="target_branch_glob" defaultValue={branch} />
            </label>
            <label>
              {tr("合并优先级", "Precedence")}
              <input type="number" name="precedence" defaultValue={20} required />
            </label>
            <label>
              {tr("包含路径", "Paths to include")}
              <input name="path_include_glob" placeholder="src/**" />
            </label>
            <label>
              {tr("排除路径", "Paths to exclude")}
              <input name="path_exclude_glob" placeholder="**/generated/**" />
            </label>
          </div>
          <label>
            {tr("生效方式", "Mode")}
            <select name="state">
              <option value="shadow">{tr("影子验证", "Shadow")}</option>
              <option value="active">{tr("正式应用", "Active")}</option>
            </select>
          </label>
          <button className="oq-btn primary" disabled={!repo}>
            {tr("保存规则绑定", "Save rule binding")}
          </button>
        </form>
        <section className="oq-stack oq-panel">
          <h3>
            <BookOpen />
            {tr("规则管理", "Rule management")}
          </h3>
          <Notice>
            {tr(
              "影子绑定不参与正式审查。可在治理页停用或启用已保存的绑定。",
              "Shadow bindings do not enter live reviews. Manage activation in governance.",
            )}
          </Notice>
          <Link className="oq-btn" href={root + "/bindings"}>
            {tr("工作区绑定与灰度管理", "Workspace bindings & rollouts")}
          </Link>
          <button className="oq-btn" onClick={() => go("edit")}>
            {tr("新建规则", "New rule")}
          </button>
          <button className="oq-btn" onClick={() => go("attach")}>
            {tr("关联 Skill", "Attach Skill")}
          </button>
        </section>
      </div>
    );
  if (tab === "edit")
    return (
      <div className="oq-grid oq-detail">
        <form
          className="oq-panel oq-stack"
          onSubmit={async (e) => {
            e.preventDefault();
            const f = new FormData(e.currentTarget);
            const rule = {
              key: f.get("key"),
              severity: f.get("severity"),
              enforcement: f.get("mode"),
              merge_behavior: f.get("mode") === "mandatory" ? "deny_override" : "replace",
              content: { prompt: f.get("prompt") },
            };
            const v = selected
              ? await run({ action: "appendRule", id: selected.id, new_rule: rule })
              : await run({ name: f.get("name"), description: "", rules: [rule] }, "rule-sets");
            if (v) go("rules", v.id);
          }}
        >
          <h2>{tr("新建规则", "New rule")}</h2>
          <label>
            {tr("规则集名称", "Rule set name")}
            <input required name="name" readOnly={!!selected} defaultValue={selected?.name} />
          </label>
          <label>
            {tr("规则键", "Rule key")}
            <input name="key" placeholder="sync.replay" required />
          </label>
          <div className="oq-tiles">
            <label>
              {tr("执行约束", "Enforcement")}
              <select name="mode">
                <option value="advisory">{tr("建议", "Advisory")}</option>
                <option value="mandatory">{tr("强制", "Mandatory")}</option>
              </select>
            </label>
            <label>
              {tr("严重程度", "Severity")}
              <select name="severity" defaultValue="medium">
                {["low", "medium", "high", "critical"].map((s) => (
                  <option key={s}>{s}</option>
                ))}
              </select>
            </label>
          </div>
          <label>
            {tr("审查指令", "Review instructions")}
            <textarea name="prompt" rows={6} required />
          </label>
          <button className="oq-btn primary">{tr("保存为草稿", "Save draft")}</button>
        </form>
        <section className="oq-panel oq-stack">
          <Notice>
            {tr(
              "草稿需测试、独立审批和发布，之后才能绑定。",
              "Test, approve and publish the draft before binding.",
            )}
          </Notice>
          {selected?.rules.map((r) => (
            <p key={r.key}>
              {r.key} · {r.enforcement}
            </p>
          ))}
          <Link href={root + "/test-lab"}>{tr("规则测试", "Test lab")} →</Link>
        </section>
      </div>
    );
  const v = selected || data.rules[0];
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <div className="oq-between">
          <h3>
            <BookOpen />
            {tr("规则版本", "Rule versions")}
          </h3>
          <button className="oq-btn" onClick={() => go("edit")}>
            <Plus />
            {tr("新建规则集", "New rule set")}
          </button>
        </div>
        {data.rules.map((r) => (
          <button
            className="oq-tile"
            key={r.id}
            aria-current={v === r ? "true" : undefined}
            onClick={() => go("rules", r.id)}
          >
            <span>
              {r.name} v{r.version}
            </span>
            <Tag>{statusLabel(r.state, zh)}</Tag>
            <ArrowRight />
          </button>
        ))}
      </section>
      <section className="oq-panel oq-stack">
        {v && (
          <>
            <h2>
              {v.name} v{v.version}
            </h2>
            {v.rules.map((r) => (
              <article key={r.key}>
                <strong>
                  {r.key} · {r.severity} · {r.enforcement}
                </strong>
                <pre>{r.content.prompt || r.content.rule}</pre>
              </article>
            ))}
            {v.state === "published" && (
              <>
                <button className="oq-btn primary" onClick={() => go("bind", v.id)}>
                  {tr("绑定仓库", "Bind repository")}
                </button>
                <button className="oq-btn" onClick={() => go("edit", v.id)}>
                  {tr("新增规则并创建版本", "Add rule in new version")}
                </button>
              </>
            )}
          </>
        )}
        <div className="oq-actions">
          {[
            [root, tr("提交与发布", "Publish")],
            [root + "/test-lab", tr("规则测试", "Test lab")],
            [root + "/approvals", tr("独立审批", "Approvals")],
            [root + "/bindings", tr("绑定管理", "Bindings")],
          ].map(([href, label]) => (
            <Link key={href} className="oq-btn" href={href}>
              {label}
            </Link>
          ))}
        </div>
      </section>
    </div>
  );
}
