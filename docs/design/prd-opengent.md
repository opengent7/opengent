# OpenGent 远程 Coding Agent 控制平台：需求设计文档

> 状态：有效
> 最后核对：2026-12-21（同步 D-152 更新 §7.3 实例代理 CORS 预检放行 Range 请求头与 Content-Range 响应暴露透传契约）
> 关联代码：server/、t3code/、deploy/

| 项目 | 内容 |
| --- | --- |
| 文档版本 | v1.64（见下方变更记录） |
| 基线确认日期 | 2026-10-10 |
| 产品代号 | OpenGent |
| 适用读者 | 产品、后端、前端、运维、测试、安全 |
| 状态 | 已确认（2026-10-10），作为当前需求基线 |

### 变更记录

| 版本 | 日期 | 摘要 |
| --- | --- | --- |
| v1.64 | 2026-12-21 | 同步 D-152（§7.3）：配合 T3 Runtime 上游磁盘镜像后缀范围预览（`t3code#134`），Gateway 实例代理 `OPTIONS` 预检白名单新增放行 `Range` 请求头，明确透传 T3 Runtime 返回的 `Access-Control-Expose-Headers`（含 `etag`、`content-range`）与 `Content-Range` 响应头，并将 `browserApiCorsExposedHeaders` 实时一致性纳入 `cors_contract_test.go` 契约门禁。 |
| v1.63 | 2026-12-17 | 同步 D-151（§11.4、§18.2）：收口客户端融合方案 §9 全部 12 项待确认项：明确桌面端 30 天固定 TTL 云端会话复用与 ENV-8 自动恢复（60s 冷却/3 次上限 + 手动重连）、Web 云 Bearer 仅驻留内存；明确按需自动创建（复用优先 + 提交前预览改选 + 不传规格由服务端取租户默认）与显式新建（`forceCreate`）分流及按配额类型区分休眠自愈与总配额管理引导；明确 V1 热生效仅覆盖模型网关与 ACP Agent、兼容旧单连接供应商持久化 `model_restart_required_at` 并展示一键重启；明确登出/切换账号确认窗告知本机/个人 SSH 模型 API Key 计费归属并按属主隔离本机组织模型条目；确认草稿等待就绪/唤醒绝不自动发送与同源单账号语义，其余 5 项扩展需求定案暂缓独立立项。 |
| v1.62 | 2026-12-15 | 全面核对并补齐 §18.1 全部可工程化风险缓解措施及陈旧术语（§6.5、§11.2、C12、§17.1、§17.2、§18.1）：补齐 R8 个人订阅清理回传控制面写审计（`scrubPersonalSubscriptionCredentials`）并通知所有者与租户管理员；落地平台资源池强制 gVisor 下不兼容驱动自动禁用、实例告警与 `PoolPage` 提示；新增 `http.require_distinct_env_domain` SaaS 独立域名校验、生产同站启动告警与前端兄弟子域检测；扩展 `og-init selfcheck` 覆盖 D-131 全量核心预装 CLI 与 `capability_adapters` 目录就绪检查；落地 D-148 桌面 T3 Connect 首次开启确认弹窗与 Admin Web 模型虚拟 Key 风险提示、直注密钥实例内可读提示及 SSH Fleet 排除提示；补齐 `t3code/apps/web` `zh.json` 1:1 机械键校验。 |
| v1.61 | 2026-12-15 | 同步 D-148 / D-149（§8.9、§11.10、§18.2 #28–#30）：收口 §18.2 全部待决项。#28 阶段性沿用上游 T3 Connect（桌面个人环境独立显式开关、默认关，明确第三方中继例外与首次开启告知、D-098 双向风险提示、OpenGent 移动端纯云端定位及退出重开条件，暂缓自建个人中继）；#29/#30 确立 Compute Fleet“共享主机 + 独立实例”模型（排除 SSH 共享，保留项目专用主机覆盖），首期租户内跨项目共享 + 租户 BYOC（Phase 1A 已有 K8s/K3s 独立实例扩缩 → Phase 1B 单云 Docker VM，跨租户平台池维持 P2 + `gvisor`），按云账号归属确立管理员分级治理与物理硬上限控费（预授权上限内自动开停机保盘、新建 VM 默认手动、退役删盘一律人工确认 + D-068 硬拦截、非受保护普通历史快照支持管理员策略轮转、Eval 严禁触发自动扩缩或删盘）。 |
| v1.60 | 2026-12-15 | 同步 D-147（§2.3、§3.1、§11.1–§11.4、§11.7、§11.10、§18.2 #14）：桌面端取消用户侧双模式与模式切换器，统一为“本机第一环境 +（登录后的）平台云端环境”共存；合规收敛为环境级隔离 + 服务端资源流向策略，强合规纯云端走 Web 或企业受管桌面构建（`isLocalEnvironmentDisabled()`）；成员客户端彻底去“实例”化，统一使用“云端环境 / 团队空间 / 项目”（Admin Web 与 OpenAPI 保留“实例 / 项目”）；原生 `AddEnvironmentDialog` 首卡薄插槽融合云端环境创建，严禁登录时静默自动创建；完整管理行落入 `/settings/connections`，侧边栏底部留单行云状态胶囊 + Popover；部分修订 D-098 / D-108。 |
| v1.59 | 2026-12-14 | 同步 D-146（§9.3、§9.5）：Agent 版本列表与选版按 semver 倒序取交集范围最大版本号（取代按添加时间排序）；新增平台/租户 semver 约束、`cli_source=managed` 走通道 C 启动期安装（默认仍为 `image`）、镜像预装 CLI 作为隐式候选；新增实例 `resolved_agent_versions` 保留当前版本与手动/批量升级；`deprecated` 语义调整为可恢复的「下线」；新增按 Agent 配置的 npm 上游周期同步、冷却期自动发布与平台原生依赖 sha512 校验；平台 Agent 目录改为多 Tab 管理。 |
| v1.58 | 2026-12-13 | 同步 D-144（7 层验证体系与 Agent Eval 产品架构定案，推进计划见 `plan-verification-harness.md`）：§18.2 第 31 项明确治理与授权边界（平台委托开关下支持租户管理员精确版本 + 摘要批准及 Eval 专用只追加批准表，不放开通配符与 D-099，且结构性排除出 `RuntimeVerification`；各供应商法务/条款责任仍由批准方承担）；明确 `#28`、`#29`/`#30` 在未决前对本地验证与 Eval MVP 容量的硬边界；正式定案 `data_class=ephemeral`、D-058 Fork 一次性恢复授权、Replay Gate B 四态覆盖、Eval 三层采集门控并否决 `/m/` 影子流量。 |
| v1.57 | 2026-12-12 | 同步近期已落地决策至需求正文：被动访问休眠实例不自动唤醒并返回 `409 INSTANCE_UNAVAILABLE`（D-141，§5.3.3、§7.4、§17.2）；内置模型网关设为默认模型来源并支持全量可编辑/级联联动（D-123 / D-124a / D-136 / D-137，§6.1、§10.2.9）；沙箱驱动表拆出 `cubesandbox` / `space`（D-128，§8.8.2）；能力中心补齐 `Instructions` / `Subagents`、远程 MCP 代理与安全扫描（D-126 / D-133 / D-134，§9.8）；客户端 C7 / R7 / R8、风险表与 §17.2 对齐 D-129 / D-131；常规 T3 上游同步不再递增 PRD 版本号（D-140，§11.6）；修正 §14 OTLP 现状、§15.5 SDK 版本（见 D-101）、§15–16/附录 A 指针与 §18.2 排序，并新增待决项 #31（Magpie 订阅插件合规授权，D-142）。 |
| v1.56 | 2026-12-12 | T3 源码基线更新为上游 main `726c83dd12`（版本仍为 `0.1.15`），Runtime npm 回退版本不变（D-139、11.6）。 |
| v1.55 | 2026-12-11 | 实例删除宽限期 `deletion_grace_hours` 平台默认值由 24 小时改为 0 小时：未显式配置宽限期或管理员 `force=true` 时，删除实例直接转入 `Deleting → Purged` 一步销毁计算资源与持久卷并释放配额；仅当租户策略配置 `deletion_grace_hours > 0` 时进入 `DeletePending` 软删除保留期（§5.2、§5.3.5）。 |
| v1.51 | 2026-12-08 | Runtime 版本改为镜像自描述自动登记（`auto_promote` 默认 `manual`）；Agent 目录重构为对齐 T3 Code `ProviderDriverKind` 的统一声明式 Provider 策略（远端原生 `ManagedPolicy` + 本地 D-098 双轨改写）；首批镜像扩展预装 `opencode`、`pi`、`antigravity`，两步废弃 `agent-packages` 通道并泛化 `og-init` 启动期安装为全目标应急通道；细化 D-129 个人订阅开关与 Provider 审批申请流（§9、§18.2 第 10 项；D-131，规划见 `plan-runtime-provider-catalog.md`）。 |
| v1.49 | 2026-12-07 | 将模型网关正文/能力/扩展限制（D-076 / D-078 / D-082 / D-122 / D-127）与平台模式个人订阅登录限制（R8 / D-074）从绝对硬禁令调整为默认保守的平台/租户可配置开关（6.5、11.3、13.2、13.3、18.2；D-129，设计先行，各开关实现按专项 PR 落地）。 |

<details>
<summary>历史变更记录（v1.2–v1.54，含早期 T3 基线流水）</summary>

| 版本 | 日期 | 摘要 |
| --- | --- | --- |
| v1.54 | 2026-12-11 | T3 源码基线更新为上游 main `5693969761`（版本仍为 `0.1.15`），Runtime npm 回退版本不变（D-138、11.6）。 |
| v1.53 | 2026-12-10 | T3 源码基线更新为上游 main `03aa57aa65`（版本仍为 `0.1.15`），Runtime npm 回退版本不变（D-135、11.6）。 |
| v1.52 | 2026-12-09 | T3 源码基线更新为上游 main `378973a2e0`（版本仍为 `0.1.15`），Runtime npm 回退版本不变（D-132、11.6）。 |
| v1.50 | 2026-12-08 | T3 源码基线更新为上游 main `d6af543d8f`（版本 `0.1.15`），Runtime npm 回退版本更新为 `t3@0.1.15`，CLI 归档构建升级为 Node `26.14.0`（D-130、11.6）。 |
| v1.48 | 2026-12-07 | T3 源码基线更新为上游 main `5f8c017426`（版本仍为 `0.1.14`），Runtime npm 回退版本不变（D-125、11.6）。 |
| v1.47 | 2026-12-06 | T3 源码基线更新为上游 main `67bcb9f534`（版本 `0.1.14`），Runtime npm 回退版本更新为 `t3@0.1.14`（D-124、11.6）。 |
| v1.46 | 2026-12-04 | T3 源码基线更新为上游 main `cc050e021a`（版本仍为 `0.1.13`），Runtime npm 回退版本不变（D-121、11.6）。 |
| v1.45 | 2026-12-03 | T3 源码基线更新为上游 main `e0661db2c8`（版本仍为 `0.1.13`），Runtime npm 回退版本不变（D-120、11.6）。 |
| v1.44 | 2026-12-03 | 同步 §11.6 当前上游基线引用为 `2bc37d9718`（版本 `0.1.13`，D-117）；更新 §11.8 与 §18.1 风险表，记录客户端主界面与 OpenGent 界面均已交付 `zh-CN` / `en-US` 多语言且本地与平台模式共用显示语言设置（D-113）。 |
| v1.43 | 2026-12-02 | Admin Web 租户区左侧导航按管理意图重排为 6 组（工作台、智能体资源、组织与权限、运行与环境、记录与统计、系统设置），URL 与角色权限不变；区分超级管理员平台概览与租户管理员概览（§10.1、§10.2.1、§10.2.14、§17.1）。 |
| v1.42–v1.32 | 2026-11-05 – 2026-12-01 | 历史 T3 源码基线同步（D-094 / D-102 / D-103 / D-104 / D-107 / D-109 / D-113 / D-116 / D-117）、桌面本地模式临时开放 T3 Connect（v1.37，D-108）与项目托管云主机规划（v1.40，D-114）；完整明细见 git 历史与 [decisions.md](decisions.md)。 |
| v1.31–v1.2 | 2026-10-10 – 2026-10-26 | M0–M7 需求演进（自签名 D-087、自定义镜像 D-081、数据保护 D-068、模型凭据代换 D-057、快照 v2 D-058、沙箱平台 D-046、Agent 插件、出站审批与双模式客户端）；完整明细见 git 历史。 |

</details>

---

## 0. 文档导读

- 第 1–3 章：背景、目标、术语与角色。
- 第 4 章：总体架构与技术选型。
- 第 5 章：核心领域模型与 Agent Instance 生命周期。
- 第 6 章：后端控制面（Control Plane）需求，含租户、项目与用户管理（6.8）、用量计量（6.9）。
- 第 7 章：Gateway 需求。
- 第 8 章：执行目标接入（Kubernetes / K3s、Docker Host、SSH Host；沙箱平台接入见 8.8）。
- 第 9 章：Agent 版本与运行时管理。
- 第 10 章：Admin Web 需求（页面级），含多语言与主题（10.4）。
- 第 11 章：用户前端（基于开源项目改造）需求。
- 第 12 章：平台自身部署（Docker Compose / Helm）。
- 第 13 章：安全、隐私与合规。
- 第 14 章：非功能需求。
- 第 15 章：接口约定（最终契约见 `server/api/openapi.yaml` 与 `server/proto/`）。
- 第 16 章：数据模型要求（最终表结构见 `server/internal/store/migrations/`）。
- 第 17 章：推进计划与 P0 清单。
- 第 18 章：风险与待决问题。

优先级定义：**P0** 首个可用版本必须具备；**P1** 首个正式版本具备；**P2** 后续迭代；**P3** 规划项，暂不排期（如 8.8 中暂不接入的平台）。

---

## 1. 背景与问题

开发者在本地使用 Claude Code、Codex、Gemini CLI、OpenCode 等 Coding Agent 时有以下痛点：

1. Agent 运行依赖本机，电脑合盖、断网或下班后任务中断。
2. 代码、密钥、依赖分散在个人电脑上，企业无法统一管理 Agent 版本、模型密钥和资源。
3. 多台设备（公司电脑、家里电脑、浏览器）之间无法延续同一个会话。
4. 企业已有 Kubernetes 集群、Docker 主机或闲置裸金属，但没有面向 Coding Agent 的统一编排和访问入口。

OpenGent 要解决的问题：**让成员拥有一个"住在服务器上"的私有 Coding Agent，用 Web 或桌面端随时接入，体验接近本地；同时让管理员统一管理执行资源、Agent 版本、密钥和生命周期。**

---

## 2. 产品目标与范围

### 2.1 产品目标

| 编号 | 目标 | 衡量指标 |
| --- | --- | --- |
| G1 | 管理员可把 K8s 集群、Docker 主机、SSH 主机接入平台 | 接入向导 10 分钟内完成；接入成功率 > 95% |
| G2 | 成员可自助创建私有常驻 Agent Instance | 从点击创建到可对话 P95 < 60s（镜像已预热） |
| G3 | Web 与 Electron 桌面端获得持续会话体验 | 断线重连后会话无丢失；首字流式延迟增加 < 150ms |
| G4 | 统一管理 Agent 版本、运行时版本、模型密钥 | 新版本灰度/回滚可在 Admin Web 完成 |
| G5 | 生命周期自动化：空闲休眠、长期未用回收 | 休眠唤醒 P95：Docker < 15s，K8s < 30s |
| G6 | 成员数据私有 | 默认管理员无法读取会话内容和 Workspace 文件 |

### 2.2 "常驻"的定义

"常驻"指以下四项在实例生命周期内持续存在，与某个 Agent CLI 进程是否存活无关：

| 持久要素 | 说明 | 存储位置 |
| --- | --- | --- |
| 业务身份 | 实例 ID、名称、归属成员、访问地址、策略 | 控制面数据库 |
| Workspace | 代码仓库、工作目录、用户安装到 HOME 下的工具 | 实例持久卷 |
| 配置 | 启用的 Agent 及版本、模型配置、MCP、Skills、Agent 插件、环境变量、密钥绑定 | 控制面数据库 + 实例持久卷 |
| 可恢复状态 | 线程（Thread）历史、编排事件日志、Git 检查点、Agent CLI 的会话记录（用于 resume）、自动化任务 | 实例持久卷（T3 home 中的 SQLite、Workspace 中的隐藏 Git 引用、CLI 自身目录） |

Agent CLI 进程可以随时退出（空闲、休眠、升级、节点故障）。T3 Code 服务端以事件日志为状态的唯一来源，空闲时会主动断开 Provider 会话。下次用户发消息时，服务端重新拉起 CLI 并通过各 Provider 的 resume 机制（如 `claude --resume`、Codex app-server 线程恢复）接上上下文。

### 2.3 范围

**本期范围（按用户要求的优先顺序）**

1. 后端服务（控制面）。
2. Gateway（统一接入、鉴权、路由、唤醒）。
3. Admin Web（节点/执行目标管理、Agent 版本管理、实例与策略管理）。
4. 平台自身的 Docker Compose 部署与 Kubernetes（Helm）部署。
5. 实例在自建的 Docker Host、Kubernetes（含 K3s）上的部署；SSH Host 紧随其后。托管沙箱平台（8.8）允许接入，但不在前期范围。
6. 用户前端：基于开源项目 T3 Code 改造的统一环境客户端（D-147）——桌面端默认以**本机作为第一环境**（等同上游 T3 Code，可用个人 Claude/ChatGPT 订阅账号），登录 OpenGent 后平台托管的**云端环境**与本机环境同屏共存，按环境与信任域隔离数据与策略（见 11.4.6、11.10）；提供 Web（仅云端环境）与 Electron 桌面端（本机第一环境 + 云端环境共存，强合规企业可经 Web 或 `isLocalEnvironmentDisabled()` 受管包部署纯云端）；移动端（T3 Code 自带 iOS/Android 客户端）为 P1。
7. 多租户 SaaS：层级为"平台 → 租户 → 项目 → 实例"，由超级管理员、租户管理员、项目管理员、项目成员四类角色管理（审计员为 P1，见 3.2）；也支持单租户私有化部署（`single_tenant_mode`，租户数为 1）。提供租户级 SSO、品牌、语言与时区、套餐配额；机器（执行目标）由租户管理员接入，租户内共享或指定给项目（见 6.8）。
8. 对外 SDK（P1，随 M5 交付，见 17.1）：提供 Go、Python、TypeScript 三种语言的 SDK，供其他系统以服务账号或个人 API Token 对接平台 API（见 15.5）。

**不在本期范围**

- 自研 Agent 内核（复用 Claude Code、Codex 等 CLI 与开源 Runtime）。
- 多人同时协作编辑同一实例（实例为成员私有，P2 再考虑只读分享）。
- 计费与支付（只做用量统计；计量口径按 6.9 预留，后续可直接接入计费）。

---

## 3. 术语与角色

### 3.1 术语

| 术语 | 定义 |
| --- | --- |
| Tenant（租户） | 隔离边界。除平台级资源（Agent 目录与 Runtime 版本、套餐定义、系统设置）外，所有资源归属于一个租户。一个用户账号可属于多个租户，角色按租户独立。 |
| Project（项目） | 租户内的工作单元，用来组织用户、实例与资源分配。实例必须归属一个项目；用户由租户管理员分配到一个或多个项目；机器可指定给项目使用。成员客户端中称**团队空间（Team space）**（D-147），以便与 T3 Code 中的 Project（工作目录，本文亦称 Workspace）区隔。 |
| Plan（套餐） | 平台定义的租户级额度与功能模板（如 Free / Team / Enterprise），决定租户默认配额、可用规格与功能开关；本期不含计费，见 6.8.4。 |
| Platform Pool（平台资源池，P2） | 由超级管理员接入、供多个租户共同使用的执行目标；跨租户共享时强制最低沙箱等级 `gvisor`，见 8.6.2。 |
| Member（成员） | 租户内的用户；只有被分配到项目后才能在该项目中创建实例。 |
| Execution Target（执行目标，界面上称"机器"） | 由租户管理员接入，默认租户内所有项目共享，也可只指定给部分项目（见 6.8.7）。承载实例的资源池，分两类：自有基础设施（`kubernetes`、`docker`、`ssh`）与沙箱平台（`sandbox`：OpenSandbox、E2B 兼容平台等，可自托管或使用 SaaS，见 8.8）。节点部署形态（裸金属 / KVM 型 VPS / 容器型 VPS）自动探测，影响可用的沙箱等级，支持矩阵见第 8 章。 |
| Node（节点） | 执行目标下的具体主机。K8s 目标的节点由集群管理，只做只读展示。 |
| Node Agent（`opengent-node`） | 安装在 Docker/SSH 主机上的守护进程，主动连回平台，执行指令。 |
| Operator（`opengent-operator`） | 安装在 K8s 目标集群内的控制器，同时承担隧道职责。 |
| Agent Instance（实例） | 成员私有的常驻 Agent 运行环境，归属某个项目，一个实例 = 一个隔离的容器/Pod/Linux 用户 + 持久卷。成员客户端中统一称**云端环境（Cloud environment）**（D-147），Admin Web 与 API 保留“实例”术语。 |
| Runtime | 实例内的服务进程，负责管理 Agent CLI、线程、终端、Git、文件和 RPC。本方案采用改造后的 T3 Code 服务端（`t3 serve`）。在 T3 Code 的术语中，一个运行中的 Runtime 就是一个 Environment（环境）。 |
| Runtime Agent（`opengent-runtime-agent`） | 实例内的伴随进程，以独立 Linux 用户运行，负责隧道对接（在实例内监听转发端口，把入站流量转给沙箱内的 T3 Runtime）、健康上报、活跃度上报、Agent 包安装、密钥落地、请求 `og-init` 为成员代签 Runtime 会话凭据、优雅停止。 |
| Agent Definition | 一种 Coding Agent 类型，例如 Claude Code、Codex。 |
| Agent Version | 某个 Agent 的具体版本，有验证与发布状态。 |
| Agent Package | Agent 某个版本的可分发制品（tarball / npm 包 / 二进制）。 |
| Runtime Version | Runtime（T3 Code 私有镜像服务端）+ Runtime Agent + 基础镜像的组合版本。 |
| Instance Class（实例规格） | CPU、内存、磁盘、GPU、沙箱等级等资源模板。 |
| Workspace | 实例内的代码目录（通常是一个 Git 仓库）。对应 T3 Code 的 Project（与平台的"项目"不同）。一个实例可有多个 Workspace，与本地使用 Codex、Claude Code 时"一台电脑打开多个仓库"的方式一致。 |
| Thread（线程） | 用户与 Agent 围绕一个任务的连续会话，对应 T3 Code 的 Thread，保存在 Runtime。 |
| Runtime 会话凭据 | Runtime 自己签发的、带权限范围（scope）的访问凭据。T3 Code 的权限范围包括 `orchestration:read`、`orchestration:operate`、`filesystem:read`、`filesystem:write`、`source-control:write`、`access:write` 等。 |
| Lifecycle Policy | 空闲休眠、长期未用回收、删除宽限期等策略。 |
| Service Account（服务账号） | 属于某个租户的非人类身份，供其他系统通过 SDK / API 对接平台；权限受角色与项目范围限制，不能进入实例。见 6.2。 |
| Skill | Agent 可按需加载的一组提示与脚本文件（如 `SKILL.md`）。由租户公用、项目自用两级管理，成员按实例选择是否使用，见 9.8。 |
| MCP Server | 实例内 Agent 通过 Model Context Protocol 调用的外部工具服务（stdio 型或远程型），管理方式同 Skill，见 9.8。注意与 T3 Runtime 自身的 `/mcp` 端点（7.2）区分。 |
| Agent 插件（Plugin） | 某个 Agent 自身的扩展包（如 Claude Code 插件），可包含斜杠命令、子 Agent、钩子（hooks）、Skill 与 MCP Server，整体安装与启用。由租户管理员提供租户公用插件，成员按实例选择是否使用，见 9.8。与模型网关插件（接入上游模型服务的网关扩展，见 `plan-model-gateway-plugins.md`）无关。 |
| SDK | 平台 API 的官方客户端库，提供 Go、Python、TypeScript 三种语言，见 15.5。 |
| Sandbox Level（沙箱等级） | 实例的隔离强度：`standard`（容器加固基线）、`gvisor`（用户态内核）、`kata`（轻量虚拟机）。定义在实例规格上，见 8.6。 |
| 环境信任域与隔离边界 | 桌面端取消用户侧双模式切换器（D-147）：本机第一环境与用户自添远程环境属个人信任域（数据留在本机，可用个人订阅）；登录 OpenGent 后挂载的云端环境属平台租户信任域（受 R8、D-131 `ManagedPolicy` 与 W1 分区清理约束）。两者按环境与信任域隔离、互不串域；企业强合规纯云端通过服务端资源流向策略 + Web / MDM `isLocalEnvironmentDisabled()` 受管构建实现（见 11.4.6、11.10）。 |

### 3.2 角色与权限

| 角色 | 范围 | 主要权限 |
| --- | --- | --- |
| 超级管理员（`super_admin`） | 全平台 | 管理所有租户（创建、停用、套餐、配额覆盖）以及所有租户下的所有项目、用户、机器与实例；系统设置、平台级 Agent 目录与 Runtime 版本；可以进入任一租户视图执行租户管理员的全部操作，跨租户操作全部审计 |
| 租户管理员（`tenant_admin`） | 当前租户 | 管理本租户的项目（创建、归档、配额、策略）；管理本租户的用户（邀请、停用、角色）及其所属项目；接入 SSH / Docker / K8s 机器，设为租户共享或指定给项目；实例规格、生命周期策略、密钥与模型供应商、本租户的 Agent 默认版本（选择通道或固定版本、租户内灰度与回滚）；租户公用的 Skill 与 MCP 及其下发方式；管理本租户任意实例的生命周期 |
| 项目管理员（`project_admin`） | 指定项目 | 管理本项目的成员（从租户用户中添加 / 移除）、项目级密钥与策略覆盖、出站规则与放行申请、项目自用的 Skill / MCP（新增条目，调整或停用租户公用条目在本项目的下发方式）、租户公用 Agent 插件在本项目的下发方式（调整或停用）、本项目实例的生命周期（含快照与重建）；不能接入机器，不能改变机器分配 |
| 项目成员（`project_member`） | 所属项目内自己的实例 | 在所属项目中、在配额内创建、启动、休眠、唤醒、重启、升级、快照、重建（只能选项目可用的机器）、删除自己的实例；只能使用分配给该项目的机器；使用会话 |
| 审计员（`auditor`，P1） | 当前租户 | 只读审计日志 |

说明：用户账号是全局的（一个邮箱一个账号），租户管理员管理的是该账号**在本租户内**的成员身份与项目归属，不能影响该用户在其他租户中的身份。超级管理员身份与租户角色相互独立。

**关键约束（成员私有）**：管理员可以管理实例的生命周期和资源，但默认**不能**通过 Gateway 进入他人实例、读取会话或 Workspace 文件。如需排障，使用"受控访问（Break-glass）"流程：需填写原因、限时、全程审计；默认只通知实例所有者，租户管理员可改为"需所有者审批"，该设置每次修改都通知本租户全体成员（见 7.3，P1）。

---

## 4. 总体架构

### 4.1 架构图

```mermaid
flowchart LR
  subgraph Clients[客户端]
    UW[用户 Web<br/>T3 Code 改造版]
    UD[Electron 桌面端<br/>T3 Code 改造版]
    UM[移动端 P1<br/>T3 Code 改造版]
    AW[Admin Web]
  end

  subgraph CP[OpenGent 平台]
    GW[Gateway<br/>鉴权/实例子域名路由/唤醒/WS 代理]
    API[Control Plane Server<br/>API/调度/生命周期控制器/版本管理]
    TUN[Tunnel Hub<br/>与 Gateway 同进程或独立]
    PG[(PostgreSQL)]
    RD[(Redis<br/>按需)]
    S3[(对象存储<br/>制品/快照)]
    REG[(镜像仓库)]
  end

  subgraph K8S[执行目标: Kubernetes]
    OP[opengent-operator]
    P1[Instance Pod<br/>T3 Runtime + Runtime Agent]
    PVC[(PVC)]
  end

  subgraph DH[执行目标: Docker Host]
    NA1[opengent-node]
    C1[Instance Container]
    V1[(Docker Volume)]
  end

  subgraph SH[执行目标: SSH Host]
    NA2[opengent-node]
    U1[Instance: Linux 用户 + systemd 单元]
    D1[(实例目录)]
  end

  UW & UD & UM -->|HTTPS/WSS| GW
  AW -->|HTTPS| GW
  GW --> API
  API --> PG & RD & S3
  OP -->|出站 mTLS 长连接| TUN
  NA1 -->|出站 mTLS 长连接| TUN
  NA2 -->|出站 mTLS 长连接| TUN
  GW <--> TUN
  OP --> P1 --> PVC
  NA1 --> C1 --> V1
  NA2 --> U1 --> D1
  P1 & C1 -.拉取.-> REG
```

### 4.2 设计原则

1. **出站连接优先**：执行目标侧的 Node Agent / Operator 主动向平台建立 mTLS 长连接（反向隧道）。平台不需要能直接访问执行目标，适配 NAT、内网、VPS 场景。
2. **声明式 + 调和**：控制面保存实例的期望状态（Spec），Operator / Node Agent 上报实际状态（Status），控制器持续调和，所有操作幂等、可重试。
3. **三种执行目标统一抽象**：控制面只面对 `Provider` 接口（create / start / stop / delete / snapshot / exec-proxy / status），差异封装在 Operator 与 Node Agent 中。
4. **Runtime 与客户端复用 T3 Code**：实例内运行 T3 Code 服务端，客户端复用 T3 Code 的 Web/桌面/移动端，二者之间的 RPC 协议保持不变，平台只在中间插入 Gateway 并接管"环境发现、身份、生命周期"。T3 Code 本身就是"执行在环境、客户端远程控制"的架构，这样能最大化复用上游能力并降低与上游同步的成本。
5. **Agent 版本与镜像解耦**：基础镜像只含 Runtime；Agent CLI 以 Agent Package 形式按需安装到实例，三种执行目标共用同一套分发机制。
6. **成员数据私有**：在平台管理的存储中，会话内容和 Workspace 文件的明文只存在于实例持久卷；控制面与 Gateway 不保存明文、不解析内容。成员设备上已授权的对话缓存另见 11.4.4、13.2，不回传平台。快照（5.3.7）只以实例级数据密钥信封加密的密文形式存放在对象存储，控制面不解包。

### 4.3 开源前端/Runtime 选型

#### 4.3.1 候选对比

| 项目 | 许可证 | 社区（2026-10） | 定位 | 远程架构 | 支持的 Agent | 结论 |
| --- | --- | --- | --- | --- | --- | --- |
| **T3 Code**（pingdotgg/t3code） | MIT | 约 2.66 万 Star，449 位贡献者，v0.0.45 | Coding Agent 控制台 | 原生支持：执行在环境，客户端（Web/桌面/移动）通过鉴权 RPC 远程控制，一个客户端可连多个环境 | Codex、Claude Code、Cursor、Grok Build、OpenCode、Antigravity | **采用** |
| Synara（Emanuele-web04/synara） | MIT | 约 2100 Star，87 位贡献者，v1.0.1 | 本地优先的 Coding 桌面工作区 | 单个 `--auth-token` 的简单远程模式 | 在 T3 的基础上增加 Droid、Pi、Devin | 不作基座；借鉴界面设计与 Provider 适配器 |
| AionUi + AionCore（iOfficeAI） | Apache-2.0 | 约 3.3 万 Star，v2.2.2 | 办公类 Cowork 助手，兼做 Coding | 一个前端连一个后端，无多环境概念 | 20 多个，通过 ACP 接入 | 备选（需要 Gemini CLI、Qwen 等广覆盖时） |

#### 4.3.2 选择 T3 Code 的理由

1. **架构与本平台一致**：T3 Code 的原则是"执行留在拥有 Workspace 的环境里，Web、桌面、移动客户端通过鉴权 RPC 控制它"。T3 的一个 Environment 就对应我们的一个 Agent Instance。环境 ID 在重启和地址变化后保持不变，对应"常驻业务身份"。
2. **多环境客户端现成**：客户端可保存多个环境，每个环境有一组有序的线路（route）。连接驱动（driver）与监督器（supervisor）位于共享包 `packages/client-runtime`，负责选路、重连、切换，Web、桌面、移动端共用。我们只需新增一种"OpenGent 线路"。
3. **桌面端支持纯远程模式**：桌面设置 `localEnvironmentEnabled` 关闭后，桌面端不启动本地服务端，只连接已保存的远程环境。桌面渲染层由 `t3code://` 协议从本地加载，API 流量直接发往环境自己的地址。
4. **会话持续性强**：编排状态以事件日志为唯一来源，命令幂等，副作用经 outbox 在意图提交后执行；回合结束与收尾工作由服务端负责，不依赖客户端在线。适合"关掉浏览器任务继续跑、休眠后恢复"。
5. **权限模型可与平台对接**：环境签发自己的会话，按权限范围授权；支持 Cookie、Bearer、DPoP；WebSocket 先通过 HTTP 换取短期票据；每个 RPC 声明所需权限并在处理前校验。平台可通过环境为成员签发受限凭据。
6. **独立升级已有设计**：客户端与服务端独立升级，通过环境描述符（environment descriptor）中的能力声明协商功能，不依赖版本号。与我们的 Runtime 版本管理需求一致。
7. **Coding 能力完整**：Git worktree、终端、Diff、PR 流程、基于隐藏 Git 引用的检查点与回滚、环境内的浏览器标签页（无头 Chrome，远程客户端以流方式查看）、权限模式、MCP 接入外部 Agent。
8. **许可证最宽松**：MIT，允许闭源商用二次开发，只需保留版权与许可声明。

#### 4.3.3 选型风险与应对

| 风险 | 应对 |
| --- | --- |
| 项目处于早期（0.0.x），上游自述"可能有 bug"，迭代极快（每天多次提交） | 私有镜像基线锁定上游 main 的固定提交（当前同步基线与流程见 `../runtime/dev-t3code-sync.md` 与 D-140；M0 早期验证记录见 `research-t3code-poc.md` 第二节）；改动集中在少数扩展点（见 11.7） |
| 上游基本不接受大功能贡献，我们的改动需要长期自行维护 | 改动做成独立包与小补丁，避免散落修改业务代码 |
| 技术栈学习成本高（Effect 4、TypeScript 7、Vite+、pnpm） | 前端与 Runtime 开发预留 1 到 2 周熟悉期 |
| 支持的 Agent 少于 AionUi，缺少 Gemini CLI、Qwen Code 等 | 本期以 Claude Code、Codex、OpenCode、Cursor 为主；P2 移植 Synara 的适配器或新增通用 ACP 适配器（均为 MIT，可合并，需保留版权声明） |
| 本文对 T3 Code 内部机制的描述基于其公开文档（`docs/internals`、`docs/user`），未读源码 | **M0 阶段必须通过 PoC 验证**（见 17 章） |

### 4.4 技术选型（已定，细节以仓库根 `AGENTS.md` 为准）

| 层 | 选型 | 理由 |
| --- | --- | --- |
| 控制面 / Gateway / Node Agent / Operator | Go 1.23+ | K8s 生态（client-go、controller-runtime）、Docker SDK、`x/crypto/ssh` 均成熟；单二进制易部署 |
| API | REST + OpenAPI 3（对外）；gRPC over mTLS（隧道与内部） | 前端易用；内部双向流 |
| 数据库 | PostgreSQL 15+ | 事务、JSONB |
| 缓存 / 消息 | 默认由 PostgreSQL 承担（任务队列、`LISTEN/NOTIFY`、advisory lock）；Redis 7 按需引入，Gateway 多副本时**必需**（隧道归属路由表、缓存、限流）；MQ 可选 NATS JetStream | 单机 / Compose 部署只依赖 PostgreSQL；规模化时再启用，业务代码只依赖抽象接口 |
| 对象存储 | S3 兼容（MinIO / OSS / COS） | Agent Package、快照、日志归档 |
| 密钥加密 | 信封加密（主密钥来自 KMS 或部署时注入），可选 Vault | 密钥不明文落库 |
| Admin Web | 与 T3 Code `apps/web` 同栈：React 19 + TypeScript、Vite+、Tailwind CSS v4、shadcn/ui（Base UI）、TanStack Router；SaaS 控制台风格，支持多语言、多主题、多租户（见 10.4） | 管理端与用户端视觉统一，可共享组件与设计令牌 |
| 用户前端 | T3 Code 私有镜像（Web、Electron 桌面、iOS/Android） | 见 4.3 |
| 实例内 Runtime | T3 Code 私有镜像服务端（Node.js，`t3 serve`）+ `opengent-runtime-agent`（Go） | 见 4.3 |
| 可观测性 | Prometheus 指标、OpenTelemetry 链路、结构化日志（JSON） | 标准生态 |
| 认证 | 内置账号 + OIDC（P0 通用 OIDC；P1 飞书/钉钉/企业微信/LDAP） | 企业接入 |

### 4.5 代码仓库结构（Monorepo）

仓库顶层目录与分层规则以 [`server/README.md`](../../server/README.md)、[`admin-web/README.md`](../../admin-web/README.md) 及仓库根 [`AGENTS.md`](../../AGENTS.md) 为准，本文不再重复。

---

## 5. 核心领域模型与生命周期

### 5.1 领域关系

```mermaid
erDiagram
  PLAN ||--o{ TENANT : assigned
  TENANT ||--o{ MEMBERSHIP : has
  USER ||--o{ MEMBERSHIP : joins
  TENANT ||--o{ PROJECT : contains
  PROJECT ||--o{ PROJECT_MEMBER : has
  USER ||--o{ PROJECT_MEMBER : joins
  PROJECT ||--o{ AGENT_INSTANCE : contains
  TENANT ||--o{ EXECUTION_TARGET : owns
  EXECUTION_TARGET ||--o{ TARGET_ASSIGNMENT : assigned_to
  PROJECT ||--o{ TARGET_ASSIGNMENT : uses
  EXECUTION_TARGET ||--o{ NODE : contains
  TENANT ||--o{ INSTANCE_CLASS : defines
  TENANT ||--o{ LIFECYCLE_POLICY : defines
  USER ||--o{ AGENT_INSTANCE : owns
  AGENT_INSTANCE }o--|| EXECUTION_TARGET : placed_on
  AGENT_INSTANCE }o--|| NODE : scheduled_to
  AGENT_INSTANCE }o--|| INSTANCE_CLASS : uses
  AGENT_INSTANCE }o--|| RUNTIME_VERSION : runs
  AGENT_INSTANCE ||--o{ INSTANCE_AGENT : enables
  INSTANCE_AGENT }o--|| AGENT_VERSION : pins
  AGENT_DEFINITION ||--o{ AGENT_VERSION : has
  AGENT_INSTANCE ||--o{ SNAPSHOT : has
  AGENT_INSTANCE ||--o{ OPERATION : has
  TENANT ||--o{ SECRET : stores
  PROJECT ||--o{ SECRET : stores
  USER ||--o{ SECRET : stores
```

### 5.2 实例状态机

```mermaid
stateDiagram-v2
  [*] --> Pending: 创建请求
  Pending --> Provisioning: 调度成功
  Pending --> Failed: 无可用资源/超时
  Provisioning --> Starting: 资源已创建
  Starting --> Running: 健康检查通过
  Starting --> Failed: 启动失败
  Running --> Hibernating: 空闲超时 / 手动休眠
  Hibernating --> Hibernated: 计算资源已释放
  Hibernated --> Waking: 用户访问 / 手动唤醒 / 定时任务
  Waking --> Running: 健康检查通过
  Running --> Restarting: 重启 / 升级
  Restarting --> Running
  Running --> Stopping: 手动停止
  Stopping --> Stopped
  Hibernated --> Stopped: 手动停止（禁止自动唤醒）
  Stopped --> Starting: 手动启动
  Hibernated --> Reclaiming: 长期未用到期
  Stopped --> Reclaiming: 长期未用到期
  Reclaiming --> Archived: 快照完成且资源已删除
  Archived --> Provisioning: 恢复（保留期内）
  Archived --> Purged: 保留期到期 / 手动删除
  Failed --> Pending: 重试
  Running --> Unavailable: 节点失联
  Hibernated --> Unavailable: 节点失联
  Stopped --> Unavailable: 节点失联
  Unavailable --> Running: 节点恢复（还原失联前状态）
  Unavailable --> Hibernated: 节点恢复（还原失联前状态）
  Unavailable --> Stopped: 节点恢复（还原失联前状态）
  Running --> Snapshotting: 创建快照（先排空并停止）
  Hibernated --> Snapshotting: 创建快照
  Stopped --> Snapshotting: 创建快照
  Failed --> Snapshotting: 创建快照（卷可用时）
  Snapshotting --> Running: 完成（快照前为 Running）
  Snapshotting --> Hibernated: 完成（快照前为 Hibernated）
  Snapshotting --> Stopped: 完成（快照前为 Stopped / Failed）
  Snapshotting --> Failed: 快照后未能恢复运行（例如 T3 未能重新启动）
  Running --> Rebuilding: 重建（先自动快照）
  Hibernated --> Rebuilding: 重建
  Stopped --> Rebuilding: 重建
  Failed --> Rebuilding: 重建
  Unavailable --> Rebuilding: 重建到其他节点
  Rebuilding --> Starting: 新资源已创建、数据已恢复
  Rebuilding --> Failed: 重建失败
  Running --> DeletePending: 删除（宽限期 > 0）
  Running --> Deleting: 删除（默认宽限期 0 / 管理员立即删除）
  Hibernated --> DeletePending
  Hibernated --> Deleting
  Stopped --> DeletePending
  Stopped --> Deleting
  Failed --> DeletePending
  Failed --> Deleting
  Unavailable --> DeletePending: 管理员删除（宽限期 > 0）
  Unavailable --> Deleting: 管理员立即删除 / 宽限期 0
  DeletePending --> Stopped: 撤销删除
  DeletePending --> Deleting: 宽限期到期 / 管理员立即删除
  Deleting --> Purged
  Purged --> [*]
```

**状态说明**

| 状态 | 计算资源 | 持久卷 | 用户可访问 | 说明 |
| --- | --- | --- | --- | --- |
| Pending | 无 | 无 | 否 | 等待调度 |
| Provisioning | 创建中 | 创建中 | 否 | 拉镜像、建卷、建网络 |
| Starting / Waking | 启动中 | 有 | 否（显示进度） | 安装/校验 Agent Package，启动 Runtime |
| Running | 有 | 有 | 是 | 正常运行 |
| Hibernating / Hibernated | 释放 | 保留 | 休眠后访问实例可触发唤醒；只读本设备缓存不访问实例（§11.4.4） | 空闲休眠 |
| Stopped | 释放 | 保留 | 否（需手动启动） | 手动停止，不自动唤醒 |
| Reclaiming | 释放 | 快照中 | 否 | 长期未用回收 |
| Archived | 无 | 删除（快照在对象存储） | 否 | 可在保留期内恢复 |
| Deleting / Purged | 无 | 删除 | 否 | 终态 |
| Failed | 不定 | 保留 | 否 | 可重试、可删除、可查看原因 |
| Restarting | 重建中 | 有 | 否（显示“重启中 / 升级中”） | 重启与升级共用此状态，客户端 C9 的“升级中”即此状态 |
| DeletePending | 释放 | 保留 | 否 | 删除宽限期（策略配置 `deletion_grace_hours > 0` 时进入；平台默认 0 直接进入 `Deleting`），可撤销，撤销后为 `Stopped` |
| Unavailable | 未知 | 保留（在失联节点上） | 否 | 所在节点失联超过 `node_offline_grace`；不自动迁移，节点恢复后还原失联前状态 |
| Snapshotting | 释放（运行中实例先停止） | 保留，打包上传中 | 否（显示“快照中”） | 快照进行中，完成后回到快照前状态；快照前为 `Failed` 时回到 `Stopped`（5.3.7） |
| Rebuilding | 替换计算资源 | 保留原卷或从受保护快照恢复 | 否（显示“重建中”） | `:rebuild` 进行中（5.3.7） |

**Hibernated 与 Stopped 的区别**：休眠是系统行为，用户访问实例即自动唤醒；停止是人为行为，必须手动启动（防止误唤醒，例如管理员因资源紧张主动停止）。

#### 5.2.1 状态 × 操作矩阵

前端按此矩阵决定按钮是否可用，后端按此矩阵校验；不允许的操作返回 `409` 与错误码 `INVALID_STATE`。

| 操作 | Running | Hibernated | Stopped | Failed | DeletePending | Archived | Unavailable | 过渡状态¹ |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `:start` | — | —（用 `:wake`） | ✓ | — | — | — | — | — |
| `:stop` | ✓ | ✓（禁止自动唤醒） | — | — | — | — | — | — |
| `:hibernate` | ✓ | — | — | — | — | — | — | — |
| `:wake` | — | ✓ | — | — | — | — | — | — |
| `:restart` | ✓ | — | — | — | — | — | — | — |
| `:upgrade` | ✓（按升级策略） | ✓（下次启动生效） | ✓（下次启动生效） | — | — | — | — | — |
| `:keep-awake` | ✓ | ✓（同时唤醒） | — | — | — | — | — | — |
| `:connect` | ✓ | ✓（触发唤醒，返回 `INSTANCE_WAKING`） | —（`INSTANCE_STOPPED`） | — | — | — | — | Waking 时返回 `INSTANCE_WAKING` |
| `:retry` | — | — | — | ✓ | — | — | — | — |
| 创建快照 | ✓（先排空并停止，完成后恢复运行） | ✓ | ✓ | ✓（卷可用时） | — | — | — | — |
| `:rebuild` | ✓（先自动快照） | ✓ | ✓ | ✓ | — | — | ✓（仅管理员，从最近快照重建到其他节点） | — |
| 删除 | ✓ | ✓ | ✓ | ✓ | —（管理员可立即删除） | ✓（删除快照） | ✓（仅管理员） | — |
| `:undelete` | — | — | — | — | ✓ | — | — | — |
| `:restore`（P1） | — | — | — | — | — | ✓ | — | — |
| `:pin` / `:unpin` | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | ✓ |

¹ 过渡状态：Pending、Provisioning、Starting、Waking、Restarting、Hibernating、Stopping、Snapshotting、Rebuilding、Reclaiming、Deleting。过渡期间的变更类操作返回 `409 OPERATION_IN_PROGRESS`，重复的唤醒请求按 6.4 合并。

### 5.3 生命周期策略

#### 5.3.1 空闲判定（Idle）

Runtime Agent 每 30 秒上报一次活跃度。实例同时满足以下条件并持续 `idle_timeout`（默认 120 分钟）判定为空闲：

1. 无活跃客户端连接（Gateway 统计的 WebSocket 连接数为 0）。
2. 无进行中的 Agent 回合与收尾工作（Runtime Agent 以只读权限 `orchestration:read` 订阅 T3 Runtime 的编排状态，统计运行中的 run 与未完成的 run finalization）。
3. 无待用户处理的权限确认请求超过 `pending_approval_hold`（默认不阻止休眠，可配置）。
4. 无运行中的终端进程（T3 Runtime 的终端会话中仍有前台进程时视为活跃）。
5. 无 Agent 正在使用的浏览器标签页。
6. 无用户设置的"保持唤醒"（Keep-awake）窗口。
7. 可选：CPU 使用率低于阈值（默认关闭，用于识别后台编译/测试进程）。

**存活时间由租户管理员设置（P0）**

"存活时间"即上面的 `idle_timeout`：实例满足全部空闲条件后，再保持运行多久才进入休眠。租户管理员在租户生命周期策略（10.2.7）中统一设置，作用于本租户所有成员的实例：

| 设置项 | 默认值 | 可选范围 / 说明 |
| --- | --- | --- |
| 存活时间（`idle_timeout`） | 120 分钟 | 10 分钟 – 30 天，任意时长（例如 60 分钟、24 小时、30 天）；也可设为"不自动休眠"（实例一直占用计算资源，计入运行配额，可由套餐功能开关禁止） |
| 成员可调范围 | 10 分钟至上级生效值 | 成员可以为自己的实例设置更短或相同的存活时间，最高不超过租户管理员（及项目）设置的生效值；设为"不可调整"时成员只能使用租户或项目的值 |
| 计入活跃的条件 | 条件 1、2、4、5、6 始终计入 | 条件 3（待处理的权限确认）是否阻止休眠及最长保持时间；条件 7（CPU 阈值，用于识别后台编译、测试、服务进程）是否开启及阈值 |
| "保持唤醒"上限 | 49 小时 | 成员单次设置"保持唤醒 N 小时"的最大值（11.5） |

- 项目管理员可以在租户允许的范围内为本项目设置不同的存活时间（例如压测项目设得更长）；生效值按 5.3.6 的层级合并，成员调整不能超出上级允许的范围。
- 修改存活时间对运行中的实例立即生效，从修改时刻重新计算空闲时长；成员在客户端能看到自己实例的生效值与"预计休眠时间"。

**进行中的 Agent 回合永远不会被空闲休眠打断**。这是"关掉浏览器任务继续跑"的保证。另一个原因是：T3 Runtime 不会重放与已丢失 Provider 进程绑定的副作用，恢复时会把它们作废，因此强行打断回合会丢失该回合的后续工作。

#### 5.3.2 休眠流程

1. 控制器标记 `Hibernating`，通知 Runtime Agent 优雅停止。
2. Runtime Agent 通知 T3 Runtime 进入排空状态（拒绝新的 run，见 R6），向其发送 SIGTERM。Runtime 完成在途事件提交、关闭 Agent CLI、终端与无头浏览器进程（CLI 的会话文件和事件日志保留在持久卷）。
3. 超过 `graceful_timeout`（默认 60 秒）后强制停止。
4. Provider 释放计算资源：K8s 将 StatefulSet 副本数置 0；Docker `stop` 容器；SSH 停止 systemd 单元。
5. 状态变为 `Hibernated`，记录 `hibernated_at`。

#### 5.3.3 唤醒流程（D-141 修订）

触发源：用户显式进入（默认 `:connect` 且 `wake != false`）、用户点击唤醒（`:wake`）、端口预览、经授权的个人 `write` API Token 访问外部 `/mcp`、平台定时任务到期（由控制面调度器代为唤醒，见 11.5）、管理员操作。

1. **被动入口不自动唤醒（D-141）**：普通 Gateway 实例子域名代理请求（后台重连、静态探测）或 `:connect?wake=false` 命中 `Hibernated` 实例时，直接返回 `409 INSTANCE_UNAVAILABLE`（`details.state = "hibernated"`），绝不隐式唤醒，防止多设备后台重连触发幽灵唤醒。
2. **显式唤醒**：显式授权入口发现实例 `Hibernated` 时调用控制面 `wake`（并发请求去重）；唤醒进行中返回 `503 INSTANCE_WAKING` + `Retry-After`（见 7.4），客户端订阅平台事件流（含 `Operation.phase`）展示唤醒进度。
3. Provider 恢复计算资源（支持 warm wake 时尽量跳过重复重建配置），Runtime Agent 启动 T3 Runtime，健康检查通过后转 `Running`。
4. 客户端连接驱动重连并按订阅恢复线程列表与当前线程。

#### 5.3.4 长期未用回收（Reclaim，P1）

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `reclaim_after` | 30 天 | 自 `last_active_at` 起算，仅对 Hibernated / Stopped 实例生效 |
| `reclaim_notice` | 提前 7 天、1 天 | 站内信 + 邮件通知所有者 |
| `snapshot_on_reclaim` | 开启 | 回收前对持久卷打包快照到对象存储 |
| `archive_retention` | 30 天 | 快照保留期，期间可一键恢复 |
| `pinned` | 否 | 被管理员或在策略允许下由成员"钉住"的实例豁免回收 |

#### 5.3.5 删除

- 成员删除自己的实例需二次确认（输入实例名）。
- 平台默认删除宽限期 `deletion_grace_hours` 为 `0`：未配置宽限期时，删除实例直接进入 `Deleting` 单步销毁容器与持久卷并释放配额；租户显式配置 `deletion_grace_hours > 0` 时，删除先进入 `DeletePending`（计算资源立即释放，持久卷保留），期间可撤销（撤销后为 `Stopped`）。
- 管理员可"立即删除"（跳过宽限期），需填写原因并写审计。底层持久数据尚未确认清除时，不得标记 `Purged` 或释放其资源记录、配额；尚未完成的数据恢复及其来源不得被删除流程绕过（D-068）。
- 成员被移出项目：其在该项目中的实例自动转 `Stopped`，由租户管理员选择"转移给项目内其他成员"（P1）、"归档"或"删除"。
- 成员离职（账号停用）：其实例自动转 `Stopped`，由管理员选择"转移所有权"（P1）、"归档"或"删除"。

#### 5.3.6 策略层级

```text
平台默认 < 租户策略 < 项目策略 < 执行目标策略 < 实例规格策略 < 实例级覆盖（在上级允许范围内）
```

管理员可为每个参数设置"成员可调整的范围"，例如 `idle_timeout` 成员可以设置的最大值不超过租户管理员设置的值。

#### 5.3.7 快照、重建与恢复（P0）

目标：任何次数的故障、失败重试与重复重建，都不得损坏已持久化的数据；计算环境重新创建后，数据必须能够完整恢复（D-068）。

- **存储位置**：平台对象存储（S3 兼容），按租户隔离存储前缀；每个实例使用独立的数据密钥做信封加密，加密在实例侧（Runtime Agent / Node Agent）打包时完成，上传的只有密文。控制面只保存被封装的数据密钥，恢复时把解封后的数据密钥下发给目标实例，由实例侧解密；控制面与对象存储服务方都不接触、不解析快照明文（13.2、D-017）。租户自带 S3 为 P2。
- **格式（v2，D-058）**：打包流按内容切块（平均约 2 MiB），每块压缩后以实例的快照密钥加密，追加写入约 64 MiB 的 pack 文件，由实例侧经预签名地址直传；每份快照一个加密索引，列出全部块。同一实例的后续快照只上传前一份快照没有的块，快照耗时与新增存储取决于变化量；每份索引都是完整的，删除任意一份快照不影响其他快照，不再被引用的 pack 由控制面回收。块 ID 是以实例密钥计算的 HMAC，控制面与对象存储方只看到 pack 名与大小。不做跨实例去重。v1（整体打包）的快照仍可恢复。
- **快照内容**：实例持久卷，即 `/home/agent` 与 `/workspace`，包括 Workspace 文件、T3 home（线程事件日志、检查点相关的隐藏 Git 引用、Runtime 设置）、Agent CLI 的会话记录。**不包含**密钥（位于 tmpfs，重建后重新注入）和 Agent Package（重建时重新安装）。
- **一致性**：运行中的实例先排空（R6）并停止，再打包；完成后恢复到快照前的状态（快照前为 `Failed` 时回到 `Stopped`，与 5.2 状态图一致）。
- **快照类型**：

| 类型 | 触发 | 优先级 |
| --- | --- | --- |
| 手动快照 | 成员、项目管理员或租户管理员手动创建 | P0 |
| 重建前快照 | `:rebuild` 前自动创建 | P0 |
| 回收前快照 | 长期未用回收前（5.3.4） | P1（随回收功能交付） |
| 定时快照 | 按策略定期创建（例如每日一次、保留 7 份），在生命周期策略中配置 | P1 |

- **重建（`:rebuild`）**：先保护完整恢复来源，再替换计算资源，按当前规格、Runtime 版本、Agent 版本恢复数据。支持独立持久卷的目标应保留原卷；确需替换持久卷时，删除或覆盖前必须持久化保护可用的恢复快照及重建前备份。适用场景：实例环境损坏、更换机器或执行目标（只能选择所属项目可用的机器）、所在节点故障（`Unavailable`）。
- **数据保护硬约束**：计算资源和持久数据的生命周期独立。普通启动、失败调和、快照准备不得创建空卷冒充原数据，也不得删除唯一完整副本。不能确认数据安全时，保留资源并失败，不能用破坏数据换取“启动成功”。
- **重复恢复**：恢复来源和重建前备份的保护必须持久化，覆盖控制面重启、操作失败、重试、保留期到期、手动删除及自动 GC。再次重建沿用原恢复来源，不对部分恢复结果制作新备份；数据恢复成功前，禁止用普通启动、重试或回收绕过恢复。相关快照密文、索引、pack、解密密钥及关联记录必须一起保留。
- **恢复环境升级**：旧 Runtime 不具备完整校验后替换数据的能力时，恢复应失败并保留来源；允许在受保护的重建重试中显式选择平台已发布的新 Runtime 版本，继续恢复同一来源，不能要求先解除数据保护才能升级恢复环境。恢复完成须经能力与结果校验，并完成文件和目录落盘后才允许启动。
- **恢复范围**：默认重建及选择历史快照的重建，都必须先保护当前完整数据。原数据可读取时不允许跳过重建前快照；只有继续已有受保护恢复、或原资源不可达而无法打包时才允许跳过。原资源不可达时保留原资源，从明确选择的快照恢复属于时间点恢复。历史快照只包含其生成时的数据，不得把恢复到旧快照描述为保留了之后的写入。底层介质永久损毁后的恢复能力取决于持久存储冗余、独立备份及其恢复点；单份本地卷或周期快照不能承诺任意硬件灾难下最近写入零损失。
- **从快照新建实例**（P1）：在同一项目内基于某个快照克隆出一个新实例。
- **配额**：快照占用的存储计入租户、项目、成员的存储配额，按实例去重后的实际字节计算；快照详情同时展示本次新增字节与引用总量。
- **验收**：重建后线程列表与历史、检查点回滚、Workspace 文件、Agent CLI 会话恢复（如 `claude --resume`）全部可用；回收归档后在保留期内恢复（P1），同样满足以上要求。必须覆盖快照准备、计算资源删除、创建、下载、解密解包各阶段的断网、进程重启、重复请求及连续多次失败；最终比较文件内容，实际执行检查点回滚与 CLI 续聊。只验证文件数量、引用数量或实例启动，不视为完整恢复验收。

---

## 6. 后端控制面需求（Control Plane Server）

### 6.1 模块清单

| 模块 | 职责 | 优先级 |
| --- | --- | --- |
| 认证（AuthN） | 本地账号、OIDC、访问令牌/刷新令牌；个人 API Token 与服务账号（P1） | P0 |
| 授权（AuthZ） | RBAC、资源归属校验、租户隔离 | P0 |
| 租户与成员 | 租户、成员、邀请、角色、停用；用户可属于多个租户 | P0 |
| 项目 | 项目 CRUD 与归档、项目成员分配、项目级配额 / 策略 / 密钥、机器分配（见 6.8.6、6.8.7） | P0 |
| 租户管理 | 租户生命周期（创建 / 停用 / 恢复 / 删除）、套餐、租户级 SSO 与域名验证、租户品牌 / 语言 / 时区 / 安全策略（见 6.8） | P0（自助注册、多套餐、域名验证、租户删除为 P1） |
| 执行目标管理 | 目标注册、注册令牌、节点、健康、容量、封锁/排空 | P0 |
| 调度器 | 为实例选择目标与节点 | P0 |
| 实例管理 | 实例 CRUD、生命周期操作、异步操作队列 | P0 |
| 生命周期控制器 | 调和循环、空闲检测、休眠、删除宽限；长期未用回收为 P1 | P0 |
| Agent 目录与版本 | Agent 定义、版本、Package、发布通道、灰度 | P0 |
| Runtime 版本 | Runtime 版本、基础镜像、兼容矩阵 | P0 |
| 密钥管理 | 租户 / 项目 / 成员密钥、模型供应商配置、注入绑定 | P0 |
| 配额 | 租户 / 项目 / 成员三级：实例数、CPU、内存、存储上限 | P0 |
| 审计日志 | 所有写操作与敏感读操作 | P0 |
| 通知 | 站内信、邮件（邀请、审批、到期提醒、安全事件等 P0 功能依赖）；Webhook（P1） | P0（Webhook 为 P1） |
| 快照与恢复 | 手动快照、重建前快照、重建与恢复（5.3.7）；回收快照与定时快照为 P1 | P0 |
| 用量统计 | 按 6.9 的计量口径采集与汇总 | P0 采集 / P1 报表与导出 |
| 出站网络策略 | 出站代理、白名单规则与预设、项目级申请审批、拦截记录（8.6.7） | P0 |
| 桌面端发布 | 客户端版本、更新源、通道与最低版本（11.9） | P0 |
| Skill 与 MCP | 租户公用 / 项目自用两级条目、下发方式、成员按实例开关、同步下发、拉黑（9.8） | P0 |
| Agent 插件 | 租户公用插件（租户管理员维护）、项目调整下发方式、成员按实例选择、同步下发、拉黑（9.8） | P0 |
| 模型凭据代换 | 实例内只有占位凭据，模型请求经 Gateway 的凭据代换端点写入真实 Key 后转发；覆盖 Anthropic 与 OpenAI 兼容接口（6.5，D-057） | P0 |
| 模型网关（LLM 代理） | 租户实例默认模型来源（D-123）：在凭据代换之上提供多协议端点（Anthropic / Chat / Responses / Gemini）、云原生上游（Bedrock / Vertex / Azure）、路由组与失败切换、账户池、外部 connector、受控策略与插件沙箱、Token 与费用账本及虚拟 Key（D-077 / D-124a / D-129 / D-133 / D-134 / D-136 / D-137 / D-142） | 已交付（默认开启） |

### 6.2 认证与会话

- **P0** 本地账号：邮箱 + 密码（Argon2id），登录失败限流与锁定，强制首次修改初始密码。
- **P0** OIDC：标准授权码 + PKCE；支持组声明映射到角色。OIDC 分两层：平台级（系统设置，供超级管理员与私有化部署使用）和租户级（每个租户配置自己的 IdP，见 6.8.3）。
- **P0** 登录路由：用户输入邮箱后，按已验证的邮箱域名路由到对应租户的 IdP（域名验证为 P1，P0 由用户选择租户 SSO 入口）；否则走本地账号或平台级 OIDC。
- **P0** 令牌：Access Token（JWT，15 分钟）+ Refresh Token（不透明，30 天，可吊销，轮换）。Web 使用 HttpOnly Secure Cookie；Electron 使用系统钥匙串保存 Refresh Token。
- **P1** 个人 API Token：用户在个人设置中创建，用于 CLI / 脚本以本人身份调用平台 API；可设权限范围（scope）与过期时间，权限不超过本人角色。
- **P1** 服务账号：租户管理员在本租户内创建，用于其他系统通过 SDK 对接平台：
  - 角色取 `tenant_admin`、`project_admin`、`project_member` 之一，可限定到指定项目；再用 scope（如 `instances:read`、`instances:write`、`projects:read`、`egress:write`）进一步收窄。
  - 凭据为 API Key，只在创建时显示一次，可设过期时间、可轮换（新旧 Key 并存一段时间）、可随时吊销。
  - 服务账号**不能**调用 `:connect` 进入实例、不能读取会话内容（成员私有，3.2）；以服务账号身份创建的实例需要指定归属成员。
  - 所有操作写审计，主体类型标记为 `service_account`；请求按服务账号单独限流。
- **P1** MFA（TOTP）。
- 会话管理：用户可查看并注销自己的登录设备。

### 6.3 调度器

**输入**：实例规格（CPU/内存/磁盘/GPU/沙箱等级）、实例所属项目（决定可用机器）、用户指定的目标（可选）、租户 / 项目 / 成员三级配额（6.6）、目标封锁状态、亲和性（如"实例必须在某地域"）。

**规则（P0）**

1. 过滤：目标状态 `Ready`、未封锁、类型支持该规格（如 SSH 目标不支持 L2/L3 沙箱）、节点上报的沙箱运行时覆盖规格要求的 `sandbox_level`（见 8.6）、剩余容量足够。
   - 可见性：只考虑实例所属项目可用的机器，即本租户中"租户共享"的机器，加上指定给该项目的机器（见 6.8.7）；P2 的平台资源池按套餐分配，调度上去时实际沙箱等级取 `max(规格等级, gvisor)`（见 8.6.2）。
2. 打分：默认"最少分配"均衡；可配置"优先打满"（节省成本）。
3. K8s 目标只选到集群级，节点调度交给 K8s；Docker/SSH 目标选到节点。
4. 持久卷与节点绑定：Docker/SSH 实例**固定在首次调度的节点**（卷在本地磁盘）；K8s 取决于 StorageClass（本地卷固定节点，网络存储可漂移）。
5. 节点失联时，固定节点的实例显示 `Unavailable`，不自动迁移（避免数据分叉）；管理员可用 `:rebuild` 从快照重建到其他节点（见 5.3.7）。

### 6.4 异步操作模型

所有生命周期操作都是异步的：

1. API 写入 `operations` 表（`type`、`instance_id`、`requested_by`、`idempotency_key`、`status`），返回 `202 Accepted` + `operation_id`。
2. 同一实例同时只允许一个"变更类"操作；冲突时返回 `409`，或按策略合并（如重复唤醒合并为一个）。
3. 控制器执行，失败按指数退避重试，超过次数置 `Failed` 并记录原因。
4. 前端通过 `GET /operations/{id}` 或 SSE 事件流获取进度。

### 6.5 密钥与模型配置

**密钥类型**：模型供应商 API Key（Anthropic、OpenAI、Gemini、DeepSeek、通义等）、Git 凭据（Token、SSH Key）、通用环境变量、镜像仓库凭据（管理员）、SSH 主机登录凭据（管理员）。

**作用域**：租户级（租户管理员维护，可设为"所有项目可用"或"指定项目可用"）、项目级（项目内成员可用，由租户管理员或项目管理员维护）与成员级（成员自有）。

**注入方式**

- **模型供应商 API Key 默认代换（P0，D-057）**：实例内不出现真实 Key。Runtime Agent 在实例回环地址提供模型端点，适配器把 Agent 的 Base URL 指向它，Key 写为每次启动随机生成的占位值；Runtime Agent 以实例证书经 mTLS 把请求转给 Gateway 的凭据代换端点，由后者写入真实认证头再转发到供应商（支持流式响应与 WebSocket）。代换端点只改写认证头与目标地址，请求与响应正文只流式转发，不记录、不保存、不解析。真实 Key 只在 Gateway 内存中短时缓存，供应商配置变更、解绑或实例停止后立即失效，不需要重启实例。代换方式的供应商域名不需要加入实例的出站白名单。
  - 范围：Claude Code、Codex、OpenCode 及经 Anthropic / OpenAI 兼容接口接入的供应商。Cursor CLI 只能连接 Cursor 自己的服务，继续直接注入并在界面标注；Git 凭据、通用环境变量仍按下一条注入（Git 凭据经 credential helper 临时获取为 P1）。
  - 兼容选项：供应商配置可改为"直接注入"；不能做用户隔离的目标（8.8.3）与平台资源池只允许代换，租户策略可以禁止直接注入。
- 其他密钥（以及选择"直接注入"的模型 Key）在实例启动时由 Runtime Agent 通过隧道向控制面拉取当前绑定的密钥，写入实例内 `tmpfs`（`/run/opengent/secrets`），并按 Agent 需要的格式生成环境变量或配置文件（如 `~/.claude` 下的认证配置、`OPENAI_API_KEY`）。
- 密钥不写入镜像、不写入持久卷。例外：成员在实例内自行执行的 Git 工具登录（如 `gh auth login`）会把凭据写入持久卷，需在文档中告知；Agent CLI 的订阅登录在平台模式下禁止（见下文）。
- 密钥更新后，运行中的实例在下一回合前热加载（P1）；P0 要求重启 Runtime 生效。
- 租户级密钥对成员**可用不可见**（成员在平台界面看不到明文）；但必须告知：实例内的进程能读到注入的密钥，且 T3 Runtime 的 `filesystem:read` 权限可读取服务进程账号能读的任意文件，因此对直接注入的密钥，"可用不可见"只防界面泄露，不防恶意成员。模型 Key 默认代换，真实 Key 不进入实例（见上文）；代换后实例内进程仍能在实例运行期间经本地端点调用模型，但拿不到可在实例之外使用的凭据。
- **实例内的安全边界**（M0 实测）：T3 home 归 `agent` 用户所有，成员在终端中可以用 `t3 auth session issue` 为自己签发含 `access:write` 的会话。因此 T3 自身的权限范围只约束客户端，**对成员本人不构成边界**；实例访问的安全边界是 Gateway 的平台层鉴权（7.3），平台凭据必须放在 `agent` 用户读不到的位置（下一条）。
- **平台自身凭据必须与成员隔离**：Runtime Agent 的隧道证书、与控制面通信的令牌、为成员签发凭据所用的管理会话，存放在 Runtime Agent 专属用户（`og-runtime`）的 `0700` 目录中，`agent` 用户不可读。

**模型列表**（M0 实测）：T3 只内置各 Agent 官方的模型 ID，而租户的模型供应商可能只提供其他模型（例如经兼容接口提供的第三方模型），成员选到供应商不支持的模型时会直接报错。因此：

- 实例可用的模型列表来自绑定到该实例的模型供应商配置（10.2.9 中的"可用模型"），由 Runtime Agent 在启动 T3 前写入 T3 设置文件 `~/.t3/userdata/settings.json` 的 `providerInstances.<driver>.config.customModels`（如 Claude 的 driver 为 `claudeAgent`），同时写入该 Provider 所需的环境变量引用（Base URL 等）。
- 平台模式下，模型选择器只显示供应商提供的模型，隐藏供应商不提供的官方模型。
- 供应商配置或可用模型变更后，按 9.8 的方式同步到运行中的实例，在 Provider 空闲时生效。

**个人订阅账号（Claude / ChatGPT 订阅）**：

- **平台模式（登录了 OpenGent 账号）**：实例内**默认不允许**使用个人订阅账号，模型访问默认使用平台配置的 API Key / 模型网关（租户级、项目级或成员级密钥）；按 D-129，后续支持经平台/租户显式开关放开（修改写审计，条款风险由开启方租户承担）。默认关闭时的执行方式：
  1. Runtime Agent 写入 Runtime 设置时只启用 API Key 认证，并隐藏 T3 中的订阅登录入口；
  2. `/opt/opengent/bin` 下的 Agent 包装脚本拒绝 `claude auth login`、`codex login` 等登录子命令；
  3. Runtime Agent 定期检查 CLI 的订阅凭据文件（如 `~/.claude/.credentials.json`、`~/.codex/auth.json`），发现后删除，写审计，并通知成员与租户管理员。

  成员拥有终端，技术上无法百分之百阻止，因此默认关闭时这项要求定位为"策略 + 检测 + 审计"；当平台/租户显式开启允许个人订阅开关后，上述入口、包装脚本与凭据清理按开关放行。
- **本机第一环境（个人信任域，D-147 / D-148）**：桌面端默认以本机作为第一环境开箱即用，Agent 运行在用户自己的电脑上，可以使用个人订阅账号；数据默认留在本机，用户主动开启上游 T3 Connect 属第三方中继例外（见 11.10）。

### 6.6 配额

| 维度 | 租户级 | 项目级 | 成员级 |
| --- | --- | --- | --- |
| 实例总数 | 是 | 是 | 是（默认 3，按租户统计） |
| 同时运行实例数 | 是 | 是 | 是（默认 2） |
| CPU / 内存总量（按运行中统计） | 是 | 是 | 是 |
| 存储总量（含休眠实例） | 是 | 是 | 是 |
| 可用实例规格 | 是 | 继承租户，可单独限制 | 继承项目 |
| 可用执行目标 | 本租户全部机器 | 租户共享机器 + 指定给本项目的机器（6.8.7） | 继承项目 |

**成员默认值**：每个成员默认最多 3 个实例、2 个同时运行；默认实例规格为 `standard-2c4g`（2 vCPU、4 GiB 内存、20 GiB 磁盘）。新租户初始化时自动写入这些默认值，租户管理员可以在 Admin Web 中修改成员默认配额与默认规格，也可以单独调整某个项目或成员。

三级配额同时生效，任一级超限都会拒绝请求；项目级配额之和可以超过租户级（超卖），实际以租户级为上限。

租户级配额的默认值来自租户绑定的套餐（见 6.8.4），超级管理员可按租户覆盖。

超配额的创建/唤醒请求返回明确错误码与提示（例如"已有 2 个运行中实例，请先休眠一个"）。

### 6.7 审计

- 记录：操作者、角色、来源 IP、User-Agent、时间、资源、动作、参数摘要（去敏）、结果。
- 覆盖：登录/登出、成员与角色变更、执行目标接入/删除、版本发布/拉黑、实例全部生命周期操作、密钥创建/更新/使用（实例拉取）、Break-glass 访问、系统设置变更、租户停用 / 恢复 / 删除与套餐变更、租户 SSO 配置变更、项目创建 / 归档与成员分配、机器分配变更、出站规则变更与审批、超级管理员以租户视图访问、Skill / MCP 的新增、更新、下发方式变更与拉黑、服务账号与 API Token 的创建 / 轮换 / 吊销（审计主体区分用户与服务账号）。
- 保留期默认 180 天，可导出 CSV（P1）、推送 SIEM/Webhook（P2）。
- 审计日志不可通过 API 修改或删除。

### 6.8 租户、项目与用户管理

#### 6.8.1 租户模式

- **多租户 SaaS 为主**：一套平台服务多个租户。所有租户作用域的资源带 `tenant_id`，应用层按请求上下文注入，PostgreSQL 行级安全（RLS）兜底；超级管理员的跨租户操作单独审计。
- **单租户私有化部署**是租户数为 1 的特例：开启 `single_tenant_mode` 后隐藏租户切换与自助注册，首个租户在初始化时自动创建。
- **层级**：平台 → 租户 → 项目 → 实例。超级管理员管理全部租户及其下所有项目；租户管理员管理本租户内的项目、用户与机器；项目成员在所属项目中使用实例。
- **平台级资源**（不属于任何租户）：Agent 目录与平台推荐版本、Runtime 版本、套餐定义、系统设置，以及 P2 的平台资源池。租户在平台推荐版本之上选择自己的默认通道或固定版本（9.5）。

#### 6.8.2 租户生命周期

| 操作 | 说明 | 优先级 |
| --- | --- | --- |
| 创建 | 超级管理员创建，并指定首个租户管理员；用户自助注册创建（可配置是否需要邮箱验证与平台审批） | P0 / 自助注册 P1 |
| 停用 | 超级管理员停用（例如违规、到期）：成员无法进入该租户，实例全部转 `Stopped`，回收计时暂停；写审计 | P0 |
| 恢复 | 恢复正常；实例保持 `Stopped`，由成员手动启动 | P0 |
| 删除 | 进入固定 30 天租户删除宽限期；普通成员不能进入，租户管理员与超级管理员可在宽限期内撤销；到期后删除实例、快照、密钥等全部租户数据，审计日志按其保留期单独保留 | P1 |
| 数据导出 | 租户管理员导出成员列表、实例元数据、审计日志；Workspace 由成员自行下载（C8） | P1 |

#### 6.8.3 用户、SSO 与邀请

- 用户管理由租户管理员负责：邀请用户加入本租户、设置租户角色、停用、分配到项目（一个用户可属于多个项目）。超级管理员可以管理任一租户的用户。
- 加入租户但未分配到任何项目的用户可以登录，但不能创建实例；客户端提示联系租户管理员。
- 一个用户可属于多个租户，角色按租户独立。登录后进入最近使用的租户；Admin Web 与用户客户端都提供租户切换。实例只归属一个租户，客户端按当前租户展示实例列表。
- 租户级 OIDC（P0）：租户管理员配置 Issuer、Client ID / Secret、组声明到角色的映射，并可测试连接。
- 邮箱域名验证（P1）：租户通过 DNS TXT 记录验证域名（如 `acme.com`）后，可开启"该域名用户首次 SSO 登录自动加入本租户"与"该域名用户必须使用租户 SSO 登录"。
- 邀请（P0）：邮件邀请链接 7 天有效、只能使用一次；被邀请邮箱已注册时直接加入租户。

#### 6.8.4 套餐（Plan）

- 超级管理员定义套餐：默认配额（6.6）、项目数上限、可用实例规格、功能开关（如租户 SSO、Break-glass、可选的最低沙箱等级范围）；P2 起还包括可用的平台资源池。
- 每个租户绑定一个套餐，超级管理员可对单个租户覆盖配额。
- 本期不做计费与支付，套餐只决定额度与功能。私有化部署内置一个不限额的默认套餐。
- 优先级：至少一个默认套餐及其绑定为 P0；多套餐与自助升级为 P1。

#### 6.8.5 租户级设置

- 品牌：Logo（浅色 / 深色两版）、产品显示名、主色（见 10.4）；未设置时继承平台品牌。
- 默认语言、默认时区：用于通知、邮件、维护窗口（9.5 `scheduled`）与回收提醒的时间计算；成员可在个人设置中覆盖。
- 安全策略：最低沙箱等级、出站网络策略（8.6.7）、Break-glass 审批方式（7.3）、是否允许成员自行添加 Skill / MCP / Agent 插件（9.8）。

#### 6.8.6 项目

- 由租户管理员创建；超级管理员可在任一租户中创建和管理项目。字段：名称、slug、描述、项目管理员（一个或多个）。
- 项目成员：从本租户用户中添加；移除成员时按 5.3.5 处理其在该项目中的实例。
- 项目级设置：配额（6.6）、生命周期策略覆盖（5.3.6）、可用实例规格、项目级密钥（6.5）、默认 Agent 版本选择（在租户允许范围内）。
- 归档：项目归档后不能新建实例，已有实例转 `Stopped`；归档可恢复。删除项目要求项目内没有实例。
- 租户创建时自动生成一个默认项目（`default`），单租户私有化或小团队可以只用这一个项目。

#### 6.8.7 机器（执行目标）的共享与分配

- SSH / Docker / K8s 机器由租户管理员按第 8 章接入，归属本租户。
- 每台机器（执行目标）有一个可见范围：
  - **租户共享**（默认）：本租户所有项目都可以使用；
  - **指定项目**：只有选中的一个或多个项目可以使用。
- 可见范围随时可以调整：收回某个项目的使用权后，该项目中已在这台机器上的实例继续运行，但不能在这台机器上新建实例；租户管理员可以选择把它们迁走（用 `:rebuild` 重建到其他机器，见 5.3.7）或删除。
- 同一租户不同项目的实例可能落在同一台机器上，隔离依靠实例间网络隔离与沙箱等级（8.6）。租户可以设定最低沙箱等级；项目之间互不信任时（例如外包项目），建议给该项目指定专用机器，或使用 `gvisor`。
- 跨租户共享机器（平台资源池）为 P2，由超级管理员接入，强制最低沙箱等级 `gvisor`（8.6.2）。

### 6.9 用量计量口径（P0 采集，P1 报表）

本期不做计费，但计量口径按"可以直接接入计费"来设计，避免以后重新采集：

| 指标 | 单位 | 来源 |
| --- | --- | --- |
| `instance_running_seconds` | 秒 | 实例状态变化事件累计 |
| `vcpu_seconds` / `memory_gib_seconds` | vCPU·秒 / GiB·秒 | 运行时长 × 实例规格 |
| `storage_gib_hours` | GiB·小时 | Node Agent / Operator 每小时上报卷用量 |
| `snapshot_storage_gib_hours` | GiB·小时 | 对象存储清单统计 |
| `wake_count` | 次 | 唤醒操作完成 |
| `llm_tokens`（P2） | token | 模型网关从响应 `usage` 中读取（只读白名单字段，D-076）；请求级账本先记录请求数、失败与耗时 |

- 维度：租户、项目、成员、实例、执行目标（区分租户机器与 P2 平台资源池）、实例规格、沙箱等级。
- 粒度：按小时汇总写入 `usage_records`；原始事件保留 30 天，小时汇总保留 13 个月。
- 平台资源池（P2）上的用量单独标记，作为将来向租户计费的依据。

---

## 7. Gateway 需求

### 7.1 职责

1. **统一入口**：TLS 终止（或置于 Ingress/LB 之后）、静态资源（Admin Web、用户 Web）分发、`/api/v1` 转发到控制面。
2. **实例访问代理**：每个实例一个子域名。平台鉴权 → 授权（实例所有者）→ 路由解析 → 经隧道把请求原样转发到实例内 T3 Runtime。
3. **按需唤醒**：访问休眠实例时触发唤醒并返回进度。
4. **WebSocket 长连接代理**：双向透传、心跳、背压、连接数统计。
5. **活跃度采集**：连接数、最后访问时间上报控制面。
6. **隧道汇聚（Tunnel Hub）**：接收 Operator / Node Agent 的出站长连接。

开发服务器预览主要通过 T3 Runtime 的"环境内浏览器标签页"完成（标签页运行在实例内，`localhost` 指向实例），因此端口预览降为 P2。

### 7.2 路由规则

下文中的 `{instanceId}.env.{domain}` 表示实例域名 `{instanceId}.{env_domain}`。`env_domain` 默认为 `env.{domain}`，SaaS 部署必须使用独立的可注册域名，见 7.7。

| 路径 / 主机 | 目标 | 说明 |
| --- | --- | --- |
| `https://{domain}/` | 用户 Web 静态资源 | T3 Code Web 改造版 |
| `https://{domain}/admin/` | Admin Web 静态资源 | |
| `https://{domain}/api/v1/*` | 控制面 | 平台 API |
| `https://{instanceId}.env.{domain}/*` | 实例内 T3 Runtime（全部路径，含 HTTP RPC、WebSocket、签名资源 URL、环境描述符） | 不改写路径；透传 `Host`；设置 `X-Forwarded-Proto: https`、`X-Forwarded-For` |
| `https://{instanceId}.env.{domain}/mcp` | T3 Runtime 的 MCP 端点 | 默认拒绝；租户策略开启后放行（P2） |
| `https://{port}-{instanceId}.preview.{domain}/` | 实例内 `127.0.0.1:{port}` | P2 端口预览 |
| `wss://{domain}/tunnel` | Tunnel Hub | 仅接受 mTLS 客户端证书 |

**为什么用子域名而不是路径前缀**：T3 Runtime 把每个连接视为一个独立的环境地址，并根据请求的 `Host` 和 `X-Forwarded-Proto` 生成鉴权相关的签发方与资源地址。用路径前缀需要改写 Runtime 的大量 URL 生成逻辑；子域名则零改写。代价是需要泛域名 DNS 与证书（`*.env.{domain}`）。

### 7.3 鉴权：平台身份 + Runtime 会话两层

实例访问需同时通过两层校验：

| 层 | 谁校验 | 凭据 | 作用 |
| --- | --- | --- | --- |
| 平台层 | Gateway | 平台 Access Token | 确认"这个人是这个实例的所有者（或持有 Break-glass 授权）"，实例未被停用 |
| Runtime 层 | T3 Runtime | T3 会话凭据（Bearer / DPoP / Cookie，带权限范围） | 确认"这个凭据有权调用这个 RPC" |

**平台层凭据的携带方式**（由客户端的 OpenGent 线路统一处理）：

1. 普通 HTTP 请求：请求头 `X-OpenGent-Authorization: Bearer {平台 Access Token}`。T3 自己的凭据仍放在 `Authorization` 头，两者互不干扰。
2. WebSocket 升级请求（浏览器无法设置自定义头）：查询参数 `og_ticket={一次性票据}`。票据通过 `POST /api/v1/instances/{id}/gateway-tickets` 获取，60 秒有效，只能使用一次。
3. 无法附加头的资源请求（如 `<img>` 加载签名资源 URL）：Gateway Cookie `og_gw`（host-only，即不设置 `Domain` 属性，只对当前实例子域名有效；`HttpOnly`、`Secure`、`SameSite=None`；Cookie 值绑定 instance_id，Gateway 校验其与请求 Host 一致，见 7.7），由客户端登录后访问 `https://{instanceId}.env.{domain}/_og/session` 建立，15 分钟有效并自动续期。
4. 跨域：用户 Web（`{domain}`）与桌面端（自定义协议源）访问实例子域名属于跨域请求。Gateway 自行处理 `OPTIONS` 预检，对白名单源返回允许的方法与头（含 `X-OpenGent-Authorization`、`Range` 等 T3 Runtime 所需请求头，见 D-152），改写 `Access-Control-Allow-Origin` 为精确白名单源并透传 T3 Runtime 的 `Access-Control-Expose-Headers`（含 `etag`、`content-range`）等响应暴露头。

**Runtime 层凭据的签发（P0：平台代签）**：

1. 客户端调用 `POST /api/v1/instances/{id}:connect`。
2. 控制面校验归属与实例状态，经隧道请求 Runtime Agent 签发。
3. Runtime Agent 请求实例内的 `og-init`（容器内以 root 运行的极小 init 进程）以 `agent` 身份执行 `t3 auth pairing create --scopes …`，按租户策略生成一次性配对凭据；该命令直接读写 T3 home 的数据库，不需要管理会话。`og-init` 只经 `og-runtime` 才能访问的本地套接字，开放"签发固定权限的配对凭据"与"吊销会话"两个操作。成员默认权限范围为 T3 的 `AuthStandardClientScopes` 去掉 `relay:read`，即 `orchestration:read`、`orchestration:operate`、`settings:write`、`providers:manage`、`environment:maintain`、`preview:operate`、`diagnostics:read`、`terminal:read`、`terminal:operate`、`source-control:write`、`filesystem:read`、`filesystem:write`；**不含** `access:*` 与 `relay:*`（成员不需要自行配对其他设备，其他设备也走平台登录）。
4. 控制面把配对凭据与环境地址返回客户端；客户端经 Gateway 向 T3 Runtime 兑换为自己的会话凭据（Bearer 或 DPoP），并把该实例保存为一个环境。配对凭据只在响应体中出现，不写日志。配对凭据一经兑换即失效，即使客户端没有收到兑换响应（例如网络中断）；客户端兑换失败时应重新调用 `:connect` 获取新凭据。
5. 吊销：成员被停用、被移出项目、项目归档、实例转移所有权或删除时，Gateway 立即拒绝平台层访问；控制面同时经 Runtime Agent 吊销该实例中对应的 T3 会话。

**P1：受信签发方**。在 T3 Runtime 私有镜像中增加"受信签发方"配置：Runtime 接受由平台私钥签名的短期令牌，通过 OAuth Token Exchange 直接换取 T3 会话，省掉配对步骤。T3 已采用 Token Exchange 的语义，改动范围集中在 `apps/server/src/auth`。

**Break-glass（P1）**：审批方式是租户级设置，默认"仅通知"：管理员填写原因后立即获得访问权，同时通知实例所有者。租户管理员可以改为"需所有者审批"：所有者在站内信或客户端中批准，超时未批准自动拒绝。该设置每次修改都要通知本租户全体成员（站内信 + 邮件）并写审计。获得授权后，控制面为其签发仅含 `orchestration:read`（可选 `filesystem:read`）的限时 T3 会话，到期自动吊销，全程审计。

### 7.4 唤醒交互协议（D-141 修订）

T3 的 WebSocket 承载的是 RPC 协议，Gateway 不能在其中插入自定义帧。因此唤醒与不可用状态统一在连接建立之前返回：

- **休眠态被动入口（D-141）**：普通 Gateway 实例子域名请求（如客户端后台重连）及 `:connect?wake=false` 命中 `Hibernated` 实例时返回 `409 INSTANCE_UNAVAILABLE`（`details.state = "hibernated"`），**不触发唤醒**；客户端停止自动重连退避，保持休眠态或展示本机缓存。
- **唤醒进行中（显式进入 / `:wake` / 端口预览 / 个人 `write` Token `/mcp` 触发后）**：返回 `503`，`Retry-After: 3`，Body：
  ```json
  { "code": "INSTANCE_WAKING", "instance_id": "ins_xxx", "state": "Waking", "progress": 40, "message": "正在启动 Runtime" }
  ```
- 客户端的 OpenGent 线路识别 `INSTANCE_WAKING`，把连接状态显示为"唤醒中"，同时订阅平台事件流 `GET /api/v1/events/stream`（含 `Operation.phase`）获取进度；就绪后立即重连，而不是等待退避计时器。
- 唤醒失败：返回 `INSTANCE_WAKE_FAILED` 与原因（配额不足、节点离线、镜像拉取失败等）。
- `Stopped` 实例不自动唤醒，返回 `INSTANCE_STOPPED`。

### 7.5 隧道协议

- 传输：HTTP/2 gRPC 双向流，客户端证书 mTLS；证书由注册流程签发，30 天有效，自动轮换。
- 多路复用：一条隧道承载控制消息（指令/状态）与多条数据流（HTTP 请求、WS 连接、浏览器标签页视频流、端口预览）。统一使用 gRPC 双向流实现，平台内部 RPC 走 mTLS；不再保留 yamux 作为实现分支（D-015）。
- 多 Gateway 副本：隧道连接到任意副本；Redis 记录 `target_id/node_id → gateway_pod`；请求落到非持有隧道的副本时，内部转发到持有副本。
- 断线：Node Agent 指数退避重连；控制面在 `node_offline_grace`（默认 2 分钟）后将节点置为 `NotReady`，期间实例保持原状态，不触发重建。

### 7.6 其他要求

| 项 | 要求 | 优先级 |
| --- | --- | --- |
| 限流 | 每用户、每实例请求速率与并发 WS 上限（默认每实例 20 条 WS） | P0 |
| 上传 | 单文件上限默认 200MB，可配置；支持断点续传（P2） | P0 |
| 超时 | HTTP 默认 300 秒；WS 空闲 120 秒心跳，无心跳 60 秒断开 | P0 |
| 访问日志 | 结构化日志：用户、实例、路径（不含查询中的敏感值）、状态码、耗时、字节 | P0 |
| 指标 | QPS、延迟、WS 连接数、唤醒次数与耗时、隧道状态 | P0 |
| 安全头 | CSP、HSTS、X-Frame-Options；平台会话 Cookie 使用 `__Host-` 前缀（只属于 `{domain}`，子域名无法覆盖），不下发到实例域名与预览域名；详见 7.7 | P0 |
| 证书 | 实例域名的泛域名证书 `*.{env_domain}`（ACME DNS-01 或自备证书） | P0 |
| 头部透传 | 不改写 `Host`；覆盖设置 `X-Forwarded-Proto`、`X-Forwarded-For`；转发前移除 `X-OpenGent-Authorization`、`og_ticket` 与 `og_gw`，Runtime 看不到平台凭据 | P0 |
| 高可用 | 无状态，水平扩展，至少 2 副本 | P0（Helm） |

### 7.7 实例域名与 Cookie 隔离（P0）

**威胁**：成员可以在自己的实例里运行任意代码。如果 Runtime 以内联方式返回成员生成的内容（HTML、SVG 等），这些内容就会以 `ins_a.{env_domain}` 的身份在浏览器中执行。当所有实例与平台共用同一个可注册域名时，可能出现：

1. **跨实例请求伪造**：攻击页面向 `ins_b.{env_domain}` 发请求，浏览器视为同站请求，会自动附带受害者对该实例的 Cookie。
2. **Cookie 覆盖（cookie tossing）**：攻击页面写入 `Domain=.{env_domain}` 或 `Domain={domain}` 的同名 Cookie，干扰其他实例或平台的会话。

**要求**

| 项 | 要求 | 优先级 |
| --- | --- | --- |
| 独立实例域名 | 配置项 `env_domain`。SaaS 部署必须使用与平台 `{domain}` 不同的可注册域名（例如平台 `opengent.example.com`，实例 `*.opengent-env.example.net`），使实例与平台跨站；私有化部署允许使用 `env.{domain}`，系统设置页标注风险。**责任方**：SaaS 部署由 OpenGent 平台运营方注册并管理该域名（含 DNS 泛解析与泛域名证书），租户和成员不需要做任何操作；私有化部署由部署方（客户 IT）提供域名、DNS 与证书 | P0 |
| 实例之间 | 实例之间仍同属 `env_domain`，因此不依赖浏览器的同站判定：`og_gw` 为 host-only Cookie 并绑定 instance_id；Gateway 拒绝 Cookie 与 Host 不匹配的请求；状态变更请求（非 GET / HEAD / OPTIONS）必须携带 `X-OpenGent-Authorization` 头或 `og_ticket`，只有 Cookie 时只允许读取资源 | P0 |
| 平台 Cookie | 使用 `__Host-` 前缀（必须 Secure、`Path=/`、不带 Domain），子域名无法覆盖 | P0 |
| 用户内容返回方式 | Runtime 返回 Workspace 文件、附件等用户内容时默认带 `Content-Disposition: attachment`；需要内联预览的类型（图片、PDF）加 `Content-Security-Policy: sandbox` 与 `X-Content-Type-Options: nosniff`；不内联返回 HTML / SVG。Gateway 对实例响应兜底补齐这些头 | P0 |
| T3 会话凭据 | 客户端优先使用 Bearer / DPoP 形式的 T3 会话，不使用 Cookie 形式，避免浏览器自动附带 | P0 |
| 验证 | M0 确认 T3 Runtime 返回用户内容与签名资源 URL 的方式、T3 自身 Cookie 的属性；安全测试覆盖跨实例 CSRF 与 Cookie 覆盖用例 | M0 |

---

## 8. 执行目标接入

三种目标类型都要同时支持**裸金属**与 **VPS** 两种部署形态，形态由节点自动探测并上报，影响可用的沙箱等级与安装预检结论：

| 目标类型 | 裸金属 | VPS（KVM 型虚拟机） | VPS（容器型，OpenVZ/LXC） |
| --- | --- | --- | --- |
| SSH | 支持（L1 弱化） | 支持（L1 弱化） | 支持但进一步受限（无独立 systemd/cgroup 时降级为仅进程隔离，不推荐） |
| Docker | 支持（L1/L2/L3） | 支持（L1/L2；L3 需嵌套虚拟化） | 不支持（无法运行 Docker 与沙箱，预检拦截，引导改用 SSH 模式） |
| Kubernetes | 支持（L1/L2/L3，自建集群） | 支持（L1/L2；托管集群能否装 runsc/Kata 取决于云厂商） | 不支持 |

形态探测在 Node Agent / Operator 安装预检时完成（`systemd-detect-virt`、`/dev/kvm`、内核版本、cgroup 版本），作为节点能力的一部分上报，调度与 Admin Web 展示都以此为准（见 8.6、8.7）。除自有基础设施外，还可以接入第三方沙箱平台（OpenSandbox、E2B、CubeSandbox 等）作为补充，见 8.8。

### 8.1 统一 Provider 接口

Provider 是执行目标之上**唯一**的抽象边界：控制面、Gateway、生命周期控制器只面向 Provider 编程。接入新平台时不得绕过 Provider 把平台特性泄漏到上层；平台做不到的能力通过 `Capabilities` 声明缺失，由上层降级处理。接口定义与 `Capabilities` 字段说明见 [arch-provider.md](../runtime/arch-provider.md)（历史方案归档于 [archive/plan-execution-runtime.md](../archive/plan-execution-runtime.md)）。

Provider 的实现分两个家族（P0，M2 落地）：

- **节点型**：Docker、SSH 与 K8s 模式 A。控制面经隧道向 Node Agent / Operator 下发期望状态，实例经节点隧道访问。
- **API 型**：K8s 模式 B 与沙箱平台驱动。控制面直接调用 API Server 或平台 API；沙箱平台上没有节点，实例由 Runtime Agent 主动建立隧道（8.8.3）。

所有实现共用一套一致性测试（创建、就绪、访问、停止 / 启动后数据完整、快照、恢复、删除），能力声明为不支持的条目必须显式跳过。生命周期控制器、调度器、Gateway 与 Admin Web 只读取 `Capabilities`，不按目标类型写分支。

### 8.2 实例内部布局（三种目标一致）

三种目标的实例内部布局一致：持久数据只有 `/home/agent`（含 T3 home `/home/agent/.t3`）与 `/workspace`；注入的密钥在 tmpfs；Runtime Agent 以独立用户 `og-runtime` 运行，T3 Runtime 及其拉起的 Agent CLI、终端、无头 Chrome 以 `agent` 用户运行，`agent` 用户读不到平台凭据；T3 Runtime 只监听 `127.0.0.1`，入站流量由同一容器内的 Runtime Agent 经 mTLS 转发端口转入（8.6.4）；容器内另有以 root 运行的极小 init 进程 `og-init`，负责启动上述进程并代签配对凭据（7.3）；T3 Connect、Tailscale、配对链接等对外暴露功能在私有镜像中关闭。目录、用户与端口明细见 [arch-platform.md](../runtime/arch-platform.md)（历史初版见 [archive/plan-execution-runtime.md](../archive/plan-execution-runtime.md)）。

### 8.3 Kubernetes 目标

支持标准 Kubernetes 与 **K3s**（P0）。K3s 视为 Kubernetes 发行版，接入流程完全相同（8.3.1 的两种模式都适用），平台在接入时识别发行版类型。K3s 的差异与要求：

- 版本：K3s 1.27+；常见形态是单节点 VPS 或小型裸金属集群，验收覆盖"4C8G 单节点 K3s"。
- 存储：默认 StorageClass `local-path` 是本地卷，实例固定在首次调度的节点（同 6.3 规则 4）；需要实例跨节点漂移时推荐 Longhorn。
- 网络：使用 K3s 内置的网络策略控制器实现 NetworkPolicy；内置的 Traefik 不影响实例访问（实例只经隧道访问，不创建 Ingress）。
- 沙箱：gVisor / Kata 需要修改 K3s 的 containerd 配置模板并注册 RuntimeClass，目标详情页给出 K3s 专用的安装指引。

#### 8.3.1 接入方式

**模式 A（默认，P0）：Operator + 出站隧道**

1. 管理员在 Admin Web 新建 K8s 目标，填写名称、地域标签、默认 StorageClass、命名空间策略。
2. 平台生成一次性注册令牌（24 小时有效）与 Helm 安装命令：
   ```bash
   helm install opengent-operator oci://{registry}/opengent-operator \
     -n opengent-system --create-namespace \
     --set controlPlane.url=https://{domain} \
     --set registration.token={token}
   ```
3. Operator 启动后用令牌换取 mTLS 证书，建立隧道，上报集群版本、节点、StorageClass、RuntimeClass、容量。
4. 目标状态变为 `Ready`。

**模式 B（P0）：K8s API 直连**

适用于平台能访问集群 API Server、又不想手动在集群里执行安装命令的场景。平台以一个权限受限的 ServiceAccount 身份，远程调用 K8s API 管理资源。

1. 管理员在接入向导中选择"API 直连"，凭据支持两种填写方式：
   - 上传或粘贴 **kubeconfig**；
   - 分别填写 **API Server 地址 + CA 证书 + ServiceAccount Token**（可以勾选"跳过 TLS 校验"，但只在平台以开发模式运行时可用；生产模式下服务端拒绝保存跳过 TLS 校验的凭据，kubeconfig 中的 `insecure-skip-tls-verify` 同样拒绝）。
2. 平台提供最小权限 RBAC 清单（Namespace、ClusterRole、ServiceAccount、Token Secret），管理员可以一键复制后在集群中执行，再把生成的凭据填回来。
3. 平台校验凭据：连通性、K8s 版本、所需权限是否齐全（逐项列出缺失的权限）、StorageClass 与 RuntimeClass 列表。
4. 校验通过后，平台通过 K8s API **自动部署**集群内需要的组件：隧道组件（同样主动向平台建立出站 mTLS 连接，让 Gateway 能访问实例端口）与出站代理 DaemonSet（8.6.7）。管理员不需要手动安装；组件升级同样由平台完成。
5. 实例的调和逻辑（与模式 A 中 Operator 相同的 CRD 与控制器逻辑）运行在控制面，通过 API 直接操作集群资源。

凭据要求：

- 凭据作为平台密钥信封加密存储（6.5），只写不读，界面只显示 API Server 地址与 Token 末 4 位。
- 平台定期检查凭据有效性；Token 即将过期或权限被收回时，目标状态变为 `NotReady` 并通知租户管理员，已运行的实例不受影响。
- 支持在线更换凭据（轮换），更换前先校验新凭据。

两种模式对比：

| | 模式 A：Operator + 出站隧道 | 模式 B：K8s API 直连 |
| --- | --- | --- |
| 管理员操作 | 在集群中执行一条 `helm install` | 填写 kubeconfig 或 API Server 地址 + Token |
| 网络要求 | 集群能出站访问平台即可，适合内网、NAT、VPS | 平台必须能访问集群 API Server |
| 调和逻辑运行位置 | 集群内的 Operator | 平台控制面 |
| 集群内组件 | Operator（含隧道）、出站代理 | 隧道组件、出站代理，均由平台自动部署 |
| 平台是否持有集群凭据 | 否（只有 mTLS 证书） | 是（受限 ServiceAccount） |

两种模式在实例行为、沙箱等级、出站策略上完全一致；同一个集群只能选择一种模式接入。

**同集群模式（P0）**：平台本身部署在 K8s 时，可勾选"使用当前集群作为执行目标"，Helm 一并安装 Operator。

#### 8.3.2 资源映射

Operator 为每个实例生成的 K8s 资源（CRD、命名空间、StatefulSet、PVC、NetworkPolicy 等）见 [arch-k8s.md](../runtime/arch-k8s.md)。

Pod 规范要求：容器内进程以非 root 用户运行（唯一例外是实例 init 进程 og-init：它以 root 启动，只保留 SETUID / SETGID 两项 capability，用于以 og-runtime 与 agent 身份启动进程，见 7.3；因此 Pod 不设置 `runAsNonRoot`，命名空间的 Pod Security 等级为 baseline，D-050）、`readOnlyRootFilesystem`（可写目录用 emptyDir/PVC）、`allowPrivilegeEscalation: false`、`capabilities.drop: [ALL]`（之后只为 og-init 加回 SETUID / SETGID）、`seccompProfile: RuntimeDefault`；`runtimeClassName` 按实例规格的沙箱等级映射（见 8.6.3）；支持 `nodeSelector`、`tolerations`、`imagePullSecrets`、节点 Agent Package 缓存（hostPath 或共享 PVC，P1）。

无头 Chrome（T3 固定版本的 chrome-headless-shell）的沙箱依赖用户命名空间。M0 实测结论（`research-t3code-poc.md` 4.5）：L1（Docker 默认 seccomp）下 Chrome 沙箱无法启动，**默认设置 `T3CODE_SERVER_BROWSER_SANDBOX=0`**，依赖容器自身隔离；L2（gVisor）下 Chrome 沙箱可以正常运行，**保留 Chrome 沙箱**。基础镜像预装 Chrome 依赖库与固定版本的 chrome-headless-shell（见 9.6）。不采用定制 seccomp 放开用户命名空间（会扩大宿主内核攻击面）。

#### 8.3.3 验收标准

- 在 K8s 1.27+ 上通过 Helm 安装 Operator 后 2 分钟内目标 `Ready`。
- 模式 B：填入 kubeconfig 或 API Server 地址 + Token 后，权限校验结果逐项可见；通过后 2 分钟内集群内组件部署完成、目标 `Ready`。
- 模式 B：吊销 ServiceAccount Token 后，目标在 5 分钟内变为 `NotReady` 并通知租户管理员，已运行的实例不受影响。
- 创建实例后 PVC、StatefulSet、Service、NetworkPolicy 正确生成；删除实例后资源完全清理（宽限期后）。
- 休眠后 Pod 被删除、PVC 保留；唤醒后会话历史与 Workspace 文件完整。
- 隧道断开 5 分钟内恢复后，状态自动对齐，无重复创建。

### 8.4 Docker Host 目标

#### 8.4.1 接入方式（P0）

1. 管理员新建 Docker 目标，运行 API 返回的完整安装命令。命令使用 HTTPS 下载脚本，包含注册、隧道地址与 CA 指纹；注册令牌由 shell 内置命令写入权限为 `0600` 的临时文件，通过 `--token-file` 传入并在退出时清理，不作为子进程命令行参数。
2. 脚本检查 Docker Engine ≥ 28（API ≥ 1.48）、cgroup v2、磁盘空间；探测部署形态（裸金属 / KVM 型 VPS / 容器型 VPS），容器型 VPS（OpenVZ/LXC）拒绝安装并提示改用 SSH 模式；检测 `/dev/kvm` 与 runsc/Kata 可用性并随注册上报；以 systemd 服务（或容器）方式安装 `opengent-node`。
3. Node Agent 注册、建隧道、上报 CPU/内存/磁盘/Docker 信息。
4. 一个 Docker 目标可包含多台主机（每台主机一个 Node）。

**备选（P2）**：通过 SSH 远程执行安装脚本（平台持有临时 SSH 凭据，安装后立即丢弃）。

#### 8.4.2 资源映射

Docker 网络、卷、容器的命名与标签见 [arch-provider.md](../runtime/arch-provider.md)（历史初版见 [archive/plan-execution-runtime.md](../archive/plan-execution-runtime.md)）。

容器参数：`--cpus`、`--memory`、`--pids-limit`、`--security-opt no-new-privileges`、`--cap-drop ALL`、`--read-only` + tmpfs、非 root 用户；推荐开启 userns-remap；`--runtime` 按实例规格的沙箱等级选择（`runc` / `runsc` / Kata，见 8.6.3）。磁盘配额：使用 overlay2 + xfs 项目配额时设置 `--storage-opt size`；否则由 Node Agent 定期统计用量并告警。

#### 8.4.3 验收标准

- 一台 4C8G 主机上可稳定运行至少 4 个 1C2G 实例。
- Node Agent 重启不影响运行中的实例；重启后自动对账（以容器标签为准，清理孤儿资源需管理员确认）。
- Node Agent 不使用 `docker cp` 向运行中的实例写入文件（gVisor 下沙箱内不可见，M0 实测）；实例所需文件打进镜像，或经挂载卷 / 隧道传递。
- 主机重启后，状态为 Running 的实例自动恢复运行。

### 8.5 SSH Host 目标（Linux 裸金属 / VPS）

#### 8.5.1 适用场景

主机没有或不允许使用 Docker，包括容器型 VPS（OpenVZ/LXC）这类装不了 Docker 的主机。如果主机已安装 Docker/Podman，Admin Web 应提示"建议使用 Docker 模式以获得更好隔离"。

#### 8.5.2 接入方式（P1）

1. 管理员新建 SSH 目标并添加主机：地址、端口、用户、认证（私钥/密码，需 sudo 权限）。
2. 平台通过 SSH 执行预检（发行版、systemd、cgroup v2、磁盘、架构 x86_64/arm64、部署形态），然后安装 `opengent-node`（`--mode ssh`）。
3. 安装完成后平台**删除保存的 SSH 凭据**（默认），后续全部通过隧道通信；管理员可选择保留凭据用于重装/升级。
4. 也支持管理员手动执行安装脚本（无需向平台提供 SSH 凭据）。

#### 8.5.3 实例实现

每个实例对应一个独立 Linux 用户与 systemd 单元，用 systemd cgroup 与沙箱选项做资源限制和文件系统隔离，实现明细见 [ops-ssh-target.md](../runtime/ops-ssh-target.md)。

**安全等级标注**：SSH 目标只提供弱化的 L1 隔离（无容器边界，见 8.6.3），Admin Web 需标注为"可信主机"类型，并通过可见范围（6.8.7）限制哪些项目可用；租户设定最低沙箱等级为 `gvisor`/`kata` 时，SSH 目标自动退出调度候选。

#### 8.5.4 验收标准

- 在 Ubuntu 22.04/24.04、Debian 12、Rocky 9 上安装成功。
- 实例用户之间无法读取对方目录。
- 休眠 = 停止 systemd 单元；唤醒恢复会话与文件。

### 8.6 沙箱隔离

#### 8.6.1 目标与威胁模型

实例内运行的是会执行任意命令的 Coding Agent（编译、测试、安装依赖、运行用户代码），且多个成员的实例共享同一批节点。沙箱隔离要防的是：

1. 实例内的进程逃逸到宿主机（内核漏洞利用、容器运行时滥用、特权系统调用）。
2. 实例之间互相访问（网络、宿主机文件系统、其他实例的容器）。
3. 实例内进程读取平台自身的凭据（已由 8.2 的 `og-runtime` 用户隔离与 7.6 的凭据剥离覆盖）。

#### 8.6.2 沙箱等级

沙箱强度分三级，作为实例规格（Instance Class）的 `sandbox_level` 字段，由管理员在规格上定义，成员不能自行降低：

| 等级 | 值 | 技术 | 隔离边界 | 开销 | 适用场景 | 支持目标 | 优先级 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| L1 标准加固 | `standard` | 默认容器运行时 + 加固基线：非 root、`drop ALL` capabilities、seccomp、只读根文件系统、`no-new-privileges`；Docker 目标推荐 userns-remap | 容器（共享宿主内核） | 无额外开销 | 单租户、成员可信、实例处理自有代码 | 全部（SSH 目标为弱化版，见 8.6.3） | P0 |
| L2 用户态内核 | `gvisor` | gVisor（runsc）：K8s 用 RuntimeClass `gvisor`，Docker 用 `--runtime runsc` | 系统调用经用户态内核拦截，宿主内核攻击面大幅缩小 | 中等（系统调用与 IO 变慢，典型 10%–30%；启动多 1–3 秒） | 多成员共享节点、运行不可信代码的默认推荐 | K8s、Docker | K8s / K3s 为 P0（M2）；Docker 为 P1（M5） |
| L3 轻量虚拟机 | `kata` | Kata Containers（轻量 VM，QEMU / Cloud Hypervisor 后端）：K8s 用 RuntimeClass `kata`，Docker/containerd 用 `io.containerd.kata.v2` | 独立内核 + 硬件虚拟化边界 | 较高（每实例额外约 100–200MB 内存，启动多 3–10 秒，节点密度下降） | 高风险场景：处理外部仓库、开放给外部协作者 | K8s、Docker；仅裸金属或开启嵌套虚拟化的 KVM 型 VPS | P2 |

选择策略：

- 租户策略可设定**全租户最低沙箱等级**（例如共享节点集群强制 `gvisor`）；规格上的等级必须 ≥ 租户最低等级。
- 调度时按等级过滤目标与节点（见 6.3）：节点必须上报支持该等级（K8s 存在对应 RuntimeClass、Docker 已安装对应运行时），否则不参与调度。
- SSH 目标不提供 L2/L3，管理界面固定标注"弱隔离"。
- **租户内共享**：租户机器可被本租户多个项目共用（6.8.7），允许 L1；项目之间不互信时由租户提高最低等级或为项目指定专用机器。
- **平台资源池（P2）**：超级管理员接入、供多个租户使用的机器。多个租户的实例可能落在同一节点上，因此**平台资源池强制最低沙箱等级 `gvisor`**，实例实际等级取 `max(规格等级, gvisor)`；SSH 类型目标与只支持 L1 的节点不能加入平台资源池。
- 升降级：修改规格的沙箱等级对存量实例在下次启动时生效（重建 Pod/容器），升级实例规格同理走 `:upgrade` 流程。

#### 8.6.3 各目标实现

**Kubernetes**

- 接入预检时 Operator 上报集群可用的 RuntimeClass 列表；Admin Web 据此提示该目标支持的最高等级。
- Pod 的 `runtimeClassName` 由实例规格的 `sandbox_level` 映射：`standard` → 不设置（集群默认）；`gvisor` → `gvisor`；`kata` → `kata`。
- 建议部署形态：为 L2/L3 工作负载准备带标签与污点的专用节点池（如 `opengent.io/sandbox=gvisor:NoSchedule`），实例规格可带 `nodeSelector`/`tolerations`；小规模部署可混跑。
- 前置条件：节点已部署 gVisor（`runsc` RuntimeClass）或 Kata（含 virtiofs/镜像快照支持）。平台不负责安装它们，但在目标详情页给出安装指引链接与检测结果。
- 形态差异：裸金属自建集群可完整支持 L2/L3；云厂商托管集群的节点是 VPS，L3 需要嵌套虚拟化（通常不可用），且部分托管服务不允许注册自定义 RuntimeClass（此时只能到 L1）。Operator 预检按集群实际的 RuntimeClass 列表上报，Admin Web 显示该目标支持的最高等级。
- L1 基线沿用 8.3.2 的 Pod 加固要求（除 og-init 外以非 root 运行、`readOnlyRootFilesystem`、`allowPrivilegeEscalation: false`、`capabilities.drop: [ALL]`、seccomp）。L2/L3 之下这些配置继续保留（纵深防御，沙箱本身也可能有漏洞）。

**Docker Host**

- Node Agent 安装预检与心跳中上报 `docker info` 的 Runtimes 列表（`runc`、`runsc`、`io.containerd.kata.v2` 等）。
- 形态差异：裸金属可完整支持 L1–L3；KVM 型 VPS 默认支持 L1/L2，L3 需要宿主开启嵌套虚拟化（预检通过 `/dev/kvm` 判断）；容器型 VPS 不支持 Docker 模式，预检直接拦截。
- 容器创建参数按等级选择 `--runtime`；未安装对应运行时的节点不出现在该等级实例的调度候选中。
- 提供可选的主机加固脚本（P1）：安装并配置 gVisor（`runsc install`）、开启 userns-remap。
- L2/L3 下同样保留 L1 的容器加固参数。

**SSH Host**

- 无容器层，只能达到弱化的 L1：Linux 用户隔离 + systemd 沙箱选项（见 8.5.3 与 [ops-ssh-target.md](../runtime/ops-ssh-target.md)）+ 主机防火墙。
- P2 可选增强：用 bubblewrap 包装 Agent CLI 进程（只挂载人 `/workspace`、`/home/agent` 与必要系统路径）。注意 bubblewrap 与 gVisor 无关，仅是进程级文件系统隔离。
- 需要 L2/L3 的场景应在 SSH 主机上改装 Docker/Podman 后改用 Docker 模式。

#### 8.6.4 网络隔离

| 方向 | K8s | Docker | SSH |
| --- | --- | --- | --- |
| 入站 | 仅允许 Operator / 隧道组件访问实例内 Runtime Agent 的转发端口（NetworkPolicy ingress，mTLS） | 容器不发布任何端口，仅 Node Agent 经 mTLS 访问实例内 Runtime Agent 的转发端口 | T3 Runtime 只监听 127.0.0.1，主机防火墙不放行实例端口 |
| 实例间 | NetworkPolicy 默认 deny（同命名空间也不通） | 每实例独立 bridge；nftables 拒绝跨实例流量 | Linux 用户隔离 + 无端口暴露 |
| 出站 | P0 默认拒绝 + 白名单（NetworkPolicy 只放行出站代理与 DNS，见 8.6.7） | P0 默认拒绝 + 白名单（每实例 bridge + nftables 主隔离边界，只放行本网络出站代理；禁用地址伪装及 IPv6） | P1 默认拒绝 + 白名单（主机防火墙 + 出站代理） |
| 到达平台 | 实例只允许经隧道与控制面通信，不直接暴露控制面地址给工作负载进程 | 同左 | 同左 |

入站说明（M0 实测）：gVisor 在沙箱内运行用户态网络栈，宿主侧进程与共享网络命名空间的边车容器都无法访问沙箱内的 `127.0.0.1`。因此 K8s 与 Docker 目标统一采用：T3 Runtime 只监听沙箱内回环，**由同一容器内的 Runtime Agent 监听容器网卡地址的转发端口**（只接受 mTLS），再转发到 `127.0.0.1:{runtime_port}`。L1 与 L2 使用同一方式。

说明：出站白名单只能限制"直接连接"。成员在终端里始终可以通过 Runtime 的隧道收发数据（这本来就是产品功能），因此出站策略的定位是减小 Agent 误判与供应链攻击的暴露面，而不是防恶意成员。

#### 8.6.5 实例内第二道防线（Agent 级沙箱）

容器/虚拟机边界之外，部分 Agent CLI 自带进程级沙箱（例如 Codex 与 Claude Code 在 Linux 上都使用 bubblewrap）。平台策略（依据 M0 实测）：

- **L2（gVisor）**：默认开启 Agent 自带沙箱，但必须允许联网（Codex：`sandbox_workspace_write.network_access=true`），因为 bubblewrap 无法在 gVisor 中建立独立网络命名空间；网络由平台出站白名单（8.6.7）统一管控。
- **L1（runc）**：Docker 默认 seccomp 不允许无特权进程创建用户命名空间，bubblewrap 无法启动，Agent 自带沙箱**默认关闭**（T3 中为"完全访问"），依赖容器边界。
- 租户策略可以改为"宽松"（各级都关闭 Agent 自带沙箱）。基础镜像预装 bubblewrap。
- 新 Agent 或 Agent 新版本需要在版本验证门禁（9.4）中分别检查 L1、L2 下自带沙箱的行为。
- 这一层防的是"Agent 误操作/被提示词注入后读写工作区外的文件"，不替代容器边界。

#### 8.6.6 验收与性能基线

- 兼容性：L1/L2/L3 下 T3 Runtime、无头 Chrome、各 Agent CLI（Claude Code、Codex、OpenCode、Cursor）均可正常工作；无头 Chrome 在 gVisor 下的启动与流式画面单独验证（与 8.3.2 的 Chrome 沙箱问题一并验证）。
- 性能：L2 实例冷启动比 L1 慢 ≤ 3 秒；在 L2 下跑标准构建任务（如 `npm install && npm run build` 中型项目）耗时增幅 ≤ 40%；L3 只要求功能正确，性能记录为参考值。M0 实测（4 核虚拟机，gVisor 默认 systrap 平台）：冷启动 +0.8 秒，构建合计 +37%（其中 `npm install` +38%，`build` +29%）。云主机 / VPS 上使用 gVisor 默认的 systrap 平台；嵌套虚拟化环境下 KVM 平台更慢（构建 +135%），裸金属另行测量。缓解手段：npm / pip 等依赖缓存目录放在持久卷。
- 隔离：在 L1/L2/L3 下分别执行容器逃逸与跨实例访问的对抗性测试用例（读 `/proc/1/root`、访问宿主设备、访问其他实例 IP、加载内核模块等），全部被拒绝。
- 调度：把规格设为 `gvisor` 后，只调度到上报支持 gVisor 的节点；无可用节点时报错信息明确（"无支持 gVisor 沙箱的节点"）。

#### 8.6.7 出站网络策略（P0）

默认**拒绝**实例的所有出站连接，只放行白名单；规则由租户管理员维护。

**实现**

- 每个节点（Docker 由 Node Agent 管理；K8s / K3s 由 Operator 以 DaemonSet 部署）运行出站代理 `opengent-egress`。
- Docker 默认使用每实例一个 IPv4 `/28` 路由 bridge，使绕过代理的直连请求到达 nftables 并生成拦截记录。宿主机 nftables 是此模式的主隔离边界，只放行实例与本网络代理的通信，拒绝其他转发及实例主动访问宿主机；必须先安装规则再创建或启动实例，不做透明代理重定向。网络关闭 IP 地址伪装，网络及容器同时禁用 IPv6。代理外网网络的网关优先级高于实例网络，保持默认出口稳定；此路由模式要求 Docker Engine 28+ / API 1.48+。显式关闭宿主防火墙时仅允许 Docker internal 网络；K8s 继续用 NetworkPolicy egress 只放行出站代理。
- Node Agent 持续检查防火墙。发现规则丢失后重装；重装失败必须记录 Error、通过心跳触发租户管理员站内告警、阻止新调度与启动，并尝试停止受影响的路由实例。不得将关闭地址伪装视为完整隔离：它不能阻止单向数据包或具有回程路由的内网访问，规则丢失至检测之间仍有窗口；宿主运维不得清空 OpenGent 规则，维护前须先排空节点。故障恢复后只恢复仍期望运行的实例。
- **DNS 引流**：实例的 DNS 指向出站代理（Docker 内置 DNS 转发至该实例代理地址，K8s 设置 Pod `dnsConfig`）。代理只为白名单域名应答，应答地址是代理自身；其余返回 NXDOMAIN；AAAA 返回空结果以强制 IPv4。
- **SNI / Host 判定**：实例连到代理后，代理从 TLS SNI 或 HTTP Host 取目标域名，再核对一次白名单，通过后转发到真实地址。非 HTTP 协议（如 Git over SSH 的 22 端口）需显式使用 CONNECT 代理，按 IP / CIDR + 端口规则转发。
- 这种方式不需要在实例网络命名空间中配置 iptables，L1 与 L2 都适用。M0 原型验证了 Codex、npm、git 正常，白名单外域名、直连 IP、云元数据地址、伪造 SNI 均被拦截。
- 规则变更在 60 秒内下发生效，不需要重启实例。平台隧道不经过出站代理，不受规则影响。

**规则模型**

| 字段 | 说明 |
| --- | --- |
| 类型 | 域名（支持通配，如 `*.github.com`）或 IP / CIDR |
| 端口 | 默认 80、443，可以指定 |
| 动作 | 允许 / 拒绝（拒绝优先） |
| 作用域 | 租户级（租户管理员维护，对全部项目生效）、项目级（项目管理员维护，只对本项目生效；超出租户白名单的放行规则需要租户管理员审批，见下文） |
| 有效期 | 永久，或临时（指定到期时间，到期自动失效，提前 1 天通知） |

**项目级规则与审批**

| 操作 | 谁来做 | 是否需要审批 |
| --- | --- | --- |
| 添加项目级拒绝规则（收窄） | 项目管理员 | 不需要，立即生效 |
| 添加租户白名单已覆盖的放行规则 | 项目管理员 | 不需要（界面提示规则已被租户白名单覆盖，无需重复添加） |
| 添加租户白名单之外的放行规则 | 项目管理员提交申请 | **需要租户管理员审批** |
| 添加租户级规则 | 租户管理员 | 不需要 |

申请与审批流程：

1. 项目管理员提交申请：域名或 CIDR、端口、理由、有效期（永久或临时）。申请状态为"待审批"，租户管理员收到站内信与邮件通知。
2. 租户管理员可以批准、拒绝（必须填写原因），也可以在批准时修改范围（例如把 `*.example.com` 收窄为 `api.example.com`），或者直接升级为租户级规则。
3. 批准后规则在 60 秒内对该项目生效；申请人收到处理结果通知。全过程写审计。
4. 申请私有地址段时，审批界面高亮风险提示；云元数据地址不接受申请。
5. 租户管理员可以为指定项目开启"项目管理员追加规则免审批"（P1）；开启后规则自动生效，但仍写审计并通知租户管理员。
6. 成员从拦截记录一键申请放行（P1）：申请先到项目管理员，项目管理员同意后，再按上述流程提交给租户管理员。

**内置预设**（租户管理员可以逐项启用或停用，默认全部启用）：

- 模型供应商：根据租户已配置的模型供应商（6.5）自动加入其 Base URL 域名；
- Agent 服务端点：Claude Code、Codex、OpenCode、Cursor CLI 运行所必需的域名，以出站代理的实测拦截记录为准，并纳入版本验证门禁（9.4）；T3 自身启动时访问的 `github.com`、`raw.githubusercontent.com` 一并列入；
- Git 托管：github.com、gitlab.com 等，以及租户配置的私有 Git 域名；
- 包管理器：npm、PyPI、Go proxy、crates.io、Maven Central；
- 系统软件源：基础镜像对应的 Debian 源。
- 远程 MCP Server：启用时由租户管理员确认加入（9.8）。

**内网保护**：私有地址段（RFC 1918、链路本地地址）默认拒绝；云元数据地址（`169.254.169.254` 等）**任何规则都不能放行**。

**可观测**：被拦截的连接（实例、目标域名或 IP、端口、时间）记录 7 天，成员和管理员都可以查看，用来排查"npm install 失败"一类问题；成员可以一键申请放行（P1，流程见上文第 6 步）。

### 8.7 Node Agent / Operator 通用需求

| 项 | 要求 |
| --- | --- |
| 自更新 | 控制面下发新版本，Node Agent 下载、校验签名、原子替换并重启；Operator 通过 Helm 升级或自更新 Deployment 镜像（P1） |
| 能力上报 | 注册与心跳中上报：部署形态（`bare-metal` / `kvm-vm` / `container-vps`，来自 `systemd-detect-virt`）、`/dev/kvm` 可用性、内核与 cgroup 版本、支持的沙箱运行时（K8s：RuntimeClass 列表；Docker：`docker info` Runtimes）、存储特性（XFS 项目配额等） |
| 心跳 | 每 15 秒，包含资源用量与实例状态摘要 |
| 对账 | 启动、重连及每次心跳周期上报全部带 OpenGent 标签的资源，控制面计算差异；异常退出后只恢复仍期望运行且无进行中操作的实例，防火墙故障时暂停恢复 |
| 制品缓存 | 本地缓存 Agent Package 与 Runtime 包，LRU 清理，校验 SHA-256 |
| 封锁/排空 | 封锁后不再调度新实例；排空只把仍期望运行的实例改为休眠（不迁移），不得覆盖用户停止、停用租户等已写入的停止意图 |
| 日志 | 自身日志可通过 Admin Web 查看最近 1000 行（P1） |
| 卸载 | 提供卸载脚本/Helm uninstall；可选保留实例数据 |

### 8.8 沙箱平台接入

> 决定（v1.26，D-046）：保留自研 K8s / K3s 沙箱能力作为主线，同时接入第三方沙箱平台作为补充。统一 Provider 接口、实例主动隧道与一致性测试为 P0（M2）；首批驱动 OpenSandbox 与 E2B 兼容（覆盖 E2B、CubeSandbox）为 P1（M2 并行交付）；其余平台见 8.8.2。评估过程见 [research-sandbox-providers.md](research-sandbox-providers.md)。

#### 8.8.1 定位

自有基础设施（K8s / Docker / SSH）是默认形态，数据完全自控，私有化部署只依赖它。沙箱平台的价值：租户已经在用某个沙箱平台（例如自建 OpenSandbox 或 CubeSandbox）时直接复用；没有自有机器的团队快速起步；应对弹性峰值；直接获得 microVM 级隔离。沙箱平台分两种托管方式：

- **自托管**（`self-hosted`）：平台部署在租户自己的基础设施中（OpenSandbox、CubeSandbox、E2B 自托管），数据不出租户。
- **SaaS**（`saas`）：代码与密钥进入第三方云，受 8.8.4 的合规约束。

#### 8.8.2 平台与优先级

接入门槛（必须满足：能以 OpenGent Runtime 镜像启动、单次运行可达数小时或可续期、Runtime Agent 能主动出站连接 Gateway、停止后保留数据或允许以 OpenGent 快照恢复；应当满足：出站可限制为只到 Gateway、允许以 root 启动 og-init、原生暂停）见评估文档第二节。驱动按协议实现，不按厂商实现：

| 驱动 | 覆盖的平台 | 托管方式 | 优先级 |
| --- | --- | --- | --- |
| `opensandbox` | OpenSandbox（Docker / K8s 后端，可选 gVisor、Kata、Firecracker） | 自托管 | P1（M2，已交付） |
| `e2b` | E2B（SaaS 或自托管） | 两者 | P1（M2，已交付） |
| `cubesandbox` | CubeSandbox（自托管，与 `e2b` 共享 `e2bwire` 底层，见 D-128） | 自托管 | P1（D-128，已交付） |
| `space` | Perplexity SPACE（独立驱动，共享 `e2bwire` 底层，不支持租户自定义镜像，见 D-128） | SaaS | P2（M7 / D-128，已交付） |
| `vercel` | Vercel Sandbox（休眠为停止 + 文件系统快照） | SaaS | P2（M7，已交付；付费套餐待真实验收） |
| `daytona` | Daytona | 两者 | P2（M7，已交付） |
| — | Azure Container Apps 动态会话：会话空闲 5–60 分钟即销毁、无持久卷，不满足常驻实例的门槛 | — | 暂不接入（P3） |

平台能力变化快，每个驱动开发前按门槛复核，并更新评估文档的平台表。

实施状态（D-128 同步）：全部 6 个沙箱驱动均已实现并通过一致性测试；E2B 云与 Daytona 已完成真实账号验收，Vercel 需付费套餐暂未真实验收；`egress=platform` 对 E2B 云不启用（D-088）。详见 `docs/runtime/ops-sandbox-target.md`。

#### 8.8.3 架构适配点

1. **目标分类**：`execution_targets.type` 增加 `sandbox`，配置中记录驱动（`opensandbox` / `e2b` / …）、托管方式（`self-hosted` / `saas`）、Endpoint 与地域。平台凭据信封加密、只写不读。沙箱目标没有节点，容量以平台账号的并发限额表示；配额与计量（6.6、6.9）仍按 OpenGent 的口径统计。
2. **运行形态**：把 OpenGent Runtime 镜像作为平台的沙箱镜像或模板运行（E2B / CubeSandbox 由 OCI 镜像构建模板，OpenSandbox、Vercel 直接使用镜像）。需要模板的平台由控制面用该目标的平台凭据（租户自己的账号）构建：接入时构建当前默认 Runtime 版本，版本变更后在首次启动新版本实例前补建；平台不持有各沙箱平台的构建凭据。升级在下次启动时生效，没有热升级。
3. **实例主动隧道**：实例创建时注入一次性引导令牌，Runtime Agent 换取只对本实例有效的 mTLS 证书，主动连接 Tunnel Hub，以"单实例虚拟节点"注册。Gateway 只调用 `Provider.Dial`，7.3 的两层鉴权、7.7 的实例域名不变；不使用平台的公开端口 URL（P2 再评估作为不允许出站的平台的兜底）。
4. **生命周期映射**：休眠优先映射平台的原生暂停（E2B、OpenSandbox）；只支持停止的平台降级为停止 + 冷启动（唤醒变慢，界面标注该目标的唤醒预期）。单次运行时长有上限的平台由控制器在到期前续期，续期失败按休眠处理而不是销毁。删除映射平台的销毁 API，宽限期内数据由平台暂停状态或 OpenGent 快照保留。
5. **持久化**：故障替换计算资源必须保留持久数据；平台删除沙箱时自动删除卷的默认行为不能用于持久化实例的自动恢复。重建、换目标与平台侧数据丢失的兜底统一用受保护的 OpenGent 快照（5.3.7），快照在实例内加密，平台与对象存储只见密文；平台原生快照只作为性能优化。缺少独立卷清理接口时应保留数据并报告清理未完成，不能回退到随沙箱删除卷（D-068）。
6. **出站**：平台侧出站白名单只放行 Gateway；实例内 Runtime Agent 在回环地址提供 DNS 与 CONNECT 入口，经实例隧道交给平台侧出站代理，8.6.7 的规则、审批与拦截记录全部复用（`egress=tunnel`）。平台不支持任何出站限制时声明 `egress=none`，租户策略默认禁止使用该目标。
7. **用户隔离与沙箱等级**：平台允许以 root 启动 og-init 时，8.2 的用户隔离完整保留；不允许时声明降级隔离：模型 Key 只能以代换方式使用（6.5），禁止直接注入租户 / 项目级密钥。沙箱目标在 Admin Web 显示 `provider-managed` 并附平台实际的隔离技术（Firecracker、Kata 等）；要求 `gvisor` 及以上等级的规格，只有在租户策略把该目标视为满足时才能调度过去。
8. **一致性测试**：每个驱动必须通过 8.1 的 Provider 一致性测试才能在 Admin Web 中出现。

#### 8.8.4 合规与不变边界

- SaaS 托管的沙箱平台默认关闭：超级管理员在套餐中开放，租户管理员显式开启该目标，目标上标注数据处理方与数据驻留地域；默认禁止向境外平台注入密钥；全部操作写审计。自托管的沙箱平台按普通执行目标管理。
- 不变边界：成员私有、两层鉴权、生命周期状态机、出站默认拒绝、快照只存密文、"关掉浏览器任务继续跑"的语义不因平台不同而改变；所有平台差异收敛在 Provider 实现与 `Capabilities` 声明内。

### 8.9 项目按需扩展算力：托管云主机与 K8s 实例（Compute Fleet，规划，未实现）

**目标。** Fleet 负责项目的算力需求：项目可按需使用一台或多台托管云主机，也可直接在已接入的 K8s/K3s 集群增开成员实例，不要求先新建 VM。现有容量满足权限、隔离和规格时复用；不足时，在授权的云账号、配额和容量上限内开机或扩容。显式选择的现有实例仍使用原有数据，不因缺容量而在别处启动一个空环境。手工接入的目标继续可用，不因此授权平台开关机或删除。

**四个概念。** VM 是云厂商能开停的主机；VM Pool 是一组托管主机的容量与伸缩策略，不是 §3.1 的跨租户 Platform Pool。Execution Target 仍是项目获准使用、调度器用来放置实例的逻辑目标（§6.8.7）；Node 表示已接入的执行节点，VM 存在不代表 Node 已就绪。Instance 仍是归属项目与成员的持久工作环境，一个实例一个 T3 环境。项目对目标的使用权不等于对云账号、主机或磁盘的处置权。复用目标分配和节点调度（§5.1、§6.3），不新增 `type=vm`，不要求另建 Pool 实体；托管主机在节点注册前也要能按云侧标识对账。只有托管主机走下文的 VM 生命周期；在已接入集群增减实例 Pod 不涉及主机开关机。跨租户共享仍限 D-072 的平台资源池及其隔离要求；云凭据只写不读、信封加密，开停机与删除须授权并审计。

| 执行目标 | Fleet 的作用与限制 |
| --- | --- |
| Docker Host | 一台托管 VM 可以作为一个 Docker 目标的主机，注册 Node Agent 后承载多个满足隔离策略的独立实例（cgroup 与磁盘硬配额）；停机不能丢失 home 与 Workspace 卷。 |
| SSH Host | **排除出 Fleet 公共托管主机池**（D-149）：SSH 目标仅具备弱化 L1 隔离（§8.6.3），无法兑现“公共主机 + 独立实例”隔离承诺，仅保留静态手工接入并继续遵守 D-098。 |
| K8s / K3s | **Fleet 管项目需要运行哪些实例，Kubernetes 管 Pod 如何运行。** Fleet 经现有实例生命周期和 Kubernetes Provider 创建或唤醒实例；租户、项目、成员配额照常校验。Operator 或 API 直连模式的同一套调和逻辑将每个 `AgentInstance` 落为一个 StatefulSet（运行 1 个 Pod，休眠 / 停止为 0，PVC 保留）。扩第二个独立实例就用第二个实例 ID 和 PVC，不把第一个 StatefulSet 改为 2 副本，也不由 Fleet 直接改写 Pod。 |
| Sandbox | 目标是沙箱平台账号与配置；平台通过 §8.8 驱动管理沙箱实例，不为供应商内部不可见的 VM 建记录或发关机指令。 |

**K8s 扩缩容验收。** 集群有余量时，同一项目从一个运行实例增到两个，应看到两个成员归属明确的实例、两个 Pod 和各自的 PVC；休眠第二个后只剩第一个 Pod 运行，第二个实例唤醒后仍读到原数据。若集群资源不足，Fleet 须反映容量不足或等待调度，不能把未就绪的 Pod 算成可用容量。**增减实例 Pod 不等于增减 worker 节点**：已有集群由其管理员或已配置的节点自动扩缩器管理节点；接入集群不授权 Fleet 调整节点池、开云主机或停控制平面。

**主机和实例分别调和。** 下表描述规划中的主机阶段，不新增 §5.2 的实例状态，也不是已发布的 API 枚举。

| 主机转换 | 条件与实例侧可观察结果 |
| --- | --- |
| 申请 → 开机 / 接入 → 可调度 | 云端标识可对账且节点接入、健康和容量检查通过后才放置实例。多个请求需要同一台主机时合并开机；遇配额或供应商故障时有界重试，失败可诊断，不反复创建计费资源。 |
| 可调度 → 排空 → 已停机（保留数据） | 先停止新的放置，再确认整台主机没有运行中的实例、待执行的启动或依赖该机的快照、恢复、删除任务；不能确认安全停机则不关机。停机不是销毁，也不等于停止所有成员实例。 |
| 已停机 → 开机 / 接入 → 可调度 | 成员唤醒休眠实例或显式启动已停止实例时，先等原主机和持久卷可用，再执行现有实例启动流程；只启动被请求的实例。节点心跳消失本身不证明主机已停机或数据已丢失。 |
| 接入失败 / 运行中失联 | 注册失败与云侧确认丢失分别记录。封锁新放置，不直接改写实例状态或覆盖成员停止意图；保留绑定与恢复来源，按 §5.2、§5.3.7 处置，不用新空盘冒充旧环境。 |
| 退役 → 清理 → 已释放 | 按 D-068 保护原卷或可恢复的快照；只有确认资源归属、实例与磁盘依赖已解除且云端清理完成，才释放记录和额度。云上有资源而平台暂未匹配到记录时先对账；不得仅凭标签、空列表或超时删除磁盘。任何实例（包括已停止、休眠、失败、待删除或失联实例）的唯一完整副本仍在机上，就阻止销毁。云盘快照也不等于实例侧加密且受保护的 OpenGent 恢复来源。 |

**治理基线与分期口径（D-149）。**
- **共享主机 + 独立实例与分期范围**：默认池化共享主机、每实例保持独立成员所有权 / Runtime / 子域名 / 加密数据 Key / 持久卷 / 网络与资源硬配额（同时保留 §6.8.7 互不信任项目的专用主机覆盖，并明确共享主机存在共同故障域）。VM Pool 挂接在 `ExecutionTarget` 上以兼容租户内共享与跨租户平台池，**首期默认开放“租户内跨项目公共共享 + 租户自有云账号（BYOC）”**（云账单由租户直接承担，跨租户 `platform-pool` 维持 P2 与强制最低 `gvisor`）。首期分两阶段：**Phase 1A** 优先交付已接入 K8s/K3s 集群的独立实例增减（不调云 VM API）；**Phase 1B** 交付单一云厂商、单一地域的 Docker Host 托管 VM 生命周期（唯一首发云厂商、地域与数据处理方于进入 1B 前另立前置 ADR 确认）。
- **管理员分级授权、控费与回收红线**：按云账号归属确立管理主体（BYOC 由租户管理员管控，平台资源池由超级管理员管控），无计费期间通过管理员配置的**物理硬上限**（最大主机数、运行主机数、允许规格、磁盘容量与租户/项目配额）及云侧预算告警控制成本，全部托管动作写 `audit_logs` 并记录触发来源。在管理员预设硬上限与空闲阈值内，系统可按成员唤醒自动开已停原主机、整机全空闲后自动排空停机保盘；**新建付费 VM 默认手动**（允许管理员显式预授权）；**主机退役与云盘销毁一律由对应管理员手动确认**且受 D-068 唯一完整副本与受保护恢复来源硬拦截（严禁因闲置、心跳失联或对账差异自动删盘）；受 D-068 保护的恢复来源快照在解除保护前永不自动清理，非受保护的普通历史快照允许管理员配置保留天数或份数自动轮转。Eval 严格遵守 D-144，严禁触发 Fleet 自动扩缩容或自动删盘。

验收时应覆盖：两名成员同时请求容量不会越过项目上限；同机一个实例仍在工作时不关机；停机再唤醒后未提交的文件仍在；云端已创建但控制面重启时能找回原主机；归属不明或删除失败时保留记录并告警。

---

## 9. Agent 版本与运行时管理

### 9.1 对象关系

```text
Agent Definition（claude-code）
  └── Agent Version（2.1.286）
        ├── Package（linux-x64 / linux-arm64，sha256，来源）
        ├── 状态：discovered → testing → verified → published(stable|beta) → deprecated → blocked
        └── 兼容 Runtime 版本范围（>= rt-1.3.0）

Runtime Version（rt-1.3.0）
  ├── T3 Code 私有镜像版本（基于上游 main 固定提交或正式标签，如 `v0.1.7` / 上游 main + OpenGent 补丁）、Runtime Agent 版本、基础镜像 digest
  ├── 能力声明摘要（来自环境描述符，供兼容判断）
  ├── 最低客户端版本（用户 Web / Electron / 移动端）
  └── 状态：testing → published → deprecated → blocked
```

### 9.2 Agent Definition 管理（P0）

字段：标识（`claude-code`）、显示名、图标、对应的 T3 Provider（`claude`、`codex`、`cursor`、`opencode`、`grok`、`antigravity`）、包来源（npm 包名 / 二进制下载 URL 模板 / 手动上传）、安装脚本模板、可执行文件名、所需环境变量（如 `ANTHROPIC_API_KEY`）、支持的认证方式（平台模式只用 API Key；订阅登录只在桌面端本地模式中可用）、默认启用。

内置预设（P0）：Claude Code、Codex、OpenCode、Cursor CLI。P1：Grok Build、Antigravity（Antigravity 不需要 CLI，由 Runtime 设置启用）。P2：Gemini CLI、Qwen Code、Droid、Pi 等，需要新增 T3 Provider 适配器（可移植 Synara 的适配器或实现通用 ACP 适配器），新增 Provider 属于 Runtime 版本变更。

> **2026-12-08 演进（见决策 D-131 与 [plan-runtime-provider-catalog.md](../archive/plan-runtime-provider-catalog.md)）**：Agent 目录统一收口为按 T3 Code `ProviderDriverKind` 管理的声明式 Provider 策略（代码常量承载能力矩阵，远端实例与桌面本地模式 D-098 共用改写规则、仅凭据绑定层分叉，远端接入 T3 原生 `ManagedPolicy`）；核心镜像首批扩展预装 `opencode`、`pi` 与 `antigravity`（`agy` CLI，其 OAuth/非网关认证模式受 D-129 开关与出站预设管控），原仅支持 Docker/SSH 的 `agent-packages` 制品通道两步废弃，改由 `og-init` 摘要校验启动期安装承担全目标长尾与 CVE 应急覆盖；支持成员自助发起 Provider 启用申请与管理员审批联动。

**约束**：T3 只控制"已安装并已认证"的 Provider，且要求其 CLI 在非交互登录 shell 的 `PATH` 中可见。平台因此负责安装 CLI、配置 PATH、注入密钥或引导登录。

### 9.3 版本发现与制品（P0 / D-146）

- **上游自动发现与自动发布（按 Agent 配置，默认关闭）**：每个 Agent 通过 `version_policy` 配置平台版本范围（semver 约束）、`auto_discover`（默认 `false`）、`auto_publish`（`off` / `beta` / `stable`，默认 `off`）与 `cooldown_hours`（默认 48 小时）。平台按周期（默认 6 小时）及超级管理员手动触发从 `agents.npm_registry` 检查新版本，仅登记落在平台范围、合法 semver、未在 npm 标记 deprecated 且具 sha512 `dist.integrity` 的版本，同时记录 `linux-x64` / `linux-arm64` 平台 `optionalDependencies` 的 sha512 摘要，以 `discovered` 入库。满足冷却期（且 `stable` 满足依赖摘要校验要求）后自动晋升并写系统审计；已下线或拉黑的版本依靠 `(agent_id, version)` 唯一约束作为墓碑，不会重复入库或重发。
- **通道 C 摘要校验交付（D-131 / D-146）**：`cli_source=managed`（默认仍为 `image`）下，内置与 ACP Agent 均由 `og-init` 启动期安装器按主包与平台原生依赖 sha512（或 binary sha256）校验并缓存至持久卷；Runtime 镜像预装版本作为隐式候选，命中时免安装。原通道 B（对象存储制品拉取/上传）保持向前兼容、标为废弃不再扩展。
- **镜像仓库/私有 npm 镜像**：支持配置上游代理地址（`agents.npm_registry`）。

### 9.4 版本验证（P1，P0 提供手动标记）

Agent CLI 的协议会随版本变化（例如 Codex app-server 的 schema），而 T3 的 Provider 适配器只对特定版本区间验证过。定义验证门禁：

| 门禁 | 内容 |
| --- | --- |
| A 协议契约 | 若 Agent 提供协议 schema（如 Codex app-server），校验与当前 Runtime 适配器兼容 |
| B 端到端用例 | 在沙箱实例中通过 T3 RPC 跑标准用例：建线程、流式输出、读写文件、执行命令并触发权限确认、切换权限模式、取消回合、重启 Runtime 后恢复线程、检查点回滚 |
| C 发布说明审查 | 人工审查上游 Release Notes 中的破坏性变更 |

P0：超级管理员手动将版本标记为 `verified`。P1：平台自动运行门禁 B 并展示报告。M5 V3 首轮实现为平台运行的环境自检，范围与完整门禁 B 的区别见决策 D-070。

### 9.5 发布与灰度（P0 / D-146）

**职责划分**：超级管理员负责 Agent 目录（按 Agent 多 Tab 管理）、版本范围与自动同步策略、版本验证/发布/下线/拉黑，以及 Runtime 版本（9.6）；租户管理员在平台范围内进一步收窄版本范围（`version_range`，写 `=x.y.z` 即固定版本）、选择通道（`stable` / `beta`）与实例升级策略（`keep` / `follow_latest`）。拉黑与下线对所有租户强制生效。

- **版本范围与最大版本号解析**：候选集合 = `status=published` 且通过通道过滤的版本 ∪ Runtime 镜像隐式版本。对平台范围、租户范围、Runtime `agent_constraints` 与版本 `compatible_runtime` 取交集后，按 **semver 倒序取最大版本号**（不再按添加时间排序）；预发布版本仅在范围显式包含预发布时参与。空交集时回退镜像 CLI 并发出实例告警。
- **老实例保留与升级**：实例在 `resolved_agent_versions` 中记录首次解析出的版本；`upgrade_policy=keep`（默认）下，只要记录版本仍在候选集且满足有效范围，重启保持不变；当新版本更高时向成员与管理员提示可升级，支持单实例或租户批量「升级到最新」（下次启动生效）。`upgrade_policy=follow_latest` 时每次启动自动取最大版本；提高平台/租户范围下限可令低于下限的老实例下次启动强制升级（CVE 处置）。
- **成员选择**：策略允许时，成员可在满足有效范围的已发布版本中为自己的实例选择版本。
- **升级策略**（每次发布时选择）：
  1. `on-next-start`（默认）：实例下次启动/唤醒时生效。
  2. `when-idle`：运行中的实例在空闲（无进行中回合）时自动重启 Runtime 生效（D-146 第 4 期）。
  3. `scheduled`：在维护窗口内执行（P1）。
  4. `canary`：先按百分比或指定成员灰度，观察错误率后全量（P1）。
- **下线（`deprecated`）与回滚**：将有问题的版本下线即令其退出候选集合，固定或停留在该版本上的租户与实例在下次启动时自动重新解析到范围内次高可用版本；下线可随时重新发布恢复。
- **拉黑（`blocked`）**：不可恢复，存在安全问题的版本被拉黑后退出候选集合、强制切换并向租户管理员展示原因。

### 9.6 Runtime 版本与基础镜像（P0）

- 基础镜像 = Debian slim + Node.js（版本与 T3 Runtime 要求一致）+ Python 3 + git（≥ 2.29，T3 的 Git 功能要求）+ gh 等源码托管 CLI + 常用工具（ripgrep、fd、jq、curl、build-essential 可选）+ `libatomic1`（npm 发布的 `t3` 是原生二进制，依赖它）+ bubblewrap（Agent 自带沙箱）+ 无头 Chrome 依赖库与 T3 固定版本的 chrome-headless-shell（预装，避免首次打开浏览器标签页时下载约 120MB）+ T3 Runtime + Runtime Agent + `og-init`。
- T3 Runtime 自带的自更新（`t3 update` 与启动器更新协议）在私有镜像中关闭，版本完全由平台管理。
- 镜像变体：`standard`、`full`（附带常见语言工具链，P1）；租户可基于平台镜像构建**自定义镜像**（在 Admin Web 填写附加 Dockerfile 片段，平台构建并推送，P2）。注：规范形式已改为结构化规范（包、环境变量、文件、`run` 命令，平台渲染 Dockerfile），不开放自由 Dockerfile 片段，见决策 D-081 与 `plan-custom-images.md`。
- 镜像必须固定 digest；发布时记录 SBOM 与漏洞扫描结果（P1，Trivy）；镜像构建时写入 OCI Labels 与 `/opt/opengent/runtime.json` 自描述版本、内置 CLI 版本与 `features`，支持 CI/CLI 与控制面启动自动幂等登记（默认 `auto_promote=manual`，见决策 D-131）。
- SSH 目标使用同内容的 tarball 版本。
- **兼容矩阵**：Runtime 版本声明支持的 Agent 版本范围与最低客户端版本；不兼容组合在 UI 中不可选。客户端与 Runtime 之间的功能差异由 T3 的能力协商处理（客户端按环境描述符中的能力启用功能），平台只需阻止低于最低版本的客户端。
- **Runtime 升级**：K8s/Docker 需要替换镜像，即重建 Pod/容器（持久卷不变），按 9.5 的升级策略执行。

### 9.7 实例内安装流程

Runtime Agent 在实例启动时拉取期望的 Agent 列表、校验并安装 Agent Package、写入 Runtime 设置与密钥、同步 Skill、MCP 与 Agent 插件（9.8），再启动 T3 Runtime 并上报就绪。步骤明细见 [arch-platform.md](../runtime/arch-platform.md) 与 [arch-capabilities.md](../runtime/arch-capabilities.md)。

### 9.8 能力中心：Skill、MCP、Agent 插件、Instructions 与 Subagents（P0 / D-126 / D-133 / D-134）

租户管理员维护租户公用的 Skill、MCP Server、Agent 插件、统一指令（Instructions）与子代理（Subagents），项目管理员维护项目自用条目，并分别设置下发方式；**成员始终可以为自己的每个实例决定是否使用**。Runtime Agent 负责把实例启用的条目下发到各 Agent 的配置中。

> 本节的"插件"指 Agent 插件（Agent 自身的扩展包），与接入上游模型服务的模型网关插件（见 `../runtime/arch-model-gateway.md`）无关。

> 本节的 MCP 指实例内 Agent 调用的外部 MCP Server，与 7.2 中 T3 Runtime 自身对外暴露的 `/mcp` 端点无关。远程 MCP 支持经 Gateway 代理（`delivery_mode = "gateway"`，零密钥入沙箱、按次鉴权、只读 `tools/list` 工具发现与 `disabled_tools` 按工具阻断，见 D-126 / D-133）；Skill 与 `stdio` MCP 内置静态安全扫描及高危阻断策略（`skill_scan_high_action` / `mcp_stdio_scan_high_action`，见 D-134），详细矩阵见 `../runtime/arch-capabilities.md`。

**管理对象**

| 对象 | 内容 | 来源 |
| --- | --- | --- |
| Skill | 一组提示与脚本文件（如 `SKILL.md` 及附属文件），供 Agent 按需加载 | 上传 zip；Git 仓库 + 固定提交 |
| MCP Server | stdio 型：在实例内启动的命令（命令、参数、环境变量、安装来源 npm / PyPI / 二进制及固定版本）；远程型：URL、传输方式（Streamable HTTP / SSE）、认证头 | 手工填写 |
| Agent 插件 | 某个 Agent 的扩展包，按该 Agent 的插件格式组织（如 Claude Code 插件的 `.claude-plugin/plugin.json` 清单），可包含斜杠命令、子 Agent、钩子、Skill 与 MCP Server | 上传 zip；Git 仓库 + 固定提交 |

每个条目记录：名称、描述、版本（Skill 与插件每次更新生成新版本并记录 SHA-256；MCP 记录配置版本）、适用的 Agent（Claude Code、Codex、OpenCode、Cursor 中支持该能力的；插件只适用于其格式所属的 Agent）、状态（启用 / 停用 / 拉黑）。Skill 与插件的来源是 Git 仓库时，平台在登记新版本时拉取该提交的内容并保存，实例同步时只从平台取包。

**层级**

| 层级 | 谁维护 | 作用范围 | 说明 |
| --- | --- | --- | --- |
| 租户公用 | 租户管理员 | 本租户所有项目 | 新增条目（Skill、MCP、Agent 插件）并设置默认的下发方式 |
| 项目自用 | 项目管理员 | 本项目 | 新增项目自用的 Skill 与 MCP；也可以调整租户公用条目（含 Agent 插件）在本项目的下发方式，或在本项目停用 |
| 实例 | 成员 | 自己的实例 | 对所有可见条目逐个开关，不受上级"默认启用"的约束 |

Agent 插件只有租户公用一级（P0，18.2 第 22 项）：插件可以带钩子，在 Agent 的每次事件（如工具调用前后）执行命令，风险高于 Skill，因此新增限于租户管理员。首批支持 Claude Code 与 Codex 的插件；OpenCode 与 Cursor 在 S 系列任务开发期间调研后再定（18.2 第 23 项）。

**下发方式**（在租户层或项目层为每个条目设置）：

- **默认启用**：新实例自动启用；
- **可选**：出现在成员的可选列表中，默认不启用；
- **停用**（仅项目层可设，针对租户公用条目）：本项目不显示该条目。

"默认启用"和"可选"的条目都可以由成员关闭或打开，管理员不能强制成员使用某个条目。项目层的设置覆盖租户层的设置。新增 Agent 插件时下发方式默认为"可选"（成员主动选择后才启用），租户管理员可以改为"默认启用"。

**Agent 插件的发布审查**：登记插件版本时，平台解析插件清单并展示其中的组件摘要——斜杠命令、子 Agent、钩子（事件与执行的命令）、Skill、MCP Server、需要的环境变量与远程域名；租户管理员确认后该版本才可下发。新版本只有在管理员确认后才替换旧版本，已启用的实例在下次同步时更新。

**成员自行添加**：租户安全策略（6.8.5）决定是否允许成员在实例内自行添加 Skill / MCP / Agent 插件（包括用 Agent 自带的插件市场命令安装），默认允许。设为不允许时，Runtime Agent 在每次同步时移除非托管条目并写审计（P1；与 6.5 一样定位为"策略 + 检测 + 审计"）。

**下发与生效**

- Runtime Agent 在实例启动时、以及收到变更通知时（经隧道推送；离线实例在下次启动时生效）进行同步：
  - Skill：下载并校验 SHA-256，放入各 Agent 的 Skill 目录，托管文件只读并带来源标记；
  - MCP：按各 Agent 的配置格式写入 MCP 配置中的托管段落，保留成员自行添加的条目；
  - Agent 插件：下载并校验 SHA-256，安装到该 Agent 的插件目录（以平台托管的本地插件源的形式提供），只启用实例选中的插件；托管插件只读并带来源标记，不影响成员自行安装的插件。
- Skill 变更在下一次 Agent 会话加载时生效；MCP 与 Agent 插件变更需要重建 Agent 会话，由 T3 Runtime 在 Provider 空闲时完成（R13），不打断进行中的回合。
- 各 Agent 的目录与配置格式差异由 Runtime Agent 的适配层处理；具体路径与格式在 M0 确认，并纳入 9.4 版本验证门禁（Agent 升级后检查 Skill / MCP / Agent 插件仍能正常加载）。

**密钥与网络**

- MCP 需要的令牌、API Key 引用平台密钥（6.5，租户级或项目级），按与模型密钥相同的方式注入 tmpfs；配置文件中只写环境变量引用，不写明文。
- 启用远程 MCP 时，Admin Web 提示把其域名加入租户出站白名单（8.6.7），由租户管理员确认；stdio 型的安装来源由包管理器预设覆盖。
- Agent 插件中的 MCP Server 与钩子按同样规则处理：插件需要的令牌在条目上选择平台密钥（租户级），只以环境变量引用注入；插件声明或审查中发现的远程域名，发布时提示加入出站白名单，由租户管理员确认。

**安全**

- Skill、MCP 与 Agent 插件会在实例内执行代码或注入提示，属于供应链风险：新增、更新与发布确认都写审计；Skill 与插件版本固定 SHA-256，MCP 安装来源固定版本号。插件钩子在成员不直接触发的情况下执行命令，审查摘要中单独列出。
- 条目可以拉黑，拉黑后各实例在下次同步时移除，并通知受影响的成员。
- 成员在客户端能看到每个条目的来源（租户 / 项目 / 自行添加）与下发方式，托管内容在平台界面只读。MCP 与个人条目共用配置文件时保持文件可编辑，平台条目在同步时恢复，个人条目保留（D-040）。

---

## 10. Admin Web 需求

### 10.1 信息架构

```text
Admin Web
├── 工作台
│   ├── 概览 Dashboard
│   └── 项目
│       ├── 项目列表
│       └── 项目详情：成员、可用机器、实例、配额、策略覆盖、项目级密钥、项目级 Skill / MCP、Agent 插件的项目下发方式
├── 智能体资源
│   ├── Skill、MCP 与插件（租户公用条目、下发方式、各项目使用情况）
│   ├── Agent 版本（本租户默认通道或固定版本、租户内灰度与回滚；只读查看平台目录与兼容矩阵）
│   └── 模型（模型供应商与密钥、模型网关、路由组、模型网关插件、模型 API Key）
├── 组织与权限
│   ├── 用户（租户用户邀请、租户角色、停用、所属项目；用户组 P1）
│   └── 服务账号（P1）
├── 运行与环境
│   ├── 实例
│   │   ├── 全部实例
│   │   └── 实例详情：概要、生命周期操作、Agent 版本、资源用量、事件、运行日志、操作记录
│   ├── 机器
│   │   ├── 执行目标（K8s / Docker / SSH / 沙箱平台）
│   │   │   └── 目标详情：节点、容量、可见范围（租户共享 / 指定项目）、实例、事件、设置
│   │   └── 节点
│   ├── 自定义镜像（P2）
│   ├── 实例规格
│   ├── 生命周期策略
│   └── 网络出站策略（白名单规则、内置预设、项目申请审批队列、拦截记录）
├── 记录与统计
│   ├── 用量（资源用量与模型用量报表，P1 / P2）
│   └── 审计日志
├── 系统设置（租户管理员）
│   ├── 配额
│   └── 租户设置
│       ├── 基本信息、品牌、默认语言与时区
│       ├── 单点登录（租户 OIDC）、域名验证（P1）
│       ├── 安全策略（最低沙箱等级、Break-glass 审批方式）
│       └── 套餐与用量（只读）
└── 平台管理（超级管理员，视觉上与租户区域明确区分）
    ├── 平台概览
    ├── 租户管理（列表、创建、停用 / 恢复、套餐、配额覆盖、进入租户视图）
    ├── 全部项目（跨租户查看与管理）
    ├── 全部用户（跨租户查看账号、所属租户与项目）
    ├── 套餐定义
    ├── Agent 目录与版本（制品、验证、平台通道、拉黑）
    ├── Runtime 版本 / 镜像、兼容矩阵
    ├── 平台资源池（P2）
    ├── 跨租户审计
    └── 系统设置
        ├── 基本信息、域名（含实例域名 env_domain）、TLS、平台品牌
        ├── 认证（本地 / 平台级 OIDC）
        ├── 邮件、通知
        ├── 对象存储、镜像仓库
        └── 许可与关于
```

**按角色可见**：超级管理员看到全部模块（含平台管理区）；租户管理员看到租户区；项目管理员登录 Admin Web 后进入"项目"模块查看自己管理的项目（成员、项目级密钥、策略覆盖、出站规则与申请、本项目实例），并可访问所管项目的用量与项目自用自定义镜像，其余模块（含概览与审计日志）隐藏；审计员（P1）只看到审计日志与模型用量；项目成员不使用 Admin Web，实例操作与个人设置都在用户前端完成。

### 10.2 页面需求

#### 10.2.1 概览 Dashboard（P0）

- 指标条：执行目标数（Ready / 异常）、节点数、实例数（按状态汇总）、运行中实例 CPU / 内存占用、Skill / MCP 与插件数（已启用 / 总数）。
- 图表：运行实例趋势（支持近 7 天 / 近 30 天切换，显示今日唤醒次数、区间平均唤醒耗时与唤醒成功率）、实例状态分布（环形图）、各目标容量使用率。
- 告警与系统状态：告警列表（节点离线、目标容量 > 85%、失败或不可用实例（含唤醒失败）、待删除实例、待审批出站申请、版本被拉黑影响的实例数、即将回收实例数）；系统状态卡片（严格按租户隔离，展示平台服务汇总状态与本租户目标、模型网关、出站防护状态，不在租户概览暴露底层基础设施组件明细）。
- 近期动态三栏（按角色权限显示，均支持跳转到对应列表页）：最近任务（租户内最近的生命周期操作，默认显示人工发起，可切换包含系统任务）、最近更新的 Skill / MCP / 插件、最新动态（近 7 天审计日志，动作码本地化显示，失败标红）。

#### 10.2.2 执行目标列表与接入向导（P0）

- 列表字段：名称、类型、状态、节点数、容量（已分配/总量）、实例数、标签、创建时间。
- 接入向导：选择类型 → 填写基本信息 → 生成安装命令（可复制、显示令牌有效期） → 实时等待注册（显示步骤：已连接、已上报节点、预检通过） → 完成。
- K8s / K3s 目标在第一步选择接入模式："Operator（执行安装命令）"或"API 直连（填写 kubeconfig 或 API Server 地址 + CA + Token）"；API 直连时提供 RBAC 清单复制、权限逐项校验结果，以及凭据有效期提醒。
- 可见范围：接入向导最后一步和目标详情中设置"租户共享"或"指定项目"（多选），见 6.8.7。
- 目标详情：节点列表（状态、版本、部署形态（裸金属/VPS）、资源、实例数、心跳时间、支持的沙箱运行时）、封锁/解除封锁、排空、升级 Node Agent/Operator、默认存储/网络设置、删除目标（需无实例或选择处理方式）；对不支持 gVisor/Kata 的目标显示安装指引。

#### 10.2.3 实例管理（P0）

- 列表：筛选（项目、状态、所有者、目标、Agent 版本、规格、最后活跃时间），批量操作（休眠、停止、升级、删除）。
- 字段：名称、所属项目、所有者、状态、目标/节点、规格、Runtime 版本、Agent 版本、存储用量、最后活跃时间、预计回收时间。
- 详情页：生命周期操作按钮（按状态启用，含创建快照与重建）、快照列表、事件时间线、操作记录、资源曲线（P1）、Runtime 运行日志（只含系统日志，不含会话内容）、"钉住/取消钉住"、策略覆盖、Break-glass 访问申请（P1）。
- **管理员无"进入实例"按钮**（除 Break-glass）。

#### 10.2.4 Agent 目录与版本（P0，超级管理员；末尾为租户管理员视图）

- Agent 列表：名称、类型、stable/beta 推荐版本、使用实例数、最新发现版本。
- Agent 详情：
  - 版本表：版本号、状态、发布时间、Package（架构/大小/SHA）、验证结果、使用实例数、操作（拉取制品、标记验证、发布到通道、弃用、拉黑）。
  - 发布对话框：选择通道、升级策略、灰度范围、通知选项。
  - 新增自定义 Agent：表单对应 9.2 字段。
- 租户管理员视图：每个 Agent 的本租户默认通道或固定版本、租户内灰度范围与回滚、使用实例数；只读查看平台版本状态与兼容矩阵。

#### 10.2.5 Runtime 版本（P0，超级管理员）

- 列表：版本、镜像 digest、tarball、兼容 Agent 范围、最低客户端版本、使用实例数、状态。
- 操作：发布、设为默认、弃用、拉黑；查看漏洞扫描结果（P1）。

#### 10.2.6 实例规格（P0）

- 字段：名称、CPU、内存、磁盘、GPU（P2）、沙箱等级（`standard` / `gvisor` / `kata`，见 8.6）、允许的目标类型、是否默认、可用项目范围（全部项目或指定项目）。
- 保存时校验：等级不得低于租户最低沙箱等级；等级为 `gvisor`/`kata` 时提示当前支持该等级的目标数量。

#### 10.2.7 生命周期策略（P0）

- 表单：存活时间（空闲超时，默认 120 分钟，可设 10 分钟 – 30 天或"不自动休眠"）、计入活跃的条件（待处理审批、CPU 阈值）、"保持唤醒"上限、休眠宽限、回收天数、回收前通知、回收前快照、归档保留天数、删除宽限期、定时快照（P1）、成员可调整范围。
- 可绑定到租户、项目、目标、规格；显示"生效策略预览"（继承后的最终值）。

#### 10.2.8 配额（P0）

- 租户级、项目级与成员级配额表；可修改成员默认配额（默认 3 个实例、2 个同时运行）与默认实例规格（默认 2C4G / 20GB）；成员列表中显示当前用量与上限；支持批量设置。

#### 10.2.9 模型网关、供应商与密钥（P0 / D-123 / D-136 / D-137）

- **内置模型网关（默认模型来源，D-123）**：管理自有供应商（多协议端点、官方厂商预设模板库与保存前探测，D-124a / D-125a）、外部连接器（CLIProxyAPI / New API / Sub2API / LiteLLM）、受控第三方供应商插件（D-134 / D-142）、模型目录与同步、路由组与实时健康/冷却面板、策略规则与干跑模拟器（D-127）、模型 API Key（虚拟 Key）。全部配置项支持直接修改与删除，并在同一事务内自动联动路由组、策略与虚拟 Key 引用（保持 fail-closed 安全边界，D-136 / D-137）。
- **兼容单连接供应商（`/model-providers`）**：作为兼容选项保留，支持修改协议类型与 Base URL 并自动触发实例同步（D-137）。
- 密钥只写不读，显示末 4 位与更新时间；项目级密钥在项目详情中由项目管理员维护（10.2.15）。

#### 10.2.10 用户（P0）

- 租户用户列表：账号、租户角色、所属项目、实例数、用量、状态、最后登录。
- 操作：邀请（邮件链接，邀请时可直接选择项目）、修改租户角色、分配 / 移出项目（批量）、停用（触发实例处理流程）、查看用户的实例与用量。

#### 10.2.11 审计日志（P0）

- 时间范围、操作者、资源类型、动作、结果筛选；详情抽屉；导出（P1）。

#### 10.2.12 系统设置（P0，超级管理员）

- 域名与外部访问地址、实例域名 `env_domain`（与平台同域时显示风险提示，见 7.7）、平台级 OIDC 配置与测试、SMTP、对象存储、镜像仓库、平台品牌（Logo、名称、主色）、平台默认语言与时区、`single_tenant_mode`、桌面端版本（各通道推荐版本与最低版本，11.9）。

#### 10.2.13 租户设置（P0，租户管理员）

- 基本信息：名称、slug（用于 URL，修改需二次确认）。
- 品牌：Logo（浅色 / 深色两版）、显示名、主色；实时预览，对比度不足时提示并自动回退（见 10.4）。
- 默认语言、默认时区。
- 单点登录：租户 OIDC 配置、测试、组声明到角色的映射；域名验证与自动加入（P1）。
- 安全策略：最低沙箱等级、出站网络策略、Break-glass 审批方式（修改后自动通知全体成员）、是否允许成员自行添加 Skill / MCP / Agent 插件。
- 套餐与用量：当前套餐、配额与用量（只读）。

#### 10.2.14 平台管理（P0，超级管理员）

- 平台概览：跨全部租户的全平台租户数与状态、全平台项目数与活跃用户数、全平台实例总数与按状态环形分布、运行中实例 CPU / 内存占用、近 7 / 30 天跨租户运行趋势与唤醒成功率、各租户实例与资源排行、平台底层组件状态明细（控制面数据库、任务队列、隧道网关、模型网关、对象存储、内置镜像仓库、镜像构建服务、平台资源池）、平台级告警（无默认 Runtime、被拉黑版本、停用中的租户、待审注册申请、组件降级、异常目标、失败实例与失败构建），以及待审批注册申请、Runtime 版本与 Agent 目录动态（通过只读聚合统计接口获取，不写跨租户列表查询审计）。
- 租户列表：名称、套餐、项目数、用户数、实例数、资源用量、状态；创建（同时指定首个租户管理员）、停用 / 恢复、更换套餐、配额覆盖。
- 进入租户视图：以超级管理员身份使用该租户的全部管理页面（项目、用户、机器、实例……），顶栏常驻"正在以超级管理员身份管理租户 X"提示；仍不能进入实例；全程审计。
- 全部项目 / 全部用户：跨租户的列表与搜索，可以跳转到对应租户视图中处理。
- 套餐定义：配额模板、项目数上限、可用规格、功能开关（P0 至少可编辑默认套餐）。
- 平台资源池（P2）：接入流程同 10.2.2，额外配置可使用的租户或套餐；最低沙箱等级固定不低于 `gvisor`（8.6.2）。
- 跨租户审计：按租户筛选。

#### 10.2.15 项目管理（P0）

- 项目列表：名称、成员数、实例数（按状态）、可用机器数、资源用量与配额、状态（正常 / 已归档）。
- 项目详情：
  - 成员：从租户用户中添加 / 移除，设置项目内角色（项目管理员 / 项目成员）；
  - 可用机器：显示租户共享机器与指定给本项目的机器，可在此处直接调整指定关系；
  - 实例：本项目全部实例（同 10.2.3，带项目过滤）；
  - 配额、生命周期策略覆盖、可用实例规格、项目级密钥；
  - 出站规则：项目级规则、放行申请及审批状态（8.6.7）；
  - Skill / MCP / Agent 插件：新增项目自用的 Skill 与 MCP，或调整、停用租户公用条目（含 Agent 插件）在本项目的下发方式（9.8）；
  - 归档 / 恢复 / 删除（删除要求无实例）。

#### 10.2.16 服务账号（P1，租户管理员）

- 列表：名称、角色、项目范围、scope、Key 数量与最近使用时间、状态、创建人。
- 操作：创建（选择角色、项目范围、scope、过期时间）、生成新 Key（仅显示一次）、轮换、吊销、停用；查看该服务账号的审计记录。
- 页面提供各语言 SDK 的接入示例代码片段（15.5）。

#### 10.2.17 Skill、MCP 与插件（P0，租户管理员；项目自用条目在项目详情中管理）

- 列表：名称、类型（Skill / stdio MCP / 远程 MCP / Agent 插件）、当前版本、适用 Agent、下发方式、各项目的覆盖情况、启用的实例数、状态。
- 新增：Skill 上传 zip 或填写 Git 仓库与提交；MCP 填写命令与安装来源，或 URL 与认证方式；认证信息从平台密钥中选择（6.5）。
- Agent 插件：上传 zip 或填写 Git 仓库与提交，选择适用的 Agent；展示审查摘要（命令、子 Agent、钩子及其命令、Skill、MCP Server、需要的环境变量与远程域名），为需要的环境变量选择平台密钥，确认远程域名加入出站白名单后发布；新版本同样先审查再替换。
- 详情：版本历史与 SHA-256、各项目的下发方式、使用中的实例；操作：发布新版本、设置下发方式、停用、拉黑。
- 启用远程 MCP 时提示把域名加入出站白名单（8.6.7）。

### 10.3 交互通用要求

- 所有异步操作展示进度与结果通知；破坏性操作二次确认。
- 多语言与多主题见 10.4。
- 列表支持服务端分页、排序、筛选，URL 可分享筛选状态。

### 10.4 多语言、主题与界面风格（P0）

**多语言**

- P0 同时支持简体中文（`zh-CN`）与英文（`en-US`）；从第一天起所有文案都走 i18n 资源，新增语言只需要添加语言包。
- 语言决定顺序：用户设置 → 租户默认 → 浏览器语言 → 平台默认（`zh-CN`）。
- 日期、数字、字节大小、相对时间按当前语言格式化；时间按时区显示，时区顺序为用户设置 → 租户默认 → 浏览器时区。
- 后端错误消息、邮件、站内通知按用户语言本地化；错误码不翻译。
- 验收：切换语言后界面没有遗漏的硬编码文案；CI 校验各语言包的 key 一致。

**主题**

- 明暗模式：浅色 / 深色 / 跟随系统。
- 色彩主题：默认中性灰主题（与 T3 Code 一致）外，至少再提供 4 个强调色主题；明暗模式与色彩主题可以独立组合。
- 租户品牌覆盖：租户主色覆盖主题的强调色；与背景的对比度达不到 WCAG AA 时自动回退到默认强调色，并在设置页提示。
- 偏好保存规则：Admin Web 与用户 Web 保存在用户账号中，多设备同步；桌面端以本机共享配置区为准（两种模式共用，11.4.6），平台模式登录后与账号偏好双向同步，以最后一次修改为准；未登录页面使用浏览器本地偏好；首屏没有主题闪烁。
- 所有颜色都来自设计令牌，与用户客户端（T3 Code 私有镜像）使用同一套令牌命名。

**界面风格**：SaaS 控制台风格，即侧边栏 + 顶栏（租户切换、⌘K 命令面板、语言与主题切换、通知、用户菜单）；列表统一提供空状态、加载骨架、错误态；状态用颜色 + 图标 + 文案共同表达，不只靠颜色。

---

## 11. 用户前端需求（基于 T3 Code 改造）

### 11.1 改造目标

T3 Code 本身就是"执行在环境、客户端远程控制"的架构，数据通道（RPC、WebSocket 订阅、终端、浏览器标签页流）不需要重写。按 [D-147](decisions.md) 定案，成员客户端不再拆分为互斥双模式或外挂独立“实例”概念，而是将平台托管算力统一建模为 T3 原生的**云端环境**，与桌面端**本机第一环境**共存于同一套环境体系（11.4.6、11.10）。改造重点是三件事：

1. **身份与连接源**：用 OpenGent 登录与平台托管连接源（`PlatformConnectionSource`）取代手动配对；环境 ID 由平台派生（D-118），会话凭据由平台按授权代签（见 7.3），被动访问不唤醒休眠环境（D-141）。
2. **环境融合与按需创建**：在 T3 原生 `AddEnvironmentDialog` 首卡薄插槽融入云端环境创建，并在明确云端工作意图时按“复用优先 → 无可用按默认规格新建”自动创建，严禁登录时静默创建。
3. **生命周期与跨信任域隔离**：在 `/settings/connections` 呈现完整云端环境行、侧边栏底部以单行轻量云状态胶囊 + Popover 感知状态与操作，把"唤醒中""已休眠""重建中"纳入连接状态，并以环境/信任域级硬护栏替代原双模式互斥过滤。

同一套代码产出三种形态：

- **用户 Web**（P0）：静态 SPA，由 Gateway 在 `https://{domain}/` 分发，无本机环境，仅展示已登录租户的云端环境。
- **Electron 桌面端**（P0）：默认以本机作为第一环境开箱即用，登录后叠加云端环境同屏共存（11.4.6、11.10）；安装包包含本地服务端。强合规企业可通过 MDM / 受管构建启用上游 `isLocalEnvironmentDisabled()` 关闭本机环境。
- **移动端 iOS/Android**（P1）：复用同一套 `@opengent/instances` 连接层与登录流程（移动端本身不运行 Runtime，无本机环境）；仅连接平台云端环境，不接入上游 Clerk / Relay（D-148）。

### 11.2 客户端改造点

| 编号 | T3 原行为 | 改造后 | 优先级 |
| --- | --- | --- | --- |
| C1 | 环境来自本机环境、手动添加的远程地址、配对链接/二维码、T3 Connect、Tailscale、SSH | 按端与环境来源整合（D-147）：桌面端保留本机第一环境与个人远程来源，登录 OpenGent 后通过平台连接源叠加云端环境（随事件流实时更新）；原生 `AddEnvironmentDialog` 通过首卡薄插槽融入“新建云端环境”，完整云端环境行落入 `/settings/connections`（不改上游 `SavedBackendListRow`）。Web 端无本机与本地 SSH，仅展示云端环境与新建云端表单 | P0 |
| C2 | 线路（route）类型为直连地址 | **不新增线路类型**（D-147）：云端环境经上游 `PlatformConnectionSource` + `BearerConnectionRegistration` 接入（桌面端与本机流独立保活后求并集发布）；Gateway 鉴权在 HTTP 与 WS 层注入 `X-OpenGent-Authorization`、`og_ticket` 与 `og_gw` Cookie，识别被动 `409 INSTANCE_UNAVAILABLE`（D-141）与 `503 INSTANCE_WAKING` | P0 |
| C3 | 无平台身份 | OpenGent 登录常驻账号菜单：Web 使用平台 Cookie；桌面端通过系统浏览器 OIDC + `opengent://` 深链回调，登录为可选能力、不阻断本机使用；移动端同桌面（P1）。运行中云端环境经 W1 核验后自动换取 T3 会话（`wake=false`）；平台登出只清除该平台账号的云端分区凭据、缓存与云草稿，**零影响本机第一环境** | P0 |
| C4 | 桌面端默认启动本地服务端（本地环境） | 桌面端**默认以本机作为第一环境**开箱即用，彻底取消首次模式二选一与双模式切换器（D-147）。本地服务端始终运行（除非企业 MDM/受管包启用上游 `isLocalEnvironmentDisabled()`），本机与云端环境通过 `PlatformConnectionSource` 双流并集共存于同一目录，数据与缓存按“个人分区 vs 云端分区（`og1:`）”隔离，并执行跨信任域项目/草稿/PR 护栏（见 11.4.6、11.10） | P0 |
| C5 | 无云端算力生命周期概念 | 在 `packages/opengent-instances` 实现 `InstanceDirectory`、云连接源、W1 核验与清理账本、`ensureEnvironmentAndStart`（含 W5）；界面层在 `/settings/connections` 呈现 `<OpengentCloudEnvironmentRows />`、侧边栏底部留单行云状态胶囊 + Popover，在 `AddEnvironmentDialog` 首卡薄插槽提供一键创建与配额自愈 | P0 |
| C6 | 添加项目时选择本机目录 | 本机环境保留本机目录选择；云端环境提供远程目录浏览（经 T3 文件系统 RPC，根目录限定为 `/workspace`）+ 新建项目（空目录 / Git 克隆） | P0 |
| C7 | Provider 设置页检测本机 CLI，可安装、升级、配置路径 | 按目标环境判断（D-131 / D-147）：**云端环境**依据 `ManagedPolicy` 展示全部已知 T3 Driver 目录卡片，已开通可启用并受 `/etc/t3code/policy.json` 锁定启动字段，未开通支持一键审批申请，个人订阅登录默认禁用（仅 D-129 平台总闸门 + 租户白名单放行）；**本机环境**保留上游行为，并可直接经 D-098 按服务端 `allow_model_virtual_keys` 策略一键接入平台模型，无需切换模式 | P0 |
| C8 | 附件与文件读写基于环境文件系统 | 复用；云端环境支持"上传到 Workspace"（P0）与"下载目录（打包 zip）"（P1） | P0 |
| C9 | 连接状态：已连接 / 重连中 / 线路冷却 | 增加"唤醒中（带 W2 预计秒数）/ 已休眠 / 已停止 / 升级中 / 快照中 / 重建中"；唤醒就绪后立即重连，不等待退避计时器 | P0 |
| C10 | 通知 | 复用 T3 的回合完成、等待审批通知，标注来源环境（本机 / 云端环境名）；点击直达对应线程，不再触发模式翻转；Web 使用浏览器通知，桌面端使用系统通知；移动推送 P2 | P0 |
| C11 | 自动更新与 `t3 update` 指向上游 | 关闭上游更新；桌面端自动更新指向 OpenGent 更新源（见 11.9）；平台最低客户端版本门禁（`OpengentUpdateGate`）在共存态下仅挂起云端连接源并内联提示，绝不锁死本机第一环境 | P0 |
| C12 | 上游遥测、第三方服务与崩溃上报 | 遥测默认关闭（D-112 / D-113），移除 PostHog、匿名 ID 与上游崩溃上报；云端环境与 Web 端严格禁用 T3 Connect / Clerk；桌面端本机个人环境的 T3 Connect 按 D-147 / D-148 阶段性保留为独立本机显式开关（默认关，首次开启弹窗告知第三方中继与模型虚拟 Key 风险），企业 `isLocalEnvironmentDisabled()` 受管包强制关闭 | P0 |
| C13 | 品牌 | 替换名称、Logo、关于页；保留 MIT 版权与许可声明；不得暗示上游背书 | P0 |
| C14 | 终端 | 复用，无需改造；M0 验证经 Gateway 与隧道透传的延迟 | P0 |
| C15 | 环境内浏览器标签页（无头 Chrome，流式查看） | 复用，无需改造；M0 验证流式画面经隧道的带宽与延迟 | P0 |
| C16 | MCP 端点供外部 Agent 接入 | 默认隐藏；租户策略开启后可见（P2，见 7.2） | P2 |
| C17 | 无 IDE 联动 | "在 VS Code 中打开"（Remote Tunnels 或 code-server） | P2 |
| C18 | Skill / MCP / 插件由用户在本机自行配置 | 按目标环境判断：云端环境展示生效的 Skill / MCP / Agent 插件，标注来源（租户 / 团队空间 / 自行添加）与下发方式，成员按环境开关，托管条目只读；本机环境保留上游行为 | P0 |

### 11.3 实例内 Runtime（T3 Code 私有镜像服务端）改造点

| 编号 | 改造 | 优先级 |
| --- | --- | --- |
| R1 | 网络：只监听 `127.0.0.1:{runtime_port}`；关闭 T3 Connect、Tailscale、配对链接与二维码展示等对外暴露功能 | P0 |
| R2 | 配对凭据代签：不再由 Runtime Agent 保管管理会话（T3 home 归 `agent` 所有，成员本人即可签发管理会话，保管它没有安全意义）。实例内的 `og-init` 以 `agent` 身份执行 `t3 auth pairing create --scopes …` 与会话吊销，只经 `og-runtime` 可访问的本地套接字接受这两种请求；`og-runtime` 自身不执行任何 `agent` 可控的文件（7.3） | P0 |
| R3 | 目录：T3 home 指向 `/home/agent/.t3`，Workspace 根目录为 `/workspace`，worktree 创建在 `/workspace` 下 | P0 |
| R4 | 文件系统 RPC 的可浏览根目录限定为 `/workspace` 与 `HOME`。说明：终端与 Agent 仍能访问 `agent` 用户可读的任意文件，这项限制只用于界面，真正的隔离依赖 `og-runtime` 用户与实例边界（见 6.5、13.1） | P0 |
| R5 | 活跃度：Runtime Agent 以 `orchestration:read` 订阅获得运行中的 run 与收尾工作；终端前台进程、浏览器标签页使用状态若无法从现有 RPC 获得，新增只读的活跃度 RPC | P0 |
| R6 | 排空（drain）：新增管理接口，进入排空后拒绝新的 run，等待在途事件与 outbox 提交完成后返回；之后 Runtime Agent 发送 SIGTERM | P0 |
| R7 | Provider 配置与 `ManagedPolicy` 由平台统一声明式下发（D-131）：`og-init` 在启动期写入只读 `/etc/t3code/policy.json` 锁定 `allowedDrivers`、启动参数与受管环境变量；`runtime-agent` 按 `ProviderRewriteSpec` 绑定回环占位凭据并热同步 `customModels` 与 `acpRegistry`；禁用 Runtime 内的未受管 CLI 安装与 `t3 update` 自更新 | P0 |
| R8 | 订阅登录：平台模式下默认禁用（隐藏入口、包装脚本拦截登录子命令、清理未授权凭据文件，见 6.5）；按 D-129 / D-131 支持经平台总闸门 + 租户开关按 Driver 白名单显式放开 | P0 |
| R9 | 受信签发方：接受平台私钥签名的短期令牌，通过 OAuth Token Exchange 直接换取 T3 会话（见 7.3） | P1 |
| R10 | 能力声明：在环境描述符中增加 `opengent` 能力字段（Runtime 版本、Runtime Agent 版本、平台特性开关），供客户端判断兼容 | P1 |
| R11 | 外部 MCP 客户端接入默认关闭，由 Runtime 设置控制（实例内 Agent 仍使用内部 `/mcp`） | P0 |
| R12 | 运行日志：stdout/stderr 只输出系统日志，不含会话正文、提示词与密钥，供节点日志采集。平台模式下跳过启动时的配对签发与打印（上游 `t3 serve` 会打印 `Token` 与 `Pairing URL`，`t3 start` 会把配对地址写入日志，位置 `apps/server/src/serverRuntimeStartup.ts`） | P0 |
| R13 | Skill / MCP / Agent 插件配置变更后，在 Provider 空闲时重建 Agent 会话以加载新配置，不打断进行中的回合（9.8） | P0 |

**不需要改造的部分**：线程事件日志、断线后按订阅补齐状态、回合在客户端离线时继续执行、检查点与回滚、终端、浏览器标签页、Git/PR 流程，均直接复用 T3 现有实现。

### 11.4 用户前端页面与交互

#### 11.4.1 首启体验、登录与云端环境创建引导（P0，按 D-147 更新）

- 首次启动（桌面端）：**无模式二选一拦路页**，直接进入本机第一环境（等同上游 T3 Code 体验）；侧边栏底部账号菜单与云状态胶囊提供轻量 OpenGent 登录引导。
- 平台登录：账号密码 / SSO；桌面端经系统浏览器完成登录后由 `opengent://` 回到应用，Web 端直接进入登录门禁。属于多个租户时可随时切换租户；未分配到任何团队空间时提示联系租户管理员。
- 零静默自动创建原则（D-147 / D-151）：登录平台后**不自动在后台静默创建云端环境**。`AddEnvironmentDialog` 首卡显式「新建云端环境」允许在已有环境外新增独立云端环境（不传规格由服务端解析租户默认规格，名称自动生成，规格/机器/镜像折叠高级选项）；Web 空状态一键开始、`CommandPalette` 在云端添加项目与草稿工具栏切云端等按需入口默认复用已有可用环境，提交前明确展示复用（含预计唤醒秒数）或默认新建结论并支持切换团队空间/改选候选，配 W5 幂等意图与按配额类型区分的就地自愈（并发/CPU/内存配额支持休眠并继续，总实例/存储配额引导清理管理）。

#### 11.4.2 云端环境列表与生命周期管理（P0，按 D-147 更新）

- 入口：
  - **完整管理行**：位于 `/settings/connections`（连接设置页），按 `<租户> · <团队空间>` 分组展示云端环境行（含自有与共享只读，复用 `<EnvironmentRow>`）；
  - **主工作区感知**：侧边栏底部保留**单行轻量云状态胶囊 + Popover**（展示运行/休眠数、创建与 W2 唤醒预计秒数、告警及快捷唤醒/休眠/新建入口），不再单独挂独立实例树。
- 展示字段：名称、所属团队空间、状态（带颜色与 W2 预计唤醒秒数）、规格、已安装 Agent、最后活跃、预计休眠/回收时间与配额提示（已用 / 上限）。
- 操作：唤醒并继续、休眠、重启、停止、升级、创建快照、重建、删除（宽限期内可撤销）、保持唤醒 N 小时、重命名、分享、设置（存活时间、Agent 版本、密钥绑定）。

#### 11.4.3 工作区（P0，主界面，沿用 T3 Code 布局）

- 侧边栏：按信任域隔离的项目（Workspace）与线程列表（同名本机与云端仓库分列显示，不跨信任域合并）；底部云状态胶囊。
- 主区域：线程视图（流式输出、工具调用、Diff、审批、模式切换、取消、重试、检查点回滚），输入框常驻当前执行环境标签（`本机` / `云端 · <团队空间>`）。
- 辅助面板：Diff 与 Git/PR（禁止跨信任域 `lendHostProject` 借用）、终端、环境内浏览器标签页、文件浏览与预览。
- 顶部状态：连接状态（已连接 / 重连中 / 唤醒中 / 已休眠 / 已停止 / 快照中 / 重建中）、Runtime 与 Agent 版本。
- 新建线程：按“当前环境 → 项目所属环境 → 上次使用 → primary”解析默认环境（云目标不可用时不静默回退本机），选择 Provider（Agent）、模型、权限模式、项目或 worktree。

#### 11.4.4 断线与恢复体验（P0）

| 场景 | 期望行为 |
| --- | --- |
| 网络抖动（< 30 秒） | 显示"重连中"，T3 连接驱动自动重连并通过订阅补齐线程状态，回合不中断 |
| 关闭浏览器/桌面端 | 回合在实例内继续；再次打开后看到完整结果 |
| 实例已休眠 | 明确进入实例继续工作时显示唤醒进度，就绪后连接；只读查看本设备已缓存的线程正文不算进入实例，不发起实例连接或唤醒；等待唤醒或就绪期间输入的草稿保留且绝不自动发送（D-151） |
| 实例升级/重启 | 显示"实例正在重启"，完成后自动重连；兼容旧单连接供应商运行时变更持久化 `model_restart_required_at` 并在环境行提示「重启后生效」与一键重启 |
| 多设备同时打开 | 各端实时看到同一线程的流式输出与状态；同源浏览器配置文件共享单一平台账号（以 Cookie 最后一次成功登录为准，身份变化重载同源页面；多账号请用独立浏览器配置文件） |
| 等待审批时离开 | 收到通知；回来后审批请求仍在 |
| 平台登录过期 / 会话吊销 | 刷新平台令牌后静默重连；刷新失败时引导重新登录，不丢失未发送的输入；云端 T3 会话被吊销时按 ENV-8 自动淘汰旧凭据重配（60s 冷却、最多 3 次，耗尽后展示手动重连入口） |

**休眠期间读历史（设计要求，非已验收能力）。** 对话的权威副本在实例；控制面与 Gateway 不缓存正文。仍有权访问的成员可在原设备只读查看已缓存的部分，并看到“已休眠”；新设备、缓存被清除或不完整时说明本机没有相应历史，不以后台连接、加载更多或预唤醒补齐。成员明确要求继续工作或读取未缓存历史时才请求唤醒；`Stopped` 仍需显式启动。客户端获知权限撤销或实例删除、或成员登出后，不再展示对应缓存并清理。用例见 [客户端融合方案 §7.5](plan-client-instance-environment.md#75-测试)。

#### 11.4.5 个人设置（P0）

- 个人模型 Key（写入平台密钥）、Git 凭据、实例默认设置、通知偏好、登录设备管理、个人 API Token（P1）、语言与时区、主题偏好（保存与同步规则见 10.4）。
- T3 自身的外观、快捷键等客户端偏好照常保留。

#### 11.4.6 环境级隔离与信任域边界（P0，按 D-147 取代原双模式切换）

桌面端取消模式切换器，本机第一环境与平台云端环境同屏共存，但所有数据、凭据、策略与跨环境操作严格按**信任域（个人分区 vs 平台租户分区）**硬隔离：

| 内容 | 本机第一环境 & 个人远程环境（个人信任域） | 平台云端环境（平台租户信任域） | 平台登出 / 换租户 / 撤权时 |
| --- | --- | --- | --- |
| 连接注册 | 桌面本机注册流 + 上游已保存线路 | `PlatformConnectionSource` 云子流（与本机流独立保活后求并集发布） | 仅移除受影响云条目，本机连接零中断 |
| 缓存与草稿 | 上游原存储键（本机磁盘 / 原草稿键） | `og1:` 物理分区（`H(平台 URL, 用户, 租户, 登录代号)` + 授权代号）+ `composerDraftStore` 按环境拆流 | W1 账本逐项清理云分区与云草稿；本机零触碰 |
| Agent 凭据与策略 | 本机 CLI 订阅登录 / 自配 API Key；按服务端 `allow_model_virtual_keys` 可选接入 D-098 | 平台凭据代换 + D-131 `ManagedPolicy`（R8 默认禁个人订阅，D-129 可配置放行） | 互不共享、互不传播 |
| 跨信任域交互 | 独立 `logicalProjectKey`、独立 PR 路由与 `peer_environment_links` | 独立 `logicalProjectKey`（按租户隔离）、禁止跨域 `needsLoadBalancing` / `lendHostProject` / `peerLink` | 严禁云任务失败回退到本机 |
| 系统设置（主题、语言、快捷键、通知偏好） | 本机共享配置区 | 与账号偏好同步 | 保留 |

- 强合规企业如需“纯云端”，以**服务端资源流向策略**（关闭 `allow_model_virtual_keys`、平台托管 Git 凭据与 MCP 永不下发本机、可选禁离线缓存）+ **OpenGent Web 或 MDM 启用 `isLocalEnvironmentDisabled()` 的受管桌面构建**实现，不做“登录后前端隐藏本机”的伪合规开关。
- 显式退出登录与切换账号（D-151）：弹窗确认并明示云端与本机隔离边界、以及未移除的本机/个人 SSH 模型 API Key 将继续计入原团队空间（提供「管理 API Key」直达入口）；退出登录默认勾选（可取消）在登出前移除当前账号在本机配置的组织模型条目并尽力吊销其 API Key（离线仅警告不阻塞登出）；切换账号强制清理旧账号本机组织模型条目并兜底剥离异账号残留，防止跨账号误计费。
- 后台回合通知照常送达，并标注来源环境；"清除数据"与卸载支持按个人数据 / 平台云缓存分别清理。

### 11.5 后台工作与休眠的协同

- 进行中的回合、终端前台进程、使用中的浏览器标签页都会阻止空闲休眠（见 5.3.1）。
- 成员可设置"保持唤醒 N 小时"，用于跑长时间的测试或后台服务（P0）；N 的上限由租户管理员设置（5.3.1）。
- 定时任务（P2）：由平台提供，控制面调度器在触发时间前唤醒实例，经 Runtime Agent 以成员身份创建线程并发送预设提示词。定时任务由平台实现，不依赖也不修改 Runtime。

### 11.6 上游同步策略

1. T3 Code 私有镜像是独立的**私有**仓库（`opengent7/t3code`，上游镜像加 OpenGent 改动；GitHub Fork 不能设为私有，因此不使用 Fork 功能），以 submodule 引入主仓库，保留上游历史；**当前上游同步基线、同步台账与合并检查步骤统一见 [`docs/runtime/dev-t3code-sync.md`](../runtime/dev-t3code-sync.md)**（自 D-140 起，常规无架构/边界变化的同步不再写入 `decisions.md` 或递增本 PRD 版本号）。源码子模块与 `runtime/Dockerfile` 的 npm 回退版本保持可追溯。注意 v0.0.45 不包含环境内浏览器标签页、细分权限范围与 `t3 auth pairing create --scope <scope>`（可重复），不能作为基线。
2. 改动优先放在新增包（`packages/opengent-*`）和少数扩展点（见 11.7），避免散落修改业务组件。
3. 客户端的 OpenGent 改动用构建期开关（例如 `OPENGENT_REMOTE=1`）控制，便于与上游行为对比回归。
4. 为改造点建立 E2E 回归用例（Playwright 覆盖 Web 与桌面端），每次合并上游后在真实实例上运行。
5. 遵守 MIT 许可证：保留 LICENSE 与版权声明；若移植 Synara 适配器，同样保留其版权声明。

### 11.7 扩展点清单

以下位置基于 T3 Code 公开文档整理，具体文件与接口以 M0 阅读源码为准。

| 扩展点 | 位置 | 改造内容 | 对应改造点 |
| --- | --- | --- | --- |
| 平台连接源与注册表 | `packages/client-runtime/src/connection/registry.ts`、`apps/web/src/connection/platform.ts` | 不新增线路类型；本机与云端双流并集发布（`latestLocal ∪ latestCloud`），注册表支持保留 `enabled` 与托管清理 | C2、C4、C9 |
| 分区持久化包装 | `apps/web/src/connection/storage.ts`、`composerDraftStore.ts` | 底部导出处薄装饰器包装：云端缓存、凭据、PR 路由与云草稿落入 `og1:` 物理分区与独立按键存储，本机直通原存储 | C4、11.4.6 |
| 平台登录与云环境底座 | `packages/opengent-auth`、`packages/opengent-instances` | 登录、令牌刷新、`InstanceDirectory`、W1 核验与清理账本、`ensureEnvironmentAndStart`（含 W5）、状态与默认目标纯函数 | C3、C5 |
| 主界面与设置薄插槽 | `apps/web/src/components/Sidebar.tsx`、`ConnectionsSettings.tsx`、`AddEnvironmentDialog.tsx` | 侧边栏底部单行云胶囊 + Popover；连接设置页独立渲染 `<OpengentCloudEnvironmentRows />`；添加环境对话框首卡薄插槽 | C1、C5 |
| 跨信任域护栏 | `sidebarProjectGrouping.ts`、`useDraftEnvironmentRouting.ts`、`ChatMarkdown.tsx`、`EnvironmentsMap.tsx` | 切断本机与云端间的逻辑项目合并、草稿负载均衡、`lendHostProject` PR 借用与 `peer_environment_links` | 11.4.6、11.10 |
| 桌面主进程 | `apps/desktop` | 本机服务端默认启用（MDM/受管包支持 `isLocalEnvironmentDisabled()`）、平台 Refresh Token 存钥匙串、云凭据按键 IPC、`opengent://` 深链、更新源 | C3、C4、C11 |
| 移动端 | `apps/mobile` | 登录与云端环境列表，复用 `@opengent/instances` | P1 |
| 服务端鉴权 | `apps/server/src/auth` | 管理会话引导、受信签发方 | R2、R9 |
| 服务端启动配置 | `apps/server` 启动参数与设置 | 监听地址、关闭对外暴露功能、Provider 路径、MCP 开关 | R1、R7、R11 |
| 排空与活跃度 | `apps/server` 编排模块 | 排空接口、活跃度 RPC | R5、R6 |
| 环境描述符 | `apps/server` | 增加 `opengent` 能力字段 | R10 |

### 11.8 客户端多语言与主题

- **现状（已交付）**：T3 Code 上游与私有镜像已具备统一的 i18n 基础设施（`apps/web/src/i18n/`），客户端主界面与 OpenGent 新增界面均已提供 `zh-CN` 与 `en-US`（P0），语言设置在"设置 → 通用 → 显示"与平台账号设置中保持一致，本地与平台模式共用（D-100 / D-142 结项）。同步上游时需核对 `i18n/` 与文案变更不回退。
- **主题**：客户端沿用 T3 Code 自身的外观设置；OpenGent 新增界面使用同一套设计令牌。租户品牌主色是否作用于客户端，按 T3 主题机制演进评估。

### 11.9 桌面端分发：签名与自动更新（P0）

**当前签名方案（D-087）**

| 平台 | 产物 | 要求 |
| --- | --- | --- |
| macOS | dmg（arm64、x64） | 使用稳定的自签代码签名身份，验证应用签名完整性与身份一致性 |
| Windows | NSIS 安装包（x64、arm64） | 使用自签证书完成 Authenticode 签名，验证签名完整性与发布者一致性 |
| Linux | AppImage（x64） | 发布 SHA-256 校验和与 GPG 签名 |

私钥、含私钥的证书容器与口令不得进入代码仓库、日志或构建产物；公开证书与 GPG 公钥可用于核对签名身份。本地构建材料保存在权限受限的专用目录或独立钥匙串；CI 签名使用密钥管理服务或云 HSM。D2 当前自签名方案已完成；CI 签名、签名包安装与自动更新的执行记录按实际结果维护，CI 验证证据单独跟踪，不以本地结果替代 CI 结果。

自签名可能引起 Gatekeeper / SmartScreen 的信任提示或被组织策略拦截；签发者不受系统信任不等于文件签名损坏，不能承诺免提示或自动更新一定成功。Apple Developer ID + Hardened Runtime + `notarytool` 公证 / staple，以及 Windows Azure Trusted Signing / EV 证书，保留为未来按公众信任需求选用的扩展，不作为当前 M3 / D2 的前置条件（D-087）。

**自动更新**

- 复用 T3 Code 现有的桌面更新机制（M0 确认，预计是 electron-updater），更新清单与安装包放在对象存储。
- **更新源部署方式**：
  - SaaS：由 OpenGent 平台运营方托管更新源 `https://updates.{domain}`（对象存储 + CDN）。
  - 私有化：平台自带更新源，由 Gateway 在 `https://{domain}/downloads/desktop/{channel}/` 分发，文件来自平台对象存储；离线安装包（12.4）附带当前版本客户端。
  - 客户端登录后从平台读取更新源地址；本地模式（未登录）使用 OpenGent 官方更新源，可以在设置中关闭自动更新。
- 通道：`stable` / `beta`；支持按百分比分批推送。
- 强制更新：客户端版本低于 Runtime 版本要求的最低客户端版本（9.6）时，阻止连接实例并提示更新。
- 更新包校验：macOS 依赖代码签名校验，Windows 校验 Authenticode 签名且发布者一致。
- Admin Web：超级管理员在系统设置中查看已发布的客户端版本，设置各通道的推荐版本与最低版本。

### 11.10 桌面端本机第一环境与云端环境共存（P0，按 D-147 修订；本机环境仅桌面端）

- 桌面端默认以**本机作为第一环境**开箱即用：在用户电脑上运行 T3 本地服务端，Agent CLI 由用户自己安装与登录，**可以使用个人 Claude / ChatGPT 订阅账号**；也可通过原生“添加环境”自行添加个人远程环境（SSH / 配对；上游 T3 Connect 按 D-147 / D-148 阶段性保留为仅作用于个人环境的独立本机显式开关、默认关，严禁用于云端环境与 `isLocalEnvironmentDisabled()` 纯云端受管构建）。未登录平台时，平台不参与、数据全部留在本机（用户主动开启上游 T3 Connect 时会话流量经第三方中继 `relay.t3.codes` 为显式选择的例外，首次开启须明确告知独立上游账号、第三方中继及条款/可用性依赖），遥测默认关闭（D-112 / D-113）。
- 只有桌面端提供本机第一环境；用户 Web 由平台分发，无本机环境，仅展示云端环境。移动端（P1）无本机环境，复用同一套云端环境连接层、不接入上游 Clerk / Relay；手机或其他设备跨网连接 NAT 后的本机个人环境沿用上游兼容 T3 客户端与个人 T3 账号（D-148）。
- **零模式切换器，自然共存**：登录 OpenGent 后，当前租户的云端环境经 `PlatformConnectionSource` 双流并集直接叠加进统一环境体系，无需首次二选一或来回切换模式；登出、切换租户、平台不可达或客户端版本低于平台最低要求（`OpengentUpdateGate`）均只影响云端环境作用域，**绝不阻塞、锁死或清理本机第一环境的数据与工作**。
- **环境级硬隔离与企业纯云端**：本机环境（个人信任域）与云端环境（平台租户信任域）的缓存、凭据、草稿、项目分组、PR 路由严格分区隔离，见 11.4.6。实例内默认禁止个人订阅账号（6.5 / R8）与 D-131 `ManagedPolicy` 仅约束云端环境；本机环境接入平台模型网关（D-098）无需切换模式，直接受服务端 `allow_model_virtual_keys` 策略管控；本机同时启用模型虚拟 Key 与 T3 Connect 时仅做双向风险告知（桌面开启 T3 Connect 与 Admin Web `allow_model_virtual_keys` 开关旁分别提示），不在非受管个人桌面端引入前端软禁用伪合规开关（D-148）。需要设备级“纯云端”的企业走 OpenGent Web 或通过 MDM / 受管安装包启用上游 `isLocalEnvironmentDisabled()` 禁用本机环境。

---

## 12. 平台自身部署

### 12.1 组件清单

| 组件 | 镜像 | 副本 | 有状态 |
| --- | --- | --- | --- |
| opengent-server | `opengent/server` | ≥ 2（HA） | 否 |
| opengent-gateway | `opengent/gateway`（内含静态资源与 Tunnel Hub） | ≥ 2（HA） | 否 |
| PostgreSQL | 官方镜像或外部托管 | 1 / HA | 是 |
| Redis（按需） | 官方镜像或外部托管；Gateway 单副本时可不部署，多副本时必需 | 1 / 哨兵 | 是 |
| 对象存储 | MinIO 或外部 S3 | 1 / 外部 | 是 |
| 镜像仓库 | 外部（Harbor / ACR / Docker Hub）；可选内置 | - | - |
| opengent-operator | `opengent/operator`（安装在执行目标集群） | 1（选主） | 否 |
| opengent-node | 二进制 / 容器（安装在主机） | 每主机 1 | 否 |
| 桌面端更新源 | SaaS：对象存储 + CDN；私有化：Gateway 分发平台对象存储中的文件（11.9） | - | 是（对象存储） |

### 12.2 Docker Compose 部署（P0，单机/试用/小团队）

- 提供 `deploy/compose/docker-compose.yml` 与 `.env.example`，包含 server、gateway、postgres、minio；redis 作为可选 profile。
- 一条命令启动：`docker compose up -d`；首次启动自动迁移数据库、创建超级管理员，生成的初始密码写入 `bootstrap.initial_password_file` 指定的文件（权限 0600，已存在则拒绝覆盖），日志只记录文件路径；也可以通过 `bootstrap.admin_password` 预置密码。首次登录强制改密，初始密码不得进入日志。生产模式（默认）下还必须配置持久的 Access Token 签名密钥 `auth.signing_key`，未配置时拒绝启动；只有开发模式（`OPENGENT_MODE=development`）允许临时签名密钥并在日志中输出初始密码。
- TLS：内置 ACME（Let's Encrypt）或挂载证书；也可置于用户自有 Nginx 之后。
- 可选"同机 Docker 目标"：勾选后在本机安装 Node Agent，平台即可在本机创建实例，用于试用。
- 备份：提供 `backup.sh`（pg_dump + MinIO 同步）。
- 验收：在一台 4C8G Linux 主机上 10 分钟内完成部署并创建第一个可对话的实例。

### 12.3 Kubernetes（Helm）部署（P0）

- Chart：`opengent`，依赖可选子 Chart（PostgreSQL、Redis、MinIO），生产推荐使用外部托管服务。
- 关键 values：
  ```yaml
  global:
    domain: agents.example.com
    tls: { enabled: true, secretName: opengent-tls }   # 或 cert-manager
  server: { replicas: 2, resources: {...} }
  gateway:
    replicas: 2
    ingress: { className: nginx, previewWildcard: true }
  postgresql: { enabled: false, external: { dsn: ... } }
  redis: { enabled: false, external: { addr: ... } }
  objectStorage: { endpoint: ..., bucket: opengent, existingSecret: ... }
  secrets: { masterKeySecret: opengent-master-key }
  localTarget: { enabled: true, namespaces: og-* }    # 同集群作为执行目标，一并安装 Operator
  ```
- 要求：Ingress 支持 WebSocket 与长连接超时配置；Gateway 的 Tunnel 端点需要透传客户端证书（使用独立 LoadBalancer Service 或 TLS passthrough）。
- 升级：`helm upgrade` 自动执行数据库迁移（Job），支持滚动升级不中断已有 WebSocket 以外的请求；WS 断开后由客户端重连。
- 验收：在 K8s 1.27+ 上 `helm install` 后 15 分钟内可用；server/gateway 任一副本被删除，服务不中断（WS 自动重连）。

### 12.4 离线/内网部署（P1）

- 提供离线安装包：平台镜像、Operator 镜像、Node Agent 二进制、Runtime 镜像与 tarball、常用 Agent Package。
- 支持私有镜像仓库与私有 npm 镜像。
- 客户端（T3 私有镜像）离线构建：上游 Web 构建插件 `t3code:third-party-licenses` 会在构建时从 `raw.githubusercontent.com` 下载 SPDX 许可证数据，离线 / 内网构建前需要预先填充该插件的缓存；在需要代理的网络中构建时设置 `NODE_USE_ENV_PROXY=1`（Node 内置 `fetch` 默认不读代理环境变量）。

---

## 13. 安全、隐私与合规

### 13.1 威胁与对策

| 威胁 | 对策 |
| --- | --- |
| 成员 A 访问成员 B 的实例 | 两层鉴权：Gateway 校验平台身份与实例归属，T3 Runtime 只接受本实例签发的会话凭据（每个实例的签名密钥独立）；每实例独立子域名；实例间网络隔离（NetworkPolicy / icc=false / Linux 用户隔离） |
| T3 会话凭据泄露 | 单独持有 T3 凭据无法访问实例（还需平台层凭据）；T3 权限范围对成员本人不构成边界（6.5），实例访问以 Gateway 平台层为准；成员凭据不含 `access:write`；优先使用 DPoP 绑定凭据；成员停用、移出项目、项目归档、实例转移或删除时经 Runtime Agent 吊销 |
| 成员借助 Runtime 提权到平台身份 | Runtime Agent 以独立用户 `og-runtime` 运行，隧道证书等平台凭据放在其 `0700` 目录；`og-runtime` 不执行 `agent` 可控的文件；配对代签由 `og-init` 经受限套接字完成；Gateway 转发前移除平台凭据头与 Cookie，Runtime 看不到平台令牌 |
| Agent 执行恶意命令逃逸到宿主 | 分级沙箱（见 8.6）：L1 非 root、drop 所有 capabilities、seccomp、只读根文件系统；L2 gVisor 用户态内核；L3 Kata 轻量虚拟机；租户可设最低等级；SSH 目标标注弱隔离 |
| 实例内读取其他密钥 | 模型 Key 默认代换，实例内只有占位凭据（6.5）；其余每实例只注入绑定的密钥；密钥在 tmpfs；文件浏览根目录受限（只防界面，终端仍可读取 `agent` 用户可读的文件，见 6.5） |
| 实例内进程滥用凭据代换端点 | 只接受本实例证书、只代换本实例绑定的供应商；实例停止或解绑后立即失效；按实例限流并写访问指标（不含正文） |
| 外部 Agent 经 MCP 端点操控实例 | `/mcp` 默认在 Runtime 关闭并由 Gateway 拒绝；开启需租户策略（P2） |
| 控制面泄露密钥 | 信封加密存储；主密钥不入库；API 只写不读；访问审计 |
| 执行目标被冒充 | 注册令牌一次性 + mTLS 证书绑定 target/node ID；证书可吊销 |
| K8s API 直连凭据泄露（8.3.1 模式 B） | 只接受受限 ServiceAccount，平台提供最小权限 RBAC 清单并校验多余权限；凭据信封加密、只写不读；支持轮换；凭据使用写审计 |
| 节点被攻破后横向访问控制面 | 隧道只允许预定义的指令集；Node 证书仅能访问本节点相关资源；密钥按实例按需下发 |
| 端口预览被利用做钓鱼/窃取 Cookie | 预览使用独立域名；预览访问同样需登录并校验归属；Cookie 不跨域 |
| 管理员越权查看成员数据 | 默认无访问路径；Break-glass 需原因、限时、审计，默认通知所有者，可设为需所有者审批，审批方式变更时全员通知 |
| 供应链（Agent 版本被投毒） | 版本发布前验证；固定 SHA-256；拉黑机制；镜像漏洞扫描 |
| 实例出站访问敏感内网 | 出站默认拒绝 + 白名单；私有地址段默认拒绝，云元数据地址不可放行（8.6.7） |
| 成员在自己实例中托管恶意页面，攻击其他实例或平台会话（跨实例 CSRF、Cookie 覆盖） | 独立实例域名；`og_gw` 为 host-only 并绑定实例；状态变更请求必须携带请求头凭据；平台 Cookie 使用 `__Host-` 前缀；用户内容以附件或沙箱 CSP 返回（见 7.7） |
| 同一租户不同项目的实例共用机器，互相攻击 | 实例间网络隔离；租户可设最低沙箱等级；不互信的项目指定专用机器（6.8.7）；高等级工作负载调度到专用节点池（标签与污点） |
| 租户 A 的实例攻击同一节点上租户 B 的实例 | 租户机器只归属一个租户，默认不跨租户共享；P2 平台资源池强制最低沙箱等级 `gvisor`（8.6.2）；租户间网络隔离（K8s 每租户独立命名空间 + NetworkPolicy，Docker 每租户独立网络） |
| 恶意或被投毒的 Skill / MCP / Agent 插件在实例内执行代码、窃取数据 | 新增条目限于租户管理员与项目管理员（Agent 插件只限租户管理员，发布前审查组件摘要，钩子单独列出）；项目级远程 MCP 的域名需要走出站放行审批（8.6.7）；版本固定 SHA-256 / 版本号；可拉黑并在下次同步时移除；MCP 远程域名受出站白名单约束；全部写审计（9.8） |
| 用户越权访问未加入的项目 | 创建实例、查看实例、使用项目级密钥都校验项目成员关系；移出项目时停止其在该项目中的实例 |
| 跨租户数据泄露（代码缺陷导致查询漏带 `tenant_id`） | 所有租户作用域资源带 `tenant_id` 并由上下文注入；PostgreSQL 行级安全（RLS）兜底；跨租户访问测试纳入发布回归 |

### 13.2 数据分类

| 数据 | 存储位置 | 控制面可见 |
| --- | --- | --- |
| 账号、租户、实例元数据、策略 | PostgreSQL | 是 |
| 密钥 | PostgreSQL（加密） | 仅解密注入时 |
| 线程事件日志、Workspace 文件、Git 检查点、CLI 登录态、T3 会话记录 | 权威副本在实例持久卷；控制面不保存明文 | 否 |
| 成员已获准读取的线程列表与对话片段（§11.4.4） | 可缓存在该成员设备的客户端资料中；不另存 Workspace 文件、终端回放、检查点或凭据。不上传作跨设备历史库 | 否 |
| 快照（上一行数据的打包） | 平台对象存储，只存实例级数据密钥信封加密的密文（P0，5.3.7） | 否（不保存明文、不解包、不解析；只在恢复时向目标实例下发数据密钥） |
| Runtime 系统日志 | 节点/采集系统 | 是（不得含会话正文、提示词、密钥） |
| 模型网关可选内存态与扩展数据（D-122 / D-129：租户显式开启的规则 PII 脱敏映射、内容路由特征、决策模型摘要，以及经平台/租户开关显式启用的正文日志/归档或扩展能力） | 默认仅 Gateway 进程单请求内存与按租户隔离的有界随机 HMAC 密钥（不落盘、不入库、不进日志与账本）；经 D-129 开关显式开启正文日志/归档时按租户策略持久化并受 RLS 隔离 | 默认否（仅在租户开启对应开关时由 Gateway 处理或按配置落盘；明文密钥与凭据始终不入日志与归档） |

### 13.3 合规

- 遵守开源许可证要求：T3 Code 与 Synara 为 MIT，需保留版权与许可声明；发布物（客户端安装包、Runtime 镜像）附第三方许可证清单。
- 各 Agent CLI 的使用条款由租户自行确认。平台模式下默认禁止使用个人订阅账号（6.5），从默认配置上规避"在服务器上使用个人订阅"的条款风险；按 D-129 经平台/租户开关显式放开时，相应条款与数据合规责任由开启方租户承担。

---

## 14. 非功能需求

| 类别 | 指标 | 目标值 |
| --- | --- | --- |
| 规模 | 单套控制面管理实例数 | ≥ 2,000（P1 目标 10,000） |
| 规模 | 同时在线 WebSocket 连接 | ≥ 10,000（Gateway 水平扩展） |
| 规模 | 接入执行目标/节点数 | ≥ 50 目标 / 500 节点 |
| 性能 | Gateway 增加的延迟 | P95 < 20ms（同地域） |
| 性能 | 首次创建实例（镜像已缓存） | P95 < 60s |
| 性能 | 唤醒 | Docker P95 < 15s；K8s P95 < 30s（PVC 可快速挂载时） |
| 性能 | 平台 API | P95 < 200ms（列表 < 500ms） |
| 可用性 | 控制面 + Gateway（HA 部署） | 99.9% / 月 |
| 可用性 | 控制面故障时 | 已建立的实例连接在 Gateway 正常时继续可用（路由表缓存）；生命周期操作暂停 |
| 可靠性 | 实例数据 | 休眠/唤醒/升级/重启/故障重试/重复重建不得损坏已持久化数据；恢复来源持续保护至数据恢复成功，验收见 5.3.7 |
| 可靠性 | 控制器 | 所有操作幂等，重复执行无副作用 |
| 可观测 | 指标 | 控制面、Gateway、Node Agent、Operator、Runtime Agent 均暴露 Prometheus 指标 |
| 可观测 | 链路 | 元数据级 OTLP 导出（已按 D-133 / D-134 实现，遵循 GenAI Semantic Conventions，默认仅导白名单元数据）；创建/唤醒全链路 Trace 尚未实现（见 D-105） |
| 兼容 | 浏览器 | Chrome/Edge/Firefox/Safari 最近 2 个大版本 |
| 兼容 | 桌面端 | macOS 12+、Windows 10+、Ubuntu 22.04+ |
| 兼容 | 执行目标 | K8s / K3s 1.27+；Docker 默认路由模式 28+（API 1.48+，显式 internal 模式仍兼容 24+）；Linux 内核 5.10+、systemd、cgroup v2；裸金属与 KVM 型 VPS；容器型 VPS（OpenVZ/LXC）仅支持 SSH 模式 |
| 可维护 | 平台升级 | 无需停机（Helm）；数据库迁移向前兼容一个版本 |
| 国际化 | 语言 | 简体中文与英文均为 P0（用户客户端范围见 11.8） |
| 主题 | 外观 | 浅色 / 深色 / 跟随系统 × 多个色彩主题，支持租户品牌主色（P0，见 10.4） |
| 多租户 | 隔离 | 任何租户的 API 请求都不能读取或修改其他租户的数据；跨租户访问测试纳入每次发布的回归用例 |

---

## 15. 接口设计

### 15.1 约定

- 前缀 `/api/v1`；JSON；时间 RFC 3339 UTC；ID 带前缀（`tnt_`、`prj_`、`usr_`、`tgt_`、`nod_`、`ins_`、`snp_`、`sec_`、`pln_`、`sa_`、`skl_`、`mcp_`、`agt_`、`op_`）。
- 分页：`?page_size=&page_token=`；返回 `next_page_token`。列表接口支持可选参数 `include_total=true`，返回 `total_size`；结果超过 10,000 行时返回估算值，并带 `total_size_estimated: true`。
- 租户：租户作用域的接口通过 `X-OpenGent-Tenant` 头（或路径中的 `{tenant}`）指定当前租户，服务端校验成员关系；请求体中的 `tenant_id` 一律忽略。租户管理类接口（`/tenants/{tenant}/…`）使用路径参数；租户内资源（项目、机器、实例、密钥等）一律通过请求头指定租户，不在路径中重复。
- 错误格式：
  ```json
  { "error": { "code": "QUOTA_EXCEEDED", "message": "运行中实例已达上限 2", "details": { "limit": 2 } } }
  ```
- 生命周期操作使用 `POST /resource/{id}:action` 风格，返回 `202` + Operation。同步例外（直接返回结果，不产生 Operation）：租户 `:suspend` / `:resume`（只改租户状态；停用连带的实例停止由控制器异步完成，进度在各实例上体现）与实例 `:connect`（返回一次性配对凭据，见 7.3）。新增同步例外须在本条登记。
- 幂等：写操作支持 `Idempotency-Key` 头。
- 全部接口以 OpenAPI 3 描述，Admin Web 与三种语言的 SDK 都由其生成（15.5）。因此每个接口都必须有稳定的 `operationId`、`tags`、请求 / 响应示例与错误码说明。

### 15.2 平台 API（主要）

对外 API 契约唯一权威来源为 [`server/api/openapi.yaml`](../../server/api/openapi.yaml)（早期设计初稿已归档于 [archive/plan-api-and-data-model.md](../archive/plan-api-and-data-model.md)）。

### 15.3 Gateway 实例代理

运行时路由规则、两层鉴权、模型代换与 MCP 代理详述见 [`docs/runtime/arch-gateway-auth.md`](../runtime/arch-gateway-auth.md)；需求口径见 7.2、7.3。

### 15.4 隧道与内部协议（gRPC，摘要）

隧道消息与内部协议唯一权威来源为 [`server/proto/`](../../server/proto/)；架构与通信路径见 [`docs/runtime/arch-platform.md`](../runtime/arch-platform.md)。

### 15.5 SDK（P1）

为方便其他系统对接平台，提供 Go、Python、TypeScript 三种语言的官方 SDK。

**覆盖范围**

- 覆盖平台 API（`/api/v1`）的全部对外接口：租户与成员、项目、机器、实例与生命周期、快照、密钥、出站规则、Agent 版本、审计查询、用量等。
- 不包含实例内 T3 Runtime 的 RPC（由 T3 客户端负责）与内部隧道协议。
- 超级管理员专用接口单独放在 `platform` 子模块，普通对接方默认看不到。

**功能要求**

| 能力 | 要求 |
| --- | --- |
| 认证 | 支持服务账号 API Key 与个人 API Token（6.2）；支持从环境变量 `OPENGENT_API_KEY`、`OPENGENT_BASE_URL` 读取；可指定租户（对应 `X-OpenGent-Tenant`） |
| 类型 | 请求、响应、枚举、错误码都有完整类型；ID 使用带前缀的字符串类型 |
| 错误 | 统一错误类型，包含 HTTP 状态、`code`、`message`、`details`、`request_id`；可按 `code` 判断 |
| 分页 | 提供自动翻页的迭代器（基于 `page_token`） |
| 异步操作 | 生命周期操作返回 Operation 对象，提供"等待完成"方法（轮询或订阅 SSE，可设超时） |
| 事件流 | 封装 `/events/stream`，支持断线重连 |
| 重试与幂等 | 网络错误、`429`、`5xx` 按指数退避自动重试；写操作自动带 `Idempotency-Key`，重试时保持不变 |
| 超时与取消 | Go 用 `context.Context`；Python 同时提供同步与异步（`async`）客户端；TypeScript 支持 `AbortSignal` |
| 运行环境 | Go 1.23+；Python 3.10+；TypeScript 同时支持 Node.js 18+ 与浏览器 |

**生成、版本与发布**

- 三种 SDK 都从 `openapi.yaml` 生成底层代码，再加一层手写的易用封装（认证、分页、等待操作、重试）；生成代码不手改。
- 版本规则（**见决策 D-101**）：1.0 之前平台、Helm Chart、桌面端与三种 SDK 统一跟随 T3 Code 基线版本号（`0.1.x`），不再独立维护 `1.x` 主版本线；每个版本附变更说明与兼容性提示。
- 发布渠道：Go module、PyPI（包名 `opengent`）、npm（包名 `@opengent/sdk`）；离线部署包（12.4）附带三种 SDK 的发布产物。
- 文档：每种语言提供 README、接口参考文档（由代码生成）与示例，示例至少包括"创建实例并等待运行""批量查询项目实例""管理出站规则"。

**质量要求**

- CI 检查 SDK 生成代码与 `openapi.yaml` 一致；`openapi.yaml` 变更后自动生成并提交 SDK 更新。
- 三种 SDK 共用一套契约测试用例，在 CI 中对测试环境运行，覆盖认证、分页、错误、等待操作、重试与幂等。

---

## 16. 数据模型（PostgreSQL 主要表）

所有租户作用域的表都带 `tenant_id` 并启用 `FORCE ROW LEVEL SECURITY`；项目作用域的表同时带 `tenant_id` 与 `project_id`。权威表结构以 [`server/internal/store/migrations/`](../../server/internal/store/migrations/) 为准（早期草图已归档于 [archive/plan-api-and-data-model.md](../archive/plan-api-and-data-model.md)）。

---

## 17. 推进计划与优先级

### 17.1 推进计划

各阶段按依赖关系推进，不设固定工期；一个阶段的完成标准全部满足后才算完成，可以并行的阶段已注明。M0–M3 全部完成即首个可用版本（17.2 P0 清单）。

| 阶段 | 状态 | 目标 | 主要交付 | 完成标准 | 前置 / 并行 |
| --- | --- | --- | --- | --- | --- |
| **M0 技术验证** | 已完成 | 验证核心假设 | 1）容器内以 `agent` 用户运行 `t3 serve`（只监听 127.0.0.1）+ Claude Code / Codex；2）T3 Web 与桌面端经简易子域名反向代理访问容器内 Runtime，流式线程、审批、Diff、终端、浏览器标签页可用；3）独立用户进程创建带权限范围的配对凭据，不含 `access:write`；4）停止 / 启动容器、打包卷再恢复后，线程、检查点、CLI 会话可恢复；5）gVisor 下 T3 Runtime、无头 Chrome、Agent CLI 可用；6）出站代理方案（DNS + SNI）与 Agent CLI 兼容；7）桌面端双模式切换与数据分区可行；8）确认 11.7 扩展点、端口与配置项 | 以上结论写入 `docs/design/research-t3code-poc.md`，改造清单确认；桌面签名方案按 11.9 / D-087 确认 | 无 |
| **M1a 平台基础** | 已完成 | 认证、租户、项目、Docker 实例端到端跑通 | 认证与 RBAC（超级管理员 / 租户管理员 / 项目管理员 / 项目成员）、多租户基础（租户创建 / 停用、默认套餐、租户 OIDC、RLS）、项目与项目成员、通知（站内信、邮件）、执行目标（Docker）+ Node Agent + 隧道、机器可见范围、实例 CRUD 与基础生命周期（含删除宽限与撤销）、Gateway 两层鉴权与实例域名隔离（7.7）、Agent 目录与 Runtime 版本、Docker Compose 部署 | Compose 环境中跑通：超级管理员建租户 → 租户管理员建项目、接入 Docker 机器、邀请成员 → 成员创建实例并通过 T3 Web 对话 | M0 |
| **M1b 治理能力** | 已完成 | 补齐 P0 治理与 Admin Web | 出站白名单（Docker）与项目级审批、Skill 与 MCP 两级条目与下发、租户公用 Agent 插件（9.8）、三级配额、三作用域密钥与模型供应商、实例规格、生命周期策略与空闲休眠 / 访问唤醒、审计、i18n 与主题框架、Admin Web P0 页面、用量计量采集 | 10.2 中 P0 页面可用；出站默认拒绝生效；空闲休眠与唤醒满足 G5 | M1a |
| **M2 K8s / K3s 与数据可靠性** | 已完成 | Kubernetes 目标、统一 Provider 接口与沙箱平台、平台 Helm 部署、快照与重建 | 统一 Provider 接口、实例主动隧道与一致性测试（8.1、8.8.3）；模型凭据代换（6.5）；快照格式 v2（5.3.7）；OpenSandbox 与 E2B 兼容驱动（P1，8.8.2）；Operator + CRD（含 K3s）、K8s API 直连模式（kubeconfig / API Server 地址 + Token，自动部署集群内组件）、PVC / NetworkPolicy、出站白名单（K8s / K3s）、gVisor（K8s / K3s）、快照 / 重建 / 恢复（5.3.7）、同集群模式、Helm Chart（平台与 Operator）、Gateway 多副本隧道路由 | 8.3.3 验收通过（含 4C8G 单节点 K3s）；重建后数据恢复验收通过（5.3.7）；Docker、K8s 两种模式通过 Provider 一致性测试；模型凭据代换下真实回合可用且实例内没有真实 Key；快照 v2 只上传变化的块、删除任意快照不影响其他快照 | M1a；可与 M1b 并行 |
| **M3 用户前端** | 核心已实施（D-147 在线/真机验收待补，见 `plan-client-instance-environment.md` §7.5 / §10） | T3 Code 改造版 Web 与桌面端 | C1–C15、C18、R1–R8、R11–R13；平台代签的 Runtime 会话；统一本机第一环境与云端环境共存（11.10，D-147 修订）；自签名与自动更新（11.9，D-087） | 11.4.4 的断线与恢复场景全部通过；签名安装包可安装并自动更新；休眠历史只读与 §10 真机项实测收口 | M0；可与 M1、M2 并行，联调依赖 M1a |
| **M4 SSH 与生命周期完善** | 已完成 | SSH Host 与长期未用回收 | SSH 主机接入与实例实现、长期未用回收 + 回收快照 + 归档恢复、成员离职处理 | 8.5.4 验收通过；回收后在保留期内恢复成功 | M1b |
| **M5 增强** | 基本完成（移动端延期，见 D-100） | P1 功能 | 移动端（**已延期，见 D-100**）、受信签发方（R9）、gVisor（Docker）、定时快照、版本自动验证门禁、`scheduled` / `canary` 升级策略、Break-glass、OIDC 国内 IdP、用量报表、审计员角色、个人 API Token 与服务账号、Skill / MCP"仅允许托管条目"策略、Go / Python / TypeScript SDK（15.5）、租户自助注册与多套餐、域名验证、租户删除与数据导出、离线部署包、客户端 i18n（已交付，见 D-142） | 按功能逐项验收 | M0–M3 |
| **M6** | 已完成（未做项见 D-100） | P2 功能 | 平台资源池（跨租户共享机器，强制 gVisor）、Kata 沙箱、SSH 目标 bubblewrap 增强（不单独实施，见 D-100）、LLM 代理、更多 Agent 适配器、端口预览、定时任务、MCP 端点、自定义镜像、IDE 联动、只读分享 | 按功能逐项验收 | 按需 |
| **M7** | 已完成（Vercel 付费套餐待验） | P2 沙箱平台扩展 | 更多沙箱平台驱动（8.8.2）：Vercel Sandbox、Daytona、`cubesandbox` / `space` 独立驱动（D-128）；平台侧出站白名单直连（`egress=platform`） | 各驱动通过 Provider 一致性测试；`research-sandbox-providers.md` 平台表复核更新 | M2 |
| **M8+ 持续迭代** | 进行中 | 深度治理与客户端融合 | 内置 Magpie 模型网关深度对齐与全量联动（D-123–D-137）、远程 MCP Gateway 代理与安全扫描（D-126 / D-134）、Runtime 自动登记与统一 `ManagedPolicy`（D-131）、客户端云端环境融合（`plan-client-instance-environment.md`，D-147 核心已实施并通过三模型审核）、Compute Fleet（§8.9，治理基线与两阶段路线已由 D-149 定案） | 按各专项方案与决策逐项验收 | M2 / M3 / M6 |

§8.9 的 Compute Fleet 是 M2 统一 Provider 和 M1b 治理能力之上的后续规划，依赖相应目标的接入与数据保留能力；不回填已完成的 M2/M6/M7，不改变首版 P0 清单，其共享主机/独立实例模型、租户 BYOC 归属、两阶段路线（Phase 1A K8s / Phase 1B 单云 Docker VM）与管理员分级回收治理已由 D-149 定案。本机缓存只读验收是 M3 客户端的后续改进，不依赖 Fleet。Admin Web 导航分组重排与双层概览补齐（含租户操作列表 `listOperations`、租户系统状态 `getSystemStatus` 与超级管理员平台概览 `getPlatformOverview`）属 M1b 已交付控制台之上的体验改进，不影响已有阶段的验收结论。

### 17.2 P0 功能清单（首个可用版本）

1. 本地账号 + 通用 OIDC 登录（平台级与租户级）；RBAC（超级管理员 / 租户管理员 / 项目管理员 / 项目成员）；多租户用户与租户切换；通知（站内信、邮件）。
2. Docker Host 与 Kubernetes / K3s 执行目标接入（K8s 支持 Operator 与 API 直连两种模式）、节点状态、封锁/排空。
3. 沙箱隔离：L1 加固基线（全部目标）、沙箱等级字段与调度过滤（gVisor：K8s / K3s 为 P0，随 M2；Docker 为 P1，随 M5）。
4. 实例：创建、启动、停止、休眠、唤醒、重启、删除（宽限期与撤销）、保持唤醒、钉住。
5. 空闲自动休眠；显式授权入口唤醒，普通被动入口不触发唤醒（D-141）。
6. Agent 与 Provider 目录（覆盖范围按 §18.2 第 10 项与 D-131）、Runtime 自描述自动登记、发布与回滚、拉黑。
7. Runtime 版本与基础镜像管理、兼容约束。
8. 实例规格、生命周期策略、三级配额、租户 / 项目 / 成员密钥与模型供应商；模型 Key 默认代换，真实 Key 不进入实例（6.5）。
9. 审计日志。
10. Gateway：两层鉴权、实例子域名代理（HTTP/WS）、唤醒协议、隧道、限流、多副本、泛域名证书。
11. Admin Web：10.2 中标注 P0 的全部页面。
12. 用户 Web + Electron（基于 T3 Code）：平台登录、云端环境（平台托管实例）与统一环境管理、远程线程（流式、审批、Diff、检查点、终端、浏览器标签页、文件浏览与上传）、断线重连与唤醒、通知。
13. 部署：Docker Compose、Helm（平台 + Operator）。
14. 多租户与项目：租户创建 / 停用 / 恢复、默认套餐与配额覆盖、租户设置（品牌、语言、时区、安全策略）、平台管理页面（含进入租户视图、跨租户项目与用户）；项目与项目成员、三级配额；机器租户共享 / 指定项目；RLS。
15. 多语言（简体中文、英文）与多主题（明暗 × 色彩主题 + 租户品牌主色），覆盖 Admin Web 与客户端中 OpenGent 新增的界面。
16. 实例域名与 Cookie 隔离（7.7）；用量计量采集（6.9）。
17. 出站网络默认拒绝 + 白名单，含项目级放行申请与租户管理员审批（8.6.7）；快照、重建与恢复（5.3.7）。
18. 桌面端：本机第一环境与云端环境共存（11.10，D-147 / D-148）、自签名与自动更新（11.9，D-087）；云端环境默认禁止个人订阅账号（6.5，可按 D-129 / D-131 显式开关放开）。
19. Skill 与 MCP：租户公用 / 项目自用两级条目、默认启用 / 可选（项目可停用租户公用条目）、成员按实例开关、同步下发与拉黑；Agent 插件：租户公用、发布前审查、成员按实例选择（9.8）。

---

## 18. 风险与评审决策台账

### 18.1 风险与落地状态

| 风险 | 影响 | 应对与落地状态 |
| --- | --- | --- |
| T3 Code 内部机制与本文假设不一致（签发接口、监听端口、排空能力、桌面端远程共存） | 改造量增加 | **已验证落地**：M0 PoC 逐项实测（`research-t3code-poc.md`），后续已收敛至上游原生 `ManagedPolicy`（D-131）与 D-147 统一扩展点 |
| T3 Code 上游迭代快且基本不接受大功能贡献 | 合并冲突、维护成本高 | **已落地**：基线升至 `0.1.x`；按 D-140 锁定固定提交与同步台账（`dev-t3code-sync.md`），改动收敛在 `opengent/` 独立包与薄插槽，配 `scripts/t3code-preflight.sh` 门禁 |
| 浏览器标签页流、终端经多层代理与隧道后体验下降 | 体验下降 | **已缓解**：M0 实测验证；隧道流式转发不缓冲正文；部署文档建议 Gateway 与执行目标同地域部署 |
| 泛域名 DNS 与证书在部分内网环境难以落地 | 部署受阻 | **已缓解**：支持自备泛域名证书与内网 DNS（`ops-deploy-helm.md`）；路径前缀模式留作 P2 评估 |
| gVisor 与 Agent CLI 自带沙箱（seccomp/bubblewrap）、无头 Chrome 叠加后不兼容或性能超预期 | L2 无法默认启用 | **已验证落地**：M0/M2 实测通过（`research-t3code-poc.md` §4.5、`ops-k8s-target.md`）；L2 保留 Chrome 沙箱、关闭 Agent 内层命名空间依赖并由平台出站白名单统一管控；L2 为可选等级 |
| Kata 需要节点支持硬件虚拟化，VPS（尤其云主机）通常不开放嵌套虚拟化 | L3 覆盖率低 | **已落地**：Node Agent 上报 `FormFactor` 与 `/dev/kvm` 检测结果并由调度器自动过滤；运维文档给出裸金属/嵌套虚拟化指引 |
| 容器型 VPS（OpenVZ/LXC）无法运行 Docker、gVisor、Kata | 部分用户的主机无法接入 | **已落地**：Node Agent 自动识别 `container-vps` 形态，预检拦截并引导改用 SSH 模式 |
| Agent CLI 服务条款限制服务器部署或共享 | 合规风险 | **技术门控已落地（法务外部确认）**：默认只用 API Key、禁止个人订阅账号（6.5）；按 D-129 / D-131 / D-145 显式开启个人订阅或原生订阅网关时强制条款确认（`tos_accepted`）并记审计，由开启方承担上游条款责任 |
| 出站默认白名单影响开发体验（依赖安装、访问文档站点失败） | 成员抱怨、效率下降 | **已落地**：内置预设覆盖常用源；Admin Web 拦截记录可查并支持一键发起/审批放行（`EgressPage` `allowFromBlock` + 项目级审批） |
| 自签名缺少系统公有信任，Gatekeeper / SmartScreen 或组织策略可能拦截 | 安装与更新需按目标系统策略验证 | **已缓解**：`scripts/desktop-dev-signing.sh` 核对签名完整性与身份一致性；公共可信证书与公证作为未来可选扩展（11.9，D-087） |
| 平台模式默认禁止订阅账号只能做到检测与审计，无法完全阻止 | 个别成员绕过 | **已端到端落地**：包装脚本 + `og-init` 凭据文件检测与自动清理 + 控制面 `scrubPersonalSubscriptionCredentials` 追加审计并通知实例所有者与租户管理员；显式放开按 D-129 / D-131 白名单审计管控 |
| K8s 网络存储挂载慢导致唤醒超时 | 体验下降 | **已缓解**：运维文档推荐本地 SSD StorageClass 与镜像预热；客户端 W2 展示预计唤醒秒数与实时进度 |
| SSH 目标隔离弱 | 安全风险 | **已落地**：Admin Web `TrustedHostBadge` 弱隔离提示、引导按项目收窄可见范围与改用 Docker/K8s；并按 D-149 明确排除出平台资源池与 Compute Fleet 公共共享主机池 |
| 注入到实例内的 API Key 可被成员读取 | 密钥泄露 | **核心已落地（Git 临时凭据留 P1）**：模型 Key 默认经 Gateway 代换（`/p/`、`/m/`），真实 Key 不进入实例；远程 MCP 支持 Gateway 代理零密钥入沙箱（D-126）；Admin Web `SecretDialog` 与成员端 `OpengentInstanceSecretsPanel` 均明示直接注入密钥在实例内可读风险 |
| 模型请求经 Gateway 代换转发，Gateway 故障或拥塞影响所有实例的模型调用 | 回合失败、体验下降 | **已落地**：Gateway 支持多副本 HA 与无缓冲流式转发；暴露延迟/错误指标；支持按租户/供应商切回直接注入（平台池禁用） |
| 单节点本地卷故障 | 数据丢失 | **已落地**：定期快照与 D-068 恢复来源跨操作持续保护；运维文档推荐 K8s 网络存储或 RAID |
| 长连接经过多层代理（LB/Ingress/Gateway/隧道） | 断线频繁 | **已落地**：统一心跳与超时配置；客户端 W3 断线重连、409 恢复与事件补发 |
| 各 Agent 的 Skill / MCP / 插件目录与配置格式不同，且随版本变化 | 下发失败或 Agent 升级后失效 | **已落地**：Runtime Agent 按 Agent 独立适配层；`og-init selfcheck` 覆盖全部 D-131 核心预装 CLI 与 `capability_adapters` 目录就绪检查，并纳入 §9.4 / D-144 版本验证门禁 |
| SDK 与 API 演进不同步，或接口描述不完整导致生成的 SDK 难用 | 对接方体验差、出现不兼容 | **已落地**：三语言 SDK 从 `openapi.yaml` 自动生成并由 CI `make api-compat`、`make t3code-sdk CHECK=1` 与契约测试守卫 |
| 客户端全量翻译涉及上游组件，合并上游时易产生文案或运行冲突 | 合并上游冲突或文案遗漏 | **已落地**：统一 i18n（`zh-CN` / `en-US`，11.8、D-142）；`@opengent/i18n` 与 `t3code/apps/web/src/i18n/locales.test.ts` 对全量翻译键做 1:1 机械校验防回退 |
| 独立实例域名提高私有化部署门槛（额外域名、DNS 与证书） | 部署受阻 | **已落地**：私有化允许同域降级（Admin Web `sameSite.ts` 含兄弟子域检测并标注风险、服务端/Gateway 生产启动输出同站告警）；SaaS 多租户通过 `http.require_distinct_env_domain=true` 启动期强制独立可注册域名（7.7） |
| 平台资源池（P2）强制 gVisor，部分 Agent 或无头 Chrome 在 gVisor 下不兼容 | 资源池能力受限 | **已落地**：M0 实测网关型 Agent 与无头 Chrome 可用；`ProviderDefinition.GVisorSupported` 与实例策略在平台资源池自动禁用不兼容的账号型/守护类驱动并写入实例告警，Admin Web `PoolPage` 展示兼容说明引导租户改用自有机器 |
| 桌面本机个人环境开启上游 T3 Connect 导致流量经第三方中继及与 D-098 模型虚拟 Key 叠加（D-148） | 第三方可用性/数据流向风险 | **已落地**：仅作用于个人环境、默认关闭；桌面端首次开启弹窗明示第三方中继与虚拟 Key 风险，Admin Web `allow_model_virtual_keys` 旁同步风险提示；保留 `OPENGENT_T3_CONNECT_IN_LOCAL_MODE` 编译期总闸门，强合规走关闭虚拟 Key + Web / `isLocalEnvironmentDisabled()` 受管包 |
| Compute Fleet 共享主机共同故障域与无计费期云账单失控（D-149） | 多实例共损或费用超支 | **设计基线已定案（实施前遵守）**：明确共享主机存在共同故障域；首期采用租户 BYOC + 管理员配置物理硬上限控费，自动缩容止步于排空停机保盘、主机退役删盘一律人工确认并受 D-068 唯一副本硬拦截；Eval 严禁触发自动扩缩或删盘（D-144） |

### 18.2 评审决策台账（当前无待决项）

已决定的问题：

| # | 问题 | 决定 | 见 |
| --- | --- | --- | --- |
| 1 | 租户模式 | 多租户 SaaS 为主，私有化通过 `single_tenant_mode` 开关实现 | 6.8 |
| 2 | 每成员实例上限与默认规格 | 默认 3 个实例、2 个同时运行、2C4G / 20GB，租户管理员可修改 | 6.6 |
| 3 | Workspace 粒度 | 一个实例多个 Workspace，与本地 Codex、Claude Code 一致 | 3.1 |
| 4 | 订阅登录 | 平台模式默认禁止个人订阅账号，桌面端本地模式可以使用；2026-12-07 调整为支持按平台/租户显式开关在平台模式放开（D-129） | 6.5、11.10 |
| 5 | 出站网络策略 | 默认白名单，租户管理员维护规则与预设 | 8.6.7 |
| 6 | Break-glass | 默认仅通知；租户管理员可改为需所有者审批，修改后全员通知 | 7.3 |
| 7 | 数据驻留 | 快照存平台对象存储，支持重建后恢复 | 5.3.7 |
| 8 | 桌面端分发 | 当前采用自签名，公共可信证书与公证为未来可选扩展（D-087）；更新源 SaaS 由运营方托管，私有化由 Gateway 分发 | 11.9 |
| 9 | 语言与技术栈 | Go + Gin + PostgreSQL，Redis / MQ 按需；Admin Web 与 T3 Code 同栈 | 4.4 |
| 10 | Agent 覆盖 | 原定 Claude Code、Codex、OpenCode、Cursor；2026-12-08 调整为按 T3 Code `ProviderDriverKind` 能力分类管理：Runtime 核心镜像在 `claude-code`、`codex` 基础上首批扩展预装 `opencode`、`pi`、`antigravity`（`agy` CLI，非网关/OAuth 模式受 D-129 开关管控）；长尾/ACP 与 CVE 应急覆盖走 `og-init` 摘要校验安装；`cursor`、`kiro`、`fx`、`muse` 暂不预装进默认镜像（见 D-131） | 9.2、9.6 |
| 11 | 项目内角色 | 项目管理员提前到 P0 | 3.2 |
| 12 | 实例域名 | SaaS 由平台运营方注册管理，私有化由部署方提供 | 7.7 |
| 13 | 托管沙箱平台 | 允许接入；2026-10-17 调整为：保留自研 K8s / K3s 为主线，统一 Provider 接口随 M2 为 P0，首批 OpenSandbox 与 E2B 兼容驱动为 P1（M2），其余平台按 8.8.2 排期（D-046，原"不在前期范围"作废） | 8.8 |
| 14 | 本机与云端环境关系 | 早期 M3 为双模式切换；2026-12-15 经 D-147 修订为**取消用户侧双模式切换器**，桌面端以本机为第一环境、登录后叠加云端环境共存，按环境与信任域硬隔离，强合规纯云端走服务端资源流向策略 + Web / MDM `isLocalEnvironmentDisabled()` | 11.4.6、11.10、D-147 |
| 15 | 出站白名单的项目级权限 | 项目管理员可以申请租户白名单之外的放行规则，经租户管理员审批后只对该项目生效；收窄立即生效 | 8.6.7 |
| 16 | SDK 与服务账号的优先级、Python 版本 | P1，随 M5（首个正式版本）交付；Python SDK 支持 3.10+ | 15.5、6.2 |
| 17 | Skill 与 MCP 的管理方式 | 租户公用 + 项目自用两级条目，下发方式为默认启用 / 可选，成员始终可以按实例开关；P0 | 9.8 |
| 18 | 实例无活动后的存活时间 | 租户管理员设置，默认 120 分钟，可设 10 分钟 – 30 天或"不自动休眠"（可由套餐禁止）；项目可覆盖，成员可调整但不超过上级生效值 | 5.3.1 |
| 19 | K8s 接入方式 | Operator 与 API 直连两种模式都为 P0；API 直连支持 kubeconfig 与"API Server 地址 + CA + Token" | 8.3.1 |
| 20 | T3 Code 私有镜像基线 | 上游 main 固定提交（M0 使用 nightly 标签 `v0.0.46-nightly.20261010.2922`），正式标签发布后切换 | 4.3.3、11.6 |
| 21 | Agent 插件的管理方式（2026-10-13） | 与 Skill / MCP 类似：租户管理员提供租户公用插件，成员按实例选择是否使用；新插件默认"可选"；项目可调整下发方式或停用；P0 | 9.8 |
| 22 | 项目管理员能否新增项目自用的 Agent 插件（2026-10-13） | P0 不允许：插件钩子会在 Agent 事件中自动执行命令，新增限于租户管理员；项目管理员只能调整租户公用插件在本项目的下发方式 | 9.8 |
| 23 | 首批支持插件的 Agent（2026-10-13） | Claude Code 与 Codex；2026-10-15 调研确认 OpenCode 使用 JS/TS 插件，Cursor 支持 Agent Plugins / Cursor 插件格式（D-040）；两者仍需独立适配与安装验证，完成前不显示插件能力 | 9.8 |
| 24 | 沙箱平台的出站控制、模板构建与 SaaS 开放方式（2026-10-17） | 出站全部经实例隧道回到平台出站代理（`egress=tunnel`），平台侧只放行 Gateway，带宽由平台承担；模板由控制面用租户的平台凭据按目标构建；SaaS 托管的沙箱平台默认关闭，由超级管理员在套餐中开放、租户管理员显式开启 | 8.8.3、8.8.4 |
| 25 | 模型凭据代换的优先级（2026-10-17） | 从 P2（LLM 代理）提前到 P0，随 M2 交付最小版：只覆盖模型 API，平台侧只改写认证头；虚拟 Key、路由与用量仍由模型网关方案负责（D-057） | 6.5 |
| 26 | 快照格式（2026-10-17） | M2 改为切块格式 v2：按内容切块、按实例去重、只上传变化的块；不做跨实例去重；v1 快照保留可恢复（D-058） | 5.3.7 |
| 27 | 模型网关读取正文元数据与进程形态（2026-10-21） | 默认只在模型网关路径的内存中读取固定白名单的协议元数据（D-076），并允许在内存中解析与改写正文以做跨协议转换（D-078）；网关作为插件挂在 `cmd/gateway` 的代换监听上，实例内不用虚拟 Key（D-077）。2026-12-07 调整为：正文日志/错误回显、网关工具/内容能力与策略/扩展限制均改为默认保守的平台/租户可配置开关（D-129），关闭开关时同步物理清除历史留存字段（D-142） | 6.5、6.9 |
| 28 | 本机个人环境跨网连接方式（2026-11-21；2026-12-15 结项） | 阶段性沿用上游 T3 Connect，暂缓自建经 Gateway 的个人环境中继（D-148，修订 D-108）：仅桌面端个人环境提供独立显式开关（默认关），云端环境、平台实例（`T3CODE_OPENGENT_PLATFORM=1`）、Web 与 `isLocalEnvironmentDisabled()` 纯云端受管包强制禁用，保留编译期总开关 `OPENGENT_T3_CONNECT_IN_LOCAL_MODE`；手机跨网连个人本机沿用上游 T3 客户端，OpenGent 移动端仅支持云端环境；首次开启 T3 Connect 与 Admin Web `allow_model_virtual_keys` 旁做双向风险告知，不在非受管桌面造前端软禁用伪合规开关；上游停服/条款不可接受/安全事件或 OpenGent 立项移动端连本机需求时触发重评；保持 D-144 桌面本地验证内循环独立 | 11.10、D-108、D-144、D-147、D-148 |
| 29 | Compute Fleet 的首期阶段、云账号和隔离单位（2026-12-15 结项） | 确立“共享主机 + 独立实例”模型（D-149，细化 D-114）：主机池化共享、保留 §6.8.7 互不信任项目专用主机可选项，隔离单位为成员独立实例（独立 Runtime / 子域名 / 持久卷 / 网络与资源硬配额），`SSH Host` 排除出 Fleet 公共托管主机池；数据模型挂接 `ExecutionTarget`，首期开放**租户内跨项目公共共享 + 租户自带云账号（BYOC）**（跨租户平台资源池维持 P2 + D-072 + 强制最低 `gvisor`）；首期分两阶段推进（Phase 1A 先做已有 K8s/K3s 独立实例扩缩，Phase 1B 再做单云单地域 Docker Host 托管 VM，唯一首发云厂商/地域与数据处理方于 1B 前置 ADR 锁定）；Eval MVP 继续仅用静态租户目标与配额（D-144） | 6.8.7、8.6.2、8.9、D-072、D-114、D-144、D-149 |
| 30 | 云主机运行、闲置磁盘及快照费用归属与自动回收授权（2026-12-15 结项） | 按云账号归属实行管理员分级治理与“开停/销毁分离”（D-149）：BYOC 由租户承担云账单并由租户管理员管控，平台资源池由平台承担底层账单并由超级管理员管控（§6.9 独立标记）；无计费期间采用物理硬上限（最大主机数/规格/磁盘容量）与云侧预算告警控费，全量动作审计并记录触发来源；在管理员预设硬上限与空闲阈值内，允许成员唤醒自动开已停原主机、整机全空闲自动排空停机保盘，新建付费 VM 默认手动并允许显式预授权；主机退役与云盘销毁一律由对应管理员手动确认且受 D-068 唯一副本与恢复源硬拦截（严禁闲置或对账差异自动删盘）；非 D-068 受保护的普通历史快照允许管理员配置保留天数/份数轮转；Eval 严禁触发 Fleet 自动扩缩或删盘（D-144） | 5.3.7、6.9、8.9、D-068、D-114、D-144、D-149 |
| 31 | 模型网关层接入社区订阅认证插件的治理与 Eval 授权（2026-12-13） | 产品负责人拍板允许租户管理员批准使用（D-144）：保持禁通配符、不放开 D-099 原生共享订阅；新增平台委托开关 `allow_tenant_subscription_plugin_approval`（默认关）+ 租户精确 `spec@version` 与 `integrity` 摘要批准 + Eval 只追加批准表 `plugin_eval_approvals`（默认单路由并发 1、变更即撤销、结构性排除出 `RuntimeVerification`）。本决议确定平台/租户技术治理边界，具体供应商服务条款与法务合规责任由批准方按供应商承担 | 6.5、13.3、D-142、D-144 |

当前无待决问题（`#1–#31` 已全部确认并收口；Compute Fleet 进入 Phase 1B 实施前，将另立前置 ADR 锁定唯一首发云厂商、地域与数据处理方）。活跃方案 [plan-client-instance-environment.md](plan-client-instance-environment.md) §9 的全部 19 项细化确认项均已随 [D-151](decisions.md) 定案收口（其中 `9.10`/`9.14`/`9.16`–`9.18` 定案暂缓并作为后续独立需求立项），该方案当前仅继续追踪 §7.5/§10 真机/在线实测验收与 M5 移动端页面。

---

## 附录 A：关键时序

创建实例、休眠与唤醒（含被动 409 与显式唤醒）、空闲休眠三条关键时序见 [arch-platform.md](../runtime/arch-platform.md) 与 [spec-instance-state-machine.md](../runtime/spec-instance-state-machine.md)（历史初版时序归档于 [archive/plan-execution-runtime.md](../archive/plan-execution-runtime.md)）。

## 附录 B：参考

- T3 Code（MIT）：https://github.com/pingdotgg/t3code
  - 架构概览：`docs/internals/overview.md`
  - 远程架构：`docs/internals/remote.md`
  - 环境鉴权：`docs/internals/environment-auth.md`
  - 远程访问使用说明：`docs/user/remote-access.md`
- Synara（MIT，界面设计与 Provider 适配器参考）：https://github.com/Emanuele-web04/synara
- AionUi（Apache-2.0，备选方案）：https://github.com/iOfficeAI/AionUi
- Agent Client Protocol（ACP）：多 Agent 统一接入协议，AionUi 用其对接多数 CLI Agent；P2 可据此为 T3 实现通用适配器。
- OAuth 2.0 Token Exchange（RFC 8693）：受信签发方方案的参考标准。
- OAuth 2.0 DPoP（RFC 9449）：T3 会话凭据可选的持有证明机制。
