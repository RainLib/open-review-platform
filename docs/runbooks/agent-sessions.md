# Agent Work 会话、节点调度与共享编码

云端编码按照 [Orca 单仓交付手册](orca-delivery.md) 部署。Orca 负责 Run、Task、Dispatch 和工作树。以下只读池和个人会话观察可独立启用。

管理员在 **Agent Work → 选择任务 → 执行历史** 管理只读会话。计划分析和复核不占用编码尝试次数。每次操作可以产生一次模型调用。GitHub 和 GitLab 的 Issue 评论也能发起分析、澄清需求和接管任务。共享编码默认关闭，启用后仅复用补丁生成进程。独立验证、发布授权、合并与验收仍走原流程。

```mermaid
flowchart LR
  I[Issue / Campaign] --> S[可信来源与计划版本]
  S --> U[控制台 · 待审批计划]
  U -->|管理员发起分析| Q[(PostgreSQL 会话与轮次)]
  Q -->|按租户、安装、仓库领取| N[agent-node]
  N --> A[Codex App Server]
  A --> T1[Thread A]
  A --> T2[Thread B]
  T1 & T2 --> B[单次授权的本机模型代理]
  B -->|固定证据| M[Responses 模型]
  M -->|仅文本| B
  A -->|按 Thread 和 Turn 回写| Q
  O[已有 Orca Chat / Terminal] -->|状态| W[受信观察节点]
  W --> Q
  Q --> U
  I -->|Issue 评论| H[Webhook 验签与账号映射]
  H -->|核对任务与版本 · 去重| Q
  Q -->|问题编号与状态| D[通知发件箱]
  D -->|原 Issue| I
  U & H -->|人工接管| R[撤销执行资格 · 核对远端分支]
  U & H -->|批准指定计划| G[已授权的执行尝试]
  G -->|Orca 专用适配器| Y[Orca Run · Task · Dispatch]
  Y --> Z[Orca 工作树 · 固定 Agent 和模型]
  Z -->|候选补丁与成功回执| X
  G -->|独立适配器| C[独立编码沙箱]
  G -->|独立适配器可选| P[共享 App Server · 临时 Thread]
  P -->|受限文本补丁| X[适配器 · 单任务工作区]
  C & X --> V[补丁校验和独立测试]
  V -->|重新检查发布授权| PR[分支与 Draft PR]
  PR --> CI[CI · 复审 · 验收]
```

## 1. 部署顺序

1. 备份数据库，先运行现有 `go run ./cmd/migrate`。依次应用 `000126_agent_sessions.sql` 、`000127_agent_coordination.sql` 和 `000128_orca_dispatches.sql`。最后一项保存 Orca 执行编号。第二项增加节点暂停、恢复关系、问题、接管记录以及评论去重约束。升级已有部署时先暂停入口并排空旧节点和适配器，避免新旧调度逻辑同时运行。
2. 一起更新 control-api、Web、agent-node、agent-task-adapter 和处理通知的服务，然后恢复入口。未启动节点时没有新增模型调用。未绑定 Orca 时不采集开发会话。
3. 在受信服务主机编译 `go build -o bin/agent-node ./cmd/agent-node`。每个服务进程只配置一个租户、安装和仓库。节点名全局唯一，使用 1 到 64 位字母、数字、点、下划线或短横线，以字母或数字开头。
4. 先接入一个小仓库，确认两个不同任务的分析可以并发。用 `status` 检查槽位，停止其中一轮，核实另一轮有独立结果，再在同一会话复核。
5. 停用时停止产生新请求，等活跃和排队轮次清零后停止服务。控制台可以随时停止指定轮次。提前终止节点会取消在途请求。回滚先恢复旧 Web 和 API，再停节点，保留表和会话目录以便对账。

所有命令在仓库根目录执行。以下变量由部署环境提供。`CONTROL_DATABASE_URL` 用于现有 PostgreSQL，安装 ID 来自任务的 `installation_id`，仓库名必须完全匹配。仅将数据库连接交给受信服务账户。不要把控制面数据库连接分发给开发人员或放进仓库、前端配置、Codex HOME。当前观察器也需要受信环境直接连接数据库。

```sh
bin/agent-node -mode serve -node analysis-a \
  -tenant "$TENANT_ID" -installation "$INSTALLATION_ID" -repo "$REPOSITORY" \
  -binary "$CODEX_BINARY" -state-dir "$NODE_STATE_DIR" \
  -account "$MODEL_ACCOUNT_PROFILE" -capacity 4
```

- `CODEX_BINARY` 使用审核过的原生 Codex 可执行文件绝对路径。实测版本为 0.177.4。`NODE_STATE_DIR` 使用专属的绝对路径、私有持久卷，限制为节点服务账号可读写。不要指向用户工作目录。服务按配置摘要创建权限 0700 的子目录。
- `ANALYSIS_API_BASE_URL` 指向兼容 Responses 的 HTTPS 基址，含实际 API 前缀，例如 `https://model.example.org/v1`。服务追加 `/responses`。`ANALYSIS_MODEL` 固定模型名，`ANALYSIS_API_KEY` 从密钥管理系统注入。模型端需支持非流式响应、`store=false` 和纯文本输出。`MODEL_ACCOUNT_PROFILE` 是账号的非机密标识。
- 进程以独立低权限用户运行。限制模型端出网和数据库访问，保留本机回环。不要挂载代码托管写凭据、用户 HOME、Docker 套接字或开发工作树。平台不会自动建立主机级隔离。节点代理及其二进制属于受信部署边界。
- 同一池按节点、租户、安装、仓库、二进制摘要与路径、状态根、模型端点、模型、账号配置和只读策略版本绑定。更换这些配置时使用新节点名。密钥轮换保持同一账号配置。历史会话依赖原节点和状态目录。节点实例 UUID 每次启动都会更新。
- 默认并发 4，参数接受 1 至 32。一个池复用一个 App Server，活跃轮次占用槽位。每个会话保留自己的工作目录和原生 Thread ID。完成后解除订阅，复核时调用 `thread/resume`。并发上限需要结合模型配额重新压测。

## 2. 任务、节点和故障处理

```sh
bin/agent-node -mode status -tenant "$TENANT_ID" \
  -installation "$INSTALLATION_ID" -repo "$REPOSITORY"
```

`online` 表示可接收新任务，`capacity` 为槽位数，`active_turns` 为执行或停止中的轮次，`queued_turns` 为等待数，`stored_threads` 统计已绑定原生 ID 的会话，不能证明本机文件依然存在。

| 操作 | 处理方式 |
|---|---|
| 分析计划 | 工作区 owner/admin 在待审批任务上发起。仅接收已验证安装、当前启用策略、已就绪来源和最新待审批计划。新会话优先选择同一授权范围内负载比例较低的在线池。 |
| 在原会话复核 | 必须匹配原节点、配置、计划和已完成的上一轮。模型收到固定计划、基线 SHA、复核目的和上一次分析结果。追问和答复会附带管理员提交的文本。不会转发个人聊天历史或工具定义。 |
| 停止本轮 | 队列内直接中断。运行中进入 `stopping`，节点轮询后调用 `turn/interrupt`。其余 Thread 继续工作。未能确认终态时记录 `lost`。 |
| 计划批准、替换、权限收回 | 领取、绑定、运行期间及结果提交时重新核对授权。过期的轮次不会作为有效结果写回。分析结果始终只作参考。 |
| 节点崩溃 | 每 4 秒心跳，20 秒后过期。旧实例失去写回权。恢复相同节点及存储后核对已完成的会话。允许其他兼容节点恢复符合条件的只读轮次一次，详见第 6 节。 |
| 停用共享池 | 无法执行的分析不切换到拥有写权限的编码执行器。独立沙箱与审批继续工作。 |

同一任务同时只保留一个待执行或执行中的分析，每版计划最多 8 轮，含取消、失败轮次。队列有效期 5 分钟，单轮执行超时 2 分钟，模型请求默认超时 90 秒，最多 3000 个输出 token，落库结果上限 16 KiB。模型代理仅放行单次许可对应的固定请求，拒绝工具调用和重复使用。持久化结果和 Codex 本地记录可能包含仓库信息，按仓库数据权限保护、备份和清理。跨机恢复会创建新 Thread。原生历史留在原节点，需单独管理保留期限。

## 3. 跟踪已有 Orca 会话

只在授权的 Orca 主机运行。通过同一 Orca CLI 获取 `agent list --json` 中的 `orcaSessionId`、`worktreeId`。不要使用提供方 Thread ID 或终端句柄。管理员负责确认该工作树对应的仓库和任务。`attach` 通过 `agent show` 校验会话只出现在指定工作树，成功后打印平台绑定 ID。

```sh
bin/agent-node -mode attach -node orca-a -binary "$ORCA_CLI_COMMAND" \
  -tenant "$TENANT_ID" -installation "$INSTALLATION_ID" -repo "$REPOSITORY" \
  -task "$TASK_ID" -session "$ORCA_SESSION_ID" -worktree "$ORCA_WORKTREE_ID"

bin/agent-node -mode watch -node orca-a -binary "$ORCA_CLI_COMMAND" \
  -tenant "$TENANT_ID" -installation "$INSTALLATION_ID" -repo "$REPOSITORY"
```

观察器每 10 秒查询一批最多 64 条绑定，列表截断时按 ID 确认。它只持久化绑定信息、状态和时间，不写入个人消息或标题。工作树不符、多处同时打开、暂时不可读或超过 45 秒未更新时分别显示不匹配、不可用或过期。`done` 只表示 Orca 的最近状态。控制台「解除跟踪」保留记录并停止后续采集。不会发消息、终止开发人员进程或将聊天回复当成交付证据。直连 Codex 的分析不会自动出现在个人 Orca。

## 4. 接口与审计

`GET /v1/tenants/{slug}/agent-tasks/{taskID}` 返回 `sessions`、`manage_sessions` 和 `analysis_available`。最近 16 个会话优先显示未解除绑定的记录，每个会话最多展示最近 8 轮。普通工作区成员按现有任务详情权限读取结果。

`POST /v1/tenants/{slug}/agent-tasks/{taskID}/sessions` 使用已有身份认证。成功返回 202。启动轮次时返回平台会话和轮次 ID。接管所用 `revision` 是任务版本。以下每行代表一个独立 JSON 请求，尖括号内用实际 UUID 替换。

```jsonl
{"action":"analysis","plan_id":"<plan>","request_id":"<request>"}
{"action":"verification","plan_id":"<plan>","session_id":"<session>","request_id":"<new-request>"}
{"action":"followup","plan_id":"<plan>","session_id":"<session>","text":"请核对兼容性","request_id":"<new-request>"}
{"action":"answer","plan_id":"<plan>","session_id":"<session>","question_id":"<question>","text":"需兼容上一版","request_id":"<new-request>"}
{"action":"takeover","revision":3,"request_id":"<new-request>"}
{"action":"interrupt","session_id":"<session>","turn_id":"<turn>"}
{"action":"detach","session_id":"<session>"}
```

重试相同的分析请求必须保留原 request_id。不同操作使用新 ID。400 代表输入无效，403 代表权限不足，404 代表任务不可见，409 需刷新计划、会话、配额和节点状态。`audit_events` 记录管理员行为，`agent_session_events` 记录生命周期变化。原生会话 ID、工作树和模型密钥不在控制台响应内。

## 5. Issue Bot 与人工接管

开启原有 Agent 工作流、安装和 Issue 评论 Webhook，配置提供方账号到工作区成员的映射及通知发件箱消费服务。先在测试仓库验证回执。管理员在原 Issue 发送以下命令，每次发一条，尖括号替换为完整 ID。Campaign 通过控制台管理。

| 评论 | 平台操作 |
|---|---|
| `@openreview status` | 核对任务版本、当前计划和可用操作。没有待审批计划时先在控制台提交计划。 |
| `@openreview analyze <plan>` | 核对最新待审批计划，发起只读分析。 |
| `@openreview answer <question> <答复>` | 查看控制台中的问题后，用通知给出的问题编号答复。 |
| `@openreview followup <session> <追问>` | 使用最近完成分析的**平台会话**编号继续提问。 |
| `@openreview approve <完整计划SHA-256>` | 核对完整计划、证据及当前审批权限后按摘要批准。审批摘要与发起分析用的计划 ID 不同。 |
| `@openreview takeover <task> <任务版本>` | 撤销自动执行资格，记录操作者、接管时间与之前的状态。 |

处理顺序为验签、匹配安装和原 Issue 版本、检查成员身份与权限、锁定任务、检查计划及会话、写入轮次与回执。重复投递按事件和评论标识去重。Bot 不把分析正文或问题正文发到 Issue，评论里的答复本身对 Issue 读者可见。涉及内部资料时从控制台答复。答复和追问均限制为 2000 个 UTF-8 字节。

模型可返回 `{"analysis":"分析结论","question":"待确认事项"}`。轮次有剩余时生成一个有效期 24 小时的问题，问题未解决且未过期时阻止批准该计划。第一个有效答复触发续接。过期、已答、旧计划或其他任务的问题无法重复消费。答复只更新分析上下文，扩大需求范围需提交新版计划并重新审批。

接管时在控制台确认任务和版本。已排队的工作失效，进行中的执行会收到取消请求。检查尝试记录、远端分支、提交 SHA 和 Draft PR，核实在途发布是否已发生，再从确认的提交继续工作。接管不会回退已推送的内容、复制沙箱未提交文件或向个人 Orca 会话发消息。

## 6. 多节点与故障恢复

按第 1 节在第二台主机使用 `analysis-b` 和独立状态目录启动节点。新分析优先分给 `(执行中 + 排队中) / 容量` 较低的可用节点。续接优先原节点。跨机恢复要求租户、安装、仓库、二进制内容摘要、模型端点、模型、账号配置和策略版本一致。

```sh
bin/agent-node -mode drain -node analysis-a -tenant "$TENANT_ID" \
  -installation "$INSTALLATION_ID" -repo "$REPOSITORY"
bin/agent-node -mode status -tenant "$TENANT_ID" \
  -installation "$INSTALLATION_ID" -repo "$REPOSITORY"
# 确认活跃轮次清零并完成维护后再恢复
bin/agent-node -mode resume -node analysis-a -tenant "$TENANT_ID" \
  -installation "$INSTALLATION_ID" -repo "$REPOSITORY"
```

暂停状态跨进程重启保留，已有执行租约继续有效。节点离线或暂停后，兼容且有空位的节点可以领取其排队工作。运行中失联会将旧轮次记为 `lost`，被转移的排队轮次记为 `obsolete`。恢复仅限创建后 5 分钟内、当前计划最新且未主动停止的只读轮次。新会话用固定计划、基线 SHA、上次结果和本轮指令重建上下文。沿 `parent_session_id` 和 `retry_of` 核对来源。

恢复最多一次，占用一轮预算。旧实例迟到的结果会被拒绝，但模型端可能已计费。超过时限或没有兼容节点时检查 `status`、授权、计划和剩余轮次，再决定是否手动发起分析。编码、推送和创建 PR 不参加这项自动重放。

## 7. 按仓库启用共享编码

先配置现有 Docker 编码适配器、内部网络、工作区卷、模型代理和独立验证配置。使用固定的 `AGENT_ADAPTER_SANDBOX_IMAGE_ID`，镜像的 PATH 内需有 Linux 版 `codex`。Docker 需支持卷子目录挂载。启用工作流、`require_criterion_evidence` 和验证器的 `criterion_report_required`。在适配器部署环境增加以下变量，再重启适配器。

```sh
export AGENT_ADAPTER_SHARED_PATCH_INSTALLATION="$INSTALLATION_ID"
export AGENT_ADAPTER_SHARED_PATCH_REPOSITORY="$REPOSITORY"
export AGENT_ADAPTER_SHARED_PATCH_FILES="src/parser.ts,src/parser.test.ts"
export AGENT_ADAPTER_SHARED_PATCH_CAPACITY=4
```

- 单个适配器限定一个安装和仓库，容量为 1 至 16，默认 4。仅对匹配的 Codex 非 Campaign 任务生效。其他仓库和 Campaign 保留原执行方式。关闭时排空适配器，移除前三个变量并重启。
- 只能选 `AGENT_ADAPTER_ALLOWED_PATHS` 内 1 至 32 个明确的已有源码文件。禁止通配符、隐藏路径和符号链接。单文件最多 64 KiB，合计最多 96 KiB。所列文件内容会发送到配置的模型，部署前核对数据权限和文件范围。
- 共享容器以非 root 身份运行，根文件系统只读，无代码卷、Git 写凭据和模型密钥。每次提案使用临时 Thread，禁止工具调用。适配器核对单次操作标识和文件原文，每个文件最多一次唯一匹配替换。越界、文本不匹配或非法输出会使任务失败。
- 每个任务独立检出。适配器落盘后校验变更，独立断网验证容器仅挂载当前任务的卷子目录。核对测试和验收证据后，推送与创建 Draft PR 仍需有效发布授权。共享的是生成补丁的进程，验证容器和工作区数量仍随并发增长。

## 8. 验证

只在已迁移、可丢弃的 PostgreSQL 测试环境运行。设置 `OPEN_REVIEW_TEST_DATABASE_URL`、`OPEN_REVIEW_TEST_ISOLATED_DATABASE=true`、`OPENREVIEW_TEST_CODEX_BINARY`。若在当前 Orca 会话内验证本机状态，可再设 `OPENREVIEW_TEST_ORCA_STATUS=1`。

```sh
go test -race -count=1 ./internal/agentnode ./internal/store ./internal/api ./internal/agentadapter \
  -run 'Test(SessionQuestions|SessionFailover|PatchRejects|GitHubIssueAgentControl|GitLabIssueQuestion|AgentSession|Observer|InstalledOrcaStatus|InstalledPool|AnalysisRejects|NodeWithPostgres|AgentWorkflowPlansDelivery|AgentPreflightHold)' -v
```

实机测试使用本地 TLS 模型模拟服务，校验四路同时在途、独立中断、同机重启续接、完整任务分析及复核。没有向付费模型发送数据。生产吞吐与模型端兼容性需要在部署环境验收。

验收时让两个候选节点同时接手失联任务，确认仅生成一个子会话且旧实例无法写回。对同一问题并发答复，确认只新增一轮。接管后检查旧版本命令被拒绝。

`TestInstalledSharedPatches` 需要临时 Docker 环境。在可信的 Linux 适配器测试容器中将专用测试卷挂载到 `/workspaces`，设置 `OPENREVIEW_TEST_PATCH_VOLUME`、`OPENREVIEW_TEST_PATCH_NETWORK`、`OPENREVIEW_TEST_PATCH_IMAGE`。此时由镜像提供 Codex，可不设置本地二进制路径。以 `adapter` 为内部网络别名，提供 Docker CLI 和专用测试引擎。运行 `go test -count=1 -v ./internal/agentadapter -run '^TestInstalledSharedPatches$'` 并确认输出为 PASS 且未跳过。两项并发任务修改同名文件，每个验证容器应只看到本任务工作区。测试结束后清理专用网络和卷。不要把 Docker 套接字挂给模型或验证容器。
