# 开发者用个人 Orca 终端接管云端任务

使用插件 1.0.4 配对个人设备、打开工作树和查看差异，请先看 [P37–P42 个人客户端](orca-desktop.md)。

需要自动发现仓库变更或参与正在执行的 Orca Worker 时，请使用 [P36 仓库同步与协同编辑](orca-repository-collaboration.md)。

开发期间需要在个人端与 Orca 云端个人工作区之间持续同步时，参见 [P35 双向监听、冲突与停止](orca-live-sync.md)。同步结束后再回传提交。

当前版本的交接改派、个人验收、Thread 配额与故障处置见[任务恢复手册](orca-recovery.md)。

个人终端只需要 Git、`openreview-orca` 和 Open Review 用户身份。已有的「我的任务」插件 [1.0.1](orca-desktop.md) 提供可选桌面入口。团队可先分发 CLI，再按需启用插件。开发者电脑离线时，云端仍由 Orca Run 和 Worker 执行。个人电脑不登记为公共 Worker。

## 两个入口如何配合

```mermaid
sequenceDiagram
    participant D as 开发者
    participant P as Orca 我的任务（选用）
    participant C as 个人终端 CLI
    participant A as Open Review 控制 API
    participant O as 管理员和 Orca 云端
    D->>P: 同步平台待办
    P->>C: personal list
    C->>A: 个人登录、工作区、分页
    A-->>D: 本人相关任务、修订、交接状态
    D->>C: personal request 任务 修订
    C->>A: 生成幂等申请
    A->>O: 等待批准，保留原执行
    O->>A: 批准，取消云端执行，进入核对
    O->>A: 核对停止、分支、发布及恢复点，确认交接
    D->>C: personal show 任务
    A-->>D: ready、核对记录及已知来源提交
    D->>C: 在个人分支执行 personal bind
    C->>A: 交接 ID、工作树指纹、分支和起始 SHA
    D->>C: 提交修改后执行 personal report
    C->>A: 同一工作树的新 SHA
    A-->>O: 运行中心出现待独立验收的个人回执
```

- **平台待办**按 Open Review 用户身份与工作区筛选。取本人发起、申请接管或承担处理、派单及升级责任的任务。只返回当前有效安装，要求活跃的 reviewer、admin 或 owner。完成交接后，已取消的云端任务仍可供接收人查阅。每页最多 50 条。[Bot 连接](bot-connections.md)关联的任务带有 bot_login，已经派发的任务还会返回最近一次 orca_run。
- **原生 Issue**沿用插件原有的 `gh`、`glab` 登录与 Orca 匹配逻辑。它能从所选 Issue 定位已存在的工作树。平台待办与原生指派可能不同。不要用相同昵称推断是同一个人，也不要把打开工作树视为取得写权限。
- **桌面插件**可以在授权后创建、绑定和打开本机工作树，显式启动监听、核对差异或回报提交。不会向现有 Shell 注入命令。以下终端流程也可独立使用。
- 插件清单要求 Orca ≥ 1.4.278，声明 `storage:own` 和 `workspace:read`。它是运行在个人账户下的 trusted-worker，有该主机用户的本地访问能力。启用前应审阅代码与信任提示。远程终端与桌面可能在不同主机上，配置与 Git 工作树均按执行 CLI 的主机计算。不要把个人配置复制到共享 Worker。

## 准备

1. 控制库迁移至 `000168`，使用配套控制 API 和 CLI。从源码构建可执行文件，放入个人终端的 PATH。使用插件时，Orca 宿主也需要能找到该文件。
2. 在个人主目录建立 `~/.config/openreview/personal.json`，设为普通文件，权限 `0600`，父目录建议 `0700`。下面是占位示例，api 指向控制 API 根地址，workspace 使用工作区 slug。

```json
{"api":"https://review.example.invalid","workspace":"my-org"}
```

3. 通过组织已有的个人登录流程提供控制 API 接受的用户 Bearer 令牌。CLI 优先读取私有文件里的可选 `token` 字段，否则读取进程环境 `OPENREVIEW_USER_TOKEN`。避免写进仓库、命令参数或插件设置。桌面进程不一定继承终端环境。CLI 不负责签发或刷新令牌。GitHub、GitLab、Orca 配对凭据和服务账号不能代替用户身份。仅 HTTPS，隔离测试可使用回环 IP 上的 HTTP，无重定向。
4. 在终端运行以下命令。构建时请在本项目源码根目录执行前两行。任务 ID 和修订号取自本次查询结果。

```sh
mkdir -p "$HOME/.local/bin"
go build -trimpath -o "$HOME/.local/bin/openreview-orca" ./cmd/openreview-orca
openreview-orca personal list
openreview-orca personal list 50
openreview-orca personal show "$TASK"
openreview-orca personal request "$TASK" "$REVISION"
```

## 何时能开始编辑

| 状态 | 开发者 | 管理员 |
|---|---|---|
| requested | 等待通知，云端可能仍在写入 | 在 Agent 任务查看接管申请，批准或拒绝 |
| declined | 查看任务状态和处理意见 | 原云端执行继续 |
| reconciling | 暂缓编辑 | 核对 Worker、远程分支、Draft、未完成发布与合并操作，记录实际恢复点并确认 |
| ready | 用 show 核对交接记录，按确认的恢复点准备独立工作树和个人分支 | 在运行中心跟踪个人回执，后续按原审批流程验收 |

```sh
openreview-orca personal show "$TASK"
# 在选定的个人工作树中，修改前执行
openreview-orca personal bind "$TASK"
# 正常开发并在本地创建提交后执行
openreview-orca personal report "$TASK"
```

来源 base_sha 可能为空，也可能早于已核对的恢复点。若核对记录不明确，请管理员复核后再继续。CLI 只校验 origin 主机、仓库路径和具名分支，支持常规 HTTPS、SSH、git@ 形式。自定义 SSH 别名、镜像或 fork 不自动等价。使用类似 `employee/fix-19` 的分支，避开来源分支、执行分支和 `agent/`。每次交接只绑定一个工作树和分支。移动目录、切换分支或在另一主机重建工作树都可能导致回传冲突。

接口为 `POST /v1/tenants/{slug}/personal-orca`。show 使用带任务 ID 的 list。写入检查租户、成员、任务归属与修订。bind 和 report 还要匹配接收人及已确认的交接。绑定和回传只提交工作树指纹、分支名与 40 位提交 SHA，不上传本机路径、补丁或对话。相同回执重复发送只记录一次。未产生新提交时回传会被拒绝。403 时检查成员和安装，409 时刷新状态并核对修订、交接、工作树及 HEAD，422 时检查输入。

个人回执属于本人声明，不能证明提交已推送、继承了正确的基线或已通过测试。report 不推送、不创建 PR/MR、不触发合并。可单独使用 [draft 命令](orca-delivery-center.md)。正常提出变更后仍须按实际远程提交执行独立 Review 与验收。未核实的外部写入由管理员对账。

Bot 接管、待核对交接和基线检查见[连续性手册](orca-continuity.md)。

## 交回云端

停止个人写入并确认最新提交已通过镜像核对。在干净的绑定工作树执行 `openreview-orca personal handback TASK --confirm FULL_SHA`。管理员确认后生成新的待审计划，原任务继续由 Orca 管理。回交自动传输变更源码。明确需要包含未提交修改时，追加 `--include-worktree`。详见[同步范围与限制](orca-worktree-sync.md)。

## 隔离验证

`bash scripts/orca-isolated-console.sh` 使用一次性 HOME、Git 仓库、合成用户和本机 API，覆盖 CLI 与运行中心。预先在本地准备 Go 模块、PostgreSQL 工具、Web 依赖、Playwright 和 Chromium。若 Playwright 在本机其他目录，用 NODE_PATH 指向其 node_modules。可选 ORCA_SHOTS 使用绝对目录。脚本不会安装插件、使用个人配置或启动真实 Orca。
