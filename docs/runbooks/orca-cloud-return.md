# Orca 个人回交、Thread 批量修改与多节点改派

需要自动发现仓库变更或参与正在执行的 Orca Worker 时，请使用 [P36 仓库同步与协同编辑](orca-repository-collaboration.md)。

适用于 P31–P36。先将控制库按顺序迁移到 `000164_orca_repo_collaboration.sql`，使用配套的控制服务、运行中心、个人 CLI、桥接端和建议池。插件 0.8.0 可选。升级时先排空相关任务，旧进程无法正确识别历史交接及第三次分配。回退前保留控制库备份和交换目录，核对当前写入者、分配记录及在途发布。仅切换安装目录不会回退数据。

```mermaid
flowchart TD
  A[Issue 与已冻结基线] --> B[控制面审批与 Orca 派发]
  B --> C[个人申请接管]
  C --> D[管理员撤销旧执行并核对在途写入]
  D --> E[绑定个人工作树并回传提交]
  E --> F{镜像核对分支与基线}
  F -->|不一致或过期| E
  F -->|个人交付| G[PR 或 MR 与独立 Review 和 CI]
  G --> H[独立验收归档]
  F -->|停止个人写入| I[本人确认完整 SHA 并同步快照]
  I --> J[另一位管理员核对后确认回交]
  J --> K[同一任务新计划与新摘要]
  K --> L{重新审批}
  L -->|通过| M[Orca 路由与预算预留]
  M --> N{节点是否已认领}
  N -->|认领前确认撤回且未超限| M
  N -->|状态不明| O[原节点对账]
  N -->|启动前| P[节点还原快照并比对起始提交]
  P -->|还原失败| Q[暂停并请求人工核对]
  P --> R[受限 Thread 建议或独立编辑]
  R --> S[候选补丁与独立验证]
  S --> T[原发布流程与 Draft]
  T --> G
```

## P31 · 从开发者交回云端

1. 按[个人终端手册](orca-personal.md)完成接管、绑定和回传。适用于已启用工作流且有结构化计划的 Issue。个人自行把提交提供给团队镜像。核对个人分支、完整 SHA 和原基线均正确，停止本地编辑。若继续由个人交付，走独立验收归档。归档后云任务保持取消。
2. 在绑定的干净工作树运行下列命令。第二条需填入本人核对过的 40 位 SHA。插件显示可复制的命令，不代为操作工作树。

```sh
openreview-orca personal show "$TASK"
openreview-orca personal handback "$TASK" --confirm "$FULL_SHA"
```

3. CLI 核对身份、origin、分支和 HEAD。服务端按租户、任务修订、接管人、工作树指纹和最新回执校验。镜像核对有效期为 10 分钟，申请和确认都检查。重复提交相同有效申请仅返回已有回执。待确认期间 CLI 拒绝对该回执创建 Draft。若退回修改，需要回传新提交、重新核对并再次申请。
4. 另一位 owner 或 admin 在「运行中心 → 交接」核对个人写入已停止、已存在的 PR/MR 及在途发布均已处理、快照已接收且已配置可同步节点，再选「交回云端」，填写原因。系统核对安装、成员、策略版本、强制 Orca 路由、分支预算和冻结验收条件。发现新 Issue 版本、执行中尝试、旧尝试已关联 PR/MR、排队恢复或合并记录等情况会拒绝。冲突后刷新，核对最新状态。
5. 在「查看回交计划」复核个人提交、原范围和验收条件。回交把同一任务转为待审批并增加计划版本。个人提交单列在 `personal_checkpoint`，参与计划摘要。普通计划修改不能删除或伪造它。再次接管并回交时只替换当期提交，历史保留。旧执行和旧批准都不能复用。遵循组织的独立审批设置。即使之后取消仓库强制路由，该任务也只允许 Orca 领取。
6. [工作树同步](orca-worktree-sync.md)在回交时传输文件变更。节点核对快照后从合成起始提交创建工作树。验证和发布仍以原冻结提交为基线。

查询链路时，从任务事件查看 `handback` 和 `handoff_cloud`，用交接记录的 `cloud_plan_id` 关联新计划和后续尝试。历史交接通过 `returned_at` 关闭，同一任务只能有一条有效交接。

## P32 · 批量修改和新增源文件

建议池守护进程限制最大范围，Worker 再选择本次需要的文件。下例需配套[建议池运行环境](orca-continuity.md)，在交付桥启用 `-thread-edits`。仅在受支持的 Codex Issue 的专用工作树执行第二条命令。

```sh
orca-threads serve -exchange /srv/review/exchange -route /run/review/fleet.json -node east \
  -codex /opt/review/bin/codex -capacity 4 -files src/retry.go -create src/retry_test.go

orca-threads implement -attempt "$ATTEMPT" -base "$BASE" \
  -files src/retry.go -create src/retry_test.go
```

- 至少提供一个已有文件作上下文。已有和新增路径合计最多 32 个。两端都要用 `-create` 明确列出允许新增的文件，默认关闭。新增文件可以是唯一改动。
- 一次建议最多 32 处编辑，JSON 上限 16 KiB。同一文件每个原文片段必须唯一，区间不能重叠，全部对照同一份原文。新文件一次提供完整内容。拒绝重复路径、越界路径、已有同名文件或符号链接父目录。
- Worker 检查任务工作树、基线、索引、未跟踪文件和原文，在临时 Git 仓库生成差异，再次检查后用 Git 整批应用。新增文件由 Worker 在导出前显式 `git add -N -- <路径>`。建议池没有工作树写入权，不负责提交或发布。
- 一个常驻进程可并行处理多个任务的独立 Thread。工作树、验证和发布仍由独立 Worker 负责。模拟并发验证隔离性，不能据此估算真实模型吞吐。

## P33 · 多节点连续改派

在[节点池配置](orca-fleet.md)顶层设置 `"max_placements": 3` 可允许三台不同节点依次尝试。须至少配置三台节点。该值包含首次分配，省略或 0 时最多分配两次，1 表示关闭改派，显式上限为节点数且最多 32。

仅 active 模式、未指定节点和 Run 的任务可以改派。每次重新检查健康和预算，跳过已尝试节点。所有前序节点的认领和结算记录均须为 `withdrawn`，核对每个路由及冻结票据。实际已启动、启动结果不明、原路由变化、无可用节点或达到上限时停止。禁止删除认领文件重发。按原 Run 与 Dispatch 核对。

分配账本沿用首次尝试 ID 和第二次的 `.retry`，之后为 `.retry-3` 等。通过 `sequence` 和 `previous_node` 查看顺序，发布前校验最终节点及候选凭证。此功能只在已配置的节点内调度。

## 隔离复验

执行 `bash scripts/orca-ci.sh`，本机需已缓存依赖和 PostgreSQL、Playwright Chromium。设置绝对目录 `ORCA_SHOTS` 可保存普通归档和回交两组截图。重点查看 CloudReturnLifecycle、PersonalDraft、ConcurrentNativeProposals、ThreadBatchAndCreate、FleetThreeWayHandoff 和两次 LocalOrcaBrowser。合成平台、模拟 Run 与模拟模型只用于本地验收。
