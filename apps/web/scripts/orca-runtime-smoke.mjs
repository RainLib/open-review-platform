// Run only with the loopback orca-console fixture and a disposable Next app.
import { createRequire } from "node:module";
import assert from "node:assert/strict";
const { chromium } = createRequire(import.meta.url)("playwright");
const origin = "http://127.0.0.1:45922",
  root = origin + "/xingye/agent-work?view=runtime&section=",
  out = process.env.ORCA_SHOTS;
const browser = await chromium.launch({ headless: true });
try {
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 990 }, colorScheme: "light" });
  await ctx.addCookies(
    [
      ["open_review_local_session", "active"],
      ["open-review-ui-language", "zh-CN"],
    ].map(([name, value]) => ({ name, value, url: origin })),
  );
  const errors = [];
  await ctx.route("**/*", (r) => {
    if (new URL(r.request().url()).origin === origin) return r.continue();
    errors.push("unexpected origin");
    return r.abort();
  });
  const p = await ctx.newPage();
  p.on("pageerror", (e) => errors.push(e.message));
  p.setDefaultTimeout(9000);
  const view = p.locator(".oq-runtime");
  const button = (name) => view.getByRole("button", { name, exact: true }).first();
  async function open(section, shot) {
    await p.goto(root + section, { timeout: 50000 });
    await view.locator("section").first().waitFor();
    await p.waitForLoadState("networkidle");
    const overflow = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert.equal(overflow, 0);
    if (out && shot) {
      await p.screenshot({ path: out + "/" + shot + ".png", fullPage: true });
      if (shot.endsWith("-mobile")) await view.screenshot({ path: out + "/" + shot + "-panel.png" });
    }
    console.log("OK", section, shot || "");
  }
  async function action(name) {
    await button(name).click();
    const dialog = p.getByRole("dialog");
    if (name !== "重试节点") await dialog.locator("input").fill("本地隔离验收");
    const posted = p.waitForResponse(
      (r) => r.request().method() === "POST" && r.url().includes("/api/tenants/"),
    );
    await button("确认执行").click();
    const r = await posted;
    assert.equal(r.status(), 200);
    await dialog.waitFor({ state: "detached" });
    await view.getByText("操作已记录", { exact: false }).waitFor();
    console.log("applied", name);
  }
  for (const section of ["health", "events", "plans", "skills"]) await open(section, section);
  await p.setViewportSize({ width: 390, height: 844 });
  for (const section of ["health", "events", "plans", "skills"]) await open(section, section + "-mobile");
  await p.setViewportSize({ width: 1280, height: 920 });
  await open("health");
  await action("确认告警");
  await view.getByText("已确认 · 林悦").waitFor();
  await view.locator("[name=turns]").fill("18");
  await action("保存配额");
  await view.getByText("/ 18", { exact: true }).waitFor();
  await open("plans");
  await view.locator("[name=paused]").check();
  await action("应用调度");
  await view.getByText("已暂停", { exact: true }).waitFor();
  await action("重试节点");
  await button("重试节点").waitFor({ state: "detached" });
  await open("events");
  await action("补投消息");
  await button("补投消息").waitFor({ state: "detached" });
  await open("skills");
  await action("启动灰度");
  const candidate = view.locator("section").filter({ hasText: "offline-sync" });
  await candidate.getByRole("button", { name: "停止灰度" }).waitFor();
  assert.equal(await candidate.getByRole("button", { name: "全量启用" }).isDisabled(), true);
  await action("停止灰度");
  await button("启动灰度").waitFor();
  await action("全量启用");
  await view.getByText("api-contract · v2").waitFor();
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
