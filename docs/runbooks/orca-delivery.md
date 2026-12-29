# P2 · 由 Orca 管理云端 Issue 交付

本阶段使用一台独立 Orca 执行服务器、一个已验证的安装和仓库、一个常驻协调者、一个 Run、一种编码 Agent 和固定模型。Open Review 保管审批、租约与发布权。Orca 管理 Task、Dispatch、工作树、实际编码会话和运行中的提问。Codex 或 Claude 在 Orca 中运行。个人桌面关闭后，服务端协调者和桥接进程继续运行。

多台服务器按 [Orca 节点池与 Issue 准入](orca-fleet.md) 配置。单条路由文件仍可使用。

## 架构与边界

```mermaid
flowchart TB
  I[GitHub / GitLab Issue] -->|签名事件或授权评论| A[Open Review · 验签、来源版本、仓库策略]
  A --> P[冻结基线、计划与验收条件]
  P -->|可选| X[只读分析池 · 直连 Thread]
  X --> P
  P -->|管理员批准指定摘要| R[Runner · 租约、签名、一次性 Start]
  R --> B[受信适配器 · 精确仓库与任务校验]
  B -->|短期有效票据| Q[(私有交换目录)]
  Q --> C[openreview-orca · 受信桥接服务]
  subgraph O[独立 Orca Server]
    H[服务协调者与固定 Run] --> T[Task 与 Dispatch]
    T --> W[独立工作树 · 绑定原 Issue]
    W --> E[Orca Worker · Codex 或 Claude]
    E --> F[候选补丁]
    E -->|需要人工判断| H
  end
  C -->|worker-start| H
  T -->|worker-show 结果| C
  F -->|只读挂载 · 按工作树收取| C
  C -->|回执与候选摘要| Q
  Q --> B
  B -->|签名心跳| D[(任务历史 · Run / Task / Dispatch)]
  B --> V[干净检出 · 检查补丁 · 断网验证器]
  V -->|提交检查点与发布前复核| L[受限发布身份]
  L -->|只允许自有分支| PR[唯一 Draft PR / MR]
  PR -->|回读分支、head、归属| D
  D -->|Outbox 回执| I
  D --> U[Agent Work 控制台]
  U -->|取消或人工接管| R
  C -->|撤销后 worker-stop| T
  DEV[个人 Orca] -.可选状态观察.-> U
```

只读会话按 [会话手册](agent-sessions.md) 单独启用。开启本模式的适配器受理匹配的 Issue 编码请求和经重新审批的受管 Draft 返工请求。详见 [跨仓协作与人工交接](orca-collaboration.md)。禁止直连模型回退，禁止同一适配器启用共享编码池。独立部署一个专用 Runner 与适配器，只放行试点仓库的策略，避免把其他仓库、Campaign 或非受管 PR 反馈任务发给它。P2 不承诺 Orca 内部复用进程的数量。

## 1. 启动前准备

1. 备份控制面数据库，排空旧版服务，运行 `go run ./cmd/migrate` 至 `000135_aggregate_planner_label.sql`。先升级控制面和 Web，再启动新适配器。生产连接使用 HTTPS、现有签名密钥、独立的任务凭据代理和仓库级受限身份。按 [交付部署说明](../deployment.md) 设置 Runner、回调、发布身份、验证镜像、内部网络与工作区卷。模型与代码平台的合并权限分开，关闭自动合并。
2. 在独立 Orca Server 上配置专用服务身份、已就绪的本地 Git 项目、固定模型、常驻协调者和专用 Run。项目只读拉取，预先同步目标基线。对每项工作使用独立工作树，禁止向 Worker 挂载交换目录、发布密钥、控制面数据库、适配器状态或 Docker 套接字。在运行环境限制账户、网络与目录访问，按任务隔离工具执行。工作树本身无法提供操作系统级隔离。
3. 在受信交付主机用与运行时匹配的 Orca CLI 保存与这台服务器的配对。桥接服务连接 Run 所在的环境，模型只在该环境中配置。使用 `orchestration run-list --full`、`orchestration run-show --id` 和 `repo list` 核对 Run、非空协调者句柄和仓库 ID。各命令指定同一个 `--environment` 和 `--json`。生产适配器拒绝 `local`。只读挂载该服务器上此仓库的工作树父目录到桥接进程。不要让执行侧接触私有交换目录。
4. 在受信交付主机为适配器和桥接服务准备同一私有交换目录，权限 0700，使用相同的受信文件属主或等效的 UID 映射。文件系统需支持排他锁、硬链接、原子重命名与 fsync。交换目录、候选只读挂载和适配器工作区相互分离。无需给桥接进程提供数据库、上游模型或 Git 写入凭据。
5. 在控制台启用指定仓库 Issue 工作流，强制逐条验收证据和人工审批。执行器名称与路由的 `agent` 相同。验证器使用独立断网容器、固定命令、固定镜像和 `criterion_report_required=true`。配置文件限 0600，仅保留一个条目。编译工具并计算该条目的规范摘要。

```sh
go build -o bin/openreview-orca ./cmd/openreview-orca
bin/openreview-orca verifier -profiles "$AGENT_ADAPTER_VERIFICATION_PROFILES_HOST_PATH"
```

单包、多包及模块依赖变更的 Go 编码任务可按 [离线 Go 验证手册](orca-go-verifier.md) 固定基线、依赖快照、文件、行为用例和编译测试条件，构建验证镜像并回放同一提交。

## 2. 路由与服务

下面是路由文件的字段示例，部署时替换所有示例值，保存为私有的 0600 文件。`worktree_root` 是 Orca 服务器上的父目录。`ORCA_CANDIDATE_MOUNT` 是桥接机上的只读映射路径。API 地址、仓库大小写、模型 ID 必须与实际登记值一致。GitLab 使用 `gitlab` 和带 `/api/v4` 的基址。当前原生关联要求 Git 远端与 API 指向同一代码平台域名，GitHub 公有云自动映射到 github.com。

```json
{
  "provider": "github",
  "api_base_url": "https://api.github.com",
  "repository": "team/project",
  "installation_id": "11111111-1111-4111-8111-111111111111",
  "environment": "delivery-server",
  "run_id": "run_example",
  "coordinator": "<server-coordinator-handle>",
  "orca_repository_id": "<server-repo-id>",
  "worktree_root": "/srv/orca/workspaces/project",
  "agent": "codex",
  "model": "<exact-model-id>",
  "verification_profile_sha256": "<64-lowercase-hex>"
}
```

```sh
export AGENT_ADAPTER_ORCA_EXCHANGE=/srv/openreview/orca-exchange
export AGENT_ADAPTER_ORCA_ROUTE=/etc/openreview/orca-route.json
export ORCA_CANDIDATE_MOUNT=/mnt/orca/project
export ORCA_CLI_COMMAND=/opt/orca/bin/orca-ide
bin/openreview-orca check
bin/openreview-orca serve
```

`check` 只读检查 Run 归属和项目远端，不启动 Worker。`serve` 作为常驻进程交给服务管理器，进程失效需重启。它每 10 秒复核 Run 与项目并更新心跳，30 秒未刷新时适配器暂停新派发。每个目录只允许一个监督进程。

适配器使用 [Compose 覆盖文件](../../docker-compose.agent-orca.yml)。指定 `AGENT_ADAPTER_EXECUTOR`、`AGENT_ADAPTER_ALLOWED_PATHS`、`AGENT_ADAPTER_VERIFICATION_PROFILES_HOST_PATH`、`AGENT_ADAPTER_SANDBOX_IMAGE_ID` 和 `AGENT_ADAPTER_CREDENTIAL_BROKER_URL`，补齐常规适配器签名、回调和代理配置。镜像 ID 与验证配置必须一致。适配器本身无需安装编码 CLI。先验证合成配置，再在专用主机启动。仅向受信 Runner 暴露经 TLS 代理的适配器入口。

```sh
docker compose -f docker-compose.yml -f docker-compose.agent-orca.yml --profile agent-adapter config --quiet
docker compose -f docker-compose.yml -f docker-compose.agent-orca.yml --profile agent-adapter up -d --build --no-deps agent-task-adapter
```

## 3. 一次执行的数据流

|阶段|数据与检查|失败时|
|---|---|---|
|接单|验签与去重，绑定安装、仓库、原 Issue、来源版本、基线 SHA、计划摘要和验收标准。|未通过准入与审批不执行。|
|领取|Runner 先检查桥接心跳，再领取尝试、绑定适配器作业、请求一次性启动。适配器复核来源与控制面租约。|未就绪走现有等待机制。错误范围直接拒绝。|
|派发|`ticket.json` 包含已批准的任务材料和路由摘要。每 2 秒续期，有效 8 秒，受任务截止时间限制。先排他写 `dispatch-claim.json`，再向固定 Run 发 `worker-start`。|调用结果不明保留认领，暂停派发，无自动重试。|
|执行|Orca 在指定项目以基线 SHA 新建 `openreview-<attempt UUID>`，跳过仓库 setup。`dispatch.json` 记录原生身份。签名心跳将 Run、Task、Dispatch 绑定至执行历史。`reference add` 关联原 Issue。|工作树、模型、任务或环境不符时暂停。运行中提问由 Orca 协调者处理，扩大范围需重新审批。|
|收取|Worker 将候选写入工作树根目录 `.openreview-candidate.patch`。读取前后用 `worker-show` 核对同一 Dispatch 的持久成功证据、有效模型、基线、工作树和等待状态。|拒绝符号链接、硬链接、超 2 MiB 和不同重复候选。原工作树保留。|
|验证|适配器从 `patch.json` 校验票据摘要和补丁摘要，在另一个干净检出中应用，检查路径、敏感内容、大小、Git 状态，并在只挂载本任务目录的断网容器中逐条验证。|不调用本机编码工具修复。保留候选，人工检查后重新审批。|
|发布|刷新任务凭据，复核 Issue 与租约，保存已验证提交检查点，仅向不存在的专属分支推送。创建并回读唯一匹配的 Draft，匹配仓库、目标、head 和归属标记。|有歧义仅做只读对账，不重复推送、不重复建单。|
|回执|控制面保留执行记录和验证证据，由原通知链路回写 Issue。CI、复审、人工签收另行推进。|Draft 创建不等于合并或需求验收。|

## 4. 运行、接管与恢复

在 Agent Work 的执行历史核对平台尝试 ID 与 Orca 三个编号。受信管理员可在桥接主机操作。

```sh
bin/openreview-orca status -attempt "$ATTEMPT_ID"
bin/openreview-orca pause
bin/openreview-orca recover -attempt "$ATTEMPT_ID" -dispatch "$CONFIRMED_DISPATCH_ID"
bin/openreview-orca resume
```

- `pause` 持久停止新派发，暂停自动收件与后续发布检查。它无法撤回已发出的网络请求。保留服务运行以便处理撤销。
- `recover` 仅在启动回执缺失时，绑定已在原 Run 内核实的 Dispatch。未确认是否启动时不要删认领文件或再发一次。若确认没有启动，取消旧任务，保全原目录后将该尝试移入交换目录外的私有归档，再恢复并走新审批。
- 从控制台接管或取消会撤销租约。适配器停止续期，桥接端对确认仍活跃的同一 Dispatch 执行 `worker-stop`。停止回执不明时人工核实。接管前核查工作树、已推送分支和 Draft，禁止自动覆盖。按仓库数据规则归档、限权和清理候选，切换路由前先排空。
- 线上验收使用指定的试点 Issue。记录真实签名投递、审批、原生编号和工作树，关闭个人客户端后检查常驻服务继续运行。核对唯一远端 Draft、提交 SHA、验证证据和原 Issue 回执。重投同一事件不能新增 Worker 或 Draft。另测撤销、失联和恢复。隔离测试不替代上述验收。
