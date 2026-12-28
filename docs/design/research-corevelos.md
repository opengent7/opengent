# Corevelos 源码级调研与双轨融合方案（Provider 接入 + 核心能力吸收）

> 状态：草稿（待评审）
> 最后核对：2026-12-28（基线提交 eff5bf57a；完成 Corevelos 源码级调研并给出方案 A 执行目标接入与方案 B 核心能力吸收设计）
> 关联代码：`server/internal/provider/sandbox/cubesandbox/`、`server/internal/provider/sandbox/e2bwire/`、`server/internal/provider/sandbox/`、`server/internal/lifecycle/`、`server/internal/service/`、`server/internal/gateway/`、`server/internal/oginit/`、`server/internal/runtimeagent/`、`server/internal/domain/`、`server/api/openapi.yaml`

本文对开源沙箱与自托管 PaaS 项目 [Corevelos/Corevelos](https://github.com/Corevelos/Corevelos) 及其底层运行时 [Corevelos/Corevelos-runtime](https://github.com/Corevelos/Corevelos-runtime) 进行源码级拆解，对比其与 OpenGent 在定位、T3 Code 托管和安全治理上的差异，并据此提出**两条并行演进方案**：

- **方案 A（执行目标 / Provider 接入）**：低成本复用并增强现有 `cubesandbox` 驱动对接自托管 `Corevelos-runtime`，同时规划 `Corevelos Cloud` 扩展驱动的准入门槛与协议适配。
- **方案 B（核心工程与产品能力吸收）**：将 Corevelos 在暖池、高并发评测护栏、可复现基准测试、Agent Skills + `SEP-2640` MCP 分发以及受控 Direct SSH 上的优秀设计，按 OpenGent 的多租户与零信任安全红线重构落地。

> **目录**：[一、调研摘要与源码取证](#一调研摘要与源码取证) · [二、与 OpenGent 的架构对比与禁搬红线](#二与-opengent-的架构对比与禁搬红线) · [三、方案 A：执行目标与沙箱 Provider 接入](#三方案-a执行目标与沙箱-provider-接入) · [四、方案 B：核心工程与产品能力吸收](#四方案-b核心工程与产品能力吸收) · [五、分期路线图与待确认决策](#五分期路线图与待确认决策)

---

## 一、调研摘要与源码取证

### 1.1 参照基线快照

本次调研基于以下两个仓库的源码与公开文档（均采用 Apache-2.0 许可）：

| 仓库 | 取证基线 | 技术栈 | 本质定位 |
| --- | --- | --- | --- |
| `Corevelos/Corevelos` | `d98701c`（2026-12-28） | TypeScript Monorepo（Fastify 5 + Postgres 17 + React 19 + TanStack） | Open-Core 控制面、Web Console、App Hosting、Managed Postgres、Velos AI Agent、`/mcp`、10 个开箱模板（含 `corevelos-t3code`）与 14 个 Agent Skills |
| `Corevelos/Corevelos-runtime` | `f4838a3`（`v0.9.1-corevelos.6`） | Go + RustVMM / Cloud Hypervisor / Kata | **`TencentCloud/CubeSandbox` 的开源生产硬化 fork**（`master` 跟踪上游，`main` 承载生产补丁、模板构建修复及多租户 metering / CloudEvents 规划） |

同组织下另配套发布 `corevelos-sdk-typescript`（含 `corevelos/e2b` 兼容层）、`corevelos-sdk-python`、`corevelos-cli`、`corevelos-mcp`、`skills` 与 `computesdk`（fork）。

### 1.2 核心架构特征（源码核实）

1. **严格的 Open-Core 端口隔离**：控制面将认证（`ports/auth.ts`）、资源策略（`ports/policy.ts`）、托管 DNS（`ports/hosting.ts`）、Velos 模型路由（`ports/velos.ts`）和 MCP（`ports/mcp.ts`）抽象为窄接口，并在 CI 中通过 `scripts/check-oss-boundary.mjs` 静态扫描，确保开源单租户版零引用云端多租户组件（WorkOS、Creem、Cloudflare Access/AI Gateway、billing wallets）。
2. **E2B + 原生 CubeAPI 双通道驱动**：
   - `e2bDriver.ts` 使用 `@e2b/code-interpreter` 驱动基础命令、文件、PTY 与代码执行内核。
   - `cubeApiClient.ts` 直连 `CubeAPI (:3000)` 补齐原生硬件原语：Live CPU/RAM 热扩容、L7 Egress 策略（`PUT /sandboxes/{id}/network`）、`full` / `fs-only` 快照与原地回滚、Volume 热挂载及重启策略。
   - `ociGuestAgentInjector.ts` 通过 CubeMaster multipart `POST /cube/template/from-image` 直接把静态 ELF `cube-envd` 注入标准 Docker/OCI 镜像的 ext4 根文件系统（零套娃 Docker），亦支持生成 3 行 BuildKit overlay Dockerfile。
3. **关键产品化与工程亮点**：
   - **处女单租户暖池（`sandboxWarmPool.ts`）**：按 `autoPause` 分桶预热纯只读模板 VM，不绑定租户数据，原子弹出一次，销毁绝不回收。
   - **Auth-Before-Wake + Single-Flight Resume + 单沙箱受限 Token（`cvs_...`）**：未鉴权请求直接 `401/403` 不唤醒休眠 VM；并发唤醒合并单飞；浏览器嵌入只发单沙箱受限 Token 且硬屏蔽 `49983`/`49999` 内部口。
   - **Direct SSH over CubeProxy WebSocket**：已退役集中式 SSH 网关，模板内跑 `sshd (127.0.0.1:22)` + `websocat (0.0.0.0:8081)`，走现有 `wss://8081-<sandboxId>.<domain>` + `e2b-traffic-access-token`；首次授权在 guest 内按沙箱轮换独立 Host Key，CLI 强钉扎 `StrictHostKeyChecking=yes`，提供 `GET /ssh-audit` 与模板抓拍前信任状态擦除。
   - **并行评测与防过载护栏**：有界并发启动准入（`429` + `Retry-After`）、`metadata` 分组与 `bulk-kill`（支持 `dryRun`）、控制面堆内存预算（`guestResponseBudget.ts`）、加密挖矿特征检测（`miningGuard.ts`）。
   - **全栈 PaaS 扩展**：每次 GitHub 源码构建起一次性 MicroVM（BuildKit + Railpack），支持 `waitForCi`、`cancelInProgress`、`buildPaths`/`ignoredPaths`、deploy hooks 与签名 webhook；另有跑在 MicroVM 本地 XFS 块盘上的 Managed Postgres 17（`pgBackRest` S3/R2 归档 + 两级休眠 + SNI Wake Proxy）。
   - **Agent Skills 单源多发**：`skills/` 目录经脚本校验后同步至 `npx skills add`、CLI 离线安装以及 `/mcp` 的 `SEP-2640`（`io.modelcontextprotocol/skills`）扩展与兼容工具。
4. **透明可复现的 Benchmark 实证**（`benchmarks/`，全零依赖 Python 3 脚本 + 原始 JSON）：
   - **公有云 API（暖池，US-East 外部客户端）**：Create `76.3 ms` p50、TTFC `363.8 ms` p50（`envd`）、Warm Exec `35.2 ms` echo / `46.6 ms` Python。
   - **自托管 Runtime（零暖池，4 vCPU AMD EPYC / 32 GiB / XFS reflink）**：节点冷启 `62.2 ms` p50、API Create `84.8 ms` p50、TTFC `241.5 ms` p50、Live Pause `77.6 ms`、Live Resume `237.9 ms`（512 MiB）；单节点并发 20 台突发 `1.01 s`（峰值 `23.96 VMs/s`），单节点承载 **150 台并发 KVM VM**（前 125 台摊薄 `29–38 MiB/VM`），CPU SHA-256 达宿主机 `97.3%`（无 gVisor 系统调用拦截税）。

---

## 二、与 OpenGent 的架构对比与禁搬红线

### 2.1 八维核心对比

| 维度 | Corevelos | OpenGent（现状） | 结论 |
| --- | --- | --- | --- |
| **产品定位** | 通用 MicroVM 沙箱 + 开发者全栈 PaaS（E2B / Fly / Railway 替代） | 企业多租户远程 Coding Agent 治理平台（以 T3 Code 为核心底座） | 主战场不同，在“云端运行 T3 Code / 评测沙箱”上直接交集 |
| **T3 Code 托管形态** | 薄模板封装上游 `t3 v0.1.18` + Python helper；**以 `root` 运行**；需开放 `exposure: "public"` 暴露 `3773-<id>.<domain>` 根域名（或人工审批走 T3 Connect） | 三进程 UID 隔离（`og-init` / `runtime-agent` / `agent`）；零公网直曝，全走 mTLS 隧道 + Gateway 两层鉴权；支持受管策略、能力/模型热同步与环境 ID 确认（见 [arch-platform.md](../runtime/arch-platform.md)） | OpenGent 在企业安全与深度治理上显著领先 |
| **密钥与模型治理** | OSS 仅 Velos 有 BYOC 加密存储；T3 模板通过进程环境变量 `COREVELOS_AI_API_KEY` 调外部 Managed AI；无内置多租户模型网关 | 租户/项目/成员三级信封加密、`tmpfs` 隔离、`/p/` 凭据代换（真 Key 留在 Gateway 内存）、`/m/` 模型网关与限额/审计、默认禁个人订阅登录 | OpenGent 不可妥协的核心壁垒 |
| **多租户与合规** | 开源版为单租户本地 auth；多租户/SSO/RBAC/计费全在闭源 Cloud | 开源主仓全量多租户、PostgreSQL `FORCE RLS`、成员私有、Break-glass、追加式 `audit_logs`、实例侧客户端加密快照 | OpenGent 开源治理深度远超 Corevelos OSS |
| **执行目标与多云** | 强绑定 `CubeSandbox` / `Corevelos-runtime`（需 Linux KVM/PVM） | 统一 Provider 接口覆盖 Docker / SSH systemd / K8s / 6 沙箱驱动，并推进 31 驱动多云与跨云零丢数迁移（见 [plan-multi-cloud-providers.md](plan-multi-cloud-providers.md)） | OpenGent 基础设施可移植性更强；Corevelos 单一底座打磨极深 |
| **冷启与并发评测** | 暖池 + 并发准入 + `bulk-kill` + `metadata` 分组 + 完整 Benchmark 套件 | `ephemeral` 租约与 Eval 编排已成型（`ephemeral_lease.go`），但缺暖池、有界启动准入、批量清理接口与公开基准套件 | **高价值吸收项（方案 B1/B2/B3）** |
| **Agent / CLI / SSH 生态** | `/mcp` + `SEP-2640` Skills 单源分发 + Direct SSH（Host Key 轮换钉扎 + 审计） | 实例内 `T3CODE_MCP_ENDPOINT` 与 `ogctl` 完备；缺平台级 `/mcp` Skills 分发与受控成员 Direct SSH | **按需吸收项（方案 B4/B5）** |
| **PaaS 托管扩展** | App Hosting（Railpack/BuildKit/Wait-for-CI）+ Managed Postgres 17 | 聚焦 Coding Agent 工作空间与预览端口代理，不做通用应用托管或托管数据库 | 保持专注，不横向膨胀 |

### 2.2 明确禁止照搬的 3 条红线

1. **禁止照搬 T3 Code 模板的 `root` 运行与公网暴露 `3773` 端口**：会击穿 OpenGent 三进程 UID 隔离（`og-init` / `og-runtime` / `agent`）、零公网直曝、模型凭据仅代换及嵌入式浏览器能力（Corevelos 文档亦承认 `root` 导致 T3 内置 Chromium 无法运行）。
2. **禁止扩张为通用 App Hosting / Managed Postgres PaaS**：OpenGent 的护城河是企业多租户 Coding Agent 治理、安全模型网关与任意云调度迁移，引入通用应用托管与托管数据库会分散控制面与安全审计边界。
3. **禁止照搬“撤销单个 SSH Grant 强杀沙箱全部活跃 SSH 会话”**：若落地受控 SSH（方案 B5），必须做到按 Grant/会话粒度精细隔离与吊销，避免并发会话互相误杀。

---

## 三、方案 A：执行目标与沙箱 Provider 接入

方案 A 严格遵循 [research-sandbox-providers.md](research-sandbox-providers.md) 的 8 项准入门槛、[arch-provider.md](../runtime/arch-provider.md) 的 `sandbox.Driver` 契约以及 [plan-multi-cloud-providers.md](plan-multi-cloud-providers.md) 的 Stage 0–3 四级准入与 `providertest.EgressHarness` 硬门禁，分为 **A1（自托管 `Corevelos-runtime` 复用/增强 `cubesandbox` 驱动）** 与 **A2（`Corevelos Cloud` 扩展驱动）** 两条子线。

### 3.1 方案 A1：自托管 `Corevelos-runtime` 复用并增强 `cubesandbox` 驱动（优先）

#### 兼容性结论

`Corevelos-runtime` 保留了 `CubeSandbox` 的完整控制与数据面协议（`CubeAPI :3000`、`CubeProxy :443`、`X-API-KEY` 认证、`POST /templates` 构建模板、`POST /sandboxes` 创建、`envd` on `:49983`）。OpenGent 现行 [cubesandbox.go](../../server/internal/provider/sandbox/cubesandbox/cubesandbox.go) 与 `e2bwire/` 已针对该协议实现完整接口（`Driver`、`TokenDeliverer`、`EphemeralAbsenceVerifier`、`StopGenerationFencer`、`RunLimiter`、`Renewer`、`TemplatePreparer`、`SessionLimiter`、`TemplateRemover`、`StopStateInspector`、`RunInspector`）。因此：

- **无需为自托管 `Corevelos-runtime` 新建独立驱动键**，直接以 `driver=cubesandbox, hosting=self-hosted` 对接即可。
- 当前 `cubesandbox` 驱动仅在替身测试上验证（见 [ops-sandbox-target.md](../runtime/ops-sandbox-target.md)），**可优先把 `Corevelos-runtime` 作为标准开源 KVM 真机靶场**，打通 `TestCubeSandboxConformance` 与 `EgressHarness` 实证，将 `cubesandbox` 驱动从替身级晋升至 Stage 2/3。

#### 4 项定向增强设计（向后兼容原版 CubeSandbox）

1. **可选热扩容接口 `sandbox.LiveResizer`（运行中 CPU/内存升配）**
   - **驱动侧**：在 `server/internal/provider/sandbox/` 新增可选接口：
     ```go
     type LiveResizer interface {
         Resize(ctx context.Context, t Target, inst provider.Instance, res provider.Resources) error
     }
     ```
     在 `cubesandbox` 驱动中通过探测或目标设置 `settings.enable_live_resize`（默认 `false`）调用上游热插拔接口（整核 millicores 步进 `1000..64000`、内存 `128 MiB` 倍增、严格 `scale-up only`，不改根盘，运行态外或超模板上限返回明确冲突错误）。
   - **控制面侧**：与实例规格变更联动——在锁内完成租户/项目配额差额预留，成功写入新规格与审计 `resizeInstance`（同步补齐 `en`/`zh` `audit.json`），失败时自动回滚配额；不支持该接口或开启降级时回退现有“停机改配重启”路径，不改变既有 API 兼容语义。
2. **原生出站策略适配（`sandbox.EgressApplier` 扩展评估）**
   - 核实源码关键约束：Corevelos 的 `miningGuard.ts` 与 `networkPolicy.ts` 证实 **`CubeMaster EnsureNetwork` 的 `denyOut`/`allowOut` 严格只接受 IP/CIDR，传入域名字符串会报错误码 `130547`**；域名级 L7 规则须通过 `PUT /sandboxes/{id}/network` 的 `rules[].match.{sni,host,port}` 表达，且上游节点开启 `global_egress_policy.deny_enabled` 时 `deny_out` 优先级高于单沙箱 `allowOut`。
   - 设计原则：首期继续保持 `cubesandbox` 默认 `Egress=tunnel`（仅放行 Gateway / Relay 地址，复用 `opengent-egress` 全量审批与审计，且严禁把任何私钥/凭据经 `rules[].action.inject` 明文发往上游运行时）；若二期开放 `egress=platform`，必须在 `cubesandbox` 驱动中显式下发云元数据（`169.254.0.0/16`、`100.64.0.0/10`、`fd00:ec2::254/128` 等）与私网封禁，并通过非 report-only 的 `providertest.EgressHarness` 验证。
3. **模板构建与 `envd` 注入校验**
   - 现行 `cubesandbox.go` 在 `POST /templates` 中固定指定 `"command": ["/usr/bin/envd"]`，与 OpenGent Runtime 镜像的 `tini -- og-init` 协同靠 `e2bwire.BaseStartScript` 经 `envd` 拉起 `og-init`（`uid 0`）。
   - 真机实证重点：① 验证 `Corevelos-runtime` 私有仓库拉取（`registryUsername`/`registryPassword`）与错误处理脱敏；② 评估是否需要支持可配置的模板构建上限（`maxCpu`/`maxMemory`，为热扩容留出上限余量）；③ **不采用** `CubeMaster` 覆盖入口式注入，保持 OpenGent 镜像自含 `og-init` 与可信校验链路。
4. **可观测与容量上限对齐**
   - 借助 `Corevelos-runtime` 的节点能力接口补齐 `Check()` 中的单沙箱资源上限探测（`SandboxCheck.Limits`），并保持 `Capabilities.SupportsVerifiedCleanProof = false` 与 `SupportsOfflineTempCapture = false`（遵循 [plan-multi-cloud-providers.md](plan-multi-cloud-providers.md) 类别 3 规则，无保卷计算重置能力时禁止对 `Paused` 沙箱执行离线冷采，防止 `/resume` 抢跑污染持久卷）。

### 3.2 方案 A2：`Corevelos Cloud` 扩展驱动方案（按四级门禁分期接入）

#### 协议差异与接入门槛预判

`Corevelos Cloud`（`https://api.corevelos.com`）与自托管 `Corevelos Control Plane`（`:8787`）对外提供的是自研 REST API（`/api/v1/sandboxes`），**并非裸 E2B 路由**（其 `corevelos/e2b` 仅为 TypeScript SDK 客户端封装）。按 [research-sandbox-providers.md](research-sandbox-providers.md) 8 项门槛逐条核查：

| # | 门槛项 | 级别 | Corevelos Cloud 现状预判 | 接入策略 / 待实证点 |
| --- | --- | --- | --- | --- |
| 1 | 自定义镜像 / 模板（保留 `og-init`） | 必须 | 支持自托管 `CubeMaster` 导入 OCI 与 `POST /api/v1/templates/from-sandbox`；**云端是否支持外部私有仓库认证导入 OCI 尚待真机核实** | Stage 2 实证前保守设为阻塞项；若支持，通过机器人凭据导入并校验 `og-init` 入口 |
| 2 | 长时运行 / 续期 | 必须 | 支持超时配置、`autoPause`、`autoResume` 与显式暂停恢复 | 接入 `sandbox.Renewer` 与 `sandbox.SessionLimiter`（具体上限由账号实证回填） |
| 3 | 主动出站到 Gateway | 必须 | 默认 `exposure: "restricted"`，支持自定义出站策略 | 需实证 `restricted` 模式下放行 Gateway / Relay 域名或固定 IP 的 mTLS 主动隧道连通性 |
| 4 | 数据持久 | 必须 | 支持 `pause`（内存+磁盘）与 `fs-only` 快照/卷 | 映射 `Persistence=pause, Hibernate=pause`，重建与迁移兜底仍以 OpenGent 加密快照为准 |
| 5 | 出站限制（默认拒绝 + 禁元数据/私网） | 应当 | 底层为 `CubeVS` + `CubeEgress` L7 策略 | 须在 Stage 2 用 `providertest.EgressHarness` 实测阻断直连 IP、私网段与 `169.254.169.254` |
| 6 | root init（三进程 UID 隔离） | 应当 | `e2bDriver.ts` 以 `root` 执行命令；云端 SSH 切非 root 但 `envd` / 命令执行身份需实测 | 实测 `og-init (uid 0)` 启动并降权至 `og-runtime (10002)` / `agent (10001)`；不满足则降级 Track 2B |
| 7 | 暂停语义 | 应当 | 原生 KVM `pause` / `resume`（毫秒至秒级） | `Hibernate=pause` |
| 8 | 自托管 / SaaS 边界 | 加分 | 兼有 SaaS 与 Apache-2.0 自托管 | SaaS 形态受套餐 `allow_saas_sandbox` + 租户 `acknowledge_data_processing` 双开关控制 |

#### 驱动架构与注册位置

- **包路径**：`server/internal/provider/sandbox/corevelos/`（连同替身 `corevelostest/`）。
- **注册位置**：纳入 [plan-multi-cloud-providers.md](plan-multi-cloud-providers.md) 的扩展驱动目录（`extension_items`，严禁修改既有 OpenAPI `SandboxDriverSettings.hidden_drivers` 固定枚举集合），初始状态 **`Stage0_Planned` → `Stage1_FakeVerified`**，经真机通过 `providertest.Run` + 非 report-only `EgressHarness` + 账单/物理清理核验后方可晋升 `Stage3_LiveBillingAndCleanupVerified` 并开放生产调度。
- **鉴权与脱敏**：使用 `Authorization: Bearer cv_...`；API Key 信封加密（`internal/secret`）只写不读；所有错误响应、日志与 `audit.Record` 强制剥离 `cv_...`、`cvs_...`、`e2b-traffic-access-token`、引导令牌及仓库拉取凭据。
- **能力基线（初版）**：
  - `Access: instance-tunnel`、`Egress: tunnel`、`Isolation: provider-managed`、`Hosting: saas | self-hosted`、`Persistence: pause`、`Hibernate: pause`、`Ephemeral: true`。
  - 实现 `Driver`、`TokenDeliverer`、`Renewer`、`SessionLimiter`、`EphemeralAbsenceVerifier`、`LiveResizer`；`SupportsOfflineTempCapture = false`、`SupportsVerifiedCleanProof = false`。

---

## 四、方案 B：核心工程与产品能力吸收

方案 B 将 Corevelos 最具杠杆的 5 项设计按 OpenGent 架构约束拆解为独立可交付模块，确保**全部新表启用 `ENABLE + FORCE ROW LEVEL SECURITY`、全部写与敏感读走 `audit.Record` 并同步中英 `audit.json`、全部密钥/隐私遵循零明文红线**。

### 4.1 方案 B1：处女单租户暖池（`ephemeral` 评测与首启提速）

#### 借鉴点与 OpenGent 契合场景

Corevelos 的 `SandboxWarmPool` 通过预热“从未接触过任何租户数据、原子弹出一次、用完永久销毁”的处女 VM，将公网创建延迟压至 ~76 ms。OpenGent 已有完善的 `data_class='ephemeral'` 租约体系（`server/internal/service/ephemeral_lease.go`），在并行 Eval、Replay Gate B 及成员按需首启场景下，冷启延迟（拉镜像、起容器/VM、等 `og-init` / `runtime-agent` 就绪）仍是主要耗时。

#### 架构设计与安全不变量

```mermaid
flowchart LR
  BG[WarmPool Reconciler<br/>受配额与并发上限约束] -->|仅标准不可变 Runtime 镜像<br/>无密钥 / 无配对凭据 / 无用户进程| SLOT[warm_pool_slots<br/>state: warming → ready]
  REQ[CreateEphemeral / 首启请求] -->|TX: FOR UPDATE SKIP LOCKED<br/>严格匹配 target × runtime × class × tenant/pool| CLAIM[原子 Claim<br/>state: claimed 不可逆]
  CLAIM -->|签发正式实例证书 & PUT /v1/config| RUN[常规 Running 实例<br/>完整 RLS + 审计 + 计费]
  RUN -->|结束或超时| DEL[永久 Delete 物理销毁<br/>严禁回池]
  SLOT -->|超 max_idle_ttl 或镜像升级| REAP[后台清扫销毁]
```

1. **硬安全边界（不可违反）**：
   - **处女与一次性原则**：池中槽位仅运行不可变标准 Runtime 镜像，处于 `og-init` 预备态（**零 `AgentUID` 用户工作负载启动、零租户/项目密钥挂载、零模型 Key、零配对凭据**）；被 `Claim` 后进入正常生命周期，销毁时**永不回池**。
   - **池隔离红线（对齐 [plan-multi-cloud-providers.md](plan-multi-cloud-providers.md) §1.3）**：
     - 跨租户公共暖池（`platform-pool`）**严格仅限 `docker` 与 `kubernetes` 模式 A + `gvisor` 沙箱等级**；
     - 其他目标（普通 Docker、SSH systemd、K8s standard、所有沙箱目标）**仅允许租户独享暖池**（按 `tenant_id` 隔离，启用 `FORCE RLS`），绝不跨租户共享。
   - **范围限制**：一期仅服务 `data_class='ephemeral'` 且使用标准 Runtime 镜像的请求（跳过自定义镜像与带 `ForkSnapshotID` 的创建），并且**绝不触发 BYOC 自动新开付费云 VM**。
2. **身份与配置交接**：
   - 预热槽位使用独立的临时预热标识启动（或在节点型目标上仅预建容器/Pod 与空卷、待 `Claim` 时执行 `Ensure` 注入正式一次性引导令牌 `ogi_` 换取 `opengent://instance/<inst_id>` mTLS 证书）；沙箱目标上若预热时已建槽位，则须通过 `TokenDeliverer` 投递新实例引导令牌并由 `runtime-agent` 轮换为正式实例证书后，控制面才下发 `PUT /v1/config`。
3. **数据模型与自愈**：
   - 新增 `warm_pool_policies`（按 `target_id × runtime_version_id × instance_class` 配置 `target_size`、`max_idle_ttl`、`enabled`，默认关闭）与 `warm_pool_slots`（`FORCE RLS`，记录 `slot_id`、`provider_handle`、`state`、`warmed_at`、`claimed_instance_id`、`expires_at`）。
   - 控制面启动与周期巡检自动清理过期槽位、已升级旧 Runtime 版本槽位以及未入账的孤儿预热容器/沙箱；未命中暖池时无感回退现有冷启路径。
4. **配额、计费与审计**：
   - 预热槽位单独计入目标物理容量占用（防止超售导致普通实例调度失败），但不计入成员运行配额；`Claim` 瞬间开始常规用量计量并写 `claimWarmPoolSlot` 审计；配置开关变更写 `updateWarmPoolPolicy` 审计。

---

### 4.2 方案 B2：高并发评测与控制面防过载护栏

#### B2.1 按目标有界并发启动准入（`StartAdmission`）

- **问题**：并行 Eval 或突发多用户创建会同时向单个 K8s 集群 / CubeSandbox / E2B 账号发起数十上百个 `Ensure`，触发上游限流或节点 I/O 雪崩。
- **设计**：
  - 在 `server/internal/lifecycle/` 与 `provider/sandbox.Router` 间引入 `TargetStartAdmission`：按 `target_id` 限制最大在途启动数（`max_concurrent_starts`）与队列上限（`max_queued_starts`）；单副本用内存信号量，多副本复用现有 Redis（与 Gateway 隧道归属表同实例）实现分布式带 TTL 租约槽位。
  - 队列满时在入口快速拒绝并返回 `429` + `Retry-After`（符合 [spec-api-errors.md](../runtime/spec-api-errors.md)），不写入无意义失败操作；支持按目标在 `target_sandbox_configs.settings` / 机器设置中配置覆盖。

#### B2.2 `ephemeral` / Eval 标签过滤与批量终止（`bulk-kill`）

- **问题**：并行评测结束后或异常中断时，需要一键清理同一 `owner_ref_id`（如 `eval_run_id`）或同一批标签下的全部临时实例，并支持预演。
- **设计**：
  - 扩展实例管理 API（spec-first 先改 `server/api/openapi.yaml` → `make gen`）：新增 `POST /projects/{projectId}/instances:bulk-delete`（限定 `data_class='ephemeral'` 或显式 `owner_ref_id`，支持 `dry_run: true` 与单次上限如 `<= 200`）。
  - 权限与安全：受项目权限、`owner_id`（成员只能清自己的，项目/租户管理员可清项目下 Eval 实例）与 `FORCE RLS` 约束；`dry_run=true` 只返回待删清单；实际执行复用 `ReleaseEphemeralInTx` / 标准删除操作链并记录聚合审计 `bulkDeleteInstances`（含 `owner_ref_id`、命中数、执行数）。

#### B2.3 控制面流式响应内存预算与只告警防滥用护栏

- **响应内存预算（`ResponseBudget`）**：在控制面/Gateway 读取实例日志（`GET /instances/{id}/logs`）、归档/诊断流等接口加入全局与单请求双层字节预算（参考 Corevelos `guestResponseBudget.ts`），超预算返回 `413` 或 `429 + Retry-After`，杜绝恶意/失控输出打爆控制面内存。
- **低误报算力滥用检测（`AbuseGuard`）**：
  - 在 `nodeagent` 周期指标与 `egress` 拦截记录中检测两类高置信信号：① 明确 Stratum 矿池域名/协议命中（复用 `opengent-egress` 审计流）；② 持续高 CPU（如 `>= 90%` 持续 `>= 5 分钟`）且 T3 活跃度（`GET /v1/activity`）及有效入站流量近零。
  - **严格保守策略**：默认仅写入安全告警事件与 `audit_logs`（`detectInstanceAbuse`）供管理员研判；任何自动休眠/限流动作必须经租户显式 opt-in 开关启用，绝不默认误杀长编译/模型推理任务。

---

### 4.3 方案 B3：多驱动可复现性能基准套件（`benchmarks/`）

#### 设计目标

参考 Corevelos 的“证据优先（Evidence-First）”基准实践，在 OpenGent 仓库建立零重依赖、可跨执行目标横向对比的基准体系，直接服务于架构选型、多云驱动验收（Stage 2/3）与回归防线。

#### 目录与 4 套标准场景

拟建 `benchmarks/`（含 `README.md`、`METHODOLOGY.md`、`harness/`、`results/`，遵守 `AGENTS.md` 不自动覆盖基线原则）：

| 套件 | 覆盖指标 | 对比目标矩阵 |
| --- | --- | --- |
| **Suite 1：生命周期延迟** | Cold Create / Warm Pool Claim / TTFC（至 `7444 /v1/status` 就绪与首条命令）/ Hibernate(Pause/Stop) / Resume / Snapshot v2 / Restore / Delete（输出 `min/p50/p95/p99/max` 与成功率） | Docker(`runc`) / Docker(`gVisor`) / K8s(Mode A/B) / SSH(`systemd`) / CubeSandbox(`Corevelos-runtime`) / E2B / OpenSandbox |
| **Suite 2：并行突发扩展** | `c = 1, 5, 10, 20, 40` 并发创建 `ephemeral` 实例的端到端墙钟时间、吞吐（`instances/s`）与 `bulk-delete` 回收耗时 | 同上，并区分开启/关闭 `StartAdmission` 与 `WarmPool` |
| **Suite 3：单节点密度与内存摊薄** | 逐步拉起 `10..150` 台实例的宿主机真实内存增量（`/proc/meminfo`）与健康探针存活率 | Docker / gVisor / SSH systemd / `Corevelos-runtime`（KVM） |
| **Suite 4：隔离税（Guest vs Host）** | CPU（SHA-256 / Zlib）、内存拷贝、10 万次 `stat()` 系统调用、2000 小文件 I/O、400 次 `fork+exec` | 宿主机基线 vs `runc` vs `gVisor` vs KVM MicroVM（`Corevelos-runtime`） |

- 全部脚本输出结构化 JSON（带硬件规格、驱动版本、是否启用暖池、脱敏环境指纹），不纳入 `make test` 常规单测，由 `make bench` 或按需在独立测试机/测试集群执行。

---

### 4.4 方案 B4：平台控制面 `/mcp` 扩展与单源 Agent Skills（`SEP-2640`）

#### 与现行 MCP 的边界区分

OpenGent 当前已存在两类 MCP 能力，边界必须保持清晰：
1. **能力中心远程 MCP 代理（`/mcp/`）**：供实例内 Agent 访问外部第三方 MCP 工具，受 `disabled_tools` 强制边界约束（见 [arch-capabilities.md](../runtime/arch-capabilities.md)）。
2. **实例内 T3 MCP 端点（`T3CODE_MCP_ENDPOINT`，`server/internal/service/mcp_endpoint.go`）**：供外部客户端操作单个实例内的 T3 线程与项目。

方案 B4 聚焦**第三类能力**：向外部 Coding Agent（Claude Code / Codex / Cursor 等）暴露 **OpenGent 自身公开文档与标准操作 Skills**，以及按需受控开放的平台管理 MCP 工具。

#### 落地设计

1. **单源 Skills 目录与公开边界门禁**：
   - 将适合对外分发的 Skills（如 `opengent-ops` 及未来面向成员/开发者的 `opengent-cli` / `opengent-sdk`）纳入单一规范源（或通过清单白名单从 `.agents/skills/` 导出），**严格排除内部研发/发布/敏感运维技能**。
   - 新增静态校验脚本 `scripts/check-skills.mjs`（接入 `make lint`）：校验 `agentskills.io` frontmatter、目录名与 `name` 一致性、LF 行尾、相对链接有效性、文件数/字节数上限、SHA-256 摘要，并扫描禁止出现真实域名/内网 IP/Token 样例。
2. **`SEP-2640`（`io.modelcontextprotocol/skills`）+ 兼容工具双暴露**：
   - 在平台只读/受控 MCP 端点声明 `capabilities.extensions["io.modelcontextprotocol/skills"]`，实现 `skills/list`、`skills/get` 与 `skill://<name>/<path>` 资源读取（返回精确 UTF-8 字节大小与小写 `sha256:{hex}`）。
   - 同时注册兼容老宿主的只读工具 `list_skills` 与 `get_skill`，与 `SEP-2640` 共用同一份校验后的内存索引。
3. **写操作红线**：
   - 平台级 MCP 端点**默认仅只读**（`read_only=true`）；若未来开启写工具，必须沿用个人/租户双 Token 隔离、租户安全策略开关、全部写操作 `audit.Record`，且所有 `high` 风险变更强制两阶段 `dry_run` + 显式人工确认。

---

### 4.5 方案 B5：受控成员 Direct SSH / IDE Remote-SSH（经 Gateway 隧道，零公网裸口）

#### 与已废弃方案的区别

历史已废弃的 [plan-member-ssh-targets.md](../archive/plan-member-ssh-targets.md)（D-098）是“成员把自己的 SSH 机器接入平台当执行目标”。方案 B5 解决的是完全不同的需求：**成员通过本地 `ssh` / `scp` / `sftp` / VS Code / JetBrains Remote-SSH 访问自己名下的 OpenGent 云端实例**，同时守住 OpenGent 的零公网端口与企业安全红线。

#### 架构设计（复用现有隧道，零公网 22 端口）

```mermaid
sequenceDiagram
  participant Client as 本地 ssh / IDE Remote-SSH
  participant Proxy as ogctl ssh-proxy (ProxyCommand)
  participant GW as OpenGent Gateway
  participant Hub as Tunnel Hub / Node 或 Instance Tunnel
  participant RA as Runtime Agent (uid 10002)
  participant SSHD as 实例内 sshd (回环 127.0.0.1:2222)

  Client->>Proxy: stdio 二进制 SSH 字节流
  Proxy->>GW: POST /instances/{id}/ssh-sessions (鉴权 + 租户开关 + owner_id 校验)
  GW-->>Proxy: 短期单次 WSS 接入票据 + 实例固定 hostKey 公钥
  Proxy->>GW: WSS /api/v1/instances/{id}/ssh-tunnel (携带短效票据)
  GW->>Hub: OpenStream(tunnelKey, instance, 7443/ssh)
  Hub->>RA: mTLS 转发至回环 127.0.0.1:2222
  RA->>SSHD: 端到端加密 SSH 协议（Gateway 不解密 SSH 载荷）
```

1. **三进程 UID 隔离绝对不可破坏**：
   - 实例内 `sshd` 仅监听回环 `127.0.0.1:2222`，由 `og-init` 启动但**仅允许登录 `agent`（`uid 10001`）账户**；`PermitRootLogin no`、`AllowUsers agent`、`PasswordAuthentication no`、`UsePAM no`、`AllowAgentForwarding no`、`X11Forwarding no`、`AllowTcpForwarding local`（受租户策略控制）、严禁 `NOPASSWD:ALL` sudo。
   - `/var/lib/opengent-runtime/identity` 与 `/run/opengent/init.sock` 对 `agent` 仍不可访问，模型 Key 仍留在 Gateway 内存（`/p/` 代换）。
2. **吸收 Corevelos 安全实践并修复其两项缺陷**：
   - **按实例轮换 Host Key + 强钉扎**：Runtime 镜像不烘焙 `/etc/ssh/ssh_host_*_key`；实例首次开启 SSH 时由 `og-init` 生成实例专属 Ed25519 Host Key 并持久化在实例受控目录，经控制 API 上报公钥；接口返回 `hostKey`，`ogctl ssh` 使用临时 `known_hosts` + `StrictHostKeyChecking=yes` 强校验（零 TOFU）。
   - **按 Grant/会话精细吊销（修复 Corevelos 粗粒度误杀缺陷）**：每条 `authorized_keys` 记录绑定唯一 `grant_id` 与 OpenSSH `expiry-time`，并通过轻量 `ForceCommand` / 会话注册表向 `og-init` 登记 `(grant_id, session_pid_group)`；撤销单个 Grant 时**仅向该 `grant_id` 关联的会话进程组发送 `SIGTERM → SIGKILL`**，不影响同一成员的其他并发 SSH/IDE 会话；支持“一键吊销全部”作为独立操作。
   - **模板/快照前清理**：快照打包仅含 `/home/agent` 与 `/workspace`，SSH 授权目录与 Host Key 放在受控运行路径（或由控制面按策略管理），避免快照 fork 继承源实例的临时授权与主机密钥。
3. **治理、开关与审计**：
   - **默认关闭**：纳入平台与租户两级显式开关（`allow_instance_ssh`，遵循 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md)）。
   - **成员私有与 Break-glass**：仅实例所有者（`owner_id`）可签发个人 SSH Grant；管理员不得进入他人实例 SSH（除非走已审计的 Break-glass 流程，且单独标记审计类型）。
   - **完整审计与脱敏**：所有密钥/令牌签发、吊销、连接建立、会话中止与失败登录查询均写 `audit.Record`（`createInstanceSSHToken` / `addInstanceSSHKey` / `revokeInstanceSSHGrant` / `readInstanceSSHAudit`，同步中英 `audit.json`），数据库仅存临时私钥哈希与公钥指纹，不存明文私钥。

---

## 五、分期路线图与待确认决策

### 5.1 建议分期顺序（不阻塞当前多云 Phase 1A 主线）

| 阶段 | 包含子项 | 前置依赖 | 预期收益 |
| --- | --- | --- | --- |
| **P0（速赢与基线实证）** | **A1-真机验收**（`Corevelos-runtime` 打通 `cubesandbox` Stage 2/3）+ **B2.1/B2.2**（有界启动准入 + Eval `bulk-delete`）+ **B3**（多驱动 Benchmark 套件） | 无（独立于多云迁移主线，可直接并行） | 补齐 `cubesandbox` 真机验收空缺；立即可量化对比 Docker / gVisor / K8s / KVM MicroVM 性能；解决并行 Eval 过载与批量清理痛点 |
| **P1（冷启与弹性跃升）** | **B1**（`ephemeral` 处女单租户暖池）+ **A1-热扩容**（`LiveResizer`）+ **B2.3**（控制面流预算 + 只告警防滥用） | B2.1 + B3 基准就绪（便于量化暖池收益） | Eval 与按需首启延迟从秒级降至亚秒级；运行中实例支持无停机升配；控制面抗大输出与挖矿滥用能力显著增强 |
| **P2（生态与开发体验扩展）** | **A2**（`Corevelos Cloud` 扩展驱动）+ **B4**（平台 `/mcp` `SEP-2640` Skills 暴露）+ **B5**（受控成员 Direct SSH / IDE Remote-SSH） | A2 需真实账号实证私有 OCI 与出站；B5 需完成产品安全开关决策 | 扩充托管 KVM 沙箱供给；面向外部 Coding Agent 提供标准化 Skills 入口；满足重度 IDE Remote-SSH 开发者诉求 |

### 5.2 待人工拍板的 4 个关键决策

在任何方案进入代码实现与 `decisions.md` 定案前，建议明确以下 4 项决策：

1. **A1 vs A2 优先级**：是否同意先推进 **A1（用自托管 `Corevelos-runtime` 完成 `cubesandbox` 真机验收 + 热扩容）**，把 **A2（`Corevelos Cloud` 独立 SaaS 驱动）** 排在多云 Phase 1 之后且以真机私有镜像/出站实证为前提？
2. **B1 暖池的适用范围**：一期暖池是否严格限定在 **`data_class='ephemeral'`（Eval / 临时任务）**，还是同步覆盖成员普通交互实例的首启？
3. **B5 成员 Direct SSH 是否纳入产品路线**：在已有 T3 Web/Desktop 终端与 `code-server` 的前提下，是否需要为成员开放经 Gateway 隧道的 `ssh` / IDE Remote-SSH（租户默认关闭、显式开启）？
4. **B4 平台 `/mcp` 的开放边界**：一期是否仅暴露公开 Skills（`SEP-2640` 只读），还是同步开放租户级只读查询工具（如列出实例/目标状态）？
