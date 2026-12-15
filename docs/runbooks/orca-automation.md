# Orca 只读预授权与低风险合并

本阶段接在[跨仓协作](orca-collaboration.md)之后。默认保留人工审批、人工验收与代码平台合并。Orca 继续管理编码 Worker。独立的 `agent-merge-worker` 读取受管交付、评估原生规则并执行具体授权。停用它不会删除已建 PR/MR、重启编码或关闭 Issue。

## 决策和数据流

```mermaid
flowchart TD
  T[已留存的 Issue 和待批准计划] --> A{低风险与来源版本核对}
  A -->|通过| B[管理员预授权一次只读分析]
  B --> C[审核员触发 · 绑定计划摘要与基线]
  C --> D[只读分析池 · 最多一次调用]
  D --> E[人工审阅代码计划]
  A -->|未通过| E
  E --> F[Orca 派发与独立验证]
  F --> G[受管 Draft PR 或 MR]
  G --> H[当前提交再审、逐项证据、独立 CI]
  H --> I{仓库策略和上游仍有效}
  I -->|是| J[平台只读评估 · agent_merge_previews]
  J --> K{按当前审查和动作单独批准}
  K -->|转为可审| L[写前复查 · 只解除 Draft · 回读]
  L --> J
  K -->|合并| M[独立写开关 · 领取租约 · 再查原生门禁]
  M --> N[持久化一次写入意图 · 携带预期 head]
  N --> O{回读同一请求与实际合并提交}
  O -->|即时确认且授权有效| P[写入合并回执 · 更新验收与父单]
  O -->|响应不明| Q[停止写入 · 只读核对]
  Q -->|延迟确认| R[记入真实合并提交 · 人工复核验收]
  I -->|否| S[保留 PR 或 MR · 人工处理]
  K -->|未授权| S
  M -->|条件变化| S
```

## 1. 先升级，保持只读

1. 排空旧合并 Worker，核对在途请求，备份控制库。运行 `go run ./cmd/migrate`，确认版本包含 `000136_agent_automation.sql`。升级会将旧账本中未结清且曾领取的任务转为人工核对。已有仓库开关不会生成新授权。
2. 同步更新控制 API、控制台、只读分析服务与合并 Worker。合并服务使用独立的 [Compose 配置](../../docker-compose.agent-merge.yml)，按平台拆分部署和身份。先只开启一个平台的读取，两个 `WRITE_ENABLED` 均保持 `false`。无需给 Orca 或分析池增加合并权限。
3. 选择允许试点的仓库，在「Agent 任务 → 仓库策略」选择人工审批模式，打开工作流、逐项验收证据，列出独立 CI 名称，选中「评估低风险合并资格，写入需逐次批准」。策略版本在任务准入时冻结，旧任务不会继承放宽的策略。
4. 在「Agent 任务 → 执行历史」查看评估结果、基线、当前 head、操作者与有效期。只读观察会写控制库，允许 Provider GET 和 GitHub GraphQL 查询。不会调用转可审或合并接口。只读评估失败时，先对照控制台独立 CI、Review 和平台设置排查。

## 2. 分别开启平台读取

| 项目 | GitHub | GitLab |
|---|---|---|
| 评估开关 | `AGENT_MERGE_GITHUB_ENABLED=true` | `AGENT_MERGE_GITLAB_ENABLED=true` |
| 身份与范围 | [App 配置](../../docker-compose.agent-merge-github.yml) 提供固定 API 来源、App ID 和私钥文件。安装限定试点仓。核对实际仓库数字 ID。 | 指定 `GITLAB_API_URL`、OAuth 配置及凭据加密配置。`AGENT_MERGE_GITLAB_PROJECT_IDS` 为仓库到数字项目 ID 的 JSON 映射。`AGENT_MERGE_GITLAB_VERSION` 填实例返回的完整版本。 |
| 保护和审批 | 核对同仓、受管标记、源与目标引用、严格保护、必需 CI 名称、管理员约束、原生审查和合并资格。存在无法核实的规则集或豁免时停写。 | 核对同项目、精确分支保护、禁止直接推送与强推、非管理员 Developer、审批规则、讨论、同 head 流水线及快进配置。信息缺失、隐藏规则、合并列车或版本变化时停写。 |
| 独立写开关 | `AGENT_MERGE_GITHUB_WRITE_ENABLED` | `AGENT_MERGE_GITLAB_WRITE_ENABLED` |
| 实际提交 | 回读原 PR 的合并状态和 merge SHA | 复查原 MR，按合并方式读取 merge SHA、squash SHA 或快进结果 |

仓库已登记但没有足够的平台读取权限时保留人工处理。避免为通过评估放宽分支保护。两个平台分别验收，一方成功不能作为另一方的开通依据。

## 3. 预授权只读计划分析

管理员在执行历史选择「预授权一次只读分析」。仅受理有来源快照、当前人工审批策略、完整三阶段低风险判定的待批 Issue 计划。绑定计划 ID、摘要、基线、策略版本与批准人，有效期 10 分钟。授权本身不调用模型。

当前工作区 Reviewer、Owner 或 Admin 可在期限内发起一次分析。此操作使用已登记的[只读分析池](agent-sessions.md)，可能产生一次模型调用。预授权不能自动重放或转为写代码。撤销、到期、人员停用、计划或策略变化会阻止领取及结果采纳。用完或失效后仍可按普通人工流程操作。当前未向文档、代码改动或 PR 发布签发免审写权限。

## 4. 单独批准转可审和合并

- 只处理已获批、具备成功执行记录和受管标记的交付。人工提交继续走原生流程。标准审查须覆盖全部文件，最多 10 个文件、增删总计最多 500 行。二进制、统计不全、治理路径、未通过的逐条证据、过期上游都会阻止写入。
- 当前审查、PR/MR 编号、安装、仓库、目标基线、送审 head 和独立 CI 必须匹配。平台观察需在 2 分钟内，独立 CI 证据需在 10 分钟内。未授权评估约 90 秒刷新一次。界面停留过久时刷新再核对。
- 在获准试点的环境单独启用对应平台的写开关并重建该 Worker。Owner/Admin 核对任务与提交，独立于任务请求人批准操作。每个批准有效 5 分钟，开关和批准必须同时有效。批准「转为可审」只能处理 Draft，回读后须重新评估并单独批准合并。
- 已签发但未开始的批准可以撤销。Worker 在每次动作前复验当前权限和租约，记录写入意图后只发送一次变更。返回不明时立即回读。合并结果仍不明时停止写入，最多 24 小时内每隔至少 1 分钟尝试只读核对。迟到的结果只登记合并事实，需求验收交回人工。转可审结果不明时直接核对原请求。
- 控制库中的 `agent_analysis_permits`、`agent_merge_previews`、`agent_merge_ledger` 和 `audit_events` 分别保存分析许可、当前评估、合并回执与操作审计。父单汇总区分送审提交与合并提交。发布上线仍由部署系统确认。

## 5. 暂停与回退

将对应平台写开关设为 `false` 并重建服务，或停掉合并 Worker。撤销尚未执行的批准，核对在途记录。已发出的请求无法靠撤权收回。若需长期关闭，取消仓库评估开关。常规审批、手工合并、Issue 和已开 PR/MR 保留。再次开放前排查未结清记录，避免恢复尚在有效期内的旧批准。

## 6. 隔离验收

将 `CONTROL_DATABASE_URL` 与 `OPEN_REVIEW_TEST_DATABASE_URL` 指向同一个专用空 PostgreSQL 测试库。以下命令不需要线上仓库或真实 Worker。

```sh
go run ./cmd/migrate
go test -race -count=1 -v ./internal/agentmerge ./cmd/agent-merge-worker
OPEN_REVIEW_TEST_ISOLATED_DATABASE=true go test -race -count=1 -v ./internal/store \
  -run 'TestAnalysisPermit|TestGovernedGit|TestAgentWorkflowPlansDeliveryRereviewAndRequirementAcceptance/github/merge'
```

确认没有跳过数据库用例。GitHub 和 GitLab 分别使用模拟 Provider 与真实 PostgreSQL，检查评估阶段零变更、错误摘要与权限拒绝、撤销和到期、Draft 批准不可合并、目标分支前进和不确定回执。线上验收另需在授权的试点仓验证真实身份、分支规则、平台字段及原生合并结果。
