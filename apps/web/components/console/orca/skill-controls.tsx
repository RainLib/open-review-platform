"use client";
import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useCopy, Notice, Tag } from "./shared";
import {
  type Batch,
  type Sample,
  type Command,
  type Score,
  type ConsoleData,
  type Skill,
  stageLabel,
} from "./policy-types";
import { useUiLanguage } from "../ui-language-context";

export function Samples({
  rows,
  change,
  run,
}: {
  rows: Sample[];
  change: (rows: Sample[]) => void;
  run: Command;
}) {
  const tr = useCopy();
  const [scores, set] = useState<Score[]>();
  function update(next: Sample[]) {
    set(undefined);
    change(next);
  }
  const fields = [
    ["key", tr("检查项", "Key"), "replay"],
    ["contains", tr("证据必含文本", "Required text"), "operation_id"],
    ["positive", tr("正例", "Positive"), "operation_id = 42"],
    ["negative", tr("反例", "Negative"), "missing id"],
  ] as const;
  return (
    <>
      <div className="oq-between">
        <h3>{tr("证据与样本", "Evidence & samples")}</h3>
        <button
          type="button"
          className="oq-btn"
          disabled={rows.length >= 12}
          onClick={() => update([...rows, { key: "", contains: "", positive: "", negative: "" }])}
        >
          <Plus />
          {tr("添加检查项", "Add check")}
        </button>
      </div>
      <small>
        {tr(
          "逐行匹配，区分大小写。正例须包含指定文本和具体观察，反例应被拒绝。必需绑定缺少任一项证据会停止执行。",
          "Case-sensitive line checks. A positive needs the literal and an observation. A negative must fail. Missing required evidence blocks execution.",
        )}
      </small>
      {rows.map((r, i) => (
        <article key={i} className="gp-group oq-stack">
          <div className="oq-between">
            <strong>#{i + 1}</strong>
            <button
              type="button"
              aria-label={tr("移除", "Remove")}
              onClick={() => update(rows.filter((_, n) => n !== i))}
            >
              <Trash2 />
            </button>
          </div>
          {fields.map(([k, title, placeholder]) => (
            <label key={k}>
              {title}
              <input
                name={"sample-" + k}
                required
                maxLength={k === "key" ? 48 : k === "contains" ? 128 : 1024}
                value={r[k]}
                placeholder={placeholder}
                onChange={(e) => update(rows.map((x, n) => (n === i ? { ...x, [k]: e.target.value } : x)))}
              />
            </label>
          ))}
          {scores?.[i] && (
            <div className="oq-actions">
              {(["positive", "negative"] as const).map((k) => (
                <Tag key={k} tone={scores[i][k] ? "green" : "gold"}>
                  {k === "positive" ? tr("正例", "Positive") : tr("反例", "Negative")}{" "}
                  {scores[i][k] ? "✓" : "×"}
                </Tag>
              ))}
            </div>
          )}
        </article>
      ))}
      {rows.length > 0 && (
        <div className="oq-actions">
          <button
            className="oq-btn"
            type="button"
            onClick={async () => set((await run({ action: "score", samples: rows }))?.scores)}
          >
            {tr("运行样本", "Score samples")}
          </button>
          {scores && (
            <strong>
              {tr("得分", "Score")} {scores.reduce((a, s) => a + Number(s.positive) + Number(s.negative), 0)} /{" "}
              {rows.length * 2}
            </strong>
          )}
        </div>
      )}
    </>
  );
}

export function Diff({ batch }: { batch: Batch }) {
  const tr = useCopy();
  const labels: Record<string, string> = {
    create: tr("新增", "New"),
    update: tr("更新", "Update"),
    unchanged: tr("无变化", "Unchanged"),
    conflict: tr("冲突", "Conflict"),
  };
  return (
    <>
      <h3>{tr("逐仓库差异", "Changes by repository")}</h3>
      {batch.diffs.map((d) => (
        <article key={JSON.stringify(d)} className="gp-group">
          <strong>{d.repository}</strong>
          <small>{d.api_base_url}</small>
          <Tag tone={d.state === "conflict" ? "gold" : "green"}>{labels[d.state]}</Tag>{" "}
          {d.previous ? "v" + d.previous : "—"} → v{d.next}
        </article>
      ))}
      {!batch.passed && (
        <Notice>
          {tr(
            "存在冲突，整批均未写入。请先处理版本冲突或单独申请回退。",
            "Conflicts block the entire batch. Resolve version conflicts or request a rollback first.",
          )}
        </Notice>
      )}
    </>
  );
}
export function Usage({ data, skill }: { data: ConsoleData; skill: Skill }) {
  const tr = useCopy(),
    zh = useUiLanguage() === "zh-CN";
  const usage = data.usage.filter((x) => x.skill_id === skill.id);
  return (
    <>
      <h3>
        {tr("版本使用情况", "Version usage")} · v{skill.version}
      </h3>
      <small>
        {tr(
          "按审查组、分析轮次或执行尝试计数。已完成表示执行器返回结果。",
          "Counts review groups, analysis turns and attempts. Completed means a result was returned.",
        )}
      </small>
      {usage.length === 0 ? (
        <small>{tr("尚无执行记录", "No executions yet")}</small>
      ) : (
        usage.map((u) => (
          <article className="gp-group" key={JSON.stringify(u)}>
            <strong>
              {u.repository} · {stageLabel(u.stage, zh)}
            </strong>
            <small>{u.api_base_url}</small>
            <div className="oq-actions">
              {tr("选中", "Selected")} {u.selected} · {tr("完成", "Completed")} {u.completed} ·{" "}
              {tr("跳过", "Skipped")} {u.skipped} · {tr("阻塞", "Blocked")} {u.blocked}
            </div>
          </article>
        ))
      )}
      {data.attempts
        .filter((a) => a.skill_manifest?.some((r) => r.id === skill.id))
        .map((a) => (
          <small key={a.id}>
            {a.repository} #{a.origin_number} · {a.state}
          </small>
        ))}
    </>
  );
}
