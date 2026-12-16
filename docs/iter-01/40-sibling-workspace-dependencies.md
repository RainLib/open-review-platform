# 40 — `../proto` 等同级仓库依赖

一个任务只有一个可写交付仓。外部契约、Schema 或构建输入可作为同级只读目录，供编码、独立验证和复审使用，不成为子 Issue、分支或 PR/MR。

```text
任务工作区父目录/
  checkout/    # 唯一可写 Git checkout（Orca 下是原生工作树名）
  proto/       # 固定提交的只读源文件，无 .git
  schemas/     # 可选的另一个依赖
```

## 准备固定提交快照

在有该依赖仓读权限的可信宿主上构建并运行 CLI。支持 HTTPS、SSH 或已授权本地 Git 仓/镜像，不接受带密码或 Token 的 URL。远程源拉取指定的完整提交，不跟随移动的分支；如果实例不允许直接 fetch SHA，用授权的本地镜像先同步该提交。快照只发布普通文件和目录，重复准备同一个提交可复用，不覆盖已有不同提交的路径。

```sh
go build -o /tmp/openreview-orca ./cmd/openreview-orca
/tmp/openreview-orca snapshot-dependency \
  --source ssh://git@gitlab.example.com/team/proto.git \
  --commit "$PROTO_SHA" --out "/srv/openreview/dependencies/proto-$PROTO_SHA"
```

父目录须先由部署方创建。快照包含提交标记 `.openreview-dependency`。快照不含 Git 元数据，也不递归拉取 Git submodule。读取凭据不传入 Agent、任务说明或验证容器。新增项目时记录真实来源路径和必需接口，Planner 只引用这些项目约束，不从 Issue 文本指定下载地址或版本。

## 独立执行器与固定验证器

在匹配目标仓库的现有 verification profile 增加 `workspace_dependencies`。每项填写直接同级目录名、完整提交和 Adapter 内所见的绝对快照路径。下面是该字段的片段，不替换原有验证镜像、argv 或超时设置。

```json
{
  "workspace_dependencies": [
    {
      "directory": "proto",
      "commit_sha": "0123456789abcdef0123456789abcdef01234567",
      "snapshot_path": "/run/openreview/dependencies/proto-0123456789abcdef0123456789abcdef01234567"
    }
  ]
}
```

使用 `docker-compose.agent-dependencies.yml` 将 `AGENT_ADAPTER_DEPENDENCY_SNAPSHOTS_HOST_PATH` 以只读方式绑定到 Adapter 的 `/run/openreview/dependencies`。必须先创建实际快照并配置既有固定 Docker 验证器。Adapter 在每次执行的隔离目录里准备这些依赖，另把目标仓放在 `checkout/`。编码和验证使用同一路径。绑定不符时不执行编码，也不发布。依赖提交和目录会出现在新的 Draft 验证证据中，快照的宿主路径不会写入 Draft。

## Orca 原生工作树

在执行端给目标项目选择自己的工作树目录，并按 Orca 的实际布局找到工作树父目录。例如当前 Linux 镜像的 `api` 工作树为 `/home/orca/orca/workspaces/api/<attempt>`，则将快照只读挂载到 `/home/orca/orca/workspaces/api/proto`。目录以目标机实际的 `orca-ide worktree list` 为准，不用代理宿主当前目录推断。执行账户需能在目标父目录创建工作树。Compose 可用 `deploy/orca/compose.workspace-dependency.yml`（源为 `ORCA_WORKSPACE_DEPENDENCY_HOST_PATH`、目标为 `ORCA_WORKSPACE_DEPENDENCY_CONTAINER_PATH`），多个依赖可在操作方的 overlay 中声明多个只读 bind。

同一 Orca 项目并行的任务共享同一个只读快照。不同项目可各用不同固定提交。升级时准备新快照和工作树目录，或等该项目的任务结束后按配置切换；不要就地改写运行中任务使用的目录。Adapter 和 Orca 要配置同一提交。

受控桥接先用 Orca 建立目标 Git worktree，再在该环境检查每个 `../目录` 有独立只读挂载且提交标记匹配，检查成功才在这个 worktree 启动编码 Worker。缺失、可写和版本不符都会被拒绝。依赖配置要求桥接直接选中 Run 所在的 Linux Orca 环境。人工启动复审时使用同一项目的工作树布局，可在按当前 Draft SHA 建出的 worktree 先运行：
`orca-check-workspace-dependencies proto "$PROTO_SHA"`，随后在已存在的准确 worktree 内派发独立复审。

若任务需要**修改** Proto，拆成 Proto 自身的独立交付任务。验收该变更后再由配置方更新消费项目的快照版本，不把已有只读目录当成第二个输出仓。
