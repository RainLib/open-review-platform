// Launched by TestLocalOrcaBrowser with a production build and a private API.
import { spawnSync } from "node:child_process";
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
    if (process.env.ORCA_WATCH_UI) {
      for (const width of [1440, 390]) {
        await p.setViewportSize({ width, height: 900 });
        await open("handoffs");
        if (process.env.ORCA_COLLAB_UI) {
          await view.getByText(/Worker 协同编辑 .*1 个变更文件/).waitFor();
          await view.getByText(/个人端最后联系 .*Worker 最后联系/).waitFor();
        } else {
          await view.getByText(/工作树实时同步 .*2 个文件/).waitFor();
          await view.getByText(/个人端最后联系 .*云端最后联系/).waitFor();
        }
        await view.getByText(/同步冲突 .*1/).waitFor();
        assert.equal(await view.getByRole("button", {name:"核验并归档"}).count(), 0);
        assert.doesNotMatch(await view.innerText(), /package mine|package theirs|tracked\.go|retry\.go/);
      }
      console.log("Live conflict and heartbeat metadata passed on desktop and mobile");
    } else {
    if (!process.env.ORCA_TEST_RETURN) {
      await p.goto(origin + "/xingye/agent-work");
      await p.waitForLoadState("networkidle");
      await p.getByText("我的 Orca 设备",{exact:true}).click();
      await p.getByLabel("设备名称").fill("Waiting for first pulse");
      await p.getByRole("button",{name:"生成配对码"}).click();
      const pending = await p.locator("#orca-devices [role=status] code").innerText();
      const redeemed = await fetch(api+"/v1/tenants/xingye/orca-devices",{
        method:"POST", headers:{"Content-Type":"application/json"},
        body:JSON.stringify({action:"redeem",code:pending}),
      });
      assert.equal(redeemed.status,200);
      await redeemed.body.cancel();
      await p.getByRole("button",{name:"刷新设备"}).click();
      await p.locator("details").getByText("等待客户端确认",{exact:true}).first().waitFor();
      assert.equal(await p.locator("#orca-devices [role=status] code").count(),0);
      assert.equal(await p.locator("details").getByText("在线",{exact:true}).count(),0);
      if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS+"/devices-confirming.png"});
      await p.getByRole("button",{name:"撤销设备"}).first().click();
      await p.getByRole("button",{name:"确认撤销"}).click();
      await p.getByText("已撤销",{exact:true}).first().waitFor();
      console.log("Redeemed but unconfirmed device offline, code hidden and pending grant revoked");
      await p.getByLabel("设备名称").fill("Local Mac");
      await p.getByRole("button",{name:"生成配对码"}).click();
      await p.getByText("等待配对",{exact:true}).first().waitFor();
      const device = (action,input) => spawnSync(process.env.ORCA_TEST_CLI,["desktop",action],{
        input, timeout:12000,env:{HOME:process.env.ORCA_DEVICE_HOME,PATH:process.env.PATH},
      }).status;
      const code=await p.locator("#orca-devices [role=status] code").innerText();
      assert.equal(device("pair",JSON.stringify({api,workspace:"xingye",code})),0);
      assert.equal(device("pulse"),0);
      await p.getByRole("button",{name:"刷新设备"}).click();
      await p.locator("details").getByText("在线",{exact:true}).first().waitFor();
      assert.equal(await p.locator("#orca-devices [role=status] code").count(),0);
      if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS+"/devices-online.png"});
      await p.setViewportSize({width:390,height:844});
      assert.equal(await p.evaluate(()=>document.documentElement.scrollWidth-innerWidth),0);
      if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS+"/devices-mobile.png"});
      await p.getByRole("button",{name:"撤销设备"}).first().click();
      await p.getByRole("button",{name:"确认撤销"}).click();
      await p.getByText("已撤销",{exact:true}).nth(1).waitFor();
      assert.equal(await p.locator("#orca-devices [role=status] code").count(),0);
      assert.equal(device("pulse"),1);
      await p.setViewportSize({width:1440,height:980});
      if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS+"/devices.png"});
      console.log("Device pairing and revocation passed");
    }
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
        process.env.ORCA_TEST_RETURN ? 3 : 2,
      );
    }
    await open("delivery");
    await view.getByText("Review 投递追踪").waitFor();
    await save("启用自动重投");
    await save("停用自动重投");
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
    if (process.env.ORCA_TEST_PERSONAL) {
      await view.getByRole("link", {name:"定位投递"}).click();
      await view.getByRole("link",{name:"查看全部投递"}).waitFor();
      assert.match(p.url(),/incident=[0-9a-f-]{36}/);
      const trace = view.locator(".or-delivery details[open]");
      assert.equal(await trace.count(),1);
      assert.match(await trace.innerText(),/https:\/\/api.github.com · team\/repo #3/);
      assert.match(await trace.innerText(), /review.run.acknowledged[\s\S]*消费状态 completed[\s\S]*review.run.admitted[\s\S]*消费状态 completed/);
      assert.equal(await view.getByRole("button",{name:"重投原消息"}).count(),0);
      if(process.env.ORCA_SHOTS)
        await p.screenshot({path:process.env.ORCA_SHOTS + "/delivery-focus-1440.png",fullPage:true});
      await view.getByRole("link",{name:"查看全部投递"}).click();
      await view.getByText("接入检查",{exact:true}).waitFor();
      console.log("Health -> exact provider incident -> current delivery -> all deliveries passed");
    }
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
      "delivery",
      "handoffs",
      "events",
      "plans",
      "skills",
      "health",
    ])
      await open(section);
    if(process.env.ORCA_TEST_PERSONAL){
      await open("handoffs");
      if(process.env.ORCA_TEST_RETURN){
        await view.getByText(/工作树快照已接收 · SHA-256 [0-9a-f]{16}/).waitFor();
        await view.getByRole("button",{name:"查看全部回交文件"}).click();
        await view.getByText("61 个路径 · 62 条变更",{exact:true}).waitFor();
        await view.getByText("仓库.sql",{exact:true}).waitFor();
        await view.getByRole("button",{name:"下一页文件"}).click();
        await view.getByText("51–62 / 62",{exact:true}).waitFor();
        await view.getByText("retry.go",{exact:true}).waitFor();
        assert.equal(await p.evaluate(()=>document.documentElement.scrollWidth-innerWidth),0);
        if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS+"/manifest.png",fullPage:true});
        await view.getByRole("button",{name:"收起文件清单"}).click();
        await save("交回云端");
        await view.getByText(/查看回交计划/).waitFor();
        assert.equal(await view.getByRole("button",{name:"交回云端"}).count(),0);
        await p.evaluate(()=>window.scrollTo({top:0,behavior:"instant"}));
        if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS + "/cloud-return-390.png",fullPage:true});
        await view.getByText(/查看回交计划/).click();
        await p.getByText("开发者申请交回云端",{exact:true}).first().waitFor();
        await p.getByText("管理员确认回交云端",{exact:true}).first().waitFor();
        await p.getByRole("link",{name:"审批前核对个人提交"}).click();
        await p.getByText(/Worktree SHA-256 [a-f0-9]{64}.*Pending edits: 1.*retry.go/).first().waitFor();
        await p.getByText("个人回交提交",{exact:true}).waitFor();
        await p.getByRole("button",{name:"查看全部回交文件"}).click();
        await p.getByText("61 个路径 · 62 条变更",{exact:true}).waitFor();
        await p.getByRole("button",{name:"收起文件清单"}).click();
        console.log("Full manifest and pagination verified before and after handback");
        await p.waitForFunction(()=>{const y=document.getElementById("personal-checkpoint")?.getBoundingClientRect().y;return y>=60 && y<220});
        if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS + "/checkpoint-390.png"});
        await p.evaluate(()=>window.scrollTo({top:0,behavior:"instant"}));
        await p.getByText(/Personal handback .*Commit [a-f0-9]{40} on employee\/issue-19/).first().waitFor();
        assert.equal(await p.evaluate(() => document.documentElement.scrollWidth - innerWidth),0);
        if(process.env.ORCA_SHOTS) await p.screenshot({path:process.env.ORCA_SHOTS + "/cloud-plan-390.png",fullPage:true});
        console.log("Personal Issue 19 -> frozen cloud return plan passed");
      }else{
      await save("核验并归档");
      await view.getByText("已验收归档",{exact:true}).waitFor();
      console.log("Personal Issue 19 -> current PR 3 -> same SHA Review and CI -> archive passed");
      }
    }
    if (!process.env.ORCA_TEST_RETURN) {
      await p.setViewportSize({width:1440,height:1000});
      await p.goto(origin+"/xingye/agent-work?devices=1#orca-devices");
      await p.getByLabel("设备名称").waitFor();
      const policyPage = async () => {
        await p.goto(origin + "/xingye/agent-work?view=policy");
        await p.waitForLoadState("networkidle");
        const picker = p.locator("#agent-policy-selection");
        const choice = picker.locator("option").filter({hasText:"GitHub · team/repo"});
        await picker.selectOption(await choice.getAttribute("value"));
        await p.getByLabel(/必需的独立 CI 检查/).waitFor();
      };
      await policyPage();
      await p.getByLabel(/必需的独立 CI 检查/).fill("CI / tests");
      await p.getByLabel("风险分级与低风险合并").check();
      await p.getByLabel("为该仓库设置路径风险和目标分支").check();
      const target=p.getByLabel("目标分支",{exact:true});
      await target.fill("main");
      await p.getByRole("button",{name:"添加路径"}).click();
      await p.getByLabel("路径 2",{exact:true}).fill("docs/private/");
      await p.getByLabel("风险等级 2").selectOption("high");
      const sample=p.getByLabel("试算文件路径");
      await sample.fill("docs/guide.md");
      await p.locator("span[data-level]").filter({hasText:"低风险"}).first().waitFor();
      await sample.fill("docs/private/notes.md");
      await p.locator("span[data-level]").filter({hasText:"高风险"}).first().waitFor();
      await p.getByLabel("低风险自动合并",{exact:true}).check();
      const promote=p.getByLabel(/允许平台创建的 Draft/);
      assert.equal(await promote.isChecked(),false);
      await promote.check();
      for(const width of [1440,390]) {
        await p.setViewportSize({width,height:1050});
        assert.equal(await p.evaluate(()=> document.documentElement.scrollWidth-innerWidth),0);
        if(process.env.ORCA_SHOTS)await target.locator("xpath=ancestor::fieldset[1]").screenshot({path:process.env.ORCA_SHOTS+"/merge-"+width+".png"});
      }
      p.once("dialog",dialog=>dialog.accept());
      const put=p.waitForResponse(r=>r.request().method()==="PUT" && r.url().endsWith("/agent-task-policies"));
      await p.getByRole("button",{name:"保存仓库策略"}).click();
      const response=await put;
      assert.equal(response.ok(),true,await response.text());
      const saved=(await response.json()).workflow.merge_rules;
      assert.equal(saved.target_branch,"main");
      assert.equal(saved.automatic && saved.promote_drafts,true);
      assert.equal(saved.paths[1].level,"high");
      await policyPage();
      await promote.waitFor();
      assert.equal(await promote.isChecked(),true);
      assert.equal(await p.getByLabel("风险等级 2").inputValue(),"high");
      console.log("Risk preview, independent confirmations and policy persistence passed");
    }
    console.log(
      "Browser -> Next -> Go -> PostgreSQL, desktop and mobile passed",
    );
    }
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
