# 客户端与平台融合：云端环境、Provider 与"选 Agent 即开始"（需求与方案）

> 状态：草稿（待评审；第九节的问题未定）
> 最后核对：2026-11-22（基线提交 dc048039，t3code 63bdca7561；只读了代码，未运行验证，未验证项见第十节）
> 关联代码：t3code/apps/web/src/opengent/、t3code/apps/web/src/connection/platform.ts、t3code/apps/web/src/hooks/useHandleNewThread.ts、t3code/packages/client-runtime/src/connection/registry.ts、t3code/packages/client-runtime/src/platform/source.ts、t3code/packages/opengent-instances/、t3code/apps/server/src/opengent/、server/internal/runtimeagent/config.go、server/internal/runtimeagent/models.go、server/internal/runtimeagent/acp.go、server/internal/oginit/、server/internal/service/instance_access.go、server/internal/service/instance_connect.go、server/internal/service/model_virtual_key.go、server/api/openapi.yaml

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
| Q2 | 实例进入一次后成为"用户保存的环境"，始终启用 | `enterInstance.ts` | 连接监督器一直重连。Gateway 对所有者任何带平台令牌的请求都会唤醒休眠实例（`server/internal/service/instance_access.go`），所以客户端开着时：点"休眠"后实例会被重连唤醒；启动客户端会唤醒所有进入过的休眠实例。**按代码路径推出，尚未复现** |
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
- 不改 Gateway 的访问唤醒与空闲判定，不改两种模式的隔离规则（PRD §11.4.6）。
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

1. 客户端不保存"实例↔环境"的映射，一律从平台读 `environment_id`。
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
| ENV-2 | 实例与环境的对应关系由平台给出，客户端不保存 | 二 | 清除本地存储后重新登录，环境列表与线程归属正确 |
| ENV-3 | 新设备登录后，运行中的实例不需要"进入"就能看到线程 | 二 | 新浏览器资料登录，运行中实例的线程直接出现 |
| ENV-4 | 客户端只连接运行中的实例，后台重连不唤醒实例 | 止血 + 二 | 客户端开着时点休眠，实例保持休眠；启动客户端后审计中没有 `reason=access` 的唤醒 |
| ENV-5 | 非运行中的实例：本设备连接过的，缓存的线程仍可查看并标注状态；不发起连接 | 二 | 休眠实例的线程列表可见，状态显示"已休眠" |
| ENV-6 | 唤醒与启动只由用户动作触发：点环境、打开其中的线程、新建并开始 | 二 | 5.3 的矩阵逐项通过 |
| ENV-7 | 连接状态覆盖 PRD C9 的全部状态，由实例状态与连接状态共同决定 | 二 | 每个状态有对应的显示与单元测试 |
| ENV-8 | 平台吊销会话后客户端自动恢复，不需要用户操作 | 二 | 管理端吊销后，客户端在一次重试内重新连上 |
| ENV-9 | 登出、失去权限、实例被删除时，环境条目、凭据与缓存一并清除；草稿按现有规则保留 | 二 | 登出后本地没有该账号的实例凭据 |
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
| NF-2 | 审计：新增的写操作（成员启用 Agent）写审计；自动创建实例与手动创建记录相同 |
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

"可用状态"指 5.3 中除 `Failed`、`DeletePending`、`Archived` 以外的状态。共享给成员的实例不参与自动选择，只能明确选择。是否每次都询问而不默认复用，见 9.6。

#### 5.1.2 让环境进入运行

| 实例状态 | 动作 |
| --- | --- |
| `Running` | 直接连接 |
| `Hibernated` | 调 `:wake`，等待 |
| `Stopped` | 调 `:start`，等待（这是用户明确发起的动作） |
| `Pending`、`Provisioning`、`Starting`、`Waking`、`Restarting`、`Snapshotting`、`Rebuilding`、`Hibernating` | 等待平台事件，不发起操作 |
| `Failed` | 停止并显示原因，提供"重试"与"改用新环境" |

### 5.2 打开客户端时

| 实例情况 | 客户端行为 |
| --- | --- |
| 运行中，本设备存有可用的会话 | 自动连接 |
| 运行中，本设备没有会话或会话被拒 | 向平台取一次连接凭据，换成会话后连接；失败按退避重试 |
| 非运行中，本设备连接过 | 显示缓存的线程与实例状态，不连接 |
| 非运行中，本设备没连接过 | 只显示环境行与状态 |

### 5.3 实例状态与界面

状态名以 PRD §5.2 为准。"点环境"包括打开其中的线程。

| 实例状态 | 显示 | 自动行为 | 成员点环境时 |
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
| `DeletePending` | 待删除（带剩余时间） | 不连接 | 撤销删除 |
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
- 成员点"休眠"后，客户端断开该环境并停止重连，实例保持休眠直到成员再次点它。
- 定时任务到点唤醒实例时（现有能力），客户端不因此自动连接；实例进入运行后按 5.2 第一行处理。
- 桌面端常开导致实例一直不休眠，是否增加"后台一段时间后自动断开"，见 9.10。

### 5.6 登出、切换与多设备

| 操作 | 结果 |
| --- | --- |
| 登出 | 该账号的全部云端环境从列表消失，本地的实例凭据与缓存清除，草稿保留 |
| 切换租户 | 环境列表换成新租户的实例；旧租户的条目按登出处理 |
| 切换到本地模式 | 云端环境不显示，连接断开；切回后按 5.2 恢复 |
| 同一实例在多台设备上打开 | 每台设备各自持有一个会话，互不影响 |
| 平台吊销某个会话 | 该设备下次请求被拒后自动重新取凭据（ENV-8） |
| 实例被转移或取消共享 | 条目消失，按登出处理该条目 |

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
- 共享实例的可用操作与连接范围以平台在 `:connect` 中给出的为准，客户端不自行放宽。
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

客户端新增三个部件（实例目录、实例连接源、流程编排），都放在 `packages/opengent-instances`，不依赖 React。T3 的注册表与监督器不改行为，只接收连接源给出的条目。

### 6.2 平台掌握环境 ID

T3 启动时读取 `{T3 home}/userdata/environment-id`，文件存在且非空就直接使用（`apps/server/src/environment/ServerEnvironment.ts`）。

推荐做法是平台分配：og-init 每次启动 T3 之前写入该文件，值由实例 ID 确定性派生（UUIDv5）。`Instance` 响应增加 `environment_id` 与 `environment_url`。

- 好处：不需要新的上报协议和数据库列；重建、从快照恢复后 ID 仍然正确；成员改文件，下次启动被覆盖。
- 代价：已有实例在下次重启时环境 ID 变一次，客户端缓存重新同步，草稿用现有的迁移函数处理一次。
- 初步检查：T3 的数据库迁移中只有 `peer_environment_links` 保存环境 ID，保存的是别的环境的 ID。仍需在真实实例上验证（第十节）。

备选做法是上报：Runtime Agent 就绪时读取 ID 上报，控制面存入 `agent_instances`。已有实例的 ID 不变，但这个值来自成员可控的文件，必须校验格式并在租户内加唯一约束，否则共享实例可以冒用别人的环境 ID。

客户端仍然校验描述符中的 `environmentId` 与平台给的一致（上游解析器已有这一步）。

### 6.3 实例目录

`InstanceDirectory`：持有当前账号与租户的实例和平台项目，订阅 `GET /events/stream`，流断开时轮询。接口与 `PlatformSession` 一致（`subscribe` / `getSnapshot`）。

侧边栏、实例详情、警告提示、Gateway 的 origin 表都读它，`instanceEventBus.ts` 并入。

### 6.4 实例连接源

上游已有"宿主提供环境并轮换其凭据"的接口 `PlatformConnectionSource`，桌面端用它接入本机环境。注册表对这类条目的行为正是云端环境需要的：

- 用户移除被拒绝，条目不写入已保存环境存储；
- 从流中消失即移除，并清掉凭据与缓存；
- 凭据变化时，已连接的连接就地换令牌，停在鉴权失败的连接立即重试。

实例连接源的输入是实例目录与平台会话，输出见 5.2。凭据的处理沿用上游 SSH 线路的做法：优先复用已存的令牌，被拒后再向平台重取，重取带退避。

对上游核心的改动只有一处：平台条目每次重装都会变回启用，需要让它保留 `enabled`（`registry.ts`）。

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
| `server/api/openapi.yaml` | `Instance` 增加 `environment_id`、`environment_url` | 二 |
| `server/api/openapi.yaml` | 新增 `listProjectAgents` | 三 |
| `server/api/openapi.yaml` | （PRV-7）成员为实例启用 / 停用 Agent 的接口 | 三 |
| `server/internal/oginit` | 启动 T3 前写入 `environment-id` | 二 |
| `server/internal/runtimeagent` | `Expand` 改为条目级环境变量；`putModels` 放开协议增减；运行中调用 `install_acp` | 三 |
| 数据库 | 推荐方案下没有变更；9.1 选上报时 `agent_instances` 加一列与唯一约束；PRV-7 需要保存实例启用的 Agent | 二 / 三 |
| t3code `packages/client-runtime/src/connection/registry.ts` | 平台条目保留 `enabled`（上游核心） | 二 |
| t3code `apps/web/src/connection/platform.ts` | 合并实例连接源（M3 已改过的文件） | 二 |
| t3code `apps/server/src/opengent/providerPolicy.ts` | 允许平台条目的 `environment` | 三 |
| t3code `packages/opengent-instances` | 实例目录、实例连接源、流程编排 | 一 / 二 |
| t3code `apps/web/src/opengent` | 入口对话框；删除三张映射表、登出时的逐个移除、连接等待与重试 | 一 / 二 |

客户端与 Runtime 之间的 RPC 协议不变。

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
    Note over C: 实例目录更新，连接源输出启用的条目
    C->>P: :connect
    P-->>C: 连接凭据
    C->>G: 换取会话并建立连接
    G->>R: 转发
    R-->>C: 环境描述符（environmentId 与平台给的一致）
    C->>R: 克隆仓库或创建目录
    R-->>C: 克隆进度，完成
    C->>C: 打开新线程草稿，预选 Provider 与模型
    U->>C: 发送第一条消息
```

第一期中"连接源输出条目"这一步由现有的配对流程（`enterInstance`）代替，其余相同。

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
    C->>G: 用已存的会话连接 A
    Note over C: B 只显示状态与缓存的线程，不发任何请求到 Gateway
    G-->>C: A 的会话被拒（已吊销）
    C->>P: A 的 :connect
    P-->>C: 新凭据
    C->>G: 重新连接 A
```

### 7.4 分期与步骤

每一步是一个可以独立合并的 PR。t3code 的改动在其仓库内提交，主仓库更新子模块指针。接口改动按 spec-first：先改 `openapi.yaml`，`make gen`，再实现。

| 期 | 步骤 | 仓库 | 内容 | 验收 | 依赖 |
| --- | --- | --- | --- | --- | --- |
| 止血 | 0 复现 | — | 在 Compose 环境确认 Q2 的两个现象，看审计中是否出现 `wakeInstance`（`reason=access`） | 得到"会 / 不会"的结论 | 无 |
| 止血 | 1 停用非运行实例的环境 | t3code | 实例变为非运行时把它的环境设为停用，运行时启用（`environmentCatalog.setEnabled`） | 客户端开着时休眠能保持；点实例仍能唤醒并连上 | 0 确认 |
| 一 | 2 流程编排与入口 | t3code | `ensureEnvironmentAndStart` 与入口对话框；连接仍用现有配对 | START-1 至 START-6；5.7 的每一行 | 9.5、9.6 |
| 一 | 3 首次登录引导 | t3code | 没有实例时直接打开入口 | START-7 | 2 |
| 二 | 4 环境 ID | server、runtime | 先做第十节的验证；og-init 写入 ID；`Instance` 增加两个字段 | 新建、重启、重建后描述符的 ID 与接口返回一致；集成测试 | 9.1 |
| 二 | 5 实例目录 | t3code | `InstanceDirectory`；侧边栏、详情、提示改为读它 | 行为不变；事件流断开时退回轮询的单元测试 | 无 |
| 二 | 6 实例连接源 | t3code | 接入 `PlatformConnectionSource`；注册表保留 `enabled`；流程编排去掉配对；删除映射表与等待重试 | ENV-2 至 ENV-9；PRD §11.4.4 的断线恢复用例全部通过 | 4、5、9.2 |
| 二 | 7 界面合并与用词 | t3code | 实例行与环境行合并；连接状态函数；模式过滤改读目录 | ENV-1、ENV-7、ENV-10、UI-1、UI-2 | 6、9.4 |
| 三 | 8 项目可用的 Agent | server、sdk | `listProjectAgents`；入口改用它 | PRV-6；成功、无权限、跨租户三类用例 | 无 |
| 三 | 9 条目级环境变量 | server、t3code | `Expand`、`putModels`、`providerPolicy.ts`；Runtime 特性声明 | PRV-2、PRV-4、PRV-5；旧 Runtime 退回重启 | 9.7 |
| 三 | 10 ACP 运行中安装 | server | 能力同步触发安装，成功后写入条目 | PRV-3 | 9 |
| 三 | 11 成员启用 Agent | server、t3code | 接口、审计、"添加 Provider"打开组织目录 | PRV-7 | 8、9、10、9.3 |
| 三 | 12 组织模型展示合并 | t3code | 本机与实例内共用判断函数与组件 | PRV-8 | 9.9 |
| 四 | 13 托管策略 | server、runtime | 见 6.10 | UI-3 | 评估后决定 |
| 四 | 14 移动端复用 | t3code | `apps/mobile` 接入实例目录与连接源 | 随 M5 验收 | 6 |

可以并行的：第一期与第 4、5 步；第 8、9 步与第二期。

### 7.5 测试

- 单元测试：5.1.1 的选择规则、5.3 的状态函数、流程编排的每个转移与重入、`Expand` 改动后的环境变量归属与保护规则。
- 集成测试：`environment_id` 在新建、重启、重建后的一致性；新接口的成功、无权限、跨租户（返回 404）。
- 端到端：新建并开始（有实例 / 无实例 / 配额不足）；客户端开着时休眠；吊销会话后自动恢复；新增协议后不重启出现 Provider。
- 每个改动了运行时行为的 PR 同步更新 `runtime/arch-client.md`、`runtime/guide-member-client.md`、`runtime/arch-platform.md` 中对应的部分。

## 八、不做的事

- 不把界面组件搬进 `packages/`，只下沉目录、连接源、流程编排和纯函数。
- 不为 K8s 实现 Claude Code、Codex 的制品挂载或容器内下载（`runtime/arch-platform.md` 已列为后续）。
- 不改变"客户端连接着的实例不空闲休眠"的规则。
- 2.2 列出的各项。

## 九、待确认

| 编号 | 问题 | 建议 | 阻塞 |
| --- | --- | --- | --- |
| 9.1 | `environment_id` 由平台分配还是由实例上报 | 验证通过就用平台分配，否则上报 | 步骤 4 |
| 9.2 | 桌面端重启后复用已存的会话，还是每次重新 `:connect` | 复用。每次重取会为每个运行中的实例各记一条"连接实例"审计，并在实例里累积会话 | 步骤 6 |
| 9.3 | 平台模式下成员能否自己启用 Agent：保持只读，还是从组织目录中启用 | 先保持只读，只做管理员变更的热生效；PRV-7 作为后续。改动需要修订 C7 | 步骤 11 |
| 9.4 | 成员客户端里"实例"是否改称"云端环境" | 改。平台的项目只作分组标题 | 步骤 7 |
| 9.5 | 自动创建实例用哪个规格 | 租户默认规格。最小规格可能跑不动项目的构建 | 步骤 2 |
| 9.6 | 同一平台项目下已有实例时，默认复用还是每次询问 | 默认复用并显示结论，可改选 | 步骤 2 |
| 9.7 | 热生效是否包含旧的模型供应商（非网关） | 第一版只做网关条目与 ACP Agent。旧供应商在运行中下发涉及 Key 的解密与审计时机，另行设计 | 步骤 9 |
| 9.8 | 本地模式是否保留 T3 Connect：PRD §11.10 写的是保留，现在的构建里整体关闭 | 按现状修订 PRD。启用它要连上游的 Clerk 与 relay，与 C12 冲突 | 不阻塞 |
| 9.9 | 登出时是否吊销本设备签发的模型 API Key | 不吊销，在登出确认里说明 | 步骤 12 |
| 9.10 | 客户端常开时实例不休眠，是否增加"后台一段时间后自动断开" | 先不做；第二期之后只是连接源里多一条规则 | 不阻塞 |
| 9.11 | 两种模式是否放宽为同一侧边栏按来源分组 | 先不动 | 不阻塞 |
| 9.12 | 环境就绪或唤醒完成后，等待期间写好的消息是否自动发送 | 不自动发送 | 步骤 2 |

## 十、未验证项与风险

- **访问唤醒的两个现象未复现**（步骤 0）。代码路径：监督器重连 → 读描述符的请求带平台令牌 → `AuthorizeToken` → `route(wake=true)` → `WakeForAccess`。
- **已有实例改写环境 ID 的影响未实测。** 需要在一个有线程、检查点和 CLI 会话的实例上改写后重启，确认线程列表、检查点回滚、会话恢复正常。
- **T3 会话的有效期。** `SessionStore.ts` 的默认值是 30 天；成员经平台签发的会话是否用默认值未确认。这决定 9.2 中复用的续期方式。
- **条目级环境变量的优先级。** Claude 与 Codex 的驱动读取条目变量（本地模式在用），上游文档说明 ACP 本地命令同样应用环境覆盖；条目变量与进程环境同名时谁优先未确认，关系到成员密钥保护规则（6.6 第 4 点）。
- **ACP Agent 运行中安装。** `install_acp` 在 T3 运行时调用是否有副作用、出站策略是否默认放行安装来源，未验证。
- **从创建到运行的耗时未实测。** 决定 START-4 的进度粒度。
- **入口挂在哪个组件。** `useHandleNewThread.ts` 与 `AddEnvironmentDialog.tsx` 是候选，未逐一核对平台模式下已隐藏的入口。
- **上游合并。** `PlatformConnectionSource` 是上游桌面端在用的接口，没有稳定性承诺；Provider 条目的 `environment` 同理。同步上游后回归步骤 6 与步骤 9 的验收。
- **共享实例的权限范围。** 连接源对共享实例要用平台给出的较小范围换会话，以 `:connect` 的返回为准。

## 十一、对 PRD 与文档的影响

评审通过后需要修订的条目：

| 位置 | 现有表述 | 修订 |
| --- | --- | --- |
| PRD §11.2 C2、§11.7"连接线路" | 新增"OpenGent 线路"类型 | 不新增线路类型；实例作为平台托管的环境接入，Gateway 鉴权在 HTTP 与 WebSocket 层注入 |
| PRD §11.4.1 | 首次登录引导创建第一个实例 | 改为"新建并开始"入口 |
| PRD §11.4.2 | 侧边栏显示"我的实例"，另有实例管理页 | 实例即环境行；用词按 9.4 |
| PRD §11.2 C7 | Provider 只读，隐藏 Add provider | 9.3 选择开放时修订 |
| PRD §11.3 R7 | 环境变量引用写在 `providerInstances.<driver>.config` | 模型变量写在条目的 `environment` |
| PRD §11.10 | 本地模式保留 T3 Connect | 按 9.8 |
| `runtime/arch-platform.md` | Provider 变更的生效时机 | 按 5.4 更新 |

第二期与第三期各自完成后，在 `decisions.md` 追加决策：实例是平台托管的环境，环境 ID 由平台分配，客户端只连接运行中的实例；实例内 Provider 的模型变量写在条目中，协议增减与 ACP Agent 启用在运行中生效。
