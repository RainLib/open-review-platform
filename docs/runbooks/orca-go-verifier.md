# Orca 单包与多包 Go 编码验证

适用于一个已批准的仓库、一个冻结的提交和同一 Go 模块中的一个 `./cmd/<名称>` 主命令及其配套包。服务端发布包在 `go-verifier/` 中提供构建和复验工具。个人桌面包不携带构建工具。启用前仍须按 [Orca 交付手册](orca-delivery.md) 核对路由、审批和沙箱。

## 准备验证任务

运维人员在检出目录之外的私有目录准备 task.json。示例中的仓库、提交、文件和条件均须替换，路径按字节排序。验收条件必须与冻结计划及必选技能最终生成的条件逐项一致。

```json
{
  "repository": "team/tools",
  "base": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "package": "./cmd/report",
  "files": ["cmd/report/main.go", "cmd/report/main_test.go"],
  "criterion": ["编译成功，格式、go vet 和 Go 回归测试通过"]
}
```

最后一条条件由内置检查提供。其他条件需要通过 `--oracle /private/checks/oracle.go` 提供已审核的独立行为测试，每项产生一个结果。检查器与驱动一起编译进固定镜像，只接受运维人员维护的代码。禁止使用提交者、Issue 或 Worker 提供的命令和检查器。下面的示例可以为最后一条之前的「空输入被拒绝」提供证据。

```go
package main

import "os/exec"

func (h Harness) oracle(scratch string) []Outcome {
    out, err := h.run(h.Tool, "--input", "")
    failure, ok := err.(*exec.ExitError)
    rejected := ok && failure.ExitCode() == 2 && len(out) == 0
    return []Outcome{{Pass: rejected, Note: "empty input must exit 2 without stdout"}}
}
```

`h.Tool` 是候选程序，`/opt/control` 是基线程序。命令执行目录为离线模块，标准输出有大小限制，标准错误不进入平台证据。证据应简短且不含配置内容。默认模板仅处理常规 Go 源文件和测试文件，每份改动的测试文件至少要有一个真正运行并通过的顶层测试。文件删除、重命名、跨模块工作区依赖及本地 replace 仍需单独的验证方案。

## 多包和模块依赖

单包任务可以沿用原配置。使用 `additional_packages` 添加最多 15 个明确的包路径，位于 `cmd/`、`internal/` 或 `pkg/` 下。按字节排序，不能重复或使用通配符。主命令和每个配套包都需要至少一个改动的测试文件。各包分别执行构建、格式检查、go vet 和 go test。只有测试文件的配套包用 `go test -c` 编译。跨包同名测试不能替代当前包的测试。同一包的内部和外部测试如果重名，验证器无法从 Go 输出判断通过的是哪一项，该名称不计入执行证据。每个改动的 Go 源文件和测试文件都必须参与当前平台的构建。受构建标签或文件名后缀排除的改动不会获准通过。

所有包和行为检查共享 270 秒执行预算，单包 `go test` 仍限时 80 秒。容器总时限为 300 秒，留出启动、退出和结果收集的时间。共享预算耗尽、准备源文件或缓存失败时，验证器以状态码 2 退出，不生成基线证据。基线只运行已有包的原始测试和独立行为检查。只有行为条件失败或已有测试实际失败，且验证器以状态码 1 退出，才算复现问题。缺少候选提交将新增的文件不计为失败证据。任务较大时应拆分验证范围。

```json
{
  "repository": "team/tools",
  "base": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "package": "./cmd/report",
  "additional_packages": ["./internal/format"],
  "files": ["cmd/report/main.go", "cmd/report/main_test.go", "go.mod", "go.sum", "internal/format/format.go", "internal/format/format_test.go"],
  "criterion": ["全部包编译、格式、静态检查和测试通过，依赖与审核清单一致"]
}
```

有依赖变更时，在工作树外准备私有目录。只放拟变更的根级 `go.mod` 和/或 `go.sum`，名称须逐项列在 `files` 中。核对模块版本、校验和、替换指令及传递依赖。提前准备可信 Go 缓存，审核后锁定文件字节，包含换行。构建命令添加 `--module-dir "$PRIVATE/manifests"`，对尚未被基线源码引用的外部包逐个追加 `--import`，例如 `--import golang.org/x/mod/modfile`。包路径由运维审核。缺少依赖时先在受控环境备齐缓存。

删除或替换依赖时，旧源码可能还引用了被移除的模块。对每个需要更新导入的原有文件使用 `--replace-imports-from 文件=包路径,包路径`，显式列出该文件全部保留和新增的外部导入。文件必须列入任务。构建候选 vendor 时，验证器在原文件位置保留构建条件和包声明，并用这份清单替换旧导入。例如删除旧库但保留 `golang.org/x/mod/modfile` 时，传入 `--replace-imports-from internal/format/format.go=golang.org/x/mod/modfile`。如果该文件不再使用外部包，传入 `--replace-imports-from internal/format/format.go=`。新增的文件也可用 `--replace-imports-from 新文件=包路径`，验证器会在对应包目录下生成临时依赖清单。受 Go `internal` 可见性限制的依赖应使用这种写法。原始基线保留旧代码和旧依赖，交付仍须包含该文件并通过完整编译和回归。

工具分别为基线与审核后的清单离线生成 vendor，保留原始基线用于对照。新清单必须能够离线解析保留的基线源码及指定导入。构建会拒绝模块身份变化、本地替换、额外文件或解析过程中需要改写的审批清单。只改包代码时省略两个依赖参数。工作区中未受审批的 vendor、go.work、替换目录或额外文件不能作为交付输入。

在 `binding.json` 和 `profiles.json` 中核对 `module_files` 的 SHA-256。运行时验证镜像比对清单的原始字节，并使用镜像内的审核副本与离线依赖。改版本、改校验和或重排依赖都需要重建镜像及审批绑定。不要从候选代码生成审批快照。

## 构建和回放

在可信的 Linux 容器主机安装 Python 3、Git、Go、Docker 并预热 Go 依赖缓存。使用本地已审核的 Go 工具链镜像，须有 shell、cp 及项目测试需要的工具。将 `TOOLCHAIN` 设为本地标签，`TOOLCHAIN_ID` 设为事先确认的完整 `sha256:…`。显式设置 `BUNDLE`、`REPO`、`PRIVATE` 和 `HEAD_SHA`。候选提交应直接基于给定基线。

```sh
umask 077
verify_go_task() {
  python3 "$BUNDLE/go-verifier/verify.py" --repo "$REPO" --temp "$PRIVATE" "$@"
}
verify_go_task build --task "$PRIVATE/task.json" --out "$PRIVATE/new" \
  --provider github --api-base-url https://api.github.com \
  --toolchain "$TOOLCHAIN" --toolchain-id "$TOOLCHAIN_ID"
verify_go_task baseline --profile "$PRIVATE/new/profiles.json"
verify_go_task replay --profile "$PRIVATE/new/profiles.json" --head "$HEAD_SHA"
"$BUNDLE/bin/openreview-orca" verifier -profiles "$PRIVATE/new/profiles.json"
```

从源码执行时，在子命令前增加 `--cli` 指向已编译的同版本 openreview-orca。构建只导出指定提交中的 go.mod、go.sum、cmd、internal、pkg，拒绝符号链接和本地模块替换，离线生成 vendor。构建阶段和验证阶段都禁用容器网络。验证以非 root 身份执行，只挂载一次性工作区，根文件系统只读。使用可信专用主机，检查器及被测代码在同一容器内运行。

`baseline` 用于验证旧版能复现问题，外层成功时内层必须返回 1 并包含失败项。逐条检查失败原因，单纯缺少新测试文件不能证明业务缺陷。再检查 `replay` 的全部条件通过，并对照平台发布检查点的 `stdout_sha256`。两条命令均不写原仓库或发起派发。

## 接入和恢复

1. 核对新目录内 `binding.json` 和私有 `profiles.json`。确认 CLI 计算的规范摘要一致。镜像和任务限定了仓库、基线、包、清单、路径及验收条件，变更时重新构建和核验。
2. 排空节点并备份原有配置。将单条配置挂载到适配器，按 binding.json 设置 `AGENT_ADAPTER_SANDBOX_IMAGE_ID`、`AGENT_ADAPTER_ALLOWED_PATHS`（逗号分隔）、`AGENT_ADAPTER_MAX_CHANGED_FILES`。更新节点与适配器共同使用的路由摘要。重启受影响服务，核对注册、健康和容量。
3. 适配器在派发前核对基线和条件，验证前核对实际变更路径。镜像再次核对固化任务。旧的无 go_task 配置保持原有输入格式。构建工具不会自动放宽准入、批准任务或执行合并。
4. 回滚时停用新适配器，成组恢复先前的镜像、验证配置、路径限制和路由摘要，重新注册并检查原有回执。回滚到不认识 go_task 的平台版本前须先恢复兼容配置。
