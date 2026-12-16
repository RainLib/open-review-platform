// Synthetic contracts for the local-only operations smoke test.
const id = (n) => "aa000000-1111-4111-8111-" + String(n).padStart(12, "0");
const ago = (n) => new Date(Date.now() - n * 60000).toISOString();
const plan = {
  id: id(1),
  title: "移动端离线同步与重试",
  revision: 0,
  approved: 3,
  slots: 2,
  paused: false,
  items: ["contract", "mobile", "docs", "release"].map((key, i) => ({
    id: id(i + 10),
    item_key: key,
    repository: ["atlas/contracts", "atlas/mobile", "guide/docs", "atlas/release"][i],
    issue_number: i === 2 ? null : 201 + i,
    issue_state: i === 2 ? "failed" : "published",
    state: ["completed", "executing", "", "waiting"][i],
    error_code: i === 2 ? "provider_issue_unconfirmed" : "",
    accepted: i === 0,
    retryable: i === 2,
    dependencies: [[], ["contract"], ["contract"], ["mobile", "docs"]][i],
    blockers: i === 3 ? ["mobile", "docs"] : [],
    agent_task_id: i === 1 ? "task176" : null,
  })),
};
const binding = {
  id: id(40),
  name: "offline-sync",
  version: 2,
  revision: 4,
  stage: "review",
  provider: "github",
  repository: "atlas/mobile",
  branch: "main",
  pattern: "src/**",
  candidates: [{ id: id(41), version: 3, checks: 4 }],
};
const trial = {
  id: id(45),
  name: "api-contract",
  version: 1,
  revision: 2,
  stage: "plan",
  repository: "atlas/contracts",
  branch: "main",
  candidates: [],
  trial: {
    id: id(46),
    actor: "mei",
    state: "active",
    version: 2,
    percent: 20,
    subjects: 5, pending: 0, total: 6,
    passed: 6,
    base_total: 28,
    base_passed: 27,
  },
};
const alerts = ["attention", "stale_report", "lease_expired", "delivery_stalled", "item_failed"].map(
  (kind, i) => ({
    kind,
    fingerprint: id(i + 70),
    object_id: id(i + 20),
    since_at: ago(16 - i * 3),
    repository: ["atlas/mobile", "atlas/contracts", "atlas/release", "guide/docs", "guide/docs"][i],
    task_id: i === 0 ? "task176" : undefined,
  }),
);
let limits = { attempts: 12, turns: 36, daily: 180, revision: 1, paused: false };
const events = ["waiting", "dispatched", "running", "execution_queued", "completed"].map((state, i) => ({
  seq: 100 - i,
  object_id: id(20 + i),
  plan_id: plan.id,
  task_id: i === 0 ? "task181" : "task176",
  origin_number: i === 0 ? 181 : 176,
  repository: "atlas/mobile",
  state,
  kind: ["placement", "dispatch", "attempt", "task", "turn"][i],
  code: i === 0 ? "workspace_attempt_limit" : i === 1 ? "east-02" : "",
  recorded_at: ago(i),
  revision: 2,
  current_state: i === 0 ? "execution_queued" : "executing",
}));
export function runtimeFixture(query, body, reply) {
  if (body) {
    switch (body.action) {
      case "quota":
        limits = { ...body, revision: limits.revision + 1 };
        break;
      case "ack":
        alerts.find((x) => x.fingerprint === body.fingerprint).actor = "林悦";
        break;
      case "control":
        plan.paused = body.paused;
        plan.slots = body.limit;
        plan.revision++;
        break;
      case "trial":
        binding.trial = {
          id: id(50),
          version: 3,
          state: "active",
          total: 0,
          passed: 0,
          base_total: 0,
          base_passed: 0,
          percent: body.percent,
        };
        break;
      case "promote":
        trial.trial.state = "promoted";
        trial.version = 2;
        break;
      case "stop":
        binding.trial.state = "stopped";
        break;
      case "retry":
        Object.assign(plan.items[2], { retryable: false, error_code: "", state: "queued" });
        break;
      case "requeue":
        events[0].current_state = "executing";
        break;
      default:
        return reply({}, 422);
    }
    return reply({ id: body.id || id(90) });
  }
  switch (query.get("section")) {
    case "health":
      return reply({
        usage: { running: 8, turns: 22, today: 71 },
        backlog: 4,
        open: alerts.length,
        unacknowledged: alerts.filter((x) => !x.actor).length,
        alerts,
        limits,
      });
    case "plans":
      return reply({ plans: [plan] });
    case "events":
      return reply({ events: events.filter((e) => !query.get("task") || e.task_id === query.get("task")) });
    case "skills":
      return reply({ bindings: [binding, trial] });
    default:
      return reply({}, 400);
  }
}
