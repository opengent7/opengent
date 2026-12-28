# 文档索引与维护约定

> 状态：有效
> 最后核对：2026-12-28（基线提交 eff5bf57a；新增 Corevelos 源码级调研与双轨融合方案索引）
> 关联代码：全仓库

## 一、核心原则：少写文档，写了就要可信

1. **能写在代码旁的不写进 `docs/`**。接口以 `server/api/openapi.yaml` 为准，协议以 `server/proto/` 为准，表结构以迁移 SQL 为准，配置参考以 `server/internal/config/REFERENCE.md` 为准，子项目分层与启动命令写在各子项目 `README.md`（如 `server/README.md`、`admin-web/README.md`）里。`docs/` 只写这些载体表达不了的东西：为什么这样设计、跨组件怎么协作、出了事怎么处理。
2. **一个主题只有一篇文档，直接改，不新增**。不写"v2 方案""补充说明""会话总结"这类文件；执行日志与测试流水写在 PR 描述和提交信息里，不进 `docs/`。
3. **按生命周期分类，只分两类**：设计期文档说的是"打算怎么做"，运行时文档说的是"现在是什么样"。看目录就能知道该不该信。

## 二、目录结构

```text
docs/
├── README.md          # 本文件：索引 + 约定
├── design/            # 设计期：需求、方案、调研、决策日志
├── runtime/           # 运行时：契约语义、原理、运维、研发工程、使用指南
└── archive/           # 已完成或已废弃、但仍有追溯价值的设计期文档（只读）
```

| 目录 | 回答的问题 | 和代码的关系 | 维护方式 |
| --- | --- | --- | --- |
| `design/` | 要做什么？为什么这样做？准备怎么做？ | **领先于代码**，允许和现状不一致 | 需求按版本演进；方案做完就离开这个目录（见 §五） |
| `runtime/` | 系统现在是什么样？怎么部署、研发、排障、使用？ | **跟随代码**，和代码不一致就是 bug | 改代码的同一个 PR 里同步更新 |
| `archive/` | 当时为什么这么做？ | 不再维护 | 只读 |

不再单独设 `specs/`、`plans/`、`records/`、`research/`、`runbooks/` 等目录，文档类型用**文件名前缀**区分。

## 三、文件命名

文件名格式为 `<前缀>-<kebab-case 英文主题>.md`，中文标题写在 H1 里。

| 目录 | 前缀 | 类型 | 示例 |
| --- | --- | --- | --- |
| `design/` | `prd-` | 产品需求设计文档 | `prd-opengent.md` |
| `design/` | `plan-` | 实施方案（某个功能怎么落地、怎么验收） | `plan-client-instance-environment.md` |
| `design/` | `research-` | 调研与选型（含 PoC 结论） | `research-t3code-poc.md` |
| `design/` | — | 决策日志活跃主卷（历史已废弃与旧同步原文分流至 `archive/decisions-archive.md`） | `decisions.md` |
| `runtime/` | `spec-` | 契约语义：状态机、错误码、权限矩阵、租户隔离、可配置开关 | `spec-opt-in-switches.md` |
| `runtime/` | `arch-` | 已实现的技术原理、能力矩阵与关键时序 | `arch-capabilities.md` |
| `runtime/` | `ops-` | 生产部署、执行目标运维、离线包与构建机手册（给运维） | `ops-deploy-helm.md` |
| `runtime/` | `dev-` | 研发环境、上游同步、版本发布与客户端打包手册（给研发与发版工程，D-140） | `dev-release.md` |
| `runtime/` | `guide-` | 使用指南（给平台/租户管理员与成员） | `guide-admin-tenant.md` |
| `archive/` | `release-` | 历史版本发布记录（只读归档例外） | `release-v0.1.7.md` |

数量审查阈值：`runtime/` 下同一个前缀超过 8 篇时，触发结构审查（先考虑合并或职责分流，再考虑拆子目录）。

## 四、状态抬头（三行）

所有文档在 H1 后紧接：

```markdown
> 状态：有效
> 最后核对：2026-12-12（基线提交 978e594c；一句话说明当次核对重点）
> 关联代码：server/internal/lifecycle/、server/api/openapi.yaml
```

| 状态 | 含义 | 适用 |
| --- | --- | --- |
| `草稿` | 编写中或评审中，不可依赖；可加括号，如 `草稿（待评审）` | `design/` |
| `进行中` | 已评审通过，正在实施 | `design/plan-*` |
| `有效` | 内容可信：需求是当前基线，运行时文档和代码一致 | `design/prd-*`、`design/research-*`、`design/decisions.md`、`runtime/` |
| `已完成` | 方案已经落地 | `archive/` |
| `已废弃` | 被取代或作废，正文第一行链接到替代文档 | `archive/` |

- **最后核对**：只保留**最新一次**核对日期、当时真实核对的 HEAD 短提交号与可选的一句话摘要（单行 ≤200 字符）；**严禁拼接“此前……”历史链**（历史记录由 `git log` 承载），也禁止未核对而批量伪造 SHA。
- **关联代码**：收敛至包/功能模块目录级（建议 ≤12 个路径），用顿号分隔，路径必须真实存在；不列单次增量迁移 `.sql` 或 `*_test.go`；没有代码时写 `无`。

## 五、生命周期流转

```mermaid
flowchart LR
  P[design/plan-x<br/>草稿 → 进行中] -->|实施完成| D{结论有长期价值?}
  D -->|行为/原理| R[沉淀进 runtime/ 对应文档]
  D -->|决策理由| L[追加到 design/decisions.md]
  R --> X[plan-x 删除<br/>或移入 archive/ 标"已完成"]
  L --> X
```

- **方案完成后不留在 `design/`**。先把仍然有效的内容合并进 `runtime/`，决策理由写进 `decisions.md`，然后移到 `archive/`（标 `已完成`）或删除；未完成关键实测验收的方案保持 `进行中`，不得标 `已完成`。
- **调研结论**被采纳后，写一条 `decisions.md` 记录并引用该调研；调研文件本身保留在 `design/`，状态设为 `有效`，后续决策覆盖某结论时在抬头加注历史快照说明。
- **需求变更**：直接修改 PRD，在 PRD 的版本表里升版本号、写一行变更摘要，不新建文件。章节号 §x.y 是全仓库的引用锚点，已发布的章节**不重排编号**，新内容放到末尾或用 `x.y.z`。常规无架构/产品行为变化的 T3 Code 上游同步不再递增 PRD 版本号（D-140）。
- **PRD 与实现不一致**：如果是有意偏离，记一条 `decisions.md`，并在 PRD 对应位置加注"见决策 D-xxx"；如果是实现错误，修代码。

## 六、决策日志（`design/decisions.md`）

所有现行有效、部分修订或待确认的架构与产品技术决策记录在 `design/decisions.md`，按编号倒序排列；已完全废弃的决策与 D-140 前的常规 T3 Code 上游同步原文收归只读分卷 `archive/decisions-archive.md`，全部 `D-xxx` 编号跨卷全局唯一、永不复用：

```markdown
## D-003 控制面数据访问使用 sqlc + pgx，不使用 ORM（2026-10-10，有效）

- 背景：……
- 决策：……
- 理由 / 放弃的选项：……
- 影响：……
```

- **双向状态回链**：推翻、部分修订或扩展旧决策时，追加新条目并**同时**更新旧条目标题中的状态（如 `已废弃，见 D-xxx`、`部分修订，见 D-xxx` 或 `扩展见 D-xxx`），避免读者误把旧条款当作现行基线；完全废弃的条目可定期迁入 `archive/decisions-archive.md` 并在主卷文末保留索引行。
- **职责边界与篇幅纪律**：`AGENTS.md` 写规则（"用什么"），`decisions.md` 写决策与理由（"为什么 / 放弃了什么"），具体实现细则、故障排障与回滚操作沉淀至 `docs/runtime/`，分期实施方案先写 `docs/design/plan-*`；避免在单条 ADR 中堆叠源码级逐轮代码审查流水或超长单行段落（`scripts/check-doc-links.mjs` 对超长单行与超大条目输出非阻断告警）。
- **同步日志分流**：自 D-140 起，常规无架构或跨仓边界变化的 T3 Code 上游基线同步记录在 `runtime/dev-t3code-sync.md` 台账与 gitlink 提交模板中，不再占 `D-xxx` 编号。

## 七、文档索引

### design/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [prd-opengent.md](design/prd-opengent.md) | 有效 | OpenGent 远程 Coding Agent 控制平台需求基线（v1.64）；含 D-147/D-151 客户端本机第一环境与云端环境共存规范、D-148/D-149 个人跨网连接与 Compute Fleet 治理基线、D-152 实例代理 `Range` 预检契约，§18.1 风险缓解与 §18.2 待决项已全面核对收口 |
| [plan-client-instance-environment.md](design/plan-client-instance-environment.md) | 进行中 | 客户端与平台融合方案（D-147 / D-151）：本机第一环境 + 云端环境共存、去双模式与成员端“实例”概念、首卡薄插槽、按需自动创建、W1–W5、Provider 热生效与 §9 全部 19 项定案收口 |
| [plan-multi-cloud-providers.md](design/plan-multi-cloud-providers.md) | 进行中 | 多云与沙箱供应商扩展方案（已定稿，Phase 1A 实施中）：30 个直连驱动 + 1 个聚合驱动（ComputeSDK）三层架构、三档运行时引导、三张资源账本 + 一张迁移状态表 + 一张节点迁移租约表与跨云零丢数停写迁移 |
| [research-t3code-poc.md](design/research-t3code-poc.md) | 有效 | M0 技术验证历史快照：T3 Code 改造可行性、gVisor、出站代理、双模式；部分自研门控后续由原生 `ManagedPolicy` 替代（D-131） |
| [research-sandbox-providers.md](design/research-sandbox-providers.md) | 有效 | 沙箱平台接入评估历史快照：统一 Provider 接口与实例主动隧道（D-046）；驱动拆分结论后续由 D-128 更新为 6 独立驱动 |
| [research-corevelos.md](design/research-corevelos.md) | 草稿（待评审） | Corevelos（Control Plane + `Corevelos-runtime`）源码级调研与双轨融合方案：方案 A（自托管 `cubesandbox` 增强与 `Corevelos Cloud` 驱动准入）与方案 B（`ephemeral` 处女暖池、并发护栏、多驱动 Benchmark、`SEP-2640` Skills 及受控 Direct SSH） |
| [decisions.md](design/decisions.md) | 有效 | 技术决策日志活跃主卷（D-001 起按编号倒序，顶部附按域速查与待确认汇总；已废弃及 D-140 前常规 T3 同步原文见 [archive/decisions-archive.md](archive/decisions-archive.md)） |

### runtime/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [spec-instance-state-machine.md](runtime/spec-instance-state-machine.md) | 有效 | 实例状态、状态 × 操作矩阵、异步操作与 `Operation.phase`、warm wake、默认零宽限删除与恢复保护、归档恢复、配额与幂等契约 |
| [spec-lifecycle-policy.md](runtime/spec-lifecycle-policy.md) | 有效 | 生命周期策略的层级合并与写入规则、空闲判定与自动休眠、休眠宽限（已生效）、被动 409 与显式唤醒、长期未用回收与定时快照 |
| [spec-access-control.md](runtime/spec-access-control.md) | 有效 | 角色与权限矩阵（含审计员与项目管理员范围）、个人 `write` Token `/mcp` 例外、跨租户与成员私有规则、审计、生产模式启动检查与安全矩阵 |
| [spec-api-errors.md](runtime/spec-api-errors.md) | 有效 | 平台 API 与 Gateway 的错误格式、错误码、`details` 契约与实例失败原因 |
| [spec-snapshots.md](runtime/spec-snapshots.md) | 有效 | 实例快照：数据驻留、v1 与 v2 去重格式区分、实例级密钥、重建恢复保护、存储配额与计量口径 |
| [spec-usage-metering.md](runtime/spec-usage-metering.md) | 有效 | 用量计量口径：资源事件、LLM 请求明细与尝试账本（含 D-133 新字段）、1h 缓存写子集计价公式、小时汇总、外部后端费用与保留期 |
| [spec-opt-in-switches.md](runtime/spec-opt-in-switches.md) | 有效 | 全平台可配置开关总表与两级隐私边界（D-129 / D-131 / D-134 / D-142）：平台总闸门、租户开关、默认值、留存上限与关闭清库、OTLP 四重合取与外发责任 |
| [arch-platform.md](runtime/arch-platform.md) | 有效 | 平台组件与通信路径（含 `relay` 与 `internal/app/*`）、实例内部三进程布局与核心时序、节点隧道、认证与数据、当前范围与真实限制 |
| [arch-capabilities.md](runtime/arch-capabilities.md) | 有效 | 能力中心与 Runtime 统一架构（D-126 / D-131 / D-133 / D-134）：Runtime 镜像自描述与自动登记、CLI 三通道收敛、10 驱动 `ManagedPolicy` 与 `ProviderRewriteSpec`、5 类能力（Skill / MCP / 插件 / Instructions / Subagents）适配矩阵、MCP Gateway 代理与 `disabled_tools` 强制边界、静态安全扫描 |
| [arch-model-gateway.md](runtime/arch-model-gateway.md) | 有效 | 模型网关：代换监听（`/p/` 与 `/m/`，含 Native Gemini 与云原生 Bedrock/Vertex/Azure）、路由与失败切换、D-136/D-137 全量可编辑与级联联动、外部 connector 与 `bwrap` 第三方供应商插件沙箱、虚拟 Key、账本与运维配置 |
| [arch-gateway-auth.md](runtime/arch-gateway-auth.md) | 有效 | Gateway 路由、两层鉴权、实例回环配对接口（`/api/opengent/pairing`）、被动 409 与显式唤醒、动态 mTLS 轮换、私网上游防护与 CORS |
| [arch-egress.md](runtime/arch-egress.md) | 有效 | 出站代理：DNS 引流、SNI / Host 判定、CONNECT、策略文件、平台进程出站红线、Gateway 私网上游开关与 MCP 代理审批边界 |
| [arch-provider.md](runtime/arch-provider.md) | 有效 | 执行目标与 Provider：统一接口、能力声明、6 个沙箱驱动与 `e2bwire`、实例证书与动态 mTLS、实例主动隧道与一致性测试 |
| [arch-k8s.md](runtime/arch-k8s.md) | 有效 | K8s / K3s 执行目标：Operator 与 API 直连两种接入、资源映射、调和、PDB 与非 root 安全上下文 |
| [arch-client.md](runtime/arch-client.md) | 有效 | 成员客户端：分发形态、登录与令牌、双模式与数据分区、D-131 统一 Provider 策略与 D-129 个人订阅例外、实例详情与桌面端更新 |
| [ops-deploy-compose.md](runtime/ops-deploy-compose.md) | 有效 | 单机 Compose 部署：首次启动、接入同机 Docker 机器、Runtime 镜像与本地仓库网络位置、`gateway-plugins` 与私网上游配置、端到端检查与排障 |
| [ops-deploy-helm.md](runtime/ops-deploy-helm.md) | 有效 | 平台 Helm Chart：安装与对外暴露、PG 18 与对象存储、密钥与 CA、PDB 与容器安全上下文、Runtime bootstrap 故障分类与可观测/灾备要点 |
| [ops-offline-bundle.md](runtime/ops-offline-bundle.md) | 有效 | 离线部署包：自动闭包的镜像打包（含 Mailpit）、`install.sh compose` 与 `install.sh push` 自动生成 `values-offline.yaml` 全镜像重映射与无外网验收 |
| [ops-k8s-target.md](runtime/ops-k8s-target.md) | 有效 | K8s / K3s 执行目标集群侧运维：接入权限、gVisor 启用、多副本 PDB 与安全上下文排障 |
| [ops-ssh-target.md](runtime/ops-ssh-target.md) | 有效 | SSH 主机目标：systemd 单元与 rootfs、网络命名空间与出站入口、离线二进制 SHA-256 预校验、安装中断恢复与排障 |
| [ops-sandbox-target.md](runtime/ops-sandbox-target.md) | 有效 | 沙箱平台目标：6 个驱动（OpenSandbox / E2B / CubeSandbox / SPACE / Daytona / Vercel）能力与验收矩阵、模板与出站策略、公网中继 `opengent-relay` |
| [ops-image-build.md](runtime/ops-image-build.md) | 有效 | 自定义镜像构建机：登记与前提、构建加固、出站与 Trivy 扫描、日志取消、沙箱驱动支持矩阵与 Docker 临时磁盘限制 |
| [dev-local-dev.md](runtime/dev-local-dev.md) | 有效 | 本地开发：工具链版本总表（Go / PG 18 / Node / pnpm）、`.env` 前提、`make gen`/`lint`/`pr-prep`、`go run` 调试与集成测试 |
| [dev-t3code-sync.md](runtime/dev-t3code-sync.md) | 有效 | T3 Code 私有镜像与上游同步流程：当前基线同步台账（D-140）、跨仓边界 diff 审计与 `make t3code-sdk` |
| [dev-release.md](runtime/dev-release.md) | 有效 | 版本与发布：版本号跟随 T3 Code 基线（D-101）、日常增量发布（`publish-changed`）与正式 `v*` 标签全量重编契约（D-142）、发布前检查与手动发布 |
| [dev-desktop-release.md](runtime/dev-desktop-release.md) | 有效 | 桌面端打包与分发：macOS / Windows 自签名、Linux 校验和与 GPG 签名、CI 密钥、安装与自动更新验收 |
| [guide-admin-platform.md](runtime/guide-admin-platform.md) | 有效 | 超级管理员使用 Admin Web 平台区与 `ogctl platform`：Runtime 自动登记与验证、系统设置与 D-129 总闸门、套餐、租户管理、模型网关插件治理与跨租户审计 |
| [guide-admin-tenant.md](runtime/guide-admin-tenant.md) | 有效 | 租户管理员使用 Admin Web 租户区与 `ogctl tenant`：接入机器、项目与成员、规格/配额/生命周期、模型网关（D-136/137 级联）、Provider 策略与审批、5 类能力中心、出站与审计 |
| [guide-member-client.md](runtime/guide-member-client.md) | 有效 | 成员使用用户 Web 与桌面端：登录、我的实例（零宽限删除与被动 409 休眠提示、新版详情弹窗）、Provider 目录与申请流、Workspace、双模式与更新 |

### archive/

| 文档 | 状态 | 内容 |
| --- | --- | --- |
| [decisions-archive.md](archive/decisions-archive.md) | 已完成 | 技术决策日志只读历史分卷：收纳从 `design/decisions.md` 分流的 6 条已废弃决策与 20 条 D-140 前常规 T3 Code 基线同步原文（全部 `D-xxx` 编号全局唯一保留） |
| [plan-t3-first-sandbox-platform.md](archive/plan-t3-first-sandbox-platform.md) | 已完成 | 以 T3 Code 为核心底座的企业多用户任意云沙箱平台架构重塑与优化总规划（D-153，主仓 PR #578 / `t3code` PR #139）：T3 `ManagedPolicy`/`ServerSettings`/MCP 治理与预览、6 大云沙箱 + Docker/K8s/SSH 统一描述子与 tmpfs/`ephemeral` 闭环、串行灰度回滚与 Admin Web 重塑 |
| [plan-model-gateway-chatgpt.md](archive/plan-model-gateway-chatgpt.md) | 已完成 | 模型网关原生订阅账户（ChatGPT & GitHub Copilot，D-096 / D-145）：G1–G4 落地与 G5 真实账户全链路验收（含无 `Content-Type` SSE 探测、复合外键修复与 ChatGPT 默认 PKCE 对齐 Magpie；有效契约已沉淀至 `runtime/`） |
| [plan-verification-harness.md](archive/plan-verification-harness.md) | 已完成 | 7 层验证体系与双循环产品推进计划（D-144，M0–M5 + Track C）：三裁决分离、`data_class=ephemeral`、Replay Gate B（默认 `promotion_requires=["selfcheck", "gate_b"]`，3 节点 k3s + Docker 20/20 PASS）、Eval 异步闭环/Admin Web/三层采集与 `#31` 租户审批（有效内容已沉淀至 `runtime/` 与 `.agents/skills/opengent-harness/`） |
| [plan-api-and-data-model.md](archive/plan-api-and-data-model.md) | 已完成 | 初版平台 API、Gateway 代理、隧道协议与数据模型设计（从 PRD v1.18 拆出；现行契约见 `openapi.yaml`、`server/proto/` 与迁移 SQL） |
| [plan-execution-runtime.md](archive/plan-execution-runtime.md) | 已完成 | 初版 Provider 接口、实例布局、各目标资源映射、安装流程与关键时序（有效内容已沉淀至 `runtime/arch-platform.md` / `arch-provider.md` / `arch-capabilities.md`） |
| [plan-runtime-provider-catalog.md](archive/plan-runtime-provider-catalog.md) | 已完成 | Runtime 镜像自描述自动登记、核心 CLI 分层预装（`opencode` / `pi` / `antigravity`）、通道收敛与统一声明式 T3 Provider 策略（D-131；Phase 0–4 全部收口并沉淀至 `runtime/arch-capabilities.md`） |
| [acceptance-logs-2026-10.md](archive/acceptance-logs-2026-10.md) | 已完成 | 2026-10 公网中继、沙箱免费账号/出站红线、模型网关续接/外部后端及桌面端 macOS x64 / Windows x64 历史真实验收流水记录（从 `ops-sandbox-target.md`、`arch-model-gateway.md` 与 `dev-desktop-release.md` 归档迁入） |
| [prd-opengent-overview.html](archive/prd-opengent-overview.html) | 已废弃 | 早期单文件 HTML 需求概览页（v1.18 历史快照，已归档下线；系统概览见根目录 `README.md` 与 `runtime/arch-platform.md`） |
| [plan-admin-web-console.md](archive/plan-admin-web-console.md) | 已完成 | Admin Web 控制台布局、租户区 6 组导航与平台/租户双层概览（PRD v1.43） |
| [plan-m6-p2.md](archive/plan-m6-p2.md) | 已完成 | M6 执行计划：P2 功能设计与验收记录；未做项与保留待办见 D-100 / D-142 |
| [plan-custom-images.md](archive/plan-custom-images.md) | 已完成 | 自定义镜像（PRD §9.6，D-081）：受限规范、平台构建机、内置仓库、漏洞扫描与真实验收 |
| [plan-model-gateway-plugins.md](archive/plan-model-gateway-plugins.md) | 已完成 | 模型网关（M6 L）：自有内核与外部插件、路由组、虚拟 Key、用量与费用、验收矩阵（D-095） |
| [release-v0.1.7.md](archive/release-v0.1.7.md) | 已完成 | v0.1.7 的发布、验收、镜像 / Chart / Runtime / 桌面端交付与复核记录 |
| [plan-m3-client.md](archive/plan-m3-client.md) | 已完成 | M3 执行计划：T3 Code 改造版 Web 与桌面端交付与自签名验收（D-087） |
| [plan-t3code-i18n.md](archive/plan-t3code-i18n.md) | 已完成 | T3 Code 客户端国际化 P0；全量翻译后续已随上游统一 i18n 结项（D-142） |
| [plan-member-ssh-targets.md](archive/plan-member-ssh-targets.md) | 已废弃 | （D-098 取消，代码已删除）成员自助接入 SSH 机器方案，替代方案为桌面本地模式经模型 API Key 使用平台模型 |
| [plan-e2b-public-relay.md](archive/plan-e2b-public-relay.md) | 已完成 | 沙箱目标公网中继（E2B 兼容回退）与真实 E2B 验收 |
| [plan-m7-sandbox-drivers.md](archive/plan-m7-sandbox-drivers.md) | 已完成 | M7 执行计划：Vercel Sandbox / Daytona / SPACE 驱动与一致性测试 |
| [plan-m2-k8s-reliability.md](archive/plan-m2-k8s-reliability.md) | 已完成 | M2 执行计划：统一 Provider 接口、K8s / K3s 目标、出站、gVisor、快照 v2、凭据代换与 Helm |
| [plan-m1b-governance.md](archive/plan-m1b-governance.md) | 已完成 | M1b 执行计划：治理能力与 Admin Web 任务清单与验收记录 |
| [plan-m1a-platform-foundation.md](archive/plan-m1a-platform-foundation.md) | 已完成 | M1a 执行计划：认证、多租户、Docker 目标与实例端到端基础能力 |

## 八、维护约定

1. **同 PR 更新**：修改了 `runtime/` 文档描述的代码契约时，在同一个 PR 里更新文档和它的"最后核对"日期与真实基线 SHA；PR 描述里写"文档：已更新 / 无需更新"。
2. **新建文档前先找**：先看本索引里有没有同主题的文档，有就改那篇。新建、移动或删除文档时，同步更新本索引与 §九路径变更记录。
3. **图表**：用 Mermaid 写在 Markdown 里；必须用图片时放到同目录的 `assets/`，并附上源文件。
4. **语言**：正文用中文；代码标识符、命令、路径、协议字段保持英文。
5. **安全**：不提交凭据、真实口令、私钥、真实客户域名或 IP；示例统一使用 `example.com`、`10.0.0.x`、`sk-xxx`；严禁引用未入库的 `.gitignore` 私人笔记文件或已删除的章节编号。
6. **自查与门禁**：`make lint` 运行 `scripts/check-doc-links.mjs`（检查相对链接、`#anchor`、抬头格式、目录状态合法性、索引一致性、D-xxx 唯一性、`关联代码` 与禁引规则）；`make test` 运行 Go `internal/doccontract` 语义契约测试，确保核心默认值与安全开关与代码严格一致。

## 九、路径变更记录

| 原路径 | 现路径 | 日期 |
| --- | --- | --- |
| `docs/OpenGent-需求设计文档.md` | [design/prd-opengent.md](design/prd-opengent.md) | 2026-10-10 |
| `docs/design/plan-m1a-platform-foundation.md` | [archive/plan-m1a-platform-foundation.md](archive/plan-m1a-platform-foundation.md) | 2026-10-12 |
| `docs/design/plan-m1b-governance.md` | [archive/plan-m1b-governance.md](archive/plan-m1b-governance.md) | 2026-10-14 |
| `docs/design/plan-m2-k8s-reliability.md` | [archive/plan-m2-k8s-reliability.md](archive/plan-m2-k8s-reliability.md) | 2026-10-19 |
| `docs/design/plan-m7-sandbox-drivers.md` | [archive/plan-m7-sandbox-drivers.md](archive/plan-m7-sandbox-drivers.md) | 2026-10-29 |
| `docs/design/plan-e2b-public-relay.md` | [archive/plan-e2b-public-relay.md](archive/plan-e2b-public-relay.md) | 2026-10-30 |
| `docs/design/plan-member-ssh-targets.md` | [archive/plan-member-ssh-targets.md](archive/plan-member-ssh-targets.md) | 2026-11-05 |
| `docs/design/plan-m3-client.md` | [archive/plan-m3-client.md](archive/plan-m3-client.md) | 2026-11-05 |
| `docs/design/plan-t3code-i18n.md` | [archive/plan-t3code-i18n.md](archive/plan-t3code-i18n.md) | 2026-11-05 |
| `docs/design/plan-model-gateway-plugins.md` | [archive/plan-model-gateway-plugins.md](archive/plan-model-gateway-plugins.md) | 2026-11-05 |
| `docs/design/plan-custom-images.md` | [archive/plan-custom-images.md](archive/plan-custom-images.md) | 2026-11-06 |
| `docs/design/plan-m6-p2.md` | [archive/plan-m6-p2.md](archive/plan-m6-p2.md) | 2026-11-07 |
| `docs/design/plan-admin-web-console.md` | [archive/plan-admin-web-console.md](archive/plan-admin-web-console.md) | 2026-12-02 |
| `docs/design/plan-api-and-data-model.md` | [archive/plan-api-and-data-model.md](archive/plan-api-and-data-model.md) | 2026-12-12 |
| `docs/design/plan-execution-runtime.md` | [archive/plan-execution-runtime.md](archive/plan-execution-runtime.md) | 2026-12-12 |
| `docs/design/prd-opengent-overview.html` | [archive/prd-opengent-overview.html](archive/prd-opengent-overview.html) | 2026-12-12 |
| `docs/runtime/ops-local-dev.md` | [runtime/dev-local-dev.md](runtime/dev-local-dev.md) | 2026-12-12 |
| `docs/runtime/ops-t3code-sync.md` | [runtime/dev-t3code-sync.md](runtime/dev-t3code-sync.md) | 2026-12-12 |
| `docs/runtime/ops-release.md` | [runtime/dev-release.md](runtime/dev-release.md) | 2026-12-12 |
| `docs/runtime/ops-desktop-release.md` | [runtime/dev-desktop-release.md](runtime/dev-desktop-release.md) | 2026-12-12 |
| `docs/design/plan-runtime-provider-catalog.md` | [archive/plan-runtime-provider-catalog.md](archive/plan-runtime-provider-catalog.md) | 2026-12-12 |
| `docs/design/plan-verification-harness.md` | [archive/plan-verification-harness.md](archive/plan-verification-harness.md) | 2026-12-13 |
| `docs/design/plan-model-gateway-chatgpt.md` | [archive/plan-model-gateway-chatgpt.md](archive/plan-model-gateway-chatgpt.md) | 2026-12-15 |
| `docs/design/plan-t3-first-sandbox-platform.md` | [archive/plan-t3-first-sandbox-platform.md](archive/plan-t3-first-sandbox-platform.md) | 2026-12-22 |
