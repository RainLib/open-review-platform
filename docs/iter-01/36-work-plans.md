# 36 — 前置拆单 Bot 与跨仓工作计划

前置 Bot 只负责把需求整理为可审阅的计划。Open Review 才负责计划审批、创建原生 Issue、安排执行及追踪验收。Bot 入口是仓库内的 [openreview-work-planner](../../.agents/skills/openreview-work-planner/SKILL.md)，可由现有 Codex、Orca 等兼容 Agent 使用，不新增独立聊天服务、模型凭据或服务器对 Orca 的依赖。已有的 [Orca 执行与上下文约定](35-orca-execution-and-context.md) 可作为规划时查找约束与接手位置的参考。

## 从需求到执行

```text
需求 + 同一工作空间的已验证仓库清单
  → Bot 草稿 → 审阅每项范围、验收标准和依赖
  → Owner/Admin 批准固定 revision + SHA256
  → 发出各仓原生 Issue（依赖项此时也可见）
  → 原生 Issue 决定分给员工、交给机器人或退回
  → 机器人分支经依赖、代码方案审批 → Runner → Draft PR/MR
  → 精确 SHA 的 Open Review、独立 CI 及逐项人工验收
  → 放行依赖项，执行时携带上游仓库、PR/MR 链接和确切 SHA
```

同一计划可包含多个 GitHub、GitLab 仓库，且一项只落一个仓库。并行上限约束活跃编码租约，包括修复任务，不限制 Issue 创建或方案审阅。依赖项不尝试捕获源代码或启动 Agent 任务，直到全部上游有可验证的验收。若上游在领到执行租约后变化，Adapter 启动门禁会再核对领到的上游凭据。

计划审批授权发单。机器人仍需获得逐项代码方案审批及独立复审。仓库可单独启用受保护分支的低风险合并，其余交付转人工。部署有独立流程。[按风险交付](42-risk-routed-delivery.md)依赖凭据不挂载其他仓库，也不授予跨仓写权限。依赖边以 Open Review 为准，原生 Issue 正文带计划 ID 和逻辑依赖键，不向平台另写原生依赖关系。

默认依赖当前上游验收，可用 [release_stage](../runbooks/orca-delivery-center.md) 增加合并、构建、发布或部署阶段的人工凭证。当前不支持跨租户编排、已审批计划的原地改稿或整批回滚。

要让 Orca 管理拆解、每仓 Worker 和复审，可在草稿中绑定已有原生 Run，详见 [Orca 托管 Work Plan](39-orca-governed-work-plans.md)。发单、代码方案审批、并行上限和精确 SHA 门槛不变，未选择 Orca 的计划延续原流程。

## 使用

1. 在控制台 **工作计划** 找到已连接仓库和路由 ID。给前置 Bot 提供原始需求和授权清单，要求使用 `openreview-work-planner` 生成草稿。Reviewer 可保存草稿，已验证清单由管理员查询或提供。
2. 导入 JSON，预览目标仓库、范围、依赖和验收标准，保存。初次保存不会发单。同一个请求键重放返回原草稿，改稿使用已保存的 `revision`。
3. Owner/Admin 批准当前版本后，工作计划异步显示每项的 Issue 回执、阻塞依赖和 Agent Task。发单需要已验证的仓库连接和平台 Issue 写权限。选择机器人时另外核对 manual Agent 模式、逐项验收证据和独立检查。每项可在 `context_paths` 中列出仓库内的契约、项目 Skill 或约束文件。
4. 单项失败时先处理连接权限、策略或人员权限，然后在同一计划中重试该项。有 Issue 回执时只补 Agent 准入，不重新创建 Issue。失去创建响应时，Publisher 会先按稳定标记查回执。若查找不足以确认（例如平台返回错误或超过分页上限），展示失败并等待处理。

## Draft JSON example

Replace both installation UUIDs and repository names with exact entries from the workspace catalog. Generate a fresh idempotency key for each new request.

```json
{
  "idempotency_key": "9c927211-d04f-40fd-b30d-83b9fea04991",
  "title": "Document the paginated search contract",
  "requirement": "Add a contract example and update the client documentation after the contract has been accepted.",
  "concurrency": 2,
  "items": [
    {
      "key": "contract",
      "installation_id": "e511265e-b298-4f3f-8842-12bedfe0c900",
      "repository": "example/api-contracts",
      "assignee_id": "12345",
      "handling": "human",
      "title": "Document the cursor response in the API contract",
      "description": "Add a bounded response and a regression fixture.",
      "scope": "Contract documentation and fixtures only. Do not change API behavior.",
      "acceptance_criteria": ["Document the empty-page response and validate it with the fixture"],
      "depends_on": []
    },
    {
      "key": "client-docs",
      "installation_id": "59e56d1b-3d14-41a4-96b1-a27a3e9b2d67",
      "repository": "example/client",
      "title": "Document cursor pagination in the client guide",
      "description": "Use the accepted contract example to update the client guide.",
      "scope": "Client documentation only. Do not change runtime behavior.",
      "acceptance_criteria": ["Show how the documented client handles an empty page"],
      "depends_on": ["contract"]
    }
  ]
}
```

`handling` 可选 `human`（人工处理）或 `automation`（受控自动化）；旧计划省略时沿用自动化行为，摘要不变。人工处理必须指定负责人，发单不会自动启动编码；当前审查、独立 CI 及另一个管理员的放行记录均有效后才可解除下游等待。`assignee_id` 可省略（人工处理除外），指定时使用目标 Provider 实例的数字用户 ID 字符串。发布器按 ID 核对原生 Issue 的实际负责人。平台若仅完成建单，控制台保留链接并阻塞准入；在原单修正指派后重试会复核同一个 Issue。员工接单、桌面接手及改派语义见[员工任务流程](41-employee-orca-workflow.md)。

## API 与运行

| 方法 | 相对 `/v1/tenants/{slug}` 的路径 | 用途 |
| --- | --- | --- |
| GET | `/work-plans` | 列出最近 50 个计划 |
| POST | `/work-plans` | 保存草稿 |
| GET | `/work-plans/{planID}` | 查看草稿、回执、依赖及执行状态 |
| PUT | `/work-plans/{planID}` | 以 `{"revision":1,"draft":{...}}` 更新未批准的草稿 |
| POST | `/work-plans/{planID}/approve` | Owner/Admin 以读取到的 `revision` 和 `plan_sha256` 批准发单 |
| POST | `/work-plans/{planID}/items/{itemID}/retry` | Owner/Admin 重试尚未绑定任务的失败项 |
| GET | `/agent-campaign-repositories?installation_id={uuid}` | 管理员从既有授权库存查询精确路由 |

升级时先应用迁移 `000119_work_plans.sql`，然后更新控制面、Console、Outbox Relay / Issue Publisher 和 Provider Prober。Provider Prober 的既有调度循环会重新排队已满足依赖的计划项，Agent Source Admitter、Runner 和 Adapter 延续原有部署。混合版本环境不应批准新计划，旧版 Issue Publisher 不识别新主题。

Publisher 将 Issue 回执写入计划所属的租户账本。选择发单后分流的项等待 Owner/Admin 指派员工、准入机器人或退回。已批准自动处理的项走既有 Agent 准入，依赖和策略仍逐项核对。[发单后的分流与复审](42-risk-routed-delivery.md)

本地验收使用隔离 PostgreSQL 和模拟 Provider。生产 GitHub 首验选同一工作空间下两只试验仓库，先看到两张 Issue，再确认下游 Agent Task 只在上游人工验收之后出现。未部署到真实仓库时，不把本地闭环标注为线上验证。
