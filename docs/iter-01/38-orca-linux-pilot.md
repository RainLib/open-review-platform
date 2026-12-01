# 38 — Orca 原生 Linux 试点

官方 Orca runtime 是 Agent、Run、Task、worktree、复审的唯一协调器。GitHub 和 GitLab 继续持有实际 Issue、PR/MR、CI 与合并状态。「我的任务」只读已有数据，不维护第二个任务库，也不会自动领取或启动 Issue。

本试点独立于现有 Open Review Compose 和 Work Plan。它没有修改或 Fork Orca。

要从审批后的计划自动进入这个执行端，使用 [Orca 托管 Work Plan](39-orca-governed-work-plans.md)。Open Review 的审批和实际发布仍然独立于 Orca。

## 在 Docker 启动

```sh
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml up -d --build --wait
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-ide status --environment local --json
```

镜像使用 Orca 官方 1.4.278 Linux server。构建阶段自动下载 Codex CLI 0.165.0、Claude Code 2.1.330、GitHub CLI 2.106.0 和 GitLab CLI 1.133.0，按 [版本锁](../../deploy/orca/cli-tools.lock.json) 核对 amd64/arm64 发行包的 SHA-256。运行时不会临时下载这些 CLI。服务以非 root 账户运行，独立命名卷保存账户环境、worktree 和 Run，默认不映射端口，也不挂载宿主目录、Docker socket 或宿主凭据。项目的 `AGENTS.md`、Skills 和测试跟随 checkout。

要从当前电脑的 Orca 桌面连接，叠加配对配置。以下例子只在宿主回环地址发布端口。

```sh
export ORCA_PILOT_PORT=46769
export ORCA_PILOT_PAIRING_ADDRESS='ws://127.0.0.1:46769/runtime?route=runtime'
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml -f deploy/orca/compose.paired.yml up -d --wait
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml -f deploy/orca/compose.paired.yml logs runtime
```

在客户端 Orca 的 Remote Orca Servers 中添加该配对链接。链接是登录凭据，只提供给有该实例访问权的人。云主机用可信内网地址或隧道，不直接暴露服务端口。多个独立权限主体各用自己的 Compose 项目名、凭据与卷，或者使用经验证的企业隔离机制。Worktree 和侧栏过滤不隔离同一个运行时中的凭据。

## 配置执行账号与凭据

容器启动时检查工具是否已安装。没有登录也能启动 Orca，方便先配对和配置。Agent 登录在执行端交给 Orca 原生托管，权限沿用执行宿主的 Orca 和 Agent 设置。预检不会授权、改写 Agent 权限或关闭沙箱。

```sh
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-ide account add --agent codex
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-ide account add --agent claude
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-ide account list --agent codex --json
```

只登录所需 Agent。如果需要切换有多个登录的同类 Agent，用 `orca-ide account select --agent codex --account ACCOUNT_ID` 选择该执行端后续启动所用的账号。也可以保留 Orca 的 `system` 选择，使用该容器中 CLI 自己的登录。不需要把模型 API 密钥写入 Compose 或项目配置。

GitHub/GitLab 可以使用执行端 CLI 自身的登录，也可以按需启用相应的文件挂载。下面示例同时配置两边，只有一边时只使用对应的 overlay 及登录命令。企业实例将 `github.com` / `gitlab.com` 换为目标主机。

```sh
export ORCA_GITHUB_TOKEN_FILE=/secure/path/github-token
export ORCA_GITLAB_TOKEN_FILE=/secure/path/gitlab-token
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml \
  -f deploy/orca/compose.github-token.yml -f deploy/orca/compose.gitlab-token.yml up -d --wait
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec -T runtime \
  orca-provider-login github github.com
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec -T runtime \
  orca-provider-login gitlab gitlab.com
```

如果实例已配对，重建容器时保留 `compose.paired.yml`。环境变量填写的是文件路径，不是令牌。文件只应对执行账户（容器 UID `10001`）和管理员可读。Linux 上使用文件来源的 Compose secrets 时，在宿主机设置这个读取权限。`orca-provider-login` 把文件通过标准输入交给官方 CLI，后者把登录保存在该实例的私有卷中。成功后可移除 overlay 并重新 `up` 卸载文件，卷内登录仍然有效。令牌不用进入镜像、日志或参数。令牌类型和已有权限需满足对应 CLI 的登录要求，预检不会扩大授权。

## 派发前检查

```sh
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec -T runtime \
  orca-preflight status --agent codex --github-host github.com --gitlab-host gitlab.com
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec -T runtime \
  orca-preflight status --require-codex-sandbox
```

Agent 检查读取 Orca 选中的本地账户，或检查系统 CLI 的本地登录状态，不验证模型会话和额度。GitHub/GitLab 只检查显式传入的主机，用只读身份 API 验证当前登录，不证明有目标仓库的读写权限。Git clone/push 的 HTTPS 或 SSH 凭据仍由项目在执行端配置。`--require-codex-sandbox` 只用 `/bin/true` 验证 Codex 能否启动 Linux 沙箱，不调用模型。

### 在隔离 Docker 试点中启用 Codex 沙箱

本机 Docker 29.9.2 的默认 seccomp 拒绝 Bubblewrap 所需的命名空间调用。可以改用通过预检的原生 Linux 执行端，或为**独立试点实例**启用下面的覆盖配置。不用关闭 Codex 沙箱、授予 Docker 特权或改宿主机全局策略。

```sh
export ORCA_CODEX_SECCOMP_PROFILE="$(mktemp)"
sh deploy/orca/prepare-codex-seccomp.sh > "$ORCA_CODEX_SECCOMP_PROFILE"
docker compose -p openreview-orca-sandbox \
  -f deploy/orca/compose.yml -f deploy/orca/compose.codex-sandbox.yml \
  up -d --build --wait
docker compose -p openreview-orca-sandbox \
  -f deploy/orca/compose.yml -f deploy/orca/compose.codex-sandbox.yml \
  exec -T runtime orca-preflight status --require-codex-sandbox
sh deploy/orca/verify-codex-sandbox.sh openreview-orca-sandbox-runtime
```

生成器以固定 SHA-256 校验 [Docker Engine 29.9.2 的 Moby seccomp 基线](https://github.com/moby/profiles/blob/seccomp/v0.2.4/seccomp/default.json)，只增加当前 Bubblewrap 的命名空间形状和私有根目录挂载调用。覆盖配置在外层容器丢弃全部 capabilities，并启用 `no-new-privileges`。Orca 在真实探针通过前不启动，不要求先有模型登录。验证脚本在无网络、无令牌的容器中确认实际 Codex 可以写工作树、不能写工作树外的目录，同时可读取固定提交的只读 `../proto`，错误版本被拒绝。换 Docker 基线、CLI 或架构后应在目标执行端重跑验证，不用该覆盖替代生产执行端的隔离配置。配对时可继续叠加 `compose.paired.yml`，使用独立端口和私有状态卷。

### 派发 Worker

Run 和协调终端已在同一执行端时，可以使用预检入口派发。只列出该任务需要的 Provider，要求 Codex 沙箱时在 `--` 前加 `--require-codex-sandbox`。

```sh
orca-preflight worker-start --agent codex --github-host github.com -- \
  --run "$ORCA_RUN" --from "$ORCA_TERMINAL" --task "$ORCA_TASK" --worktree current --json
```

检查不通过时不派发。通过后原样转给同机原生 `orca-ide orchestration worker-start`。这个入口是可选的派发预检，不拦截客户端直接发出的原生 Orca 命令，也不调度其他主机。直接远程派发前可在目标执行端单独运行 `status`。

## 按项目管理云端配置

把仓库放在 Linux 服务器的期望路径。使用 Orca 原生 `project setup-clone`，或把已经准备好的路径写入 [projects.example.json](../../deploy/orca/projects.example.json) 同格式的清单。

```sh
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml cp ./projects.json runtime:/tmp/projects.json
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-register-projects /tmp/projects.json
docker compose -p openreview-orca-toolchain -f deploy/orca/compose.yml exec runtime orca-ide project setups --environment local --json
```

项目 ID 必须与 Orca 从仓库远端解析出的 ID 一致。GitHub 使用小写的 `github:owner/repo`，与产品连接中展示的组织或用户名大小写无关。注册操作是增量且可重复的，同一个项目和路径不会重新创建，也不会自动删除或替换已有绑定。要调整已有配置，使用原生 Project Host Setup 或 `orca project setup-update`。仓库特定的 setup hooks、依赖与项目 Skills 仍在仓库中维护。跨服务器时按 Orca 的原生项目主机设置选择执行节点，不另建调度队列。

## 打开「我的任务」

在有个人 `gh` / `glab` 登录的受信任 Orca 桌面客户端运行：

```sh
orca plugin check deploy/orca/task-inbox
orca plugin install deploy/orca/task-inbox --environment local
```

Orca 会显示本地发布者、版本、trusted-worker 的权限和该版本的指纹。员工确认权限后，使用 CLI 打印的带指纹命令安装，再用 `orca plugin open local.openreview-task-inbox --environment local` 打开桌面右侧的面板。安装方式固定当前内容；插件开发者调试时可用 `orca plugin dev load` 监听源码变化。个人插件运行在员工桌面，Linux Server 通过已配对环境提供工作区。

- GitHub 和 GitLab 主机默认分别是 `github.com` 与 `gitlab.com`，可改为已通过各自 CLI 登录的企业主机。每次刷新读取当前账号并且只保留确实指派给该账号的开放 Issue，单源显示最近的最多 30 项。不读取团队环境变量中的通用 token，不复制或留存个人凭据。
- 打开时自动读取，可见时每分钟刷新，也可手动刷新。选择 Issue 后才按它的完整原生 URL 查询关联 worktree。选择本机 `local` 或已配对的 Orca 环境，有多个匹配时由员工选择。没有匹配时，先在计划卡片或 Agent 任务中核对派发进度。
- 点击打开工作区前，插件复核当前登录、Issue 指派和执行端的精确关联。变更账号、改派、环境离线或结果过期时，面板提示重新读取。原生回执反映目标执行端的处理结果。启动编码、审批和发布各有独立入口。
- 「管理 · 环境总览」由使用者主动展开，读取所选环境的项目与工作区，供拥有该环境访问权的人查看。员工个人列表按 Provider 原生指派读取。面板只保存主机和环境选择。[企业试点入口与看板](41-employee-orca-workflow.md)

## 总 Issue 到独立复审

把总 Issue、子 Issue 和 PR/MR 的 URL 用 `orca reference add` 挂到对应 worktree。使用 [openreview-work-planner](../../.agents/skills/openreview-work-planner/SKILL.md) 的 Orca-native mode 生成任务草稿，再由操作者或已授权的 Orca 协调 Agent 在原生 Run 内派发。代码 Worker 负责候选修改。复审 Worker 从 PR/MR 的准确 head SHA 启动在单独 worktree，执行项目评审 Skill，结果回到原平台。实际发布、CI 与合并仍走仓库原有规则。

本试点不自动接入外部 Webhook，不创建统一的公司登录门户，也不改变已有 Work Plan 的发布审批。需要接真实事件时，保留原生 Orca 调度，复用已有且已授权的事件入口。

## 可重复验证

```sh
deploy/orca/smoke.sh
orca plugin test deploy/orca/task-inbox
```

`smoke.sh` 为 Alice、Bob 启动隔离的 Docker 实例。它验证无登录不派发、两边的挂载令牌通过标准输入登录、可选沙箱检查按结果放行或阻断。随后用真实 Orca 命令登记两仓、重放配置、派发编码与独立 Review、挂上 GitHub PR/GitLab MR 和总单的测试链接，并校验在同一个 Run 内的候选 SHA 与复审 SHA 一致、重启后保留 Run。个人列表测试调用正式面板读取逻辑。用于登录、沙箱分支、Provider API 和编码复审的响应是确定性夹具。不会在真实服务开单、发 PR/MR 或调用模型。Linux server 压缩包不包含桌面插件测试渲染器，面板渲染与交互用 Orca 桌面版的原生插件测试工具验收。

另用回环配对配置验证 Orca macOS 客户端通过官方 CLI 路由派发 Linux Worker。这个验证覆盖外部客户端到 Linux runtime，不等于真实多服务器之间的任务迁移。

上游资料包括 [Orca 1.4.278](https://github.com/stablyai/orca/releases/tag/v1.4.278)、[Remote Orca Servers](https://orca.dev/docs/remote-servers)、[Orchestration](https://orca.dev/docs/cli/orchestration) 和 [插件作者指南](https://github.com/stablyai/orca/blob/v1.4.278/docs/reference/plugin-authoring.md)。令牌登录参考 [GitHub CLI](https://cli.github.com/manual/gh_auth_login) · [GitLab CLI](https://docs.gitlab.com/cli/auth/login/) · [Docker Compose Secrets](https://docs.docker.com/compose/how-tos/use-secrets/)。
