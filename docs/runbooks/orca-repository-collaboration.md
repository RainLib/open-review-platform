# P36 · 仓库自动同步与 Orca Worker 协同编辑

开发者有两种仓库级入口。已经接管的任务可在两个个人工作区之间同步。需要边运行边协作时，在已获批的 Worker 上加入协同，保留原有 Run、Dispatch、审批和验证流程。两种方式都由用户明确启用。只希望传输几个文件时继续使用 [P35 文件清单](orca-live-sync.md)。

## 选择入口

| 使用场景 | 个人端 | 另一端 |
|---|---|---|
| 已接管，交接为 ready，已绑定 | `openreview-orca personal watch TASK --repo` | 本人的 Orca 云端个人工作区运行 `openreview-orca personal watch TASK --repo --side cloud --session SESSION` |
| Issue 已批准且处于 executing，节点开放协同 | `openreview-orca personal watch TASK --repo --worker` | 由受信桥接进程自动发现对应 Worker，无需在 Worker 内登录个人账号 |
| 只在指定文件之间同步 | `openreview-orca personal watch TASK --files a.go,b.ts` | 同一文件清单和会话 UUID，按 P35 接入 |

TASK 和 SESSION 分别替换为任务 UUID 与同步会话 UUID。输入 `openreview-orca personal show TASK` 核对仓库、`base_sha`、`worker_available`、`worker_attempt` 和 `live_session`。任务插件 0.8.0 提供提示。插件不自动执行会传输文件的命令。

## 开发者操作

1. 用[个人身份](orca-personal.md)登录，从干净的独立 Git 工作树开始。核对 origin 指向原任务的托管实例和仓库。运行 `git status --short`，确认允许同步所有符合下方规则的变更，含新文件。首次启动即上传。未保存到磁盘的内容不参与同步。
2. 已接管时，本地使用绑定分支与最近绑定或回传的 HEAD。云端在该仓库的另一个私人副本上从任务的冻结基线建立独立分支。两端分别登录同一工作区和身份。不能复用自动执行分支、基线分支或同一个工作树。
3. 与运行中 Worker 合作时，确认 `worker_available=true`。在开发者自己的副本中从完整 BASE_SHA 建立专用分支，例如 `git switch -c collab/issue-19 BASE_SHA`，再用表中第二项加入。保留 HEAD 和分支，在工作树中保存修改。此时无需申请个人接管。不要把开发者令牌、控制数据库配置或其他服务身份复制进 Worker。
4. 个人端默认每 750 ms 检测磁盘保存，可设 `--interval 250ms` 到 `10s`。桥接端沿用约 2 秒的状态检查周期。两端分别重读稳定内容。网络往返、Git 扫描和节点负载都会增加延迟。
5. 在运行中心 → 交接与验收查看工作区、任务号、开发者、Run、节点、版本、变更数、冲突数和联系时间。页面只展示状态。CLI 中 `live_converged=true` 表示最近两份已确认的内容一致。请同时检查心跳时间。
6. 结束时先暂停编辑，核对两端最近已同步且冲突为零，再在个人工作树运行 `openreview-orca personal watch-stop TASK --session SESSION`。个人双端模式保持云端监听在线，双方按新确认号重新扫描并核对版本与摘要。提交后恢复和放弃见[双端同步](orca-live-sync.md)。Worker 协同模式会复核本地磁盘摘要和版本。保留原任务，后续验证、发布和人工验收沿用既有流程。已接管模式仍需按 [P34 回交](orca-worktree-sync.md) 完成正式交付。

## 冲突和中断

不同路径的修改可以并行传播。同一路径两端都改动且内容不同，会保留两份文件并打印冲突摘要，其他文件可继续同步。不会自动拼接同一个文件内的不同修改。

- 在可信的个人终端执行 `openreview-orca personal watch-review TASK --conflict DIGEST` 核对该冲突的两份内容。此命令会输出源码，避免在共享终端、录屏或日志采集环境中使用。返回的 at_base 表示对应原提交的文件或原本不存在，deleted 表示明确删除。冲突解除后旧摘要无法重新查看文件。
- 保留需要的副本后，在当前监听进程按 Ctrl+C 暂停。重启时使用原参数、相同 `--session SESSION`，追加 `--resolve-local DIGEST` 保留此端，或 `--resolve-remote DIGEST` 接受对端。也可手动合并，内容变化后重新核对新的摘要。决定只针对该会话、路径和当时的两份内容。
- 临时离线时监听端退避重试，恢复后以磁盘为准重新比对。Ctrl+C 仅暂停本端。重启使用同一会话 UUID、分支和工作树。登录或任务修订失效时需重新确认权限。
- Worker 已完成后，桥接端冻结工作树写入。若个人端有新修改，要么先备份再还原到 Worker 的最终内容，要么明确中止本次候选交付。运行 `openreview-orca personal watch-abort TASK --session SESSION` 会删除协同会话并阻断本次候选，触发原有失败和撤销流程。磁盘文件不会自动回滚。仅在明确放弃该次交付时使用。

## 同步范围

Git 提交提供共同的基线，未变文件由两端现有检出提供。自动发现相对基线的已提交、暂存和未暂存变化，以及未忽略的新文件。传输磁盘内容或删除标记，重命名按旧文件删除和新文件创建处理。恢复原版时从本地 Git 对象重建。不会同步 Git 历史、索引状态、文件权限、用户环境和编辑器未保存内容。

仓库模式适用于常规文本源码、文档和部分项目配置。实际范围见 [RepoPath 和 ValidRepoFiles](../../internal/worktreesync/repository.go)。默认排除隐藏路径、常见构建及依赖目录、凭据相关文件名、指令文件和不支持的格式。阻止二进制、可执行文件、符号链接、未合并索引、稀疏检出和已知密钥格式。检测无法覆盖所有敏感信息。同步前检查配置和新文件，尽量使用专用工作树。

每端相对基线最多 4096 个变更路径、合计 8 MiB、单文件 1 MiB。控制面按完整差异集合核对，正常空闲的个人轮询只发送版本。提交本身的大小不计入变更额度。超限时停止该次传输，不截断后继续。Worker 候选沿用原有补丁体积及审查限制。最终补丁须在支持范围内，含所有拟交付的新文件。

## 节点接入与交付边界

先顺序迁移控制库至 [000164](../../migrations/000164_orca_repo_collaboration.sql)，更新控制 API、CLI、运行中心和桥接进程。在部署方明确授权协作的专用节点，给原有 `openreview-orca serve` 命令加上 `--collaborate`。桥接进程读取受管 CONTROL_DATABASE_URL。仅支持本机原生 Worker，要求 `--mount` 指向可信、可写、规范化的路由 worktree_root，且能在该路径直接访问完整 Git 工作树。禁止将控制库身份传入 Worker、开发者终端或仓库文件。保留只读挂载的节点、远程收集模式和无完整 Git 对象的镜像不适用。此选项默认关闭。

```mermaid
sequenceDiagram
    participant D as 开发者个人 CLI
    participant C as 个人 API 和控制库
    participant B as 受信 Orca 桥接进程
    participant W as 自动 Worker 工作树
    participant V as 原有候选验证流程
    B->>W: 已获批的 Run 与 Dispatch
    B->>C: 核验节点、仓库、任务、租约并报告心跳
    D->>C: 主动加入当前执行尝试
    loop 双方保存
        D->>C: 个人端版本和相对基线的变化
        B->>W: 读取磁盘并再次检查稳定性
        B->>C: 当前 Worker 版本和变化
        C-->>D: 待下载、恢复原版或冲突摘要
        C-->>B: 核对版本后返回待应用文件
        B->>W: 重读磁盘，仍匹配才更新
    end
    W-->>B: 完成并导出候选补丁
    B->>C: 冻结新加入和 Worker 写入
    D->>C: 确认本地摘要、版本和收敛状态
    B->>B: 临时索引核对候选补丁和工作树
    B->>V: 原始候选，继续独立验证和发布门禁
```

- 个人 API 只允许仍在工作区且具备操作权限的任务发起人或当前指派人加入。仅允许同一个执行尝试同时存在一位开发者。新加入需要最近 15 秒内的桥接心跳。Worker 数据通道限定于受信桥接进程，不对个人 API 开放。
- 启动前后核对受管票据、Run、原生任务、Dispatch、安装、节点、仓库、工作树、HEAD 和任务版本。活跃会话在数据库保留双方最新变更和上次确认摘要。冲突不会阻断无关路径更新。临时断线保留会话。明确停止、中止或执行尝试结束会清理同步内容，数据库备份按部署方策略管理。
- 交付时先冻结新加入。只有原生 Worker 成功、已退出协同且候选内容与工作树变更一致才进入原有验收。若在 Worker 完成后才停止协同，还会核对最后共同确认的摘要。提前正常停止则由 Worker 独立继续执行。候选不符时保留本地证据，按原有节点核对及恢复流程处理。
- 关闭新功能前先停止或中止所有协同会话，等待在途执行结清。已启用协同的在途票据带有桥接标记，不能通过切换为普通桥接进程继续交付。回退二进制不回退数据库。

## 隔离复验

`bash scripts/orca-isolated-watch.sh` 在临时 PostgreSQL、合成身份和独立 Git 工作树内验证三种 CLI 路径。Worker 场景运行实际桥接、队列、个人 CLI 和回环 API，以本地程序替代原生 Orca 命令。覆盖错误节点、双向编辑、同文件冲突、按摘要核对、拒绝未同步的最后一次保存、候选冻结和补丁比对。

`bash scripts/orca-isolated-operations.sh` 验证过期心跳、身份失效、错误 Dispatch、中止、过期摘要和执行结束清理。`bash scripts/orca-isolated-console.sh` 验证桌面和手机端协同状态，并回归个人交接、归档与云端回交。真实主机、模型输出、跨机链路及长期负载仍需另行验证。
