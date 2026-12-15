# 42 — 从需求拆解到按风险合并

员工在 Open Review 的「计划与看板」决定一张已发布的 Issue 由谁处理，在「Agent 任务」查看代码方案、验证证据和合并回执。桌面 Orca 的「我的任务」负责从个人 Issue 找到对应的本地或云端会话。Orca Server 持有 Run、CLI 会话和工作树，Open Review 持有权限、审批版本及交付回执。[员工操作入口](41-employee-orca-workflow.md)

```mermaid
flowchart TD
  R[员工在聚合仓提交父 Issue] --> S[验证 webhook 并保存需求版本]
  S -->|当前有规划标签| J[常驻 intake 回读原单与仓库目录]
  J --> P[Orca Planner 读取仓库约束并拆单]
  U[协调人提交规划请求] --> P
  P --> W[审阅范围、上下游和验收标准]
  W -->|批准计划版本| I[Publisher 创建各仓原生 Issue]
  I --> T{发单后分流}
  T -->|交给员工| E[确认平台指派 · 我的任务]
  T -->|退回| B[原 Issue 保留原因 · 等待澄清]
  B --> T
  T -->|交给机器人| A[批准代码方案 · 核对上游提交]
  A --> C[云端 Orca Worker 在本仓 worktree 编码]
  C -->|询问业务决定| H[员工在原会话回答]
  H --> C
  C --> V[可信执行端回收候选并独立验证]
  V --> D[自动发布 Draft PR 或 MR]
  E -->|员工提交更改| D2[原生 PR 或 MR]
  D2 --> Q[按当前提交执行仓库 Review 规则和 CI]
  D --> Q
  Q -->|阻断发现或打回| F[记录原因与证据 · 准备返工]
  F --> A
  Q -->|受管低风险交付| M[核对分支保护 · 按已审 SHA 合并]
  Q -->|高风险、证据不足或仓库要求人审| O[负责人在原生 PR 或 MR 处理]
```

## 谁在什么时候决定

| 阶段 | 决策与可核对的结果 |
| --- | --- |
| 需求拆解 | 聚合仓先启用 Issue triage、配置分析模型、登记子仓目录。可信 Linux 节点常驻 `openreview-orca intake`。它处理已通过 webhook 验证的父需求，从代码平台回读当前规划标签、开放状态和正文。建单后再打标也可触发。每个父需求版本绑定一次原生 Orca 规划请求，重复投递复用草稿。协调人也可用 `openreview-orca plan --follow` 直接提交已限定范围的需求。Planner 使用项目 Skill 拆出每仓的范围、验收标准和依赖，由 Owner/Admin 批准草稿后发单。[规划服务配置与启动](../../internal/orcaplanner/README.md) |
| Issue 分流 | 新看板和规划 Skill 默认使用 `handling=triage`。原生 Issue 发布后可选员工、机器人或退回。每次决定记录原计划摘要、决策版本、操作者和原因。退回的 Issue 保留原编号，可以再次分流。更改已批准的交付范围须重新审阅计划。已有计划按原来批准的处理方式运行。[发单与决策](../../internal/store/work_plans.go) |
| 人工交付 | 管理员可在发单后指定员工的平台数字账号 ID。Publisher 给原 Issue 增加该员工并回读账号 ID，保留协作者。员工打开「我的任务」，选择该 Issue，再选已配对执行环境。由员工提交的 PR/MR 走仓库的常规复审。自动合并账本只接受能关联到获批 Agent 尝试的交付。[桌面面板](../../deploy/orca/task-inbox) |
| 机器人交付 | 仓库执行策略、该项代码方案、当前上游验收和并发门槛全部通过后，才签发 Lease。可信 `openreview-orca follow` 在原 Run 启动独立 Worker。Worker 成功后收集器校验 Task、Dispatch、工作树和活跃租约。Adapter 将候选重新应用到批准基线，运行固定验证器，再发布 Draft。[候选交回](39-orca-governed-work-plans.md) |
| PR 复审与返工 | PR/MR webhook 触发现有 Review，交付监控也会为当前 head 请求复审。阻断发现、人工打回、独立 CI 失败分别留痕。允许返工时用原 Issue、最新提交、退回原因和未通过标准准备修复方案，遵守次数和审批策略。新的提交必须重新取得该 SHA 的证据。[交付监控](../../internal/agentworkflow/processor.go) |
| 合并 | 每个仓库单独启用低风险合并评估。独立合并 Worker 默认只读，实际操作还需要平台写开关与逐次授权。它核对冻结策略与当前策略、当前 Review、逐项独立证据、CI、PR/MR 身份与目标分支，并遵守代码平台审批。每次写入前再校验租约。看板分开显示送审 SHA 与平台回读的合并提交。待核对或过期的证据走人工处理。[资格与账本](../../internal/store/agent_merge.go) · [Provider 执行器](../../internal/agentmerge) |

GitHub 首批合并支持能核实权限的受保护目标分支、严格的必需 CI 及可检查的原生审批规则。明确配置零人工审批的试点仓可走机器人放行；仓库要求人审时等待原生批准。当前遇到无法核实的规则集或绕过权限会转人工。GitHub 的 merge 接口接受预期 head SHA，目标分支变化还依靠服务器的严格分支保护拒绝落后的变更。[GitHub 合并接口](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request)

GitLab 使用单独启用的合并 Worker 配置，固定 TLS 实例、项目路径、项目数字 ID 和项目绑定的 OAuth 连接。它核对快进合并设置、保护分支、当前 CI、原生审批及未解决的修改请求。执行身份、成员角色或实例返回的门禁不足以核实时，MR 保留给人工处理。普通实例可能不向当前身份返回管理员身份或自定义成员角色字段。两平台可单独部署合并 Worker，各自只领取已配置实例和项目的任务。[GitLab 合并接口](https://docs.gitlab.com/api/merge_requests/#merge-a-merge-request) · [合并服务配置](../../docker-compose.agent-merge.yml) · [GitHub App 配置](../../docker-compose.agent-merge-github.yml)

聚合仓的规划入口由运维指定一个可信账号、固定 Run、专用工作树，以及只读的代码平台凭据。凭据保留在执行端。消费进度按页持久化，服务重启继续读取，旧 Issue 也能被发现。父单在规划中更新时，执行端先确认原 Worker 已结束，再为新版本拆单。如果 Planner 等待回答或启动回执丢失，在原 Run 查看并处理。这个入口接收代码平台的 Issue 事件。外部业务系统通过任意 webhook 创建首张父 Issue 仍需该系统的接入适配。

在已配置 GitHub App 的试验部署中，运维设置 `GITHUB_APP_ID`、只读 PEM 路径 `GITHUB_APP_PRIVATE_KEY_HOST_PATH`，并将 `OPEN_REVIEW_COMPOSE_PROJECT` 设为现有控制面的 Compose 项目名。Owner/Admin 在「Agent 任务 → 仓库策略」启用「评估低风险合并资格，写入需逐次批准」，并指定必须通过的独立 CI。以下命令默认只启动评估，审批、独立写开关和 GitLab 版本配置见 [P5 运维手册](../runbooks/orca-automation.md)。迁移由 Compose 中的 `migrate` 服务执行。

```sh
docker compose -p "$OPEN_REVIEW_COMPOSE_PROJECT" -f docker-compose.yml -f docker-compose.agent-merge.yml \
  -f docker-compose.agent-merge-github.yml --profile agent-merge up -d agent-merge-worker
```

## 怎样传上下文

- **计划 → Issue → Worker**。共享父需求链接、Item ID、交付范围、逐项验收标准和批准的 `context_paths`。例如指定 `AGENTS.md`、项目 Skill 或契约文档。Worker 从该仓冻结的提交读取这些文件。
- **上游 → 下游**。交付项带上游 PR/MR 和验收 SHA。一个 Worker 只写自己的交付仓库。如果构建依赖外部 `../proto`，在运行节点以配置中指定的提交只读挂载并预检。[同级依赖](40-sibling-workspace-dependencies.md)
- **执行 → 复审 → 返工**。传原 Issue、发布回执、当前 head、失败标准和复审意见。下一次尝试核对原始范围和新的基线。运行节点保管模型登录、Provider 凭据和配对材料。

## 云端需要员工介入时

1. 员工在 Orca 桌面配对自己的 Linux Orca Server。在「我的任务」选择原生 Issue、匹配的环境和工作树。面板会从这个环境读取该工作树的 Agent 状态，列出需要输入或受阻的会话。远端只返回激活请求已接收时，通过 Remote Orca Servers 打开对应工作树。[远端配对](https://orca.dev/docs/remote-servers)
2. 编码中遇到业务选择，Worker 用原生 `orchestration ask` 暂停。员工在原协调会话查看问题和 Diff，按原问题 ID 回复。回答会送回原 Dispatch，Worker 在同一工作树继续。CLI 弹出的登录或权限确认由获授权人员在对应原生会话处理。[Orca 消息与问答](https://orca.dev/docs/cli/orchestration)
3. 需要完全转人工时，先停止原 Worker 并确认尝试已取消或租约失效，再让员工在同一版本接管，避免两方同时写入。当前试点依靠 Orca 原生操作和执行租约。面向企业的通知路由、统一身份与一键交接仍需单独落地。

运行节点通过私网或 VPN 与桌面配对，保留 Orca 状态卷。配对能访问该运行环境中的工作区，按员工或相同访问权限的团队隔离节点。员工关闭桌面后，服务侧仍需保持 Orca Server、桥接、Runner、Adapter 及发布和复审 Worker 正常运行。

## 已验收的边界

| 环境 | 实际观察 |
| --- | --- |
| 私有 GitHub 试验仓 | 员工 Issue #3 仍开放并指派给 RainLib。此前的独立 API Draft #2 可从 GitHub 回读，状态为开放 Draft。试验仓的 `main` 当前未启用分支保护。[Issue #3](https://github.com/RainLib/openreview-orca-pilot-20261128-202836-api/issues/3) · [PR #2](https://github.com/RainLib/openreview-orca-pilot-20261128-202836-api/pull/2) |
| Docker Linux | 真实 Orca Server 和 Git，模型 CLI、聚合 Issue 读取与代码平台使用夹具。消费服务发现事后加规划标签的父单，原生 Planner 生成绑定该版本的草稿。重复扫描及重放复用同一回执。编码 Worker 提问、收到回复并继续。同一 Run 的两个项目分别交回候选、复审固定 SHA。两个模拟员工身份隔离，重启后 Run 及工作树关联可恢复。[验收脚本](../../deploy/orca/smoke.sh) |
| 隔离 PostgreSQL 和 HTTP | 同一个签名父单 webhook 投递两次，经过真实控制面只保存一个需求版本。消费服务回读事后添加的标签，产生一份两仓草稿。批准前子单发布队列为零，批准后为两项。还验收了发单后退回、重新分流、精确 SHA、独立 CI 和租约失效。合并执行器从真实队列取得资格，回读模拟 GitHub 返回的合并 SHA，更新验收并拒绝重复执行。[签名父单到审批发单](../../internal/orcaplanner/webhook_integration_test.go) · [分流测试](../../internal/store/work_plan_triage_integration_test.go) · [队列到合并回执](../../internal/store/agent_merge_writer_integration_test.go) |
| 浏览器与桌面 | 隔离 Chrome 中先退回一张已发布的 Issue，再选择一名员工。控制面记录了同一 Issue 的两次决定，编码尝试为零。桌面 Orca「我的任务」0.2.0 已安装并运行。[中文看板分流实测截图](assets/work-plan-issue-triage-qa.png) |
| 团队线上 | 12 月 1 日复查公网健康入口返回 HTTP 530、Cloudflare 错误 1033。Orca Adapter 当前限制在开发试点。真实 GitHub App 签名投递、获授权的云端模型账号、执行服务常驻，以及一次受保护试验仓的自动合并回读，仍是线上验收项。GitLab 需在获授权实例另行验收。[Linux 试点与模型预检](38-orca-linux-pilot.md) |
