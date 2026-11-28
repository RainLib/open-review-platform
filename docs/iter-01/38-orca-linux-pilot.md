# 38 — Orca 原生 Linux 试点

官方 Orca runtime 是 Agent、Run、Task、worktree、复审的唯一协调器。GitHub 和 GitLab 继续持有实际 Issue、PR/MR、CI 与合并状态。「我的任务」只读已有数据，不维护第二个任务库，也不会自动领取或启动 Issue。

本试点独立于现有 Open Review Compose 和 Work Plan。它没有修改或 Fork Orca。

## 在 Docker 启动

```sh
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml up -d --build --wait
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml exec runtime orca-ide status --environment local --json
```

镜像只安装 Orca 官方 1.4.278 Linux server 发行包，构建时核对 amd64/arm64 对应的 SHA-256。服务以非 root 账户运行，独立命名卷保存账户环境、worktree 和 Run，默认不映射端口。不挂载宿主目录、Docker socket 或宿主凭据。把项目所需的 Agent CLI 装进该实例的 PATH，例如用户卷中的 `/home/orca/.local/bin`，按同一归属的执行账户配置登录。项目的 `AGENTS.md`、Skills 和测试跟随 checkout。

要从当前电脑的 Orca 桌面连接，叠加配对配置。以下例子只在宿主回环地址发布端口。

```sh
export ORCA_PILOT_PORT=46768
export ORCA_PILOT_PAIRING_ADDRESS='ws://127.0.0.1:46768/runtime?route=runtime'
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml -f deploy/orca/compose.paired.yml up -d --wait
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml -f deploy/orca/compose.paired.yml logs runtime
```

在客户端 Orca 的 Remote Orca Servers 中添加该配对链接。链接是登录凭据，只提供给有该实例访问权的人。云主机用可信内网地址或隧道，不直接暴露服务端口。多个独立权限主体各用自己的 Compose 项目名、凭据与卷，或者使用经验证的企业隔离机制。Worktree 和侧栏过滤不隔离同一个运行时中的凭据。

## 按项目管理云端配置

把仓库放在 Linux 服务器的期望路径。使用 Orca 原生 `project setup-clone`，或把已经准备好的路径写入 [projects.example.json](../../deploy/orca/projects.example.json) 同格式的清单。

```sh
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml cp ./projects.json runtime:/tmp/projects.json
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml exec runtime orca-register-projects /tmp/projects.json
docker compose -p openreview-orca-linux -f deploy/orca/compose.yml exec runtime orca-ide project setups --environment local --json
```

注册操作是增量且可重复的，同一个项目和路径不会重新创建，也不会自动删除或替换已有绑定。要调整已有配置，使用原生 Project Host Setup 或 `orca project setup-update`。仓库特定的 setup hooks、依赖与项目 Skills 仍在仓库中维护。跨服务器时按 Orca 的原生项目主机设置选择执行节点，不另建调度队列。

## 打开「我的任务」

在有个人 `gh` / `glab` 登录的受信任 Orca 桌面客户端运行：

```sh
orca plugin check deploy/orca/task-inbox
orca plugin dev load deploy/orca/task-inbox
```

Orca 会显示 trusted-worker 的权限和当前指纹。确认目录和权限后，按 CLI 打印的命令用该指纹加载，再用 `orca plugin open local.openreview-task-inbox` 打开面板。Linux 客户端将上述命令的 `orca` 换为 `orca-ide`。插件运行在客户端而非共享 server 上。

- GitHub 和 GitLab 主机默认分别是 `github.com` 与 `gitlab.com`，可改为已通过各自 CLI 登录的企业主机。每次刷新读取当前账号并且只保留确实指派给该账号的开放 Issue，单源显示最近的最多 30 项。不读取团队环境变量中的通用 token，不复制或留存个人凭据。
- 打开时自动读取，可见时每分钟刷新，也可手动刷新。只保存主机和环境选择。不自动发单、回帖、审批或启动 Worker。
- 「云端执行」以已配对的 Orca 环境 ID 或名称读取项目绑定和工作区摘要。没有配对时只读 `local`。每次只读所选环境，完整进度和人工接管仍在原生 Orca 界面。

## 总 Issue 到独立复审

把总 Issue、子 Issue 和 PR/MR 的 URL 用 `orca reference add` 挂到对应 worktree。使用 [openreview-work-planner](../../.agents/skills/openreview-work-planner/SKILL.md) 的 Orca-native mode 生成任务草稿，再由操作者或已授权的 Orca 协调 Agent 在原生 Run 内派发。代码 Worker 负责候选修改。复审 Worker 从 PR/MR 的准确 head SHA 启动在单独 worktree，执行项目评审 Skill，结果回到原平台。实际发布、CI 与合并仍走仓库原有规则。

本试点不自动接入外部 Webhook，不创建统一的公司登录门户，也不改变已有 Work Plan 的发布审批。需要接真实事件时，保留原生 Orca 调度，复用已有且已授权的事件入口。

## 可重复验证

```sh
deploy/orca/smoke.sh
orca plugin test deploy/orca/task-inbox
```

`smoke.sh` 为 Alice、Bob 启动隔离的 Docker 实例。它用真实 Orca 命令登记两仓、重放配置、派发编码与独立 Review、挂上 GitHub PR/GitLab MR 和总单的测试链接，并校验在同一个 Run 内的候选 SHA 与复审 SHA 一致、重启后保留 Run。个人列表测试调用正式面板读取逻辑，但 GitHub/GitLab CLI 响应与 Worker 都是确定性夹具。不会在真实服务开单、发 PR/MR 或调用模型。Linux server 压缩包不包含桌面插件测试渲染器，面板渲染与交互用 Orca 桌面版的原生插件测试工具验收。

另用回环配对配置验证 Orca macOS 客户端通过官方 CLI 路由派发 Linux Worker。这个验证覆盖外部客户端到 Linux runtime，不等于真实多服务器之间的任务迁移。

上游资料：[Orca 1.4.278](https://github.com/stablyai/orca/releases/tag/v1.4.278) · [Remote Orca Servers](https://orca.dev/docs/remote-servers) · [Orchestration](https://orca.dev/docs/cli/orchestration) · [插件作者指南](https://github.com/stablyai/orca/blob/v1.4.278/docs/reference/plugin-authoring.md)
