# 客户端与平台融合：本机第一环境、云端环境与按需自动创建（需求与方案）

> 状态：进行中（§9 全部 19 项已随 D-151 定案收口，PR 1–5、步骤 9/10/12、W4 与移动端连接底座均已落地；Web / 桌面端 §7.5 与 §10 四项已于 2026-12-29 完成隔离真机在线实测并闭环 4 项控制面/Runtime 缺陷，余下 2 项 `t3code` 子模块缺陷待独立 `t3code` PR 跟进，M5 移动端完整页面仍随 M5 延期）
> 最后核对：2026-12-29（完成 §7.5 Web/Electron 休眠历史只读验收表与 §10 四项真机在线实测，记录实测数据、主仓 4 项修复闭环与 2 项 `t3code` 独立 PR 跟踪项）
> 关联代码：t3code/apps/web/src/opengent/、t3code/packages/client-runtime/、t3code/packages/opengent-instances/、t3code/apps/server/src/opengent/、server/internal/runtimeagent/、server/internal/oginit/、server/internal/service/、server/internal/lifecycle/、server/internal/domain/、server/api/openapi.yaml

M3 交付的客户端把 OpenGent 的概念（双模式切换、实例、Agent、模型供应商）外挂在 T3 Code 的概念（本机环境、远程环境、Provider）旁边。按 [D-147](decisions.md) 定案，本文给出把两套概念彻底合成一套（**桌面端本机作为第一环境 + 登录后云端环境同屏共存，成员端去“实例”化，原生“添加环境”首卡融入云端创建与按需自动创建**）的需求、设计、跨信任域隔离不变量与分批实施步骤。需求口径以 [PRD v1.63](prd-opengent.md) 为准。

阶段归属（PRD §17.1）：底座隔离、共存切流、界面合并与添加环境融合是对 M3 已交付内容的重构与体验收口；Provider 热生效是 M6 L 阶段 4（运行中更新模型列表）的延伸；移动端复用随 M5。

### 实施进度速查

| 里程碑 / 步骤 | 当前状态 | 关联决策 / 备注 |
| --- | --- | --- |
| 架构与产品定案（零双模式共存、首卡薄插槽、胶囊、术语） | **已定案并同步 PRD v1.60** | [D-147](decisions.md)（部分修订 D-098 / D-108；§9.4 / §9.8 / §9.11 结项） |
| 步骤 0（被动访问不唤醒验证与服务端策略） | **已完成** | [D-141](decisions.md)（普通 Gateway 访问与 `:connect?wake=false` 返回 `409 INSTANCE_UNAVAILABLE`，PRD §5.3.3/§7.4 已同步） |
| 步骤 4（平台派生环境 ID + `pending` 闸门） | **服务端已合入** | [D-118](decisions.md)（#481 及后续 SDK/事件修复；`complete` 切闸与客户端验收归 PR 2） |
| 步骤 5（自有项目与实例目录 `InstanceDirectory`） | **部分已合入** | #483 / `ea19d48e65`；共享实例、W1 核验与 Gateway origins 归 PR 2 |
| 步骤 15（唤醒耗时样本与 `wake_estimate_seconds`） | **服务端与 SDK 已合入** | #480（`t3code/packages/opengent-sdk` 类型已包含该字段）；客户端消费归 PR 4 |
| 统一 Provider 目录 / `ManagedPolicy` / 审批流（§6.10 关联） | **核心已落地** | [D-131](decisions.md) / [arch-capabilities.md](../runtime/arch-capabilities.md)（`getMyProviderConfigs` 可直接供创建前 Agent 预览） |
| PR 1–2（W1 接口、分区存储、云连接源双流并集与 D-118 开闸） | **已实施** | W1 `getInstanceContentAccess` + SSO v2 + 期望 `sid` + `og1:` 分区存储 + 双流并集（`Auth.SSOFlowV2` 须在全部控制面副本升级完成后再开启，见 §6.4 滚动升级约束） |
| PR 3（共存切流、7 项跨信任域护栏、删除双模式组件） | **已实施** | 取消 `ModeChoice` / `ModeSwitcher` / `desktopMode`，4 项跨信任域护栏 + 删除双模式 |
| PR 4（去“实例”界面合并、`ConnectionsSettings` 行 + 侧边栏胶囊 + W2/W3） | **已实施** | 删除 867 行 `OpengentInstancesSection`，接入 W2 预计秒数与 W3 只读视图/精确 `operation.id` 跟踪/409 恢复 |
| PR 5（`AddEnvironmentDialog` 首卡薄插槽 + 按需自动创建 + W5） | **已实施** | 零键盘输入一键创建、配额自愈、绝不登录静默创建、W5 24h 幂等与超窗待确认 |
| 第三 / 四期（条目级热生效、ACP 运行中安装、W4 与移动端复用） | **第三期与 W4 已实施 / 移动端连接底座已落地** | 步骤 9/10/12 已落地（含 `OPENGENT_MODEL_PROXY_URL` 端口锁定与 Codex 热同步无取消回滚；滚动升级期间兼容旧版 Runtime Agent）；**步骤 17 W4** 已落地（`SeenPathsCache` + `useProjectPathSearch` 零 RPC 本地回退 + `ComposerCommandMenu` 采集时间提示 + 手动清除入口，按 §9.15 默认永不过期、除非显式删除或随 W1 清除）；**步骤 14** 已落地 `apps/mobile` 的 `@opengent/instances` `PlatformConnectionSource` 复用底座与单测（完整登录与移动端页面随 M5） |
| §9 全部 12 项待确认项定案与代码收口 | **已定案并实施验证** | [D-151](decisions.md)（7 项实施收口：`9.2`/`9.5`/`9.6`/`9.7`/`9.9`/`9.12`/`9.19`；5 项定案暂缓独立立项：`9.10`/`9.14`/`9.16`/`9.17`/`9.18`；§9 全部 19 项零悬置） |
| §7.5 & §10 Web / 桌面端真机在线实测收口 | **已完成实测与主仓缺陷闭环（2 项 `t3code` 缺陷待独立 PR）** | 2026-12-29 在隔离 Docker Compose + 真实 Runtime（`t3 0.1.18-og-5aff863b67`）+ Chromium / Electron 完成全量在线实测：主仓闭环 4 项缺陷（§6.6 #4 成员密钥/插件/MCP 保护、转移/待吊销启动死锁 `SESSION_REVOKE_FAILED`、`PATCH /tenant-agents/{key}` ACP `capability_sync` 入队、Runtime 默认 `provider_hot_reload` 特征）并完成在线复测 `PASS`；余 2 项 `t3code` 子模块缺陷（休眠缓存列表在 `/` 与侧边栏未展示、`maxRuntimeMode` 锁定下 `managedProjection.ts` 误拒 `qwen-code`）已定位并列为独立 `t3code` PR 跟踪项 |

### 章节目录

[一、背景与问题](#一背景与问题) · [二、目标与范围](#二目标与范围) · [三、概念模型](#三概念模型) · [四、需求](#四需求) · [五、业务操作逻辑](#五业务操作逻辑) · [六、设计](#六设计)（[6.2 环境 ID](#62-平台掌握环境-id) / [6.4 连接源](#64-实例连接源) / [6.13 休眠与唤醒体验](#613-休眠与唤醒体验补齐借鉴-vmbridge)）· [七、实现流程](#七实现流程)（[7.4 分期与步骤](#74-分期与步骤) / [7.5 测试](#75-测试)）· [八、不做的事](#八不做的事) · [九、待确认](#九待确认) · [十、未验证项与风险](#十未验证项与风险) · [十一、对 PRD 与文档的影响](#十一对-prd-与文档的影响)

## 一、背景与问题

### 1.1 成员现在的路径

从"想用某个 Agent"到发出第一条消息，成员要走 8 步：登录并选租户 → 创建实例（名称、项目、规格、机器、镜像）→ 等待创建 → 点"进入"（配对）→ 添加项目（选目录或克隆）→ 新建线程 → 选 Provider 与模型 → 发送。

途中要理解 9 个词：租户、项目（平台的）、实例、规格、机器、环境、项目（T3 的）、Provider、模型。其中"实例"与"环境"是同一个东西的两个名字，"项目"是两个东西共用一个名字。

### 1.2 结构上的问题

以下各项都在代码中核对过，客户端路径相对 `t3code/`。

| 编号 | 问题 | 位置 | 后果 |
| --- | --- | --- | --- |
| Q1 | 实例与环境的对应关系存在四张 localStorage 表：实例→环境、环境→账号、origin→实例、实例→最后线程 | `apps/web/src/opengent/enterInstance.ts`、`environmentScope.ts`、`gateway.ts` | 平台不知道 `environment_id`，客户端要先配对才知道；换设备、清缓存、实例重建后映射丢失或错位 |
| Q2 | 实例进入一次后成为"用户保存的环境"，始终启用 | `enterInstance.ts` | 连接监督器一直重连。Gateway 对所有者任何带平台令牌的请求都会唤醒休眠实例（`server/internal/service/instance_access.go`），所以客户端开着时：点"休眠"后实例会被重连唤醒；启动客户端会唤醒所有进入过的休眠实例。**按代码路径推出，尚未复现**；这是改动前基线，第二期步骤 6 按 6.4 改为被动访问不唤醒 |
| Q3 | 连接监督器不认识实例状态 | `instanceWakeups.ts`、`environmentConnection.ts`、`instanceThreadLookup.ts` | 休眠、唤醒、重启都被当作传输故障，外围靠等待 30 秒和重试 60 次补 |
| Q4 | 实例列表是侧边栏组件的 state | `OpengentInstancesSection.tsx` | 实例区与环境列表并列，同一个东西显示两处；移动端无法复用 |
| Q5 | 平台吊销 T3 会话后要用户重新"进入" | `enterInstance.ts` | 监督器停在鉴权失败，不会自己恢复 |
| Q6 | 实例内 Provider 的凭据与端点写在 T3 进程的环境变量里 | `server/internal/runtimeagent/config.go` 的 `Expand` | 新增一种协议的模型来源、端点变化都要重启实例（`models.go` 的 `putModels` 返回 `restart_required`）；ACP Agent 的启用要等下次启动 |
| Q7 | 成员侧没有"选 Agent"的入口 | `OpengentCreateInstanceDialog.tsx` 只有名称、项目、规格、机器、镜像 | 成员要先建好实例、进入之后，才知道里面有哪些 Agent 和模型 |
| Q8 | 实例创建之前，客户端拿不到完整的"可用 Agent 与模型" | `listMyModelKeyModels` 只按模型网关的路由组列出（`server/internal/service/model_virtual_key.go`） | 租户没用模型网关、或 Agent 是 ACP Agent 时，列表为空或不全 |

T3 自己的做法可以对照：SSH 远程环境是在远程机器上运行一个 T3 server，Provider 装在远程、在远程运行，本机只是界面（`t3code/docs/user/remote-access.md`）。平台实例与它是同一种东西，差别只在线路和 Provider 由谁安装。

## 二、目标与范围

### 2.1 目标

| 编号 | 目标 |
| --- | --- |
| T1 | 桌面端开箱即用本机作为第一环境，登录平台后云端环境自然共存；成员无需理解实例、双模式、规格与机器即可开始云端工作 |
| T2 | 成员客户端彻底去“实例”化：每个云端环境只在统一环境体系中出现一次，完整管理在连接设置页、主界面以轻量胶囊感知 |
| T3 | 客户端开着不妨碍云端环境休眠；换设备后无需重新“进入”；登出或平台离线不影响本机第一环境工作 |
| T4 | 管理员新增模型来源或启用 Agent 后，运行中的云端环境不重启即可使用（范围见 5.4） |
| T5 | 对上游核心的改动控制在可列举的薄插槽内（`OPENGENT_REMOTE=0` 零侵入），其余放在 `packages/opengent-*` 与扩展层 |

### 2.2 不在范围内

- 不把 Provider、实例、环境合并成一个对象（理由见 3.4）。
- 不新增 T3 连接线路类型，不实现 T3 Connect 的 relay 协议。
- 不在个人桌面端提供“租户运行时动态隐藏本机环境”的伪合规开关（[D-147](decisions.md)）：合规由服务端资源流向策略执行，设备级纯云端走 OpenGent Web 或 MDM/企业受管包（复用上游 `isLocalEnvironmentDisabled()`）。
- 不在登录平台或打开客户端时后台静默创建云端环境（防耗尽配额与隐性算力开销）。
- 不在成员自己的 SSH 机器上自动安装 Agent：D-098 已取消成员自助 SSH 机器。
- 不改空闲休眠判定规则；Gateway 的访问唤醒已按 D-141 收窄为被动访问不唤醒（`409 INSTANCE_UNAVAILABLE`），成员显式唤醒与预览不变。
- 跨信任域互联与访客链接（本机与云端环境之间禁止建立 `peer_environment_links`）。

## 三、概念模型

### 3.1 概念对照

规则（[D-147](decisions.md)）：**成员客户端彻底去“实例”与“双模式”概念，统一使用 T3 的“环境”体系；“实例”仅保留在 Admin Web、OpenAPI 与 `ogctl` 运维语义中。**

| OpenGent 平台概念 | 对应的 T3 概念 | 成员客户端显示用词 | Admin Web / API 用词 | 权威来源 |
| --- | --- | --- | --- | --- |
| 桌面本机 Runtime | 主环境（Primary） | **本机（第一环境）** | — | 桌面主进程 |
| 实例（`ins_…`） | 平台托管环境 | **云端环境**（共享标“共享”） | **实例（Instance）** | 平台实例目录与事件流 |
| 平台的项目（`project_id`） | 无（资源归属分组） | **团队空间（Team space）**（分组标题写 `<租户> · <空间名>`） | **项目（Project）** | 平台 |
| 实例内工作目录 / 仓库 | Project | **项目（Project）**（独占该词） | Workspace | Runtime |
| 平台账号、租户 | 账号 | 账号菜单、租户切换（常驻） | 账号、租户 | `@opengent/auth` |
| Agent（Claude Code、Codex、ACP） | Provider | Provider | Agent / Driver | 实例 `ManagedPolicy` + 平台目录 |
| 模型供应商、模型网关路由组 | Provider 模型来源 | 模型选择器里的模型 | 模型网关 / 供应商 | 平台 |
| Skill、MCP、Agent 插件 | T3 同名设置 | 原设置页，标注“来自组织” | 能力中心 | 平台下发 + 成员开关 |
| 规格、镜像、休眠、快照 | 环境的属性与操作 | 环境行菜单与详情（连接设置页 / 侧栏胶囊 Popover） | 实例规格与生命周期 | 平台 |
| 执行目标、机器 | 无 | 默认折叠进高级选项，调度器自动选择 | 执行目标 / 机器 | 平台 |

### 3.2 关系

```mermaid
erDiagram
    DESKTOP_CLIENT ||--o| LOCAL_ENVIRONMENT : "第一环境(本机)"
    DESKTOP_CLIENT ||--o{ PERSONAL_REMOTE_ENV : "自添 SSH/配对"
    TENANT ||--o{ TEAM_SPACE : "包含(平台项目)"
    TEAM_SPACE ||--o{ CLOUD_ENVIRONMENT : "成员的云端环境"
    CLOUD_ENVIRONMENT ||--o{ PROVIDER : "平台下发"
    CLOUD_ENVIRONMENT ||--o{ T3_PROJECT : "工作目录(项目)"
    T3_PROJECT ||--o{ THREAD : "线程"
    THREAD }o--|| PROVIDER : "每个线程选一个"
    PROVIDER }o--|| MODEL_SOURCE : "模型来源"
```

`TEAM_SPACE` 对应平台侧的 `Org Project`（成员、配额、密钥、模型来源的归属单元），成员端称“团队空间”；`T3_PROJECT` 是环境里的工作目录，在成员端独占“项目”一词。

### 3.3 不变量

1. 平台是“实例 ↔ 云端环境”对应关系的权威来源，连接一律从平台读 `environment_id`；设备只为缓存核验与撤权清理保存分区索引（6.4），展示和连接都以当前授权为准。
2. 云端环境是平台托管条目：用户不能从 T3 移除，不写入已保存环境存储，登出或明确失权即从注册表移除并清理云分区；本机第一环境与个人远程环境属个人分区，永不受平台登出或撤权清理影响。
3. 客户端只连接 `running` 且 `environment_id_pending === false` 的云端环境；后台重连与浏览缓存不唤醒，唤醒只来自用户显式动作。
4. 界面上的连接状态 = 实例状态与连接状态的组合，由纯函数 `instanceConnectionPresentation` 给出。
5. 云端环境内的 Provider 条目只由平台写入（D-131 `ManagedPolicy`）；实例内只有占位凭据（D-057），真实 Key 不进入实例；本机环境保留上游行为并可按服务端 `allow_model_virtual_keys` 策略接入 D-098。
6. 创建前看到的可用 Agent 与模型预览（复用 D-131 `getMyProviderConfigs` / 后续 `listProjectAgents`）与云端环境启动后的 Provider 列表口径一致。
7. **双流并集不变量**：桌面端 `PlatformConnectionSource` 将本机注册流与云端注册流独立保活后求并集（`latestLocal ∪ latestCloud`）发射；任一侧瞬断、登出或拓扑读取失败不得导致另一侧条目消失而被 `reconcilePlatform` 误清。
8. **跨信任域隔离不变量**：本机/个人远程（`unmanaged`）与组织云端（`opengent:<tenantId>`）之间，强制隔离 `logicalProjectKey` 项目合并、禁止跨环境草稿负载均衡（`needsLoadBalancing`）、禁止 PR 探测借用本机宿主（`lendHostProject`）、禁止建立 `peer_environment_links` 跨信任域直连。
9. **草稿按环境拆流持久化不变量**：`composerDraftStore` 在持久化适配层按 `environmentId` 分流，云端草稿落盘于 `og1:` 物理分区并纳入 W1 清理账本，本机草稿留在原存储，互不串写、互不误删。
10. **主环境与默认目标分离不变量**：桌面端 `primaryEnvironmentId` 始终为本机；新线程默认目标按“当前环境 → 项目所属环境 → 上次使用 → primary”解析，云目标不可用或休眠时严禁静默回退到本机。
11. **本机可用性保护不变量**：平台不可达、登录失效或最低版本门禁（`OpengentUpdateGate`）仅挂起云端连接源并内联提示，绝不阻断或锁死桌面端本机第一环境。

### 3.4 为什么 Provider 不等于实例

- 实例的大小由项目决定（仓库、依赖、构建、测试），不由 Agent 决定。一个 Provider 一个实例时，同一个仓库用两个 Agent 就要两个都能跑构建的实例。
- 两个实例是两份克隆。一个 Agent 没提交的改动，另一个看不到。
- T3 的项目与线程归属环境，同一个仓库的线程会分散在两个环境下。
- 规格、镜像、沙箱等级、出站策略、快照、休眠策略都是按工作区定的，与 Provider 无关。
- 现有实现里一个实例已经同时带 Claude Code、Codex 和已安装的 ACP Agent（`config.go` 的 `Expand`）。限制只是"同一种协议只有一个模型来源"。

成员想要的"选了 Agent 就有环境"，由第 5.1 节的入口实现，底层不合并。

## 四、需求

"期"对应第七节的分期。验收一栏是可观察的结果。

### 4.1 云端环境

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| ENV-1 | 桌面端以本机为第一环境，登录后与云端环境（自有及共享）共存于统一环境体系；完整管理行在连接设置页，侧边栏底部仅留单行轻量云状态胶囊 + Popover | PR 4 | 侧边栏无 867 行独立实例区；每个云端环境状态与操作入口唯一且清晰 |
| ENV-2 | 实例与环境的对应关系由平台给出；客户端只为缓存核验与清理保存分区索引，不据此展示或连接 | PR 2 | 清除本地存储后重新登录，云端环境列表与线程归属正确 |
| ENV-3 | 新设备登录后，运行中的云端环境不需要“进入/配对”就能看到线程 | PR 2 | 新浏览器资料登录，运行中云端环境的线程直接出现 |
| ENV-4 | 客户端只连接运行中的云端环境，后台重连不唤醒 | PR 2 | 客户端开着时点休眠，实例保持休眠；启动客户端后审计中没有 `reason=access` 的唤醒。完整验收见 7.5 |
| ENV-5 | 云端环境休眠时，本设备已有的线程列表与正文可只读查看，标注状态与缓存范围；不连接实例 | PR 4 | 重开客户端后打开已缓存的线程能读到缓存正文；缺页不唤醒，见 7.5 |
| ENV-6 | 只读打开缓存不是进入环境；明确点“唤醒并继续”、要求取回未缓存历史、新建并开始等需要 Runtime 的动作才发起唤醒。已停止环境需显式启动 | PR 4 | 5.3 与 7.5 的矩阵逐项通过 |
| ENV-7 | 连接状态覆盖 PRD C9 的全部状态，由实例状态与连接状态共同决定 | PR 4 | 每个状态有对应的显示与单元测试 |
| ENV-8 | 平台吊销会话后客户端自动恢复（带单实例 60 秒冷却与 3 次上限，耗尽后连接设置页展示手动重连入口） | PR 2 / D-151 | 管理端吊销或 T3 返回 `blocked(authentication)` 后自动淘汰旧凭据重配；耗尽后展示「重新连接」按钮 |
| ENV-9 | 显式登出、切换账号时立即作废并清理旧云分区；切换租户保留各租户分区，由 W1 后台核验；获知该环境授权失效 / 已被删除时移除对应云环境、凭据、缓存与云草稿；**全过程零触碰本机第一环境与个人远程环境数据** | PR 2 / PR 3 | 逐场景检查云分区与本机存储；登出后本机草稿、线程与连接完好，见 7.5 |
| ENV-10 | 云端环境的生命周期操作（休眠、重启、停止、快照、重建、分享、删除等）在连接设置页环境行菜单与侧边栏云状态胶囊 Popover 中可达 | PR 4 | PRD §11.4.2 列出的操作均可达 |

### 4.2 Provider

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| PRV-1 | 实例内的 Provider 由平台下发，成员只读（保持 C7、R7、R8） | 现状 | 成员修改 `providerInstances` 被服务端拒绝 |
| PRV-2 | 模型网关条目的协议新增，在运行中的实例里不重启即出现，不中断进行中的回合 | 三 | 管理员为项目新增一个协议的路由组后，运行中实例的模型选择器出现对应 Provider |
| PRV-3 | 租户启用 ACP Agent 后，运行中的实例安装它并出现对应 Provider；安装失败给出原因，不影响其他 Provider | 三 | 启用 Qwen Code 后不重启即可新建它的线程 |
| PRV-4 | Provider 被移除后不能再选择；进行中的回合按现有规则处理 | 三 | 移除后模型选择器不再列出 |
| PRV-5 | 不能热生效的变更（含兼容单连接模型供应商运行时变更与 `instance_model_gateway` 切换），服务端持久化 `model_restart_required_at`，客户端在环境行提示「模型配置重启后生效」并提供一键「重启」入口 | 三 / D-151 | 5.4 中标为「重启」的变更均落盘 `model_restart_required_at` 并展示提示与重启按钮 |
| PRV-6 | 实例创建之前，成员可以看到项目可用的 Agent 与模型 | 三 | 新接口返回的列表与实例启动后的 Provider 列表一致 |
| PRV-7 | （已由 D-131 / 9.3 定案）远端展示组织 Agent 目录卡片，已开通可启用并受 `ManagedPolicy` 锁定，未开通支持一键审批申请（`provider_enable_requests`） | 三 | 目录卡片与审批申请链路回归通过；写审计 |
| PRV-8 | 本机使用组织模型（D-098）与实例内使用组织模型，用同一个判断函数和同一个展示组件 | 三 | 两处显示一致 |

### 4.3 原生“添加环境”融合与按需自动创建

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| START-1 | 在 T3 原生 `AddEnvironmentDialog` 首卡薄插槽提供“云端环境”创建（仅单空间时零键盘输入一键创建，附 `getMyProviderConfigs` 可用 Agent 与配额只读摘要）；名称自动生成，规格/机器/镜像折叠进高级选项 | PR 5 | `routeTarget` / `prefill` 上下文排他不渲染云卡；未登录态提供可发现登录引导；高级选项可展开 |
| START-2 | 明确云端工作意图（Web 空状态一键开始、`CommandPalette` 在云端添加项目、新线程切云端且无可用环境）触发“复用优先 → 无可用按默认规格自动创建”，严禁在登录时静默创建 | PR 5 | 规则表 5.1.1 逐项通过；桌面登录零静默创建审计 |
| START-3 | 自动创建与手动新建云端环境走同一 `createInstance` 接口与同一条审计，绑定 W5 24h 幂等意图；显式在 `AddEnvironmentDialog` 点“新建云端环境”允许在已有环境外新增独立环境 | PR 5 | 断网重入不产生双份实例；显式新建可创建第二个独立云端环境 |
| START-4 | 准备过程分阶段显示（创建、启动、连接、准备项目），可取消且不留下半连接状态 | PR 5 | 每个阶段有文案与进度；取消后已建环境保留在目录中 |
| START-5 | 完成后落在新线程草稿框，目标环境与所选模型已绑定，等待期间输入的草稿内容保留且不自动发送 | PR 5 | 就绪后不需重选环境即可发送；草稿不丢失、不误落本机 |
| START-6 | 失败（含 `QUOTA_EXCEEDED`）时说明原因并给出就地动作（如列出可休眠环境一键休眠后继续，见 5.7） | PR 5 | 5.7 每一行均有对应界面与用例 |
| START-7 | Web 端 0 云端环境空状态直接提供一键开始卡片；桌面端首次启动直进本机第一环境，侧边栏云胶囊引导登录/创建第一个云端环境 | PR 3 / PR 5 | 替代旧的 `OpengentModeChoice` 与“引导创建第一个实例” |

### 4.4 界面与管控

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| UI-1 | 成员客户端用词按 3.1（本机 / 云端环境 / 团队空间 / 项目），彻底取消双模式切换器与首次模式选择 | PR 3 / PR 4 | 界面上“项目”只指 T3 工作目录；无 `ModeChoice` / `ModeSwitcher` |
| UI-2 | 跨信任域硬护栏：切断本机与云端之间的 `logicalProjectKey` 合并、`needsLoadBalancing`、`lendHostProject` PR 借用与 `peer_environment_links` | PR 3 | 本机与云端同名仓库分列显示，草稿与 PR 探测互不串域 |
| UI-3 | （可选）租户策略中不常变的限制经 T3 托管策略 `/etc/t3code/policy.json` 下发（核心已随 D-131 落地） | 四 | 见 6.10 |

### 4.5 非功能需求

| 编号 | 需求 |
| --- | --- |
| NF-1 | 安全：实例内仍然只有占位凭据；条目的环境变量里不出现真实 Key；成员不能修改 Provider 条目；R8 的包装脚本与订阅凭据清理不变 |
| NF-2 | 审计：新增的写操作（成员启用 Agent、环境 ID 发布命令 `complete` / `pending`，见 6.2）写审计；自动创建实例与手动创建记录相同 |
| NF-3 | 模式隔离：本地模式的行为与上游一致，不依赖平台（PRD §11.4.6、§11.10） |
| NF-4 | 上游改动：对 `packages/client-runtime` 与 `apps/server` 核心的改动逐条列在 6.12，合并上游时按清单回归 |
| NF-5 | 兼容：旧客户端（配对方式）在一个版本内继续可用；旧 Runtime 不支持新的下发方式时，退回现有做法并返回 `restart_required` |
| NF-6 | 多语言：新增文案同时提供 `zh-CN` 与 `en-US` |

## 五、业务操作逻辑

### 5.1 成员：添加云端环境与按需自动创建

取消独立平行的“选 Agent 即开始”向导弹窗，改为两类清晰意图共用底层编排 `ensureEnvironmentAndStart`（6.8）与 W5 幂等账本：

1. **显式新建云端环境（`AddEnvironmentDialog` 首卡薄插槽）**：
   - 桌面端已登录时首卡默认选中“云端环境”，其后依次为 SSH / 远程链接；未登录时“云端环境”排在后面并提供登录引导；Web 端直接展示云端创建表单；`routeTarget` / `prefill` 上下文排他不渲染云卡。
   - 表单主视图仅展示：所属团队空间（仅 1 个时只读免选；多个时默认上次使用且必须可见确认）、可用 Agent 预览（复用 D-131 `getMyProviderConfigs`）与配额余量；名称自动查重生成，规格（租户默认）、机器（`auto`）、镜像（空间/平台默认）折叠进“高级选项”。允许在已有环境外新增独立云端环境。
2. **按需自动创建（仅限明确云端工作意图，严禁登录静默创建）**：
   - 精确触发点：① Web 端 0 环境空状态一键开始（克隆 Git 仓库 / 空白云端对话）；② `CommandPalette` 添加项目时选择“在 `<团队空间>` 云端打开”；③ 新线程草稿（`BranchToolbar`）切到云端且该团队空间无可用自有环境。
   - 提交前在按钮上方明确告知结论（例如“将复用云端环境 `backend-dev`（已休眠，预计唤醒约 12 秒）”或“将在「研发部」创建云端环境（默认 2C4G，占用 1 个配额）”），成员确认后执行 5.1.2 让环境就绪并落入原生新线程草稿框。

#### 5.1.1 环境选择规则（适用于按需自动创建路径）

按顺序判断，命中即止（仅在目录加载完整且无请求错误时判定，避免网络瞬断导致误创）：

| 顺序 | 条件 | 结果 |
| --- | --- | --- |
| 1 | 成员明确选了一个云端环境 | 校验权限与兼容性后用它 |
| 2 | 成员选的代码来源是某个已有云端环境里的 T3 项目 | 用那个环境 |
| 3 | 该团队空间下成员自己的云端环境中，恰好一个处于可用状态 | 用它 |
| 4 | 有多个可用云端环境 | 优先选 `running` 且最近活跃的，其余列出供改选 |
| 5 | 确认没有可用自有云端环境 | 不传 `instance_class` 由服务端解析租户默认规格（D-151 §9.5），名称自动生成 |

"可用状态"为明确集合：`running`、`hibernated`、`hibernating`、`stopped`、`stopping`、`starting`、`waking`、`restarting`、`snapshotting`、`rebuilding`、`pending`、`provisioning`（进行中的状态等待其完成）。`failed`、`unavailable`、`reclaiming`、`delete_pending`、`deleting`、`archived`、`purged` 不参与复用；用服务端状态全集驱动表测。共享给成员的实例是只读的（仅 `orchestration:read`、可选 `filesystem:read`），不进入“新建并开始”的候选，只能在环境列表中只读查看。按 D-151 §9.6：按需自动创建路径默认复用并在提交前展示复用/新建结论供切换团队空间或改选其他候选；显式 `AddEnvironmentDialog` 首卡走 `forceCreate: true` 新增独立云端环境。

#### 5.1.2 让环境进入运行

| 实例状态 | 动作 |
| --- | --- |
| `Running` | 直接连接 |
| `Hibernated` | 调 `:wake`，等待 |
| `Stopped` | 调 `:start`，等待（这是用户明确发起的动作） |
| `Pending`、`Provisioning`、`Starting`、`Waking`、`Restarting`、`Snapshotting`、`Rebuilding`、`Hibernating` | 等待平台事件，不发起操作 |
| `Stopping` | 等待进入 `Stopped`，再按上面 `Stopped` 一行继续已确认的启动意图（调 `:start`） |
| `Failed` | 停止并显示原因，提供"重试"与"改用新环境" |

### 5.2 打开客户端时

| 实例情况 | 客户端行为 |
| --- | --- |
| 运行中，本设备存有可用的会话 | 经 6.13 W1 核验通过后，按返回的权限（owner / share）复用相应会话自动连接 |
| 运行中，本设备没有会话或会话被拒 | 经 6.13 W1 核验通过后，向平台取一次连接凭据，换成会话后连接；失败按退避重试 |
| 非运行中，本设备连接过 | 经 6.13 W1 只读核验通过后显示授权范围内的缓存线程与实例状态，不连接实例 |
| 非运行中，本设备没连接过 | 只显示环境行与状态 |

### 5.3 实例状态与界面

状态名以 PRD §5.2 为准。下表的“点环境”指明确进入实例做在线工作；单纯打开线程阅读本设备缓存不在此列。缺少正文或较早的页时，显示本机可读的范围和显式唤醒入口，不替用户唤醒。

| 实例状态 | 显示 | 自动行为 | 所有者点环境时（共享接收人：运行中按当前授权在线读取；非运行时只读本机缓存，缺页才提示“等待所有者唤醒”；不发任何生命周期请求） |
| --- | --- | --- | --- |
| `Running` | 已连接 / 重连中 | 连接并保持 | 正常使用 |
| `Hibernated` | 已休眠 | 不连接 | 唤醒，就绪后连接 |
| `Hibernating` | 休眠中 | 断开 | 等休眠完成后可以唤醒 |
| `Stopped` | 已停止 | 不连接 | 显示"启动"按钮，不自动启动 |
| `Pending`、`Provisioning` | 创建中 | 等待 | 显示进度 |
| `Starting`、`Waking` | 启动中 / 唤醒中（带进度） | 就绪后立即连接 | 显示进度 |
| `Restarting` | 重启中 / 升级中 | 断开，就绪后立即连接 | 显示进度 |
| `Snapshotting` | 快照中 | 等待 | 显示进度 |
| `Rebuilding` | 重建中 | 等待 | 显示进度 |
| `Failed` | 失败（带原因） | 不连接 | 重试、删除 |
| `Stopping` | 停止中 | 断开 | 显示进度，完成后按 `Stopped` |
| `Reclaiming` | 回收中 | 断开 | 显示进度 |
| `Unavailable` | 不可用（带原因） | 不连接 | 显示原因与“刷新状态”入口（只重读目录，不发生命周期请求；服务端 `:retry` 只接受 `failed`） |
| `DeletePending` | 待删除（带剩余时间） | 不连接 | 撤销删除 |
| `Deleting` | 删除中 | 不连接 | 无操作；不出现在“新建并开始”的候选 |
| `Archived` | 不在环境列表中，只在实例管理页 | — | 恢复 |

在已休眠的环境里准备继续工作时（D-151 §9.12）：W3 只读历史视图不渲染输入框且零派发；草稿切换云端或等待唤醒期间已输入的草稿严格绑定发起时的草稿/线程/项目/账号上下文并原地保留，就绪或重连后**绝不自动发送**，始终由成员显式点击发送。

### 5.4 Provider 变更的生效时机

"现状"来自 `models.go` 的 `putModels` 与 `runtime/arch-platform.md`。

| 变更 | 现状 | 目标 |
| --- | --- | --- |
| 路由组内模型增减（模型网关） | 热生效 | 不变 |
| 新增一种协议的网关条目（例如首次为项目发布 `responses` 路由组） | 重启 | 热生效 |
| 网关条目的端点变化 | 重启 | 新回合生效 |
| 移除一种协议的网关条目 | 重启；租户策略可选立即清空模型列表 | 立即不可选，条目移除 |
| 启用 ACP Agent | 下次启动 | 运行中安装并热生效 |
| 停用 ACP Agent | 下次启动 | 立即不可选；制品保留到下次启动清理 |
| 旧的模型供应商（非网关）的运行时变更与 `instance_model_gateway` 模式切换 | 重启（`/p/` 凭据代换改 Key 在线生效） | **保持重启（D-151 §9.7）**：第一版不纳入热生效；持久化 `model_restart_required_at`、遵循 `model_gateway_restart_changes` 并在环境行展示「重启后生效」与一键重启 |
| Claude Code、Codex 的版本切换 | 下次启动（Docker、SSH 用制品；K8s 只能换镜像） | 不变 |
| 引入 Runtime 镜像不支持的新 Agent 种类 | 发布新 Runtime 版本后重建 | 不变 |

最后两行不变的原因：运行中的 Pod 不能改镜像和挂载；每个 ACP Agent 的包装脚本与系统级设置是 root 所有、打在镜像里的，用来拦截订阅登录（R8）。

### 5.5 休眠与活跃

- 客户端连接着的实例不会空闲休眠，这是现有规则（`runtime/spec-lifecycle-policy.md`）。本文不改。
- 成员点“休眠”后，客户端断开实例并停止重连。浏览本机历史不改变实例状态；成员明确选择继续工作时才发起唤醒。
- 定时任务到点唤醒实例时（现有能力），客户端在唤醒过程中等待、不发起连接；实例目录确认 `running` 且 W1 通过后，按 5.2 自动连接（已发布条目显式 `setEnabled(true)`，见 6.4）。
- 客户端常开但无活跃会话时，Gateway 不再把空转 WebSocket 与被动客户端建连/只读同步请求算作活跃，实例超过空闲超时后会正常自动休眠并切换至只读缓存视图（2026-12-31 修订原 D-151 §9.10 口径）。

### 5.6 登出、切换、共存与多设备

| 操作 | 结果 |
| --- | --- |
| 登出 | 该账号的全部云端环境从列表消失，本地的云端凭据、缓存与云端草稿按 W1 账本清除；**桌面端本机第一环境、本机草稿与个人远程环境零影响**（桌面共存态优先做云作用域局部卸载，避免无谓整页重载打断本机编辑；当前路由正处于被撤云环境时跳回本机/首页） |
| 切换租户 | 云端环境列表换成新租户的云端环境；旧租户分区不作废、不清理，其缓存在切回或后台核验时按 6.13 W1 处理；本机第一环境保持不变 |
| 平台不可达 / 桌面离线 | 桌面本机第一环境照常工作；云端环境按 9.13 进入只读/待核验状态，不阻塞启动 |
| 客户端版本低于平台最低要求（`OpengentUpdateGate`） | 仅挂起云端连接源并在云胶囊/连接设置页内联提示更新，**绝不全屏锁死本机第一环境** |
| 同一云端环境在多台设备上打开 | 每台设备各自持有一个会话，互不影响 |
| 平台吊销某个会话 | 该设备下次请求被拒后自动重新取凭据（ENV-8） |
| 实例被转移或取消共享 | 按 6.13 W1 核验：授权变化（如原所有者随后获得共享）时作废并清理旧授权代号的全部本地数据，新授权从空命名空间开始；收到明确失权响应才移除条目并清理全部内容 |

### 5.7 异常与提示

| 情况 | 提示 | 可做的动作 |
| --- | --- | --- |
| 实例数、运行数或存储达到配额（`QUOTA_EXCEEDED`） | 按服务端 `details.{quota, scope, limit}` 说明上限与配额类型 | `running_instances`/`cpu_cores`/`memory_gib` 列出同作用域可休眠环境并支持「休眠并继续」；`instances`/`storage_gib` 隐藏休眠按钮，展示待清理列表与「前往连接设置管理」（D-151 §9.5） |
| 项目没有可用的 Agent 或模型 | 说明项目尚未配置模型来源 | 联系租户管理员；仍可只创建环境 |
| 选中的 Agent 在实例里不存在 | 说明该环境没有这个 Agent | 改选已有的 Agent；有权限时启用它（PRV-7） |
| 实例创建或启动失败 | 显示平台给的原因 | 重试、改用新环境 |
| 连接失败 | 显示连接层的原因 | 重试；环境保留 |
| 克隆失败（凭据、地址） | 显示 T3 的克隆错误 | 改地址重试；环境不回滚 |
| 准备过程中关闭客户端 | 无 | 下次打开时实例在环境列表中，点它继续 |
| Provider 变更需要重启 | 环境行提示"重启后生效" | 重启 |

### 5.8 权限

- 自动创建实例与手动创建的权限相同：调用者是项目成员，受租户、项目、成员三级配额约束。
- 环境列表中只出现成员自己的实例和共享给成员的实例。管理员默认不能进入他人的实例，Break-glass 是一次性访问，不进入环境列表，保留现有的配对入口。
- 共享实例的可用操作与连接范围通过 `connectBreakGlassGrant` 换取受限会话，服务端按授权签发只读凭据，客户端不自行放宽；共享用户不能调用实例的 `:connect`。休眠缓存能否展示另按 6.13 W1 的只读核验，不调用任何连接接口。
- 成员启用 Agent（PRV-7）只限自己的实例，且只能从租户已启用的 Agent 中选。

## 六、设计

### 6.1 总体结构

```mermaid
flowchart LR
    subgraph 客户端
        入口[新建并开始] --> 编排[流程编排]
        编排 --> 目录[实例目录]
        目录 --> 连接源[实例连接源]
        连接源 --> 注册表[T3 连接注册表]
        注册表 --> 监督器[连接监督器]
    end
    subgraph 平台
        API[控制面 API]
        事件[事件流]
        GW[Gateway]
    end
    subgraph 实例
        T3[T3 Runtime]
        RA[Runtime Agent]
        INIT[og-init]
    end
    目录 --> API
    事件 --> 目录
    连接源 --> API
    监督器 --> GW --> T3
    API --> RA --> INIT --> T3
```

客户端新增四个部件（实例目录、实例连接源、流程编排、缓存核验与清理账本，后者见 6.13 W1），都放在 `packages/opengent-instances`，不依赖 React。T3 的注册表与监督器只做 6.4 列出的两处小改动，只接收连接源给出的条目。

### 6.2 平台掌握环境 ID

T3 启动时读取 `{T3 home}/userdata/environment-id`，文件存在且非空就直接使用（`apps/server/src/environment/ServerEnvironment.ts`）。

推荐做法是平台分配：og-init 每次启动 T3 之前写入该文件，值由实例 ID 确定性派生（UUIDv5；namespace UUID 与输入字节在实施时固定，并给出一组测试向量，控制面与 og-init 各自用它独立校验）。`Instance` 响应增加 `environment_id` 与 `environment_url`。

- 好处：不需要新的上报协议（采用确认由控制面读取描述符，见下）；重建、从快照恢复后 ID 仍然正确；成员改文件，下次启动被覆盖。
- 代价：已有实例在下次重启时环境 ID 变一次，客户端缓存重新同步。旧环境 ID 下的云草稿与缓存**不迁移**，按 6.4“旧版未分区数据”隔离清理（不调用现有草稿迁移函数，避免跨授权带入旧草稿）。
- **滚动升级窗口与发布闸门（已按 D-118 落地服务端 `pending` 阶段）**：控制面升级后、实例尚未以新版 og-init 启动前，T3 仍用旧 ID（沙箱热恢复与已有 Docker 容器同理，T3 仅在进程启动时读取该文件）。
  - **采用证据与采集时机**：控制面经 `Provider.Dial(ctx, inst, runtimeagent.ForwardPort)`（mTLS）读取 `GET /.well-known/t3/environment`，匹配置 `applied`、明确不匹配置 `outdated`、传输失败保持 `confirming` 并有界退避重读。每次进入 `running` 的就绪事务内重置为 `confirming` 并记录 `environment_id_run_op_id`，持久化 River 采集任务（结果写回须在同一实例锁内校验仍为该次运行，否则丢弃）；后台补采扫描兜底所有 `running + confirming` 实例。
  - **两阶段发布闸门与回滚边界**：`platform_settings.environment_id_rollout` 默认 `pending`（所有 API/W1 恒返 `environment_id_status=confirming`、`environment_id_pending=true`，写回丢弃，第二期客户端不自动连接）。待全部 worker、Gateway 与配对 API 均升级至支持「被动访问不唤醒（D-141）」且旧请求排空后，由运维执行幂等命令 `opengent-server rollout environment-id complete`（写审计，同事务重置全部实例运行标识并开闸）；`complete` 后最低兼容版本即本次发布版，不可回滚至旧版，`rollout ... pending` 仅用于在兼容版本间暂停自动连接。
  - **Pending 期间客户端行为与界面区分**：第二期客户端仅在「W1 已授权 + `running` + `environment_id_pending === false`」时连接并启用（含分享直达）；已发布条目一旦变为 `pending=true` 立即 `setEnabled(false)`（保留绑定与缓存）。界面区分 `confirming`（“正在确认环境”）与 `outdated`（按目标与 `sandbox_upgrade_apply` 提示重启或重建，共享接收人显示“等待所有者完成升级”）。Break-glass 不建托管绑定、不写缓存，不计入第二期零连接统计。
  - **验收要点**：覆盖旧沙箱热恢复保持 `pending` → 重建后解除；首次描述符失败退避后解除；多副本重启与并发 `complete` 幂等；开闸后休眠重连零 `reason=access` 唤醒；新旧混跑延迟采集与过期写回丢弃；节点型与主动隧道沙箱各一例端到端记录。
- 初步检查：T3 的数据库迁移中只有 `peer_environment_links` 保存环境 ID，保存的是别的环境的 ID。仍需在真实实例上验证（第十节）。

备选做法是上报：Runtime Agent 就绪时读取 ID 上报，控制面存入 `agent_instances`。已有实例的 ID 不变，但这个值来自成员可控的文件，必须校验格式并在租户内加唯一约束，否则共享实例可以冒用别人的环境 ID。

客户端仍然校验描述符中的 `environmentId` 与平台给的一致（上游解析器已有这一步）。

### 6.3 实例目录

`InstanceDirectory`：持有当前账号与租户的实例和平台项目，另把现有分页分享列表中 `requester_id` 为本人、`kind=share`、状态有效的授权合入目录（按实例 ID 去重，记下 `grant_id`），逐个交给 W1 核验；订阅 `GET /events/stream`，流断开时轮询。接口与 `PlatformSession` 一致（`subscribe` / `getSnapshot`）。

侧边栏、实例详情、警告提示、Gateway 的 origin 表都读它，`instanceEventBus.ts` 并入。

### 6.4 实例连接源

上游已有"宿主提供环境并轮换其凭据"的接口 `PlatformConnectionSource`，桌面端用它接入本机环境。注册表对这类条目的行为正是云端环境需要的：

- 用户移除被拒绝，条目不写入已保存环境存储；
- 从流中消失即移除，并清掉凭据与缓存。这里的“流”是连接源发布给注册表的快照；连接源何时可以从快照中删掉条目按 6.13 W1（当前账号、租户内，收到明确失权响应后才删；显式登出、切换账号照常立即清理旧作用域，不依赖平台可达）；
- 凭据变化时，已连接的连接就地换令牌，停在鉴权失败的连接立即重试。

实例连接源的输入是实例目录与平台会话。**双流并集发布（D-147）**：在 `apps/web/src/connection/platform.ts` 中，桌面本机注册流与平台云端注册流各自独立维护“最近一次有效快照”，经 `mergePlatformRegistrations(localStream, cloudStream)` 求并集（`latestLocal ∪ latestCloud`）后再提交给 `PlatformConnectionSource`；本机侧独立完成首帧发布，云端初始为空集合，任一侧网络失败、登出或拓扑读取异常均不得导致另一侧条目消失而被 `reconcilePlatform` 误清（同时断言云端 `environmentId` 不与任意非平台条目冲突）。**首次发布**只针对已通过 W1 核验、处于 `running` 且 `environment_id_pending === false` 的实例（6.2）（发布即产生连接意图）；**已发布**的实例进入非运行态时保留原条目（上游把每次发布视为完整集合，过滤掉即清除凭据与历史），按下文“停用流程”停止连接，授权有效时切到只读历史视图；只有明确失权才从快照移除。每次 W1 请求都用请求级头 `X-OpenGent-Tenant` 显式带上被核验分区对应的租户（SDK 支持请求级覆盖），不使用当前页面的租户。核验对象是当前目录中的实例与本机缓存索引（启动、恢复前台与定时任务枚举**当前登录代号下所有租户分区**的索引，不只是本页租户）的并集，按实例 ID 去重，新设备上无索引的运行中实例同样先核验。OpenGent 层另有三个部件：

- **本机缓存索引**（新增）：按下文的完整分区 ID（含登录代号）分区，保存 `instanceId → environmentId` 与该环境实际使用的凭据键（`connectionId`）；缓存首次落盘前登记，清理成功后转为墓碑（墓碑保留 `instanceId`，并纳入 W1 核验集合）。
- **分区隔离**（新增）。下文“分区 ID” = `H(平台 URL, 用户 ID, 租户 ID, 登录代号)`：登录代号是同源**账号级**的：每次成功登录时新生成并持久化（同源所有标签页共用），重开客户端、整页重载都不变，显式登出或账号变化时作废。租户不参与代号生成，只是分区 ID 的一个输入：同一登录下各页按自己当前租户计算分区 ID，同租户的页面共用同一分区；切换租户只是本页改用另一租户的分区并重载，**不作废**任何分区（该账号对原租户的访问仍由 W1 管）；整页重载与完全退出重开时按“持久化的登录代号 + 本页租户（来自路由或持久化的上次租户）”找回缓存。因此同一账号**重新登录**（新登录代号）使用全新的命名空间与凭据键，上一次待清理的数据与新数据不会共键；同一登录代号内切回原租户则复用该租户原有分区。本机缓存索引、清理账本、墓碑与 W4 路径缓存都绑定创建时的完整分区 ID；W1 只枚举当前登录代号的索引，已退出代号的数据由清理队列独立处理：现状（改造前）：上游各存储只按 `environmentId`（thread 再加 `threadId`）为键，上游 onboarding 的凭据键按 `environmentId + origin` 派生，不同账号与不同授权对同一实例会共用；改造后云实例不再使用这套键，统一按下文的授权代号命名空间。处理：
  - 磁盘：**所有**按 `environmentId` 落盘的平台环境存储（`EnvironmentCacheStore`、`EnvironmentQueryStore`、`VCS_REFS_STORE_NAME` 的 Git refs 缓存、项目图标库 `projectFaviconCache`（含 `cwd`、`faviconPath` 与图片数据，界面单例 `getAll()` 也经包装过滤分区；删除失败须向账本返回真实结果而非吞掉），以及今后新增的同类存储）都由宿主注入时包装，读写清理一律映射到 `分区 ID / 授权代号 / environmentId` 命名空间。实现方式（逻辑 ID 与物理键分离）：
    - **只在持久化适配器内部**使用命名空间化物理键 `og1:<partitionId>:<authGen>:<logicalKey>`（其中 `partitionId` 为同步双路 FNV-1a 64-bit 的 16 字符小写十六进制哈希，零异步开销；前缀 `og1:` 稳定、支持按分区与授权代号解析与清理）。包装层对上游接收、返回的仍是平台原始 `environmentId`：写入时映射为物理键，读出时保持原始 `environmentId`，因此 `stored.environmentId === environmentId` 校验、线程写入顺序、图标内存索引在包装内部保持一致。
    - **始终使用平台原始 `environmentId`、不得替换**：`ConnectionTarget.environmentId`、`ConnectionProfile.environmentId`、注册表的 entry / lease / route / 监督器与连接层索引、Gateway 路由与 Runtime 描述符比对（§6.2）、Runtime 返回的 `environmentId`、线程引用与平台 API 中的环境 ID。
    - 纳入包装与清理的持久化存储逐项列明：shell / thread 缓存与 server config（`EnvironmentCacheStore`）、查询（`EnvironmentQueryStore`，新增 `clearQueries`）、Git refs（`VCS_REFS_STORE_NAME`）、项目图标库、W4 路径、PR 路由许可（`t3code:github-routing:${environmentId}`）、云实例凭据（按键独立存储）。remote DPoP token 只用于上游 DPoP 线路，云实例走 Bearer、不使用它，不纳入。今后新增按 `environmentId` 落盘的存储须加入本清单。
    - **持久化适配器统一契约**（所有纳入清单的存储都遵守，实施时不再逐个解释）：
      - 两层接口：对上游暴露的接口（含 `EnvironmentCacheStore.clear`、`projectFaviconCache.clearEnvironment`）仍接收原始 `environmentId`，适配器用“当前绑定”在内部把物理删除范围转换为物理键；内存失效、revision、线程写入顺序、图标内存索引继续按原始 `environmentId`。OpenGent 清理管理器另用内部接口 `clearByBinding(binding)`，`binding` = {原始 `environmentId`、分区 ID、授权代号、物理键、凭据键}，可清理非当前绑定的旧代号；账本保存的是 `binding`，不是“所有下游都收物理键”。
      - 错误传播：适配器的 `put` / `remove` / `clear` / `clearByBinding` 都返回结果，不吞错；删除后记录已不存在即成功（本来就不存在也算成功；过期但仍存在的记录照样删除，失败进入重试）；读路径（`load` / `hydrate`）失败返回失败而非空结果，由调用方按“隐藏、保留、重试”处理。`projectFaviconCache` 的 `persist`、`resolve`、`flush`、`trim` 改为传播错误（trim 的删除失败记入账本），`clearEnvironment` 返回该环境的聚合结果；`EnvironmentCacheStore.clear` 把子存储结果（含图标）逐项上报。单个存储失败不阻止其他存储继续清理。
      - 并发：所有写入在提交点检查作废列表，与清理、W1 结果更新共用统一的非重入跨标签页锁 `opengent:w1:ledger`（见下“锁规则”）。
      - 结果结构：每项含原始 `environmentId`、物理键、分区 ID、授权代号、`connectionId`、存储名、尝试次数、`success` / `retryable`、错误类型与不含敏感内容的摘要、最后尝试时间。
    - 草稿与 outbox：`composerDraftStore` 现状把所有环境草稿混存在单个 `t3code:composer-drafts:v1` 键且带延迟写回；须在其 Zustand `persist` 适配层（`wrapOpengentDraftStorage`）按 `environmentId` 拆流：本机与个人远程环境草稿留在原键，云端环境草稿以物理键独立落盘并让延迟写回绑定创建时的授权代号，随所属命名空间清理（登出、换账号、撤权、授权变化后均不恢复，本机草稿零影响）。thread triage outbox（`threadTriageOutboxStore`）纳入包装与清单，`clearEnvironment` 不再 `Effect.ignore`，失败阻止销账。
    - PR 路由许可：Web 的 localStorage 键改为 `t3code:github-routing:${物理键}`（值中的身份字段同样换算），旧键视为未分区旧数据按迁移规则处理；Electron 从整份 `ConnectionCatalogDocument` 的 `githubRoutingPermissions` 数组改为与云实例凭据相同的主进程按键独立存储，`get` / `set` / `forget` / `changes` 对上游仍用原始 ID。
    - 查询：`clearQueries` 属于 `EnvironmentQueryStore`，签名 `clearQueries(binding)`；`load` 失败返回失败而不是空结果，`save` 失败返回失败而不是只记警告。
    - 旧版未分区数据：能从旧配对映射同时确认平台 URL、用户、租户的记录，只迁入**实例索引**（供 W1 核验），其正文、凭据与路由许可无法证明属于本次授权，一律隔离清理、不迁入；同一旧 `environmentId` 出现在多个账号或租户下时一律不迁入、不据任一租户的 404 清理，仅隔离并在对应账号与租户下次登录核验后处理。
    - 注册表两状态（仅对由清理账本接管的 OpenGent 云实例条目）：“已移出连接视图”（注册表移除，立即完成）与“本地数据已清理”（账本负责，独立重试）分开，注册表不再代为清理这类条目的本地数据。桌面本机平台源与用户显式移除的已保存环境沿用原有清理责任，回归验收：显式移除一个已保存环境后重新打开客户端，原缓存与草稿均已清除。
    - 清理一个旧授权代号即对上述每个存储调用 `clearByBinding(binding)`，不会碰到其他代号。
    - **锁规则**：W1 分区账本变更（授权提交、撤权、登出整分区撤权、清理执行）与 `og1:` 凭据写入/删除统一共用单把非重入跨标签页锁 `opengent:w1:ledger`（`navigator.locks` + 进程内 FIFO 互斥兜底），消除跨锁死锁与写覆盖竞态。**授权代号（`authGen`）**由账本按单调递增序号持久分配（比较授权时规范化为 `(access, grant_id ?? null)`，owner 固定 `grant_id = null`；`share` 必须带非空 `grant_id`，缺失视为无效授权响应、按 `indeterminate` 处理）：W1 首次返回 200、或返回的 `(access, grant_id)` 与上次不同、或此前已判定无权后重新取得授权（如撤销删除、owner → share → owner）时都分配新 `authGen` 并持久化；旧代号立即写入 30 天墓碑与待清理队列。因此 owner 与 share、分享 A 与分享 B、同一授权的前后两次取得，本地数据都互不共用，旧代号的清理任务与新数据也不会共键，上游签名不变；旧版未分区的平台环境记录按“旧配对映射”规则隔离并清除。
  - 凭据：云实例连接源按 `connectionId = og1:<partitionId>:<authGen>:<environmentId>` 分配独立凭据键（授权变化即换 `authGen`：旧连接立即停用并经 `BroadcastChannel("opengent-w1-revocation")` + `storage` 通知同源标签页就地失效旧验证/预览、驱逐旧代号内存草稿与 Web 内存凭据并重新核验新代号，旧键记入墓碑并按实际旧键清理，再按新授权配对），用同一个 `connectionId` 构造 `target.connectionId` 与 `profile.connectionId` 后发布 `BearerConnectionRegistration`（仅在 `spec.enabled === true` 时发布；`registry` 读写独立的 `credentials` 命名空间，冷启会话复用读写 `cloud-sessions` / `credential-meta`，保证 ENV-8 换钥恒触发 `retryNow`）。owner 与 share、不同账号或租户各用各的键；索引与墓碑记录实际键。上游连接目录（`makeCatalogStore`）在每个窗口缓存整份文档并整体写回，跨窗口会互相覆盖；因此宿主注入凭据存储时包装：云实例 `og1:` 凭据在桌面端走 Electron 主进程按键独立 OS 加密存储（`safeStorage` IPC），在 Web 端仅驻留标签页内存（严禁明文写入 `localStorage`，启动时自动清除遗留旧键）；本机与其他线路的凭据仍走上游目录。
  - 内存：显式登出、切换账号时，在旧分区已隐藏作废、待清理任务已落盘后（不等物理删除成功）**整页重载渲染进程**（Web 与 Electron 渲染端统一调用 `window.location.reload()`；切换租户不作废分区，只先持久化目标租户、重载后由新文档挂载其视图；桌面显式登出先保存“返回本地模式”的选择），线程恢复状态（`resumeFamily`）与旧同步任务随进程结束，新账号首帧不会读到旧快照；旧任务的迟到写入在重载前只会落进旧分区。
  - 登出类清理绑定已退出的分区及其旧凭据键，不依赖 W1、平台不可达也执行、失败离线重试；同一登录分区内的撤权清理才按最新 W1 裁剪。
  - 离线登出（Web）：发起网络注销**之前**先持久化“本地已退出”标记与清理任务；启动时若有该标记，不自动 `session.restore()`，停在登录页。不做后台注销重试（旧任务会携带新会话的 Cookie）。同源会话语义（9.19）：同一来源（成员端 `/` 与管理端 `/admin/` 共用 `Path=/` 的 `__Host-og_refresh`）同一时刻只有一个平台账号，**以 Cookie 为准、最后一次成功登录生效**。任一页面检测到账号变化（自己登录 / 登出，或刷新结果的 `(sub, sid)` 与本页不同；租户变化不算），经 BroadcastChannel（频道 `opengent-auth`）与 `storage` 事件通知同源所有页面（成员 Web 与 Admin Web 都订阅）；收到通知或自己刷新出不同身份的页面，丢弃内存中的旧账号状态并整页重载，按当前 Cookie 恢复。因此旧页面用新 Cookie 刷新得到的就是新账号身份，不会以旧账号视图持有新令牌。
  - 前置注销成功即提交：密码或 SSO 登录前在锁内的 `/auth/logout` 一旦成功，立即作为一次独立的“身份变化”（退出）提交——写退出标记、作废旧分区、广播，发起页立即隐藏旧内容、提交退出标记后继续当前显式登录（不重载），其他同源页面收到广播即重载；之后新登录失败或取消，发起页停在登录页（SSO 发起页所需的随机值上下文保留在发起页的 `sessionStorage` 中）。
  - 锁内的认证请求（登录、注销、刷新、`verifySignup`、完成 `POST`）都走单次发送路径：直接处理原始 HTTP 状态，401 不触发 SDK 的自动刷新（否则会在同一把锁上互相等待）。
  - 注销只来自用户在本页的显式操作：锁（沿用 `opengent:platform-refresh`，注销、刷新、登录共用）内核对本页仍是当前身份（登录代号未被其他页面更新）才发 `/auth/logout`，否则放弃并重载；不做后台注销重试。退出标记只用于阻止**启动时的自动恢复**，不作为注销、登录请求的前置条件。
  - 再次显式登录（密码）：锁内先以当前 Cookie 调一次 `/auth/logout` 并检查 HTTP 状态，收妥响应后再登录；成功后清除退出标记、生成新的登录代号并广播。注销非 2xx 或网络错误不阻止新登录，但提示“已退出本机，旧登录设备尚未确认注销，可在原账号的登录设备中注销”（每次刷新都会续期同一会话族，不能依赖过期回收）；设备管理保留旧会话直到实际吊销或到期。
  - SSO 与首次邮箱验证：若当前页不在 `PublicURL` 规范源上，先导航到规范源的登录发起页，之后的步骤都在规范源上进行。发起页在锁内先调一次 `/auth/logout`，在 `sessionStorage` 写一次性随机值，并通过 `return_to`（`SafeReturnTo` 允许站内相对路径带参数）带回该值，再跳到 `authorize`。完成页先核对随机值，再按下文“两段提交”持锁调用完成 `POST`，成功后才清除退出标记、提交新登录代号并广播。若回跳或验证链接在新标签页打开（读不到 `sessionStorage`），该页提示“请回到原页面或重新登录”，退出标记保留。
  - 服务端会话提交顺序（步骤 6 的 server 改动）：
    - 无发起上下文的入口：在 `auth.sso_flow_v2=true` 时服务端自动规范化旧入口——`authorize` 若未带 `initiator_nonce`（如管理台已分发的旧 `login_url` 书签直接打开），302 到规范源的登录发起页（`/admin/login?sso_tenant=<slug>&return_to=…`），由发起页写入随机值后再以带标记的请求重新进入 `authorize`（管理台 v2 下展示的 `login_url` 也直接指向发起页）；`auth.sso_flow_v2=false`（默认 v1 兼容模式）下由登录发起页通过 `_og_sso_nonce` 放行离线登出后的受控回调恢复，保留直接访问 `/authorize` 的向后兼容行为。
    - SSO 浏览器绑定：`GET /api/v1/auth/oidc/{tenant_slug}/authorize` 生成事务时，在 `PublicURL` 的规范 HTTPS 主机上下发短时 `__Host-og_sso` Cookie（`Secure; HttpOnly; Path=/; SameSite=Lax`，省略 `Domain`，值为随机绑定串，事务表只存其哈希 `browser_binding_hash`）；别名入口先跳到规范主机再种。任何响应都**不删除**它（成功响应也不删：后发起流程的 `authorize` 导航响应可能先于先发起流程的成功响应到达，删除会清掉新绑定），一律由 TTL 到期回收；TTL 在 `authorize` 一次设置为能覆盖两个连续阶段的总时长（登录事务 TTL + 首次邮件验证或完成码兑换的有效期，按现有值为 10 + 10 分钟），回调不重写 Cookie。一次性记录在成功事务中消费，不依赖删除 Cookie。IdP 跨站顶层 GET 回跳会携带它。这是现有回调缺少的登录 CSRF 防护，与 §9.19 无关、必须补。
    - SSO 两段提交：`…/callback` 只校验 OIDC 与 `__Host-og_sso`、把结果存为一次性完成记录，**不写平台 Cookie**，302 到固定的同源完成页，一次性短期完成码与本事务的发起页随机值（`initiator_nonce`，非秘密）一起放在 URL **fragment** 中（不进请求与 `Referer`）；完成页在写平台 Cookie **之前**先比对 fragment 中的 `initiator_nonce` 与本标签页 `sessionStorage`，不符则不提交并提示重新登录；完整 `return_to`（可能含 `code_challenge`、`redirect_uri` 等登录上下文）只在完成成功的响应中返回，页面据此跳转。首次邮件验证路径同理：验证预览接口只增加返回 `initiator_nonce`，不返回 `return_to`，页面比对通过后才发完成 `POST`。
      - 域名自动加入（`auto_join`）：平台中尚无账号的首次登录者，回调不建账号、不建成员，只把自动加入所需上下文（OIDC `iss`/`sub`、已验证邮箱、命中的已验证域名、租户）存入完成记录（`completion_user_id` 为空）；完成 `POST` 按 `completion_kind` 分两支：`bound` 走下文的用户与成员复验；`auto_join` 在同一事务内沿用现有 subject、email 锁，复核同邮箱仍无账号、SSO 配置与该域名仍有效且 `auto_join` 仍开启、按 `completion_groups` 做现有角色映射，再一次提交账号绑定、成员关系、会话与 `autoJoinTenantDomain` 审计（保持现行“同一事务提交”的契约，`spec-access-control.md`）。完成前放弃：不留下账号与成员；重复完成：第二次因记录已删除而失败；两段之间同邮箱已注册：完成失败，提示走独立邮件验证或重新发起。
      - 首次邮件验证的浏览器绑定：`oidc_email_verifications` 同样增加 `flow_version`、`browser_binding_hash`、`initiator_nonce`，由创建它的 v2 登录事务复制过来；`VerifyOIDCEmail`（v2）在消费邮件令牌、绑定身份与签发会话**之前**校验 `__Host-og_sso` 与 `browser_binding_hash`，不符时不消费邮件令牌、返回同一失败结果；原浏览器在原绑定仍有效时之后仍可用同一封邮件成功。若原浏览器已发起过新的 SSO（绑定已被覆盖），旧邮件无法完成，页面提示“继续最近一次登录或重新发起”（已知取舍：同一浏览器、同一规范主机只保留一个进行中的 v2 SSO 绑定，等待验证邮件也占用这个位置；覆盖时点是浏览器收到新的 `Set-Cookie`，第二次登录随后取消也不恢复旧绑定）。预览响应中的 `initiator_nonce` 为可选：服务端识别为 v1 记录时不返回，页面按旧流程确认；v2 记录必须返回且页面比对一致才提交；最终校验由服务端按持久化版本执行。v1 邮件记录按旧逻辑处理，纳入与登录事务相同的发布、开关与回滚条件（在途 v1 邮件记录到期或消费后串行承诺才完整成立）。完成页读入内存后立即 `history.replaceState` 清除，只在 `POST` 正文提交；完成页响应带 `Referrer-Policy: no-referrer`、`Cache-Control: no-store`。完成页取得 `opengent:platform-refresh` 锁后调用一次性完成接口（新增，`POST`），该接口再次校验浏览器绑定、消费记录并下发平台 Cookie；页面收到响应后才释放锁。绑定不符或记录已消费时不写 Cookie、保留原会话。完成接口属公开凭据接口，沿用 `idempotency.go` 的公开接口例外：不要求 `Idempotency-Key`，提供了也不缓存或重放令牌响应；由完成记录的原子消费保证只签发一个会话；消费、签发与成功审计在同一事务内完成，复用 `oidcLogin` 审计，绑定失败、过期、重复提交按现有失败审计口径；完成码与 Cookie 不入日志。完成记录复用现有 `oidc_login_states`（PostgreSQL，跨副本共享；已有 `expires_at`、`FORCE ROW LEVEL SECURITY`）：
      - 新增列：`status text not null default 'pending_callback' check (status in ('pending_callback','pending_completion'))`、`flow_version smallint not null default 1`、`browser_binding_hash text`、`completion_code_hash text`、`completion_user_id text`、`completion_kind text check (completion_kind in ('bound','auto_join'))`、`completion_issuer text`、`completion_subject text`、`completion_email text`、`completion_name text`（IdP 显示名，开户时沿用现有“名字无效才回退邮箱前缀”的规则）、`completion_domain text`、`completion_groups jsonb`（IdP 组，用于角色映射）；`(status, expires_at)` 索引与部分唯一索引 `(tenant_id, completion_code_hash) where status = 'pending_completion'`；down 迁移删除这些列与索引；RLS 策略不变。
      - **状态机与安全复验**：
        1. `authorize` 插入 `pending_callback`；`callback` 在租户作用域按 `state_hash AND status = 'pending_callback'` CAS 锁行，校验 OIDC 与 `browser_binding_hash`，转为 `pending_completion`（TTL 缩短至 2 分钟）并写入 `completion_code_hash`（格式 `<tenant_slug>.<32B 随机串>`）与 `completion_user_id`。
        2. 完成 `POST` 先经来源 IP 限流，再在租户作用域按 `completion_code_hash AND status = 'pending_completion'` 锁行并复核绑定与过期。`bound` 分支在租户管理员锁内先读既有成员行（缺失或停用即拒签，不走缺失创建），确认 SSO 提供方仍启用、issuer/subject 绑定一致、用户/租户/成员仍有效且非超级管理员，按回调保存的 `completion_groups` 应用组映射（含最后一名管理员保护），再调用 `startSessionWithQueries`、记审计并删除该行消费。
        3. **随机性与防接管**：完成码与绑定串用 CSPRNG 至少 128 bit，不进日志与审计；未知租户、未知完成码与绑定不符返回不可区分错误；同一来源后发起的 SSO 覆盖 `__Host-og_sso`，先发起者失败且不触发会话接管。
      - 开关关闭时（v1）的普通 SSO 回跳：v1 回调直接写 Cookie 并 302 到 `return_to`，没有完成 `POST`。发起页也把随机值附在 v1 的 `return_to` 中；新版回跳页比对 `sessionStorage` 一致后允许一次 `session.restore()`，确认新身份后再清除退出标记、提交登录代号并广播。
      - 开关：控制面 `server/internal/config.Auth` 新增 `sso_flow_v2`（默认 `false`），由启动组装层注入 SSO 服务，只决定新 `authorize` 写 v1 还是 v2；callback 与完成接口始终按行上持久化的版本处理，v2 查询显式限定 `flow_version = 2`。
      - 滚动发布：新流程的行写 `flow_version = 2`。旧处理器的 `ConsumeOIDCLoginState` 改为（先于新 `authorize` 上线的一个版本里）只消费 `flow_version = 1` 的行；发布顺序为先全量上线“只认 v1 + 能处理 v2 callback”的版本，再通过配置开关让 `authorize` 开始写 v2。混跑期间 v2 行不会被旧处理器直接签发 Cookie。打开开关的闸门是：所有能接收 callback 与邮件验证的控制面副本都已替换为兼容版本并排空旧副本（只看新 Pod Ready 不够）。“所有写平台 Cookie 的响应都在同一把锁内”的承诺，从**所有仍能接收 `authorize` 的副本都已打开开关、停止写 v1 并排空在途 v1 `authorize` 请求**起算，再加上最后一批 v1 登录事务（现有 state TTL 10 分钟）与 v1 邮件记录的有效期及在途旧响应的排空时间。回滚：关闭开关后，须由兼容版本处理完在途 v2（消费或过期）后，才能回滚到不识别版本的旧二进制。
      - 失败：过期——不签发、删行、审计失败；重复提交——行已不存在，返回同一失败码；绑定不符——不签发、不删行（防止他人用错误绑定使合法完成失效），审计失败。新增查询都带 `tenant_id = $1`；过期清理沿用现有 `platform` 作用域的维护查询。
      - 部署约定：反向代理 / Ingress / CDN 对 `…/oidc/*/callback` 不记录 query string（其中有 OAuth `code`、`state`），列入部署文档与验收。OIDC 邮件验证同理改为在锁内的 `POST` 完成。密码登录、`verifySignup`、刷新与注销同样持锁直到收到响应，因此所有写平台 Cookie 的响应都在同一把锁内串行到达浏览器。
    - 期望会话：`/auth/logout` 与 `/auth/refresh` 接受可选的期望会话族 `sid`（客户端取自本页 Access Token）；Cookie 所属会话族与期望不符时不吊销、不轮换、不下发 `Set-Cookie`，返回 409 `SESSION_CHANGED`。旧页的注销因此不能吊销新会话。
    - 登录前先注销：密码与 SSO 登录在锁内先注销当前会话族（见上）。即使注销失败（离线、5xx），由于所有写 Cookie 的请求都持锁到收到响应，不存在旧刷新响应晚于新登录到达的顺序；失败只影响服务端旧会话是否吊销，按“旧登录设备尚未确认注销”提示处理。
  - 客户端身份核对（另含成员端 Gateway：`refreshAfterRejection(rejected)` 发现内存令牌已更换而直接返回时，比对原令牌与拟重发令牌的 `(sub, sid)`，变化即终止、不重发）：已有身份的页面在**首次接受**刷新所得令牌之前核对 `(sub, sid)`（成员端在 `PlatformSession.refresh()` 调用 `useAccessToken` 之前，Admin 在 SDK 设置令牌之前）；SDK 在重放原请求之前（含“令牌已由其他请求更新，直接重试”的分支）再与**原请求发出时**的身份核对。不同则丢弃新令牌、终止原请求（不重放写操作）、隐藏旧视图并重载。收到 409 `SESSION_CHANGED` 时直接终止原请求、隐藏旧视图并按当前 Cookie 恢复，不进入普通的会话过期流程。OIDC 邮件验证同属写 Cookie 的登录入口，遵守同样的先注销、广播与代号提交。Admin 的 `verifySignup` 不前置注销（客户端在响应前不知道是否 `approved`，`pending_approval` 与无效令牌不签发会话）：锁内发送、持锁到收到响应；`pending_approval` 与失败时保留当前会话；`approved` 时新 Cookie 替换旧 Cookie，再生成新登录代号并广播，旧会话族不在本机注销，由设备管理处理（与离线注销失败的提示一致）；Admin 冷启动同样读取退出标记。首次 OIDC 邮件验证在新标签页打开时，提示“请将邮件中的验证链接复制到刚才发起登录的标签页打开”，提示页不消费验证令牌。
  - 账号与租户：`opengent-auth` 上有两类消息：“身份变化”（账号或 `sid` 变化）触发同源所有页面整页重载；“实例授权变化”只让持有相关实例的窗口重载（见上）。同一账号的不同页面可以各看一个租户（Admin 的租户来自路由）；成员页切换租户只重载本页并改用新租户的分区，不作废分区，不影响其他页面。
  - 已作废分区：作废的分区 ID 与已退出登录代号持久化记入账本墓碑 / 登录撤权围栏；宿主包装的缓存、查询、凭据、本机索引与 W4 路径存储拒绝向作废分区的任何后续写入，“检查作废状态 → 提交写入”与分区作废在同一把统一跨标签页锁 `opengent:w1:ledger` 内互斥，因此退出清理销账之后旧窗口的迟到写入不会落盘。30 天是对迟到写入的保证期限。
  - 版本范围：保证只针对升级后的成员 Web 与 Admin Web；升级前已打开的旧页面不在保证内（发布说明提示刷新已打开的页面）。缺少 `navigator.locks` 或 BroadcastChannel 的浏览器同样不在多标签页保证范围内。
  - 桌面原生登录与刷新：主进程用 PKCE 兑换、请求体提交 Refresh Token，不经浏览器锁。原生登录的最终提交（`startSession` 写入并持久化）纳入主进程现有的刷新 / 注销信号量，提交时确认该登录尝试仍是最新的；等待用户在系统浏览器操作期间不持锁。系统浏览器内 `/admin/native-login` 的“使用其他账号”走 Admin 注销，属于 Web 锁范围。验收：挂起 A 刷新的网络响应，让 B 完成 PKCE 兑换并等候提交，断言 B 此时尚未提交；释放 A 后 B 提交，冷启动读取最终原生身份为 B。
  - 离线登出（桌面）：主进程先持久化清空会话再尝试注销；清空写盘失败须向渲染端报告，不得报告登出完成（现状只记警告）。重开后无旧 Refresh Token，不承诺服务端注销重试；重载后按保存的选择返回本地模式。验收：清空成功后离线重开，停在本地模式、平台视图无旧账号数据、冷启动读不到旧令牌；模拟清空写盘失败时明确提示“退出未完成，可重试”，重试成功后再断言冷启动读不到旧令牌。旧配对映射没有租户维度，只有能确认租户归属的记录才迁入；无法确认的不迁入、也不据当前租户的 404 清理（避免误删同一账号在另一租户的有效缓存）。
- **只读历史视图**（新增；`packages/opengent-instances` 只提供缓存读取与核验状态，界面组件放在 `apps/web/src/opengent`，由现有平台根入口处理直达链接与恢复前台，不改上游 `ChatView`）：W1 通过且实例未运行时，经 `EnvironmentCacheStore.loadShell` / `loadThread` 只读取**当前授权代号**命名空间内的线程列表与正文（新授权代号在该次授权尚未在线读取 Runtime 前为空，在线读取后只展示该次授权取得的内容），不注册环境、不走 `followStream`（T3 线程列表只枚举注册表中已启用的环境，首次注册默认 `enabled: true` 会立即产生连接意图）。实例进入 `running` 且成员明确继续工作或实例本就在运行时，才由连接源发布条目，界面切换到 T3 常规线程视图。
- **清理账本与墓碑机制（新增，持久化）**：
  - **逐项销账与重试**：以 `binding` 为单位记录统一契约清单中各存储（含草稿、outbox、PR 路由许可与本机索引）的删除状态，全部成功方销账，失败项在启动、恢复前台与定时重试时续清，销账前隐藏正文；清理经不依赖注册表条目的入口调用 `clearByBinding(binding)` 与 `credentials.remove`。
  - **30 天失权墓碑与授权代号隔离**：明确失权的环境销账后仍保留 30 天墓碑（含分区 ID、授权代号、原始 `environmentId`、`instanceId` 与凭据键），每次启动/恢复前台幂等重清防他页迟到写回；授权变化（如 owner 降 share 或重授）时将旧代号整体记入作废列表拒写并异步清零，新代号从空命名空间起步。
  - **跨窗口串行与广播撤销**：同源各窗口的 W1 核验授权提交、撤权、登出整分区撤权、墓碑清理与凭据落盘经统一 Web Lock（`opengent:w1:ledger`）串行互斥，仅按最新 W1 决定清理范围（失权全清、未变不清理、变代号清旧代号）；任一窗口确认失权或退出登录即经 BroadcastChannel（`opengent-w1-revocation`）与 `storage` 事件通知他页立即撤销展示授权并隐藏正文。

启动顺序：在注册表构造并读取 `ConnectionTargetStore.list` **之前**（`EnvironmentRegistry.make` 构造时即读取持久化线路），由宿主在提供存储层时把旧版已保存的平台线路（含租户尚未确认的记录）隔离出来，或向注册表提供已过滤的 `list`，不让其创建监督器；Web 与 Electron 分别实现与验收；隔离出的记录按上面的迁入规则处理。停用流程：
- **实例转入非运行态**：调用 `setEnabled(false)`（不从快照移除，不触发清理；`desired=false` 后退避计时结束时主循环不再重连），切到只读历史视图。实例此时已不在运行，这一步要保证的是“不再发起会唤醒它的新连接”，不要求拆连过程中零帧。
- **状态过期的自动重连与自动配对**：客户端挂起期间实例可能已休眠，目录仍显示 `running`，监督器重连或自动补凭据会到达服务端。服务端把“被动访问”与“成员显式进入”分开：
  - Gateway 普通实例入口一律 `wake=false`：平台 Bearer（`AuthorizeToken`）、`og_gw` Cookie、新建 WS 的 `og_ticket` 兑换、`/_og/session`。已建立 WS 的 `ReauthorizeSession` 本来就是 `false`。预览入口保持现状。实现上给共用授权方法增加显式参数，不在共用方法里整体改默认值。
  - 分享 / Break-glass 直达链接：`/break-glass/$grantId` 页面先读 `grant.kind` 再分流，不再一载入就 `connectGrant`：`share` 进入 W1 与托管环境流程（合入目录、按 `instance.state` 决定是否以 `wake=false` 自动配对）；`break_glass` 用本次授权返回的临时 origin 与会话直接访问（不进目录、不写本机缓存与索引，Gateway origin 表临时登记本次 origin），访问结束或授权失效后移除。
  - Gateway 票据：准入范围按入口区分——内容核验（W1）接受 owner、share；`IssueGatewayTicket` 与 Gateway 接受 owner、share、有效 Break-glass。签票改为复用共用判定函数的这一档，普通 `project_member` 持有效分享、项目外已获批的 Break-glass 申请人都能取到 `og_ticket`；无权者仍 404。同步修正 OpenAPI 中该接口“只有实例所有者可以调用”的描述。
  - `:connect` 与 `connectBreakGlassGrant` 增加查询参数 `wake`（默认 `true`，保持现有行为）；连接源的自动配对传 `wake=false`，实例非运行时只返回状态、不调用 `WakeForAccess`。成员点实例：先 `:wake` / `:start`；第一期到 `running` 后沿用 `enterInstance`，第二期等目录确认 `running`，由 W1 与连接源恢复或建立连接（不再调用 `enterInstance`，不写旧映射）。
  - 错误契约：保留现有映射（唤醒中 / 启动中 503 `INSTANCE_WAKING`，停止 409 `INSTANCE_STOPPED`，唤醒失败 `INSTANCE_WAKE_FAILED`）；唯一特例是被动访问遇到 `hibernated`：返回 409 `INSTANCE_UNAVAILABLE`，`details.state=hibernated`（现有逻辑会回 503 `INSTANCE_WAKING`，但此时并未唤醒）。
  - 客户端：HTTP 收到上述响应、或原生 WS 握手失败（读不到响应体）时，都触发一次实例目录刷新，按刷新结果走“实例转入非运行态”。

- **恢复前台复核（实例仍在运行，已有健康连接）**：不暂停连接。运行中的实例不会因请求被唤醒，授权由 Gateway 在连接与每次重新鉴权时独立执行；客户端只先隐藏正文，复核通过再显示，明确失权则移除条目并清理。因此不需要按环境过滤前台唤醒的上游钩子。
复核通过且实例回到 `running` 时显式 `setEnabled(true)`（相同快照重新发布会被注册表直接跳过，不能恢复连接），恢复原线程。复核通过后恢复，明确失权才进入清理账本。“重装保留 `enabled`”只对平台连接源的条目生效；桌面本地平台源与 `OPENGENT_REMOTE=0` 构建做回归。

输出见 5.2。凭据的处理沿用上游 SSH 线路的做法：优先复用已存的令牌，被拒后再向平台重取，重取带退避。

服务端：Gateway 对凭已存会话的实例访问不唤醒（见下文“状态过期的自动重连”）。对上游核心的改动都是通用小改动：注册表条目可由连接源**显式选择**重装时保留 `enabled`（只有 OpenGent 云实例连接源选择；上游桌面本机环境同样经 `PlatformConnectionSource` 发布，行为不变，本机条目重装与 `OPENGENT_REMOTE=0` 原版构建分别回归）（`registry.ts`）；导出 `clearByBinding(binding)` 清理函数（契约见上文“持久化适配器统一契约”），逐项返回结果，每项结果含原始 `environmentId`、物理键、授权代号、凭据键、存储名、成功与否与错误信息；项目图标库（`projectFaviconCache`）现对 `storage.remove` 用 `.catch(() => {})` 吞错，改为把删除结果传给 `clearEnvironment` 的返回值（上游改动）；注册表移除的清理责任按 6.4“注册表两状态”：仅账本接管的云实例条目只移出连接视图，其余来源沿用原有清理；清理失败必须回传到账本，注册表移除不得把失败标记为成功（现状两者都吞掉失败）。旧平台线路的隔离在注册表启动前由 OpenGent 宿主完成，不改注册表启动逻辑。持久化、重试时机等设备策略留在 OpenGent 的清理账本。

不采用的两种做法：

- 占用 T3 Connect 的位置：那条路绑定 DPoP 令牌、relay 签名的铸造协议和设备审批，平台要仿造整套协议。
- 新增线路类型：要改连接模型、目录、解析器、存储格式，以及 Web 与移动端所有按线路类型分支的地方，每次合并上游都会冲突。

### 6.5 Gateway 层

`gateway.ts` 的两件事保留：HTTP 请求附加 `X-OpenGent-Authorization`，WebSocket 附加 `og_ticket`。origin→实例的表改为从实例目录派生，不再单独持久化。全局 `window.WebSocket` 的替换本次不动。

### 6.6 Provider 下发与热生效

**现状。** Runtime Agent 的 `Expand` 把模型相关的变量（如 `ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`）放进 T3 的进程环境，`settings.json` 的 `providerInstances` 里只写驱动名与模型列表。运行中更新时，只要展开后的进程环境与启动时不同，就返回 `restart_required`。

**依据。** T3 的 Provider 条目可以自带环境变量与启动参数，注册表在设置文件变化后立即重建 Provider。本地模式（D-098）已经这样写入 `opengent-claude` 与 `opengent-codex`（`apps/web/src/opengent/localPlatformModels.ts`）。

**目标做法。**

1. `Expand` 把每个 Provider 的模型变量写进该条目的 `environment`。进程环境只保留与 Provider 无关的变量（代理、`NO_PROXY`）；`NO_PROXY` 固定包含回环地址，避免第一个来源加入时进程环境变化。
2. 这样协议增减后进程环境不变，现有的 `sync_models` 通道（只合并写入 `providerInstances`，不重启 T3）就能直接使用。`putModels` 放开对协议增减的限制。
3. Codex 的供应商段继续由能力同步写入 `config.toml`（本来就是热同步）；只有 Key 变量改到条目里。改用启动参数是备选，实施时二选一。
4. 成员的 `env` 密钥不能覆盖平台托管的模型变量，这条规则保留：需要确认 T3 中条目变量优先于进程环境，并继续丢弃进程环境中的同名变量。
5. T3 侧的 `apps/server/src/opengent/providerPolicy.ts` 对平台写入的条目有过滤，需要允许 `environment` 字段并保留 R8 的检查。
6. Runtime 版本声明一个新特性；控制面只对声明了该特性的实例用新的下发方式，其余保持现状（NF-5）。

**ACP Agent 运行中安装。** 安装由 og-init 在容器内执行，装到成员家目录的 `.opengent/acp`（持久卷），不依赖挂载，K8s 上同样成立。现在只在启动的配置阶段调用。改为：控制面经现有的能力同步通道通知 → Runtime Agent 调用 `install_acp` → 成功后经 `sync_models` 写入条目。出站策略需要放行 npm 源或制品地址。

### 6.7 团队空间可用的 Agent 与模型

创建前可用 Agent 预览优先复用 D-131 已合入的 `GET /api/v1/me/provider-configs`（`getMyProviderConfigs`），满足 `AddEnvironmentDialog` 首卡的 Agent 摘要预览而不阻塞 UI 落地。

后续如需按项目维度补齐精确的 ACP 与模型列表，再新增只读接口 `GET /projects/{project}/agents`（`operationId: listProjectAgents`），调用者必须是项目成员，复用实例配置阶段算 Provider 的规则，返回标识、名称、种类（内置 / ACP）、Provider 条目键、是否可用、不可用原因与模型列表（不含凭据），保证不变量 6。

### 6.8 流程编排

`ensureEnvironmentAndStart`：输入是成员的选择，输出是一个可订阅的进度。

```mermaid
stateDiagram-v2
    [*] --> 选择环境
    选择环境 --> 创建中: 没有可用实例
    选择环境 --> 等待运行: 已有实例
    创建中 --> 等待运行
    等待运行 --> 连接中: 实例进入运行
    连接中 --> 准备项目
    准备项目 --> 就绪
    创建中 --> 失败
    等待运行 --> 失败
    连接中 --> 失败
    准备项目 --> 失败
    失败 --> 选择环境: 重试
    就绪 --> [*]
```

每一步都可以重入：创建带 `Idempotency-Key`；等待以实例目录中的状态为准；项目用 T3 现有的克隆接口（带阶段与百分比）或在 `/workspace` 下建目录；草稿用 `createNewThreadHandler` 打开，再用草稿存储的 `setModelSelection` 预选。取消时停止后续步骤，已创建的实例保留。

### 6.9 界面

按 [D-147](decisions.md) 定案：

- **彻底移除双模式组件**：删除 `OpengentModeChoice.tsx`、`OpengentModeSwitcher.tsx`、`desktopMode.ts` 与 `environmentScope` 互斥过滤；`OpengentAccountMenu` 常驻侧边栏底部（未登录也提供登录入口）。
- **原生 `AddEnvironmentDialog` 首卡薄插槽**：通过 `useOpengentAddEnvironmentSlot` 注入“云端环境”首卡与独立面板 `OpengentAddCloudEnvironmentPanel`（`routeTarget` / `prefill` 场景排他隐藏；桌面已登录默认选中首卡，未登录排在 SSH / 远程后引导登录；Web 端直出云端创建表单）。
- **连接设置页（`/settings/connections`）完整云端环境行**：在 `ConnectionsSettings.tsx` 的 `listedEnvironments` 中过滤掉平台云端条目，紧邻上方渲染 `<OpengentCloudEnvironmentRows />`（复用底层 45 行纯视觉壳 `<EnvironmentRow>` + `OpengentInstanceMenu`，**不侵入**上游 `SavedBackendListRow.tsx`），按 `<租户> · <团队空间>` 分组展示运行/休眠/唤醒中/失败/待删除/共享只读全部状态与操作。
- **侧边栏底部单行轻量云状态胶囊 + Popover**：删除 867 行 `OpengentInstancesSection.tsx`，在 `Sidebar.tsx` 底部同一挂载点替换为单行 `<OpengentCloudSidebarSlot />`（展示云端运行/休眠计数、创建/W2 唤醒预计秒数与告警、快捷 `+` 新建；点击弹出紧凑 Popover 可直接唤醒、休眠、重启、查看详情或跳转连接设置页），解决上游侧边栏原生无环境行导致 0 项目新建或休眠云环境“隐身”的问题。
- **跨信任域护栏与防误发**：输入框常驻执行环境标签（`本机` / `云端 · <团队空间>`）；按信任域隔离 `logicalProjectKey`、禁止跨信任域 `needsLoadBalancing` / `lendHostProject` / `peer_environment_links`；新线程默认目标按不变量 10 解析，云目标不可用时保留草稿并提示恢复，严禁回退本机。
- **Provider 设置页**：按目标环境判断——云端环境依据 `isOpengentPlatformConfig(serverConfig)` 与 D-131 `ManagedPolicy` 展示组织目录；本机环境保持上游行为，并可直接经 D-098（无需切模式）按服务端 `allow_model_virtual_keys` 策略接入平台模型。
- 组件与令牌沿用 t3code `apps/web` 现有的，不引入新的视觉体系。

### 6.10 托管策略（核心已随 D-131 落地）

上游的 Managed policy 由管理员在机器上放一个策略文件（Linux 为 `/etc/t3code/policy.json`），T3 server 启动时读取并对所有连接的客户端生效，界面在被锁定的设置旁显示组织名。D-131 已在实例启动期落地只读 `ManagedPolicy` 锁定 `allowedDrivers`、启动参数与受管环境变量；其余租户不常变策略（权限模式上限、遥测、浏览器访问等）按需扩展，不放凭据。

### 6.11 T3 Connect 的位置

平台承担的角色与 T3 Connect 相同（身份、环境目录、凭据代签、隧道），但两者不共用实现。本方案不占用 relay 的位置；按 [D-147](decisions.md) 部分修订 D-108：桌面个人环境的 T3 Connect 不再读取已删除的 `desktopMode`，改为独立的本机显式开关（默认关闭），严禁作用于云端环境，且在企业纯云端受管构建（`isLocalEnvironmentDisabled()`）中强制关闭（9.8）。

### 6.12 接口、协议与上游改动汇总

| 位置 | 改动 | 批次 |
| --- | --- | --- |
| `server/api/openapi.yaml` | `Instance` 增加 `environment_id`、`environment_url`、`environment_id_pending`、`environment_id_status`（已合入 #481）；`wake_estimate_seconds`（已合入 #480） | 已合入 |
| `server/api/openapi.yaml` | 新增只读 `getInstanceContentAccess`（6.13 W1）；`:connect`、`connectBreakGlassGrant` 增加 `wake` 参数（6.4）；SSO v2 与期望 `sid` | PR 1 |
| `server/internal/gateway`、`service/instance_access.go` | 普通实例被动入口 `wake=false` 返回 409（已合入 D-141）；补齐分享接收人 `og_ticket` 签发与 W1 支持头 | 已合入 / PR 1 |
| `server/api/openapi.yaml` | 可选新增 `listProjectAgents`；PRV-7 成员启用 Agent 接口（D-131 已交付 `getMyProviderConfigs` 与审批申请流） | 第三期 |
| `server/internal/oginit` | 启动 T3 前写入 `environment-id`（已合入 #481） | 已合入 |
| `server/internal/runtimeagent` | `Expand` 改为条目级环境变量；`putModels` 放开协议增减；运行中调用 `install_acp` | 第三期 |
| 数据库 | 6.2/W2 迁移已合入；PR 1 新增 `oidc_login_states` 与 `oidc_email_verifications` v2 列及索引（6.4） | PR 1 |
| t3code `packages/client-runtime/src/projectFaviconCache.ts` | 删除失败不再吞掉，`clearEnvironment` 返回真实结果（6.4，上游核心） | PR 2 |
| t3code `packages/client-runtime/src/connection/registry.ts` | 云连接源可显式选择重装时保留 `enabled` 与 `managedCleanup`；导出逐项返回结果的清理函数（6.4，上游核心） | PR 2 |
| t3code `apps/web/src/connection/platform.ts` | `mergePlatformRegistrations(localStream, cloudStream)` 双流并集（D-147，M3 已改过的文件） | PR 2 |
| t3code `apps/web/src/connection/storage.ts` & `composerDraftStore.ts` | 底部导出处薄装饰器包装云环境 `og1:` 分区与独立凭据存储、隔离旧平台线路；`composerDraftStore` 持久化按环境拆流（D-147） | PR 2 |
| t3code `apps/web/src/connection/catalog.ts` | 去掉 `visibleCatalogAtom` 双模式过滤，回退为上游原样 | PR 3 |
| t3code `sidebarProjectGrouping.ts` / `useDraftEnvironmentRouting.ts` / `ChatMarkdown.tsx` / `EnvironmentsMap.tsx` | 跨信任域护栏：按 `unmanaged` vs `opengent:<tenantId>` 隔离项目合并、禁跨域负载均衡、禁 PR `lendHostProject` 借用、禁云端 `peerLink` | PR 3 |
| t3code `apps/web/src/components/Sidebar.tsx` & `SidebarChrome.tsx` | 底部 1 行挂载 `<OpengentCloudSidebarSlot />`（替换 867 行 `OpengentInstancesSection`）；删 `<OpengentModeSwitcher />`，常驻 `<OpengentAccountMenu />` | PR 3 / PR 4 |
| t3code `apps/web/src/components/settings/ConnectionsSettings.tsx` | `listedEnvironments` 过滤云条目，上方 1 行插槽渲染 `<OpengentCloudEnvironmentRows />`（复用 `<EnvironmentRow>`，不改 `SavedBackendListRow`） | PR 4 |
| t3code `apps/web/src/components/settings/AddEnvironmentDialog.tsx` | 首卡薄插槽 `useOpengentAddEnvironmentSlot` 注入“云端环境”卡片与面板（`routeTarget`/`prefill` 排他） | PR 5 |
| t3code `apps/server/src/opengent/providerPolicy.ts` | 允许平台条目的 `environment` | 第三期 |
| t3code `packages/opengent-instances` | 实例目录（合入分享）、云连接源、W1 核验与清理账本/墓碑、默认目标纯函数、状态纯函数、`ensureEnvironmentAndStart`（含 W5） | PR 2–5 |
| t3code `apps/web/src/opengent` | 删除双模式组件与旧映射表；降级 `OpengentUpdateGate` 不锁本机；实现 `OpengentCloudSidebarSlot`、`OpengentCloudEnvironmentRows`、`OpengentAddCloudEnvironmentPanel` 与只读休眠视图 | PR 2–5 |
| `admin-web/src/features/auth`、`admin-web/src/api`、`sdk/typescript` | `opengent-auth` 身份变化广播、`opengent:platform-refresh` 锁、401 刷新前核对 `(sub, sid)`（6.4） | PR 1 |
| `server/internal/http/handler/sso.go`、`auth.go`、`service/sso.go`、`service/auth.go` | SSO v2 浏览器绑定 `__Host-og_sso` 两段提交、期望 `sid` 与 409 `SESSION_CHANGED`（6.4） | PR 1 |
| t3code `apps/desktop`（OpenGent preload / IPC / auth） | 原生登录提交纳入信号量、清空会话失败上报、云凭据按键独立存储 IPC（6.4） | PR 2 |

客户端与 Runtime 之间的 RPC 协议不变。

### 6.13 休眠与唤醒体验补齐（借鉴 vmbridge）

[vmbridge](https://github.com/vkpdeveloper/vmbridge)（对照 `9898bf1`）是单用户工具，Gateway 把多台会休眠的 VM 聚合成一个 T3 环境。OpenGent 每个实例有独立 T3 Runtime；实例访问路径承担鉴权、路由和凭据剥离，直接转发 T3 流量，无需聚合多实例投影。以下只借鉴其体验做法，不借鉴聚合层、Bridge 明文持有聊天投影、单密码与全 VM 环境变量、无登录观看链接。

**W1 休眠历史的撤权清理与回归测试**（第二期，归入步骤 6 与 §7.5 验收）
- 复用现有环境移除与缓存清理函数，新增由平台**确认**的授权失效触发：共享撤回、实例转移与删除、成员移除。确认失权后立即停止展示与订阅；IndexedDB 清理失败要重试，不能只记警告。仅凭实例列表单页缺项或请求失败不判定撤权。
- 展示判据：每次重开客户端、恢复前台或 share 授权到期时，**只读**调用步骤 6 新增的 `getInstanceContentAccess`（`GET /api/v1/instances/{id}/content-access`）。不调用 `:connect` 或 `connectBreakGlassGrant`：两者在默认参数（`wake=true`）下、实例休眠时都会调用 `WakeForAccess`，能配对时还签发凭据，返回的 `expires_at` 是凭据到期。也不用 `getInstance` / `listBreakGlassGrants` 拼判据：前者对已被移出项目、仍可见详情的管理员返回所有者匹配，后者对已移出项目的接收人仍返回 `active` 的 share。
  - 服务端：从 `instance_access.go` 抽出只读判定函数，入参为租户、实例 ID、用户，返回 `{决定, 原因, 匹配的授权行}`；校验租户成员与项目有效；所有者与 share 要求本人仍在项目内，Break-glass 沿用现有 SQL 分支（允许项目外申请人）。删除状态不在共用函数里判定：新接口映射层对 `DeletePending`、`Deleting` 返回带头 404（客户端据此清除该环境的连接、凭据与内容；实例目录仍保留 `DeletePending` 的管理行，所有者可在该行“撤销删除”，撤销后回到 `Stopped`，旧正文仍为空）（删除宽限期内恢复实例后缓存需重新积累），`Purged` 已被路由查询过滤，同为 404；Gateway 保持现状（`DeletePending` / `Deleting` 返回 409 `INSTANCE_UNAVAILABLE`，经原有 `InstanceReachable`）。两个入口各自映射，Gateway 行为不变：Gateway 传路由记录中的可信租户，仍接受 Break-glass（含项目外的有效 Break-glass），保持现有的 403 `PERMISSION_DENIED` / 404 映射，并独立处理 `WakeForAccess`、`InstanceReachable`、`TouchActivity`。新接口传请求解析出的租户，只接受所有者或 `kind=share`，不调用上述三者。
  - 新接口返回 `{access: owner|share, scopes, expires_at?, grant_id?, instance: {state, environment_id, environment_url, environment_id_pending, environment_id_status}}`（`grant_id` 为匹配的分享授权 ID；共享接收人读不到实例详情，连接源据 `instance.state` 决定是否自动配对）：owner 的 `scopes` 取 `oginit.MemberScopes`；share 取 `domain.BreakGlassScopes(grant.IncludeFilesystem)`，`expires_at` 取同一条 share 的 `ExpiresAt`。没有可见授权依据（从未共享、撤回、过期、接收人或所有者被移出项目、跨租户）一律 404 `NOT_FOUND`，不另设专码，以免同租户成员借此区分他人的私有实例与不存在的实例。租户停用沿用 403 `TENANT_SUSPENDED`。
  - 支持信号：`guarded` 匹配到 `getInstanceContentAccess` 时在请求上下文打标记；按 `op.id == "getInstanceContentAccess"` 匹配；正常响应预置头 `X-OpenGent-Content-Access: 1`，成功与错误响应都带 `Cache-Control: no-store`（客户端同时用 `cache: "no-store"`）；错误路径在 `clearResponseHeaders` 之后、写状态之前按该标记恢复此头，使认证、租户解析提前返回的错误也带头。`openapi.yaml` 声明该头；Gateway 的 `Access-Control-Expose-Headers` 增加它（Electron 渲染进程跨域读取需要）；客户端经 SDK 的 `raw` 客户端调用，从同一次 `response` 读取状态、错误码与头值（普通资源方法会把失败转成 `OpenGentApiError`，丢失响应头）。旧控制面或滚动发布中的旧副本经 `NoRoute` 返回无头 404。
  - 客户端：只有**本次响应**满足 `头值恰为 1 && ((HTTP 404 && code == NOT_FOUND) || (HTTP 403 && code == TENANT_SUSPENDED))` 时，才视为明确无权，先停止展示再清理该环境的缓存与凭据。不带该头的 404 或 403、401（恢复认证后重新核验）、网络失败或 5xx，只隐藏待核验内容、保留缓存以便重试，离线展示与否按 9.13 决定。401 可带支持头，按最终响应（SDK 刷新令牌重试之后）判断，仍只隐藏。连接规则分三种起始状态：首次启动（含新设备）——核验完成前不注册、不连接；已有健康连接的前台复核——不断开、只隐藏正文；状态过期需要新连接——按 6.4，Gateway 不唤醒。核验完成前缓存与凭据不动；目录重载出现空快照或不完整分页时不发布移除，收到上述明确失权响应后才发布移除（§6.4 的“条目消失即清理”以此为准）。200 且授权变化时按 6.4 换授权代号：旧代号数据作废清理、相关窗口重载，新代号从空开始；share 都含 `orchestration:read`，`filesystem:read` 不影响对话缓存。`expires_at` 随缓存保存，到期即停止展示。
- 独立验收（逐项报告）：
  - W1-A1 前置注销成功后发起页不整页重载、登录流程继续。
  - W1-A2 随后密码错误或 IdP 取消时不恢复旧账号内容，另一同源页已重载。
  - W1-A3 `owner → share → owner` 每次生成新授权代号。
  - W1-A4 授权代号变化后旧命名空间在所有纳入清单的存储中都不可读。
  - W1-A5 租户 `A → B → A` 只恢复 A 分区，B 分区未被清理。
  - W1-A6 项目图标首次删除失败时账本记为失败并重试成功。
  - W1-A7 升级前为所有者、升级时已变为同一租户共享接收人（含首次重启更换环境 ID）：放入一条带唯一标记的旧草稿，挂起首次 share Runtime 响应，冷读不到旧正文、旧凭据、旧路由许可与该草稿，编辑器首帧也没有该草稿。
  - W1-A8 同一成员登出后再登录原租户、打开原实例，未发送草稿不恢复；实例已撤权时同样不恢复。
  - W1-A9 过期但仍存在的凭据记录被实际删除后才销账。
- 补充验收（细项清单）：
  - 经完整 router 模拟用户已被移出租户，最终 404 带头。
  - 带头与无头的 `TENANT_SUSPENDED` 成对验收（前者清理，后者只隐藏）。
  - 从 Electron 渲染进程经 Gateway 核验，确认撤权后缓存确实清除。
  - 客户端关闭期间实例被删除、宽限期内重开，返回带头 404 并清理。
  - 同一所有者、同一 `DeletePending`（及 `Deleting`）实例，内容核验返回带头 404，Gateway 仍返回 409。
  - 完全退出 → 实例被删 → 重开后目录始终缺项，仍从本机缓存索引发起核验，带头 404 后清除。
  - 首次 IndexedDB 清理或凭据删除失败、目录快照不变时内容持续隐藏，重试后两者确实删除才销账。
  - （起始状态：冷启动）重开后从 W1 挂起、到休眠实例核验成功、列表出现、成员从侧边栏打开及直接重开线程查看正文，全程连接驱动调用次数为零。
  - 客户端停在退避、后台完成休眠、恢复前台且延迟目录刷新时，审计无 `reason=access` 唤醒。
  - 旧墓碑清理延迟到 `200 share` 返回后执行，新对话与 share 凭据保留、旧所有者数据已清除。
  - 目录返回 `running` 后实例休眠，owner 与 share 的自动配对均无新增 `reason=access` 操作。
  - 同窗口：A 登出、重载后 B 登录并打开同一运行中实例的 share，B 打开线程的**首帧**只含 B 的数据。
  - 另一旧窗口：A 的旧窗口在 B 落盘后释放迟到写入，A 的写入只落在 A 分区并被清除，第三个新窗口冷读 B 的 share 凭据与 `loadShell` / `loadThread` 仍完整。
  - A 登出时清理失败 → A 重新登录原租户并连上原实例 → 释放旧清理 → 冷读仍取得本次凭据、缓存、本机索引与 W4 路径。
  - Web 注销请求未送达 → 整页刷新 → 恢复网络后仍停在登录页。
  - 两个标签页（均为升级后版本）：A 页离线登出、B 页显式登录，B 仍可刷新会话。
  - A 页排队中的注销在发出前放弃，A 页排队中的刷新若得到 B 的身份则重载为 B，不保留 A 的账号视图。
  - 成员页换号后旧 Admin 页触发 401 刷新或注销，以及反方向换号，结果相同。
  - 迟到的 SSO 回调完成后各页一致显示最后一次成功登录的身份。
  - 旧页注销不能吊销新会话（返回 `SESSION_CHANGED`）、旧刷新响应不能覆盖已完成的新登录（直接检查最终 Cookie 所属会话族）。
  - 不带匹配 `__Host-og_sso` 的回调不改写当前会话。
  - Admin 401 刷新得到新身份时，以新身份发出的旧写请求为零。
  - 同一账号两个租户各开一页，切换其中一页的租户只影响该页分区。
  - 两页原处同一租户、其中一页切走，留下的页面仍可使用自己的缓存。
  - 在租户 A、B 间切换后用户被移出 A，后台核验扫到 A 分区（或切回 A）返回带头 404 并删除 A 分区数据，B 分区仍可读。
  - SSO callback 的 query string 不出现在代理日志。
  - 注销 5xx 后重新登录，以及另一页在 IdP 等待期间登录并刷新，两例都由新开页面冷启动恢复并核对实际 `sid`。
  - 成员端 Gateway 写请求在换号后重发次数为零。
  - 从管理台复制的原 `login_url` 直接打开，已绑定账号与首次邮件验证均能完成（`auth.sso_flow_v2=true` 下含“Web 离线登出 → 恢复网络 → 打开旧书签 → 规范化至发起页完成 SSO”；`auth.sso_flow_v2=false` 下经登录发起页携带 `_og_sso_nonce` 完成 SSO 恢复）。
  - 普通共享接收人在新设备上分别打开运行中、已休眠实例：前者（普通 `project_member`）取到 Gateway 票据、WebSocket 实际收到线程数据，并用 W1 返回的授权配对，后者出现环境行且零次自动配对。
  - 同一人收到新分享（权限变窄）而旧会话吊销尚未完成时，客户端只使用新授权的权限。
  - 前置注销成功后发起页未整页重载、继续当前登录流程。
  - 随后输错密码或 IdP 取消时发起页停在登录页、不恢复旧账号内容。
  - 另一同源页立即重载并清除旧账号视图。
  - 成功切换账号后两页都按新登录代号建立新分区。
  - 租户 A → B → A 往返后 A 分区经 W1 核验恢复、B 分区未被清理。
  - `owner → share → owner` 往返每次都是新授权代号、旧代号内容不被读出。
  - `DeletePending` 实例的管理行仍在，从该行撤销删除后回到 `Stopped`、旧正文仍为空。
  - 从真实 `/break-glass/$grantId` 链接进入：休眠 share 零配对、零唤醒。
  - 项目外 Break-glass 实际建立 WebSocket 并读到线程，结束后 origin 与会话被移除，调用内容核验仍得 404。
  - owner 降为 share、A 窗口清理销账并恢复展示**之后**才释放 B 窗口的旧整份 shell / thread 快照与 Git refs / PR diff 写入。
  - 让一个唯一路径只出现在项目图标元数据与检查点文件列表中，share 冷读时该路径、旧对话与旧凭据均不存在，当前 share 凭据可用。
  - 带路径的实际图标记录在降权后被清除、首次删除失败后重试成功、另一分区图标仍可读。
  - 错误密码返回 401 后页面显示登录失败、另一标签页随后能成功登录。
  - `verifySignup` 返回 `pending_approval` 或无效令牌时最终 Cookie 的 `sid` 不变，`approved` 时为新 `sid`。
  - 分享 A 换发为 B 时 A 键首次删除失败，重开后冷读 A 键为空、B 键可用。
  - owner 降为 share 后冷读一条真实 Git ref 已消失。
  - 当前在租户 B、A 授权仍有效，后台核验后 A 缓存保留。
  - `bound` 完成前成员行已不存在，完成后仍无成员、无会话。
  - A、B 两窗口都连着旧分享，A 核验出新 `grant_id` 后 B 的旧连接已停用、冷读旧键为空、新键可用。
  - `bound` 登录前 IdP 已降权，完成后角色已降。
  - 两段之间平台管理员已改权，完成后结果符合现有组映射语义。
  - `Unavailable` 的“刷新状态”不发生命周期请求。
  - 共享接收人在休眠实例上可读已有缓存、缺页显示等待提示、生命周期请求为零。
  - `auto_join` 两段之间同邮箱已注册时完成失败。
  - `auto_join` 首次登录的完成前放弃、重复完成与正常完成，分别核对成员、会话与审计。
  - 先离线登出 → 开关关闭 → 已绑定账号显式 SSO → 刷新后仍是新会话。
  - 定时唤醒期间不发起连接，目录确认 `running` 且 W1 通过后才连接。
  - A、B 先后发起 SSO，A 的迟到回调绑定失败或被取消后，B 的完成 `POST` 仍成功。
  - B 的 `authorize` 响应先于 A 的成功响应到达时，B 回跳仍成功。
  - 同一封有效验证邮件在错误浏览器提交时不消费，随后在原浏览器（绑定仍有效）仍可成功。
  - 原浏览器已发起第二次 SSO 后旧邮件失败、第二次流程仍可完成。
  - 原标签页、无第二次登录、在邮件有效期末完成验证。
  - 升级前发信、升级后在新版页面确认 v1 邮件成功。
  - 验证预览响应不含 `return_to`。
  - 同源但随机值不同的标签页不发完成 `POST`。
  - 两个兼容版本副本、不同开关值交叉：由已开开关的副本发起、关闭开关的副本处理 callback 与完成 `POST`。
  - 重复 callback 后原完成码仍可用。
  - 两段之间成员被停用则拒签，成员有效则按当前组映射计算最终角色并执行最后管理员保护。
  - 两段之间停用 SSO 或更换 issuer，均不签发、不写 Cookie。
  - IdP 显示名与邮箱前缀不同的 `auto_join` 账号开户后名字为 IdP 显示名。
  - `sid` 契约三例：旧客户端省略 `sid` 维持原行为，原生端请求体提交 Refresh Token 维持原交付，不匹配的 `sid` 返回 409 且响应无 `Set-Cookie`。
  - 退出清理三项销账之后才释放旧窗口的迟到写入，冷读 A 的缓存、凭据与索引仍为空。
  - 新标签页打开验证邮件 → 复制链接到原标签页完成验证。
  - 离线登出 → SSO 成功进入新账号。
  - 离线登出 → SSO 取消 → 刷新仍停在登录页。
  - 同一账号 owner 降为 share 后，同一环境里冷读一条真实 PR diff 与原 owner thread 均已删除。
  - 两个 Electron 渲染窗口分别写删不同云凭据键互不影响。
  - 同一账号 owner 降为 share 后，share 凭据不被所有者凭据的墓碑删除。
  - 清理后检查一条实际 PR diff 查询记录已删除。
  - `/_og/session`：休眠时兑换返回 409 且无唤醒，显式唤醒后用新票兑换成功。
  - 以下两条单独报告结果并直接读实际凭据存储与 `loadShell` / `loadThread`：①旧窗口写回后，仍失权的账号重扫清除。
  - ②账号或权限已变化，旧清理不删除新授权数据。
  - 两个同时可见的窗口，A 确认失权后 B 立即隐藏正文。
  - 同一客户端连续经历“已连接 → 休眠 → 打开原线程 → 唤醒后恢复”，休眠期间缓存仍在、实例请求为零。
  - 运行中实例恢复前台复核期间正文不可见，复核失权后条目移除并清理。
  - 双标签页：A 清理并销账后，B 携旧注册项重新发布快照、释放延迟正文写入。
  - B 写回期间内容始终不展示，下一次启动或恢复前台的墓碑清理后，实际凭据存储与 `loadShell`、`loadThread` 均无旧内容。
  - 实例转入休眠后不再发起新连接（审计无唤醒）。
  - “休眠 → 唤醒后恢复”断言原条目被 `setEnabled(true)` 恢复。
  - 旧版升级后首次启动与恢复前台两种情况分别挂起 W1，断言驱动调用为零、当前线程页面隐藏。
  - 首次凭据删除失败 → 完全退出 → 目录持续缺项 → 重开后实际凭据已删。
  - 新设备上运行中实例先核验再连接。
  - 已缓存实例在目录第二页、第一页先返回且核验随后返回无头 404 时，期间不展示、缓存与凭据仍在。
  - 带头 401 时隐藏并保留，恢复认证取得 200 后再展示。
  - 所有者与 share 接收人分别核验休眠实例，零唤醒、零凭据签发、无 `TouchActivity`。
  - share 接收人被移出项目但授权仍为 `active`，以及仍是实例所有者的租户管理员被移出项目，两例新接口均返回带头的 404，客户端停止展示并清理缓存。
  - 同一个被移出项目的所有者，Gateway 仍返回 403 `PERMISSION_DENIED`。
  - 项目外的有效 Break-glass 在 Gateway 仍能通过授权，但新接口返回 404。
  - 同属两个租户的人用错误租户头核验自己的实例得到 404。
  - 不带该头的 404（模拟旧控制面未注册路由）只隐藏、不清理。
  - 客户端关闭期间实例转移、新所有者又把它共享给原所有者，重开后核验返回 `200 {access: share}`，旧代号的全部本地数据被清除。
  - 挂起 share 的首个 Runtime 响应时，原窗口首帧与 share 存储中都没有旧 owner 正文。
  - share 在线读取后，只读视图展示该次授权取得的对话。
  - `DeletePending → 带头 404 → 首次删除失败 → 撤销删除 → Stopped` 后重新核验，旧正文仍为空（旧代号清理持续重试成功）。
  - 同一登录内 `owner → share → owner` 后释放旧窗口写入，最终 owner 命名空间只有新数据。
  - 分享 A 换发为 B 后，A 落盘与迟到写入的数据均不能被 B 冷读。
  - 从已有会话成功切换账号一次，发起页不中断、其他页重载为新账号。
  - 实例转移后原所有者仍有管理权，但其对话与路径缓存都不可读且被清除。
  - 共享用户在线 `@` 搜索后本机路径缓存始终为空。
- reducer 回归测试：先恢复含线程 A、B 的本机 shell，再到 `resolvedRepositoryIdentityRoots: []` 且 `threads: []` 的补充帧，断言 A、B 仍在且顺序不变；随后权威快照只含 B，断言 A 被移除。
- §7.5 验收区分两类：浏览、滚动、查找、缺页及被拦下的操作，对实例零 HTTP/WS、审计无唤醒、实例仍休眠；明确继续工作后另行验证生命周期操作、连接与草稿。Web 刷新与 Electron 完全退出重开分别给出结果。

**W2 唤醒进度与预计耗时**（第二期，步骤 15–16；步骤 15 服务端与主仓 SDK 已合入，步骤 16 客户端消费待合入）
- 样本：`operations` 中 `type=wake`、`status=succeeded` 的操作，单次耗时取 `finished_at - created_at`（与客户端计时起点一致，不用 `started_at`）。新增迁移给 `operations` 增加可空列 `target_id`、`wake_kind`（`warm` / `cold`）与 `capacity_waited boolean not null default false`：唤醒操作创建时（`lifecycle/ops.go`）记录当次目标，成功完成时在就绪事务内核对目标未变并写入唤醒方式（旧版本创建、没有目标的唤醒不作为样本）；`capacity_waited` 由触发器在 `waiting_reason` 被写为非空（`NO_CAPACITY` / `UNSCHEDULABLE`）时锁存，切阶段、清除等待与 `FinishOperation` 都不复位，滚动升级期间旧 worker 的写入同样生效。历史行为 `NULL / NULL / false`；采样要求 `target_id`、`wake_kind` 均非空。
- `wake_kind`：沙箱目标按 `domain.SandboxWake`；Node（`HibernateStop`）、SSH（停服务）、K8s / K3s（缩到零）记 `cold`；未核实的驱动不写，样本不计入。沙箱驱动必须是已注册驱动才按能力取值：`SandboxCapabilities` 对配置了但未注册的驱动回退为空能力、再被补成 `HibernatePause`，这种回退不能记为 `warm`。写入与估计共用同一个判定函数。回归测试（真实 PostgreSQL）：一次 wake 经历“等待容量 → 切阶段 → 成功”，断言估计排除该行。SDK 副本用 `make t3code-sdk CHECK=1` 核验。客户端雪花图标仍只依据 `sandbox.wake`。
- 估计：同一 `(target_id, wake_kind)` 下 `capacity_waited=false` 的最近 5 条样本取中位数，少于 3 条不给。service 对已授权的一页实例取目标集合，带 `tenant_id` 一次查询，先筛选再按组取最近 5 条；详情复用同一方法；handler 只映射。
- 接口：`Instance` 增加可选只读整数 `wake_estimate_seconds`，仅 `state=hibernated|waking` 且有估计时返回。spec-first，`make gen` 后同步 t3code 内的 SDK 副本。
- 客户端：状态计算在 `opengent-instances`，文案在 Web 翻译层（ICU 复数、`Intl` 格式化）。显示"约 N 秒"，不做倒计时；从当前唤醒操作的 `created_at` 起算，超过估计 2 倍改为"仍在唤醒…"；等待容量时优先显示等待原因；无估计时显示普通"唤醒中"。不在聊天记录中插入合成提示。

**W3 休眠历史里的显式继续入口**（第二期，步骤 16）
- 浏览缓存历史不唤醒（PRD §11.4.4）。不采用 vmbridge 的"打开线程 / 打字 / `@` / 上传即预唤醒"，是否自动唤醒列为 9.14。
- 共享接收人只能只读查看，不显示“唤醒并继续 / 启动并继续”，实例休眠时提示“等待所有者唤醒”。所有者在只读视图点"唤醒并继续"发 `:wake`；`Stopped` 点"启动并继续"发 `:start`。进入 `waking` / `starting` 后跟踪已有操作；按钮执行中禁用，同一意图重试复用同一 `Idempotency-Key`；收到 409 刷新状态。草稿不自动发送（9.12）。`:wake` / `:start` 可能返回 `type=rebuild`、`state=rebuilding`（受保护重建）：客户端跟踪 202 返回的实际 `operation.id` 与类型，重建时显示重建进度、不显示唤醒估计。验收：普通点击各有一条 `wakeInstance` / `startInstance` 审计；丢回执重试只产生一个实际操作 ID（同键重放另有 `idempotent_replay=true` 审计，不算新操作）。

**W4 休眠时 `@` 文件名**（第二期，步骤 17 — **已实施**）
- 当前没有一次返回完整 worktree 清单的 RPC（`projects.searchEntries` 至多 200 条，`projects.listEntries` 只列单层），客户端与 Runtime 的 RPC 协议不改。
- 第一版只缓存实例在线时 `@` 搜索已返回的路径，按 `完整分区 ID（含登录代号） + 授权代号 + environmentId + worktree` 分区（物理键 `og1:<partitionId>:<authGen>:<environmentId>:seen-paths:v1`），标注"仅本机已见路径，采集于 X"；休眠时本地匹配（对实例零 HTTP/WS），选中只插入路径引用，发送仍需继续工作。首版只对实例所有者启用；共享访问者不缓存路径。
- 保留策略已按 9.13 / 9.15 确认：**默认永不过期，除非删除**——随 W1 失权 / 实例转移代号轮换 / 登出 / 切换账号原子清除，同时支持所有者在云端环境菜单中手动清除（`清除已见路径缓存`）；平台不可达导致 W1 无法核验（`indeterminate`）时 fail-closed 隐藏且不清空本地缓存。完整清单不作为验收条件。

**W5 "新建并开始"的意图记录**（第一期步骤 2 的补充）
- 意图按平台账号、租户、项目隔离，记录：步骤、首次请求时间、各平台操作各自的 `Idempotency-Key`、已知实例与操作 ID、Runtime `commandId`、客户端预分配的 `threadId`、草稿引用。不含消息正文、附件内容或凭据。
- 首次创建请求前，意图里持久化本次生成的实例名与原始创建参数。24 小时幂等窗口内按原参数和原键重放。超窗且创建结果未知时停止自动创建，意图停在“待确认”：按实例名在本人该项目中查到的结果只作为**候选**展示（实例名只在租户、项目、所有者内对未清除实例唯一，且可被改名，旧名可被复用），由成员确认采用某个实例或明确重新创建；客户端不自动采用、不自动发起第二次创建。收到 launch 回执或确认线程与首条消息已被接受后清除意图。
- 验收：创建返回前断网、launch 返回前断网、超窗后重开（含“A 已创建但回执丢失，A 改名后 B 复用旧名”：只把 B 列为候选，不自动采用）、换账号后不恢复他人意图；断言：自动恢复路径不追加第二次创建；“待确认”时允许零线程、零消息；成员明确选择重新创建单独计数，不计入自动恢复；恢复同一次已发送的 launch 后只有一个线程。首条消息单独验收：只点“开始”、恢复到草稿时为零条；成员已点发送且 launch 回执丢失时恰好一条。

W6 月度预算、W7 个人全局指令、W8 桌面端端口映射到本机不在本方案实施，列为 9.16–9.18。

## 七、实现流程

### 7.1 时序：新建并开始（没有可用实例）

```mermaid
sequenceDiagram
    participant U as 成员
    participant C as 客户端
    participant P as 控制面
    participant G as Gateway
    participant R as 实例（T3 Runtime）
    U->>C: 选 Agent、模型、代码来源，点开始
    C->>P: createInstance（Idempotency-Key）
    P-->>C: 202 + Operation
    P-->>C: 事件流：Provisioning → Starting → Running
    C->>P: getInstanceContentAccess（6.13 W1）
    P-->>C: 200 {access: owner, instance: {state: running, environment_id_status: applied}}
    C->>P: :connect?wake=false（自动配对）
    P-->>C: 连接凭据
    C->>G: 换取会话
    Note over C: 实例目录更新，连接源带凭据发布启用的条目
    C->>G: 建立连接
    G->>R: 转发
    R-->>C: 环境描述符（environmentId 与平台给的一致）
    C->>R: 克隆仓库或创建目录
    R-->>C: 克隆进度，完成
    C->>C: 打开新线程草稿，预选 Provider 与模型
    U->>C: 发送第一条消息
```

第一期中"连接源输出条目"这一步由现有的配对流程（`enterInstance`）代替，也不调用 `getInstanceContentAccess`（W1 随第二期步骤 6 引入）、不带 `wake=false`，沿用 `enterInstance` 现有的配对调用。

### 7.2 时序：管理员新增模型来源

```mermaid
sequenceDiagram
    participant A as 租户管理员
    participant P as 控制面
    participant RA as Runtime Agent
    participant I as og-init
    participant T as T3 Runtime
    participant C as 成员客户端
    A->>P: 为项目发布新协议的路由组
    P->>RA: PUT /v1/models（经能力同步通道）
    RA->>RA: 重新展开，进程环境未变
    RA->>I: sync_models（只含 providerInstances）
    I->>T: 合并写入 settings.json
    T->>T: 监视到变化，重建 Provider
    T-->>C: 推送新的 Provider 与模型列表
    Note over C: 模型选择器出现新的 Provider，进行中的回合不受影响
```

Runtime 不支持新的下发方式时，第三步返回 `restart_required`，控制面发出实例提示，客户端按 5.7 最后一行显示。

### 7.3 时序：打开客户端

```mermaid
sequenceDiagram
    participant C as 客户端
    participant P as 控制面
    participant G as Gateway
    C->>P: 登录态有效，拉取实例列表并订阅事件流
    P-->>C: 实例 A 运行中，实例 B 已休眠
    Note over C: 核验对象 = 目录 ∪ 本机缓存索引（按实例 ID 去重）
    C->>G: A、B 的 getInstanceContentAccess（经 Gateway 到控制面，只读）
    G-->>C: A：200 {access: owner, running + applied}；B：200 {access: owner, hibernated}
    Note over C: B 由只读历史视图展示授权范围内的缓存线程；不向 B 的实例发任何 HTTP/WS
    C->>G: 按 owner 权限用已存的会话连接 A
    G-->>C: A 的会话被拒（已吊销）
    C->>P: A 的 :connect?wake=false（自动补凭据）
    P-->>C: 新凭据
    C->>G: 重新连接 A
```

### 7.4 分期与步骤

按 [D-147](decisions.md) 重排；强约束：**先完成来源分区隔离，再删除模式切换器**。

每一步是一个可以独立合并的 PR。t3code 的改动在其仓库内提交，主仓库更新子模块指针。接口改动按 spec-first：先改 `openapi.yaml`，`make gen`，再实现。

**已完成基石（保留复用）**：
- **步骤 0（已完成，D-141）**：被动访问休眠实例不唤醒，返回 `409 INSTANCE_UNAVAILABLE`。
- **步骤 4（服务端已合入 #481，D-118）**：平台派生 `environment_id`、`og-init` 写入与 `pending` 闸门（`complete` 切闸归 PR 2）。
- **步骤 5（部分已合入 #483）**：自有项目与 `InstanceDirectory`（合入分享、W1 与 Gateway origins 归 PR 2）。
- **步骤 15（服务端与 SDK 已合入 #480）**：W2 唤醒耗时样本与 `wake_estimate_seconds`（客户端消费归 PR 4）。

**后续 PR 推进顺序**：

| 阶段 | 批次 / 步骤 | 仓库 | 内容 | 验收 | 依赖 |
| --- | --- | --- | --- | --- | --- |
| 止血（可选独立） | 步骤 1 停用非运行环境 | t3code | 实例变为非运行时 `setEnabled(false)`，运行时启用 | 客户端收到非运行状态后停止重连、休眠能保持 | 无 |
| 底座隔离 | **PR 1（步骤 6 服务端）** | server、sdk、admin-web | `getInstanceContentAccess` 及 `X-OpenGent-Content-Access: 1` 支持头、分享 `og_ticket` 签发、`:connect?wake=false`、SSO v2 绑定与期望 `sid`、`admin-web` 同源锁与广播 | 6.13 W1 服务端与 SSO v2 全量单测/集成测试 | 4、9.19 |
| 底座隔离 | **PR 2（步骤 6 客户端）** | t3code | `client-runtime` 2 处微改；`InstanceDirectory` 纳入分享与 W1 账本/墓碑；`partitionedStorage`（含 `composerDraftStore` 按环境拆流）；`PlatformConnectionSource` 双流并集（`latestLocal ∪ latestCloud`）；开闸 `rollout environment-id complete` | ENV-2 至 ENV-9；W1-A1 至 A9；D-141 零 `reason=access` 唤醒；双流抖动互不误伤 | PR 1、4、5、9.2、9.13 |
| 共存切流 | **PR 3（去双模式 + 护栏）** | t3code | 跨信任域 4 项护栏（`logicalProjectKey` 信任域隔离、禁跨域 `needsLoadBalancing`、禁 PR `lendHostProject` 借用、禁 `peerLink`）；默认新线程目标纯函数；降级 `OpengentUpdateGate` 不锁本机；D-098 免切模式直用、D-108 改独立本机开关；**删除 `ModeChoice`、`ModeSwitcher`、`desktopMode` 与互斥 `environmentScope`** | 离线本机即用；本云同名仓库分列不串稿；登出/版本过旧零影响本机；`OPENGENT_REMOTE=0` 回归通过 | PR 2 |
| 界面合并 | **PR 4（步骤 7 + 16）** | t3code | 删除 867 行 `OpengentInstancesSection` 与 `enterInstance` 旧映射；`ConnectionsSettings` 接入 `<OpengentCloudEnvironmentRows />`（复用 `<EnvironmentRow>`）；`Sidebar` 底部接入单行轻量 `<OpengentCloudSidebarSlot />` + Popover；只读休眠历史视图 + W2 唤醒耗时 + W3 `[唤醒并继续]`；全局成员端文案替换为“云端环境 / 团队空间” | ENV-1、ENV-5 至 ENV-7、ENV-10、UI-1、W2/W3 验收、`make t3code-sdk CHECK=1` | PR 3、15 |
| 添加环境与自动创建 | **PR 5（原步骤 2/3 融合）** | t3code | `AddEnvironmentDialog` 首卡薄插槽 `OpengentAddCloudEnvironmentPanel`（零键盘输入 + 高级选项折叠 + D-131 `getMyProviderConfigs` 预览 + `QUOTA_EXCEEDED` 就地休眠自愈）；`ensureEnvironmentAndStart` + W5 幂等恢复接入 Web 空状态、`CommandPalette` 添加项目与 `BranchToolbar` 草稿切云端 | START-1 至 START-7；5.7 全覆盖；登录零静默创建；W5 断网/超窗恢复 | PR 4、9.5、9.6、9.12 |
| 第三期 | 步骤 8–12（Provider 热生效） | server、sdk、t3code | 可选 `listProjectAgents`；`Expand` 条目级环境变量与 `putModels` 放开协议增减；ACP 运行中安装；本机与云端组织模型展示组件统一 | PRV-2 至 PRV-8；旧 Runtime 退回重启 | 9.7、9.9 |
| 第四期 | 步骤 13 / 14 / 17 | server、runtime、t3code | 托管策略扩展（6.10）；W4 休眠 `@` 已见路径（9.15）；M5 `apps/mobile` 复用 `@opengent/instances` | 随 M5 与 9.15 验收 | PR 2 |

可以并行的：第三期（步骤 9/10 Provider 热生效）可与 PR 3–5 并行推进。

### 7.5 测试

- 单元测试：5.1.1 选择规则、5.3 状态纯函数、默认新线程目标纯函数、双流并集属性测试（任一路报错另一路条目集不变）、流程编排转移与重入、`Expand` 环境变量归属与保护规则。
- 集成测试：`environment_id` 在新建、重启、重建后的一致性；W1 只读核验的成功、无权限、跨租户（返回带头 404）。
- 共存专项回归（PR 2–5 必验）：
  - 离线冷启动：本机直接可用，平台不可达不阻塞；
  - 本机编辑过程中登录、换租户、单环境撤权或显式登出：本机草稿、附件、终端与连接零受损，云端草稿按 W1 清理且不出现在本机；
  - 本机与云端克隆同一 Git 仓库：侧边栏分列显示、新线程始终落入选定环境、无跨域负载均衡与 PR `lendHostProject` 借用；
  - 平台提高最低客户端版本：仅挂起云端连接源并内联提示，本机照常工作；
  - 桌面端首次登录（0 云环境）：零静默创建请求；`OPENGENT_REMOTE=0` 原版构建全量回归通过。
- 端到端：添加云端环境（零键盘输入 / 高级选项 / 配额不足就地休眠自愈）；按需自动创建（复用已有 / 无可用新建）；客户端开着时休眠零被动唤醒；吊销会话后自动恢复；新增协议后不重启出现 Provider。
- 每个改动了运行时行为的 PR 同步更新 `runtime/arch-client.md`、`runtime/guide-member-client.md`、`runtime/arch-platform.md` 中对应的部分。

**休眠历史：第二期 Web / 桌面端真机在线验收（2026-12-29 已执行）。** 用有权账号查看一段可辨认的测试对话并确认缓存已落盘，再休眠实例。以下只读流程允许向控制面核对账号、租户和访问范围，但不能向实例请求数据。

- **实测环境**：本机隔离 Docker Compose 栈（`og-live-verify`，独立子网 `172.30.77.0/24`、独立 Postgres/Gateway/Server/Node/Egress 与容器内确定性 Mock LLM `og-live-verify-mock-llm`），`t3code` 子模块 `5aff863b67`（`OPENGENT_REMOTE=1` 构建 Web + Electron），Runtime 镜像 `linux/arm64`（`t3 0.1.18-og-5aff863b67`、`claude-code 2.1.300`、`codex 0.162.1`），测试后已全量清理。

| 场景 | 通过条件 | Web 实测结果（Chromium） | 桌面端实测结果（Electron 冷退出重开） |
| --- | --- | --- | --- |
| 保持客户端打开，或刷新 Web / 完全退出并重开桌面端 | 列表和已缓存线程的正文都能读，标注“已休眠 / 本机缓存”，不冒充最新数据。打开、滚动、查找缓存内容后：无发往实例的 HTTP/WS 请求、无新增唤醒操作（含 `wakeInstance`、`reason=access`），实例仍休眠。 | **部分 PASS / 列表 FAIL**：直达 `/$envId/$threadId` 保持打开与硬刷新均可读缓存正文并标注「已休眠 · 本机缓存」，对实例 0 HTTP/WS、0 唤醒审计/操作、状态保持 `hibernated`（`PASS`）；但根路由 `/` 与侧边栏未展示休眠环境缓存线程列表（`FAIL`，`t3code` 缺陷 #3：`cloudBridge.ts:328` 省略 `enabled=false` 条目且无组件消费 `cacheStore.loadShell()`） | **部分 PASS / 列表 FAIL**：完全关闭 Electron 进程后冷启重开直达 `/#/$envId/$threadId` 可读缓存正文并标注「已休眠 · 本机缓存」，0 实例 HTTP/WS、0 唤醒审计、状态保持 `hibernated`（`PASS`）；根路由 `/` 侧边栏同样未展示休眠缓存线程列表（`FAIL`，同 `t3code` 缺陷 #3） |
| 新设备、缓存被清除 / 淘汰、版本不可读、仅缓存部分历史 | 明示无缓存或仅部分可读；不自动加载缺页或唤醒。缓存内容为 T3 落盘的 shell 与 thread 快照（按授权代号隔离，见 6.4），不额外缓存文件内容、终端回放；界面只读展示其中的线程列表与对话。 | **PASS**：全新浏览器配置文件打开休眠线程路由展示「本设备尚未缓存此线程的历史消息。」+「已休眠 · 本机缓存」，0 实例 HTTP/WS、0 唤醒操作、实例保持 `hibernated` | **PASS**（以登出清区后冷启重开覆盖无缓存只读分支，未触发任何被动唤醒） |
| 在只读视图尝试发送、审批、回滚、终端输入或上传 | 在派发前拦下，不排队静默回放。所有者明确要求继续工作或取完整历史，才走 `:wake`；`Stopped` 要显式 `:start`。就绪后按 Runtime 的权威记录补齐历史，保留草稿，浏览历史不会发出消息。共享接收人只看到“等待所有者唤醒”，生命周期请求为零。 | **PASS**：只读视图 `editableCount=0`（无输入框/上传控件）；所有者显式点击「唤醒并继续」（`POST :wake`）与停止态「启动并继续」（`POST :start`）均正常就绪，唤醒前未发送云端草稿 `UNSENT_CLOUD_DRAFT_PRESERVED_ACROSS_WAKE` 原样保留且 `llmDelta=0`（零自动发送）；共享接收人只读缓存视图展示「只读分享：等待所有者唤醒此云端环境。」，无唤醒/启动按钮且 0 生命周期请求 | **PASS**：只读视图 `editableCount=0`；所有者显式点击「唤醒并继续」（仅发出 `POST /api/v1/instances/{id}:wake`）恢复就绪后编辑器可用且 `llmDelta=0`（零自动发送） |
| 显式登出、切换账号（平台不可达时也执行） | 旧分区立即隐藏并作废；缓存、凭据与索引实际删除成功后逐项销账，失败则持久化重试（首次渲染与最终冷读分别检查）；新账号即便对同一实例有共享权，也只在其新分区内经 W1 核验后重新积累，旧分区数据不可读 | **PASS**：显式「退出登录」后在同一浏览器配置文件登录对同一实例具 `share` 权的 `member2`，旧 `owner` 缓存完全不可读（展示未缓存提示） | **PASS**：显式登出并完全关闭冷启重开后，云端登录态、凭据与缓存全部清除（旧云端标记零残留），同时**本机第一环境与本机草稿 100% 完好无损** |
| 获知成员被移除、租户停用、共享撤回、实例转移或删除 | 明确失权或切换到无权账号时，相应环境缓存和凭据清除，重开客户端或换账号不可再读；实例转移后原账号重开且核验为 `200 share` 时，降权后、share 尚未读取 Runtime 前旧线程列表与正文均为空；share 在线读取之后，只读视图展示该次授权取得的对话（6.13 W1）；其他有效授权不受影响。缓存不能充当授权依据。此处只承诺**设备获知撤权后的清除**，不承诺对完全离线设备远程擦除。 | **PASS**（修复主仓 Bug #7 后复测全过）：① 移出原所有者 → 转移实例 → 重加成员并授 `share` 权后，W1 返回 `200 {access:"share", grant_id}`，原所有者刷新后旧 `owner` 缓存清空并展示「本设备尚未缓存此线程的历史消息」；② 新所有者显式 `:start` 启动已转移实例（初测暴露 `phaseRevokeBeforeConfigure` 启动期会话吊销死锁 5 分钟报 `SESSION_REVOKE_FAILED`，修复迁至 `await_ready` 就绪后、切 `running` 前吊销并加 `LockInstance` 竞态防线与原地修复围栏后，复测 34s 全程通过）→ `member1` 以 `share` 权在线读取并按新 `authGen` 落盘缓存 → 休眠后可读 `share` 缓存 → 撤销 `share` 授权（`POST /break-glass-grants/{id}:revoke`）后 W1 返回 `404`、缓存彻底清除 | **NOT_RUN**（转移与分享撤权核心逻辑共享同一 `@opengent/instances` W1 状态机与分区存储，已在 Web 真机完整验证；Electron 端已验证显式登出冷读清除与本机隔离） |

设备缓存含对话正文，不是备份；完全离线时如何确认既有授权、是否要求静态加密及共享设备的保留策略，须在实施前评审（9.13）。

## 八、不做的事

- 不把界面组件搬进 `packages/`，只下沉目录、连接源、流程编排和纯函数。
- 不为 K8s 实现 Claude Code、Codex 的制品挂载或容器内下载（`runtime/arch-platform.md` 已列为后续）。
- 不改变"客户端连接着的实例不空闲休眠"的规则。
- 2.2 列出的各项。

## 九、待确认

本节全部 19 项已随 [D-151](decisions.md) 定案收口（零悬置）。

| 编号 | 问题 | 结论与边界 | 状态 / 阻塞 |
| --- | --- | --- | --- |
| 9.1 | `environment_id` 由平台分配还是由实例上报 | **已决（D-118）**：平台分配，步骤 4 已合并 | — |
| 9.2 | 桌面端重启后复用已存的会话，还是每次重新 `:connect` | **已决（D-151）**：平台签发 T3 会话沿用 30 天默认固定 TTL（无续期/无 DPoP）。桌面端经 W1 核验通过后直接复用 OS 加密 `og1:` 会话（零 `:connect` 调用），仅在距到期 ≤ 24h 时主动重配；Web 云端 Bearer 仅存内存不落盘 `localStorage`；T3 返回 `blocked(authentication)` 时触发 ENV-8 自动恢复（60s 冷却、3 次上限，耗尽后手动重连） | — |
| 9.3 | 平台模式下成员能否自己启用 Agent：保持只读，还是从组织目录中启用 | **已决（D-131）**：远端展示已知 Driver 目录卡片，已开通可启用并受 `ManagedPolicy` 锁定，未开通支持一键审批申请（`provider_enable_requests`） | — |
| 9.4 | 成员客户端里“实例”与平台“项目”的称谓 | **已决（D-147）**：成员端统一称“云端环境”与“团队空间（Team space）”，让 T3 工作目录独占“项目”；Admin Web 保留“实例 / 项目” | — |
| 9.5 | 自动创建云端环境用哪个规格 | **已决（D-151）**：自动创建与默认表单不传 `instance_class`，由服务端解析租户默认规格（`standard-2c4g`，受防删/防取消默认保护），高级选项支持显式覆盖；`QUOTA_EXCEEDED` 依 `details.{quota, scope}` 区分并发休眠自愈与总实例/存储配额管理引导 | — |
| 9.6 | 同一团队空间下已有云端环境时，默认复用还是每次询问 | **已决（D-151，局部修订 D-147）**：按需自动创建路径默认按 5.1.1 复用，并在提交前展示复用（含预计唤醒秒数）或默认新建结论，支持切换团队空间与改选其他候选（`targetInstanceId`）；`AddEnvironmentDialog` 首卡显式新建保持 `forceCreate: true` 允许新增独立环境 | — |
| 9.7 | 热生效是否包含旧的模型供应商（非网关） | **已决（D-151，局部修订 D-137）**：V1 热生效仅覆盖模型网关条目与 ACP Agent；兼容旧单连接供应商（`/p/` 换 Key 除外）及 `instance_model_gateway` 切换保持重启生效，服务端持久化 `Instance.model_restart_required_at` 并遵循 `model_gateway_restart_changes`，连接设置页与侧边栏云胶囊展示「模型配置重启后生效」与一键重启（PRV-5） | — |
| 9.8 | 桌面个人环境是否保留 T3 Connect | **已决（D-147 / D-148）**：改为桌面个人环境独立显式开关（默认关），云端环境与 `isLocalEnvironmentDisabled()` 纯云端受管包强制关闭 | — |
| 9.9 | 登出时是否吊销本设备签发的模型 API Key | **已决（D-151，局部修订 D-098）**：显式登出/切换账号弹确认窗说明云本隔离及未移除/个人 SSH 模型 API Key 将继续计入原团队空间，并给「管理 API Key」入口；本机 `opengent-*` 条目标记非敏感 `OPENGENT_MODEL_KEY_OWNER`；退出登录默认勾选（可取消）在 `session.signOut()` 前移除并尽力吊销当前账号本机条目（离线仅警告不阻断）；切换账号强制清理旧账号本机条目并由 `useDropOtherAccounts` 兜底剥离异账号残留，防跨账号误计费 | — |
| 9.10 | 客户端常开时实例不休眠，是否增加"后台一段时间后自动断开" | **已修订落地（2026-12-31）**：改为在 Gateway 侧不再把空转 WebSocket 与被动客户端建连/只读同步请求计为活跃（保留每 30 秒安全重鉴权与吊销）；无活跃会话（回合/后台任务/Workflow/定时任务/活跃终端/IDE）时按空闲超时正常自动休眠 | — |
| 9.11 | 两种模式是否放宽为同一侧边栏按来源分组 | **已决（D-147）**：彻底取消双模式切换器，桌面端本机作为第一环境与云端环境共存；合规靠服务端资源流向策略 + Web / MDM `isLocalEnvironmentDisabled()`，不做租户运行时隐藏本机开关 | — |
| 9.12 | 环境就绪或唤醒完成后，等待期间写好的消息是否自动发送 | **已决（D-151）**：绝不自动发送。W3 只读视图无输入框、唤醒零自动派发；`useSwitchDraftToCloud` 按发起 `(draftId, threadId, projectKey, accountKey)` 隔离防错投；`threadOutbox` 增加 `allowAutoSendOnReconnect` 护栏供 M5 禁用重连自动发送 | — |
| 9.13 | 设备完全离线时能否展示缓存、授权有效期如何界定；共享设备是否允许落盘、是否要求加密及保留多久 | **已决（2026-12-15）**：区分“实例休眠但平台可达”与“不能向平台核验权限”；平台不可达 / W1 返回 `indeterminate` 时 fail-closed 隐藏缓存正文与已见路径且不清空本机存储；不承诺完全离线读取或远程擦除；凭据在桌面端经安全存储加密落盘 | — |
| 9.14 | 打字、`@` 搜索、上传是否自动唤醒（vmbridge 做法） | **已决：暂缓（D-151）**：不纳入本方案，坚持 D-141 显式唤醒与防误唤醒原则；待实测唤醒耗时稳定后再按显式用户开关独立评估 | — |
| 9.15 | 休眠 `@` 的文件名能否在设备缓存、保留多久 | **已决（2026-12-15）**：仅对实例所有者按 `og1:` 分区缓存、共享接收人永不缓存；**默认永不过期，除非删除**（随 W1 撤权 / 代号轮换 / 登出清除，并支持所有者手动清除） | — |
| 9.16 | 月度算力预算：价格口径、成本归属、租户 / 项目两级预算，硬限制覆盖创建、启动、访问唤醒、定时唤醒、`keep-awake`、`retry`，是否需要预留以防汇总延迟突破 | **已决：暂缓（D-151）**：不纳入本方案，独立立项。待商业计费模型确立后在 PRD §6.9 计量口径之上统一设计（先告警后硬限） | — |
| 9.17 | 个人全局指令（`AGENTS.md` / `CLAUDE.md`）：成员所有权、实例级启停、与组织指令优先级，正文仅本人设备与授权实例可读的传输与密钥边界 | **已决：暂缓（D-151）**：不纳入本方案与 PRD §9.8 现有能力中心条目，作为独立安全与产品需求另行立项评审 | — |
| 9.18 | 桌面端把实例开发服务映射到本机 `localhost`：Electron 主进程私有兑换续期 `og_pv`，每个映射独立本机授权并校验 Host / Origin，票据不回给页面，登出 / 撤权 / 退出时关闭监听与 WS | **已决：暂缓（D-151）**：不纳入本方案，现阶段使用端口预览与受控访问；有强本地端口调试需求时另立专项方案 | — |
| 9.19 | 同源多标签页的账号语义：同一来源同一时刻只有一个平台账号、以 Cookie 为准“最后一次成功登录生效”，身份变化时同源成员 Web 与 Admin Web 全部重载；不支持同一浏览器配置文件内并行使用两个平台账号 | **已决（D-151）**：正式采用同源单账号语义（允许多标签页不同租户，并行多账号使用不同浏览器配置文件，Electron 桌面独立管理）；收口 Admin Web 锁顺序、`@opengent/auth` 401/登出竞态、`loginGen` 哨兵与 SSO v1/v2 安全校验，并在 Helm/Compose 暴露 `auth.sso_flow_v2` | — |

## 十、未验证项与风险

以下 4 项原待实测项已于 **2026-12-29** 在隔离 Docker Compose + 真实 Runtime（`t3 0.1.18-og-5aff863b67`）环境中逐项实测并沉淀结论：

- **步骤 0 被动访问唤醒现象已由代码层消解（D-141 / `f8d1e0b7`）**：普通 Gateway 入口与 `:connect?wake=false` 命中休眠实例直接返回 `409 INSTANCE_UNAVAILABLE`，第二期真机实测已验证零 `reason=access` 唤醒。
- **T3 会话有效期与复用方式已确认（D-151 §9.2）**：代码核实 `SessionStore.ts` 默认 `DEFAULT_SESSION_TTL = 30d` 且平台签发沿用该固定有效期（无续期/无 DPoP），桌面端冷启直接复用 OS 加密会话并在距到期 ≤ 24h 前主动重配，Web 端仅驻留内存。
- **已有实例改写环境 ID 的影响实测 — `PASS`**：在包含真实 `statev2.sqlite` 线程、隔离 Git Worktree 检查点（ordinal 0/1）与 Claude Code CLI `.jsonl` 会话的持久化卷上，从 `rollout environment-id pending` 切闸至 `opengent-server rollout environment-id complete` 并启动改写目标实例（`og-init` 将 `.t3/userdata/environment-id` 从旧 ID 改写为平台派生新 ID，同时保留实例独立密钥加密的 `.t3/userdata/secrets`）：
  - 启动后 `environment_id_status` 收敛为 `applied`、`environment_id_pending=false`，`/.well-known/t3/environment` 与平台一致；
  - 既有线程标题与 Turn 1 消息完整保留；
  - Turn 2 复用**同一 Claude CLI `.jsonl` 会话文件**（Mock LLM 收到完整 Turn 1 上下文）；
  - `checkpoint.rollback(restoreFiles: true)` 回滚至 ordinal 0 成功将工作区文件还原至初始内容并将线程消息回退至 0。
- **条目级环境变量优先级与 §6.6 第 4 点成员密钥保护实测 — 优先级 `PASS` / 保护规则修复后复测 `PASS`**：
  - 实测与驱动单测（Claude / Codex / ACP 36/36 用例）均确认条目级 `environment` 严格高于进程 `process.env`；直接篡改 `/home/agent/.t3/userdata/settings.json` 中的 `ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN` / `LD_PRELOAD` / `CLAUDE_CONFIG_DIR` / `OPENAI_API_KEY` / `CODEX_HOME` 均被 `/run/opengent/t3code-projection.json` + `t3code-policy.json` + `providerPolicy.ts` 完整剥离覆盖；
  - **初测暴露并已主仓闭环的安全缺陷（Bug #1）**：成员 `env` 密钥原本未阻断 CLI 配置目录重定向与运行注入变量（`CLAUDE_CONFIG_DIR`、`CODEX_HOME`、`CODEX_SQLITE_HOME`、`PI_CODING_AGENT_DIR`、`OPENCODE_CONFIG*`、`QWEN_DEFAULT_AUTH_TYPE`、`QWEN_CODE_SYSTEM_SETTINGS_PATH`、`NODE_PATH`、`PYTHONPATH`、`PYTHONSTARTUP`、`BASH_ENV`、`ENV`、`LD_*`、`DYLD_*`）以及托管 `OPENAI_MODEL`，且历史插件/MCP stdio 能力投递未做托管模型变量二次校验。现已在控制面（`domain/secret.go`、`service/secret.go`、`service/capability_delivery.go`）与 Runtime Agent（`adapter/codex`、`config.go`、`capabilities.go`、`baseline.go`，按 `AllowUnroutedMemberModelEnv` 区分 `allow_member_keys` 与 `block_all`）完成三层纵深防御；在线复测 16 项保留变量创建均 `400` 拒绝、`OPENAI_MODEL` 托管绑定 `400` 拒绝，17 项敏感变量在 T3 `/proc/<pid>/environ` 中零注入，Codex 与 Claude 均保持 `ready`。
- **ACP Agent 运行中安装实测 — 热安装与出站 `PASS` / Catalog 触发已修复 `PASS` / `t3code` 托管投影热生效 `FAIL`（独立 `t3code` PR 跟踪）**：
  - **热安装与出站策略（`PASS`）**：在关闭 `package_managers` 预设、仅启用 `agent_packages` 预设条件下，出站代理动态放行 `registry.npmjs.org`；`og-init install-acp` 在运行中实例原位安装 `@qwen-code/qwen-code@0.34.0` 及 4 个平台包（耗时 ~99s，峰值 RSS ~383 MB），原子切换 `/home/agent/.opengent/acp/qwen-code/current -> 0.34.0` 并写入 SHA-512 `receipt.json`，`/opt/opengent/bin/qwen --version` 输出 `0.34.0`，期间 T3 PID（`87 -> 87`）零重启、无副作用；
  - **已主仓闭环的 2 项控制面/镜像缺陷**：① `PATCH /tenant-agents/{key}`（`CatalogService.UpdateTenantAgent`）及 `UpgradeTenantAgentInstances` 原未接入 `CapabilitySyncer`，现已接线 `lc.Queue` 并在线复测验证调用 `PATCH /api/v1/tenant-agents/qwen-code {enabled:true}` 立即触发 River `capability_sync` 与 `PUT /v1/models` 热装（`qwen-code@0.34.0` `state=ready`）；② `runtime/Dockerfile` 与 `scripts/build-runtime-multiarch.sh` 默认 `RUNTIME_FEATURES` 补齐 `provider_hot_reload`，消除策略预览误判；
  - **待独立 `t3code` PR 修复的 1 项阻塞缺陷（Bug #6a，`FAIL`）**：受管策略（`t3code-policy.json` 设置 `maxRuntimeMode`）下，`t3code/apps/server/src/opengent/managedProviders.ts:350` 将 `config.commandPath` / `config.commandArgs` 加入 `lockedInstanceFields["acpRegistry"]`，而 `t3code/apps/server/src/opengent/managedProjection.ts:710-721` 误按 `locked.has(...)` 一刀切拒绝 `qwen-code`（返回 `503 unsupported ACP binding`），导致 `og-init` 将 `t3code-projection.json` 的 `config_seq` 回滚并触发 T3 单调防回滚锁死（后续返回 `401 invalid_credential` 需重启）。须在独立 `t3code` PR 中改为仅校验是否与策略钉死值冲突（与同文件第 701–706 行 `environment` 校验对齐）。
- **从创建到运行各阶段真实耗时采样 — `PASS`（5 次隔离 Docker 真机样本）**：
  - 首轮冷样本（Sample 1）：`api_accept=14ms`，`to_running=2970ms`，`envid_apply_delta=0ms`，W1 `2ms`，`:connect+descriptor+oauth=25ms`，`ws_tickets+ws_open=21ms`，端到端总耗时 **`3018ms`**；
  - 热缓存样本（Samples 2–5）：`api_accept` P50 `12ms`（`9–21ms`），`to_running` P50 `2427ms`（`2418–2657ms`，其中 `schedule ~20–40ms`、`await_ensure ~116–147ms`、`configure ~323–883ms`、`await_ready ~2000–2325ms`），`envid_apply_delta=0ms`，W1 `1–2ms`，`:connect+descriptor+oauth` P50 `24ms`，`ws_tickets+ws_open` P50 `19ms`，全部 5 样本创建至 WS 打开 P50 **`2687ms`** / P95 **`2705ms`**（范围 `2463–3018ms`）；
  - **START-4 进度粒度评估**：现有 4 阶段（`creating`、`starting`、`connecting`、`preparing workspace`）配合 `Operation.phase` 与 `waiting_reason` 粒度合理：热 Docker 下 `starting`（`configure` + `await_ready`）占总耗时 ~80%、`connecting` 仅 ~45ms；冷拉镜像或云沙箱场景下 `creating`/`starting` 占比更高，无需继续细分阶段。
- **待独立 `t3code` PR 跟进的 2 项子模块缺陷汇总**（遵循子模块发布顺序，不在主仓将 gitlink 指向未推送提交）：
  1. **Bug #3（§7.5 休眠缓存线程列表不可见）**：`t3code/apps/web/src/opengent/cloudBridge.ts:328` 过滤 `spec.enabled === false` 且无组件读取 `cacheStore.loadShell()`，导致 Web 刷新或 Electron 冷启重开位于 `/` 或查看侧边栏时看不到休眠云环境的缓存线程列表（仅直达 `/$envId/$threadId` 可渲染 `<OpengentReadOnlyThreadView>`）；
  2. **Bug #6a（§10.3 受管策略下 `qwen-code` 热生效被拒并触发防回滚锁死）**：`t3code/apps/server/src/opengent/managedProjection.ts:710-721` 在 `maxRuntimeMode` 锁定 `config.commandPath`/`config.commandArgs` 时误拒 `qwen-code` 托管投影。
- **入口挂载点已明确（D-147）**：新建云端环境经 `AddEnvironmentDialog.tsx` 首卡薄插槽接入；按需自动创建经 Web 空状态、`CommandPalette` 添加项目与 `BranchToolbar` 草稿切云端接入；主工作区状态感知经侧边栏底部单行云胶囊 + Popover，完整管理行放 `/settings/connections`（复用 `<EnvironmentRow>`）。
- **上游合并。** `PlatformConnectionSource` 是上游桌面端在用的接口，没有稳定性承诺；Provider 条目的 `environment` 同理。同步上游后回归 PR 2（双流并集与 W1）、PR 3（跨信任域护栏）与步骤 9 验收。
- **共享实例的权限范围。** 连接源对共享实例通过 `connectBreakGlassGrant` 换取受限会话，服务端按授权签发只读凭据（`ConnectResponse` 不含 `scopes`）。

## 十一、对 PRD 与文档的影响

以下条目已随 [D-147](decisions.md) / D-141 同步或纳入后续文档清单：

| 位置 | 变更内容 | 状态 |
| --- | --- | --- |
| PRD §2.3、§3.1、§11.1–§11.4、§11.7、§11.10、§18.2 #14 | 取消双模式切换器与成员端“实例”概念；桌面端改为“本机第一环境 + 云端环境”共存；明确环境级隔离、服务端资源流向策略与企业纯云端走 Web/MDM `isLocalEnvironmentDisabled()`；成员端用词统一为“云端环境 / 团队空间 / 项目”；不新增 T3 连接线路类型；`AddEnvironmentDialog` 首卡薄插槽、连接设置页管理行与侧边栏单行胶囊 | **已同步至 PRD v1.60（D-147）** |
| PRD §5.3.3、§7.4 | 被动访问休眠实例返回 `409 INSTANCE_UNAVAILABLE`，仅显式 `:connect` / `:wake` / 预览 / 个人 `write` Token `/mcp` 允许唤醒 | **已同步至 PRD v1.57（D-141）** |
| PRD §11.2 C7、§11.3 R7 | 统一声明式 Provider 目录与只读 `ManagedPolicy`；后续步骤 9 完成条目级 `environment` 热生效时再补充热生效口径 | 核心已同步（D-131） |
| PRD §11.4、§18.2 | 收口方案 §9 全部 12 项待确认项：云端会话复用与 ENV-8、按需复用提交前预览与配额分类自愈、旧单连接供应商重启提示、登出/切号本机组织模型 Key 告知与隔离、草稿零自动发送、同源单账号与 5 项暂缓边界 | **已同步至 PRD v1.63（D-151）** |
| `runtime/arch-client.md`、`runtime/guide-member-client.md`、`runtime/spec-instance-state-machine.md`、`runtime/ops-deploy-helm.md`、`runtime/ops-deploy-compose.md` | 同步会话复用/ENV-8、登出/切号模型 Key 告知、同源单账号、常连不休眠提示、旧供应商重启提示及 `auth.sso_flow_v2` 部署开关 | **已同步（D-151）** |
