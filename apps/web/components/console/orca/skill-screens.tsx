"use client";
import { useState, type FormEvent } from "react";
import { ArrowRight, Boxes, GitBranch, ClipboardCheck, FileText, History, Plus } from "lucide-react";
import { Empty, Notice, Tag, useCopy } from "./shared";
import { useUiLanguage } from "../ui-language-context";
import { Samples, Diff, Usage } from "./skill-controls";
import {
  type Batch,
  type Sample,
  type ScreenProps,
  type Skill,
  scope,
  repoKey,
  stageLabel,
  statusLabel,
} from "./policy-types";

function StageForm({ skill }: { skill?: Skill }) {
  const zh = useUiLanguage() === "zh-CN";
  return (
    <div className="oq-actions">
      {["plan", "develop", "verify", "review", "repair"].map((s) => (
        <label className="gp-check" key={s}>
          <input
            type="checkbox"
            name="stage"
            value={s}
            defaultChecked={skill ? skill.stages.includes(s) : s === "review"}
          />
          {stageLabel(s, zh)}
        </label>
      ))}
    </div>
  );
}
function Editor({ tab, skill, repo, run, go, data }: ScreenProps) {
  const tr = useCopy(),
    isImport = tab === "import";
  const [material, set] = useState<{
    files: Record<string, string>;
    skipped: string[];
    commit: string;
    source: string;
  }>();
  const [samples, update] = useState<Sample[]>(skill?.samples || []);
  const [body, change] = useState(skill?.files["SKILL.md"] || "");
  const editing = skill?.state === "draft" && data.actor === skill.author && !skill.origin;
  async function read(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!repo) return;
    const form = new FormData(e.currentTarget),
      commit = String(form.get("commit")).trim(),
      source = String(form.get("source")).trim();
    const result = await run({ action: "import", ...scope(repo), commit, source });
    if (result?.files) set({ files: result.files, skipped: result.skipped || [], commit, source });
  }
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget),
      action = (e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") || "draft";
    const result = await run({
      action,
      name: f.get("name"),
      stages: f.getAll("stage"),
      samples,
      ...(editing ? { id: skill.id } : {}),
      ...(isImport && repo && material
        ? { ...scope(repo), source: material.source, commit: material.commit, files: material.files }
        : { files: { ...skill?.files, "SKILL.md": body } }),
    });
    if (result) go(action === "draft" ? "skills" : "decision", result.id);
  }
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        {isImport ? (
          <>
            <h2>{tr("从固定提交导入", "Import from commit")}</h2>
            <form className="oq-stack" onSubmit={read} onChange={() => set(undefined)}>
              <label>
                {tr("Skill 目录名", "Skill folder")}
                <input name="source" required placeholder="offline-sync" pattern="[a-z][a-z0-9_\-]{0,63}" />
              </label>
              <label>
                {tr("完整提交 SHA", "Commit SHA")}
                <input name="commit" required pattern="[0-9a-f]{40}" maxLength={40} />
              </label>
              <small>
                {tr(
                  "读取已授权仓库的本地镜像，忽略脚本与未支持的文件。",
                  "Read Markdown from the authorized local Git mirror. Scripts are excluded.",
                )}
              </small>
              <button className="oq-btn" disabled={!repo}>
                {tr("读取导入预览", "Preview import")}
              </button>
            </form>
            {material && (
              <>
                <Notice>
                  {material.source} · {material.commit}
                </Notice>
                {Object.entries(material.files).map(([f, text]) => (
                  <details key={f}>
                    <summary>{f}</summary>
                    <pre>{text}</pre>
                  </details>
                ))}
                {material.skipped.length > 0 && (
                  <small>
                    {tr("已跳过", "Skipped")} {material.skipped.join(", ")}
                  </small>
                )}
              </>
            )}
          </>
        ) : (
          <>
            <h2>
              {editing
                ? tr("编辑草稿", "Edit draft")
                : skill
                  ? tr("创建新版本", "New version")
                  : tr("自建 Skill", "New Skill")}
            </h2>
            <label>
              SKILL.md
              <textarea
                rows={12}
                value={body}
                onChange={(e) => change(e.target.value)}
                placeholder={tr(
                  "写明适用条件、执行步骤和证据格式。",
                  "Specify applicability, steps and evidence.",
                )}
              />
            </label>
            <small>{new TextEncoder().encode(body).length} / 32768 bytes</small>
            {skill &&
              Object.keys(skill.files)
                .filter((f) => f !== "SKILL.md")
                .map((f) => <small key={f}>{f}</small>)}
          </>
        )}
      </section>
      <form className="oq-panel oq-stack" onSubmit={save} key={material?.source}>
        <h3>
          <Boxes />
          {tr("版本信息", "Version information")}
        </h3>
        <label>
          {tr("唯一标识", "Skill name")}
          <input
            name="name"
            defaultValue={material?.source || skill?.name}
            readOnly={!!skill || isImport}
            placeholder="release-notes"
            required
          />
        </label>
        <small>
          {tr(
            "使用小写英文字母、数字、下划线和短横线，以字母开头。",
            "Start with a lowercase letter. Use lowercase letters, digits, underscores or hyphens.",
          )}
        </small>
        <h3>{tr("允许阶段", "Allowed stages")}</h3>
        <StageForm skill={skill} />
        <Samples rows={samples} change={update} run={run} />
        <Notice>
          {tr(
            "提交后由另一名管理员审批。发布后需要单独绑定仓库。",
            "Another manager must approve. Publishing does not update bindings.",
          )}
        </Notice>
        <div className="oq-actions">
          <button className="oq-btn" type="button" onClick={() => go("skills")}>
            {tr("取消", "Cancel")}
          </button>
          {!isImport && (
            <button className="oq-btn" name="action" value="draft" disabled={!body.trim()}>
              {tr("保存草稿", "Save draft")}
            </button>
          )}
          <button
            className="oq-btn primary"
            name="action"
            value="submit"
            disabled={isImport ? !material : !body.trim()}
          >
            {tr("提交独立审批", "Submit for approval")}
          </button>
        </div>
      </form>
    </div>
  );
}
function Attach({ repo, branch, skill, binding, data, run, go }: ScreenProps) {
  const tr = useCopy(),
    zh = useUiLanguage() === "zh-CN";
  const published = data.skills.filter((s) => s.state === "published" && (!binding || s.name === binding.name));
  const [mode, setMode] = useState(binding && !binding.repository ? "workspace" : "repo");
  const [targets, selectTargets] = useState<string[]>(repo ? [repoKey(repo)] : []);
  const [batch, setBatch] = useState<Batch>();
  const [allBranches, setAllBranches] = useState(binding?.branch === "");
  const workspace = mode === "workspace",
    bulk = mode === "batch",
    targetBranch = allBranches ? "" : branch;
  const [sid, pick] = useState(skill?.id || published[0]?.id),
    selected = published.find((s) => s.id === sid);
  const [st, stage] = useState(binding?.stage || selected?.stages[0] || ""),
    [rule, setRule] = useState(binding?.rule_key || ""),
    [pattern, setPattern] = useState(binding?.pattern || "");
  if (!repo || !selected)
    return (
      <Empty>
        {tr("请选择可用仓库及已发布的 Skill。", "Choose an authorized repository and published Skill.")}
      </Empty>
    );
  const existing =
    binding ||
    (!bulk
      ? data.bindings.find(
          (b) =>
            (workspace ? !b.repository : repoKey(b) === repoKey(repo)) &&
            b.branch === targetBranch &&
            b.name === selected.name &&
            b.stage === st &&
            b.pattern === pattern &&
            b.rule_key === rule,
        )
      : undefined);
  const prev = data.skills.find((s) => s.id === existing?.skill_id),
    older = prev && selected.version < prev.version;
  const conflict =
    !bulk &&
    data.bindings.find(
      (b) =>
        b.id !== existing?.id &&
        b.active &&
        (workspace || !b.repository || repoKey(b) === repoKey(repo)) &&
        (!b.branch || !targetBranch || b.branch === targetBranch) &&
        b.name === selected.name &&
        b.stage === st &&
        b.skill_id !== sid,
    );
  return (
    <div className="oq-grid oq-detail">
      <form
        key={[sid, st, existing?.id, mode].join("/")}
        onChange={() => setBatch(undefined)}
        className="oq-panel oq-stack"
        onSubmit={async (e) => {
          e.preventDefault();
          const f = new FormData(e.currentTarget);
          const res = await run({
            action: bulk ? (batch ? "batch" : "batchPreview") : "bind",
            ...scope(repo),
            workspace,
            targets: bulk ? data.repos.filter((r) => targets.includes(repoKey(r))).map(scope) : undefined,
            token: batch?.token,
            branch: existing?.branch ?? targetBranch,
            version_id: sid,
            stage: st,
            id: existing?.id,
            revision: existing?.revision,
            pattern,
            rule,
            rule_version: f.get("rule-version") || "",
            reference: f.get("reference"),
            required: f.has("required"),
          });
          if (res?.diffs && res.token && !batch) {
            setBatch({ token: res.token, passed: !!res.passed, diffs: res.diffs });
            return;
          }
          if (res) go("repos");
          else setBatch(undefined);
        }}
      >
        <h2>{tr("关联 Skill", "Attach Skill")}</h2>
        <label>
          {tr("应用范围", "Scope")}
          <select name="scope" disabled={!!binding} value={mode} onChange={(e) => setMode(e.target.value)}>
            <option value="repo">{repo.repository}</option>
            <option value="workspace">{tr("工作区默认", "Workspace default")}</option>
            <option value="batch">{tr("批量关联仓库", "Multiple repositories")}</option>
          </select>
        </label>
        {workspace && (
          <Notice>
            {tr(
              "对当前及以后接入的全部仓库生效。修改或停用会影响整个工作区。",
              "Applies to all current and future repositories. Changes affect the entire workspace.",
            )}
          </Notice>
        )}
        {bulk && (
          <div className="gp-list oq-stack">
            <small>
              {tr("已选择", "Selected")} {targets.length} / 50
            </small>
            {data.repos.map((r) => (
              <label className="gp-check" key={repoKey(r)}>
                <input
                  type="checkbox"
                  name="target"
                  value={repoKey(r)}
                  checked={targets.includes(repoKey(r))}
                  onChange={(e) =>
                    selectTargets(
                      e.target.checked ? [...targets, repoKey(r)] : targets.filter((t) => t !== repoKey(r)),
                    )
                  }
                />
                <span>
                  {r.repository}
                  <small>{r.api_base_url}</small>
                </span>
              </label>
            ))}
          </div>
        )}
        <label className="gp-check">
          <input
            type="checkbox"
            disabled={!!binding}
            checked={allBranches}
            onChange={(e) => setAllBranches(e.target.checked)}
          />
          {tr("全部分支", "All branches")} · {targetBranch || "*"}
        </label>
        <label>
          {tr("固定版本", "Pin version")}
          <select
            value={sid}
            onChange={(e) => {
              pick(e.target.value);
              if (!binding) {
                stage(published.find((s) => s.id === e.target.value)?.stages[0] || "");
                setPattern("");
                setRule("");
              }
            }}
          >
            {published.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} v{s.version}
              </option>
            ))}
          </select>
        </label>
        <label>
          {tr("执行阶段", "Stage")}
          <select
            disabled={!!binding}
            value={st}
            onChange={(e) => {
              stage(e.target.value);
              setPattern("");
              setRule("");
            }}
          >
            {selected.stages.map((s) => (
              <option value={s} key={s}>
                {stageLabel(s, zh)}
              </option>
            ))}
          </select>
        </label>
        {st === "review" && (
          <div className="oq-tiles">
            <label>
              {tr("限定规则版本", "Limit to rule version")}
              <select name="rule-version" defaultValue={existing?.rule_version_id || ""}>
                <option value="">{tr("任意生效版本", "Any effective version")}</option>
                {existing?.rule_version_id &&
                  !data.rules.some((r) => r.id === existing.rule_version_id && r.state === "published") && (
                    <option value={existing.rule_version_id}>{existing.rule_version_id}</option>
                  )}
                {data.rules
                  .filter((r) => r.state === "published")
                  .map((r) => (
                    <option key={r.id} value={r.id}>
                      {r.name} v{r.version}
                    </option>
                  ))}
              </select>
            </label>
            <label>
              {tr("限定规则键", "Rule key")}
              <input
                readOnly={!!binding}
                list="gp-keys"
                value={rule}
                onChange={(e) => setRule(e.target.value)}
                placeholder="sync.replay"
              />
              <datalist id="gp-keys">
                {data.rules
                  .filter((r) => r.state === "published")
                  .flatMap((r) => r.rules.map((k) => <option key={r.id + k.key} value={k.key} />))}
              </datalist>
            </label>
            <label>
              {tr("限定路径", "File pattern")}
              <input
                readOnly={!!binding}
                value={pattern}
                onChange={(e) => setPattern(e.target.value)}
                placeholder="src/sync/**"
              />
            </label>
          </div>
        )}
        <label>
          {tr("附加资料", "Additional reference")}
          <select name="reference" defaultValue={existing?.reference}>
            <option value="">{tr("仅 SKILL.md", "SKILL.md only")}</option>
            {Object.keys(selected.files)
              .filter((f) => f !== "SKILL.md")
              .map((f) => (
                <option key={f}>{f}</option>
              ))}
          </select>
        </label>
        <label className="gp-check">
          <input type="checkbox" name="required" defaultChecked={existing?.required ?? true} />
          {tr("必需，无法校验时停止执行", "Required. Stop if verification fails.")}
        </label>
        <div className="oq-actions">
          <button className="oq-btn" type="button" onClick={() => go("repos")}>
            {tr("取消", "Cancel")}
          </button>
          <button
            className="oq-btn primary"
            disabled={
              (bulk && (targets.length === 0 || targets.length > 50)) ||
              !!conflict ||
              !!older ||
              !selected.stages.includes(st) ||
              (!!batch && !batch.passed)
            }
          >
            {bulk
              ? batch
                ? tr("确认批量应用", "Apply batch")
                : tr("预览逐仓库差异", "Preview batch")
              : tr("应用绑定", "Apply binding")}
          </button>
        </div>
      </form>
      <section className="oq-panel oq-stack">
        <h3>
          <GitBranch />
          {tr("变更范围", "Impact")}
        </h3>
        <strong>
          {existing?.active ? "v" + prev?.version + " → " : ""}v{selected.version} · {stageLabel(st, zh)}
        </strong>
        {bulk && (
          <small>
            {targetBranch || "*"} · {pattern || "**"} · {rule || "—"}
          </small>
        )}
        {batch && <Diff batch={batch} />}
        {conflict && (
          <Notice>
            {tr(
              "绑定冲突。同一分支与阶段存在其他版本，请先处理原绑定。",
              "Version conflict for this branch and stage.",
            )}
          </Notice>
        )}
        <small>
          {tr(
            "一次只更新一个阶段。已经冻结的运行继续使用原版本。",
            "Each save applies to one stage. Frozen runs keep their version.",
          )}
        </small>
        {existing?.active && (
          <>
            <button className="oq-btn" onClick={() => go("rollback", existing.skill_id, existing.id)}>
              <History />
              {tr("申请版本回退", "Request rollback")}
            </button>
            <button
              className="oq-btn"
              onClick={async () => {
                if (
                  confirm(tr("停用这条绑定？", "Disable this binding?")) &&
                  (await run({ action: "disable", id: existing.id, revision: existing.revision }))
                )
                  go("repos");
              }}
            >
              {tr("停用绑定", "Disable binding")}
            </button>
          </>
        )}
        <pre>{selected.files["SKILL.md"]}</pre>
      </section>
    </div>
  );
}
function Decisions({ data, skill, id, binding, tab, go, run }: ScreenProps) {
  const tr = useCopy(),
    zh = useUiLanguage() === "zh-CN",
    rollback = data.rollbacks.find((r) => r.id === id);
  const b = binding || data.bindings.find((b) => b.id === rollback?.binding_id),
    s = skill || data.skills.find((s) => s.id === rollback?.target);
  if (!s) return <Empty>{tr("找不到对应版本，请刷新。", "Version unavailable. Refresh.")}</Empty>;
  const request = tab === "rollback",
    old = data.skills
      .filter(
        (v) =>
          v.name === s.name &&
          v.state === "published" &&
          v.version < s.version &&
          (!b || (v.stages.includes(b.stage) && (!b.reference || v.files[b.reference]))),
      )
      .sort((a, b) => b.version - a.version);
  const previous = rollback ? data.skills.find((v) => v.id === b?.skill_id) : old[0];
  const owner = rollback?.author || s.author,
    state = rollback?.state || s.state,
    canDecide = state === "pending" && data.actor !== owner;
  const active = data.bindings.filter((v) => v.active && v.name === s.name);
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        <h2>
          {s.name} v{s.version}
        </h2>
        <Tag>{statusLabel(state, zh)}</Tag>
        {b && (
          <p>
            {b.repository || tr("工作区默认", "Workspace")} / {b.branch || "*"} · {stageLabel(b.stage, zh)}
          </p>
        )}
        <small>{s.origin || tr("工作区自建", "Workspace authored")}</small>
        {rollback && <Notice>{rollback.reason}</Notice>}
        <h3>
          <FileText />
          {tr("版本内容", "Version content")}
        </h3>
        {Object.keys({ ...previous?.files, ...s.files }).map((f) => (
          <article key={f}>
            <strong>{f}</strong>
            {previous && previous.files[f] !== s.files[f] && (
              <pre className="gp-before">
                v{previous.version}　−　{previous.files[f] || "—"}
              </pre>
            )}
            <pre>
              v{s.version}　{s.files[f] || "—"}
            </pre>
          </article>
        ))}
        <small>SHA256　{s.digest}</small>
        {s.samples.map((c) => (
          <article key={c.key} className="gp-group">
            <strong>
              {c.key} · {c.contains}
            </strong>
            <small>✓ {c.positive}</small>
            <small>× {c.negative}</small>
          </article>
        ))}
      </section>
      <section className="oq-panel oq-stack">
        <h3>
          <ClipboardCheck />
          {request ? tr("回退影响预览", "Rollback impact") : tr("独立审批", "Approval")}
        </h3>
        {request || canDecide ? (
          <form
            className="oq-stack"
            onSubmit={async (e) => {
              e.preventDefault();
              const f = new FormData(e.currentTarget),
                accepted = (e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "yes";
              const result = await run({
                action: request
                  ? "rollback"
                  : rollback
                    ? accepted
                      ? "acceptRollback"
                      : "rejectRollback"
                    : accepted
                      ? "approve"
                      : "reject",
                id: request ? b?.id : id,
                revision: request ? b?.revision : undefined,
                note: f.get("note"),
                version_id: request ? f.get("target") : undefined,
              });
              if (result) go(!request && !rollback && accepted ? "published" : "approvals", result.id);
            }}
          >
            {request ? (
              <label>
                {tr("回退目标", "Target")}
                <select name="target" required>
                  {old.map((o) => (
                    <option key={o.id} value={o.id}>
                      v{o.version}
                    </option>
                  ))}
                </select>
                {!old.length && <small>{tr("没有兼容的历史版本", "No compatible older version")}</small>}
              </label>
            ) : (
              <p>
                {owner} → {data.actor}
              </p>
            )}
            <label>
              {request ? tr("变更原因", "Reason") : tr("审批意见", "Decision note")}
              <textarea name="note" rows={3} required />
            </label>
            <div className="oq-actions">
              {!request && (
                <button className="oq-btn" value="no">
                  {tr("退回", "Reject")}
                </button>
              )}
              <button className="oq-btn primary" value="yes" disabled={request && (!old.length || !b)}>
                {request ? tr("提交回退审批", "Request rollback") : tr("批准", "Approve")}
              </button>
            </div>
          </form>
        ) : (
          <>
            <p>
              {owner} → {rollback?.reviewer || s.reviewer || tr("等待其他管理员", "Awaiting another manager")}
            </p>
            <p>{rollback?.note || s.note}</p>
            {state === "published" && !rollback && (
              <button className="oq-btn primary" onClick={() => go("attach", s.id)}>
                {tr("关联仓库与阶段", "Attach to repository")}
              </button>
            )}
          </>
        )}
        <hr />
        <small>
          {tr("当前关联的仓库与阶段", "Current bindings")} · {active.length}
        </small>
        {active.map((a) => (
          <p key={a.id}>
            {a.repository || tr("工作区默认", "Workspace")} · {a.stage} · v
            {data.skills.find((v) => v.id === a.skill_id)?.version}
          </p>
        ))}
        <Notice>
          {tr(
            "发布不会自动升级。回退仅影响所选绑定的新任务。",
            "Publishing keeps pins. Rollback only affects new runs on the selected binding.",
          )}
        </Notice>
      </section>
    </div>
  );
}
export function SkillScreens(p: ScreenProps) {
  const { data, tab, go, skill } = p,
    tr = useCopy(),
    zh = useUiLanguage() === "zh-CN",
    [q, filter] = useState("");
  if (tab === "attach") return <Attach {...p} />;
  if (tab === "author" || tab === "import") return <Editor {...p} />;
  if (["rollback", "decision", "published"].includes(tab)) return <Decisions {...p} />;
  const focused = skill || data.skills[0],
    approval = tab === "approvals";
  return (
    <div className="oq-grid oq-detail">
      <section className="oq-panel oq-stack">
        {approval && (
          <>
            <h3>
              <History />
              {tr("回退申请", "Rollback requests")}
            </h3>
            {data.rollbacks.map((r) => (
              <button key={r.id} className="oq-tile" onClick={() => go("decision", r.id)}>
                {r.author} · {r.reason}
                <Tag>{statusLabel(r.state, zh)}</Tag>
              </button>
            ))}
          </>
        )}
        <div className="oq-between">
          <h3>
            <Boxes />
            {tr("工作区 Skills", "Workspace Skills")}
          </h3>
          <input
            placeholder={tr("搜索名称或来源", "Find Skills")}
            value={q}
            onChange={(e) => filter(e.target.value)}
          />
        </div>
        {data.skills
          .filter((s) => (s.name + s.origin).toLowerCase().includes(q.toLowerCase()))
          .map((s) => (
            <button
              className="oq-tile"
              key={s.id}
              aria-current={focused === s ? "true" : undefined}
              onClick={() => go(approval ? "decision" : "skills", s.id)}
            >
              <Boxes />
              <span>
                <strong>
                  {s.name} v{s.version}
                </strong>
                <small>
                  {s.stages.map((st) => stageLabel(st, zh)).join(" / ")} · {s.author}
                </small>
              </span>
              <Tag tone={s.state === "published" ? "green" : "gold"}>{statusLabel(s.state, zh)}</Tag>
              <ArrowRight />
            </button>
          ))}
        {!data.skills.length && (
          <Empty>{tr("创建一个 Skill，或导入仓库中的 SKILL.md。", "Create or import your first Skill.")}</Empty>
        )}
      </section>
      <section className="oq-panel oq-stack">
        {focused && (
          <>
            <h2>
              {focused.name} v{focused.version}
            </h2>
            <small>{focused.origin || tr("工作区自建", "Workspace authored")}</small>
            <pre>{focused.files["SKILL.md"]}</pre>
            <div className="oq-actions">
              <button className="oq-btn" onClick={() => go("author", focused.id)}>
                <Plus />
                {focused.state === "draft" && focused.author === data.actor
                  ? tr("编辑草稿", "Edit draft")
                  : tr("新版本", "New version")}
              </button>
              <button className="oq-btn" onClick={() => go("decision", focused.id)}>
                {tr("版本与审批", "Versions & approvals")}
              </button>
            </div>
            {focused.state === "published" && (
              <button className="oq-btn primary" onClick={() => go("attach", focused.id)}>
                {tr("关联仓库与阶段", "Attach Skill")}
              </button>
            )}
            <Usage data={data} skill={focused} />
            <h3>{tr("当前绑定", "Bindings")}</h3>
            {data.bindings
              .filter((b) => b.active && b.name === focused.name)
              .map((b) => (
                <p key={b.id}>
                  {b.repository || tr("工作区默认", "Workspace")} · {b.stage} · v
                  {data.skills.find((s) => s.id === b.skill_id)?.version}
                </p>
              ))}
          </>
        )}
        <h3>
          <History />
          {tr("最近操作", "Recent changes")}
        </h3>
        {data.events.map((e) => (
          <small key={e.seq}>
            {e.created_at.slice(0, 16).replace("T", " ")} · {e.actor} · {e.action}
          </small>
        ))}
      </section>
    </div>
  );
}
