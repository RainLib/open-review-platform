// Isolated HTTP contract fixture. Only use with the local-preview Next server.
import { runtimeFixture } from "./orca-runtime-fixture.mjs";
import { createServer } from "node:http";
const time = (mins) => new Date(Date.now() + mins * 60000).toISOString();
const install = {
  id: "aa111111-1111-4111-8111-111111111111",
  provider: "github",
  external_id: "example",
  api_base_url: "https://example.invalid",
  repository_scope: "atlas/*",
  active: true,
  verification_state: "verified",
  created_at: time(-100),
  updated_at: time(-90),
};
const dest = { id: "app1", name: "研发中心 · 飞书私信", provider: "feishu_dm", enabled: true, revision: 1 };
const policy = {
  id: "p1",
  provider: "github",
  api_base_url: install.api_base_url,
  repository: "atlas/mobile",
  mode: "manual",
  executor_profile: "codex",
  decision_backend: "jev",
  auto_admission_enabled: true,
  auto_admission_label: "orca:run",
  max_attempts: 1,
  max_execution_seconds: 900,
  max_feedback_cycles: 0,
  revision: 1,
  updated_at: time(-100),
};
const node = {
  policy: "p1",
  installation: "aa111111-1111-4111-8111-111111111111",
  node: "east-01",
  run: "run-03",
  state: "ready",
  active: 6,
  capacity: 8,
  effective_capacity: 7,
  pressure: 82,
  processes: 1,
  threads: 14,
  waiting: 2,
  tests: 1,
  rpm: 41,
  repository: "atlas/mobile",
  cpu: 62,
  heartbeat: time(0),
};
const members = ["林悦", "周澈", "王琦", "陈璐", "许安", "沈遥", "李然"].map((subject, i) => ({
  subject,
  github_id: i % 2 ? undefined : String(802631 + i),
  gitlab_id: i % 2 ? String(6941 + i) : undefined,
  active: true,
  role: i === 2 ? "owner" : i === 3 ? "admin" : "reviewer",
}));
const items = [
  [176, "登录后保留本地草稿", "mobile", "answer", 0],
  [181, "为导出报表增加时区选项", "console", "approve", 1],
  [164, "修复离线同步冲突", "sync", "reconcile", 4],
  [179, "修复空白通知重复推送", "api", "", 3],
  [173, "批量归档已完成的任务", "console", "expired", 5],
  [171, "统一工作区邀请链接", "auth", "accept", 2],
  [169, "分页查询增加游标校验", "api", "approve", 1],
  [166, "压缩上传前的图片预览", "mobile", "", 0],
  [162, "调整项目归档提示文案", "docs", "", 6],
  [156, "检查索引更新失败", "search", "investigate", 0],
];
const tasks = items.map(([num, title, repo, action, i], index) => ({
  id: "task" + num,
  installation_id: "aa111111-1111-4111-8111-111111111111",
  provider: "github",
  repository: "atlas/" + repo,
  origin_number: num,
  origin_kind: "issue",
  requested_by: members[i].subject,
  revision: 4,
  source_state: "ready",
  created_at: time(-200),
  updated_at: time(-12 - index),
  state: action === "approve" ? "awaiting_approval" : action === "accept" ? "completed" : "executing",
  flow: {
    action: action || undefined,
    title,
    assignee: members[i].subject,
    handler: num === 169 ? undefined : "王琦",
    viewer_role:
      action === "answer" || index < 3 || action === "accept"
        ? "handler"
        : num === 156
          ? "assignee"
          : undefined,
    ...([169, 173].includes(num)
      ? { escalated_at: time(-60), escalated_to: "王琦" }
      : { escalate_at: time(48) }),
    node: "east-01",
    due: time(108),
  },
}));
const notes = [],
  routes = [],
  writes = [];
const identities = members.map(({ subject }, i) => ({
  subject,
  recipient: i % 2 ? "" : "example_" + i,
  version: i % 2 ? "" : "v1",
}));
let state = "open",
  submitted = false,
  confirmed = false,
  accepted = false;
function detail(task) {
  const plan = {
    id: "plan1",
    revision: 3,
    created_by: "周澈",
    state: submitted ? "approved" : "awaiting_approval",
    created_at: time(-124),
    plan_sha256: "f".repeat(64),
    sections: {
      objective: task.flow.title,
      scope: "仅修改相关页面和回归测试。",
      verification: "离线验证，并检查历史数据。",
      risks: "旧版兼容性",
      unknowns: "无",
      acceptance_criteria: ["保留已有数据", "通过回归测试"],
    },
  };
  const attempt = {
    id: "attempt1",
    state: "running",
    attempt: 1,
    plan_revision: 3,
    created_at: time(-113),
    started_at: time(-110),
    orca: { node: "east-01", run_id: "run-03", dispatch_id: "dispatch-01" },
    ...(task.id === "task176"
      ? {
          orca_question: {
            id: "q1",
            question: "首次登录完成后，是否保留本地草稿，并在网络恢复时同步到云端？",
            state,
            expires_at: time(108),
          },
        }
      : {}),
  };
  const senders = ["林悦", "王琦"].map((subject) => ({
    provider: "feishu_dm",
    subject,
    state: "delivered",
    attempt: 1,
    updated_at: time(-12),
    replies:
      subject === "林悦"
        ? [
            {
              at: time(-4),
              result: "applied",
              command: "note",
              feedback: "delivered",
              note: "离线编辑的内容要保留。",
            },
          ]
        : [],
  }));
  return {
    task,
    plans: [plan],
    manage_sessions: true,
    plan_permissions: { can_approve_plan: !submitted && task.id === "task181", can_create_plan: false },
    attempts: task.flow.action === "approve" ? [] : [attempt],
    classifications: [],
    linked_reviews: [],
    receipts: [
      { kind: "dispatch", at: time(-105), id: "dispatch-01" },
      ...(state === "resumed" && task.id === "task176"
        ? ["answer", "sent", "resumed"].map((kind, i) => ({ at: time(i / 60), id: "q1", kind }))
        : []),
    ],
    assignments: {
      events: [
        {
          kind: "assigned",
          seq: "1",
          assignment: task.flow,
          at: time(-13),
          due_at: time(48),
          deliveries: senders,
          notes: notes.filter((n) => n.task === task.id),
        },
      ],
    },
    ...(task.id === "task164"
      ? { handoff_request: { id: "h1", state: confirmed ? "ready" : "reconciling", requester: "许安" } }
      : {}),
    ...(task.id === "task171"
      ? {
          attempts: [
            { ...attempt, pull_request_number: 428, branch_name: "feat/invite-171", state: "succeeded" },
          ],
          acceptance: {
            head_sha: "b".repeat(40),
            can_decide: !accepted,
            revision: 2,
            updated_at: time(-5),
            state: accepted ? "accepted" : "awaiting_acceptance",
            criteria: ["邀请链接仅限当前工作区"],
            criterion_review: [
              { criterion: "邀请链接仅限当前工作区", status: "passed", evidence: "scope.test.ts" },
            ],
          },
        }
      : {}),
  };
}
createServer(async (req, res) => {
  const url = new URL(req.url, "http://127.0.0.1"),
    p = url.pathname.replace(/^\/v1\/tenants\/(xingye|newco)\//, ""),
    q = url.searchParams;
  const json = (v, status = 200) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(v));
  };
  if (p === "/writes") return json(writes);
  if (req.headers["x-development-subject"] !== "fixture") return json({}, 403);
  if (p === "orca-operations" && req.method === "GET") return runtimeFixture(q,null,json);
  if (req.method !== "GET") {
    let raw = "";
    for await (const b of req) raw += b;
    const body = JSON.parse(raw || "{}");
    writes.push({ p, body });
    if(p==="orca-operations")return runtimeFixture(q,body,json);
    if(p.startsWith("work-plans/")&&p.endsWith("/retry"))return runtimeFixture(q,{action:"retry"},json);
    if (p === "agent-tasks/task176/sessions" && body.question_id === "q1" && body.revision === 4) {
      state = "resumed";
      tasks[0].flow.action = undefined;
    } else if (p === "agent-tasks/task164/sessions" && body.action === "confirm_takeover") confirmed = true;
    else if (p.endsWith("/notes"))
      notes.push({ actor: "林悦", at: time(0), body: body.text, task: p.split("/")[1] });
    else if (p.endsWith("/approve")) submitted = true;
    else if (p.endsWith("/acceptance")) accepted = true;
    else if (p === "orca-nodes") node.pending = body.action;
    else if (p.endsWith("/identities"))
      Object.assign(
        identities.find((m) => m.subject === body.subject),
        { recipient: body.recipient, version: "v2" },
      );
    else if (p === "notification-routes/preview")
      return json({
        notification_route_preview: {
          matches: routes.map((r) => ({
            route_id: r.id,
            destination_name: dest.name,
            disposition: "selected",
          })),
        },
      });
    else if (p === "notification-routes") routes.push({ ...body, id: "route1", revision: 1 });
    else if (p === "agent-task-policies") Object.assign(policy, body);
    else return json({}, 409);
    return json({ recorded: true });
  }
  const data = {
    "/v1/tenants": {
      tenants: [
        { slug: "xingye", name: "星野科技", role: "owner" },
        { slug: "newco", name: "星野数据", role: "owner" },
      ],
    },
    "/v1/me": { subject: "王琦" },
    installations: { installations: [install] },
    "setup-checkpoint": {
      current_step: url.pathname.includes("/newco/") ? "review_scope" : "complete",
      revision: 2,
    },
    "installations/aa111111-1111-4111-8111-111111111111/repositories": {
      repositories: ["mobile", "console", "api"].map((r, i) => ({
        external_id: String(i + 1),
        name: "atlas/" + r,
        archived: false,
      })),
    },
    "agent-task-policies": { agent_task_policies: [policy] },
    "agent-tasks": {
      agent_tasks: tasks.filter((t) =>
        q.get("waiting") === "delivery"
          ? ["accept", "review"].includes(t.flow.action)
          : q.get("waiting") === "mine"
            ? t.flow.viewer_role
            : q.get("waiting") === "escalated"
              ? t.flow.escalated_at
              : q.get("waiting")
                ? t.flow.action
                : true,
      ),
    },
    "notification-destinations": {
      notification_destinations: [dest, { ...dest, id: "app2", name: "研发值班群", provider: "slack" }],
    },
    "notification-routes": { notification_routes: routes },
    "notification-deliveries": { notification_deliveries: [] },
    "notification-destinations/app1/identities": { members: identities },
    members: { members },
    invitations: { invitations: [] },
    "access-requests": { requests: [] },
    "orca-nodes": {
      nodes: [
        node,
        ...["east-02", "south-01", "west-01"].map((name, i) => ({
          ...node,
          node: name,
          active: 3 - i,
          pending: undefined,
          state: i === 2 ? "draining" : "ready",
        })),
      ],
    },
  };
  if (data[p]) return json(data[p]);
  const task = tasks.find((t) => p === "agent-tasks/" + t.id);
  if (task) return json(detail(task));
  return json({}, 404);
}).listen(45921, "127.0.0.1", () => console.log("Local Orca fixture ready"));
