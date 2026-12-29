# 从 Issue 准入到多台 Orca Server

多仓路由、控制台、节点上传、恢复和升级说明见[统一管理手册](orca-operations.md)。

本页适用范围是一个受信交付主机管理同一安装、同一仓库的多台独立 Orca 执行服务器。不同仓库、租户或发布身份各自部署。编码由 Orca 的服务协调者和原生 Worker 管理。平台掌握计划、审批、租约、独立验证和唯一发布权。员工在桌面查看自己的任务，无需为云任务保持在线。

聚合仓、跨仓依赖、问答和接管按 [Orca 跨仓协作手册](orca-collaboration.md) 配置。

```mermaid
flowchart TB
  GH[GitHub 或 GitLab Issue] -->|验签| W[Webhook]
  GH -->|只读补偿扫描| S[来源服务]
  W --> I[仓库策略 · 标签 · 来源时间 · 版本]
  S --> I
  I -->|影子或未命中| O[(观察记录)]
  I -->|选中| T[候选 · 回复原单 · 回读基线]
  I -->|改版、摘标或关闭| C[撤销旧自动任务与租约]
  T --> P[计划、验收条件与审批摘要]
  P -->|人工批准| A[Runner 与受信 Adapter]
  C --> A
  subgraph D[受信交付主机]
    A --> L[(分配记录 · 预算 · 短期票据)]
    L --> B1[桥接进程 east]
    L --> B2[桥接进程 west]
    V[干净检出 · 断网验证 · 提交检查点]
  end
  B1 -->|原生派发与撤销| R1[Orca Server east · 固定 Run]
  B2 -->|原生派发与撤销| R2[Orca Server west · 固定 Run]
  R1 --> X1[独立工作树与 Orca Worker]
  R2 --> X2[独立工作树与 Orca Worker]
  X1 -->|只读候选| B1
  X2 -->|只读候选| B2
  B1 -->|Dispatch 与补丁摘要| V
  B2 -->|Dispatch 与补丁摘要| V
  V --> U[原节点检查 · 发布租约 · 推送指定提交]
  U --> PR[唯一 Draft PR 或 MR]
  PR -->|核对远端 head 再回执| GH
  GH -->|个人指派| E[员工 Orca 我的任务]
  A -->|节点名、Run、Task、Dispatch| H[Agent Work 执行历史]
```

## P0 · 升级与分工

集成基线保留 `af6f641` 及其 48 个试点提交。旧版会话部署和规划试点都用到 119–121。先备份并排空旧 Runner，执行 `go run ./cmd/migrate`。迁移器按完整文件名识别旧会话回执，试点保留 119–125，会话和交付使用 126–128，129 增加 Issue 准入记录，130 给 Dispatch 增加可选节点名。历史记录为空，旧任务继续可读。回退保留表和回执，先停新增入口，再切旧服务。不要重写迁移历史。

|登记项|授权方与生效位置|
|---|---|
|数据域与试验用户|管理员核对 tenant、provider、API 基址、安装 UUID、仓库 scope、试点用户。每个域使用独立交换目录。|
|个人开发|员工在自己的平台账号下安装 [我的任务](../iter-01/38-orca-linux-pilot.md)。插件按授权显示 Issue 和原工作树。|
|准入与批准|仓库管理员控制自动标签与人工审批。影子记录、模型输出、Bot 评论、访问节点的权限均不能代替审批。|
|编码身份|每个节点绑定独立环境、服务协调者、Run、只读仓库和固定模型。只向对应工作树提供已批准的范围、基线、计划、验收条件、上下文路径与上游提交引用。|
|交付身份|受信适配器持有任务级凭据代理访问权与隔离验证器。Worker 不持有发布身份。人工签收、合并另行授权。|

### 可选的本机开发验证

生产部署仍要求独立的配对环境。本机验证允许同一台受信开发机上的 Orca Worker 操作本地工作树。它与交付端共享宿主机，只适合已审查的任务。桌面插件在线仅代表个人设备可用。

在适配器、桥接服务和读取同一节点池的运维进程中分别设置下列环境变量。将示例仓库替换为已授权的 GitHub 仓库全名，大小写与路由保持一致。仓库选择由部署方控制。

```sh
export ENVIRONMENT=development
export ORCA_LOCAL_VERIFICATION=true
export ORCA_LOCAL_VERIFICATION_REPOSITORY=team/project
```

使用节点池格式，设置 `mode=fixed` 和 `max_placements=1`。仅保留 `orca-local-verify` 一个节点，`capacity` 和 `account_limit` 都为 1。路由指定 `environment=local`、`provider=github` 和 `api_base_url=https://api.github.com`。仍须绑定仓库安装、Run、协调者、工作树根目录、模型和验证器，按下文登记和审批。不要为此向个人插件提供发布权限或开启跨机同步。

切换前先等待已有任务结束。撤销验证时移除本机绑定与上述验证开关，恢复独立配对节点并重新检查心跳。保留原交换目录和分发记录。

## P1 · 先观察选单

在已验证安装上配置仓库策略。使用 `manual`、专用标签及 `auto_admission_enabled`。先配置影子记录，再开启自动准入。以下 SQL 使用 psql 的绑定变量。策略 ID、安装 ID 都取自本租户。配置前检查安装已覆盖目标仓库。

```sql
INSERT INTO agent_issue_intake(policy_id,installation_id,shadow,reconcile)
SELECT p.id,x.id,true,true FROM agent_task_policies p
JOIN provider_installations x ON x.tenant_id=p.tenant_id
  AND x.provider=p.provider AND x.api_base_url=p.api_base_url
WHERE p.id=:'policy_id' AND x.id=:'installation_id'
  AND p.tenant_id=:'tenant_id' AND p.repository=:'repository'
  AND x.active AND x.verification_state='verified'
ON CONFLICT(policy_id) DO NOTHING;

SELECT issue_number,source_time,action,selected,shadow,revision
FROM agent_issue_observations
WHERE installation_id=:'installation_id' AND repository=:'repository'
ORDER BY observed_at DESC LIMIT 50;

SELECT page_index,since_at,last_success,failures,next_poll
FROM agent_issue_intake WHERE policy_id=:'policy_id';
```

- 检查插入行数及已有配置。影子状态只记录每张单最近一次分流判断，保留独立的 Issue 分析和个人流程。没有配置行的仓库沿用原策略，默认不开补偿扫描。
- GitHub 后加标签须与策略及完整标签列表一致。GitLab 支持更新与关闭。事件带来源时间时拒绝更旧快照，同时间以撤销优先并允许平台回读校正。缺少时间时使用接收时间，发布前仍须回读。撤销仅作用于该安装、该 Issue 的 `policy:auto` 非终态工作。相同内容的重新投递不能恢复已取消任务。
- `agent-task-source-admitter` 每 3 秒尝试认领一页。默认回看一天，按更新时间从早到晚，每页 20 项，跳过 PR、机器人、平台生成的需求单。读失败保留游标，5 分钟后重试。一次扫描完成后保留 2 分钟重叠。每页的认领编号在处理事件和推进游标时均校验。停用补偿要将 `reconcile` 设为 false，并清空 `claim_id`。
- 审核选单结果后将该行 `shadow` 设为 false。该开关只影响后续事件。若需重扫历史，先核准时间范围，重置 `since_at`、`page_index=1`、`scan_started_at=NULL`、`claim_id=NULL` 和 `next_poll=now()`。回退时关闭自动准入，另行取消或接管已获批任务。

## P2 · 固定交付路径

按[单仓交付手册](orca-delivery.md)准备验证器、基线同步、服务账号、HTTPS 代理和只读镜像。生产使用 `docker-compose.agent-orca.yml` 和 `AGENT_ADAPTER_ORCA_ROUTE`。开发试点的手工 `start/import` 和 `docker-compose.agent-orca-pilot.yml` 只用于原试点协议。禁止混用两种交换目录。固定 Run 的 Work Plan 只能去对应节点，无法匹配时阻止派发。Orca 负责 Worker 内部的会话生命周期。平台直接管理的 Codex Thread 池按[会话手册](agent-sessions.md)单独运行，不能接替掉线的 Orca Worker。

## P3 · 注册与管理

从 [双节点示例](../../deploy/orca/fleet.example.json) 创建 0600 私有路由文件，替换示例中的全部身份、模型、资源阈值和验证摘要。服务端和适配器读取同一配置。交换目录使用同一台可信主机上的本地持久卷，权限 0700，支持目录 flock、硬链接、原子重命名和 fsync。不要使用各自独立的交换副本。每个节点只读映射对应的工作树父目录，节点不挂载交换目录。

```sh
umask 077
go build -o bin/openreview-orca ./cmd/openreview-orca
export AGENT_ADAPTER_ORCA_EXCHANGE=/srv/openreview/exchange
export AGENT_ADAPTER_ORCA_ROUTE=/etc/openreview/fleet.json
bin/openreview-orca register -node east
bin/openreview-orca register -node west
```

分别用两个服务单元常驻运行。注册核对服务协调者与远端项目，启动服务也会自动注册。桥接进程每 10 秒重新核对，超过 30 秒无有效心跳就停止向该节点分配新任务。

```sh
bin/openreview-orca serve -node east -mount /srv/mirrors/east
bin/openreview-orca serve -node west -mount /srv/mirrors/west
```

|模式|行为|
|---|---|
|`shadow`|记录推荐节点，实际固定第一台。第一台不就绪时停止分配。此模式仍会执行获批任务，与 P1 影子准入相互独立。|
|`active`|先过滤硬约束，再按占用、资源压力、账号负载和上次执行节点评分。同分按配置顺序。仅在认领前确认撤回后允许换机，默认一次。更多节点可配置 [max_placements](orca-cloud-return.md)。|
|`fixed`|回退到第一台，禁止换机。保留全部节点条目和历史账本。|

先用 shadow 比对，排空后修改模式并重启桥接服务和适配器。配额按本交换目录内的账号聚合。每次分配预留 `reserve_tokens` 和 `reserve_micros`，按 UTC 日累计。费用单位是配置所用币种的百万分之一。只有启动前已确认撤回的记录退还预留量。此处用于准入限流，真实计费以提供方对账为准。工作并发按节点和账号双重限制。每次选机读取保留的分配记录，适用于小规模单仓部署。启用多仓路由时，Runner 在控制库内另做跨仓账号并发和每日预算预留。每个节点池仍只有一个活跃交付主机。

### 动态并发与 Thread

调度前先检查节点与 Run、排空状态、心跳、模型健康、资源阈值、并发、账号配额和预算。人工重派指定节点与 Run 时，预检和正式预留都只允许这一对。正常重试优先考虑原节点，修复任务只继承精确父尝试的节点偏好。偏好仅用于相同租户、安装、仓库和执行分支，不复用父任务的模型会话。硬约束始终优先。

下列字段按节点配置，数字上限为 0 或省略时关闭对应检查。建议先用 `shadow` 对照实际负载。

| 字段 | 示例 | 含义 |
| --- | --- | --- |
| `max_threads` | 24 | 已加载的会话数达到上限时停止接单 |
| `max_waiting` | 8 | 等待人工答复的会话达到上限时停止接单 |
| `max_tests` | 4 | 测试占用达到上限时停止接单 |
| `adaptive` | true | 允许自动收紧当前并发上限，默认关闭 |

资源压力取 CPU、RPM 和三项可选指标相对各自上限的最高百分比。CPU 未设限时按 100% 计算。开启 `adaptive` 后，压力达到 80% 时开始收紧新任务并发，按 `max(1, floor(capacity × (100 − 压力百分数) / 20))` 计算。例如配置 8 个槽，压力 90% 时上限为 4。现有任务继续运行，负载回落后恢复。硬阈值命中时节点直接停止接单。指标依赖外部采集器，平台不会自动推断未上报的 Thread。

在符合条件的节点中，分值越低越优先。占用取本地账本和采集器活跃轮次的较大值。分值由槽位占用率乘 10000、资源压力比例乘 5000、账号占用率乘 2500 相加，命中偏好时减 1000。`节点与容量` 页面分别显示当前和配置上限、进程、已加载 Thread、等待、测试与每分钟请求。过期报告不计入汇总。

只读分析池按实例登记容量。迁移 `000147` 为活跃轮次增加索引。数据库按实例串行领取，运行和停止中的轮次都占用槽位，模型推理仍可并行。同一 Thread 的事件缓冲溢出只使对应轮次进入 `lost`，其他 Thread 继续。进程退出或共享管道无法写入仍可能影响该进程中的全部轮次。

配置资源阈值时，监控采集器需持续提供完整的节点样本。`at` 使用 UTC 当前采集时间，`threads` 为已加载会话数，`active` 为活跃轮次，`waiting` 为等待回复数，`tests` 为占用的测试槽，`rpm` 为近一分钟请求数。示例中的时间为演示值。超过 30 秒的样本失效，启用了阈值的节点在缺少样本时停止接单。

```json
{"at":"2026-12-15T03:00:00Z","cpu_percent":34,"free_mb":8192,"disk_mb":55112,"processes":2,"threads":5,"active":1,"waiting":1,"tests":0,"rpm":12}
```

```sh
bin/openreview-orca metrics -node east -file /run/monitor/east.json
bin/openreview-orca metrics -node west -file /run/monitor/west.json
bin/openreview-orca nodes
bin/openreview-orca nodes -html > /private/operator/nodes.html
bin/openreview-orca drain -node east
bin/openreview-orca status -node east -attempt "$ATTEMPT_ID"
bin/openreview-orca pause -node east
bin/openreview-orca recover -node east -attempt "$ATTEMPT_ID" -dispatch "$CONFIRMED_DISPATCH_ID"
bin/openreview-orca resume -node east
```

- `nodes` 读取状态与最近一次分配，`-html` 生成限运维人员查看的离线快照。Agent Work 在每条尝试上展示实际节点及原生编号。排空拒绝新单，允许已认领任务完成。暂停还会阻止继续收件和后续发布检查。省略节点的 pause 作用于全池，恢复时需要对应层级的 resume。
- 选机先对账本加锁，原子写入唯一尝试和票据摘要。票据每 2 秒续期，有效期不超过 8 秒或任务截止时间。启动认领和撤回竞争同一文件。回执丢失或结果不明时保留占用并人工核对原 Dispatch，禁止删除认领后重发。撤销后对原任务执行定向停止。
- 只有原生成功状态、工作树、模型、基线、补丁和票据摘要都匹配时才移交验证。推送分支及创建 Draft 前复核实际节点。中途崩溃时按既有发布检查点回读，避免重复推送和重复创建。挂载、模型或环境切换前应先排空、归档并核查在途发布。

## 本地验收

使用隔离 PostgreSQL 实例，运行 `go run ./cmd/migrate` 后令 `OPEN_REVIEW_TEST_DATABASE_URL` 指向该实例，设置 `OPEN_REVIEW_TEST_ISOLATED_DATABASE=true`。数据库测试需要在该临时实例内创建测试库的权限。

```sh
go test -race -count=1 -p 1 ./internal/store ./internal/api
go test -race -count=1 ./internal/orcafleet ./internal/agenttasksource ./internal/webhook
go test -race -count=1 ./internal/agentadapter -run 'TestPipelineExecutePublishesOnlyValidatedDraftChange$/orca'
orca plugin check deploy/orca/task-inbox
orca plugin test deploy/orca/task-inbox
```

隔离测试使用模拟 Orca CLI、平台接口和验证命令，并通过真实本地 Git 裸仓检查分支及提交。验证范围包含重复投递、双机并发与上下文隔离、共享限额、排空、暂停、撤回、回执丢失和候选校验。实机服务身份、真实额度、跨主机断网、远端 Draft 与回写仍需另行验收。

### 2026-12-15 隔离验收记录

|项目|本轮结果|
|---|---|
|历史与升级|`git rev-list --count c2807ba..af6f641` 得到 48。原 P2、旧试点、空库各跑两次迁移，均有 132 个迁移回执。去除 pg_dump 随机 restrict 标记后，三个 schema 导出内容相同。|
|后端|`go vet ./...` 与 `go test -count=1 ./...` 通过。55 个有测试的 Go 包通过。另在临时 PostgreSQL 中启用竞态检测，存储层 159 个、API 103 个顶层用例通过，均无跳过。|
|准入|签名 GitHub 事件覆盖后加标签、撤销与重复投递。GitHub 与 GitLab 列表读取使用本地 TLS 服务，游标测试覆盖过期认领和影子模式。|
|调度与交付|16 个并发认领只成功一次。双节点并行时按各自的任务、上下文、Run 和 Dispatch 收件。排空后允许原任务交付，暂停阻止发布。单节点和节点池两种方式都跑过本地裸仓与模拟 Draft 端点。|
|界面与配置|Web 工作流 40 项、类型、国际化、改动文件 ESLint、Next.js 生产构建通过。Orca 插件检查及两个测试文件通过。双节点示例通过 CLI 状态、样本导入、排空、HTML 快照和全局暂停检查。Compose 通过配置解析，未启动生产服务。|

## Linux 资源采样

`scripts/orca-node-sample.py` 从 /proc 读取 CPU 和可用内存，按指定挂载点测算剩余磁盘。Orca 侧仍需提供可信的工作负载文件，包括带时区的 at、processes、threads、active、waiting、tests、rpm。若启用模型状态门禁，填入实际探测得到的 model 和 model_ready。采样器不会调用模型或假设其在线。

```sh
python3 scripts/orca-node-sample.py --workload "$PRIVATE/workload.json" --mount "$WORK_ROOT" --output "$PRIVATE/metrics.json"
```

使用独立私有文件，将输出交给 `openreview-orca collect -file`。输入超过 4 KiB、时间超前、达到 25 秒或计数非法时跳过更新。输出按约 5 秒一次原子替换，旧数据会自然过期。单次检查加 `--once`。隔离样本测试使用 `python3 -B scripts/test_orca_node_sample.py`。
