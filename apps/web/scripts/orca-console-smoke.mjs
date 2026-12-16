// Run against the disposable local UI and orca-console-fixture.mjs only.
import { createRequire } from "node:module";
import assert from "node:assert/strict";
const { chromium } = createRequire(import.meta.url)("playwright");
const origin = process.env.PROD_TEST === "1" ? "http://127.0.0.1:45923" : "http://127.0.0.1:45922",
  root = origin + "/xingye/agent-work",
  out = process.env.ORCA_SHOTS;
const cases = [
  "",
  "?waiting=mine",
  "?task=task176&view=trace",
  "?task=task176&view=history",
  "?task=task181&view=trace",
  "?task=task164&view=trace",
  "?task=task171&view=trace",
  "?waiting=escalated",
  "?view=workspace",
  "?view=people",
  "?view=routes",
  "?view=callback",
  "?view=nodes",
  "?view=policy",
  "",
  "?waiting=mine",
  "?task=task176&view=trace",
  "?task=task176&view=result",
  "?task=task176",
  "/setup/repositories?tenant=newco",
];
(async () => {
  const b = await chromium.launch({ headless: true });
  try {
    const ctx = await b.newContext({ viewport: { width: 1440, height: 940 }, colorScheme: "light" });
    await ctx.addCookies(
      [
        ["open_review_local_session", "active"],
        ["open-review-ui-language", "zh-CN"],
      ].map(([name, value]) => ({ name, value, url: origin })),
    );
    const errors = [];
    if (process.env.MUTATE === "1") {
      const r = await fetch("http://127.0.0.1:45921/writes");
      assert.deepEqual(await r.json(), [], "Start a clean isolated fixture before testing mutations");
    }
    await ctx.route("**/*", (r) => {
      const u = r.request().url();
      if (new URL(u).origin !== origin) {
        errors.push(u);
        return r.abort();
      }
      return r.continue();
    });
    const p = await ctx.newPage();
    p.setDefaultTimeout(6000);
    p.on("pageerror", (e) => errors.push(e.message));
    p.on("console", (e) => {
      if (e.type() === "error") errors.push(e.text().slice(0, 200));
    });
    async function visit(q) {
      await p.goto(q.startsWith("/") ? origin + q : root + q, { timeout: 45000 });
      if (!q.includes("missing")) await p.locator(".oq main h1").first().waitFor();
      await p.waitForLoadState("networkidle");
    }
    async function capture(i) {
      const info = await p.evaluate(() => [
        document.querySelector("h1").innerText,
        document.documentElement.scrollWidth - innerWidth,
        Array.from(document.querySelectorAll(".oq main *"))
          .filter(
            (el) =>
              el.getBoundingClientRect().right > innerWidth + 2 &&
              el.offsetWidth > 0 &&
              !el.closest(".oq-tabs"),
          )
          .slice(0, 4)
          .map((el) => el.className),
      ]);
      console.log(i, ...info);
      if (out) await p.screenshot({ path: out + "/view" + i + ".png", fullPage: i === "nodes-mobile" || i < 16 || i > 19 });
      assert.equal(info[1], 0);
      assert.deepEqual(info[2], []);
    }
    for (let i = 1; i <= 20; i++) {
      if (i === 15) await p.evaluate(() => localStorage.setItem("open-review-theme", "dark"));
      if (i === 16) await p.evaluate(() => localStorage.setItem("open-review-theme", "light"));
      if (i === 16) await p.setViewportSize({ width: 390, height: 844 });
      if (i === 19) await p.setViewportSize({ width: 1024, height: 820 });
      if (i === 20) await p.setViewportSize({ width: 1440, height: 940 });
      if (i === 18 && process.env.MUTATE === "1") {
        await visit("?waiting=mine");
        await p.locator('[data-task="task176"]').click();
        await p.waitForURL(/view=trace/);
        await p.locator(".oq-sheet textarea").first().fill("保留本地草稿，网络恢复后同步。");
        await p.getByRole("button", { name: "提交答复" }).click();
        await p.getByText("Orca 已恢复执行").waitFor();
      } else await visit(cases[i - 1]);
      if (i === 9) {
        assert.equal(await p.getByRole("link", { name: "仓库审查规则绑定" }).getAttribute("href"), "/xingye/rules/bindings");
      }
      if (i === 13) {
        const detail = p.locator(".oq-sheet");
        const text = await detail.innerText();
        for (const metric of ["当前上限", "7 / 8", "1 / 14", "2 / 1", "82%"]) {
          assert.ok(text.includes(metric), "Missing node metric " + metric);
        }
        await p.setViewportSize({ width: 390, height: 844 });
        await capture("nodes-mobile");
        if (out) await detail.screenshot({ path: out + "/metrics.png" });
        await p.locator(".oq-usage").nth(1).click();
        assert.equal(await detail.locator("h2").innerText(), "east-02");
        const stateFilter = p.getByRole("combobox", { name: "节点状态" });
        await stateFilter.selectOption("draining");
        assert.equal(await detail.locator("h2").innerText(), "west-01");
        await stateFilter.selectOption("");
        await p.locator(".oq-usage").first().click();
        await p.setViewportSize({ width: 1440, height: 940 });
      }
      if (i === 14) {
        const links = p.getByRole("navigation", { name: "审查策略" }).getByRole("link");
        assert.deepEqual(
          await links.evaluateAll((items) => items.map((item) => item.getAttribute("href"))),
          ["/xingye/rules", "/xingye/rules/bindings", "/xingye/rules/test-lab", "/xingye/review-config/general"],
        );
      }
      await capture(i);
    }
    if (process.env.MUTATE === "1") {
      p.on("dialog", (d) => d.accept());
      const click = async (name) => p.getByRole("button", { name, exact: true }).first().click();
      async function submit(label, path) {
        const [r] = await Promise.all([
          p.waitForResponse((r) => r.url().endsWith(path) && r.request().method() !== "GET"),
          click(label),
        ]);
        assert.ok(r.ok(), path + " " + r.status());
        console.log("OK", label, path);
        await p.waitForLoadState("networkidle");
      }
      await click("继续设置");
      await p.waitForURL(/review-scope/);
      await visit("?filter=delivery");
      assert.equal(await p.locator("[data-task]").count(), 1);
      await visit("");
      await p.getByRole("searchbox").fill("导出");
      assert.equal(await p.locator("[data-task]").count(), 1);
      await p.locator("[data-task]").click();
      await p.locator(".oq-side .oq-btn.primary").click();
      await p.waitForURL(/view=trace/);
      await submit("批准准确版本", "/plans/plan1/approve");
      await visit("?task=task164&view=trace");
      for (const box of await p.locator("input[type=checkbox]").all()) await box.check();
      await p.locator("textarea").first().fill("任务已停止，已核对待提交内容与恢复位置。");
      await submit("确认交接检查已完成", "/sessions");
      await visit("?task=task171&view=trace");
      for (const area of await p.locator("textarea").all()) await area.fill("已核验独立检查与提交内容。");
      await submit("接受需求", "/acceptance");
      await visit("?waiting=mine&task=task156");
      await p.locator(".oq-side textarea").fill("补充现场信息");
      await submit("提交说明", "/notes");
      await visit("?view=people");
      await p.locator("input[name=recipient]").fill("sample_recipient");
      await submit("保存映射", "/identities");
      await visit("?view=routes");
      await submit("保存路由", "/notification-routes");
      await p.locator("input[name=repository]").fill("atlas/mobile");
      await submit("预览匹配", "/notification-routes/preview");
      await visit("?view=nodes");
      await submit("排空节点", "/orca-nodes");
      await visit("?view=policy");
      await p.locator("#agent-policy-selection").selectOption("p1");
      await submit("保存仓库策略", "/agent-task-policies");
      const writes = await (await fetch("http://127.0.0.1:45921/writes")).json();
      assert.equal(writes.length, 10);
      assert.equal(writes[0].body.action, "answer");
      assert.equal(writes[0].body.question_id, "q1");
      assert.equal(writes[1].body.revision, 3);
      assert.equal(writes[2].body.handoff_id, "h1");
      assert.equal(writes[3].body.head_sha, "b".repeat(40));
      assert.equal(writes[4].body.event, "1");
      assert.equal(writes[5].body.destination_revision, 1);
      assert.equal(writes[8].body.run, "run-03");
      await visit("?task=missing&view=trace");
      assert.equal(await p.locator("textarea").count(), 0);
      await ctx.addCookies([{ name: "open-review-ui-language", value: "en", url: origin }]);
      await visit("");
      assert.match(await p.locator("h1").innerText(), /Task center/);
    }
    assert.deepEqual(errors, []);
  } finally {
    await b.close();
  }
})();
