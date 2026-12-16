import type { RuleBinding } from "@/lib/control-api";
export type Repo = { provider: string; api_base_url: string; repository: string; mirror?: string };
export type Sample = { key: string; contains: string; positive: string; negative: string };
export type Score = { key: string; positive: boolean; negative: boolean };
export type Batch = {
  token: string;
  passed: boolean;
  diffs: (Repo & { previous: number; next: number; revision: number; state: string })[];
};
export type Skill = {
  samples: Sample[];
  id: string;
  name: string;
  version: number;
  state: string;
  files: Record<string, string>;
  digest: string;
  origin: string;
  stages: string[];
  author: string;
  reviewer: string;
  note: string;
};
export type Binding = Repo & {
  id: string;
  skill_id: string;
  revision: number;
  active: boolean;
  name: string;
  stage: string;
  required: boolean;
  reference: string;
  pattern: string;
  branch: string;
  rule_key: string;
  rule_version_id?: string;
};
export type Ref = {
  id: string;
  workspace?: boolean;
  binding?: string;
  checks?: Pick<Sample, "key" | "contains">[];
  name: string;
  version: number;
  digest: string;
  stage: string;
  required: boolean;
  reference?: string;
};
export type Group = {
  matched?: string[];
  reason?: string;
  proofs?: { observation?: string; label: string; path: string; line: number }[];
  missing?: string[];
  paths: string[];
  rules: string[];
  skills: Ref[];
  status: string;
  evidence: number;
  skipped?: string[];
};
export type ConsoleData = {
  more: Record<string, boolean>;
  usage: (Repo & {
    skill_id: string;
    stage: string;
    selected: number;
    completed: number;
    skipped: number;
    blocked: number;
  })[];
  turns: (Repo & {
    id: string;
    origin_number: number;
    purpose: string;
    state: string;
    skill_missing: string[];
    skill_skipped: string[];
  })[];
  actor: string;
  nodes?: import("@/lib/control-api").PoolNode[];
  repos: Repo[];
  skills: Skill[];
  bindings: Binding[];
  scopes: RuleBinding[];
  rules: {
    id: string;
    version: number;
    set_id: string;
    name: string;
    state: string;
    rules: {
      key: string;
      severity: string;
      enforcement: string;
      content: { prompt?: string; rule?: string };
    }[];
  }[];
  rollbacks: {
    id: string;
    target: string;
    binding_id: string;
    state: string;
    author: string;
    revision: number;
    reason: string;
    reviewer: string;
    note: string;
  }[];
  events: { seq: number; action: string; actor: string; created_at: string; object_id: string }[];
  reviews: (Repo & { id: string; review_number: number; head_sha: string; groups: Group[]; state: string })[];
  attempts: (Repo & {
    id: string;
    task: string;
    revision: number;
    installation_id: string;
    retry_node?: string;
    retry_note?: string;
    origin_number: number;
    task_state: string;
    state: string;
    error_code: string;
    skill_manifest?: Ref[];
    skill_skipped?: string[];
    node_name?: string;
    run_id?: string;
    dispatch_id?: string;
  })[];
};
export type Command = (
  payload: Record<string, unknown>,
  endpoint?: string,
) => Promise<
  | {
      id: string;
      scores?: Score[];
      passed?: boolean;
      diffs?: Batch["diffs"];
      token?: string;
      groups?: Group[];
      files?: Record<string, string>;
      skipped?: string[];
    }
  | undefined
>;
export type ScreenProps = {
  data: ConsoleData;
  org: string;
  repo?: Repo;
  branch: string;
  skill?: Skill;
  binding?: Binding;
  run: Command;
  go: (tab: string, id?: string, bind?: string) => void;
  tab: string;
  id: string;
};
export const repoKey = (r: Repo) => JSON.stringify([r.provider, r.api_base_url, r.repository]);
export const scope = (r: Repo) => ({
  provider: r.provider,
  api_base_url: r.api_base_url,
  repository: r.repository,
});
export const stageLabel = (s: string, zh: boolean) =>
  zh
    ? (
        { plan: "规划", develop: "开发", verify: "验证", review: "Review", repair: "修复" } as Record<
          string,
          string
        >
      )[s] || s
    : s;
export const statusLabel = (s: string, zh: boolean) =>
  zh
    ? (
        {
          draft: "草稿",
          pending: "待审批",
          published: "已发布",
          rejected: "已退回",
          approved: "已批准",
          in_review: "审核中",
          retired: "已停用",
          selected: "已选中",
          running: "执行中",
          blocked: "已阻塞",
          failed: "失败",
          completed: "已返回结果",
          active: "生效",
          disabled: "禁用",
          shadow: "影子",
        } as Record<string, string>
      )[s] || s
    : s;
