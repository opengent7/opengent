# 文档索引与维护约定

> 状态：有效
> 最后核对：2026-12-08（基线提交 47f44c91；新增并转入 `进行中` 的 `design/plan-runtime-provider-catalog.md`，同步决策 D-131、D-074 修订与 PRD v1.51）。此前 2026-12-03（基线提交 89901416；同步最近 PR 对应的运行时规范、运维手册、PRD v1.44 与决策 D-118 / D-119）。此前 2026-12-02（基线提交 13de2009；Admin Web 导航分组重排与平台 / 租户双概览方案完成并移入 archive，同步更新 `guide-admin-platform.md`、`guide-admin-tenant.md` 与 PRD v1.43）。此前 2026-11-30（新增 `design/plan-admin-web-console.md`，草稿）。此前 2026-11-27（基线 829ba380；更新 PRD 规划入口）。此前 2026-11-22（`design/plan-client-instance-environment.md` 扩展为需求与方案，仍为草稿）。此前 2026-11-21（新增 `design/plan-client-instance-environment.md`，草稿）。此前 2026-11-13（v0.1.7 发布记录已标记完成并归档；运行时发布文档继续保留为有效手册）。此前 2026-11-07（新增 `runtime/ops-release.md`，D-101；同日 M6 执行计划完成并移入 archive，D-100）。此前 2026-11-06（D-099：ChatGPT 订阅账户方案暂缓）。此前 2026-11-06（D-098：成员自助 SSH 机器方案废弃）。此前 2026-11-06（新增 `design/plan-model-gateway-chatgpt.md`，D-096；自定义镜像方案完成并移入 archive）。此前 2026-11-05（模型网关方案完成并移入 archive，D-095）。此前 2026-11-05（M3 客户端与 T3 Code 国际化 P0 两份计划完成并移入 archive；同日成员自助 SSH 机器方案完成并移入 archive）。此前 2026-11-02（新增 `design/plan-member-ssh-targets.md`：成员自助接入 SSH 机器，P1–P4、P6 核心实现已落地，SSH 安装通知与 P5 成员客户端待后续）。此前 2026-10-31（CI7 账号无关项已沉淀到 `runtime/ops-image-build.md`；自定义镜像方案仍有沙箱私有仓库与独立构建机验收，继续保留在 `design/`）。此前 2026-10-30（公网中继方案真实环境验收通过并移入 archive）。此前 2026-10-29（M7 计划已完成并移入 archive、沙箱平台调研标为有效）。此前 2026-10-26（基线提交 3fe1e41f；更新桌面自签名方案、PRD v1.31 与 D1 / D2 状态；其余索引沿用原核对记录）。此前 2026-10-25（基线提交 a9a48d58；plan-m3-client、plan-model-gateway-plugins、plan-api-and-data-model、plan-execution-runtime 的状态按已合并工作核对，均仍有未完成项，保留在 design/）。此前同日（基线提交 03bd57ec；M4、M5 计划已完成并删除：有效内容并入 runtime/（spec-lifecycle-policy、spec-instance-state-machine、ops-ssh-target、guide-admin-tenant、arch-platform），M5 未做的客户端全量翻译与移动端在 plan-m6-p2.md 第九节"待办"）。此前同日（基线提交 45a44050；索引补上 ops-offline-bundle.md，状态列按各文档抬头更正：plan-custom-images、plan-m7-sandbox-drivers、plan-t3code-i18n、plan-e2b-public-relay；PRD 版本 v1.30）。此前 2026-10-24（基线提交 d7954b22；新增 plan-m7-sandbox-drivers.md）。此前 2026-10-23（基线提交 19e8520；新增 ops-image-build.md，自定义镜像 CI3）
> 关联代码：全仓库

## 一、核心原则：少写文档，写了就要可信

1. **能写在代码旁的不写进 `docs/`**。接口以 `server/api/openapi.yaml` 为准，协议以 `server/proto/` 为准，表结构以迁移 SQL 为准，启动命令写在各子项目的 `README.md` 里。`docs/` 只写这些载体表达不了的东西：为什么这样设计、跨组件怎么协作、出了事怎么处理。
2. **一个主题只有一篇文档，直接改，不新增**。不写"v2 方案""补充说明""会话总结"这类文件；执行日志写在 PR 描述和提交信息里，不进 `docs/`。
3. **按生命周期分类，只分两类**：设计期文档说的是"打算怎么做"，运行时文档说的是"现在是什么样"。看目录就能知道该不该信。

## 二、目录结构

```text
docs/
├── README.md          # 本文件：索引 + 约定
├── design/            # 设计期：需求、方案、调研、决策日志
├── runtime/           # 运行时：契约语义、原理、运维、使用指南
└── archive/           # 已完成或已废弃、但仍有追溯价值的设计期文档
```

| 目录 | 回答的问题 | 和代码的关系 | 维护方式 |
| --- | --- | --- | --- |
| `design/` | 要做什么？为什么这样做？准备怎么做？ | **领先于代码**，允许和现状不一致 | 需求按版本演进；方案做完就离开这个目录（见 §五） |
| `runtime/` | 系统现在是什么样？怎么部署、排障、使用？ | **跟随代码**，和代码不一致就是 bug | 改代码的同一个 PR 里同步更新 |
| `archive/` | 当时为什么这么做？ | 不再维护 | 只读 |

不再单独设 `specs/`、`plans/`、`records/`、`research/`、`runbooks/` 等目录，文档类型用**文件名前缀**区分。

## 三、文件命名

文件名格式为 `<前缀>-<kebab-case 英文主题>.md`，中文标题写在 H1 里。

| 目录 | 前缀 | 类型 | 示例 |
| --- | --- | --- | --- |
| `design/` | `prd-` | 产品需求设计文档 | `prd-opengent.md` |
| `design/` | `plan-` | 实施方案（某个功能怎么落地、怎么验收） | `plan-k8s-operator.md` |
| `design/` | `research-` | 调研与选型（含 PoC 结论） | `research-t3code-poc.md` |
| `design/` | — | 决策日志，**全仓库只有一个文件** | `decisions.md` |
| `runtime/` | `spec-` | 契约语义：状态机、错误码、权限矩阵、租户隔离、隧道协议语义 | `spec-instance-state-machine.md` |
| `runtime/` | `arch-` | 已实现的技术原理与关键时序 | `arch-gateway-auth.md` |
| `runtime/` | `ops-` | 部署、升级、备份、排障手册（给运维和开发者） | `ops-deploy-helm.md` |
| `runtime/` | `guide-` | 使用指南（给管理员和成员） | `guide-admin-targets.md` |

数量控制：`runtime/` 下同一个前缀超过 8 篇时，先考虑合并，再考虑拆子目录。

## 四、状态抬头（三行）

所有文档在 H1 后紧接：

```markdown
> 状态：有效
> 最后核对：2026-10-10（基线提交 abc1234）
> 关联代码：server/internal/lifecycle/、server/api/openapi.yaml
```

| 状态 | 含义 | 适用 |
| --- | --- | --- |
| `草稿` | 编写中或评审中，不可依赖；可加括号，如 `草稿（评审中）` | `design/` |
| `进行中` | 已评审通过，正在实施 | `design/plan-*` |
| `有效` | 内容可信：需求是当前基线，运行时文档和代码一致 | `design/prd-*`、`runtime/` |
| `已完成` | 方案已经落地 | `archive/` |
| `已废弃` | 被取代或作废，正文第一行链接到替代文档 | `archive/` |

- **最后核对**：写核对当天的日期和当时的 HEAD 短提交号。
- **关联代码**：只写仓库相对路径，用顿号分隔，路径必须真实存在；没有代码时写 `无`。

不需要"类型"字段，文件名前缀已经说明了类型。

## 五、生命周期流转

```mermaid
flowchart LR
  P[design/plan-x<br/>草稿 → 进行中] -->|实施完成| D{结论有长期价值?}
  D -->|行为/原理| R[沉淀进 runtime/ 对应文档]
  D -->|决策理由| L[追加到 design/decisions.md]
  R --> X[plan-x 删除<br/>或移入 archive/ 标"已完成"]
  L --> X
```

- **方案完成后不留在 `design/`**。先把仍然有效的内容合并进 `runtime/`，决策理由写进 `decisions.md`，然后：
  - 默认**直接删除**方案文件（git 历史可以追溯）；
  - 只有确实需要经常回看（例如包含大量取舍分析）时，才移到 `archive/`，并把状态改为 `已完成`。
- **调研结论**被采纳后，写一条 `decisions.md` 记录并引用该调研；调研文件本身保留在 `design/`，状态设为 `有效`。
- **需求变更**：直接修改 PRD，在 PRD 的版本表里升版本号、写一行变更摘要，不新建文件。章节号 §x.y 是全仓库的引用锚点，已发布的章节**不重排编号**，新内容放到末尾或用 `x.y.z`。
- **PRD 与实现不一致**：如果是有意偏离，记一条 `decisions.md`，并在 PRD 对应位置加注"见决策 D-xxx"；如果是实现错误，修代码。

## 六、决策日志（`design/decisions.md`）

所有技术决策写在同一个文件里，**只追加不改写**，最新的放在最上面：

```markdown
## D-003 控制面数据访问使用 sqlc + pgx，不使用 ORM（2026-10-10，有效）

- 背景：……
- 决策：……
- 理由 / 放弃的选项：……
- 影响：……
```

推翻某个决策时，追加一条新决策，并把旧条目标题里的状态改为 `已废弃，见 D-xxx`。`AGENTS.md` 写规则（"用什么"），`decisions.md` 写理由（"为什么"），两边不重复正文。

## 七、文档索引

### design/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [prd-opengent.md](design/prd-opengent.md) | 有效 | OpenGent 远程 Coding Agent 控制平台需求基线；§8.9 为项目托管云主机与 K8s 实例扩缩容规划，§11.4.4 区分休眠历史只读与进入实例工作 |
| [prd-opengent-overview.html](design/prd-opengent-overview.html) | 有效 | 需求概览页（单文件 HTML，浏览器直接打开）：系统是什么、架构、租户与角色、核心能力、生命周期、典型流程、推进计划；内容随 PRD 更新 |
| [plan-api-and-data-model.md](design/plan-api-and-data-model.md) | 进行中 | 平台 API、Gateway 代理、隧道协议与数据模型初版设计（从 PRD §15–16 拆出） |
| [plan-execution-runtime.md](design/plan-execution-runtime.md) | 进行中 | Provider 接口、实例布局、各目标资源映射、安装流程与关键时序（从 PRD §8、§9.7、附录 A 拆出） |
| [plan-model-gateway-chatgpt.md](design/plan-model-gateway-chatgpt.md) | 草稿 | （暂缓，D-099）模型网关的 ChatGPT 订阅账户（D-096）：设备码登录、令牌加密保存与刷新、Codex 后端推理、5 小时 / 每周额度窗口、条款风险与待确认、PR 拆分 |
| [plan-client-instance-environment.md](design/plan-client-instance-environment.md) | 草稿 | 客户端与平台融合的需求与方案：概念对照（实例即云端环境、Agent 即 Provider）、"选 Agent 即开始"入口、实例作为平台托管环境（环境 ID 服务端与实例目录已合并，连接源待步骤 6）、Provider 热生效、业务操作逻辑、分期实施与待确认 |
| [plan-runtime-provider-catalog.md](design/plan-runtime-provider-catalog.md) | 进行中 | Runtime 镜像自描述自动登记、核心 CLI 分层预装（新增 `opencode` / `pi` / `antigravity`）与通道收敛（D-074 修订）、统一声明式 T3 Provider 策略（远端原生 `ManagedPolicy` 与本地 D-098 双轨统一）、D-129 个人订阅开关与 Provider 申请审批流及分阶段迁移规划（D-131） |
| [research-t3code-poc.md](design/research-t3code-poc.md) | 有效 | M0 技术验证结论：T3 Code 改造可行性、gVisor、出站代理、双模式；结论已回写当前 PRD v1.18 |
| [research-sandbox-providers.md](design/research-sandbox-providers.md) | 有效 | 沙箱平台接入评估：接入门槛、OpenSandbox / E2B / CubeSandbox / SPACE / Vercel / Daytona / Azure 动态会话对比（2026-10-24 M7 复核）、统一 Provider 接口与实例主动隧道（D-046） |
| [decisions.md](design/decisions.md) | 有效 | 技术决策日志（D-001 起，只追加） |

### runtime/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [ops-t3code-sync.md](runtime/ops-t3code-sync.md) | 有效 | T3 Code 私有镜像与上游同步流程 |
| [ops-release.md](runtime/ops-release.md) | 有效 | 版本与发布：版本号跟随 T3 Code 基线（D-101）、各组件的版本来源、发布前检查、打标签与手动发布；v0.1.7 记录已归档 |
| [ops-desktop-release.md](runtime/ops-desktop-release.md) | 有效 | 桌面端打包与分发：macOS / Windows 自签名、Linux 校验和与 GPG 签名、CI 密钥、安装与更新验收；v0.1.7 记录已归档 |
| [ops-local-dev.md](runtime/ops-local-dev.md) | 有效 | 本地开发：工具链、常用命令、go run 调试、集成测试注意事项 |
| [ops-deploy-compose.md](runtime/ops-deploy-compose.md) | 有效 | 单机 Compose 部署：首次启动、接入同机 Docker 机器、Runtime 镜像、使用实例、端到端检查、排障 |
| [ops-deploy-helm.md](runtime/ops-deploy-helm.md) | 有效 | 平台 Helm Chart：安装、对外暴露（HTTP、节点注册与隧道）、数据库与对象存储、密钥与 CA 的生成与沿用、安全设置与当前限制 |
| [ops-k8s-target.md](runtime/ops-k8s-target.md) | 有效 | K8s / K3s 执行目标的集群侧运维：接入（Operator / API 直连）与权限、K3s 上启用 gVisor、排障与已知限制 |
| [ops-image-build.md](runtime/ops-image-build.md) | 有效 | 自定义镜像构建机：登记与前提、一次构建的步骤与加固、出站、日志、取消与超时、排障 |
| [ops-offline-bundle.md](runtime/ops-offline-bundle.md) | 有效 | 离线部署包：在联网机器上构建、拷贝到内网后用包内 `install.sh` 校验与安装（Compose 单机或推送到内网仓库），安装过程不访问外网 |
| [ops-ssh-target.md](runtime/ops-ssh-target.md) | 有效 | SSH 主机目标：ssh 模式 Node Agent、systemd 单元与 rootfs、网络命名空间与出站入口、主机要求、接入、卸载与排障 |
| [ops-sandbox-target.md](runtime/ops-sandbox-target.md) | 有效 | 沙箱平台目标：OpenSandbox 与 E2B 协议驱动的创建方式、模板、出站策略、平台侧要求、已知限制与一致性测试；公网中继 opengent-relay 的运行方式 |
| [spec-instance-state-machine.md](runtime/spec-instance-state-machine.md) | 有效 | 实例状态、状态 × 操作矩阵、异步操作、调度、删除与清除、归档恢复与转移所有权、配额、策略触发的停止 |
| [spec-api-errors.md](runtime/spec-api-errors.md) | 有效 | 平台 API 与 Gateway 的错误格式、错误码与实例失败原因 |
| [spec-usage-metering.md](runtime/spec-usage-metering.md) | 有效 | 用量计量口径：原始事件、小时汇总、指标与维度、保留期 |
| [spec-snapshots.md](runtime/spec-snapshots.md) | 有效 | 实例快照：数据驻留、实例侧格式（v1 / v2 去重）与流程、快照与重建操作、状态、权限、删除与存储配额 |
| [spec-access-control.md](runtime/spec-access-control.md) | 有效 | 角色与权限矩阵、跨租户与成员私有规则、审计、凭据与日志、生产模式启动检查、安全矩阵 |
| [arch-platform.md](runtime/arch-platform.md) | 有效 | 平台组件与通信路径、节点隧道、实例容器、模型供应商、认证与数据、当前范围与限制 |
| [arch-provider.md](runtime/arch-provider.md) | 有效 | 执行目标与 Provider：接口与尝试、能力声明、沙箱平台目标与驱动（续期、模板）、实例证书与实例主动隧道、一致性测试 |
| [arch-k8s.md](runtime/arch-k8s.md) | 有效 | K8s / K3s 执行目标：Operator 与 API 直连两种接入、资源映射、调和、凭据健康检查 |
| [arch-egress.md](runtime/arch-egress.md) | 有效 | 出站代理：DNS 引流、SNI / Host 判定、CONNECT、规则判定、策略文件、拦截记录与已知限制 |
| [arch-client.md](runtime/arch-client.md) | 有效 | 成员客户端：分发形态、登录与令牌、OpenGent 线路、双模式与数据分区、实例内平台模式限制、桌面端更新 |
| [arch-gateway-auth.md](runtime/arch-gateway-auth.md) | 有效 | Gateway 路由、实例访问的两层鉴权（请求头、一次性票据、og_gw）、转发与 CORS |
| [arch-model-gateway.md](runtime/arch-model-gateway.md) | 有效 | 模型网关：代换监听上的插件（`/p/` 与 `/m/`）、数据模型、请求流程、路由 / 失败切换 / 粘连、外部 connector 与发布状态、实例接入、撤销、账本与费用、运维配置 |
| [spec-lifecycle-policy.md](runtime/spec-lifecycle-policy.md) | 有效 | 生命周期策略的层级合并与写入规则、空闲判定与自动休眠、显式与访问唤醒、性能、长期未用回收、定时快照 |
| [guide-admin-tenant.md](runtime/guide-admin-tenant.md) | 有效 | 租户管理员使用 Admin Web：接入机器、项目与成员、规格 / 配额 / 生命周期、模型供应商与密钥、出站、Skill / MCP / 插件、审计与设置 |
| [guide-member-client.md](runtime/guide-member-client.md) | 有效 | 成员使用用户 Web 与桌面端：登录、我的实例、Workspace 与上传、个人设置、双模式、更新 |
| [guide-admin-platform.md](runtime/guide-admin-platform.md) | 有效 | 超级管理员使用 Admin Web 平台区：上线准备（Runtime 版本、系统设置、套餐）、租户管理、跨租户查看与审计、Agent 目录 |


### archive/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [plan-admin-web-console.md](archive/plan-admin-web-console.md) | 已完成 | Admin Web 控制台布局、租户区导航按管理意图分为 6 组、超级管理员平台概览与租户管理员概览双层分化及严格隔离，新增 `listOperations`、`getSystemStatus` 与 `getPlatformOverview`（PRD v1.43） |
| [plan-m6-p2.md](archive/plan-m6-p2.md) | 已完成 | M6 执行计划：P2 功能（只读分享、MCP 端点、端口预览、定时任务、平台资源池、Kata、LLM 代理、更多 Agent、IDE 联动、自定义镜像）的顺序、设计与验收记录；未做项与保留待办见 D-100 |
| [plan-custom-images.md](archive/plan-custom-images.md) | 已完成 | 自定义镜像（PRD §9.6，D-081）：受限规范、平台构建机上的一次性构建、内置仓库与按租户拉取凭据、漏洞扫描与验证、各目标支持与真实验收（含资源池独立构建机与 E2B / Daytona 私有仓库拉取） |
| [plan-model-gateway-plugins.md](archive/plan-model-gateway-plugins.md) | 已完成 | 模型网关（M6 L）：基于 Magpie fork 的自有内核与 CLIProxyAPI、New API、Sub2API 外部插件、路由组、虚拟 Key、用量与费用、T3 平台模式；验收矩阵与发布门（D-095：首版只支持 API Key 供应商，部署默认开启） |
| [release-v0.1.7.md](archive/release-v0.1.7.md) | 已完成 | v0.1.7 的发布、验收、镜像 / Chart / Runtime / 桌面端交付和发布后节点复核记录；发布范围外事项已列为延期 |
| [plan-m3-client.md](archive/plan-m3-client.md) | 已完成 | M3 执行计划：T3 Code 改造版 Web 与桌面端的任务清单、进度与验收记录（平台前置、Runtime、客户端、桌面分发 D-087 自签名）；有效内容在 `runtime/` 的成员指南、客户端原理与桌面发布手册 |
| [plan-t3code-i18n.md](archive/plan-t3code-i18n.md) | 已完成 | T3 Code 客户端国际化 P0：OpenGent 新增界面、共享语言偏好与语言包；移动端与上游提案未做（保留为待办，D-100） |
| [plan-member-ssh-targets.md](archive/plan-member-ssh-targets.md) | 已废弃 | （D-098 取消，代码已删除）成员自助接入 SSH 机器（PRD §6.8.7 例外）：租户开关与规格开关、所有者与可见范围、冻结语义、平台不代为连接（D-093）、管理员通知、成员客户端"我的机器"与真实验收（2026-11-05） |
| [plan-e2b-public-relay.md](archive/plan-e2b-public-relay.md) | 已完成 | 沙箱目标的公网中继（E2B 兼容回退）：按端口透传 TCP、Gateway 向外连接中继、中继证书与指纹固定、目标级平台入口、故障模式与真实 E2B 验收（2026-10-30 通过） |
| [plan-m7-sandbox-drivers.md](archive/plan-m7-sandbox-drivers.md) | 已完成 | M7 执行计划：Vercel Sandbox 与 Daytona 驱动、以 E2B 驱动验证 Perplexity SPACE、平台侧出站白名单直连（`egress=platform`）的能力映射、框架改动、规则翻译与红线、一致性测试与真实验收、PR 拆分 |
| [plan-m2-k8s-reliability.md](archive/plan-m2-k8s-reliability.md) | 已完成 | M2 执行计划：统一 Provider 接口与沙箱平台驱动、K8s / K3s 目标（Operator 与 API 直连）、出站与 gVisor、快照重建恢复、模型凭据代换、Helm 与多副本 Gateway 的任务清单、进度与验收记录；有效内容已迁移到 `runtime/` |
| [plan-m1b-governance.md](archive/plan-m1b-governance.md) | 已完成 | M1b 执行计划：治理能力与 Admin Web 的任务清单、进度与验收记录、范围边界；有效内容已迁移到 `runtime/` |
| [plan-m1a-platform-foundation.md](archive/plan-m1a-platform-foundation.md) | 已完成 | M1a 执行计划：任务清单、进度与验收记录、范围边界；有效内容已迁移到 `runtime/` |

## 八、维护约定

1. **同 PR 更新**：修改了 `runtime/` 文档描述的代码时，在同一个 PR 里更新文档和它的"最后核对"日期；PR 描述里写"文档：已更新 / 无需更新"。
2. **新建文档前先找**：先看本索引里有没有同主题的文档，有就改那篇。新建或删除文档时，同步更新本索引。
3. **图表**：用 Mermaid 写在 Markdown 里；必须用图片时放到同目录的 `assets/`，并附上源文件。
4. **语言**：正文用中文；代码标识符、命令、路径、协议字段保持英文。
5. **安全**：不提交凭据、真实口令、私钥、真实客户域名或 IP；示例统一使用 `example.com`、`10.0.0.x`、`sk-xxx`。
6. **自查**：UTF-8、代码围栏配对、相对链接可达、`git diff --check`；后续由 CI 检查抬头格式和链接。

## 九、路径变更记录

| 原路径 | 现路径 | 日期 |
| --- | --- | --- |
| `docs/OpenGent-需求设计文档.md` | [design/prd-opengent.md](design/prd-opengent.md) | 2026-10-10 |
| `docs/design/plan-m1b-governance.md` | [archive/plan-m1b-governance.md](archive/plan-m1b-governance.md) | 2026-10-14 |
| `docs/design/plan-m2-k8s-reliability.md` | [archive/plan-m2-k8s-reliability.md](archive/plan-m2-k8s-reliability.md) | 2026-10-19 |
| `docs/design/plan-m7-sandbox-drivers.md` | [archive/plan-m7-sandbox-drivers.md](archive/plan-m7-sandbox-drivers.md) | 2026-10-29 |
| `docs/design/plan-e2b-public-relay.md` | [archive/plan-e2b-public-relay.md](archive/plan-e2b-public-relay.md) | 2026-10-30 |
| `docs/design/plan-member-ssh-targets.md` | [archive/plan-member-ssh-targets.md](archive/plan-member-ssh-targets.md) | 2026-11-05 |
| `docs/design/plan-m3-client.md` | [archive/plan-m3-client.md](archive/plan-m3-client.md) | 2026-11-05 |
| `docs/design/plan-t3code-i18n.md` | [archive/plan-t3code-i18n.md](archive/plan-t3code-i18n.md) | 2026-11-05 |
| `docs/design/plan-model-gateway-plugins.md` | [archive/plan-model-gateway-plugins.md](archive/plan-model-gateway-plugins.md) | 2026-11-05 |
| `docs/design/plan-custom-images.md` | [archive/plan-custom-images.md](archive/plan-custom-images.md) | 2026-11-06 |
| `docs/design/plan-admin-web-console.md` | [archive/plan-admin-web-console.md](archive/plan-admin-web-console.md) | 2026-12-02 |
