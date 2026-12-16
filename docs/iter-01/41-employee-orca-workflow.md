# 41 — 员工如何从 Orca 桌面接手 AI 工程任务

本页面向要落地首批试用的研发、平台和运维团队。第一站是 GitHub 私有仓。GitLab 使用同一 Work Plan 和本实例的原生用户 ID，保留独立的实网验收。下文保留首轮桌面试点的现场记录。发单后分流、候选自动交回和按风险合并的现行操作见[从需求拆解到按风险合并](42-risk-routed-delivery.md)。

## 个人终端与桌面入口

[个人终端接管手册](../runbooks/orca-personal.md)列出配置、接管时序、分支绑定、回执及异常处理。个人终端可独立执行 `openreview-orca personal list`。仓库中「我的任务」0.3.0 新增「同步平台待办」，与下文早期试点安装记录分开。实际启用版本由个人 Orca 环境决定。

## 去哪里看和操作

| 入口 | 现在能做什么 |
| --- | --- |
| Open Review 工作空间侧栏 **计划与看板**（`/{org}/work-plans`） | 打开时选中最近的计划。切换计划，按待处理、受阻、执行中、待验收和已验收查看各仓任务。卡片显示计划负责人、当前状态和下一步，可进入原生 Issue、已发布的 Draft 或 Agent 任务。只有当前验收凭据通过才进入已验收。 |
| **Agent 任务**（`/{org}/agent-work?task={id}`） | 从卡片进入该项，核对来源、方案、审批、执行尝试、Draft 与验收证据。实际可操作项随角色与任务状态变化。 |
| Orca 桌面 **我的任务** | 选择本人被指派的开放 Issue、执行环境和对应的 worktree；在原生 Orca 中查看会话、Diff 或接手处理。插件安装及配对方式见下文。 |
| Pen 管理页面设计 | 文件含交付看板、员工工作台、任务详情与验收、员工与执行环境四个画面，并附本机试点控制台的桌面及手机预览。设计中的示例用于演示不同状态，员工目录、配额和 Web 个人工作台属于后续开发范围。[可编辑 Pen 稿](assets/employee-orca-operations.pen) · [四页 PDF](assets/employee-orca-operations.pdf) |

12 月 1 日的试点在本机启动了可浏览的控制台。首次访问时点击 **Open local development preview**，进入后可在顶部语言选择器切换中文。试点身份为隔离工作空间的 Owner。这个回环地址依赖该机上的试点服务，团队部署使用自己的控制台域名与登录。[本机试点看板](http://127.0.0.1:64742/dec01-employee-github/work-plans)

看板常显任务阶段、数量、负责人和下一步。用鼠标移入卡片或用 Tab 聚焦即可显示可用的 Draft 与 Agent 操作；手机直接显示带文字的操作。点击标题会展开对应任务，核对完整仓库、范围与验收标准。主题和退出登录收在页面右上角的账户菜单里。[看板设计预览（示例数据）](assets/employee-orca-board-preview.png)

## 从一次需求看各系统的分工

```mermaid
flowchart TD
  I["员工在 GitHub / GitLab 提 Issue"] --> H["签名或密钥验证、匹配安装和仓库"]
  H --> T["留存 Issue 并排队分析"]
  T -->|单仓，启用准入策略| C["候选 Agent Task"]
  T -->|聚合仓父单带规划标签| P["可信 intake 在原生 Run 启动 Planner，读取项目 Skill"]
  P --> W["Open Review 保存 Work Plan 草稿"]
  W -->|Owner / Admin 批准版本与摘要| O["Outbox → Issue Publisher"]
  O --> N["各交付仓的原生子 Issue"]
  N --> S{处理决定}
  S -->|机器人 · 受控准入、依赖就绪| C
  S -->|员工| D["Orca 桌面 · 我的任务"]
  S -->|退回| B["记录原因，在原 Issue 澄清"]
  B --> S
  C --> A["捕获来源和基线，批准该项代码方案"]
  A --> R["Runner / Adapter 签发受约束的尝试"]
  R -->|Orca 试点票据| F["可信 follow → Orca Task / Worker / worktree"]
  D -.按 Issue 引用定位.-> F
  F -->|交回候选| V["Adapter 在独立检出上验证并发布 Draft"]
  V --> Q["当前 Draft 提交的独立 Review、Provider CI 和逐项验收"]
  Q -->|上游仍是同一 SHA| C
  Q --> M["低风险按仓库策略合并，需人审时由维护者处理"]
```

| 系统 | 持有的事实 | 对员工的作用 |
| --- | --- | --- |
| GitHub / GitLab | 原生 Issue、实际 assignees、PR/MR、提交、平台 CI、合并记录 | 接单、改派、查看交付；平台账号的权限决定能访问哪些仓 |
| Open Review 控制面与 PostgreSQL | 租户成员及角色、仓库授权、保留的 Issue、计划版本与摘要、依赖、审批、尝试与回执 | 解释谁批准了什么、为什么被阻塞、哪份成果能放行；Outbox 和 RabbitMQ 向可信服务投递工作 |
| 官方 Orca | 执行端上的项目、Run、Task、Dispatch、工作区、Agent 会话和提问 | 桌面可连接本机或已配对的 Linux Server，在同一个会话内看进度、Diff 并回复 |
| 可信桥接与 Adapter | 由批准尝试签发的票据、Orca 回执、候选摘要、独立验证结果和发布凭据 | 桌面和 Worker 都无需持有平台签名密钥；Draft 由既有发布器写入对应仓库 |

单仓已有 Issue 可直接走候选流程。跨仓总单由常驻 `openreview-orca intake` 回读聚合仓中的规划标签和已保存的正文，启动原生 Planner。协调人也可发起一次限定范围的规划。批准草稿后发布各仓子单，再按项决定交给员工、机器人或退回。通用外部业务 Webhook 创建父 Issue 仍需定义来件身份、路由与幂等键。[现有准入](26-agentic-issue-to-pr-governance.md) · [聚合 Issue 消费服务](../../internal/orcaplanner/README.md)

每项有一个可写交付仓和一个 Draft。修改 Proto 时为它建独立上游项；只读取外部 Proto 时把已批准的提交快照挂到 `../proto`，供编码和验证共用。父单用于协调，最终合并与发布由各仓决定。[固定同级依赖](40-sibling-workspace-dependencies.md)

## 员工如何使用

1. **计划负责人**在草稿的对应 item 填 `"assignee_id": "18674348"` 这样的数字字符串。值来自目标 GitHub 或 GitLab 实例的用户记录，例中的 ID 属于试验账号。可在 GitHub 用 `gh api users/LOGIN --jq '.id'` 查询。两个实例上的同名账号须分别核对。可留空以供团队稍后指派。
2. **审批人**在工作计划中核对每项仓库、负责人、范围、验收标准、依赖和 Orca Run。更换计划内负责人会改变摘要。发单时 GitHub 先按冻结的用户 ID 解析当前 login，GitLab 直接传数字 ID。发布器核对开放 Issue 的真实 assignees。若平台创建了 Issue 却未落实指派，控制台保存原链接并显示阻塞。修正原单的开放状态或指派后重试，发布器只读已记录的 Issue。已准入后的日常改派随平台反映到个人收件箱，正在进行的尝试沿用既有授权。
3. **员工**在个人电脑登录 `gh` 或 `glab`，在 Orca 客户端加载「我的任务」。插件打开和可见时定期读取个人指派，按实际登录的账号 ID 复核。选择 Issue 时核对其完整 URL 关联的本机或已配对环境中的工作区。选中正确的工作区再接手。一个 Issue 可能同时关联协调和编码工作区。未创建工作区时，从 Open Review 的计划项或 Agent Work 查看审批、依赖与失败原因。
4. **远程执行**时由运维先在 Linux 上启动 Orca、以执行账号登录模型 CLI、登记仓库并通过沙箱预检。在员工桌面的 **Remote Orca Servers** 添加该员工获授权的私有配对，再在插件选择相应环境。工作区和模型运行都留在服务器，员工重开桌面可重新连接。每位互不信任的员工在试点使用独立运行时、卷、凭据和配对；已获某一 Orca 环境访问权的人可查看该环境内其他工作区。公司身份和访问范围仍由企业端维护。[桌面插件安装和 Docker 配对步骤](38-orca-linux-pilot.md) · [Orca Remote Servers](https://orca.dev/docs/remote-servers)
5. **协调人**按 Work Plan 使用 `openreview-orca follow` 接收活跃票据，员工可以通过原生 Orca 查看提问、回复和 Diff。执行节点配置受信任的 `candidate_root` 后，编码成功会自动交回候选，Adapter 独立验证并发布。常规 Review 按 Draft 当前 head 触发，同 Run 的附加复审可由协调人启动。CI、逐条标准的证据和最终验收可从 Agent Work 核对。[桥接参数与候选回收](39-orca-governed-work-plans.md) · [Orca Orchestration](https://orca.dev/docs/cli/orchestration)

## AI 自动化到什么程度

| 转换 | 当前触发与完成条件 |
| --- | --- |
| Issue → 候选 | 仓库显式开启自动准入并命中配置标签。GitHub 支持在符合条件的 Issue 打开、编辑、重新打开时处理，也支持事后给已开放的真人 Issue 添加配置的准入标签。只加标签会保留原有正文分析。同一投递 ID 重放时复用回执；不同投递 ID 命中同一版本时分别记账，共用一项候选和一次回复。进入候选后仍需代码方案审批。 |
| 父需求 → 拆解 → 各仓 Issue | 已保存的聚合 Issue 有规划标签时，可信 intake 可自动启动原生 Planner，一次需求版本生成一份草稿。Owner/Admin 批准计划后异步发单，保留父子链接，再按项分流。 |
| 代码方案 → 执行 | 上游当前提交已验收、并发有余量、代码方案已批准，Runner 才能产生尝试。Orca 路径还需允许该仓、有效票据、已运行的 `follow` 和执行端账号。当前源码明确把 Orca Adapter 交接限定在开发试点。 |
| Worktree → Draft | AI 可在独立 worktree 完成修改，按批准范围只读外部依赖。执行节点本机的可信路由可按原 Dispatch 自动收集候选，Adapter 独立验证并发布。远程桌面配对仍通过原生环境定位工作树。 |
| Draft → 复审 → 验收 | 平台按 PR/MR 当前提交自动执行仓库 Review 和 CI 复核，也可在原生 Orca 单独派复审 Worker。阻断发现进入返工。已启用的低风险仓库按送审 SHA 合并，要求人审的仓库等待原生批准。 |

## 按可验收的工程任务继续开发

分工单位是一个交付仓或一个服务边界。下面的次序可直接用于细化 Issue；这些行本身没有向生产仓库发单。

| 顺序 | 开发范围与入口 | 放行标准 |
| --- | --- | --- |
| 1 · GitHub 真实入口 | 为两个试验仓安装试点 GitHub App，订阅 Issues，使用只转发 `/v1/webhooks/github` 的 HTTPS 入口；运行 Control API、数据库、Outbox Relay、相关队列消费者和来源读取服务。 | 在 GitHub 新建或按支持事件触发一个已标记的真人 Issue，记录 GitHub delivery ID、保留事件和唯一候选 ID。重投同一事件，原候选和回执保持唯一。批准之前编码尝试数为零。 |
| 2 · 员工身份与执行资源 | 扩展现有 `memberships` 和 `provider_actor_mappings`，把企业 subject 与经验证的 `(tenant, provider, api_base_url, provider_user_id)` 绑定，分配该员工可用的运行时、仓库和额度。在 Work Plan 提供成员选择，在控制面提供基于当前登录人的待审批、执行中、等我回复、待验收视图。 | Alice/Bob 同时上线，只看到各自获授权的任务和环境；同名异人及不同 GitLab 实例同号互不串单。改派改变待办归属，停用成员时撤销新派发及环境访问，已运行尝试有明确接管记录。 |
| 3 · 自动拆解与派发 | 试点已具备按父 Issue 版本启动 Planner 和保存草稿的入口。线上需按执行账号托管 `intake` 和各计划的 `follow`，并保留状态卷。 | 同一需求版本只生成一份候审批草稿。重启复用原 Run/Dispatch。批准后的发单、编码和下游等待均可追踪。 |
| 4 · AI 完成到可评审的 Draft | 从可信执行端收集完成候选，绑定 attempt、原 Dispatch、基线和 patch digest；使用已有 Adapter 验证与发布，按 Draft 身份和当前 head 幂等创建独立 Orca Review。将等待人工、取消、超时、重启恢复投影到已有页面。 | 关闭员工桌面后，获批任务能从云端推进到 Draft 和复审；丢回执时能定位原尝试；旧 SHA、重复成功通知、过期租约均不能重复发布。AI 需要业务决定时通知对应员工并可在原会话恢复。 |
| 5 · 生产与第二平台 | 把试点交接升级为经过鉴权的生产通道，完成私有配对管理、执行端凭据轮换、隔离和审计。GitHub 首验通过后用独立 GitLab 试点项目跑同样的闭环。 | 两平台各保留原生 Issue、分仓 Draft、独立 CI/Review、人工决定与审计证据。用一次撤权、一次节点中断、一次上游换 SHA 验证恢复和隔离。 |

员工负责人、计划作者、执行服务账号、复审者及审批人分别记账。指派 Issue 只决定谁收到工作，执行权仍来自平台的计划、仓库策略和尝试租约。当前命令交互用的 `provider_actor_mappings` 主键含租户、Provider、账号 ID；支持同一租户多家企业实例时，需要在绑定和查询中同时引入实例。运行时配对凭据由部署方保管，个人 Provider 登录留在员工客户端。[现有身份映射](../../migrations/000003_comment_interactions.sql) · [发单和审批实现](../../internal/store/work_plans.go)

Orca 使用官方发行版、CLI 和桌面插件。企业目录、策略授权和交付账本继续放在 Open Review 中。项目约束与验收入口跟随仓库版本，由 Planner、编码和复审 Skill 读取。可以吸收 pstack 的检索、反思和规则归档方式，团队审阅后再将可执行约束纳入仓库；当前实现无需 Fork Orca 或部署 pstack。[仓库 Planner Skill](../../.agents/skills/openreview-work-planner/SKILL.md) · [pstack 上游](https://github.com/backnotprop/pstack)

## 验收记录

- 11 月 29 日的双仓实验使用真实 GitHub 子 Issue、独立 Orca 编码与复审、两张 Draft 和对应 SHA 的 GitHub Actions。新实验前复查两张 PR 仍开放且为 Draft，两次 CI 成功。该轮由操作者发单与协调。[Contracts Draft](https://github.com/RainLib/openreview-orca-pilot-20261128-202836-contracts/pull/3) · [API Draft](https://github.com/RainLib/openreview-orca-pilot-20261128-202836-api/pull/2)
- 12 月 1 日的员工发单实验在隔离 PostgreSQL 内用真实 Work Plan 和 Issue Publisher，通过本机已登录的 GitHub CLI 将请求只发到私有 API 试验仓。草稿和批准使用试验成员，安装记录为本地夹具。连续处理两次只发送一次创建请求。GitHub 回读显示开放 Issue 指派给 `RainLib`，ID 为 `18674348`；原生个人列表查到它，平台候选处于 `received`。这个实验覆盖员工发单，真实 App 签名投递、云端模型执行和 GitLab 实网是后续验收项。[员工接手试验 Issue](https://github.com/RainLib/openreview-orca-pilot-20261128-202836-api/issues/3)
- 同一张 #3 通过 Orca 个人面板的正式读取与选择逻辑，分别定位到 macOS 的 `employee-pickup-dec01` 与配对 Docker Linux 中的 `employee-cloud-pickup`。在 Linux 环境显式选择后，原生工作区激活返回 `accepted`。macOS 客户端版本 1.4.284，Linux Server 版本 1.4.278。Linux 重启后仍能查到该关联；Codex 沙箱可用，模型账号预检为 `needs-sign-in`，派发仍在等待。该回执证明运行时接到了激活请求；桌面前台切换和真实模型编码须分别验证。
- 首次试点安装 `local.openreview-task-inbox` 0.1.0，当时升级到 0.2.0，可以在所选工作树查看需要员工输入的 Agent。桌面打开 `Open Review · 我的任务` 成功，插件状态为 `running`，安装类型为固定版本。Pen MCP 已在 Codex 启用，四个管理画面经 MCP 保存和导出。
- GitHub 事后打标以签名请求经过实际 HTTP 入口，在独立 PostgreSQL 中验证了去重、一次候选回复与零编码尝试。试点看板在桌面和手机浏览器均从控制 API 显示 #3，并可从卡片进入同一候选。[GitHub 入口回归测试](../../internal/api/github_issue_label_integration_test.go) · [试点 Agent 任务](http://127.0.0.1:64742/dec01-employee-github/agent-work?task=07715d12-edcc-4bae-ac54-997eec648809)
