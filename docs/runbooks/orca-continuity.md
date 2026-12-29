# Orca 从事件到验收的连续性

当前版本的交接改派、个人验收、Thread 配额与故障处置见[任务恢复手册](orca-recovery.md)。

连续性迁移为 `000157_orca_continuity.sql`，当前版本还需要 `000158_orca_recovery.sql`。配置基础连接见 [Bot 接入](bot-connections.md)，申请接管见 [个人终端](orca-personal.md)，告警和调度见 [运行中心](orca-runtime.md)。

```mermaid
flowchart TD
  Git[GitHub 或 GitLab] --> Hook[连接器校验事件]
  Hook --> Queue[本地加密队列]
  Queue --> API[控制 API 核对当前策略与成员]
  API --> Receipt[投递结果及任务或 Review 链接]
  API --> Admission[Issue 快照与计划审批]
  Admission --> Work[消息发布和消费]
  Work --> Run[Orca Run 与原生 Dispatch]
  Run --> Tree[独立工作树]
  Tree -->|可选文本建议| Pool[单 Run 常驻进程与独立 Thread]
  Pool -->|由 Worker 复核| Tree
  Tree --> Check[独立验证与 Draft]
  Run -->|接管| Stop[撤销并核对在途写入]
  Stop --> CLI[个人终端绑定与提交回传]
  CLI --> Compare[核对镜像分支和基线]
  Compare --> Review[代码验收]
  Check --> Review
  Review --> Approval[单独审批与同 SHA 回读]
  Approval --> Merge[独立合并身份]
  Mirror[可信镜像同步] --> Compare
  Mirror --> Skills[按固定提交导入 Skill]
```

## 多仓安装与命令

同一 GitHub 安装可以在同一租户、同一 API 和同一 App 登录名下登记多个仓库。每仓使用独立连接 UUID、通信 key、成员映射、身份记录、策略与 Hook。未授权的仓库不会自动接入。旧式多仓安装需先排空、停用再建立受管连接。GitLab 仍按完整 API 地址和项目 ID 区分。同一 Issue 编号、仓库名和评论号出现在不同实例时，协作命令分别处理。

在 Bot 连接的最近 Webhook 区输入平台投递 ID 或页面摘要即可检索更早记录。按业务结果、重试次数、任务或 Review 链接追踪，HTTP 202 也可能代表已入队或命令被拒绝。连接器只有成功转发到控制端才会产生平台投递历史。本地待发和隔离计数由心跳上报，清空后下一次心跳更新。

- Issue 和 PR/MR 都支持 help、status、cancel。Issue 支持 implement、approve、answer、followup、analyze、takeover。PR/MR 支持 review、retry、explain，受管 Draft 支持 revise。授权取命令开关、对象、成员角色和原有工作流的交集。
- 策略修改立即控制入口，已验证连接在更新订阅期间仍可使用。新增事件需等平台完成订阅。停用和密钥轮换会停止旧代次准入。连接器按既有 Hook ID 和本连接回调路径核对旧地址，新地址登记后再清理旧订阅，失败时保留待处理状态。
- 已映射的管理员发出 `@openreview takeover <任务 UUID> <当前修订>` 后撤销原自动执行。若已有本人或其他开发人员的接管申请，保留原申请人，否则由发起接管的管理员接收。先检查接收人和原 Worker、分支、Draft、发布、合并及凭据操作，再确认交接。仅停机可用 cancel。升级会把没有个人交接的历史已取消接管补为待核对，不自动确认。
- 待发布、发布后未消费、消费后未完成创建、已创建但自动准入超时分别检查。以两分钟为告警阈值。子 Issue 已发布消息长期没消费时可在跨仓编排执行重试。重试增加代次，重新读取已有 Issue 标记，旧代次失效。审批、人工分流和依赖等待保留原有条件。告警确认不代表重试或完成。

## 连接器断网与恢复

为 `bot-connector` 分配独占的持久本地目录，用 `-queue /var/lib/openreview/bot-queue` 指定。连接器首次同步后才拥有接受事件所需的当前代次。目录不可在多个进程间共享。每个连接最多 512 个队列文件，事件正文最大 2 MiB。按最坏情况为每连接预留约 1.5 GiB 并监控磁盘。文件经 AES-GCM 加密，目录仅服务账号可访问。不要把通信 key 放入命令行或队列目录。

1. 先验证回调，再写盘和转发。网络错误、408、409、429、5xx 留存，控制面恢复后按当前有效策略重投。每次成功同步后最多花 10 秒重投。达到容量或无法写盘时返回 503，需从代码平台核对失败投递。
2. 永久拒绝、密钥不匹配或已撤销的代次隔离为 `.failed`。停用前先查看队列，授权撤回不应通过重投恢复。轮换通信 key 前排空。直接迁移密文到其他连接不能恢复投递。
3. 有隔离文件时运行中心告警。按平台记录核对业务是否已经执行，必要时在新的合法授权范围从平台重新投递。确认结果后由运维归档原隔离文件至队列以外的私有目录。恢复不保证按到达顺序，应用按实例、投递 ID、评论及 Issue 修订去重和判旧。
4. 内网连接器只管理平台订阅与事件。读仓、回写及执行节点仍应能访问目标实例。

## 独立合并 Worker

专用进程将 `OPEN_REVIEW_BOT_MERGE_IDENTITIES` 指向独立的 0600 身份文件，格式同 Bot 身份数组。连接 UUID、租户、实例和仓库必须精确匹配。GitHub 使用另一个发布 App 的登录名、安装 ID、App ID 和私钥。GitLab 使用同一项目的另一个项目 Bot。普通 Review 身份不能代替合并身份。只把文件挂给合并进程。新增或移除连接后重启该进程以更新领取范围。

旧式 App/OAuth Worker 与专用 Worker 分开领取。沿用可信 API、项目 ID、平台版本、预览与审批、分支保护和 SHA 回读要求。各平台写开关默认关闭。配置凭据不会打开写开关。先运行只读预览，结果不明确时保留人工复核。

## Skill 同步和个人回执核对

在具备完整 Git 传输工具的专用主机运行 `orca-mirror`。控制 API 只读挂载同一个 `OPEN_REVIEW_SKILL_MIRRORS` 绝对目录。以下为 0600 的配置样例。

```json
[{"tenant":"00000000-0000-4000-8000-000000000001","provider":"gitlab","api_base_url":"https://git.example.invalid/sub/api/v4","repository":"team/service","credential_helper":"/opt/review/bin/git-credentials"}]
```

```sh
orca-mirror -config /run/openreview/mirrors.json -interval 10m -verify-personal
```

远端地址根据可信配置推导，只允许 HTTPS。私有仓库使用仅可读的 Git 凭据助手。同步使用独立裸仓库中的 refs/openreview 命名空间。不要直接复用开发人员的工作树。省略 interval 时只运行一轮。省略 verify-personal 时无需数据库。显式本地模式 `-local-only` 使用配置中的绝对路径 local，禁止与个人回执核对模式共用。新镜像不会替换已发布 Skill，仍需按提交 SHA 导入、审批和绑定。

核对进程使用控制库读取最新个人报告。若远端分支与提交匹配且存在“来源基线 → 绑定提交 → 回传提交”的祖先关系，记录 matched。分支移动、祖先不符、基线缺失分别记录 head_mismatch、base_mismatch、base_unknown。同步失败不会刷新核对时间。结果仅对上次已核对的镜像快照有效，代码质量、CI 和合并仍由独立流程判断。

## 受管编码的 Thread 模式

为每个需要并行建议的 Codex Run 在可信环境启动一个独立常驻进程。只提供专用 Unix 套接字给相同授权域的 Worker，使用可信目录和受限账户。不要向 Worker 暴露交换目录、模型密钥、合并凭据或其他 Run 的套接字。远程节点需要部署方提供对应的私有套接字转接。进程读取 `ORCA_THREAD_MODEL_API` 和 `ORCA_THREAD_MODEL_KEY`，模型名称取自固定路由。

```sh
orca-threads serve -exchange /srv/review/exchange -route /run/review/fleet.json -node east \
  -codex /opt/review/bin/codex -capacity 4 -files src/retry.go,src/status.go
```

单节点配置省略 node。桥接服务启动参数加 `-thread-proposals` 后，原生 Worker 的任务说明会包含调用方法。工作树中使用 `orca-threads propose -attempt "$ATTEMPT" -base "$BASE" -files src/retry.go`。默认套接字为 `/run/openreview/proposals.sock`。默认只编辑白名单已有文件，新增文件需[双端授权](orca-cloud-return.md)，每条活跃 Dispatch 最多一个建议 Thread，容量为 1 至 16。暂停、过期、已结算或未确认派发不能取得新建议。进程退出后由服务管理器重启，并清理确认已无监听的旧套接字。

服务记录 proposal-thread.json 和 proposal-turn.json，含尝试、Run、Dispatch、Thread 和 Turn。常驻进程只能提供文本修改建议，由原 Worker 审阅和应用。独立工作树、验证、推送和 Draft 的租约不共享。原生 Worker 仍由 Orca 启动。本地并发测试验证两个模拟 Dispatch 同时使用一个 stdio 进程，未测真实模型吞吐或进程节省比例。

## 版本与回退

部署前停止新准入并排空，备份数据库、队列及私有配置，再应用 000158，配套升级 Worker、控制服务和 Web。旧版本不了解新配额及共享安装关系，不应直接恢复旧写进程。故障时暂停写入和派发，保留现有数据库和已发布记录，在单独数据库恢复升级前备份，核对备份时点之后的操作及平台回执，再决定切回。避免直接回放所有写请求。

复验用 [本地验收材料](../../output/orca-management/p0-p22-local/README.md)。历史检查以每八个提交为一组，在六个组末版本运行定向测试。升级脚本单独校验历史数据库恢复后的服务构建和读写行为。
