# Bot 连接与企业 GitLab 接入

当前版本的交接改派、个人验收、Thread 配额与故障处置见[任务恢复手册](orca-recovery.md)。

管理员从 **Operate → Bot 连接** 或 `/{org}/agent-work?view=bots` 管理 GitHub App、GitLab.com 和带路径前缀的自建 GitLab。新路径与现有 App 安装、GitLab OAuth 和部署 Token 路径共存。已有连接继续按原方式运行。

最新的多仓、恢复、独立合并、镜像和 Thread 配置见[连续性手册](orca-continuity.md)。

## 数据流

```mermaid
flowchart LR
 subgraph private[代码平台所在网络]
   Git[GitHub 或 GitLab]
   Connector[bot-connector]
   Identity[私有 Bot 身份文件]
   Identity --> Connector
   Connector -->|检查项目与 Bot / 注册或维护 Webhook| Git
   Git -->|签名事件| Connector
 end
 subgraph platform[Open Review]
   Catalog[按租户授权的连接目录] --> API
   Admin[Bot 连接页] -->|选择仓库 / 命令 / 成员| API[控制 API]
   API --> DB[(连接 / 身份 / 回执 / 审计)]
   API -->|校验来源与成员| Admission[任务或 Review 准入]
   Admission --> Outbox[持久化消息]
   Outbox --> Review[审查与回复服务]
   Outbox --> Plan[计划与审批]
   Plan --> Run[Orca Run 与 Worker]
   Run --> Verify[独立验证与编码凭据代理]
   Run --> Handoff[人工接管与停止核对]
   Handoff --> Personal[个人 Orca CLI]
   Personal --> Trace[任务时间线]
   Verify --> Trace
   Trace --> Admin
 end
 Connector -->|主动 HTTPS 拉取策略并回报健康| API
 Connector -->|固定端点转发事件| API
 Review -->|经可达平台的工作节点回写| Git
 Verify -->|受控分支与 Draft| Git
```

| 阶段 | 设计与约束 |
|---|---|
| P17 | 管理员从本租户授权目录选连接。连接固定工作区 UUID、平台、完整 API 地址、仓库、平台项目或安装 ID。不同实例可以使用相同项目名和用户编号。 |
| P18 | GitHub 使用 App 身份，GitLab 使用项目 Bot。Review 和评论回写按当前有效安装取凭据。编码使用原有独立代理。停用后禁止新增接入和取用该连接的凭据。 |
| P19 | 连接器核验 Bot、项目和默认分支，检查同一回调地址，按需创建或修复订阅。控制台显示最近检查、事件、Hook ID、密钥代次。 |
| P20 | 每个仓库可分别允许 Issue、自动 Review 和指定命令。管理员将代码平台数字用户 ID 绑定到工作区活跃成员，执行时重查成员与角色。 |
| P21 | 连接器只向固定控制地址发起连接，代码平台需要能访问本地回调。内网 GitLab 无需向控制平台开放通用 API 代理。 |
| P22 | 在同一连接下查看最近任务、Orca Run、接收人和个人提交，点击进入任务或执行链路。`personal list` 与 `show` 还会返回 bot_login 和 orca_run。 |

## 首次接入

1. 迁移控制库至 `000158_orca_recovery.sql`。控制 API、来源服务、回写服务、Runner、连接器及 Web 使用配套版本。Dockerfile 已包含 `/app/bot-connector`，亦可在源码根目录构建 `go build -trimpath -o ./bin/bot-connector ./cmd/bot-connector`。
2. 平台运维先批准具体的工作区、API 实例和仓库，配置下列私有文件。为每条连接分配新的 UUID，用独立随机值作为连接器与控制 API 的共享 key，长度至少 32 个字符。示例均为占位值。文件放在仓库和镜像构建目录以外，权限 0600，受信服务账户可读。使用同一文件系统上的原子替换。每份 JSON 为数组，支持多条记录。
3. 管理员在页面选择实例，核对仓库和 Bot，勾选所需事件、命令并记录原因。操作使用修订号，409 时刷新并核对现有绑定。新连接等待连接器回读验证后才接受工作。
4. 绑定成员时填平台的数字 ID 和工作区实际 subject。映射以连接为界，同一个 subject 在一条连接只能绑定一次，改绑前解除旧映射。手工映射由管理员核对两端身份。启用 Issue 事件后，还要在「Issue 自动分发」设置准入模式、标签与审批，在「运行中心」设置 Orca 强制路由、影子、补扫和容量。原有审批、证据和配额继续生效。
5. 先使用测试仓库核对状态、命令回执和实际作者。个人接管见[个人手册](orca-personal.md)。审批前原作业可能仍在运行，只有核对完成的 ready 状态允许绑定。个人回执待独立验证。

### 控制 API 目录

`OPEN_REVIEW_BOT_CATALOG` 指向以下格式的私有文件。未设置时只保留已有平台接入。目录只包含连接授权与其独立通信 key，页面不会获得 key。

```json
[
  {
    "id":"00000000-0000-4000-8000-000000000010",
    "tenant":"00000000-0000-4000-8000-000000000001",
    "provider":"gitlab",
    "api":"https://git.example.invalid/sub/api/v4",
    "repository":"team/service",
    "external":"77",
    "login":"project_77_bot_example",
    "key":"<unique-random-value>"
  }
]
```

GitLab.com 的 api 为 `https://gitlab.com/api/v4`，自建实例保留完整前缀。external 为项目 ID 字符串。GitHub 的 provider 为 `github`，api 为 `https://api.github.com` 或企业实例的 HTTPS API 根地址，external 为数字安装 ID 字符串，login 为 App 的 slug 加 `[bot]`。

一条受管连接对应一个精确仓库。同一租户和 App 的 GitHub 安装可按仓库重复登记，连接 UUID 和通信 key 必须独立。已有多仓安装可继续使用原入口。已有同仓或重叠连接需先评估队列、排空并停用旧入口，系统不会自动接管或搬迁历史记录。

### 连接器

在代码平台可访问的网络运行 `bot-connector -config /run/openreview/connectors.json -listen 127.0.0.1:8097`。配置是在每条控制目录记录上同时增加以下两个字段。

```json
{
  "control":"https://control.example.invalid",
  "callback":"https://hooks.corp.example.invalid"
}
```

两个根地址均使用 HTTPS，不带末尾斜杠。入口网关终止 TLS，只转发 `POST /hooks/{连接UUID}` 到本地监听地址，保留原请求正文、事件名、投递标识和签名头。不要在访问日志中记录认证头、签名、令牌或完整正文。

连接器启动时和约每分钟重新读取配置并同步策略。控制 API 使用 `POST /v1/bot-connectors/{id}/sync` 和 `POST /v1/bot-connectors/{id}/hook`。两者校验独立的连接 key，事件还需要原始平台签名或令牌。请求不跟随重定向。配置撤下或无效时，本机停止接受相应回调。**先从管理页停用，等清理回执后再撤下配置**，避免留下平台 Webhook。

内网连接器负责事件和订阅管理。需要读代码、发评论、推送或创建 Draft 的服务仍需部署在可以访问对应 GitLab 的受信网络中。它不会为云端建立通用隧道。控制服务暂时不可达时，已经同步过的连接器可加密暂存事件并重投。目录不可用或队列已满时仍需核对平台记录。

### 受信服务的 Bot 身份

将 `OPEN_REVIEW_BOT_IDENTITIES` 指向各受信进程自己的私有身份文件。连接器和使用该仓库的来源、Runner、互动回复、Issue 发布等服务都需按各自职责配置。使用控制 API 的父单读取功能时也需给它配置对应读取身份。不要把文件挂载给 Web、模型执行器或个人插件。

复制授权记录里的 id、tenant、provider、api、repository、external、login 七个字段。去掉 key、control、callback。GitLab 增加 `token` 字段，GitHub 增加 `app_id` 与 `private_key_file` 字段，指向服务内可读的私钥。连接器需能读取项目及维护其 Webhook。GitLab 每次校验当前用户名称和活跃状态，GitHub 校验 App slug 并换取安装令牌。没有可用映射时停止，不回退到部署全局身份。更新平台令牌或私钥后，在页面重新检查。轮换 Webhook 密钥只更新回调认证，平台令牌和通信 key 独立轮换。

编码和合并权限另行管理。编码凭据映射沿用[编码代理](../iter-01/25-agent-coding-credential-broker.md)，使用页面上的连接 UUID 作为安装 UUID。新 Bot 身份不会取得自动合并授权，受管连接须由独立发布身份和专用合并 Worker 处理。生产接入前需另行确认合并策略。

## 运行与异常

- 管理端 GET/POST `/v1/tenants/{slug}/bots` 仅限活跃 owner 和 admin。写入动作包括 connect、policy、map、unmap、sync、rotate、disable、enable。写入使用 id、revision 和 reason。命令采用固定前缀 `@openreview`。例如 Issue 使用 implement、status、approve、cancel，Review 使用 review、retry、explain，受管 Draft 使用 revise。部分命令另需计划摘要、问题或会话 ID。
- `pending` 等待同步，`ready` 已验证。identity_failed 核对预授权范围、Bot 和项目。hook_failed 核对回调 URL、订阅权限和重复 Hook。offline 表示三分钟未成功取得新检查回执。处理后重新检查。控制台显示最近八条投递与十二项任务，完整业务状态进入原有账本。
- HTTP 202 表示入口处理了请求，任务结果需查执行链路。204 包括未勾选或忽略的事件。401、403 检查连接凭据和实例范围。409 检查版本和启停状态。503 检查同步结果及心跳。平台停用不能撤回先前已经完成的写入，也不能代替对在途作业的核对。

## 本地验收

在备有 Go 模块缓存、PostgreSQL 工具、Web 依赖及 Playwright Chromium 的本机运行以下脚本。可用 NODE_PATH 指向本机的 Playwright 安装目录，可用 ORCA_SHOTS 指定截图绝对目录。

```sh
bash scripts/orca-isolated-operations.sh
bash scripts/orca-isolated-console.sh
bash scripts/orca-isolated-upgrade.sh
```

用例使用私有 Unix socket 数据库、内存 HTTP 替身、临时 Git 仓库及合成用户。不会为真实项目注册 Hook 或发布消息。当前验收结果见[本地记录](../../output/orca-management/p0-p22-local/README.md)。
