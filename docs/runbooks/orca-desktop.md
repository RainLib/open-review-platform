# Orca 个人客户端与 LayerQuill · P37–P42

入口是 LayerQuill 的 **任务中心 → 我的 Orca 设备** 和 Orca 的 **Open Review · 我的任务** 面板。平台负责身份、任务权限、交接和协同会话。个人工作树由本机 Orca 管理，云端执行仍归原 Orca Run、Dispatch 和 Worker。插件不接管已有终端，也不读取终端对话。

```mermaid
sequenceDiagram
    actor Dev as 开发者
    participant Web as LayerQuill 任务中心
    participant Panel as Orca 面板
    participant Host as 本机 Orca
    participant CLI as 插件 Worker 与个人 CLI
    participant API as 控制 API
    participant DB as PostgreSQL
    participant Worker as 云端 Orca Worker
    Dev->>Web: 在已登录工作区生成配对码
    Web->>API: 当前用户申请设备
    API->>DB: 保存配对码摘要与过期时间
    Dev->>Panel: 控制面地址、工作区、一次性码
    Panel->>CLI: 通过标准输入兑换
    CLI->>API: redeem 后验证身份
    API->>DB: 原子消费配对码并保存设备摘要
    CLI->>CLI: 保存待确认记录，保留当前工作区
    CLI->>API: 首次心跳核对成员和租户
    API->>DB: 确认设备并开始计算有效期
    CLI-->>Panel: 返回工作区、用户和设备状态
    CLI->>Host: 读取焦点和本机工作树
    CLI->>API: 获取本人任务并重读选中任务版本
    alt 接管
        Dev->>Panel: 申请接管
        API->>DB: 等待审批、旧执行者停写和对账
        Dev->>Panel: 接手并打开工作树
        CLI->>Host: 复用或创建专用分支
        CLI->>API: 核对 origin 和 HEAD 后绑定工作树
    else Worker 在执行且已开放协同
        Dev->>Panel: 打开工作树并确认加入
        CLI->>API: 绑定执行尝试与协同会话
    end
    loop 监听期间
        CLI->>API: 上报允许的源码变更与版本
        Worker->>API: 对端交换与确认
        API-->>CLI: 返回待应用变更或冲突摘要
    end
    Dev->>Panel: 核对差异并确认保留哪一侧
    CLI->>API: 验证冲突摘要并重新同步
    Dev->>Web: 撤销设备
    Web->>API: 仅限当前成员自己的设备
    API-->>CLI: 拒绝后续请求
```

## 首次准备

1. 控制库依次迁移至 `000167_orca_snapshot_capacity.sql`。配套更新控制 API、Web 和 `openreview-orca`。插件宿主需要能从 PATH 或 `~/.local/bin` 找到此版本 CLI，工作树需有 Git 与对应基线对象。
2. 查看[发布与回退](orca-delivery-center.md)。个人发行目录包含 `bin/openreview-orca` 和 `inbox/`。开发目录为 `deploy/orca/task-inbox/`。使用 Orca ≥ 1.4.278，在插件管理中从受信任的持久目录安装并启用 1.0.3。安装、信任确认和实际更新均不属于隔离验收。旧插件源已移动或删除时需要重新指定目录。仅替换平台服务不能让旧客户端取得新功能。
3. 该插件运行于 trusted-worker，拥有本机用户级能力。清单声明 `workspace:read` 和 `storage:own`。启用前审查来源、代码和授权变化。无需提供个人终端的远程控制权。已有 GitHub、GitLab、GitLab 自建实例指派查询仍沿用 gh、glab 的登录。

原生指派与平台待办单独翻页。GitHub 与每个 GitLab 实例各取 30 条原始记录，过滤非指派及不匹配链接后可能不足 30 条。GitLab 主机可用英文逗号分隔最多 5 个 HTTPS 实例，例如 `forge.example.com:8443/site-a,forge.example.com:8443/site-b`。填写站点根路径，省略 `/api/v4`。同一主机和端口共用 glab 登录，实例路径决定 API 与 Issue 范围。切换账号后刷新再操作。

## P37 配对与多工作区

- 在任务中心展开「我的 Orca 设备」，填写设备名并点击「生成配对码」。在插件「登录与切换工作区」填写可信控制 API 根地址、工作区 slug 和配对码，点击「配对并登录」。根地址不含 /v1。只允许 HTTPS，本地隔离服务也可使用 HTTP 的 127.0.0.1 或 [::1]。不要向陌生地址输入配对码。
- 每个工作区单独签发。Web 代理只转发 list、pair 和 revoke。CLI 直接请求 `POST /v1/tenants/{slug}/orca-devices` 兑换 5 分钟内有效的单次码。兑换后网页显示「等待客户端确认」，只允许带原租户、原身份的首次心跳。失败时当前工作区不变，在原 5 分钟期限内打开登录列表选择「重试确认」，或用 `desktop profiles` 和 `desktop switch DEVICE_ID`。落盘失败或过期后可撤销旧设备并重新配对，旧码不能再次兑换。首次有效心跳开始计时，设备凭据有效期 30 天，只在 personal-orca 路由使用。owner、admin、reviewer 均须为有效成员。服务端仅留摘要，配对、兑换、撤销均记录审计。
- 本机保存 `~/.config/openreview/desktop.json`，权限 0600，以私有临时文件原子替换。凭据以明文保存在该私有文件内，请保护用户目录，不要同步到仓库。插件存储仅保留更新偏好和已有的非敏感设置。切换前需暂停本机监听，切换时重新验证目标身份。移除本机登录只清理本机文件，撤销权限请用网页端。
- 原 `personal.json` 保持独立。插件优先使用已选设备，无当前设备时可沿用原有个人登录。终端需要使用插件身份时，在对应命令前设置 `OPENREVIEW_DESKTOP=1`。用 `openreview-orca desktop profiles` 查看设备，用 `desktop pulse` 验证当前配对，用 `desktop switch UUID` 切换，用 `desktop forget UUID` 移除。

## P38 识别当前工作树

插件 1.0.3 同时支持 Orca 1.4.326 的 `identity:` 选择器和旧版原始工作树 ID。若选择器、宿主、路径或分支不一致，插件会放弃当前焦点。此时点击「同步平台待办」仍能按账号查看队列，缺少工作树不会触发登录提示。

面板可见时每 8 秒刷新上下文。Worker 从 workspace.readContext 读取焦点，再用本机运行时查询工作树，核对宿主、工作树地址、根目录和实际 Git 分支。按完整主机、实例路径与仓库路径匹配，识别 GitHub、GitLab 及自建实例。配对在线时，插件发送仓库、分支和同仓库最多 32 个 Issue 编号的 SHA-256 摘要供排序。平台在分页前依次优先显示匹配分支、关联 Issue 和同仓库任务。每页 50 条，可按仓库、编号或任务 ID 搜索。摘要只影响排序，搜索词会原样发往控制服务。找不到焦点时仍可查待办。SSH、远程环境、归档、裸仓以及身份不明确的工作树无法从这里开启写入。

## P39 接管与打开

1. 点击「申请接管」后等待旧执行者停写和管理员确认。接管审批与平台既有的独立验收继续生效。
2. 可接手时点击「接手并打开工作树」。重新读取任务、账号和版本，从 Orca 已登记的唯一仓库复用已绑定分支，或按冻结 SHA 创建 review/任务UUID 分支。创建时跳过 setup，不启动 Agent，Issue 来源附带对应链接。遇到同名多副本、缺少基线、地址变化或分支不符时先核查本机登记和 Git 状态。
3. 验证 origin、分支和 HEAD，绑定后请求 Orca 激活窗口。收到请求回执后仍需确认窗口。完成提交后可「回报提交」。后续[镜像核验、回交与 Draft](orca-personal.md)保持原流程，不自动推送、建 PR 或归档。

## P40 监听和恢复

先查看「回交预检」。启动或恢复的首次确认也会显示文件范围和待处理原因。核对「查看本地差异」，确认「开启仓库同步」。每个活动工作树由一个 CLI 监听，继续使用 P36 的文件白名单、目录锁、版本核对与增量交换。只同步允许的源码，包括符合条件的未提交文件和删除。个人双端模式需要按[仓库同步](orca-repository-collaboration.md)在另一端加入相同会话。面板关闭后由仍在运行的插件 Worker 维持监听。网络中断自动退避，最长 10 秒，恢复后重新扫描。撤销、分支变化和身份错误会停止监听。

「暂停本机监听」保留服务端会话。退出插件时子进程随父进程管道关闭。重新打开后，在原工作树选择「恢复同步」，校验原会话后继续。跨客户端重启需显式恢复，避免默认上传个人文件。监听中提交会停写。在原工作树重新打开任务，比对原提交与当前 HEAD，查看本地差异，再选择「核对新提交并恢复同步」。只接受同一分支上原提交的后继，回退和分叉请人工核对。个人两端停止编辑，对端监听保持在线。「结束同步」需要双方对同一版本做新扫描，完成后再回报新提交。若结束失败，检查两端版本及冲突后恢复同一会话。

## P41 差异和协同

- 本地差异逐文件对比冻结基线和本地文件。冲突按摘要从服务端单独读取双方版本。预览不写入插件存储，前缀减号和加号表示被替换和替换后的区域。长内容超过 12,000 字符时显示截断提示，请先在编辑器中核对全文。对端回到基线或删除会单独标记。
- 发生冲突时打开「查看差异」，核对两端内容，二次确认「保留本地」或「采用对端」。选择作用于整份文件。命令执行前复验当前任务、会话、分支和冲突摘要，变更后需重新确认。
- 协同需要原 Orca Dispatch 正在执行且 Worker 已开放协同。选择「打开或创建工作树」并确认「加入 Worker 协同」。结束前保持基线不变，等待两端收敛，平台核对最后一次保存。明确放弃时用「放弃协同」。关闭面板、暂停监听及撤销设备均不会自动批准或发布 Worker 的结果。

## P42 在线状态与版本

当前配对设备由插件约每 30 秒发送心跳，成功心跳刷新最后在线时间。超过 90 秒显示离线。网页设备面板展开后每 15 秒刷新，区分待配对、待确认、在线、离线、过期和撤销。成员停用、删除或降至无权限角色时旧设备失效，恢复成员后须重新配对。

「插件更新」默认关闭自动更新，可手动检查并更新，或启用每日检查。仅请求 Orca 更新 local.openreview-task-inbox，在监听期间推迟。目录安装重新复制原来源，Git 或目录源需要先由维护者发布新版本。新增权限由 Orca 提示人工批准。CLI 与平台版本仍按发行包单独升级。不要把更新来源设为临时验收目录。

## 隔离复验

- `bash scripts/orca-isolated-plugin.sh` 需要已设置绝对路径 ORCA_CLI_COMMAND，使用临时 HOME 和模拟工具运行 SDK 校验、组件测试与 TypeScript 检查。
- `node --experimental-strip-types scripts/orca-isolated-desktop.mjs` 验证本机 Orca 适配、GitLab 子路径、多仓库歧义、复用、冲突两种选择和更新授权。
- `bash scripts/orca-isolated-watch.sh` 运行私有 PostgreSQL、回环 API、真实 Git 与 CLI，覆盖设备隔离、同步和 Worker 桥接。原生宿主和 Worker 使用模拟服务。
- `bash scripts/orca-isolated-console.sh` 运行无头浏览器、Next 和 Go，使用独立 HOME 的 CLI 兑换网页配对码，检查在线、撤销与拒绝。无真实账号、模型或远端写入。
