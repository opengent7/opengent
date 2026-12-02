# Admin Web 控制台布局、导航分组与双层概览补齐（需求与方案）

> 状态：已完成
> 最后核对：2026-12-02（基线提交 13de2009；租户区与平台区双概览分化及严格隔离落地完成）
> 关联代码：admin-web/src/features/shell/nav.ts、admin-web/src/features/shell/components/AppSidebar.tsx、admin-web/src/features/shell/components/AppShell.tsx、admin-web/src/components/PageHeader.tsx、admin-web/src/components/ui/sidebar.tsx、admin-web/src/features/dashboard/components/DashboardPage.tsx、admin-web/src/features/dashboard/components/DashboardFeeds.tsx、admin-web/src/features/platform/components/PlatformOverviewPage.tsx、admin-web/src/features/platform/components/PlatformOverviewFeeds.tsx、admin-web/src/features/audit/actionLabels.ts、server/api/openapi.yaml、server/internal/lifecycle/queue.go、server/internal/service/instance_history.go、server/internal/service/platform_overview.go、server/internal/service/system_status.go、server/internal/service/usage.go、server/internal/http/handler/platform.go、server/internal/http/handler/system_status.go、server/internal/store/migrations/20261202000000_operations_tenant_created_idx.sql、server/internal/store/queries/instances.sql、server/internal/store/queries/platform.sql、server/internal/store/queries/usage.sql

本文整理 Admin Web 的四项调整：控制台视觉（间距、标题、指标条）、租户区左侧导航按"管理意图"重新分组、租户管理员概览页补齐租户级动态与系统状态汇总、超级管理员平台概览页（`/platform`）重构为跨全部租户的全平台统计与底层基础设施看板。仍以 t3code `apps/web` 的组件与令牌为基准，不引入新的视觉体系（AGENTS.md §4.3）。

阶段归属（PRD §17.1）：Admin Web 的 P0 页面均已交付，本文是体验改进；新增接口按 AGENTS.md §3.3 先改 `openapi.yaml`。

## 一、背景与问题

- 导航按技术层次分成"工作区 / 资源 / 配置 / 治理"四组，每组 5–6 项，"配置"组里混着模型、配额、出站策略等不同性质的页面，管理员需要记住页面在哪个技术层次下。
- 租户概览页只有基础设施指标（机器、节点、实例、容量、告警），看不到当前租户内"最近发生了什么"：哪些 Skill 更新了、谁做了什么操作、哪些生命周期任务正在进行或失败、平台服务与租户组件状态如何。
- 超级管理员的平台概览（`/platform`）仅展示租户计数、默认 Runtime 与 Agent 数量，缺少跨全部租户的项目 / 用户、全平台实例状态与运行占用、跨租户运行趋势、各租户资源排行以及平台底层组件状态明细。
- 视觉上指标卡是独立卡片、卡片没有标题分隔、页面标题偏小，信息层次不够清晰。

## 二、目标与非目标

目标：

1. 租户区导航按管理意图分为 6 组，每组 2–6 项，路由、URL、权限保持不变。
2. **明确区分超级管理员平台概览与租户管理员概览的职责与数据边界**：
   - **租户管理员概览（`/t/$tenantSlug`）**：严格只展示当前所处租户下的机器、节点、实例、配额占用、Skill / MCP / 插件、运行趋势、本租户容量、隔离后的系统状态（`platform` 汇总项 + 本租户项）以及本租户最近任务 / 最近更新 / 最新审计动态。
   - **超级管理员平台概览（`/platform`）**：展示跨全部非系统租户的全平台租户、项目与用户、全平台实例与运行占用、近 7 / 30 天跨租户运行趋势与唤醒成功率、各租户实例与资源排行、平台底层组件明细状态（`database`、`queue`、`tunnel`、`model_gateway`、`object_store`、`registry`、`image_build`、`pool_targets`）以及待审注册申请、Runtime 版本与 Agent 目录动态。
3. 统一控制台间距与层次：指标条、卡片标题栏、页面标题；审计动作码提供中英文映射并由审计页与概览共用。

非目标：

- 不改平台管理区（`/platform/*`）的侧边栏导航结构，它已有独立分组与醒目标识（PRD §10.2.14）。
- 不改路由结构与 URL，已分享的链接继续有效。
- 不改变角色与数据隔离边界；管理员界面仍不提供"进入实例"入口（PRD §10.2.3）。

## 三、租户区导航分组

| 分组（zh-CN / en-US） | key | 页面 |
| --- | --- | --- |
| 工作台 / Workspace | `workspace` | 概览、项目 |
| 智能体资源 / Agent resources | `agentResources` | Skill、MCP 与插件；Agent 版本；模型（供应商与密钥、模型网关、路由组、模型网关插件、模型 API Key） |
| 组织与权限 / Organization & access | `organization` | 用户、服务账号 |
| 运行与环境 / Runtime & environment | `environment` | 实例；机器（执行目标、节点）；自定义镜像；实例规格；生命周期策略；网络出站策略 |
| 记录与统计 / Records & analytics | `records` | 用量、审计日志 |
| 系统设置 / System settings | `tenantSystem` | 配额、租户设置 |

规则：

- 实例放在"运行与环境"，与机器、规格、生命周期相邻；配额放在"系统设置"，作为租户级上限。
- 分组只影响侧边栏与命令面板的顺序，按角色过滤沿用 `visibleNav` 与 `can()`；组内无可见项时整组不显示。项目管理员看到的是"工作台（项目）+ 运行与环境（自定义镜像）+ 记录与统计（用量）"子集，审计员看到的是"记录与统计（用量、审计日志）"。
- 平台区已有 `runtime`、`system` 分组 key，租户区使用 `environment`、`tenantSystem` 避免文案冲突。
- 侧边栏顶部增加"搜索"入口，打开现有 ⌘K 命令面板，不另做搜索。

## 四、双层概览页设计

### 4.1 租户管理员概览（`/t/$tenantSlug`）

自上而下分为四行：页面标题 → 指标条（5 格：执行目标、节点、实例、运行中占用、能力与工具）→ 本租户运行趋势（7 / 30 天切换 + 唤醒耗时与唤醒成功率）+ 租户告警（2:1）→ 本租户实例状态分布（环形图）+ 各机器容量 + 系统状态（1:1:1）→ 底部三栏（最近任务、最近更新的 Skill / MCP / 插件、最新动态，1:1:1）。

| 区块 | 内容 | 数据来源 | 可见条件 |
| --- | --- | --- | --- |
| Skill / MCP 指标 | 本租户条目总数与"已启用"数，作为指标条第 5 格 | `listSkills`、`listMcpServers`、`listAgentPlugins` | `capabilities.view` |
| 趋势与唤醒指标 | 本租户近 7 / 30 天切换；今日唤醒次数、所选区间平均唤醒耗时与唤醒成功率 | `getDailyUsage`（`days=7\|30`） | `dashboard.view` |
| 实例状态分布 | 本租户环形图：运行 / 休眠 / 停止 / 失败 / 其他 | `getInstanceStats.by_state` | `instances.view` |
| 系统状态 | 严格按租户隔离：始终只返回平台服务汇总项 `platform` 与本租户 `targets`、`model_gateway`、`egress` | `getSystemStatus` | `dashboard.view` |
| 最近任务 | 本租户最近 6 条生命周期操作；默认只看人工发起（`actor_type=user`），可切换查看全部（含系统任务） | `listOperations` | `instances.view` |
| 最近更新的 Skill / MCP / 插件 | 三类条目合并按 `updated_at` 倒序 6 条 | `listSkills`、`listMcpServers`、`listAgentPlugins` | `capabilities.view` |
| 最新动态 | 本租户近 7 天审计记录 6 条，本地化动作名，失败标红点 | `listAuditLogs` | `audit.view` |

### 4.2 超级管理员平台概览（`/platform`）

与租户概览共享统一的四行视觉骨架，但数据全部面向跨租户治理与平台底层运维：

1. **全平台 5 格指标条**：租户数（正常 / 已暂停）、全平台项目与活跃用户数、全平台实例总数（运行 / 休眠 / 停止）、全平台运行占用（vCPU / 内存与全平台机器就绪数）、默认 Runtime 与 Agent 目录数。
2. **跨租户运行趋势 + 平台告警（2:1）**：跨全部非系统租户汇总的近 7 / 30 天每日运行时长柱状图、今日全平台唤醒次数、区间平均唤醒耗时与唤醒成功率；右侧集中列出无默认 Runtime、被拉黑的 Runtime 版本、暂停中的租户、待审批新租户注册申请、底层组件降级、异常执行目标、失败实例与近 24 小时失败的自定义镜像构建。
3. **全平台状态与排行三栏（1:1:1）**：全平台实例状态环形图、各租户实例与资源排行（Top 6 租户的项目数、运行 / 总实例数、vCPU / 内存与租户状态，支持跳往租户管理）、平台底层组件状态明细（控制面数据库、生命周期任务队列、隧道接入网关、模型网关、对象存储、内置镜像仓库、镜像构建服务、平台资源池）。
4. **底部治理三栏（1:1:1）**：注册审批待办（跳往 `/platform/signup-requests`）、Runtime 版本状态（跳往 `/platform/runtimes`）、Agent 目录与镜像构建队列摘要（跳往 `/platform/agents` 与 `/platform/image-build`）。

为避免打开平台概览时触发 `listPlatformProjects` / `listPlatformUsers` 等跨租户明细接口的每次查询审计，平台概览只调用只读聚合接口 `getPlatformOverview`（`ReadOnly` 平台作用域事务，只返回统计数字与租户级汇总，不含用户邮箱或实例详情，不写跨租户查询审计）。

### 4.3 后端接口

| 接口 | 说明 |
| --- | --- |
| `GET /api/v1/operations`（`listOperations`） | 归入独立 `operations` tag，带 `X-OpenGent-Tenant`，按 `(created_at DESC, id DESC)` 游标分页，支持 `status`、`project_id`、`actor_type` 过滤；租户管理员看全租户，项目管理员看所管项目，其他角色 `403`；`Operation` 附带可选 `project_id`、`instance_name` |
| `GET /api/v1/system-status`（`getSystemStatus`） | 带 `X-OpenGent-Tenant`，仅租户管理员（含进入租户视图的超级管理员）可读。**严格多租户隔离**：始终只返回合并后的平台汇总项 `platform`（数据库连通性与 River 队列心跳汇总；River 每 10 分钟刷新心跳，陈旧阈值取 25 分钟）及本租户 `targets`、`model_gateway`、`egress`，不在租户区暴露底层基础设施明细 |
| `GET /api/v1/platform/overview`（`getPlatformOverview`） | 归入 `platform` tag，仅超级管理员可读（非超级管理员 `403`）。在 `ReadOnly` 平台作用域事务中聚合跨全部非系统租户的基础计数、实例状态与运行计算占用、租户与资源池目标/节点就绪数、自定义镜像构建队列计数、近 `days` 天跨租户每日用量与唤醒耗时/失败数、Top 6 租户资源排行，并返回底层组件明细 `system_status`（`database`、`queue`、`tunnel`、`model_gateway`、`object_store`、`registry`、`image_build`、`pool_targets`） |
| `DailyUsage.wake_failed_count` | `GET /api/v1/usage/daily` 与 `PlatformOverview.daily` 共用的 `DailyUsage` 增加可选字段 `wake_failed_count`：当日结束且非用户取消（`status=failed` 且 `error_code<>CANCELLED`）的 `wake` 操作次数 |

## 五、控制台视觉

- 页面标题加粗，宽屏 28px；内容区左右 24 / 40px。
- 侧边栏菜单项高 40px，分组内边距加大；顶部增加搜索入口（使用普通按钮样式并附折叠态 Tooltip，不混入导航菜单项语义）。
- 指标条与卡片标题栏统一为 `gap-5` 与底部分隔线。
- 颜色只用语义令牌，明暗主题与色彩主题沿用现有实现，租户概览与平台概览在深浅色下均通过 axe WCAG AA 检查。

## 六、与 PRD 的同步（v1.43）

1. §10.1 信息架构：按第三节的 6 个分组重排租户区的树；"配置"拆散到"智能体资源 / 运行与环境 / 系统设置"；"用量"与"服务账号"对齐当前独立页面位置。
2. §10.2.1 租户概览：补充 Skill / MCP 指标、7 / 30 天运行趋势与唤醒成功率、实例状态分布、严格租户隔离的系统状态卡片，以及最近任务、最近更新的 Skill / MCP / 插件、最新动态。
3. §10.2.14 平台管理：补齐超级管理员平台概览的跨租户指标条、7 / 30 天全平台运行趋势与唤醒统计、各租户实例与资源排行、底层基础设施组件状态明细与治理待办。
4. §17.1：将控制台导航重排与双层概览补齐（含 `listOperations`、`getSystemStatus`、`getPlatformOverview`）记为已交付基础上的体验改进，不影响既有阶段验收结论。

## 七、评审决议

1. **项目管理员概览与审计可见性**：不向项目管理员展示概览或项目审计，保持 PRD §3.2、§10.1 边界不变。
2. **租户概览与平台概览的严格隔离**：租户区 `GET /system-status` 始终只返回汇总项 `platform`（正常 / 降级）加当前租户相关的机器、模型网关、出站防护状态，不在租户区暴露底层组件细节；数据库、任务队列、隧道网关、对象存储、镜像仓库、镜像构建与平台资源池明细统一归入超级管理员专属的 `/platform` 平台概览（`GET /platform/overview`）。
3. **最近任务的发起方过滤**：`listOperations` 支持可选 `actor_type=user|system` 参数；租户概览"最近任务"默认过滤 `actor_type=user`（只看人工发起），卡片标题栏提供切换开关查看全部（含系统任务）。
4. **唤醒成功率口径**：分母为所选日期范围内已结束且非用户主动取消的 `wake` 操作总数（`succeeded` + `failed 且 error_code <> CANCELLED`）。
