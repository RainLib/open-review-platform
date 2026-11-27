# 37 — 聚合仓总 Issue、共享执行协调器与分仓交付

Work Plan 管理总 Issue、授权关联仓库、子 Issue 与审批。Agent Adapter 的聚合执行协调器收齐子仓的已批准执行后，在同一个隔离目录中启动一次既有 Codex 或 Claude CLI。它不依赖 Orca，不增加模型凭据，也不改变普通单仓与依赖型 Work Plan。

```text
聚合仓总 Issue（保留的 provider Issue 版本）
  → 已登记的仓库组 → 批准 Work Plan → 各仓原生子 Issue
  → 每仓固定基线与代码方案 → 全部获批才领执行租约
  → 一个隔离工作目录，一个 CLI 会话
      ├─ api/ → API 补丁 → 逐仓校验 → 候选提交 A
      └─ web/ → Web 补丁 → 逐仓校验 → 候选提交 B
  → 固定的独立联调器在 A、B 的干净 checkout 上验证
  → 记录 A、B 的精确 SHA、补丁摘要及联调回执
  → 逐仓 push 和创建 Draft PR/MR → 总 Issue 更新回执
  → 既有独立 CI、Open Review 与逐项人工验收
```

同一次 CLI 修改两个独立 Git 仓库。子目录名等于 Work Plan 的 item `key`，基线来自各仓的 Agent source snapshot。聚合仓是总单和联调配置的入口，不被克隆成第三个可写仓库。用普通 Work Plan 表达需要先验收上游的真实顺序。需要一起改的 2–4 个仓使用聚合模式，组内不设依赖边，每项各占一个已有执行租约，成员须选用同一执行器。当前聚合模式要求每项都有交付补丁。

## 配置与使用

1. 工作空间管理员先登记一个父仓和它的子仓，所有路由都必须来自当前工作空间的已验证安装与仓库库存。父仓不需要启用编码策略。
2. 在父仓创建普通原生 Issue，让现有 Issue Webhook 准入保留该 Issue。去控制台 **Issue 分析 → 作为总 Issue 创建联动计划**，读取登记的子仓、预填父 Issue ID 与版本。已有 `openreview-work-planner` 技能可取同一目录信息，生成可审阅草稿。
3. 保存草稿不发单。管理员批准 Work Plan 后才发子 Issue。重放不会重复新建，两个阶段仍分别受 **发单审批** 与 **每仓代码方案审批** 约束。父 Issue 的保留版本变化后，旧草稿不能获批。
4. 适配器准备精确基线目录，启动共享 CLI，拆分候选补丁。先应用允许路径、秘密检查、逐仓验证。只有在全部实际候选提交通过独立联调后，才分别发布分支和 Draft。全部子仓重新核对 Issue，并写入各自的发布回执之后才允许推送。任一验证或发布回执失败，整组不推分支。远端写入仍然不是跨仓原子事务，单仓远端故障可留下部分已发布，检查现有回执，不可盲目重跑。
5. 打开 Work Plan 或父 Issue 的进度评论，查看子 Issue、Draft、精确联调 SHA 和验收状态。更新同一条进度评论，不改父 Issue 正文，不关闭父 Issue。各子 Issue 和 Draft 使用普通链接引用父 Issue，不使用关闭关键字。GitHub 同 owner 且权限允许时额外写原生 sub-issue，GitLab 同实例尝试 `relates_to`，其余情况保留双向链接。原生关联不抢占已有父 Issue，外部拒绝不阻断已授权的编码。

### 注册仓库组

`PUT /v1/tenants/{slug}/work-plan-repository-groups`（Owner/Admin）。示例中的 UUID 是当前工作空间内的安装 ID，不是 GitHub App ID。

```json
{
  "parent": {"installation_id":"e511265e-b298-4f3f-8842-12bedfe0c900","repository":"example/aggregate"},
  "members":[
    {"installation_id":"e511265e-b298-4f3f-8842-12bedfe0c900","repository":"example/api"},
    {"installation_id":"e511265e-b298-4f3f-8842-12bedfe0c900","repository":"example/web"}
  ]
}
```

`GET /v1/tenants/{slug}/work-plan-repository-groups?installation_id={uuid}&repository={namespace/repo}` 返回当前有效的登记成员。Work Plan 草稿在既有格式外添加 `"aggregate": {"analysis_id":"b47aca67-db39-4431-9efa-9633a3dcc598","revision":1}`。仓库选择及当前的父工单版本由控制面核验，草稿不能直接传入目标 URL、凭据和命令。每个已保留的父 Issue 版本仅绑定一份聚合计划。

### 部署联调器

先应用迁移 `000120_aggregate_work_plans.sql` 并更新控制面、Console、Outbox Relay、Issue Publisher、调度 worker、Agent Runner 和 Adapter。父 Issue 使用既有 Issue 接入及权限。子仓需符合普通 Work Plan 的 Manual、逐项证据及独立 CI 要求。

载入每仓固定验证器之外，再载入 `AGENT_ADAPTER_AGGREGATE_PROFILES_FILE`。Compose 可叠加 `docker-compose.agent-aggregate.yml` 和 `docker-compose.agent-verification.yml`，环境变量 `AGENT_ADAPTER_AGGREGATE_PROFILES_HOST_PATH` 指向宿主私有 0600 JSON。部署方配置一个完全匹配的父仓与子仓集合，固定镜像 ID 和 argv，命令在网络隔离的验证容器内执行。

```json
{
  "version": 1,
  "entries": [{
    "provider": "github",
    "api_base_url": "https://api.github.com",
    "repository": "example/aggregate",
    "members": [
      {"provider":"github","api_base_url":"https://api.github.com","repository":"example/api"},
      {"provider":"github","api_base_url":"https://api.github.com","repository":"example/web"}
    ],
    "image_id": "sha256:1111111111111111111111111111111111111111111111111111111111111111",
    "argv": ["/opt/open-review/verify-api-and-web"],
    "timeout_seconds": 90
  }]
}
```

验证器以共享目录为当前目录，按计划中约定的 item key 访问各仓目录。镜像 ID 和脚本应换成实际构建并批准的配置。组内所有已批准成员的 Runner 派发需指向同一 Adapter 实例。实例丢失不会重新运行已开始的 CLI，使用既有租约/回执检查实际 Draft 再修复。初次聚合执行不会逐仓自动改候选补丁以绕过联调。后续普通修复产生不同 SHA 时，旧联调回执仅作历史证据。

聚合仓作为总单容器时不需要父仓 PR。若聚合仓还真实维护 gitlink 或版本清单，保留独立的后续步骤，等子仓目标提交远端可取，再提父仓更新引用的 PR。本版不会自动变更这些引用，也不会自动合并或部署。

## 本地验收

GitHub Enterprise 模拟 HTTP API 与两个本地裸 Git 仓用于验证一次测试 CLI 写入两仓、联调精确提交、按仓实际 push、两张 Draft 请求与互链。用失败联调和单仓发布回执被拒验证两仓都不推送，再用隔离 PostgreSQL 核对总单版本、登记权限、全员审批门槛、回执、重放与父 Issue 汇总。此验证不替代真实 GitHub App 权限、GitLab 项目权限及实际执行镜像的试点。
