# 39 — 用同一个 Orca Run 拆解与执行 Work Plan

拆解 Agent、编码 Worker 和独立复审 Worker 都可以在同一个原生 Orca Run 内工作。Open Review 持有获批的计划、原生子 Issue 回执、依赖验收及发布授权。桥接 CLI 只转发 Adapter 通过签名执行门禁后写出的活跃票据，不另存任务图，也不接管 Orca 消息。

```text
Orca 协调 Agent + Planner Skill → 带 orca_run_id 的 Work Plan 草稿
  → Work Plan 发单审批 → GitHub / GitLab 各仓原生 Issue
  → 已发布 Issue 选择员工、机器人或退回
  → 机器人经代码方案审批、上游精确 SHA 验收和并发门禁
  → 活跃票据 → openreview-orca follow → 同 Run 的各仓 worktree
  → 候选补丁交回原 Adapter → 固定验证器 → 分仓 Draft PR/MR
  → 同 Run 中另起复审 Worker，按 Draft 的当前 head SHA 检查
```

## 1. 在 Orca 拆解

在一个已登记的项目上下文中用 Orca 原生 `orchestration run-create` 建 Run。让这个协调会话先执行 `openreview-work-planner` 的 **Orca-governed Work Plan** 模式，传入总 Issue 或需求、授权仓库清单和该 Run 的 ID。Agent 读取各仓的 `AGENTS.md`、Skills 和验收入口，只返回草稿。已知总 Issue 时，可用 `orca reference add` 挂到协调 worktree，草稿也记录来源链接。

草稿与[普通 Work Plan](36-work-plans.md)同格式，顶层增加 `"orca_run_id": "run_…"`。除了控制台导入，还可以用可信的 `openreview-orca plan` 启动原生 Planner 并将草稿交给现有 API。[Planner 入口](../../internal/orcaplanner/README.md)保存草稿不会发单或启动 Worker。计划的 `revision` 和 `plan_sha256` 同时冻结拆解内容和 Run。每项只有一个可写交付仓库。`parent_issue` 可用于[关联总单](37-aggregate-work-plans.md)，不改变分仓执行。编译时需要 `../proto` 等外部仓库，使用[固定提交的只读同级依赖](40-sibling-workspace-dependencies.md)。

## 2. 配置可信桥接并批准

先完成 [Linux Orca 试点](38-orca-linux-pilot.md)的账号、项目登记和预检。控制面、Runner 和 Adapter 应升级到同一版本后再批准绑定 Orca 的计划。在已有的开发试点 Adapter 配置上启用固定 Docker 验证器，再叠加 `docker-compose.agent-orca-pilot.yml`。宿主提供私有的 `AGENT_ADAPTER_ORCA_HANDOFF_HOST_PATH` 目录（0700），以及 `AGENT_ADAPTER_ORCA_REPOSITORIES_HOST_PATH` 指定的只读 JSON。后者是 `[ {"provider":"github","api_base_url":"https://api.github.com","repository":"team/api"} ]` 形状的精确仓库清单，也可加入 GitLab 实例及项目。执行原始任务的 Agent CLI 模型凭据配置在 Orca 上，Orca 模式不会调用 Adapter 的编码模型或自动降级到它的编码 CLI，验证失败时也不会用该 CLI 修补。

在受信任的客户端身份下构建和运行桥接 CLI。Adapter 和桥接客户端均需能读取双方创建的私有目录与文件，Linux 上按实际 UID 或部署的 UID 映射配好。**不要把该目录、路由文件、Adapter 凭据或 Docker socket 挂载给 Orca Agent。** 客户端可使用已保存的配对环境发往 Linux 节点。自动桥接只在所选 Run 所在 Orca Server 执行，避免把同一个计划悄悄发往其他服务器。

路由文件沿用 [Orca 手动交接格式](35-orca-execution-and-context.md)，每条路由精确声明 `provider`、`api_base_url`、`repository`、同一个 `run_id` 和目标 `orca_repository_id`。自动模式的路由不带 `on`。计划编辑者不能在草稿中设置服务器、路径、CLI 参数或凭据。

```sh
go build -o /tmp/openreview-orca ./cmd/openreview-orca
/tmp/openreview-orca follow --handoff-root "$EXCHANGE" --routes "$ROUTES" \
  --plan "$WORK_PLAN_ID" --run "$ORCA_RUN_ID" --from "$ORCA_COORDINATOR" \
  --environment "$ORCA_ENVIRONMENT_NAME"
```

`WORK_PLAN_ID` 为 Work Plan API 返回的 UUID。`ORCA_COORDINATOR` 是该 Run 的本机或远程原生协调器 handle，`ORCA_ENVIRONMENT_NAME` 是已在可信客户端保存的配对名称，直接在可信本机运行时填 `local`。每份计划只需启动一次 `follow`。它会处理属于该计划和 Run 的活跃票据，按票据创建原生 Task、启动 Worker、挂上已确认的子 Issue。可加 `--once` 只处理当前已可派发的票据。未到审批或依赖门槛时不会有票据。

桥接器不接收 Agent 自行生成的票据。Adapter 停止等待或取消时撤销活跃标记，意外退出时标记最多 8 秒失效。没有活跃标记就不会派发。配置了同级依赖时，先在原生工作树验证只读挂载和提交，再启动 Worker。`dependency_preflight_failed` 代表预检失败，没有启动 Agent。已发出的 Worker 是否退出仍以 Orca 为准。重放不会重复启动。看到 `recovery_required` 时按原 Run 核对并执行 `recover`，不要新开一份任务。`reference_pending` 代表 Worker 已启动但链接未确认，可用原回执重放或在原 worktree 补挂链接。

## 3. 交回候选和复审

要自动交回候选，在执行节点本机以 `--environment local` 运行 `follow`，在每条可信路由设置 `candidate_root`，例如 `/home/orca/orca/workspaces/api`。各项目分别映射自己的根目录。编码 Worker 产出 `.openreview-candidate.patch`，桥接器等待原 Dispatch 成功，确认工作树和活跃票据后导入。Adapter 在固定基线上独立验证并发布 Draft。没有本机路径映射时，操作者可以使用显式导入。[手动交接命令](35-orca-execution-and-context.md)

拿到实际 Draft URL 后，协调 Agent 在原 Run 以 `orchestration worker-start` 启动独立复审，使用实际 PR/MR 当前的 head SHA 和单独 worktree，复用项目评审 Skill。若 repo 尚未获得该对象，先在正确执行端同步该 Draft，再检查 SHA。同 Run 的 Orca 复审由协调 Agent 发起。控制面的常规 PR Review 由 webhook 或交付监控触发。独立 CI、逐项验收、受保护分支上的合并回执均绑定本次提交。[完整决策与员工接入流程](42-risk-routed-delivery.md)

## 验证

`deploy/orca/smoke.sh` 通过真实 Linux Orca 验证同一 Run 内的 Planner 草稿、两平台票据派发、原生 Issue 引用、重放不重复、候选返回和独立精确 SHA 复审。这一步使用模拟 Agent、仓库和 Provider，无真实发布。隔离 PostgreSQL 的 `TestWorkPlanCoordinatesNativeIssuesAndExactHeadAcceptance` 另外验证批准前不发单、两平台路由、默认和 Orca 两条分支、以及上游当前版本失效时不得派发下游。真实 Codex 沙箱另用[隔离 Linux 执行端和预检](38-orca-linux-pilot.md#在隔离-docker-试点中启用-codex-沙箱)验证，不把夹具 Worker 当成真实模型运行。
