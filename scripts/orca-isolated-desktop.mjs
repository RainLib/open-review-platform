// Run alone with deterministic adapters, or inside TestLocalOrcaRepository with
// the built Go CLI, a private HOME, a local repository and loopback control API.
import assert from "node:assert/strict";
import { realpathSync, readFileSync, writeFileSync, unlinkSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";
import { execFileSync } from "node:child_process";
import {
  Desktop,
  taskLink,
  listen,
} from "../deploy/orca/task-inbox/src/desktop.ts";
import { runCLI } from "../deploy/orca/task-inbox/src/cli.ts";

const real = process.argv[2] === "--loopback";
const dir = real ? realpathSync(process.env.HOME) : "/fixtures/local";
const task = real ? process.argv[3] : "11324132-4312-4012-8123-111111111111";
const session = "12345678-1234-4123-8123-123456781234";
const token = "d".repeat(64);
const storage = new Map();
const branch = real ? "employee/issue-19" : "review/" + task;
const repository = real
  ? "github.com/team/repo"
  : "git.example.test/sub/org/team/repo";
const tree = {
  id: "repo::" + dir,
  path: dir,
  branch,
  hostId: "local",
  repoId: "repo",
  isBare: false,
  isArchived: false,
  name: "local",
  environment: { id: "local" },
  git: { branch: "refs/heads/" + branch, isBare: false, path: dir },
  address: { environment: "local", worktree: "id:repo::" + dir },
};
const orca = {
  storage: {
    get: async (k) => storage.get(k) ?? null,
    set: async (k, v) => storage.set(k, v),
  },
  host: {
    call: async (name) => {
      assert.equal(name, "workspace.readContext");
      return { workspaceId: tree.id, branch };
    },
  },
};
let creates = 0,
  updates = 0,
  binds = 0,
  activated = 0,
  duplicate = false,
  active = "",
  watch,
  stops = 0,
  device = session;
const t = {
  id: task,
  revision: 1,
  api_base_url: "https://git.example.test/sub/api/v4",
  provider: "gitlab",
  origin_number: 19,
  origin_kind: "issue",
  repository: "org/team/repo",
  base_sha: "a".repeat(40),
  transfer: "ready",
};
const page = { tenant: session, subject: "employee", tasks: [t] };
const run = async (tool, args, opts) => {
  if (tool === "orca") {
    assert.deepEqual(args.slice(-3), ["--environment", "local", "--json"]);
    let result;
    if (args[0] === "status")
      result = { runtime: { state: "ready", reachable: true } };
    else if (args[0] === "plugin") {
      assert.deepEqual(args.slice(0, -3), [
        "plugin",
        "update",
        "local.openreview-task-inbox",
      ]);
      updates++;
      return { approval: true };
    } else if (args[0] === "repo") {
      const match = {
        kind: "git",
        id: "repo",
        hostId: "local",
        path: dir,
        gitRemoteIdentity: { canonicalKey: repository },
      };
      result = { repos: duplicate ? [match, match] : [match] };
    } else if (args[1] === "list")
      result = { worktrees: real || creates ? [tree] : [] };
    else if (args[1] === "show") {
      assert.equal(args[3], "id:" + tree.id);
      result = { worktree: tree };
    } else if (args[1] === "activate") {
      activated++;
      result = { activated: true, worktreeId: tree.id, repoId: tree.repoId };
    } else if (args[1] === "create") {
      assert(!real);
      creates++;
      assert.deepEqual(args.slice(0, -3), [
        "worktree",
        "create",
        "--repo",
        "id:repo",
        "--name",
        "review-" + task,
        "--base-branch",
        t.base_sha,
        "--branch",
        branch,
        "--setup",
        "skip",
        "--no-parent",
        "--reference",
        "https://" + repository + "/-/issues/19",
      ]);
      result = { worktree: tree };
    } else assert.fail("unknown native call");
    return { ok: true, _meta: { runtimeId: "test" }, result };
  }
  assert.equal(tool, "openreview-orca");
  if (real) return runCLI(tool, args, opts);
  if (args[0] === "desktop") {
    if (args[1] === "context") return { root: dir, repository, branch };
    if (args[1] === "pair") {
      assert(!args.includes("1".repeat(32)));
      assert.equal(JSON.parse(opts.input).code, "1".repeat(32));
      active = device;
    }
    return {
      active,
      profiles: [{ id: device, workspace: "lab", subject: "employee" }],
    };
  }
  assert.equal(opts.device, device);
  switch (args[1]) {
    case "show":
      return page;
    case "inspect":
      return { branch, root: dir, head: t.base_sha };
    case "bind":
      binds++;
      Object.assign(t, { receipt: "bind", branch, head_sha: t.base_sha });
      return {};
    case "watch-review":
      return {
        digest: token,
        path: "main.go",
        personal: { text: "package a\n" },
        remote: { text: "package b\n" },
      };
    case "watch-stop":
    case "watch-abort":
      return {};
    default:
      assert.fail("unknown CLI call");
  }
};
function spawn(args, opts, event, close) {
  assert(args.includes("--supervised") && args.includes("--repo"));
  assert.equal(opts.cwd, dir);
  watch = { args, opts, event };
  return async () => {
    stops++;
    close();
  };
}
const client = new Desktop(orca, run, real ? undefined : spawn);
const send = (action, options = {}) => client.request({ action, ...options });
try {
  const pair = real
    ? JSON.parse(readFileSync(0, "utf8"))
    : {
        api: "https://fixture.invalid",
        workspace: "lab",
        code: "1".repeat(32),
      };
  if (real) assert.match(pair.api, /^http:\/\/127\.0\.0\.1:\d+$/);
  const v = await send("pair", pair);
  assert(v.online);
  assert.equal(v.current.repository, repository);
  device = v.active;
  const target = async () => {
    const data = await run("openreview-orca", ["personal", "show", task], {
      device,
    });
    const link = taskLink(data, data.tasks[0]);
    assert(link);
    return { link, context: v.current.key, id: device };
  };
  const start = await target();
  duplicate = true;
  await assert.rejects(send("prepare", start));
  duplicate = false;
  await send("prepare", start);
  assert.equal(activated, 1);
  if (!real) {
    assert.equal(creates, 1);
    assert.equal(binds, 1);
    await send("prepare", await target());
    assert.equal(creates, 1);
  }
  const opts = await target();
  await assert.rejects(send("start", { ...opts, context: "stale" }));
  await assert.rejects(
    send("start", { ...opts, link: { ...opts.link, key: "f".repeat(64) } }),
  );
  if (real) {
    const name = dir + "/desktop-diff.go";
    writeFileSync(name, "package preview\n", { flag: "wx" });
    try {
      assert.match(
        (await send("preflight", opts)).message,
        /desktop-diff.go.*未跟踪/,
      );
      assert.match((await send("diff", opts)).preview.diff, /package preview/);
    } finally {
      unlinkSync(name);
    }
  }
  await send("start", opts);
  await assert.rejects(send("forget", { id: device }));
  await assert.rejects(send("update"));
  if (real) {
    const ready = async () => {
      for (let i = 0; i < 60; i++) {
        const s = await send("status");
        if (s.jobs[0]?.version > 0) return;
        await sleep(100);
      }
      assert.fail("no supervised watcher receipt");
    };
    await ready();
    const live = await target();
    assert(live.link.active);
    await send("pause", { id: task });
    await send("start", live);
    await ready();
    await assert.rejects(send("finish", await target()));
    assert.equal((await target()).link.active, live.link.active);
    await send("abort", await target());
    await send("start", await target());
    await ready();
    const session = (await target()).link.active;
    const stopCloud = listen(
      [
        "personal",
        "watch",
        task,
        "--side",
        "cloud",
        "--repo",
        "--session",
        session,
        "--supervised",
        "--interval",
        "250ms",
      ],
      { cwd: process.argv[4], device },
      () => {},
      () => {},
    );
    try {
      const git = (...args) =>
        execFileSync("git", ["-C", dir, ...args], { encoding: "utf8" }).trim();
      writeFileSync(dir + "/during-watch.go", "package example\n", {
        flag: "wx",
      });
      git("add", "during-watch.go");
      git(
        "-c",
        "user.email=local@example.invalid",
        "-c",
        "user.name=Fixture",
        "commit",
        "-m",
        "during watch",
      );
      for (let i = 0; i < 90; i++) {
        if ((await send("status")).jobs[0].state.includes("已停止")) break;
        await sleep(100);
      }
      const changed = {
        ...(await target()),
        context: (await send("status")).current.key,
      };
      assert.notEqual(changed.context, opts.context);
      await send("prepare", changed);
      await assert.rejects(send("start", changed));
      await assert.rejects(send("report", changed));
      await send("reconcile", changed);
      await ready();
      for (let i = 0; i < 60; i++) {
        const data = (
          await runCLI("openreview-orca", ["personal", "show", task], {
            device,
          })
        ).tasks[0];
        if (data.live_converged) break;
        await sleep(100);
      }
      assert.equal(
        readFileSync(process.argv[4] + "/during-watch.go", "utf8"),
        "package example\n",
      );
      await send("finish", changed);
      await send("report", { ...(await target()), context: changed.context });
      assert.equal((await target()).link.head, git("rev-parse", "HEAD"));
      console.log(
        "Pending peer rejected, explicit discard, commit detection, reopen, reconcile, cloud receipt, close and report passed",
      );
    } finally {
      await stopCloud();
    }
    assert.equal((await target()).link.active, "");
    await send("forget", { id: device });
    console.log(
      "Orca controller -> device pairing -> Git context -> supervised watcher -> pause, resume and close passed",
    );
  } else {
    Object.assign(t, { live_repository: true, live_session: session });
    const current = await target();
    watch.event({ offline: true });
    assert.match((await send("status")).jobs[0].state, /重试/);
    watch.event({
      version: 2,
      session,
      scan: true,
      conflicts: { "main.go": token },
    });
    watch.event({ version: 2, session, scan: false });
    await assert.rejects(
      send("review", { ...current, digest: "c".repeat(64) }),
    );
    const choice = { ...current, digest: token };
    await assert.rejects(send("remote", choice));
    const diff = await send("review", choice);
    assert.match(diff.review.diff, /- package a\n\+ package b/);
    assert.equal((await send("status")).review, undefined);
    await send("remote", choice);
    assert(watch.args.includes("--resolve-remote"));
    watch.event({
      version: 3,
      session,
      scan: true,
      conflicts: { "main.go": token },
    });
    await send("review", choice);
    await send("local", choice);
    assert(watch.args.includes("--resolve-local"));
    await send("finish", current);
    Object.assign(t, {
      live_session: null,
      transfer: null,
      worker_available: true,
      receipt: null,
      branch: null,
    });
    await send("start", await target());
    assert(watch.args.includes("--worker"));
    await send("auto", { enabled: true });
    await client.tick();
    assert.equal(updates, 0);
    Object.assign(t, { live_session: session, live_worker: true });
    await send("abort", await target());
    assert.equal(stops, 4);
    await client.tick();
    await client.tick();
    assert.equal(updates, 1);
    assert.match((await send("status")).update, /授权/);
    tree.hostId = "ssh";
    assert.equal((await send("status")).current, undefined);
    console.log(
      "Desktop adapter passed: self-hosted GitLab, ambiguity, create/reuse/bind, stale context, offline, Diff, both choices, Worker, update deferral and approval",
    );
  }
} finally {
  await client.close();
}
