# 客户端与平台融合：云端环境、Provider 与"选 Agent 即开始"（需求与方案）

> 状态：进行中（步骤 4/5/15 与被动 409 已合入；其余步骤与 §9 未决项推进中）
> 最后核对：2026-12-12（基线提交 978e594c；更新状态为进行中，标注 9.1/9.3/9.8/步骤 0 已由 D-118/D-131/D-141 解决，PRD §5.3.3/§7.4 已同步）
> 关联代码：t3code/apps/web/src/opengent/、t3code/packages/client-runtime/、t3code/packages/opengent-instances/、t3code/apps/server/src/opengent/、server/internal/runtimeagent/、server/internal/oginit/、server/internal/service/、server/api/openapi.yaml

M3 交付的客户端把 OpenGent 的概念（实例、Agent、模型供应商）外挂在 T3 Code 的概念（环境、Provider）旁边。本文给出把两套概念合成一套的需求、设计、业务逻辑和实施步骤。需求口径以 PRD 为准；本文与 PRD 现有表述不一致的地方集中列在第十一节，评审通过后再改 PRD。

阶段归属（PRD §17.1）：第一、二期是 M3 已交付内容的整理与体验改进；第三期的 Provider 热生效是 M6 L 阶段 4（运行中更新模型列表）的延伸；移动端复用随 M5。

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
| T1 | 成员选好 Agent 和代码来源就能开始，不需要先理解实例、规格、机器 |
| T2 | 一个云端实例在客户端里只出现一次，状态只在一处显示 |
| T3 | 客户端开着不妨碍实例休眠；换设备后不需要重新"进入" |
| T4 | 管理员新增模型来源或启用 Agent 后，运行中的实例不重启即可使用（范围见 5.4） |
| T5 | 对上游核心的改动控制在可以列举的几处，其余放在 `packages/opengent-*` 与扩展点 |

### 2.2 不在范围内

- 不把 Provider、实例、环境合并成一个对象（理由见 3.4）。
- 不新增线路类型，不实现 T3 Connect 的 relay 协议。
- 不在成员自己的 SSH 机器上自动安装 Agent：D-098 已取消成员自助 SSH 机器，D-093 规定平台不代成员连接 SSH 主机。要做需要先推翻这两条决策。
- 不改空闲判定与两种模式的隔离规则（PRD §11.4.6）。Gateway 的访问唤醒只做 6.4 所列收窄：普通实例的被动访问（自动重连、自动配对）不唤醒；成员显式进入与预览不变。
- 访客链接、环境互联（上游 beta，依赖 T3 Connect）。

## 三、概念模型

### 3.1 概念对照

规则：**成员客户端只使用 T3 的概念，OpenGent 独有的概念只出现在 Admin Web。**

| OpenGent 概念 | 对应的 T3 概念 | 成员客户端里显示为 | 权威来源 |
| --- | --- | --- | --- |
| 平台账号、租户 | 账号 | 账号菜单、租户切换 | `@opengent/auth` 的 `PlatformSession` |
| 实例 | 环境 | 环境行（建议称"云端环境"，见 9.4） | 平台的实例列表与事件流 |
| Agent（Claude Code、Codex、ACP Agent） | Provider | Provider | 实例内由 Runtime Agent 写入 |
| 模型供应商、模型网关路由组 | Provider 背后的模型来源 | 模型选择器里的模型 | 平台 |
| Skill、MCP、Agent 插件 | T3 的同名设置 | 原设置页，标注"来自组织" | 平台下发 + 成员开关 |
| 规格、镜像、休眠、快照 | 环境的属性与操作 | 环境行的菜单与详情 | 平台 |
| 平台的项目 | 无 | 云端环境的分组标题，不称"项目" | 平台 |
| 执行目标、机器 | 无 | 默认不显示，由调度器选择 | 平台 |

### 3.2 关系

```mermaid
erDiagram
    TENANT ||--o{ ORG_PROJECT : "包含"
    ORG_PROJECT ||--o{ CLOUD_ENVIRONMENT : "成员的实例"
    CLOUD_ENVIRONMENT ||--o{ PROVIDER : "平台下发"
    CLOUD_ENVIRONMENT ||--o{ T3_PROJECT : "工作目录"
    T3_PROJECT ||--o{ THREAD : "线程"
    THREAD }o--|| PROVIDER : "每个线程选一个"
    PROVIDER }o--|| MODEL_SOURCE : "模型来源"
```

`ORG_PROJECT` 是平台的项目（成员、配额、密钥的归属），`T3_PROJECT` 是环境里的一个工作目录。

### 3.3 不变量

1. 平台是"实例↔环境"对应关系的权威来源，连接一律从平台读 `environment_id`；设备只为缓存核验与撤权清理保存分区索引（6.4），展示和连接都以当前授权为准。
2. 云端环境是平台托管的条目：用户不能移除，不写入"已保存环境"存储，登出即消失。
3. 客户端只连接 `running` 的实例；后台重连不唤醒实例，唤醒只来自用户动作。
4. 界面上的连接状态 = 实例状态与连接状态的组合，由一个纯函数给出。
5. 实例内的 Provider 条目只由平台写入；实例里只有占位凭据（D-057），真实 Key 不进入实例。
6. 成员在创建前看到的"可用 Agent 与模型"，与实例启动后实际得到的 Provider 列表，由同一个函数算出。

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
| ENV-1 | 平台模式的环境列表就是成员能访问的实例（自己的与共享给自己的），每个实例只出现一行 | 二 | 侧边栏没有单独的实例区；实例行即环境行 |
| ENV-2 | 实例与环境的对应关系由平台给出；客户端只为缓存核验与清理保存分区索引，不据此展示或连接 | 二 | 清除本地存储后重新登录，环境列表与线程归属正确 |
| ENV-3 | 新设备登录后，运行中的实例不需要"进入"就能看到线程 | 二 | 新浏览器资料登录，运行中实例的线程直接出现 |
| ENV-4 | 客户端只连接运行中的实例，后台重连不唤醒实例 | 止血 + 二 | 客户端开着时点休眠，实例保持休眠；启动客户端后审计中没有 `reason=access` 的唤醒。不唤醒的完整验收见 7.5 |
| ENV-5 | 实例休眠时，本设备已有的线程列表与正文可只读查看，标注实例状态与缓存范围；不连接实例 | 二 | 重开客户端后打开已缓存的线程能读到缓存正文；缺页不唤醒，见 7.5 |
| ENV-6 | 只读打开缓存不是进入实例；明确点“唤醒并继续”、要求取回未缓存的历史、新建并开始等需要 Runtime 的动作才发起唤醒。已停止实例需显式启动 | 二 | 5.3 与 7.5 的矩阵逐项通过 |
| ENV-7 | 连接状态覆盖 PRD C9 的全部状态，由实例状态与连接状态共同决定 | 二 | 每个状态有对应的显示与单元测试 |
| ENV-8 | 平台吊销会话后客户端自动恢复，不需要用户操作 | 二 | 管理端吊销后，客户端在一次重试内重新连上 |
| ENV-9 | 显式登出、切换账号时立即作废并清理旧分区；切换租户保留各租户分区，由 W1 后台核验；获知该实例授权失效 / 已被删除时，移除对应环境、凭据与缓存；云实例的草稿随所属命名空间一起清理（登出后不保留，见 6.4） | 二 | 重开客户端或换账号后不可读已清理的缓存；逐场景检查对应存储，见 7.5 |
| ENV-10 | 实例的生命周期操作（休眠、重启、停止、快照等）在环境行的菜单里 | 二 | PRD §11.4.2 列出的操作都能从环境行到达 |

### 4.2 Provider

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| PRV-1 | 实例内的 Provider 由平台下发，成员只读（保持 C7、R7、R8） | 现状 | 成员修改 `providerInstances` 被服务端拒绝 |
| PRV-2 | 模型网关条目的协议新增，在运行中的实例里不重启即出现，不中断进行中的回合 | 三 | 管理员为项目新增一个协议的路由组后，运行中实例的模型选择器出现对应 Provider |
| PRV-3 | 租户启用 ACP Agent 后，运行中的实例安装它并出现对应 Provider；安装失败给出原因，不影响其他 Provider | 三 | 启用 Qwen Code 后不重启即可新建它的线程 |
| PRV-4 | Provider 被移除后不能再选择；进行中的回合按现有规则处理 | 三 | 移除后模型选择器不再列出 |
| PRV-5 | 不能热生效的变更，在环境行提示"重启后生效"并提供重启入口 | 三 | 5.4 中标为"重启"的变更都有提示 |
| PRV-6 | 实例创建之前，成员可以看到项目可用的 Agent 与模型 | 三 | 新接口返回的列表与实例启动后的 Provider 列表一致 |
| PRV-7 | （待确认，见 9.3）成员可以从组织目录中为自己的实例启用或停用 Agent | 三 | 成员启用后 Provider 出现；写审计 |
| PRV-8 | 本机使用组织模型（D-098）与实例内使用组织模型，用同一个判断函数和同一个展示组件 | 三 | 两处显示一致 |

### 4.3 选 Agent 即开始

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| START-1 | 入口提供三项选择：Agent 与模型、代码来源（Git 地址或空目录）、所属的平台项目；都有默认值 | 一 | 只属于一个项目、已有环境的成员，打开入口后可以直接点开始 |
| START-2 | 环境按 5.1.1 的规则选择：已有就复用，没有就创建 | 一 | 规则表逐项通过 |
| START-3 | 自动创建时不询问机器、镜像，名称自动生成；需要时可展开高级选项 | 一 | 自动创建的实例与手动创建的走同一个接口、同一条审计 |
| START-4 | 准备过程分阶段显示：创建、启动、连接、准备项目；可以取消 | 一 | 每个阶段有文案；取消后不留下半连接的状态 |
| START-5 | 完成后落在新线程的输入框，Provider 与模型已选好；等待期间写的内容保留 | 一 | 就绪后不需要再选任何东西即可发送 |
| START-6 | 失败时说明原因并给出下一步动作（见 5.7） | 一 | 5.7 的每一行都有对应界面 |
| START-7 | 首次登录没有实例时直接进入这个入口 | 一 | 替代现有的"引导创建第一个实例" |

### 4.4 界面与管控

| 编号 | 需求 | 期 | 验收 |
| --- | --- | --- | --- |
| UI-1 | 成员客户端的用词按 3.1；平台的项目只作为分组标题 | 二 | 界面上"项目"只指 T3 的项目 |
| UI-2 | 模式过滤以"环境是否来自平台"为准，不再使用本地的归属标记 | 二 | 本地模式与平台模式往返的桌面用例通过 |
| UI-3 | （可选）租户策略中不常变的限制经 T3 的托管策略下发，被锁定的设置旁显示组织名 | 四 | 见 6.10 |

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

### 5.1 成员：新建并开始

1. 成员打开入口。客户端读取成员所属的平台项目；只有一个时直接选中。
2. 客户端列出该项目可用的 Agent 与模型。成员选一个，默认是上次用的。
3. 成员选代码来源：Git 地址、空目录，或已有环境里的某个 T3 项目。
4. 客户端按 5.1.1 决定用哪个环境，并在按钮上方显示结论，例如"将使用环境 backend-dev（已休眠，将唤醒）"或"将创建新的环境"。成员可以改选。
5. 成员点开始。客户端按 5.1.2 让环境进入运行，连接，准备项目，然后打开新线程的草稿。
6. 成员发送第一条消息。

#### 5.1.1 环境选择规则

按顺序判断，命中即止：

| 顺序 | 条件 | 结果 |
| --- | --- | --- |
| 1 | 成员明确选了一个环境 | 用它 |
| 2 | 成员选的代码来源是某个已有环境里的 T3 项目 | 用那个环境 |
| 3 | 该平台项目下成员自己的实例中，恰好一个处于可用状态 | 用它 |
| 4 | 有多个可用实例 | 默认选最近活跃的，并列出其余的供改选 |
| 5 | 没有可用实例 | 创建新实例（默认规格见 9.5，名称自动生成） |

"可用状态"为明确集合：`running`、`hibernated`、`hibernating`、`stopped`、`stopping`、`starting`、`waking`、`restarting`、`snapshotting`、`rebuilding`、`pending`、`provisioning`（进行中的状态等待其完成）。`failed`、`unavailable`、`reclaiming`、`delete_pending`、`deleting`、`archived`、`purged` 不参与复用；用服务端状态全集驱动表测。共享给成员的实例是只读的（仅 `orchestration:read`、可选 `filesystem:read`），不进入“新建并开始”的候选，只能在环境列表中只读查看。是否每次都询问而不默认复用，见 9.6。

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

在已休眠的环境里发送消息：输入的内容保留在草稿，客户端先唤醒并连接，连上后由成员点发送。是否自动发送见 9.12。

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
| 旧的模型供应商（非网关）的任何变更 | 重启 | 是否纳入见 9.7，建议第一版不纳入 |
| Claude Code、Codex 的版本切换 | 下次启动（Docker、SSH 用制品；K8s 只能换镜像） | 不变 |
| 引入 Runtime 镜像不支持的新 Agent 种类 | 发布新 Runtime 版本后重建 | 不变 |

最后两行不变的原因：运行中的 Pod 不能改镜像和挂载；每个 ACP Agent 的包装脚本与系统级设置是 root 所有、打在镜像里的，用来拦截订阅登录（R8）。

### 5.5 休眠与活跃

- 客户端连接着的实例不会空闲休眠，这是现有规则（`runtime/spec-lifecycle-policy.md`）。本文不改。
- 成员点“休眠”后，客户端断开实例并停止重连。浏览本机历史不改变实例状态；成员明确选择继续工作时才发起唤醒。
- 定时任务到点唤醒实例时（现有能力），客户端在唤醒过程中等待、不发起连接；实例目录确认 `running` 且 W1 通过后，按 5.2 自动连接（已发布条目显式 `setEnabled(true)`，见 6.4）。
- 桌面端常开导致实例一直不休眠，是否增加"后台一段时间后自动断开"，见 9.10。

### 5.6 登出、切换与多设备

| 操作 | 结果 |
| --- | --- |
| 登出 | 该账号的全部云端环境从列表消失，本地的实例凭据、缓存与云实例草稿清除（本地模式草稿不受影响） |
| 切换租户 | 环境列表换成新租户的实例；旧租户的分区不作废、不清理，其缓存在切回或后台核验时按 6.13 W1 处理（6.4） |
| 切换到本地模式 | 云端环境不显示，连接断开；切回后按 5.2 恢复 |
| 同一实例在多台设备上打开 | 每台设备各自持有一个会话，互不影响 |
| 平台吊销某个会话 | 该设备下次请求被拒后自动重新取凭据（ENV-8） |
| 实例被转移或取消共享 | 按 6.13 W1 核验：授权变化（如原所有者随后获得共享）时作废并清理旧授权代号的全部本地数据，新授权从空命名空间开始；收到明确失权响应才移除条目并清理全部内容 |

### 5.7 异常与提示

| 情况 | 提示 | 可做的动作 |
| --- | --- | --- |
| 实例数或运行数达到配额（`QUOTA_EXCEEDED`） | 说明上限与当前占用 | 列出可以休眠或删除的实例，操作后继续 |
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
- 滚动升级窗口：控制面升级后、实例尚未以新版 og-init 启动前，T3 仍用旧 ID（沙箱热恢复、Docker `Start` 已有容器都可能如此，操作成功不代表已采用；T3 只在进程启动时读取该文件，文件变化也不代表已采用）。**采用证据**：控制面经现有按实例拨号通道（`Provider.Dial(ctx, inst, runtimeagent.ForwardPort)` → 控制面组件证书 mTLS → Runtime Agent 转发到 T3）读取 T3 实际返回的描述符 `GET /.well-known/t3/environment`，其中 `environmentId` 等于平台派生值时置 `agent_instances.environment_id_status = 'applied'`，不等时置 `'outdated'`。采集时机：在生命周期各操作（创建、启动、唤醒、重启、重建、升级）进入 `running` 的共同就绪事务（现有 `running()` 锁定实例并提交状态的事务）中，把 `environment_id_status` 置回 `'confirming'` 并在 `environment_id_run_op_id` 记下本次运行的标识（如该次就绪的操作 ID）；之后读取本次 Runtime 的描述符，结果写回时在同一实例锁内核对仍是该次运行，否则丢弃；匹配置 `applied`，明确不匹配置 `outdated`，传输失败保持 `confirming` 并按有界退避重读；采集任务在就绪事务内持久化（River 任务，绑定本次运行标识），worker 退出或整轮重试失败后由后台任务重新领取所有仍为 `running + confirming` 的实例，无需成员再次重启；对升级时已在运行的实例，由一次性后台任务逐个读取，规则相同。发布闸门是持久化在数据库里的一次性发布状态（现有 `platform_settings.id='default'` 行上新增列 `environment_id_rollout`，取值 `pending` / `complete`，默认 `pending`；发布命令复用 `LockPlatformSettings` 行锁），不是各副本的启动配置。为 `pending` 时，`Instance` 与 W1 对所有实例一律返回 `environment_id_status: confirming`（不读行上的值），采集任务可以入队但写回丢弃，后台对 `running + confirming` 的补采扫描暂停，第二期客户端因此不会自动连接任何实例。运维在满足前置条件后执行一次发布命令 `opengent-server rollout environment-id complete`（可重试、幂等）：在一个事务里把所有实例行重置为 `confirming`、更换运行标识，并把闸门置为 `complete`；之后各副本读行值，普通 Pod 重启不会再触发重置。前置条件：所有能提交旧就绪事务的旧版 worker、所有承接普通实例流量的 Gateway，以及处理自动配对的 API 副本都已升级到支持“被动访问不唤醒”（6.4）的版本，且旧请求与在途操作已排空。因此混跑期间任何旧版或新版写下的确认结果都不会被读到，第二期自动连接也不会经过旧 Gateway。回滚边界：`complete` 之后，worker、Gateway 与配对 API 的最低兼容版本即本次发布版本（支持“被动访问不唤醒”与本次运行标识），**不支持**回滚到更早版本承接流量或作业，只能回滚到同样满足这两点的兼容版本（已取得 `applied` 的客户端可能在下一次 W1 前重连，置回 `pending` 无法保证它们不落到旧 Gateway）。`opengent-server rollout environment-id pending`（幂等）仅用于在兼容版本之间暂停第二期自动连接。两条发布命令都写审计（`audit.Record`）：执行来源（运维身份 / 主机）、切换前后状态、结果（`changed` 或幂等的 `noop`）与受影响实例数；无需 Runtime Agent 改动或新 proto。`Instance` 与 W1 响应的 `instance` 始终带显式布尔 `environment_id_pending`（未采集或未采用为 `true`）。**pending 期间第二期客户端不连接该实例**，也不按旧 ID 建立任何绑定或写入：所有者看到按目标区分的提示，复用现有升级流程：节点型实例（Docker、K8s/K3s、SSH）已安排含新版 og-init 的 Runtime 时提示“重启以完成升级”（或由现有 `when_idle` 重启完成）；沙箱实例普通重启会恢复同一个沙箱、仍是旧镜像，按现有 `sandbox_upgrade_apply` 策略提示“重建以完成升级”，共享接收人看到“等待所有者完成升级”；因此不存在旧 ID 绑定的切换、清理或两个实例报告同一旧 ID 的冲突。已知取舍：常开实例在重启前不能被第二期客户端连接，发布说明提示所有者重启或依赖空闲重启。第二期客户端在取凭据、建立绑定、首次发布与 `setEnabled(true)` 之前统一判断：W1 已授权、`running` 且 `environment_id_pending === false`；分享直达入口同样适用。已发布的条目在任何一次 W1 结果为 `environment_id_pending === true` 时立即走停用流程（`setEnabled(false)`，保留绑定与授权缓存），待描述符确认、pending 解除后再 `setEnabled(true)`。界面区分两种 pending：控制面尚未读到本次描述符时显示“正在确认环境”，读到且确为旧 ID 时才显示重启 / 重建提示（W1 / `Instance` 增加 `environment_id_status: confirming | outdated | applied`，`environment_id_pending` 为 `status != applied`）。临时 Break-glass 不建立托管绑定、不写本机缓存，不在零连接统计范围内。零连接、零绑定、零写入只统计第二期托管连接流程，控制面的描述符读取与第一期客户端流量分开计数。验收：旧沙箱热恢复后仍为 pending；沙箱同一实例“普通重启后仍 pending → 按现有流程重建 → 描述符匹配后解除”，两次操作后分别记录描述符 ID、`environment_id_status` 与 W1 pending；新实例首次描述符读取短暂失败期间显示“正在确认环境”，退避重读后解除 pending；曾确认过的实例重建后重新进入 pending 直到再次确认；实例已为 `applied` 后重启第二个 Server 副本，运行标识不变、原连接持续可用；两次并发执行 `complete` 再重试一次，只有一次更换实例运行标识，审计中一条 `changed`、其余为 `noop`；开闸后执行 `pending`，第二期客户端在下一次 W1 后停止自动连接（兼容版本之间）；闸门打开后 W1 返回 `running` → 实例休眠 → 客户端持已有会话重连，实例仍休眠、新增 `reason=access` 为零；新旧控制面混跑时由旧 worker 完成重建：让 Runtime A 的描述符与平台 ID 匹配、B 不匹配，开关打开后刻意延迟 B 的首次采集，期间 W1 保持 `confirming`、新增配对为零，随后转为 `outdated`；就绪事务提交后控制面重启、主动隧道整轮重试结束后才恢复，两例都无需成员重启即按本次运行的描述符结束确认；挂起旧 Runtime 采集的写回、完成重建后再释放，W1 仍为 pending 直到新 Runtime 描述符匹配；已发布、重连退避中、错过整个重建中间态的客户端，收到 pending 后到解除前第二期连接驱动新增调用为零；描述符确认采用后才解除；pending 实例第二期客户端零连接、零写入；节点型目标与主动隧道沙箱各一例，记录首次重启前后的描述符 ID、控制面 `environment_id_status` 与 W1 的 pending 值。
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

实例连接源的输入是实例目录与平台会话。**首次发布**只针对已通过 W1 核验、处于 `running` 且 `environment_id_pending === false` 的实例（6.2）（发布即产生连接意图）；**已发布**的实例进入非运行态时保留原条目（上游把每次发布视为完整集合，过滤掉即清除凭据与历史），按下文“停用流程”停止连接，授权有效时切到只读历史视图；只有明确失权才从快照移除。每次 W1 请求都用请求级头 `X-OpenGent-Tenant` 显式带上被核验分区对应的租户（SDK 支持请求级覆盖），不使用当前页面的租户。核验对象是当前目录中的实例与本机缓存索引（启动、恢复前台与定时任务枚举**当前登录代号下所有租户分区**的索引，不只是本页租户）的并集，按实例 ID 去重，新设备上无索引的运行中实例同样先核验。OpenGent 层另有三个部件：

- **本机缓存索引**（新增）：按下文的完整分区 ID（含登录代号）分区，保存 `instanceId → environmentId` 与该环境实际使用的凭据键（`connectionId`）；缓存首次落盘前登记，清理成功后转为墓碑（墓碑保留 `instanceId`，并纳入 W1 核验集合）。
- **分区隔离**（新增）。下文“分区 ID” = `H(平台 URL, 用户 ID, 租户 ID, 登录代号)`：登录代号是同源**账号级**的：每次成功登录时新生成并持久化（同源所有标签页共用），重开客户端、整页重载都不变，显式登出或账号变化时作废。租户不参与代号生成，只是分区 ID 的一个输入：同一登录下各页按自己当前租户计算分区 ID，同租户的页面共用同一分区；切换租户只是本页改用另一租户的分区并重载，**不作废**任何分区（该账号对原租户的访问仍由 W1 管）；整页重载与完全退出重开时按“持久化的登录代号 + 本页租户（来自路由或持久化的上次租户）”找回缓存。因此同一账号**重新登录**（新登录代号）使用全新的命名空间与凭据键，上一次待清理的数据与新数据不会共键；同一登录代号内切回原租户则复用该租户原有分区。本机缓存索引、清理账本、墓碑与 W4 路径缓存都绑定创建时的完整分区 ID；W1 只枚举当前登录代号的索引，已退出代号的数据由清理队列独立处理：现状（改造前）：上游各存储只按 `environmentId`（thread 再加 `threadId`）为键，上游 onboarding 的凭据键按 `environmentId + origin` 派生，不同账号与不同授权对同一实例会共用；改造后云实例不再使用这套键，统一按下文的授权代号命名空间。处理：
  - 磁盘：**所有**按 `environmentId` 落盘的平台环境存储（`EnvironmentCacheStore`、`EnvironmentQueryStore`、`VCS_REFS_STORE_NAME` 的 Git refs 缓存、项目图标库 `projectFaviconCache`（含 `cwd`、`faviconPath` 与图片数据，界面单例 `getAll()` 也经包装过滤分区；删除失败须向账本返回真实结果而非吞掉），以及今后新增的同类存储）都由宿主注入时包装，读写清理一律映射到 `分区 ID / 授权代号 / environmentId` 命名空间。实现方式（逻辑 ID 与物理键分离）：
    - **只在持久化适配器内部**使用命名空间化环境键 `og1:` + base64url(SHA-256(UTF-8 的 `分区 ID` ‖ 0x00 ‖ `授权代号` ‖ 0x00 ‖ `environmentId`))（版本前缀 `og1:`，定长 47 字符，不含分隔符与需转义字符，前缀与排序稳定）。包装层对上游接收、返回的仍是平台原始 `environmentId`：写入时把物理键与存储内容中的身份字段一并换成物理键，读出时把身份字段换回原始 `environmentId`，因此 `stored.environmentId === environmentId` 校验、线程写入顺序、图标内存索引在包装内部保持一致。
    - **始终使用平台原始 `environmentId`、不得替换**：`ConnectionTarget.environmentId`、`ConnectionProfile.environmentId`、注册表的 entry / lease / route / 监督器与连接层索引、Gateway 路由与 Runtime 描述符比对（§6.2）、Runtime 返回的 `environmentId`、线程引用与平台 API 中的环境 ID。
    - 纳入包装与清理的持久化存储逐项列明：shell / thread 缓存与 server config（`EnvironmentCacheStore`）、查询（`EnvironmentQueryStore`，新增 `clearQueries`）、Git refs（`VCS_REFS_STORE_NAME`）、项目图标库、W4 路径、PR 路由许可（`t3code:github-routing:${environmentId}`）、云实例凭据（按键独立存储）。remote DPoP token 只用于上游 DPoP 线路，云实例走 Bearer、不使用它，不纳入。今后新增按 `environmentId` 落盘的存储须加入本清单。
    - **持久化适配器统一契约**（所有纳入清单的存储都遵守，实施时不再逐个解释）：
      - 两层接口：对上游暴露的接口（含 `EnvironmentCacheStore.clear`、`projectFaviconCache.clearEnvironment`）仍接收原始 `environmentId`，适配器用“当前绑定”在内部把物理删除范围转换为物理键；内存失效、revision、线程写入顺序、图标内存索引继续按原始 `environmentId`。OpenGent 清理管理器另用内部接口 `clearByBinding(binding)`，`binding` = {原始 `environmentId`、分区 ID、授权代号、物理键、凭据键}，可清理非当前绑定的旧代号；账本保存的是 `binding`，不是“所有下游都收物理键”。
      - 错误传播：适配器的 `put` / `remove` / `clear` / `clearByBinding` 都返回结果，不吞错；删除后记录已不存在即成功（本来就不存在也算成功；过期但仍存在的记录照样删除，失败进入重试）；读路径（`load` / `hydrate`）失败返回失败而非空结果，由调用方按“隐藏、保留、重试”处理。`projectFaviconCache` 的 `persist`、`resolve`、`flush`、`trim` 改为传播错误（trim 的删除失败记入账本），`clearEnvironment` 返回该环境的聚合结果；`EnvironmentCacheStore.clear` 把子存储结果（含图标）逐项上报。单个存储失败不阻止其他存储继续清理。
      - 并发：所有写入在提交点检查作废列表，与清理、W1 结果更新共用按 `分区 ID / instanceId` 命名的同一把 Web Lock（见下“锁规则”）。
      - 结果结构：每项含原始 `environmentId`、物理键、分区 ID、授权代号、`connectionId`、存储名、尝试次数、`success` / `retryable`、错误类型与不含敏感内容的摘要、最后尝试时间。
    - 草稿与 outbox：云实例草稿（`composerDraftStore`）的持久化键换成物理键，随所属命名空间清理：登出、换账号（旧分区作废）、撤权、授权变化（旧代号作废）后都不再保留；同一成员登出后再登录原租户、打开原实例，刚才未发送的草稿**不恢复**（这修订了 ENV-9 与 5.6 原“草稿保留”的表述）。本地模式草稿不受影响。thread triage outbox（`threadTriageOutboxStore`）纳入包装与清单，`clearEnvironment` 不再 `Effect.ignore`，失败阻止销账。
    - PR 路由许可：Web 的 localStorage 键改为 `t3code:github-routing:${物理键}`（值中的身份字段同样换算），旧键视为未分区旧数据按迁移规则处理；Electron 从整份 `ConnectionCatalogDocument` 的 `githubRoutingPermissions` 数组改为与云实例凭据相同的主进程按键独立存储，`get` / `set` / `forget` / `changes` 对上游仍用原始 ID。
    - 查询：`clearQueries` 属于 `EnvironmentQueryStore`，签名 `clearQueries(binding)`；`load` 失败返回失败而不是空结果，`save` 失败返回失败而不是只记警告。
    - 旧版未分区数据：能从旧配对映射同时确认平台 URL、用户、租户的记录，只迁入**实例索引**（供 W1 核验），其正文、凭据与路由许可无法证明属于本次授权，一律隔离清理、不迁入；同一旧 `environmentId` 出现在多个账号或租户下时一律不迁入、不据任一租户的 404 清理，仅隔离并在对应账号与租户下次登录核验后处理。
    - 注册表两状态（仅对由清理账本接管的 OpenGent 云实例条目）：“已移出连接视图”（注册表移除，立即完成）与“本地数据已清理”（账本负责，独立重试）分开，注册表不再代为清理这类条目的本地数据。桌面本机平台源与用户显式移除的已保存环境沿用原有清理责任，回归验收：显式移除一个已保存环境后重新打开客户端，原缓存与草稿均已清除。
    - 清理一个旧授权代号即对上述每个存储调用 `clearByBinding(binding)`，不会碰到其他代号。
    - **锁规则**：每个实例只有一把锁，名为 `分区 ID / instanceId`（不随授权代号或环境 ID 变化）；该实例的所有包装存储写入、W1 结果更新、授权代号切换与清理都在这把锁内。分区级操作（登出、换账号的分区作废）先取分区锁 `分区 ID`，再按 `instanceId` 字典序依次取各实例锁；实例级操作只取实例锁，不取分区锁之后的任何锁，避免死锁。**授权代号**是本机为“一次取得的内容授权”分配的随机标识（比较授权时规范化为 `(access, grant_id ?? null)`，owner 固定 `grant_id = null`；`share` 必须带非空 `grant_id`，缺失视为无效授权响应、按网络失败处理）：W1 首次返回 200、或返回的 `(access, grant_id)` 与上次不同、或此前已判定无权后重新取得授权（如撤销删除、owner → share → owner）时都生成新代号并持久化；旧代号立即记入作废列表。因此 owner 与 share、分享 A 与分享 B、同一授权的前后两次取得，本地数据都互不共用，旧代号的清理任务与新数据也不会共键，上游签名不变；旧版未分区的平台环境记录按“旧配对映射”规则隔离并清除。
  - 凭据：云实例连接源自行分配 `connectionId = H(分区 ID, 授权代号, environmentId)`（授权变化即换代号：旧连接先走停用流程断开、旧键记入墓碑并按实际旧键删除，再按新授权配对；每次生成新授权代号（含首次之外的 `(access, grant_id)` 变化、无权后重新获得 200）都经 `opengent-auth` 发出“实例授权变化”消息，携带分区 ID 与实例 ID；持有该分区该实例的窗口（含发现变化的本窗口）隐藏内容后整页重载，以丢弃上游按 `environmentId + threadId` 保留的内存快照与旧写入任务，重载后按新授权代号恢复；其他窗口不受影响），用同一个键构造 `target.connectionId` 与 `profile.connectionId` 后发布 `BearerConnectionRegistration`（registry 直接按传入的 `target.connectionId` 读写；上游 onboarding 自行派生键的路径不经过这里）。owner 与 share、不同账号或租户各用各的键；索引与墓碑记录实际键。上游连接目录（`makeCatalogStore`）在每个窗口缓存整份文档并整体写回，跨窗口会互相覆盖；因此宿主注入凭据存储时包装：云实例键（固定前缀）改存 OpenGent 自己的**按键独立读写删**的存储（Web 为 IndexedDB 每键一条记录，Electron 为主进程按键存取），不进整份目录文档；本机与其他线路的凭据仍走上游目录。
  - 内存：显式登出、切换账号时，在旧分区已隐藏作废、待清理任务已落盘后（不等物理删除成功）**整页重载渲染进程**（Web 与 Electron 渲染端统一调用 `window.location.reload()`；切换租户不作废分区，只先持久化目标租户、重载后由新文档挂载其视图；桌面显式登出先保存“返回本地模式”的选择），线程恢复状态（`resumeFamily`）与旧同步任务随进程结束，新账号首帧不会读到旧快照；旧任务的迟到写入在重载前只会落进旧分区。
  - 登出类清理绑定已退出的分区及其旧凭据键，不依赖 W1、平台不可达也执行、失败离线重试；同一登录分区内的撤权清理才按最新 W1 裁剪。
  - 离线登出（Web）：发起网络注销**之前**先持久化“本地已退出”标记与清理任务；启动时若有该标记，不自动 `session.restore()`，停在登录页。不做后台注销重试（旧任务会携带新会话的 Cookie）。同源会话语义（9.19）：同一来源（成员端 `/` 与管理端 `/admin/` 共用 `Path=/` 的 `__Host-og_refresh`）同一时刻只有一个平台账号，**以 Cookie 为准、最后一次成功登录生效**。任一页面检测到账号变化（自己登录 / 登出，或刷新结果的 `(sub, sid)` 与本页不同；租户变化不算），经 BroadcastChannel（频道 `opengent-auth`）与 `storage` 事件通知同源所有页面（成员 Web 与 Admin Web 都订阅）；收到通知或自己刷新出不同身份的页面，丢弃内存中的旧账号状态并整页重载，按当前 Cookie 恢复。因此旧页面用新 Cookie 刷新得到的就是新账号身份，不会以旧账号视图持有新令牌。
  - 前置注销成功即提交：密码或 SSO 登录前在锁内的 `/auth/logout` 一旦成功，立即作为一次独立的“身份变化”（退出）提交——写退出标记、作废旧分区、广播，发起页立即隐藏旧内容、提交退出标记后继续当前显式登录（不重载），其他同源页面收到广播即重载；之后新登录失败或取消，发起页停在登录页（SSO 发起页所需的随机值上下文保留在发起页的 `sessionStorage` 中）。
  - 锁内的认证请求（登录、注销、刷新、`verifySignup`、完成 `POST`）都走单次发送路径：直接处理原始 HTTP 状态，401 不触发 SDK 的自动刷新（否则会在同一把锁上互相等待）。
  - 注销只来自用户在本页的显式操作：锁（沿用 `opengent:platform-refresh`，注销、刷新、登录共用）内核对本页仍是当前身份（登录代号未被其他页面更新）才发 `/auth/logout`，否则放弃并重载；不做后台注销重试。退出标记只用于阻止**启动时的自动恢复**，不作为注销、登录请求的前置条件。
  - 再次显式登录（密码）：锁内先以当前 Cookie 调一次 `/auth/logout` 并检查 HTTP 状态，收妥响应后再登录；成功后清除退出标记、生成新的登录代号并广播。注销非 2xx 或网络错误不阻止新登录，但提示“已退出本机，旧登录设备尚未确认注销，可在原账号的登录设备中注销”（每次刷新都会续期同一会话族，不能依赖过期回收）；设备管理保留旧会话直到实际吊销或到期。
  - SSO 与首次邮箱验证：若当前页不在 `PublicURL` 规范源上，先导航到规范源的登录发起页，之后的步骤都在规范源上进行。发起页在锁内先调一次 `/auth/logout`，在 `sessionStorage` 写一次性随机值，并通过 `return_to`（`SafeReturnTo` 允许站内相对路径带参数）带回该值，再跳到 `authorize`。完成页先核对随机值，再按下文“两段提交”持锁调用完成 `POST`，成功后才清除退出标记、提交新登录代号并广播。若回跳或验证链接在新标签页打开（读不到 `sessionStorage`），该页提示“请回到原页面或重新登录”，退出标记保留。
  - 服务端会话提交顺序（步骤 6 的 server 改动）：
    - 无发起上下文的入口：兼容版本在开关开或关时都规范化入口——`authorize` 若未带发起页标记（如管理台已分发的 `login_url` 直接打开），302 到规范源的登录发起页（带原 `tenant_slug` 与 `return_to`），由发起页写入随机值后再以带标记的请求重新进入 `authorize`。管理台今后展示的链接也改为指向发起页。
    - SSO 浏览器绑定：`GET /api/v1/auth/oidc/{tenant_slug}/authorize` 生成事务时，在 `PublicURL` 的规范 HTTPS 主机上下发短时 `__Host-og_sso` Cookie（`Secure; HttpOnly; Path=/; SameSite=Lax`，省略 `Domain`，值为随机绑定串，事务表只存其哈希 `browser_binding_hash`）；别名入口先跳到规范主机再种。任何响应都**不删除**它（成功响应也不删：后发起流程的 `authorize` 导航响应可能先于先发起流程的成功响应到达，删除会清掉新绑定），一律由 TTL 到期回收；TTL 在 `authorize` 一次设置为能覆盖两个连续阶段的总时长（登录事务 TTL + 首次邮件验证或完成码兑换的有效期，按现有值为 10 + 10 分钟），回调不重写 Cookie。一次性记录在成功事务中消费，不依赖删除 Cookie。IdP 跨站顶层 GET 回跳会携带它。这是现有回调缺少的登录 CSRF 防护，与 §9.19 无关、必须补。
    - SSO 两段提交：`…/callback` 只校验 OIDC 与 `__Host-og_sso`、把结果存为一次性完成记录，**不写平台 Cookie**，302 到固定的同源完成页，一次性短期完成码与本事务的发起页随机值（`initiator_nonce`，非秘密）一起放在 URL **fragment** 中（不进请求与 `Referer`）；完成页在写平台 Cookie **之前**先比对 fragment 中的 `initiator_nonce` 与本标签页 `sessionStorage`，不符则不提交并提示重新登录；完整 `return_to`（可能含 `code_challenge`、`redirect_uri` 等登录上下文）只在完成成功的响应中返回，页面据此跳转。首次邮件验证路径同理：验证预览接口只增加返回 `initiator_nonce`，不返回 `return_to`，页面比对通过后才发完成 `POST`。
      - 域名自动加入（`auto_join`）：平台中尚无账号的首次登录者，回调不建账号、不建成员，只把自动加入所需上下文（OIDC `iss`/`sub`、已验证邮箱、命中的已验证域名、租户）存入完成记录（`completion_user_id` 为空）；完成 `POST` 按 `completion_kind` 分两支：`bound` 走下文的用户与成员复验；`auto_join` 在同一事务内沿用现有 subject、email 锁，复核同邮箱仍无账号、SSO 配置与该域名仍有效且 `auto_join` 仍开启、按 `completion_groups` 做现有角色映射，再一次提交账号绑定、成员关系、会话与 `autoJoinTenantDomain` 审计（保持现行“同一事务提交”的契约，`spec-access-control.md`）。完成前放弃：不留下账号与成员；重复完成：第二次因记录已删除而失败；两段之间同邮箱已注册：完成失败，提示走独立邮件验证或重新发起。
      - 首次邮件验证的浏览器绑定：`oidc_email_verifications` 同样增加 `flow_version`、`browser_binding_hash`、`initiator_nonce`，由创建它的 v2 登录事务复制过来；`VerifyOIDCEmail`（v2）在消费邮件令牌、绑定身份与签发会话**之前**校验 `__Host-og_sso` 与 `browser_binding_hash`，不符时不消费邮件令牌、返回同一失败结果；原浏览器在原绑定仍有效时之后仍可用同一封邮件成功。若原浏览器已发起过新的 SSO（绑定已被覆盖），旧邮件无法完成，页面提示“继续最近一次登录或重新发起”（已知取舍：同一浏览器、同一规范主机只保留一个进行中的 v2 SSO 绑定，等待验证邮件也占用这个位置；覆盖时点是浏览器收到新的 `Set-Cookie`，第二次登录随后取消也不恢复旧绑定）。预览响应中的 `initiator_nonce` 为可选：服务端识别为 v1 记录时不返回，页面按旧流程确认；v2 记录必须返回且页面比对一致才提交；最终校验由服务端按持久化版本执行。v1 邮件记录按旧逻辑处理，纳入与登录事务相同的发布、开关与回滚条件（在途 v1 邮件记录到期或消费后串行承诺才完整成立）。完成页读入内存后立即 `history.replaceState` 清除，只在 `POST` 正文提交；完成页响应带 `Referrer-Policy: no-referrer`、`Cache-Control: no-store`。完成页取得 `opengent:platform-refresh` 锁后调用一次性完成接口（新增，`POST`），该接口再次校验浏览器绑定、消费记录并下发平台 Cookie；页面收到响应后才释放锁。绑定不符或记录已消费时不写 Cookie、保留原会话。完成接口属公开凭据接口，沿用 `idempotency.go` 的公开接口例外：不要求 `Idempotency-Key`，提供了也不缓存或重放令牌响应；由完成记录的原子消费保证只签发一个会话；消费、签发与成功审计在同一事务内完成，复用 `oidcLogin` 审计，绑定失败、过期、重复提交按现有失败审计口径；完成码与 Cookie 不入日志。完成记录复用现有 `oidc_login_states`（PostgreSQL，跨副本共享；已有 `expires_at`、`FORCE ROW LEVEL SECURITY`）：
      - 新增列：`status text not null default 'pending_callback' check (status in ('pending_callback','pending_completion'))`、`flow_version smallint not null default 1`、`browser_binding_hash text`、`completion_code_hash text`、`completion_user_id text`、`completion_kind text check (completion_kind in ('bound','auto_join'))`、`completion_issuer text`、`completion_subject text`、`completion_email text`、`completion_name text`（IdP 显示名，开户时沿用现有“名字无效才回退邮箱前缀”的规则）、`completion_domain text`、`completion_groups jsonb`（IdP 组，用于角色映射）；`(status, expires_at)` 索引与部分唯一索引 `(tenant_id, completion_code_hash) where status = 'pending_completion'`；down 迁移删除这些列与索引；RLS 策略不变。
      - 状态机：`authorize` 插入 `pending_callback`；`callback` 在租户作用域（路径带 `tenant_slug`）内按 `state_hash` **且 `status = 'pending_callback'`** 锁行（compare-and-set；行已是 `pending_completion` 时再次回调只返回失败、不修改原行），校验 OIDC 与 `browser_binding_hash`，转为 `pending_completion` 并写入 `completion_code_hash`、`completion_user_id`，过期时间缩短为 2 分钟；完成 `POST` 在查库前先过与 SSO authorize、邮箱验证相同的来源 IP 限流，再在租户作用域内按 `completion_code_hash` 且 `status = 'pending_completion'` 锁行（完成码格式 `<tenant_slug>.<随机串>`，由此确定租户，不需要 `credential` 作用域），再校验绑定与未过期；`bound` 分支在同一事务、同一租户管理员锁内**先读取既有成员行**，缺失或已停用即拒签（不走 `syncMembershipWithQueries` 的“缺失则创建”）；再确认 SSO 提供方仍启用、当前 issuer 与完成记录一致、该 issuer/subject 仍绑定到 `completion_user_id`（复用首次邮件验证已有的提供方与身份绑定复验），任一不满足即不签发、不写 Cookie；再沿用现有每次 SSO 登录按 IdP 组同步角色的行为：回调把 IdP 组存入 `completion_groups`，完成事务内按现有组映射（含最后一名管理员保护）应用到成员，再签发；两段之间平台管理员改了成员状态或角色时，以完成事务内读到的当前数据为基准再应用组映射（与现有“登录时 IdP 组覆盖”语义一致），成员已停用则拒绝签发；同一事务内还要重新读取并确认用户有效、不是超级管理员、租户有效、成员仍为 active，使用当前有效角色（`startSessionWithQueries` 自身不检查这些），然后调用 `startSessionWithQueries`、写审计并**删除**该行（即消费）。完成码随机部分与绑定串用 CSPRNG 生成，至少 128 bit（沿用 `randomToken` 的 32 字节）；完成码、绑定 Cookie 及其哈希不进日志与审计参数。`tenant_slug` 不是秘密（已出现在公开路由中）；未知租户、未知完成码、绑定不符返回不可区分的同一失败结果。同一来源同一时刻只有一个进行中的 SSO 流程：后发起的会覆盖 `__Host-og_sso`，先发起的回调以“请重新登录”失败（不造成会话接管）。
      - 开关关闭时（v1）的普通 SSO 回跳：v1 回调直接写 Cookie 并 302 到 `return_to`，没有完成 `POST`。发起页也把随机值附在 v1 的 `return_to` 中；新版回跳页比对 `sessionStorage` 一致后允许一次 `session.restore()`，确认新身份后再清除退出标记、提交登录代号并广播。
      - 开关：控制面 `server/internal/config.Auth` 新增 `sso_flow_v2`（默认 `false`），由启动组装层注入 SSO 服务，只决定新 `authorize` 写 v1 还是 v2；callback 与完成接口始终按行上持久化的版本处理，v2 查询显式限定 `flow_version = 2`。
      - 滚动发布：新流程的行写 `flow_version = 2`。旧处理器的 `ConsumeOIDCLoginState` 改为（先于新 `authorize` 上线的一个版本里）只消费 `flow_version = 1` 的行；发布顺序为先全量上线“只认 v1 + 能处理 v2 callback”的版本，再通过配置开关让 `authorize` 开始写 v2。混跑期间 v2 行不会被旧处理器直接签发 Cookie。打开开关的闸门是：所有能接收 callback 与邮件验证的控制面副本都已替换为兼容版本并排空旧副本（只看新 Pod Ready 不够）。“所有写平台 Cookie 的响应都在同一把锁内”的承诺，从**所有仍能接收 `authorize` 的副本都已打开开关、停止写 v1 并排空在途 v1 `authorize` 请求**起算，再加上最后一批 v1 登录事务（现有 state TTL 10 分钟）与 v1 邮件记录的有效期及在途旧响应的排空时间。回滚：关闭开关后，须由兼容版本处理完在途 v2（消费或过期）后，才能回滚到不识别版本的旧二进制。
      - 失败：过期——不签发、删行、审计失败；重复提交——行已不存在，返回同一失败码；绑定不符——不签发、不删行（防止他人用错误绑定使合法完成失效），审计失败。新增查询都带 `tenant_id = $1`；过期清理沿用现有 `platform` 作用域的维护查询。
      - 部署约定：反向代理 / Ingress / CDN 对 `…/oidc/*/callback` 不记录 query string（其中有 OAuth `code`、`state`），列入部署文档与验收。OIDC 邮件验证同理改为在锁内的 `POST` 完成。密码登录、`verifySignup`、刷新与注销同样持锁直到收到响应，因此所有写平台 Cookie 的响应都在同一把锁内串行到达浏览器。
    - 期望会话：`/auth/logout` 与 `/auth/refresh` 接受可选的期望会话族 `sid`（客户端取自本页 Access Token）；Cookie 所属会话族与期望不符时不吊销、不轮换、不下发 `Set-Cookie`，返回 409 `SESSION_CHANGED`。旧页的注销因此不能吊销新会话。
    - 登录前先注销：密码与 SSO 登录在锁内先注销当前会话族（见上）。即使注销失败（离线、5xx），由于所有写 Cookie 的请求都持锁到收到响应，不存在旧刷新响应晚于新登录到达的顺序；失败只影响服务端旧会话是否吊销，按“旧登录设备尚未确认注销”提示处理。
  - 客户端身份核对（另含成员端 Gateway：`refreshAfterRejection(rejected)` 发现内存令牌已更换而直接返回时，比对原令牌与拟重发令牌的 `(sub, sid)`，变化即终止、不重发）：已有身份的页面在**首次接受**刷新所得令牌之前核对 `(sub, sid)`（成员端在 `PlatformSession.refresh()` 调用 `useAccessToken` 之前，Admin 在 SDK 设置令牌之前）；SDK 在重放原请求之前（含“令牌已由其他请求更新，直接重试”的分支）再与**原请求发出时**的身份核对。不同则丢弃新令牌、终止原请求（不重放写操作）、隐藏旧视图并重载。收到 409 `SESSION_CHANGED` 时直接终止原请求、隐藏旧视图并按当前 Cookie 恢复，不进入普通的会话过期流程。OIDC 邮件验证同属写 Cookie 的登录入口，遵守同样的先注销、广播与代号提交。Admin 的 `verifySignup` 不前置注销（客户端在响应前不知道是否 `approved`，`pending_approval` 与无效令牌不签发会话）：锁内发送、持锁到收到响应；`pending_approval` 与失败时保留当前会话；`approved` 时新 Cookie 替换旧 Cookie，再生成新登录代号并广播，旧会话族不在本机注销，由设备管理处理（与离线注销失败的提示一致）；Admin 冷启动同样读取退出标记。首次 OIDC 邮件验证在新标签页打开时，提示“请将邮件中的验证链接复制到刚才发起登录的标签页打开”，提示页不消费验证令牌。
  - 账号与租户：`opengent-auth` 上有两类消息：“身份变化”（账号或 `sid` 变化）触发同源所有页面整页重载；“实例授权变化”只让持有相关实例的窗口重载（见上）。同一账号的不同页面可以各看一个租户（Admin 的租户来自路由）；成员页切换租户只重载本页并改用新租户的分区，不作废分区，不影响其他页面。
  - 已作废分区：作废的分区 ID 持久化记入“作废列表”；宿主包装的缓存、查询、凭据、本机索引与 W4 路径存储拒绝向作废分区的任何后续写入，“检查作废状态 → 提交写入”与分区作废在同一把 `分区 ID / instanceId` 锁（分区作废时按“锁规则”的顺序逐个取得） 内互斥，因此退出清理销账之后旧窗口的迟到写入不会落盘。30 天是对迟到写入的保证期限。
  - 版本范围：保证只针对升级后的成员 Web 与 Admin Web；升级前已打开的旧页面不在保证内（发布说明提示刷新已打开的页面）。缺少 `navigator.locks` 或 BroadcastChannel 的浏览器同样不在多标签页保证范围内。
  - 桌面原生登录与刷新：主进程用 PKCE 兑换、请求体提交 Refresh Token，不经浏览器锁。原生登录的最终提交（`startSession` 写入并持久化）纳入主进程现有的刷新 / 注销信号量，提交时确认该登录尝试仍是最新的；等待用户在系统浏览器操作期间不持锁。系统浏览器内 `/admin/native-login` 的“使用其他账号”走 Admin 注销，属于 Web 锁范围。验收：挂起 A 刷新的网络响应，让 B 完成 PKCE 兑换并等候提交，断言 B 此时尚未提交；释放 A 后 B 提交，冷启动读取最终原生身份为 B。
  - 离线登出（桌面）：主进程先持久化清空会话再尝试注销；清空写盘失败须向渲染端报告，不得报告登出完成（现状只记警告）。重开后无旧 Refresh Token，不承诺服务端注销重试；重载后按保存的选择返回本地模式。验收：清空成功后离线重开，停在本地模式、平台视图无旧账号数据、冷启动读不到旧令牌；模拟清空写盘失败时明确提示“退出未完成，可重试”，重试成功后再断言冷启动读不到旧令牌。旧配对映射没有租户维度，只有能确认租户归属的记录才迁入；无法确认的不迁入、也不据当前租户的 404 清理（避免误删同一账号在另一租户的有效缓存）。
- **只读历史视图**（新增；`packages/opengent-instances` 只提供缓存读取与核验状态，界面组件放在 `apps/web/src/opengent`，由现有平台根入口处理直达链接与恢复前台，不改上游 `ChatView`）：W1 通过且实例未运行时，经 `EnvironmentCacheStore.loadShell` / `loadThread` 只读取**当前授权代号**命名空间内的线程列表与正文（新授权代号在该次授权尚未在线读取 Runtime 前为空，在线读取后只展示该次授权取得的内容），不注册环境、不走 `followStream`（T3 线程列表只枚举注册表中已启用的环境，首次注册默认 `enabled: true` 会立即产生连接意图）。实例进入 `running` 且成员明确继续工作或实例本就在运行时，才由连接源发布条目，界面切换到 T3 常规线程视图。
- **清理账本**（新增，持久化）：以 `binding` 为单位记录待清理项，并对统一契约中纳入清单的每个存储（含草稿、outbox、PR 路由许可）及本机索引逐个记录删除状态；全部成功才销账，失败从未成功的存储继续重试（同一有效分区内因撤权保留的墓碑按墓碑规则处理）；启动、恢复前台、定时重试，销账前内容保持隐藏。另一个标签页（或尚未退出的旧任务）可能在清理后把旧正文或旧凭据写回，因此清理账本对明确失权的环境保留**墓碑**：销账后仍持久保存完整的命名空间化环境键（及其组成：分区 ID、授权代号、原始 `environmentId`、`instanceId`）与凭据键 30 天；每次启动、恢复前台与定时重试时，对墓碑中的环境重新执行一次清理（幂等）。写回的残留既不会被展示（展示必须先过 W1），也会在下一次清理中删除；不改 `makeCatalogStore.update` 的写回方式，不改 `save*` 入参。授权变化（owner 降为 share、分享换发、撤销删除后重新取得授权等）时，旧授权代号的命名空间整体记入作废列表并清理（含对话、项目元数据、检查点、查询、Git refs、图标、路径与凭据），清理任务绑定旧代号、持续重试到成功；新代号从空命名空间开始，只积累该次授权会话读到的数据。作废列表的拒写覆盖所有包装存储，旧窗口在授权变化后提交的任何写入都落不了盘。旧授权代号的命名空间以账本中保存的旧 `binding` 调各存储适配器的 `clearByBinding(binding)` 整体清理，各项结果报给账本。墓碑清理不盲扫：每个分区内每个环境的 W1 核验、墓碑清理与展示授权在 OpenGent 清理管理器中**串行**执行，跨窗口用 Web Locks（`navigator.locks`，锁名为 `分区 ID / instanceId`，见“锁规则”；Electron 渲染进程同样可用）互斥；清理范围只由同一步里最新的 W1 结果决定——明确失权清全部；`200` 且授权未变：不清理；`200` 且授权变化：生成新代号，旧代号按上述规则清理；旧代号的清理任务独立于当前结果，删除成功才销账。排队中的旧清理结束之前，该环境不展示、不注册；包装后的写入在持锁的清理进行中被丢弃（同一分区内仍失权时，迟到写入由下一次按最新 W1 的清理删除）。墓碑期限 30 天指覆盖迟到写回的窗口；回收过期墓碑前先按最新 W1 结果完成最后一次清理。同一分区内任一窗口确认失权后，经 BroadcastChannel 通知其他窗口立即撤销该环境的展示授权并隐藏正文。清理经一个不依赖注册表条目存在的入口执行（以 `binding` 调各持久化适配器的 `clearByBinding`、按凭据键调 `credentials.remove`，见下文统一契约），逐项结果写回账本。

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

### 6.7 项目可用的 Agent 与模型

新增只读接口（名称待定，建议 `GET /projects/{project}/agents`，`operationId: listProjectAgents`），调用者必须是项目成员。返回每个 Agent 的：标识、名称、种类（内置 / ACP）、在实例里的 Provider 条目键（`claudeAgent`、`codex`、`qwen-code`）、是否可用、不可用的原因、模型列表。不含连接、账户与凭据。

实现上复用实例配置阶段算 Provider 的那套规则（模型来源按项目范围与下发方式过滤、租户是否启用、网关专用策略），保证不变量 6。

第一期在这个接口就绪之前，用现有的 `listMyModelKeyModels`；它返回空时，入口不显示 Agent 与模型的选择，进入环境后用输入框里的选择器。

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

- **入口。** 平台模式下"新建"在没有项目上下文时打开这个入口；首次登录没有实例时自动打开。现有的创建实例对话框保留为"高级创建"。
- **环境行。** 状态徽标、生命周期菜单、其下的项目与线程。连接状态由 `instanceConnectionPresentation(实例状态, 连接状态)` 给出。
- **Provider 设置页。** 平台模式下只读，条目标注"来自组织"。PRV-7 通过后，"添加 Provider"打开组织目录。
- 组件与令牌沿用 t3code `apps/web` 现有的，不引入新的视觉体系。

### 6.10 托管策略（可选）

上游的 Managed policy 由管理员在机器上放一个策略文件（Linux 为 `/etc/t3code/policy.json`），T3 server 启动时读取并对所有连接的客户端生效，界面在被锁定的设置旁显示组织名。OpenGent 现在用自写的 `opengentPlatform` 判断实现类似的限制。

可以把租户策略里不常变的限制（权限模式上限、遥测、Agent 浏览器访问等）翻译成这个文件。限制：策略只在启动时读取，文件对实例内所有用户可读，所以不放 Provider 列表与任何凭据。是否值得做，等第二、三期完成后再评估。

### 6.11 T3 Connect 的位置

平台承担的角色与 T3 Connect 相同（身份、环境目录、凭据代签、隧道），但两者不共用实现。本方案不占用 relay 的位置，"本地模式是否保留 T3 Connect"可以单独决定（9.8）。

### 6.12 接口、协议与上游改动汇总

| 位置 | 改动 | 期 |
| --- | --- | --- |
| `server/api/openapi.yaml` | `Instance` 增加 `environment_id`、`environment_url`、`environment_id_pending`、`environment_id_status`（6.2 滚动升级窗口；W1 响应的 `instance` 同样带这两个字段） | 二 |
| `server/api/openapi.yaml` | 新增 `listProjectAgents` | 三 |
| `server/api/openapi.yaml` | `Instance` 增加 `wake_estimate_seconds`（6.13 W2） | 二 |
| `server/api/openapi.yaml` | 新增只读 `getInstanceContentAccess`（6.13 W1） | 二 |
| `server/internal/gateway`、`service/instance_access.go` | 普通实例被动入口（Bearer、`og_gw`、WS `og_ticket`、`/_og/session`）`wake=false`，被动访问 `hibernated` 返回 409 `INSTANCE_UNAVAILABLE`；预览不变（6.4） | 二 |
| `server/api/openapi.yaml` | `:connect`、`connectBreakGlassGrant` 增加查询参数 `wake`（默认 `true`）（6.4） | 二 |
| `server/api/openapi.yaml` | （PRV-7）成员为实例启用 / 停用 Agent 的接口 | 三 |
| `server/internal/oginit` | 启动 T3 前写入 `environment-id` | 二 |
| `server/internal/runtimeagent` | `Expand` 改为条目级环境变量；`putModels` 放开协议增减；运行中调用 `install_acp` | 三 |
| 数据库 | 6.2：`platform_settings` 增加列 `environment_id_rollout`（`pending` / `complete`）与发布命令 `complete` / `pending`；`agent_instances` 增加 `environment_id_status text not null default 'confirming' check (environment_id_status in ('confirming','outdated','applied'))` 与 `environment_id_run_op_id text`（本次运行标识，用于丢弃迟到写回）；W2：`operations` 增加 `target_id`、`wake_kind`、`capacity_waited`（6.13）；`oidc_login_states` 增加完成状态、绑定哈希、完成码哈希、完成用户与索引，`oidc_email_verifications` 增加 `flow_version`、`browser_binding_hash`、`initiator_nonce`（详见下文 SSO 接口行，6.4）；其余推荐方案下没有变更；9.1 选上报时 `agent_instances` 加一列与唯一约束；PRV-7 需要保存实例启用的 Agent | 二 / 三 |
| t3code `packages/client-runtime/src/projectFaviconCache.ts` | 删除失败不再吞掉，`clearEnvironment` 返回真实结果（6.4，上游核心） | 二 |
| t3code `packages/client-runtime/src/connection/registry.ts` | 云连接源可显式选择重装时保留 `enabled`；导出逐项返回结果的清理函数（6.4，上游核心） | 二 |
| t3code `apps/web/src/connection/platform.ts` | 合并实例连接源（M3 已改过的文件） | 二 |
| t3code `apps/server/src/opengent/providerPolicy.ts` | 允许平台条目的 `environment` | 三 |
| t3code `packages/opengent-instances` | 实例目录、实例连接源、流程编排；本机缓存索引、清理账本与墓碑、只读历史的缓存读取与核验状态（6.4、6.13 W1） | 一 / 二 |
| t3code `apps/web/src/opengent` | 入口对话框；删除三张映射表、登出时的逐个移除、连接等待与重试；只读历史视图组件与平台根入口的视图切换（6.4） | 一 / 二 |
| t3code `apps/web/src/connection/storage.ts` | 注册表构造前隔离旧平台线路（过滤 `list`，Web 与 Electron 两个分支）；注入 `EnvironmentCacheStore` 与 `EnvironmentQueryStore` 时包装平台环境的分区命名空间；注入凭据存储时把云实例键改存按键独立读写的存储；宿主新增 `clearQueries`（6.4） | 二 |
| `admin-web/src/features/auth`、`admin-web/src/api` | 订阅 `opengent-auth` 身份变化广播并重载；注销 / 刷新 / 登录（含 `verifySignup`）共用 `opengent:platform-refresh` 锁并核对登录代号；冷启动读退出标记（6.4） | 二 |
| `sdk/typescript` | 401 刷新后接受新令牌与重放前比对用户与 `sid`，不同则不重放（6.4） | 二 |
| `server/internal/http/handler/sso.go`、`auth.go`、`service/sso.go`、`service/auth.go`、`openapi.yaml` | SSO 浏览器绑定 Cookie `__Host-og_sso`；回调不写平台 Cookie、新增一次性完成接口（`POST`，OIDC 邮件验证同理）；`oidc_login_states` 增加 `status`、`flow_version`、`browser_binding_hash`、`completion_code_hash`、`completion_user_id`，`(status, expires_at)` 索引与 `(tenant_id, completion_code_hash)` 部分唯一索引；完成接口来源 IP 限流与成员复验；旧消费查询限定 `flow_version = 1` 并按两步发布；`config.Auth.sso_flow_v2`（默认关）；`oidc_email_verifications` 增加 `flow_version`、`browser_binding_hash`、`initiator_nonce`；验证预览接口在 v2 返回 `initiator_nonce`、v1 省略（均不返回 `return_to`）；`authorize` 无发起页标记时 302 到发起页；完成记录可存 `auto_join` 上下文，含 down 迁移，RLS 不变，新查询带 `tenant_id` 条件（迁移）；`/auth/logout`、`/auth/refresh` 的期望 `sid` 与 409 `SESSION_CHANGED`（新错误码登记 `errs` 并补中英文案）（6.4） | 二 |
| t3code `apps/desktop/src/opengent/OpengentPlatformAuth.ts` | 原生登录提交纳入现有信号量并核对尝试仍最新；清空会话写盘失败上报（6.4） | 二 |
| t3code `apps/desktop`（OpenGent preload、IPC 契约、主进程） | 云实例凭据按键 `get/put/remove` 的 IPC 与主进程存储，错误回传渲染端（6.4） | 二 |
| t3code `apps/web/src/opengent`、`packages/opengent-auth`（登出、租户切换） | 登录代号；本地已退出标记与启动抑制恢复；`opengent:platform-refresh` 锁串行注销 / 刷新 / 登录并核对登录代号，注销检查 HTTP 状态与未确认提示，SSO 一次性回跳值，`opengent-auth` 身份变化广播与重载；切换租户持久化后重载（6.4） | 二 |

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
  - 从管理台复制的原 `login_url` 直接打开，已绑定账号与首次邮件验证均能完成（开关开、关各一次，含“Web 离线登出 → 恢复网络 → 打开旧链接 → 已绑定账号完成 SSO”）。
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

**W4 休眠时 `@` 文件名**（第二期，步骤 17）
- 当前没有一次返回完整 worktree 清单的 RPC（`projects.searchEntries` 至多 200 条，`projects.listEntries` 只列单层），客户端与 Runtime 的 RPC 协议不改。
- 第一版只缓存实例在线时 `@` 搜索已返回的路径，按 `完整分区 ID（含登录代号） + 授权代号 + environmentId + worktree` 分区，标注"仅本机已见路径，采集于 X"；休眠时本地匹配，选中只插入路径引用，发送仍需继续工作。首版只对实例所有者启用；共享访问者不缓存路径。清理随 W1。
- 文件名属于 §7.5 授权缓存范围之外的新数据类别，实施前与 9.13 一并确认（9.15）。完整清单不作为验收条件。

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

每一步是一个可以独立合并的 PR。t3code 的改动在其仓库内提交，主仓库更新子模块指针。接口改动按 spec-first：先改 `openapi.yaml`，`make gen`，再实现。

| 期 | 步骤 | 仓库 | 内容 | 验收 | 依赖 |
| --- | --- | --- | --- | --- | --- |
| 止血 | 0 复现 | — | 在 Compose 环境确认 Q2 的两个现象，看审计中是否出现 `wakeInstance`（`reason=access`） | 得到"会 / 不会"的结论 | 无 |
| 止血 | 1 停用非运行实例的环境 | t3code | 实例变为非运行时把它的环境设为停用，运行时启用（`environmentCatalog.setEnabled`） | 客户端已收到非运行状态后停止重连、休眠能保持；点实例仍能显式唤醒并连上（目录过期、WS 票据、自动补凭据的不唤醒验收归步骤 6） | 0 确认 |
| 一 | 2 流程编排与入口 | t3code | `ensureEnvironmentAndStart` 与入口对话框；连接仍用现有配对 | START-1 至 START-6；5.7 的每一行；6.13 W5 | 9.5、9.6、9.12 |
| 一 | 3 首次登录引导 | t3code | 没有实例时直接打开入口 | START-7 | 2 |
| 二 | 4 环境 ID | server、runtime | （**服务端已合并：#481 及后续事件/SDK 修复；`complete` 验收仍在步骤 6**）先做第十节的验证；og-init 写入 ID；控制面经 `Provider.Dial` 读取描述符确认采用（含已运行实例的后台采集）；`Instance` 增加 `environment_id`、`environment_url`、`environment_id_pending`、`environment_id_status`；发布闸门 `environment_id_rollout` 列与发布命令。**步骤 4 只验收**迁移、运行标识与 `pending` 行为（所有实例返回 `confirming`、第二期客户端零连接）；`complete` 在步骤 6 的服务端改动全部部署并排空后执行，`applied` 与客户端连接在步骤 6 验收 | `pending` 阶段：所有实例返回 `confirming`、第二期客户端零连接；以下 `applied` 相关项在步骤 6 执行 `complete` 后验收：已采用新版（`applied`）的新建、重启、重建后描述符的 ID 与接口返回一致；旧沙箱热恢复后仍 pending，描述符确认采用后才解除；按目标与现有升级策略判定：节点型已安排新版 Runtime 时，重启且描述符匹配后解除；沙箱 `on_rebuild` 时普通重启仍 pending、重建且匹配后解除；`auto_rebuild` 时按实际返回的操作类型与描述符判定；pending 期间第二期客户端零连接；节点型目标与主动隧道沙箱各一例；集成测试 | 9.1（已定：D-118） |
| 二 | 5 实例目录 | t3code | （**自己的项目与实例目录已合并：#483 / `ea19d48e65`，工作树子模块已补齐 `loadSeq` 丢弃 `resync` 前旧列表响应与轮询就绪边沿通知；共享实例、W1 与 Gateway origins 仍归步骤 6**）`InstanceDirectory`；侧边栏、详情、提示改为读它 | 行为不变；事件流断开时退回轮询与 `resync` 乱序防覆盖的单元测试 | 无 |
| 二 | 6 实例连接源 | t3code、server、sdk、admin-web | 接入 `PlatformConnectionSource`；`getInstanceContentAccess` 及其支持头（路由标记、错误路径恢复、Gateway 暴露头、SDK `raw` 调用，6.13 W1）；注册表保留 `enabled`；流程编排去掉配对；删除映射表与等待重试 | ENV-2 至 ENV-9；PRD §11.4.4 的断线恢复用例全部通过；6.13 W1 | 4、5、9.2、9.13、9.19 |
| 二 | 7 界面合并与用词 | t3code | 实例行与环境行合并；连接状态函数；模式过滤改读目录 | ENV-1、ENV-7、ENV-10、UI-1、UI-2 | 6、9.4 |
| 三 | 8 项目可用的 Agent | server、sdk | `listProjectAgents`；入口改用它 | PRV-6；成功、无权限、跨租户三类用例 | 无 |
| 三 | 9 条目级环境变量 | server、t3code | `Expand`、`putModels`、`providerPolicy.ts`；Runtime 特性声明 | PRV-2、PRV-4、PRV-5；旧 Runtime 退回重启 | 9.7 |
| 三 | 10 ACP 运行中安装 | server | 能力同步触发安装，成功后写入条目 | PRV-3 | 9 |
| 三 | 11 成员启用 Agent | server、t3code | 接口、审计、"添加 Provider"打开组织目录 | PRV-7 | 8、9、10、9.3 |
| 三 | 12 组织模型展示合并 | t3code | 本机与实例内共用判断函数与组件 | PRV-8 | 9.9 |
| 四 | 13 托管策略 | server、runtime | 见 6.10 | UI-3 | 评估后决定 |
| 四 | 14 移动端复用 | t3code | `apps/mobile` 接入实例目录与连接源；移动端平台登录随 M5 另行设计：6.4 的登录代号、`(sub, sid)` 核对与禁止重放、登录 / 登出提交串行与持久化失败上报适用；若复用原生 PKCE，系统浏览器内登录遵循 Web 的两段提交与 fragment 完成码；`sessionStorage`、BroadcastChannel、Web Locks 只在移动端复用系统浏览器 Web 登录流程时适用，原生登录使用自己的串行化与持久化；fragment 完成页如何把结果交给 App 在 M5 方案中确定；移动端第一版不保存实例历史缓存，W1 只属于 Web 与桌面端 | 随 M5 验收 | 6 |
| 二 | 15 唤醒耗时样本与估计 | server、sdk | （**服务端与主仓 SDK 已合并：#480 及单实例写响应补齐；客户端消费与 `t3code` SDK 副本同步在步骤 16**）6.13 W2 服务端：迁移、写入点、批量查询、`wake_estimate_seconds` | 中位数 / 样本不足 / 冷热分组 / 未注册驱动单测；真实 PostgreSQL 回归“等待容量 → 切阶段 → 成功后仍排除”；成功、无权限、跨租户 | 无 |
| 二 | 16 唤醒进度与继续入口 | t3code | 6.13 W2 客户端、W3；同步主仓 SDK 副本 | W3 验收；中英文案；`make t3code-sdk CHECK=1` | 15、6 |
| 二 | 17 休眠 `@` 已见路径 | t3code | 6.13 W4 | 休眠时零实例请求；共享用户路径缓存始终为空；实例转移后原所有者路径缓存清除 | 6、9.15 |

可以并行的：第一期与第 4、5 步；第 8、9 步与第二期。

### 7.5 测试

- 单元测试：5.1.1 的选择规则、5.3 的状态函数、流程编排的每个转移与重入、`Expand` 改动后的环境变量归属与保护规则。
- 集成测试：`environment_id` 在新建、重启、重建后的一致性；新接口的成功、无权限、跨租户（返回 404）。
- 端到端：新建并开始（有实例 / 无实例 / 配额不足）；客户端开着时休眠；吊销会话后自动恢复；新增协议后不重启出现 Provider。
- 每个改动了运行时行为的 PR 同步更新 `runtime/arch-client.md`、`runtime/guide-member-client.md`、`runtime/arch-platform.md` 中对应的部分。

**休眠历史：第二期 Web / 桌面端验收（尚未执行）。** 用有权账号查看一段可辨认的测试对话并确认缓存已落盘，再休眠实例。以下只读流程允许向控制面核对账号、租户和访问范围，但不能向实例请求数据。

| 场景 | 通过条件 |
| --- | --- |
| 保持客户端打开，或刷新 Web / 完全退出并重开桌面端 | 列表和已缓存线程的正文都能读，标注“已休眠 / 本机缓存”，不冒充最新数据。打开、滚动、查找缓存内容后：无发往实例的 HTTP/WS 请求、无新增唤醒操作（含 `wakeInstance`、`reason=access`），实例仍休眠。 |
| 新设备、缓存被清除 / 淘汰、版本不可读、仅缓存部分历史 | 明示无缓存或仅部分可读；不自动加载缺页或唤醒。缓存内容为 T3 落盘的 shell 与 thread 快照（按授权代号隔离，见 6.4），不额外缓存文件内容、终端回放；界面只读展示其中的线程列表与对话。 |
| 在只读视图尝试发送、审批、回滚、终端输入或上传 | 在派发前拦下，不排队静默回放。所有者明确要求继续工作或取完整历史，才走 `:wake`；`Stopped` 要显式 `:start`。就绪后按 Runtime 的权威记录补齐历史，保留草稿，浏览历史不会发出消息。 共享接收人只看到“等待所有者唤醒”，生命周期请求为零。|
| 显式登出、切换账号（平台不可达时也执行） | 旧分区立即隐藏并作废；缓存、凭据与索引实际删除成功后逐项销账，失败则持久化重试（首次渲染与最终冷读分别检查）；新账号即便对同一实例有共享权，也只在其新分区内经 W1 核验后重新积累，旧分区数据不可读 |
| 获知成员被移除、租户停用、共享撤回、实例转移或删除 | 明确失权或切换到无权账号时，相应环境缓存和凭据清除，重开客户端或换账号不可再读；实例转移后原账号重开且核验为 `200 share` 时，降权后、share 尚未读取 Runtime 前旧线程列表与正文均为空；share 在线读取之后，只读视图展示该次授权取得的对话（6.13 W1）；其他有效授权不受影响。缓存不能充当授权依据。此处只承诺**设备获知撤权后的清除**，不承诺对完全离线设备远程擦除。 |

设备缓存含对话正文，不是备份；完全离线时如何确认既有授权、是否要求静态加密及共享设备的保留策略，须在实施前评审（9.13）。

## 八、不做的事

- 不把界面组件搬进 `packages/`，只下沉目录、连接源、流程编排和纯函数。
- 不为 K8s 实现 Claude Code、Codex 的制品挂载或容器内下载（`runtime/arch-platform.md` 已列为后续）。
- 不改变"客户端连接着的实例不空闲休眠"的规则。
- 2.2 列出的各项。

## 九、待确认

| 编号 | 问题 | 建议 | 阻塞 |
| --- | --- | --- | --- |
| 9.1 | `environment_id` 由平台分配还是由实例上报 | **已决（D-118）**：平台分配，步骤 4 已合并 | — |
| 9.2 | 桌面端重启后复用已存的会话，还是每次重新 `:connect` | 复用。每次重取会为每个运行中的实例各记一条"连接实例"审计，并在实例里累积会话 | 步骤 6 |
| 9.3 | 平台模式下成员能否自己启用 Agent：保持只读，还是从组织目录中启用 | **已由 D-131 回答**：远端展示已知 Driver 目录卡片，已开通可启用并受 `ManagedPolicy` 锁定，未开通支持一键审批申请（`provider_enable_requests`） | — |
| 9.4 | 成员客户端里"实例"是否改称"云端环境" | 改。平台的项目只作分组标题 | 步骤 7 |
| 9.5 | 自动创建实例用哪个规格 | 租户默认规格。最小规格可能跑不动项目的构建 | 步骤 2 |
| 9.6 | 同一平台项目下已有实例时，默认复用还是每次询问 | 默认复用并显示结论，可改选 | 步骤 2 |
| 9.7 | 热生效是否包含旧的模型供应商（非网关） | 第一版只做网关条目与 ACP Agent。旧供应商在运行中下发涉及 Key 的解密与审计时机，另行设计 | 步骤 9 |
| 9.8 | 本地模式是否保留 T3 Connect：PRD §11.10 写的是保留；D-108 已临时只在桌面本地模式开放，浏览器与平台模式仍关闭 | 按 D-108 修订 PRD。平台模式启用 Clerk 与 relay 才与 C12 冲突 | 不阻塞 |
| 9.9 | 登出时是否吊销本设备签发的模型 API Key | 不吊销，在登出确认里说明 | 步骤 12 |
| 9.10 | 客户端常开时实例不休眠，是否增加"后台一段时间后自动断开" | 先不做；第二期之后只是连接源里多一条规则 | 不阻塞 |
| 9.11 | 两种模式是否放宽为同一侧边栏按来源分组 | 先不动 | 不阻塞 |
| 9.12 | 环境就绪或唤醒完成后，等待期间写好的消息是否自动发送 | 不自动发送 | 步骤 2 |
| 9.13 | 设备完全离线时能否展示缓存、授权有效期如何界定；共享设备是否允许落盘、是否要求加密及保留多久 | 区分“实例休眠但平台可达”与“不能向平台核验权限”；未确认前不承诺完全离线读取或远程擦除 | 步骤 6 |
| 9.14 | 打字、`@` 搜索、上传是否自动唤醒（vmbridge 做法） | 先不做；步骤 16 上线后按唤醒耗时再定 | 不阻塞 |
| 9.15 | 休眠 `@` 的文件名能否在设备缓存、保留多久 | 与 9.13 一并确认 | 步骤 17 |
| 9.16 | 月度算力预算：价格口径、成本归属、租户 / 项目两级预算，硬限制覆盖创建、启动、访问唤醒、定时唤醒、`keep-awake`、`retry`，是否需要预留以防汇总延迟突破 | 先定 PRD §6.9 用量计量口径之上的价格与成本归属（PRD §18.2 成本待决项），默认只告警 | 不阻塞 |
| 9.17 | 个人全局指令（`AGENTS.md` / `CLAUDE.md`）：成员所有权、实例级启停、与组织指令优先级，正文仅本人设备与授权实例可读的传输与密钥边界 | 作为独立需求评审，不进 PRD §9.8 现有条目 | 不阻塞 |
| 9.18 | 桌面端把实例开发服务映射到本机 `localhost`：Electron 主进程私有兑换续期 `og_pv`，每个映射独立本机授权并校验 Host / Origin，票据不回给页面，登出 / 撤权 / 退出时关闭监听与 WS | 有需求时另立方案 | 不阻塞 |
| 9.19 | 同源多标签页的账号语义：同一来源同一时刻只有一个平台账号、以 Cookie 为准“最后一次成功登录生效”，身份变化时同源成员 Web 与 Admin Web 全部重载；不支持同一浏览器配置文件内并行使用两个平台账号 | 采用；并行多账号请用不同浏览器配置文件 | 步骤 6 |

## 十、未验证项与风险

- **步骤 0 被动访问唤醒现象已由代码层消解（D-141 / `f8d1e0b7`）**：普通 Gateway 入口与 `:connect?wake=false` 命中休眠实例直接返回 `409 INSTANCE_UNAVAILABLE`，第二期验收直接验证 409 路径不触发唤醒。
- **已有实例改写环境 ID 的影响未实测。** 需要在一个有线程、检查点和 CLI 会话的实例上改写后重启，确认线程列表、检查点回滚、会话恢复正常。
- **T3 会话的有效期。** `SessionStore.ts` 的默认值是 30 天；成员经平台签发的会话是否用默认值未确认。这决定 9.2 中复用的续期方式。
- **条目级环境变量的优先级。** Claude 与 Codex 的驱动读取条目变量（本地模式在用），上游文档说明 ACP 本地命令同样应用环境覆盖；条目变量与进程环境同名时谁优先未确认，关系到成员密钥保护规则（6.6 第 4 点）。
- **ACP Agent 运行中安装。** `install_acp` 在 T3 运行时调用是否有副作用、出站策略是否默认放行安装来源，未验证。
- **从创建到运行的耗时未实测。** 决定 START-4 的进度粒度。
- **入口挂在哪个组件。** `useHandleNewThread.ts` 与 `AddEnvironmentDialog.tsx` 是候选，未逐一核对平台模式下已隐藏的入口。
- **上游合并。** `PlatformConnectionSource` 是上游桌面端在用的接口，没有稳定性承诺；Provider 条目的 `environment` 同理。同步上游后回归步骤 6 与步骤 9 的验收。
- **共享实例的权限范围。** 连接源对共享实例通过 `connectBreakGlassGrant` 换取受限会话，服务端按授权签发只读凭据（`ConnectResponse` 不含 `scopes`）。

## 十一、对 PRD 与文档的影响

评审通过后需要修订的条目：

| 位置 | 现有表述 | 修订 |
| --- | --- | --- |
| PRD §11.2 C2、§11.7"连接线路" | 新增"OpenGent 线路"类型 | 不新增线路类型；实例作为平台托管的环境接入，Gateway 鉴权在 HTTP 与 WebSocket 层注入 |
| PRD §11.4.1 | 首次登录引导创建第一个实例 | 改为"新建并开始"入口 |
| PRD §11.4.2 | 侧边栏显示"我的实例"，另有实例管理页 | 实例即环境行；用词按 9.4 |
| PRD §11.2 C7 | Provider 只读，隐藏 Add provider | 9.3 选择开放时修订 |
| PRD §11.3 R7 | 环境变量引用写在 `providerInstances.<driver>.config` | 模型变量写在条目的 `environment` |
| PRD §11.10 | 本地模式保留 T3 Connect | 按 D-108 与 9.8：桌面本地模式临时开放，浏览器与平台模式关闭 |
| `runtime/arch-platform.md` | Provider 变更的生效时机 | 按 5.4 更新 |
| PRD §5.3.3、§7.4 | 带平台凭据的实例访问会唤醒休眠实例 | **已按 D-141 修订 PRD v1.57**：普通被动访问返回 `409 INSTANCE_UNAVAILABLE`；仅显式 `:connect` / `:wake` / 预览 / 个人 `write` Token `/mcp` 允许唤醒 |

第二期与第三期各自完成后，在 `decisions.md` 追加决策：实例是平台托管的环境，环境 ID 由平台分配，客户端只连接运行中的实例；实例内 Provider 的模型变量写在条目中，协议增减与 ACP Agent 启用在运行中生效。
