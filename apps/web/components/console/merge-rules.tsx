"use client";

import { useState } from "react";
import { GitBranch, Plus, ShieldCheck, Trash2, FlaskConical, GitMerge } from "lucide-react";
import type { AgentTask, AutomationGate, MergeLevel, MergeRules } from "@/lib/control-api";
import { initialRules, previewPaths, validateRules } from "@/lib/merge-rules";
import { useUiLanguage } from "./ui-language-context";
import s from "./merge-rules.module.css";

const levels: MergeLevel[] = ["low", "medium", "high"];
const labels = {
  low: ["低风险", "Low risk"],
  medium: ["中风险", "Medium risk"],
  high: ["高风险", "High risk"],
};

function Level({ level, zh }: { level: MergeLevel; zh: boolean }) {
  return (
    <span className={s.level} data-level={level}>
      {labels[level]?.[zh ? 0 : 1] || (zh ? "待评估" : "Pending")}
    </span>
  );
}

type EditorProps = {
  rules?: MergeRules;
  onChange: (v: MergeRules | undefined) => void;
  branch?: string;
  disabled: boolean;
  owner?: boolean;
};

export function MergeRuleEditor({ rules: r, onChange, branch, disabled, owner }: EditorProps) {
  const zh = useUiLanguage() === "zh-CN";
  const tr = (cn: string, en: string) => (zh ? cn : en);
  const [sample, setSample] = useState("");
  const error = r && validateRules(r, zh);
  const preview = r && !error ? previewPaths(r, sample) : undefined;
  function update(patch: Partial<MergeRules>) {
    if (r) onChange({ ...r, ...patch });
  }
  function edit(index: number, patch: Partial<MergeRules["paths"][number]>) {
    if (r) update({ paths: r.paths.map((item, i) => (i === index ? { ...item, ...patch } : item)) });
  }
  return (
    <fieldset className={s.box} disabled={disabled}>
      <div className={s.title}>
        <ShieldCheck />
        <strong>{tr("合并规则", "Merge rules")}</strong>
        <span>{r?.automatic ? tr("按规则执行", "Automatic") : tr("逐次批准", "Per-action approval")}</span>
      </div>
      <label className={s.check}>
        <input
          type="checkbox"
          checked={!!r}
          onChange={(e) =>
            onChange(e.target.checked ? { ...initialRules(), target_branch: branch || "" } : undefined)
          }
        />
        {tr("为该仓库设置路径风险和目标分支", "Set path risk and a target branch for this repository")}
      </label>
      {!r ? (
        <p>
          {tr(
            "仅评估合并资格。转 Ready 和合并均需单独批准。",
            "Eligibility only. Marking ready and merging require separate grants.",
          )}
        </p>
      ) : (
        <>
          <div className={s.inputs}>
            <label>
              <span>
                <GitBranch />
                {tr("目标分支", "Target branch")}
              </span>
              <input
                required
                maxLength={255}
                placeholder="main"
                value={r.target_branch}
                onChange={(e) => update({ target_branch: e.target.value })}
              />
            </label>
            <label>
              {tr("文件上限", "Max files")}
              <input
                required
                type="number"
                min={1}
                max={10}
                value={r.max_files || ""}
                onChange={(e) => update({ max_files: Number(e.target.value) })}
              />
            </label>
            <label>
              {tr("增删行数上限", "Max ± lines")}
              <input
                required
                type="number"
                min={1}
                max={500}
                value={r.max_lines || ""}
                onChange={(e) => update({ max_lines: Number(e.target.value) })}
              />
            </label>
          </div>
          <p>
            {tr(
              "新 Issue 任务从此分支取基线，已有交付不改目标。最多 10 个文件、500 行。",
              "New Issue tasks start from this branch. Existing deliveries are never retargeted. Up to 10 files and 500 changed lines.",
            )}
          </p>
          <div className={s.title}>
            <strong>{tr("按路径划分风险", "Path rules")}</strong>
            <button
              type="button"
              disabled={r.paths.length >= 32}
              onClick={() => update({ paths: [...r.paths, { path: "", level: "medium" }] })}
            >
              <Plus />
              {tr("添加路径", "Add path")}
            </button>
          </div>
          <p>
            {tr(
              "目录以 / 结尾，文件用完整路径。区分大小写，取最高风险，未匹配按中风险处理。",
              "Use a trailing / for a directory or an exact filename. Case-sensitive. Highest risk wins. Unmatched paths are medium risk.",
            )}
          </p>
          <div className={s.rows}>
            {r.paths.map((p, i) => (
              <div className={s.rule} key={i}>
                <input
                  required
                  aria-label={tr("路径 ", "Path ") + (i + 1)}
                  placeholder="docs/"
                  value={p.path}
                  maxLength={256}
                  onChange={(e) => edit(i, { path: e.target.value })}
                />
                <select
                  data-level={p.level}
                  aria-label={tr("风险等级 ", "Risk level ") + (i + 1)}
                  value={p.level}
                  onChange={(e) => edit(i, { level: e.target.value as MergeLevel })}
                >
                  {levels.map((l) => (
                    <option key={l} value={l}>
                      {labels[l][zh ? 0 : 1]}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  aria-label={tr("移除路径 ", "Remove path ") + (i + 1)}
                  disabled={r.paths.length === 1}
                  onClick={() => update({ paths: r.paths.filter((_, n) => n !== i) })}
                >
                  <Trash2 />
                </button>
              </div>
            ))}
          </div>
          {error && <p role="alert">{error}</p>}
          <div className={s.lab}>
            <div className={s.title}>
              <FlaskConical />
              <strong>{tr("路径试算", "Try paths")}</strong>
              {preview && <Level level={preview} zh={zh} />}
            </div>
            <textarea
              aria-label={tr("试算文件路径", "Sample file paths")}
              value={sample}
              placeholder={tr("每行一个文件，例如 docs/guide.md", "One file per line, e.g. docs/guide.md")}
              rows={2}
              maxLength={4000}
              onChange={(e) => setSample(e.target.value)}
            />
            <p role="status">
              {preview && preview !== "low"
                ? tr("按路径或文件数需人工处理。", "The paths or file count require manual review.")
                : tr(
                    "仅试算路径和文件数。最终结果还要核实准入风险、变更内容、复审、逐项证据、独立 CI 和分支保护。",
                    "Checks paths and file count only. Admission, diff, review, criterion evidence, independent CI and branch rules still apply.",
                  )}
            </p>
          </div>
          <label className={s.check}>
            <input
              type="checkbox"
              checked={r.automatic}
              disabled={owner === false && !r.automatic}
              onChange={(e) => update({ automatic: e.target.checked, promote_drafts: false })}
            />
            <strong>{tr("低风险自动合并", "Automatically merge low-risk changes")}</strong>
          </label>
          {r.automatic && (
            <label className={s.check}>
              <input
                type="checkbox"
                disabled={owner === false}
                checked={r.promote_drafts}
                onChange={(e) => update({ promote_drafts: e.target.checked })}
              />
              {tr(
                "允许平台创建的 Draft 自动转 Ready，重新检查后再合并",
                "Also mark managed drafts ready and recheck before merging",
              )}
            </label>
          )}
          <p>
            {tr(
              "仅工作区所有者可启用，限保存后其他人发起的 Issue 任务。复审须零发现，写入节点须单独启用。修改策略会使旧版本授权失效。",
              "Only an owner can enable this for future Issue tasks by others. Requires zero findings and an enabled writer. Saving invalidates older grants.",
            )}
          </p>
          {owner === false && r.automatic && (
            <p role="alert">
              {tr("请由所有者保存，或关闭自动合并。", "Ask an owner to save, or disable automatic merging.")}
            </p>
          )}
        </>
      )}
    </fieldset>
  );
}

const reasons: Record<string, string[]> = {
  within_rules: [
    "变更符合风险规则，仍需核对代码平台的合并条件。",
    "Within risk limits. Provider checks still apply.",
  ],
  high_risk_path: ["变更涉及高风险路径。", "A high-risk path changed."],
  manual_path: ["存在中风险或未匹配的路径。", "Medium-risk or unmatched path."],
  target_mismatch: ["实际目标分支与规则不符。", "Base branch differs from the configured target."],
  size_limit: ["文件数或增删行数超过上限。", "Change exceeds file or line limit."],
  review_findings: ["复审仍有发现，需要人工确认。", "Review findings require manual review."],
  outside_envelope: [
    "变更超出安全范围，或审查证据不完整。",
    "Change exceeds platform limits or lacks full evidence.",
  ],
  admission_hold: ["准入评估未通过低风险检查。", "Admission did not qualify as low risk."],
  invalid_rules: ["规则无效，请检查仓库策略。", "Invalid repository rules."],
};

export function MergeAssessment({ task, gate }: { task: AgentTask; gate?: AutomationGate }) {
  const zh = useUiLanguage() === "zh-CN";
  const r = task.workflow?.merge_rules;
  if (!r) return null;
  const d = gate?.risk;
  const reason = d ? reasons[d.reason]?.[zh ? 0 : 1] : undefined;
  const mode = gate?.rule_grant
    ? zh
      ? "规则授权"
      : "Rule grant"
    : gate?.rule_paused
      ? zh
        ? "自动合并已暂停"
        : "Automatic merging paused"
      : gate?.approved_by
        ? zh
          ? "人工授权"
          : "Manual grant"
        : r.automatic
          ? zh
            ? "已配置自动合并"
            : "Automation configured"
          : zh
            ? "逐次批准"
            : "Manual approval";
  return (
    <div className={s.box}>
      <div className={s.title}>
        <GitMerge />
        <strong>{mode}</strong>
        {d && <Level zh={zh} level={d.level} />}
      </div>
      <div className={s.stats}>
        <span>
          {zh ? "目标" : "Target"} <strong>{r.target_branch}</strong>
        </span>
        {d && (
          <>
            <span>
              {zh ? "实际" : "Actual"} <strong>{d.branch}</strong>
            </span>
            <span>
              {d.files}/{r.max_files} {zh ? "文件" : "files"}
            </span>
            <span>
              {d.lines}/{r.max_lines} {zh ? "行" : "lines"}
            </span>
          </>
        )}
      </div>
      <p>{reason ?? (zh ? "尚无本次交付的有效风险判断。" : "No current risk assessment for this delivery.")}</p>
      {r.automatic && !r.promote_drafts && gate?.outcome === "draft" && (
        <p>{zh ? "保留 Draft，等待人工转 Ready。" : "Draft held until manually marked ready."}</p>
      )}
    </div>
  );
}
