import type { AutomationGate, MergeLevel, MergeRules } from "./control-api";

// Approval records outlive their authority. Show the server's current decision
// even when the same observation still includes the old grant for auditing.
export function mergeModeLabel(
  automatic: boolean,
  gate: Pick<AutomationGate, "outcome" | "rule_grant" | "rule_paused"> | undefined,
  zh: boolean,
) {
  if (gate?.rule_paused) return zh ? "自动合并已暂停" : "Automatic merging paused";
  if (gate?.outcome === "approved") {
    if (gate.rule_grant) return zh ? "规则授权" : "Rule grant";
    return zh ? "人工授权" : "Manual grant";
  }
  if (gate?.outcome === "revoked" || gate?.outcome === "expired")
    return zh ? "当前无有效授权" : "No active authorization";
  if (automatic) return zh ? "已配置自动合并" : "Automation configured";
  return zh ? "逐次批准" : "Manual approval";
}

export function initialRules(): MergeRules {
  return {
    target_branch: "",
    max_files: 3,
    max_lines: 100,
    paths: [{ path: "docs/", level: "low" }],
    automatic: false,
    promote_drafts: false,
  };
}

const bytes = (value: string) => new TextEncoder().encode(value).length;

export function validateRules(r: MergeRules, zh: boolean): string | undefined {
  const b = r.target_branch;
  if (
    !b ||
    bytes(b) > 255 ||
    ["@", "HEAD"].includes(b) ||
    b.startsWith("refs/") ||
    b.startsWith("-") ||
    b.endsWith(".") ||
    b.includes("..") ||
    b.includes("@{") ||
    /[\s~^:?*[\]\\]/.test(b) ||
    b.split("/").some((p) => !p || p.startsWith(".") || p.endsWith(".lock"))
  ) {
    return zh
      ? "填写确切的目标分支，例如 main 或 release/next。"
      : "Enter an exact branch such as main or release/next.";
  }
  if (
    !Number.isInteger(r.max_files) ||
    !Number.isInteger(r.max_lines) ||
    r.max_files < 1 ||
    r.max_files > 10 ||
    r.max_lines < 1 ||
    r.max_lines > 500
  ) {
    return zh ? "文件数为 1–10，增删总行数为 1–500。" : "Use 1–10 files and 1–500 changed lines.";
  }
  const seen = new Set<string>();
  for (const { path, level } of r.paths) {
    if (
      path.trim() !== path ||
      bytes(path) > 256 ||
      /[\\*?[\]\r\n\t]/.test(path) ||
      path
        .replace(/\/$/, "")
        .split("/")
        .some((p) => !p || p === "." || p === "..") ||
      seen.has(path) ||
      !["low", "medium", "high"].includes(level)
    ) {
      return zh
        ? "请输入不重复的文件路径或以 / 结尾的目录，不支持通配符。"
        : "Use distinct files or directory prefixes ending in /. Wildcards are unsupported.";
    }
    seen.add(path);
  }
  if (
    !r.paths.length ||
    r.paths.length > 32 ||
    (r.automatic && !r.paths.some((p) => p.level === "low")) ||
    (!r.automatic && r.promote_drafts)
  ) {
    return zh
      ? "可设 1–32 条路径。自动合并至少需要一条低风险路径。"
      : "Use 1–32 paths. Automatic mode needs at least one low-risk path.";
  }
}

// This is deliberately only a path simulation. The server evaluates the
// immutable review, both sides of moves, CI and provider evidence at write time.
export function previewPaths(r: MergeRules, input: string): MergeLevel | undefined {
  const paths = input
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter(Boolean);
  if (!paths.length) return;
  let level: MergeLevel = paths.length > r.max_files ? "medium" : "low";
  for (const name of paths) {
    if (name.split("/").some((p) => !p || p === "." || p === "..") || name.includes("\\")) return "high";
    const matches = r.paths.filter((p) => (p.path.endsWith("/") ? name.startsWith(p.path) : name === p.path));
    if (matches.some((m) => m.level === "high")) return "high";
    if (!matches.length || matches.some((m) => m.level === "medium")) level = "medium";
  }
  return level;
}
