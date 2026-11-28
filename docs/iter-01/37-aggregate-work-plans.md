# 37 — 总 Issue 与分仓交付

总 Issue 用来记录共同目标、接口约束和各仓的交付链接。各仓仍独立领取任务、准备工作树、验证并提交 Draft PR/MR。用 Work Plan 的 `depends_on` 表达真实顺序，下游在上游当前提交已验收后才启动。

1. 工作空间管理员登记父仓和允许的交付仓。这些路由来自已验证的 GitHub/GitLab 安装和仓库库存。父仓只承接总 Issue，不一定是代码交付目标。
2. 在父仓开原生 Issue。Webhook 留存 Issue 后，在**Issue 分析 → 作为总 Issue 创建联动计划**打开草稿，或让 Planner 引用该 Issue 已验证的 `analysis_id` 和 `revision`。草稿形状与普通 [Work Plan](36-work-plans.md) 相同，顶层增加：
   `"parent_issue": {"analysis_id":"<retained-analysis-uuid>","revision":1}`。可同时加 `orca_run_id`，使用 [Orca 自动派发](39-orca-governed-work-plans.md)。
3. 审批仍分发单审批和各仓代码方案审批。批准时会重查父 Issue 的保留版本和子仓登记。各仓独立满足依赖和并发门槛后开始，不需要等其他仓代码方案一起获批。
4. 子 Issue 和分仓 Draft 保留总 Issue 链接，父 Issue 的进度评论回填子 Issue、Draft 和验收状态。GitHub 同 owner 且权限允许时写原生 sub-issue，GitLab 同实例尝试 `relates_to`，其他情况保留普通链接。不关闭总单，不自动更新父仓 gitlink 或合并。

登记仍通过 `PUT /v1/tenants/{slug}/work-plan-repository-groups`（Owner/Admin）。请求为 `{"parent":{"installation_id":"<id>","repository":"team/roadmap"},"members":[{"installation_id":"<id>","repository":"team/api"},{"installation_id":"<id>","repository":"team/web"}]}`。通过同一路径的 GET 加 `installation_id` 和 `repository` 查登记。仓库组仅限制路由，不配置执行拓扑。

共享 CLI 多仓编码与整组发布已停用。新草稿不得带 `aggregate`。历史计划、Issue 回执和联调证据保留，历史计划不能继续派发或重试，不会自动改成分仓执行。未审批的历史草稿可以显式改为 `parent_issue`，重新核对范围和依赖后审批。已审批的共享计划若还需继续，先核对现有交付，再建立新的独立计划，避免重复发单。

`../proto` 等支持仓库属于[只读工作区输入](40-sibling-workspace-dependencies.md)，不是仓库组中的交付任务。若需求明确要改契约，再开一个独立 Proto 任务。
