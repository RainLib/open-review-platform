# Orca 跨仓协作与人工交接

从 [Orca 节点池](orca-fleet.md) 升级时，先排空执行与发布，备份控制库，运行 `go run ./cmd/migrate` 至最新迁移，包含 `000138_orca_reports.sql`。一起升级控制 API、Runner、Publisher、Web、Adapter 和 `openreview-orca`。先在测试租户核对登记和路由，最后再启用业务问答。升级不会自动启动 Planner、Worker 或打开问答。

如需评估受管变更的合并资格，继续阅读 [Orca 只读预授权与低风险合并](orca-automation.md)。默认保留人工合并。

## 数据流与写入权

```mermaid
flowchart TD
  I[GitHub 或 GitLab Issue] -->|验签与去重| A[Open Review 留存来源版本]
  A -->|已登记的父仓与规划标签| P[Orca Planner 固定 Run 和工作树]
  A -->|普通编码标签| C[代码计划与独立审批]
  P -->|依赖、验收条件、仓库目录| D[Work Plan 草稿]
  D -->|负责人批准| O[Outbox 和 Publisher]
  O -->|回读真实子单| T{子单分流}
  T -->|自动| C
  T -->|人工| H[确认员工指派]
  T -->|退回| R[补充需求后重新分流]
  C -->|冻结基线和上游提交| L[Runner 与适配器取得租约]
  L --> N[节点池选择服务 Run]
  N --> W[Orca Task、Dispatch 与独立工作树]
  W <-->|原生 ask 与 reply| Q[控制面问题记录]
  Q <-->|核对操作者和有效期| B[原 Issue Bot 或 Agent Work]
  W -->|只读候选| V[独立验证和发布检查点]
  V -->|唯一发布身份| F[Draft PR 或 MR]
  F -->|当前提交的返工请求| C
  F -->|再审与验收| E[冻结的跨仓证据]
  E -->|依赖有效才允许下游运行| L
  H --> M[人工 PR 或 MR 和逐项签收]
  M --> S[父单汇总]
  E --> S
  W -->|员工申请并获批| X[撤销自动化并核对在途写入]
  X -->|管理员确认| U[员工从已核对的提交继续]
```

Open Review 保存准入、审批、依赖、租约和交付记录。Orca 管理 Planner 和编码 Worker 的工作树与会话。即使选用 Codex，写代码的入口仍是 Orca Dispatch。发布凭据留在交付端。自动化不会替员工合并或关闭父单。

## 1. 登记父仓并接收需求

1. Owner 或 Admin 在 `PUT /v1/tenants/{slug}/work-plan-repository-groups` 提交下列结构。替换三个安装 ID，成员仓须在授权目录内。可通过同一路径 GET 并传入 `installation_id` 和 `repository` 核对结果。
2. 为父仓启用 Issue 分析与模型路由。按 [Planner 配置说明](../../internal/orcaplanner/README.md) 设置专用工作树、固定 Run、协调者、允许访问的目录、只读 Provider 身份和独立的 Open Review 用户身份。`source` 中的 `planner_label` 须与仓库组逐字一致。旧组升级后默认使用 `openreview:plan`，自定义标签要在恢复接收前登记。更新组时省略此字段会保留现值。
3. 收件按租户、安装、仓库和标签分流。父单同时带编码标签时，规划优先。后加规划标签会撤回先前由自动策略创建的活跃编码任务，影子模式只记观察。已有人工任务须由负责人核对。生成的子单受 Work Plan 约束，普通标签和 `@openreview implement` 不能另起任务。

```json
{
  "parent": {"installation_id":"<parent-id>","repository":"team/roadmap"},
  "planner_label":"openreview:plan",
  "members":[
    {"installation_id":"<api-id>","repository":"team/api"},
    {"installation_id":"<web-id>","repository":"team/web"}
  ]
}
```

配置完成后，以下命令消费一页留存记录。持续消费可去掉 `--once`。一个专用账号使用一个状态目录和工作树，重启时保留原目录。

```sh
openreview-orca intake --source /private/aggregate.json --route /private/route.json \
  --state-dir /private/planner-state --orca /absolute/path/to/orca --once
```

消费器复核当前标签、开放状态、内容和成员仓，按来源版本恢复原 Dispatch 或草稿。重复投递不重复发单。控制 API 在审批前、Publisher 在每个子单发布前分别回读父单。开放状态、正文版本或规划标签不符，或只读身份不可用时，阻止继续。负责人还应核对依赖无环、每项都有验收标准、工作树和验证资源可用。批准后由 Publisher 发子单。创建响应不确定时先核对标记和真实单号，避免直接重发。

## 2. 派发子单并验证上游

- 子单选择 `triage` 可等发单成功后再分流。控制台记录操作者、分流版本和理由。退回时补充需求，人工时核对实际指派，自动时继续独立的代码计划审批。自动任务入场后不能用旧版本覆盖分流。
- 每次执行锁定上游的执行记录、head SHA 和 PR/MR 地址。调度、续租、业务答复、发布检查点及完成时检查依赖，沿全部祖先核对。上游新增返工、提交变化或 Provider 观察超过 10 分钟会阻止依赖方继续。先刷新上游并完成必要的再审和验收，旧尝试不能换用新提交。已经写出的远端分支仍须人工核对。
- 人工项有下游时另需[独立放行](orca-delivery-center.md)。实际指派已回读后，管理员在 Work Plan 的子项中核对 PR/MR 与 Issue 的对应关系，填写编号、完整 head SHA、每条验收条件的验证结果和证据位置。接口为 `POST /v1/tenants/{slug}/work-plans/{planID}/items/{itemID}/human-evidence`，传 `request_id`、`plan_sha256`、`revision`（分流版本）、`number`、`head_sha` 和按条件排序的 `evidence` 数组。
- 系统核对仓库、当前审查、通过的合并门禁和零阻断项，保存签收人及审查 ID。新审查或改派会让旧记录失效。控制台读取当前状态，父单下次汇总时展示链接、SHA 和是否需重验。签收不证明独立 CI 或实际合并，也不解锁自动下游。

## 3. 回答业务问题与停用 Bot

按节点选择是否在原 `serve` 命令后加 `-questions`，例如 `bin/openreview-orca serve -node east -mount /srv/mirrors/east -questions`。先核对安装的 Orca CLI 支持 `orchestration inbox`、`reply` 与所用 JSON 字段。仅处理原 Dispatch 发给本 Run 或协调者、正文以 `OPENREVIEW_BUSINESS: ` 开头的业务问题。每次只问一个，每次执行最多 8 个。终端登录、工具权限和范围变更仍由授权人员单独处理。

1. Owner 或 Admin 在 Agent Work 的执行页查阅问题与到期时间。原 Issue 也允许已映射的同等身份用 `@openreview answer <问题 UUID> <非敏感选择>` 答复。PR 返工问题在控制台答复。评论对仓库成员可见，避免填写敏感内容。
2. 首次有效答复进入 `answered`，签名回调确认租约后才向原问题回复。`sent` 表示已发送，`resumed` 表示已看到同一派发的后续问题或完成证据。等待不会延长执行期限。过期、改版、撤权或缺少进度证据均不能发布。回复结果不确定时核查原消息，不自动重发。
3. 在控制 API 与相关服务设置 `OPEN_REVIEW_AGENT_BOT_DISABLED=true` 并重启，可停用 Agent 评论命令及新增问答与协调通知，继续在控制台处理。此开关保留常规状态发布、审查、Issue 分析和既有 Outbox。保留 `-questions` 才能把控制台答复转给原 Worker。需完全停用问答时先排空已有问题，再移除该参数。

## 4. 返工与接管

- 在受管 Draft 使用 `@openreview revise <具体要求>` 提交反馈。新任务绑定原请求、原分支、当前提交和反馈预算。批准新计划后由 Orca 处理，发布器核对分支租约、验证结果和原 Draft，更新同一请求。提交变化或分支不符时停止并回读，禁止另开 Draft 规避冲突。
- Reviewer 在 Agent Work 的执行页申请接管。`requested` 阶段自动化仍在运行。管理员可以拒绝，或批准并撤销自动任务。进入 `reconciling` 后，分别核实原 Worker 停止、在途推送、Draft 及其 head、最后验证结果和未完成条件。在确认框记录恢复提交及检查结果。
- 系统检查任务已取消、没有运行中的尝试、申请人仍是有效成员。管理员确认后进入 `ready`。员工再从核实的提交创建个人分支。远端停机和分支核对由管理员负责，系统不会自动复制个人工作树。

## 5. 隔离回归

使用测试专用空 PostgreSQL 库，将 `CONTROL_DATABASE_URL` 和 `OPEN_REVIEW_TEST_DATABASE_URL` 指向该库。禁止使用业务库。以下测试使用本地 Git 和外部服务替身。

```sh
go run ./cmd/migrate
OPEN_REVIEW_TEST_ISOLATED_DATABASE=true go test -p 1 -race -count=1 ./internal/store ./internal/api ./internal/orcaplanner
go test -race -count=1 ./internal/orcafleet ./internal/agentadapter -run 'TestOrca|TestFleet|TestPipelineExecutePublishesGitHubDraftOnlyForCurrentIssue/orca_feedback'
```

检查测试输出中数据库用例实际运行。重点核对父单重放、双标签优先、旧分流拒绝、过期问答、接管撤权、上游漂移、人工签收失效和原 Draft 返工。上述回归不覆盖真实节点、外部账号权限、在线 CLI 消息格式或线上推送。
