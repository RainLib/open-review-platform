// Launched by TestLocalOrcaBrowser with a production build and a private API.
import { createRequire } from "node:module";
import { createServer } from "node:http";
import assert from "node:assert/strict";
import { resolve } from "node:path";
const [build, api] = process.argv.slice(2);
assert.match(api, /^http:\/\/127\.0\.0\.1:\d+$/);
const { chromium } = createRequire(import.meta.url)("playwright");
process.chdir(build);
Object.assign(process.env, {
  ENVIRONMENT: "development",
  OPEN_REVIEW_LOCAL_PREVIEW: "true",
  CONTROL_API_URL: api,
  CONTROL_API_DEVELOPMENT_SUBJECT: "fixture",
  NODE_ENV: "production",
});
const next = createRequire(resolve("package.json"))("next")({
  dev: false,
  dir: process.cwd(),
  hostname: "127.0.0.1",
});
await next.prepare();
const server = createServer(next.getRequestHandler());
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const origin = "http://127.0.0.1:" + server.address().port;
const browser = await chromium.launch({ headless: true });
try {
  const ctx = await browser.newContext({
    viewport: { width: 1440, height: 980 },
  });
  await ctx.addCookies(
    [
      ["open_review_local_session", "active"],
      ["open-review-ui-language", "zh-CN"],
    ].map(([name, value]) => ({ name, value, url: origin })),
  );
  await ctx.route("**/*", (r) =>
    new URL(r.request().url()).origin === origin ? r.continue() : r.abort(),
  );
  const p = await ctx.newPage();
  p.setDefaultTimeout(10000);
  p.on("pageerror", (e) => console.error(e.message));
  p.on("response", (r) => {
    if (r.status() >= 400) console.error(r.status(), r.url());
  });
  const view = p.locator(".oq-runtime");
  async function open(section) {
    await p.goto(origin + "/xingye/agent-work?view=runtime&section=" + section);
    await view.waitFor();
    await p.waitForLoadState("networkidle");
    assert.equal(
      await p.evaluate(() => document.documentElement.scrollWidth - innerWidth),
      0,
    );
    if (process.env.ORCA_SHOTS)
      await p.screenshot({
        path:
          process.env.ORCA_SHOTS +
          "/" +
          section +
          "-" +
          p.viewportSize().width +
          ".png",
        fullPage: true,
      });
  }
  async function save(name) {
    await view.getByRole("button", { name, exact: true }).click();
    await view.locator(".or-overlay input").fill("隔离验收");
    const result = p.waitForResponse(
      (r) =>
        r.request().method() === "POST" && r.url().endsWith("orca-operations"),
    );
    await view.getByRole("button", { name: "确认执行" }).click();
    assert.equal((await result).status(), 200);
    await view.locator(".or-overlay").waitFor({ state: "detached" });
  }
  try {
    await open("events");
    await view.getByText("run_lab", { exact: false }).first().waitFor();
    await view.getByText("PR / MR #42", { exact: false }).first().waitFor();
    if (process.env.ORCA_TEST_PERSONAL) {
      assert.equal(await view.getByText(/镜像分支提交与回执不符/).count(),1);
      assert.equal(await view.getByText(/分支和基线已核对/).count(),2);
      assert.equal(
        await view
          .getByText(/employee\/issue-19 .*个人回执，待独立验收/)
          .count(),
        2,
      );
    }
    await open("threads");
    await view.getByText(/thread_lab/).first().waitFor();
    await view.locator("[name=slots]").first().fill("2");
    await save("应用建议池容量");
    await view.getByRole("button",{name:"应用容量",exact:true}).waitFor();
    await save("应用容量");
    if (process.env.ORCA_TEST_PERSONAL) {
      await open("handoffs");
      await view.getByText(/employee\/issue-19/).first().waitFor();
      await view.getByRole("button",{name:"改派交接"}).first().waitFor();
      await view.getByText("PR / MR #3",{exact:true}).waitFor();
    }
    await open("routes");
    for (const key of ["required", "scan", "shadow"])
      await view.locator("[name=" + key + "]").check();
    await save("保存路由");
    await open("health");
    await view.locator("[name=turns]").fill("4");
    await save("保存配额");
    const github = JSON.stringify([
      "github",
      "https://api.github.com",
      "team/repo",
    ]);
    const gitlab = JSON.stringify([
      "gitlab",
      "https://gitlab.example.invalid/api/v4",
      "team/repo",
    ]);
    const governance = origin + "/xingye/agent-work?view=governance";
    await p.goto(
      governance + "&tab=preview&repo=" + encodeURIComponent(github),
    );
    async function preview(stage, key, expected) {
      await p.locator("[name=preview-stage]").selectOption(stage);
      if (stage === "review")
        await p.locator("[name=paths]").fill("src/retry.ts\ndocs/readme.md");
      const wait = p.waitForResponse(
        (r) =>
          r.request().method() === "POST" && r.url().endsWith("skill-console"),
      );
      await p.getByRole("button", { name: "检查匹配", exact: true }).click();
      const response = await wait;
      assert.equal(response.status(), 200);
      assert.equal(
        response.request().postDataJSON().api_base_url,
        JSON.parse(key)[1],
      );
      const result = await response.json();
      const skills = result.groups.flatMap((g) => g.skills ?? []);
      assert.deepEqual(
        skills.map((s) => s.id),
        expected ? [process.env.ORCA_TEST_VERSION] : [],
      );
      if (expected)
        await p
          .getByText(/fixture-retry v1/)
          .first()
          .waitFor();
    }
    await preview("develop", github, true);
    await preview("review", github, true);
    if (process.env.ORCA_SHOTS)
      await p.screenshot({
        path: process.env.ORCA_SHOTS + "/preview-1440.png",
        fullPage: true,
      });
    await p.locator("select[name=repo]").selectOption(gitlab);
    await p.waitForURL(
      (url) =>
        url.searchParams.get("repo") === gitlab &&
        url.searchParams.get("tab") === "repos",
    );
    await p
      .getByRole("button", { name: "预览匹配", exact: true })
      .first()
      .click();
    await preview("review", gitlab, false);
    await preview("develop", gitlab, false);
    console.log(
      "Same repository name, different provider and instance, frozen version matched",
    );
    await p.goto(origin + "/xingye/agent-work?view=bots");
    const bots = p.locator(".ob-center");
    const button = (name) => bots.getByRole("button", { name, exact: true });
    const chooseSelf = () =>
      bots
        .locator(".ob-list button")
        .filter({ hasText: "git.example.invalid/sub" })
        .click();
    async function botSave(name) {
      await button(name).click();
      const dlg = bots.locator("dialog[open]");
      await dlg.locator("input").fill("local integration");
      const saved = p.waitForResponse(
        (r) => r.request().method() === "POST" && r.url().endsWith("/bots"),
      );
      await dlg.getByRole("button", { name: "确认执行" }).click();
      assert.equal((await saved).status(), 200);
      await dlg.waitFor({ state: "hidden" });
    }
    await bots
      .getByText(/run_lab/)
      .first()
      .waitFor();
    await bots.getByText("追踪任务").first().waitFor();
    if (process.env.ORCA_TEST_PERSONAL) {
      await bots.getByText(/分支和基线已核对/).first().waitFor();
      await bots.getByText(/run_personal/).first().waitFor();
    }
    if (process.env.ORCA_TEST_PERSONAL)
      await bots
        .getByText(/→ engineer/)
        .first()
        .waitFor();
    if (process.env.ORCA_SHOTS)
      await p.screenshot({
        path: process.env.ORCA_SHOTS + "/bot-trace-1440.png",
        fullPage: true,
      });
    await bots.locator("input[name=delivery]").fill("fixture-github-18");
    const searched = p.waitForResponse(r=>r.url().includes("bots?delivery=fixture-github-18"));
    await bots.getByRole("button",{name:"查找投递"}).click();
    assert.equal((await searched).status(),200);
    await bots.getByRole("button",{name:"清除"}).waitFor();
    await bots.getByText("追踪任务",{exact:true}).first().waitFor();
    await bots.getByRole("button",{name:"清除"}).click();
    await chooseSelf();
    await bots.locator("input[name=issues]").check();
    await bots.locator("input[value=implement]").check();
    await botSave("连接仓库");
    await bots.locator("input[name=actor]").fill("14");
    await bots.locator("input[name=subject]").fill("engineer");
    await botSave("绑定成员");
    await bots.getByText("#14 → engineer").waitFor();
    await bots.locator("input[name=reviews]").check();
    await botSave("保存策略");
    await p.reload();
    await chooseSelf();
    assert.equal(await bots.locator("input[name=reviews]").isChecked(), true);
    await bots.getByText("#14 → engineer").waitFor();
    await p.evaluate(() => window.scrollTo(0, 0));
    if (process.env.ORCA_SHOTS)
      await p.screenshot({
        path: process.env.ORCA_SHOTS + "/bots-1440.png",
        fullPage: true,
      });
    await botSave("轮换 Webhook 密钥");
    await botSave("停用连接");
    await botSave("重新启用");
    await p.setViewportSize({ width: 390, height: 844 });
    assert.equal(
      await p.evaluate(() => document.documentElement.scrollWidth - innerWidth),
      0,
    );
    await p.evaluate(() => window.scrollTo(0, 0));
    if (process.env.ORCA_SHOTS)
      await p.screenshot({
        path: process.env.ORCA_SHOTS + "/bots-390.png",
        fullPage: true,
      });
    console.log(
      "Bot enrollment, actor mapping, policy, rotation and lifecycle passed",
    );
    for (const section of [
      "routes",
      "threads",
      "handoffs",
      "events",
      "plans",
      "skills",
      "health",
    ])
      await open(section);
    if(process.env.ORCA_TEST_PERSONAL){
      await open("handoffs");
      await save("核验并归档");
      await view.getByText("已验收归档",{exact:true}).waitFor();
      console.log("Personal Issue 19 -> current PR 3 -> same SHA Review and CI -> archive passed");
    }
    console.log(
      "Browser -> Next -> Go -> PostgreSQL, desktop and mobile passed",
    );
  } catch (e) {
    console.error((await p.locator("body").innerText()).slice(0, 700));
    throw e;
  }
} finally {
  await browser.close();
  server.closeAllConnections();
  server.close();
  await next.close();
}
process.exit(0);
