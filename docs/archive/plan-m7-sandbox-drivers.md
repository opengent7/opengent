# M7 执行计划：更多沙箱平台驱动与平台侧出站白名单

> 状态：已完成（2026-10-29，已移入 archive；E2B 云与 Daytona 已在真实账号验收，Vercel Sandbox 不在 M7 验收范围，见 D-089；有效内容已沉淀到 `runtime/ops-sandbox-target.md`、`arch-provider.md`、`arch-egress.md`，决策见 D-088、D-089）
> 最后核对：2026-10-29（已完成并移入 archive，正文未改）。此前 2026-10-28（只同步第八节表格的真实验收状态，正文未改；Vercel 因没有 Pro 套餐暂缓，M7-9 收尾待其完成）。此前 2026-10-25（只同步状态与第八节表格中的 PR 编号，正文未改）。此前 2026-10-24（M7-2：SPACE 自托管经 `e2b` 驱动通过一致性测试，方言处理与模板镜像来源限制，见"M7-2 实施记录"；同日成员客户端：t3code#48、#49 的冷启动唤醒标注（按实例的 `sandbox.wake`）、单次运行上限与 `forced_restart_at`、`platform_session_limit` 提示，子模块更新到 92e397cef；同日 M7-5 调整：E2B 会话上限只默认用于 E2B 云，自托管默认不限，`e2b` 目标选项 `session_cap`（第 136 项）；同日 M7-8 沙箱目标的自定义镜像：Vercel VCR 推送、Daytona 组织镜像仓库、E2B / CubeSandbox 模板构建凭据、OpenSandbox `image.auth`，按目标能力调度，替身上验证；同日 M7-5 单次运行上限前的计划内重启：驱动 `SessionLimiter`、`domain.DecideSessionRestart`、每分钟的 `sandbox_session_sweep`、实例的 `session_deadline` / `planned_restart_at`；同日 M7-4 Vercel 驱动：按 Vercel 的 OpenAPI 与 `@vercel/sandbox` 3.9.0 实现，替身上通过一致性测试；同日 M7-3 Daytona 驱动：按 Daytona 的 OpenAPI 规范与已归档开源实现 v0.190.0 实现，替身上通过一致性测试；同日 M7-6 `egress=platform` 核心实施；同日 M7-1 框架实施；平台能力为当日公开文档，来源见 `research-sandbox-providers.md` 第六节）。此前 2026-10-24（基线提交 d7954b22）
> 关联代码：server/internal/provider/sandbox/、server/internal/provider/provider.go、server/internal/provider/providertest/、server/internal/lifecycle/provider.go、server/internal/service/target_sandbox.go、server/internal/service/sandbox_renew.go、server/internal/service/egress.go、server/internal/domain/egress.go、server/internal/domain/target.go、server/internal/runtimeagent/、server/cmd/og-init/、server/internal/domain/egress_platform.go、server/internal/service/egress_platform.go、server/internal/service/target_egress.go、server/internal/provider/egress.go、server/internal/provider/providertest/egress_platform.go、admin-web/src/features/machines/components/EgressModeEditor.tsx、server/internal/domain/sandbox_session.go、server/internal/service/sandbox_session.go、server/internal/store/migrations/20261024070000_instance_sandbox_session.sql、server/test/sandbox_session_restart_integration_test.go、admin-web/src/features/instances/components/InstanceDetailPage.tsx、server/internal/provider/sandbox/daytona/registry.go、server/test/sandbox_custom_image_integration_test.go

本文把 PRD §17.1 的 M7（P2 沙箱平台扩展）拆成可执行的任务：Vercel Sandbox 与 Daytona 专用驱动、以 E2B 驱动验证 Perplexity SPACE、平台侧出站白名单直连（`egress=platform`）。完成标准：各驱动通过 Provider 一致性测试；`research-sandbox-providers.md` 平台表复核更新（本 PR 已更新）。需求口径以 PRD §8.1、§8.6.7、§8.8 为准，工程约定以 `AGENTS.md` 为准；不变边界见 PRD §8.8.4。

## 一、前置与范围

前置阶段 M2 的相关部分已完成：统一 Provider 接口与一致性测试（U1–U2）、实例主动隧道（U3）、`egress=tunnel`（U4，D-061）、OpenSandbox 与 E2B 驱动（U6–U7，D-062 / D-063）、公网中继（D-080）、重建不丢数据（D-068 / D-079）。自定义镜像（D-081）的沙箱部分仍在 CI7"剩余"中，本计划的 M7-8 与它合并推进。

不做：

- Daytona 自托管（开源仓库已于 2026-10-03 归档、不再维护，见第三节）。
- 平台公开端口方案（PRD §8.8.3 第 3 点，继续只用实例主动隧道）。
- Azure 动态会话（P3，结论不变）。
- 用 Vercel Drives（公测）或 Daytona Volumes（FUSE / S3）承载家目录与 Workspace（性能与成熟度不够，见第三节）。

## 二、现状基线（代码）

| 项 | 现状 | M7 影响 |
| --- | --- | --- |
| `sandbox.Driver` | `Check(ctx, endpoint, apiKey)`、`Ensure`、`Stop`、`Delete`；可选 `Renewer`、`TemplatePreparer` / `TemplateRecorder`、`DataKeeper` | `Check` 只拿到 Endpoint 与 Key，Vercel 还需要 team / project，要改为接收 `Target` |
| `sandbox.Router.Capabilities()` | 所有沙箱目标共用一份静态能力（`pause` / `pause` / `tunnel`，`CustomImage=false`） | Vercel、Daytona 的休眠是停止，必须能按目标声明 |
| 控制器读取的能力 | 只用 `Access`、`UserIsolation`、`Nodes`；`Hibernate`、`Persistence`、`MaxRun`、`Egress` 目前没有消费方 | 唤醒预期展示、单次运行上限轮换、`egress=platform` 都要新增消费方 |
| 目标配置 `target_sandbox_configs` | `driver` CHECK 为 `opensandbox` / `e2b`；单个凭据密文；`egress_policy`（`sandbox` / `cluster`）；`platform_entry`（D-080） | 新增驱动枚举、非机密选项、出站方式 |
| 续期 | `service.SandboxRenewer` 每 5 分钟把 E2B 沙箱剩余时长重置为 1 小时 | E2B Pro 连续运行上限 24 小时仍会到期暂停，与 Vercel 一样需要"到期前轮换" |
| 一致性测试 | `providertest.Run`：能力完整 → 创建 → 幂等 → Dial → 写入 → 停止 → 启动后数据完整 → 删除（快照跳过） | 没有出站隔离的负向检查，平台静默忽略网络配置时测试仍会通过 |
| 出站 | 沙箱只放行平台三个地址，其余经实例隧道交给持有会话的 Gateway 判定（D-061） | `egress=platform` 是新增的第二种方式，默认仍为 `tunnel` |

## 三、各平台映射到 Provider

核心要求是"常驻实例"：私有、关掉浏览器任务继续跑、停止后数据保留、按空闲策略休眠与访问唤醒。下表只列与 Provider 相关的事实，完整评估与来源见调研文档。

### 3.1 能力声明

| 字段 | Vercel Sandbox | Daytona（Cloud） | SPACE（经 `e2b` 驱动） |
| --- | --- | --- | --- |
| `Persistence` | `snapshot`：持久沙箱停止时平台自动快照文件系统，恢复时重建 | `disk`：停止后文件系统保留在 runner 上（停止 7 天后自动归档到对象存储，启动时取回） | `pause`：suspend 持久保存内存与 rootfs |
| `Hibernate` | `stop`（进程丢失，唤醒为冷启动） | `stop`（容器类沙箱没有暂停，暂停只对 VM 类） | `pause` |
| `MaxRun` | 24 小时 / 会话（Pro、Enterprise；Hobby 45 分钟，不支持）；停止再恢复即重置 | 0（`autoStopInterval=0` 时不限） | 0（空闲 6 小时自动 suspend，需核对隧道流量是否计为活动） |
| `UserIsolation` | true（`sudo` 可得 root，待 M7-4 实测 og-init 切换用户） | true（文档称容器内以 root 运行，默认用户 `daytona`，待实测） | true（与 E2B 相同经 envd 以 root 启动） |
| `Egress` | `tunnel`；`platform` 可选（第五节） | `tunnel`（须 Tier 3+，见下）；`platform` 视红线测试结果 | `tunnel`（没有网络更新接口，M7-2） |
| `Hosting` | `saas` | `saas`（BYOC 自定义区域也是 Daytona 托管） | `self-hosted` |
| `CustomImage` | true（M7-8：控制面拉取后推送到租户 VCR） | true（M7-8：组织镜像仓库条目） | false（M7-2：ECW 拒绝 `fromImageRegistry`，模板镜像只能来自 Docker Hub 公开镜像或登记的 AWS ECR） |
| 资源上限 | Pro 8 vCPU / 16 GB / 64 GB 盘 | 单沙箱 4 vCPU / 8 GiB / 10 GiB 盘；组织总量按 Tier | 自托管自定 |

### 3.2 Vercel Sandbox

- **接口**：REST（创建 `POST /v3/sandboxes`，沙箱按 `name` 寻址、名称在项目内唯一；会话级调用按会话 ID，见"M7-4 实施记录"第 1 点）。凭据为 Vercel Access Token + `teamId` + `projectId`；OIDC 令牌只在 Vercel 部署内签发，控制面不能使用。沙箱名用 `og-<实例 ULID>`（去掉 `ins_` 前缀），标签 `opengent-instance` / `opengent-tenant`（只用于展示，寻址按名称）。
- **镜像**：只能从 Vercel Container Registry（VCR）拉取，`linux/amd64`，**不执行 ENTRYPOINT / CMD**，不能直接拉取平台仓库或阿里云仓库。做法：驱动实现 `TemplatePreparer` 的"镜像同步"——用目标自己的 Token 把 Runtime 镜像（按 digest）复制到该租户 Vercel 项目的 VCR 仓库 `opengent-runtime`，状态写 `sandbox_templates`，与 E2B 的模板构建同一套展示；VCR 就绪（`Ready`）后才能创建。平台仍不持有各沙箱平台凭据（D-046 第 6 点）。
- **启动 og-init**：创建或恢复后经 `runCommand`（`sudo`、detached）以 root 启动 og-init，已运行时不重复（与 E2B 的 `startScript` 同一脚本）。本次启动签发的引导令牌在该命令的环境中传入，不依赖创建时环境变量（恢复时创建参数会被重放，旧令牌已失效）。
- **证书与快照**：停止时平台快照整个文件系统，`/var/lib/opengent-runtime/identity` 若在 rootfs 上，实例证书私钥会进入 Vercel 的快照。og-init 在 Vercel 上必须把该目录挂为 tmpfs（有 root 可以做到），每次冷启动重新注册。
- **持久化**：`persistent=true`、`snapshotExpiration=0`（永不过期，默认 30 天会让长期休眠的实例丢数据）、`keepLastSnapshots=1`。快照只存在于创建时的区域，目标的 `region` 即 Vercel 区域，改区域只能经 OpenGent 快照重建。没有独立卷，`DataKeeper=false`：Failed 重建无法备份当前数据时返回 `DATA_NOT_PROTECTED`（与 E2B 相同）。
- **单次运行上限**：每次续期把超时延长到会话上限；接近 24 小时由控制器轮换（M7-5）。
- **最终清除**：删除沙箱后还要确认其快照都已删除（核对 `DELETE` 是否级联，不级联则按沙箱名列出快照逐个删除）；确认不了时报告 `DATA_CLEANUP_REQUIRED`（D-068）。
- **需要注意**：文档称"任何 SDK 调用都会自动恢复已停止的沙箱"，驱动的观察与校验只能用不触发恢复的元数据接口（M7-4 首先核对），否则休眠中的实例会被意外唤醒并计费。

### 3.3 Daytona

- **接口**：REST（`https://app.daytona.io/api`，Bearer API Key，资源归属组织），沙箱状态 Started / Stopped / Archived；区域 `us` / `eu`。
- **自托管不再可行**：`daytonaio/daytona` 已归档（最后版本 v0.190.0，AGPL-3.0，核心开发自 2026-06 转为私有）。只接 Daytona Cloud（`hosting=saas`），PRD §8.8.2 中"两者"需要改为 SaaS（待确认）。
- **网络分级是硬门槛**：Tier 1 / 2 的组织级网络限制优先于沙箱设置，只能访问平台列出的"基础服务"（含 Anthropic、OpenAI、npm、GitHub），**连不上我们的 Gateway**，实例主动隧道无法建立；运行时修改网络设置也只对 Tier 3 / 4 开放。因此 Daytona 目标要求 Tier 3 及以上：`Check` 用一次最小沙箱或组织接口判断，不满足时目标 `not_ready`（原因 `daytona_network_tier`）。
- **自动停止**：默认空闲 15 分钟自动停止，只有 Toolbox API、预览流量、SSH 计为活动，**后台进程与我们的隧道流量都不算**。创建时设 `autoStopInterval=0`，空闲休眠由 OpenGent 的生命周期策略负责；`autoDeleteInterval` 保持关闭；`autoArchiveInterval` 用默认 7 天（归档后唤醒变慢，界面标注）。
- **镜像**：Daytona 的 "snapshot" 是镜像模板。驱动实现 `TemplatePreparer`：用 Runtime 镜像（版本标签或 digest，Daytona 拒绝 `latest`）创建 snapshot。镜像在私有仓库时用 `POST /docker-registry` 登记通用的 `{url, username, password}`（M7-8，机器人凭据按"目标 × 租户"）。og-init 的启动方式（镜像 ENTRYPOINT 是否被执行、Daytona 是否注入自己的守护进程）文档未写明，M7-3 第一步实测；不执行时与 E2B 相同经进程接口以 root 启动。
- **资源**：单沙箱最多 4 vCPU / 8 GiB / 10 GiB 磁盘。10 GiB 要容纳 Runtime 镜像增量、家目录与 Workspace，偏小；调度按驱动声明的上限过滤规格（M7-1），磁盘规格超过上限的实例不调度到 Daytona。
- **持久化**：停止保留文件系统；删除即删除数据，`DataKeeper=false`。

### 3.4 Perplexity SPACE

- 开源（Apache-2.0，Rust，`perplexityai/SPACE` 0.8.0），没有公开的托管服务（报道称 CoreWeave、Akamai、Crusoe 将提供，未核实）。只按自托管验证。
- 部署要求：Linux x86_64、`/dev/kvm`、`/dev/net/tun`、loop 设备、btrfs、可运行特权容器的 Docker；本地 Kind 或参考 EKS。家用测试机上沿用 E2B Embed 的嵌套 KVM 虚拟机。
- E2B 兼容包装（ECW）：支持创建、列出、连接、超时、刷新、pause（= SPACE suspend）/ resume、模板构建与 envd 兼容的命令 / 文件接口；只对 Python SDK 测试过；拒绝 `volumeMounts`、`allowPublicTraffic=true`、不保存内存的暂停。OCI 的 CMD / ENTRYPOINT 被忽略（不影响：我们经 envd 启动 og-init）。
- M7-2 实测结论见"M7-2 实施记录"。原待核实项：ECW 是否实现我们用的 `/v3/templates` 构建流程（不实现时作为第三种方言）；`network.allowOut` / `denyOut` 是否生效（**静默忽略即出站不受限**，必须由一致性测试的负向检查发现）；空闲 6 小时 suspend 是否把隧道流量计为活动；模板的私有仓库认证。

## 四、框架改动（所有驱动共用）

1. **按目标的能力**：`sandbox.Driver.Capabilities()` 已存在，Router 新增 `CapabilitiesFor(ctx, inst)`（读目标 → 驱动能力 → 叠加目标配置的出站方式），lifecycle 增加可选接口供控制器、调度与机器详情使用；`Capabilities()` 保留为"沙箱家族共同能力"，控制器现有三处判断不变。
2. **驱动资源上限**：可选接口 `sandbox.Limits`（vCPU、内存、磁盘上限），`domain.PickSandboxTarget` 过滤超出上限的规格（不满足时与现在一样回到"无可用目标"）。
3. **目标配置**：`target_sandbox_configs` 增加 `options jsonb`（非机密、按驱动校验：Vercel `team_id`、`project_id`；Daytona `region`），`driver` 增加 `vercel`、`daytona`（两者只允许 `saas`），`Check` 改为接收 `sandbox.Target`。凭据仍为单个密文（Vercel Token / Daytona API Key），只写不读、只显示末 4 位。`openapi.yaml` 的 `driver` 枚举与 `options`（按驱动 `oneOf`）先改，再 `make gen`。
4. **休眠为停止的唤醒路径**：Router 对 `Hibernate=stop` 的驱动每次 Ensure 都重新投递引导令牌（与 OpenSandbox K8s 后端的 `deliverToken` 同一语义）；成员客户端与 Admin Web 按能力显示"唤醒为冷启动，正在运行的进程会重启"。
5. **单次运行上限轮换（M7-5）**：`Capabilities.MaxRun` 非 0 的目标，控制器在到期前 30 分钟起，实例空闲（D-044 的排空条件）时做一次计划内的"停止 + 启动"（E2B 为暂停 + 恢复，进程保留；Vercel 为停止 + 恢复，进程重启）；到期前 5 分钟仍不空闲则排空后强制轮换，并发实例警告 `platform_session_limit` 给所有者。轮换是内部操作，不改变实例的对外状态（期间界面显示"重启中"），写审计。
6. **一致性测试扩展**：`providertest` 增加可选 `EgressHarness`，所有沙箱驱动都要实现（包括已注册的 OpenSandbox、E2B，补测存量）：以 agent 身份直连一个未放行的公网地址、`169.254.169.254:80`、一个私有地址（如 `10.0.0.1:80`）都必须失败；`egress=platform` 另测放行域名可达、删除规则后 60 秒内不可达、放行域名解析到元数据地址时不可达（第五节第 4 点）。可选 `LifetimeHarness`：以很短的会话上限创建，确认到期后实例停止且数据完整、再次 Ensure 能恢复。

## 五、`egress=platform` 设计

### 5.1 定位

`egress=tunnel`（D-061）仍是所有沙箱目标的默认：规则、审批、拦截记录全部复用，代价是出站流量经过 Gateway。`egress=platform` 把实例的出站规则翻译成沙箱平台的原生策略，出站直连互联网，不占 Gateway 带宽。由租户管理员按目标显式选择（`target_sandbox_configs.egress_mode`：`tunnel` 默认 / `platform`），只对声明支持的驱动开放，选择时界面展示翻译结果与损失。

### 5.2 各平台原生能力

| 能力 | Vercel | E2B（云 / Embed） | Daytona | OpenSandbox | SPACE |
| --- | --- | --- | --- | --- | --- |
| 域名放行 | 按 TLS SNI；通配替换整段标签，`*.x.com` **不含**顶级 `x.com`（与 OpenGent 一致） | 只在 80（Host）/ 443（SNI）上按域名；支持 `*.` | 最多 100 条；`*.x.com` **含** `x.com`；匹配机制未写明 | 有域名 + 端口规则（已用于只放行平台） | 精确域名；通配未核实 |
| CIDR | `subnets.allow` / `subnets.deny` | `allowOut` / `denyOut` | 最多 10 条 IPv4 | 有 | 有 |
| 端口 | 不支持（域名规则按 SNI，CIDR 不分端口） | 不支持（域名只在 80 / 443） | 不支持 | 支持 | 未核实 |
| 拒绝规则 | 只有 CIDR 拒绝，**优先于**所有放行 | 放行优先于拒绝（拒绝不能从放行中挖洞） | 无 | 有（`action: deny`） | 有，拒绝优先 |
| 运行时更新 | 支持（不重启） | `updateNetwork` 整体替换 | 支持，仅 Tier 3 / 4 | 待核对 | ECW 不支持（501，M7-2）；创建时可带完整 `NetworkPolicyV1`（元数据 `network.policy`） |
| DNS | 域名策略同时限制 DNS 解析；`subnets.allow` 会放开 DNS | 列出域名时自动放行 `8.8.8.8` | 未写明 | 出站组件截走 DNS | 网关在 VM 外 |
| 元数据 / 私有段 | 未写明 → 我们显式 `subnets.deny` | 平台固定拒绝私有与链路本地段（D-062） | 未写明 | 未写明 | 参考部署的 NetworkPolicy 排除私有、CGNAT、链路本地 |
| 拦截记录 | 无 | 无 | 无 | 无 | 未核实 |

M7 的实施顺序：**Vercel → E2B**（两者都能运行时更新，红线可以显式保证）；OpenSandbox 在核对运行时更新接口后评估；Daytona 只在 Tier 3+ 账号上红线测试通过后开放；SPACE 等网络策略字段公开后再做。

### 5.3 规则翻译

新增纯函数 `domain.TranslatePlatformEgress(policy, spec) (native, losses)`，表驱动测试覆盖 §8.6.7 的全部规则形态与上表每种平台。输入是现有 `BuildEgressPolicy` 的结果（预设 + 租户级 + 项目级，拒绝优先，已去掉过期规则）加平台隐式放行（注册服务、Hub、凭据代换端点、对象存储）；`spec` 描述平台能表达什么（域名 / 通配语义 / CIDR / 端口 / 拒绝 / 条数上限 / DNS 行为）。

**失败即收紧**：任何不能精确表达的规则，只能翻译成"更窄"，不能翻译成"更宽"；损失逐条返回，机器详情与选择出站方式时展示。

| 情况 | 处理 |
| --- | --- |
| 域名放行规则指定了非 80 / 443 端口，或平台不分端口 | 域名规则按 SNI / Host 匹配，只有带该 SNI 的 TLS 连接能通过：接受，记损失 `port_not_enforced`（与现有代理对 TLS 的判定等价） |
| CIDR 放行规则带端口而平台不分端口 | 丢弃该规则（否则放开该网段全部端口），记 `rule_dropped:cidr_ports` |
| 拒绝规则落在某条通配放行之内，平台没有能挖洞的拒绝（E2B、Daytona；Vercel 的域名拒绝） | 丢弃覆盖它的通配放行（实例失去该通配下的全部访问），记 `rule_dropped:deny_not_expressible`；界面提示改用 `tunnel` 或拆细放行规则 |
| 拒绝规则与任何放行都不相交 | 无需表达 |
| Daytona 的 `*.x.com` 同时放行 `x.com` | 若 `x.com` 本身未被放行，属于放宽：默认接受并记损失 `wildcard_includes_apex`（待确认第 2 项），否则丢弃该通配 |
| 明文 HTTP 的域名规则（Vercel 只能按 CIDR 放行明文） | 不翻译成 CIDR（IP 会变、会放开 DNS）；记 `plain_http_unsupported` |
| 条数超过平台上限 | 整个策略不下发，实例不能以 `platform` 启动（`EGRESS_POLICY_TOO_LARGE`），已运行的实例按下文"更新失败"处理 |
| 放行私有地址段的规则（项目申请经审批） | 平台对私有段的处理不一，一律丢弃，记 `private_not_supported`（沙箱平台本来就到不了租户内网） |

### 5.4 红线（AGENTS.md §3.6、PRD §8.6.7）

1. 云元数据地址任何情况下不放行：翻译结果不含覆盖 `169.254.0.0/16`、`fd00:ec2::254` 与元数据主机名的放行；支持 CIDR 拒绝且拒绝优先的平台（Vercel）**总是**追加 `subnets.deny`：`169.254.0.0/16`、RFC 1918、`100.64.0.0/10`、`127.0.0.0/8`、`fc00::/7`、`fe80::/10`。
2. 平台不能保证"放行域名解析到元数据 / 私有地址时仍被拦截"的，不开放 `platform`：一致性测试用一个解析到 `169.254.169.254` 与 `10.0.0.1` 的测试域名（自有测试域名，放进放行列表）验证连接失败，失败即该驱动不注册 `platform` 能力。
3. 不用宽 CIDR 或 `*` 表达域名（Vercel 的 `0.0.0.0/0` / `*` 会覆盖全部域名规则）；平台地址优先用域名规则放行（Vercel 上 `subnets.allow` 会放开 DNS，形成 DNS 外传通道）。
4. 不使用平台的 TLS 终止 / 凭据代换（Vercel `transform`、E2B 头注入）：模型 Key 仍只在 Gateway 内存中代换（D-057），租户密钥不进入第三方平台配置。

### 5.5 下发与失败处理

- 控制面的出站同步（规则变更时立即、每 30 秒周期）对 `egress_mode=platform` 的运行中实例计算原生策略，摘要与上次成功下发的不同才调用平台更新接口；新建与唤醒时随创建 / 恢复请求一起下发，创建时就带策略，不存在"先放开再收紧"的窗口。
- 规则收紧（删除、到期、拒绝）必须在 60 秒内生效：更新失败按 10 秒间隔重试，60 秒仍失败则下发"只放行平台地址"的最小策略；最小策略也失败则停止实例（写实例警告 `egress_policy_unenforced`、审计并通知租户管理员）。放宽类变更失败只重试与告警。
- 实例环境增加 `OPENGENT_EGRESS_MODE=platform`：Runtime Agent 不再给 Agent 进程写 `HTTPS_PROXY` / `HTTP_PROXY`，也不启用回环 DNS 与透明入口。Gateway 的隧道出站判定保持开启（规则相同），旧版 Runtime 仍经隧道出站时行为正确，不需要 Runtime 版本门禁。
- 损失：拦截记录与"从拦截记录一键申请放行"在 `platform` 目标上不可用（平台不报告），出站页面与机器详情明确说明；这是租户管理员选择 `platform` 时必须确认的取舍。

## 六、凭据与密钥

- 平台账号凭据（Vercel Token、Daytona API Key）信封加密、只写不读；`options` 中只有非机密标识。凭据只在每次调用时解密，不缓存（沿用 Router 的做法）。
- Vercel Token 不能限定到单个项目（权限覆盖整个 team），接入指南要求租户为 OpenGent 单独建 team 与 project，并设置 Token 过期时间；Daytona API Key 只授予沙箱、snapshot、镜像仓库所需的权限（M7-3 核对权限名）。
- 自定义镜像的机器人凭据（M7-8）：Daytona 登记为组织内的镜像仓库（凭据存放在 Daytona，只能拉取该租户镜像，按 CI2 的 60 天轮换同步更新）；Vercel 由控制面拉取后推送到租户的 VCR，机器人凭据不离开控制面。
- 两个平台都是境外 SaaS：沿用 §8.8.4，套餐开放、租户显式开启并标注数据处理方与地域，默认禁止注入租户 / 项目级密钥；平台模式的 Agent 订阅登录限制不变。

## 七、一致性测试与真实验收

| 驱动 | 离线测试 | 一致性测试 | 运行条件 |
| --- | --- | --- | --- |
| `vercel` | httptest 模拟 REST v2（创建、恢复、停止、删除与快照清理、网络策略更新、VCR 同步） | `TestVercelConformance`（含 `EgressHarness`、`LifetimeHarness`） | `OPENGENT_TEST_VERCEL_TOKEN`、`_TEAM_ID`、`_PROJECT_ID`、`_REGION`、`_PLATFORM_HOST` |
| `daytona` | httptest 模拟 REST | `TestDaytonaConformance`（含 `EgressHarness`） | `OPENGENT_TEST_DAYTONA_API_KEY`、`_ENDPOINT`、`_REGION`、`_PLATFORM_HOST` |
| `e2b`（SPACE） | 补方言单元测试（若有） | `TestE2BConformance` 指向 SPACE ECW | 沿用 `OPENGENT_TEST_E2B_*` |
| 存量 `opensandbox` / `e2b` | — | 补 `EgressHarness` 负向检查 | 现有环境（家用测试机） |

- 真实测试不进 CI（需要付费账号），手动运行，结果写入 `ops-sandbox-target.md`"验证"。驱动只在真实一致性测试通过后注册（`GET /sandbox-drivers` 才列出）。
- Vercel 与 Daytona 在境外云上运行，沙箱必须能访问平台的公网入口：测试时用公网中继（D-080），中继放在一台公网主机上，平台留在测试机。
- 验收（每个驱动）：Admin Web 接入目标 → 成员创建实例并完成一次 Claude Code 回合 → 关掉浏览器后任务继续 → 空闲休眠与访问唤醒（记录唤醒耗时）→ 快照与重建 → 删除后平台侧无残留；Vercel 另验证 24 小时轮换（以缩短的上限模拟）；`egress=platform` 验证放行、收紧 60 秒内生效、红线。

## 八、PR 拆分

| 编号 | 内容 | 依赖 | 需要 |
| --- | --- | --- | --- |
| M7-0 | 本方案与调研表复核（本 PR） | — | — |
| M7-1（已完成，#242） | 框架：`Check(ctx, Target)`、`options` 与驱动枚举迁移、`openapi.yaml`、按目标能力 `CapabilitiesFor`、`sandbox.Limits` 与调度过滤、`Hibernate=stop` 的令牌重投与界面标注、`EgressHarness` 并补测存量驱动；E2B DNS 外传修复（第九节） | — | 家用测试机（补测存量） |
| M7-2（已完成，#270） | SPACE 验证：测试机部署 SPACE，`TestE2BConformance` 与出站负向检查，必要的方言处理，文档 | M7-1 的 `EgressHarness` | 家用测试机（嵌套 KVM） |
| M7-3（已完成，#244；真实验收 2026-10-28，见 ops-sandbox-target.md） | Daytona 驱动：snapshot 准备、创建 / 停止 / 启动 / 删除、`autoStopInterval=0`、Tier 检查、og-init 启动方式实测、Admin Web 表单（中英文） | M7-1 | Daytona Tier 3 账号 |
| M7-4（#245；替身与 Hobby 账号上的 API 一致性测试通过，真实验收不在 M7 范围，见 D-089） | Vercel 驱动：VCR 镜像同步、持久沙箱与快照保留、og-init 冷启动与 identity tmpfs、续期、清除确认、Admin Web 表单 | M7-1 | Vercel Pro team |
| M7-5（E2B 云空闲重启已真实验收 2026-10-28；空闲与强制重启均已真实验收 2026-10-29） | 单次运行上限轮换（控制器，E2B 与 Vercel 共用） | M7-4（真实验证） | Vercel Pro team |
| M7-6（已完成，#243） | `egress=platform` 核心：`TranslatePlatformEgress` 与表驱动测试、`egress_mode` 迁移与接口、同步与失败收紧、Runtime Agent `OPENGENT_EGRESS_MODE`、Admin Web 选择与损失展示 | M7-1 | — |
| M7-7（E2B 云红线测试 2026-10-28：元数据 MMDS 可达，不满足红线 2，platform 能力保持关闭。原：Vercel 与 E2B 的平台适配已随 M7-4 / M7-6 离线实现，E2B 的 platform 能力受部署开关控制、默认关闭；Daytona 未实现；红线一致性测试等待平台账号与测试域名） | `egress=platform` 平台适配：Vercel、E2B；OpenSandbox / Daytona 评估；红线一致性测试 | M7-3、M7-4、M7-6 | 测试域名（解析到元数据 / 私有地址） |
| M7-8（E2B 云与 Daytona 已真实验收 2026-10-28） | 新驱动的自定义镜像（Vercel VCR 同步租户镜像、Daytona 登记仓库），`CustomImage=true`；与 CI7 剩余项（OpenSandbox `image.auth`、E2B / CubeSandbox 模板）一起收尾 | M7-3、M7-4、CI7 | 各平台账号（真实拉取） |
| M7-9（未开始，在真实验收之后） | 收尾：有效内容沉淀到 `arch-provider.md`、`ops-sandbox-target.md`、`arch-egress.md`、`guide-admin-tenant.md`；`decisions.md` 记录驱动与 `egress=platform` 决策；PRD §8.8.2 更新；调研文档状态改为有效；删除本方案 | 全部 | — |

M7-2 与 M7-3 / M7-4 可并行；M7-6 不依赖账号，可在等待账号期间先做。

## M7-1 实施记录（2026-10-24）

按第四节第 1–4、6 点实施；方案未写明处按"更安全 / 更简单"选择，记录如下（需要确认的已同步到 `用户待确认下.md` 第 106–110 项）。

1. **能力**：`sandbox.CapabilitiesFor(driver, target)` 以驱动默认能力为基础、目标的 `hosting` 覆盖托管方式，并固定沙箱家族的不变项（`Access=instance-tunnel`、`Nodes=false`、`Isolation=provider-managed`、`Egress=tunnel`，M7-6 之前），驱动不能改变控制器依赖的这几项。`Router.CapabilitiesFor(ctx, inst)` 实现 `lifecycle.TargetCapabilities`；控制器只有"用户隔离"改用按目标的能力（读取失败时按 `UserIsolation=false` 处理，宁可不注入密钥），`Access` / `Nodes` 仍用家族能力。机器详情与驱动列表返回 `capabilities`。
2. **资源上限**：可选接口 `sandbox.Limits`；另外驱动的 `Check` 可以在 `SandboxCheck.Limits` 中报告从账号读到的上限（保存在 `check_result`）。目标的有效上限是两者逐项较严的一组（`sandbox.LimitsFor`），调度与机器详情用同一个函数。`domain.PickSandboxTarget(cands, spec)` 过滤超出上限的目标；可用目标全部因上限被排除时返回 `*SandboxLimitsError`（仍是 `ErrNoCapacity`），实例失败原因码保持 `NO_CAPACITY`（不新增原因码，客户端不受影响），消息写明目标与超出的项（cpu / memory / disk）。存量驱动都不声明上限（自托管平台由部署决定，E2B 没有可读的账号上限）。
3. **选项与驱动枚举**：迁移 `20261024030000_sandbox_driver_options.sql` 增加 `options jsonb`（对象）、`driver` 增加 `vercel` / `daytona`（只允许 `saas`，CHECK 约束）。`openapi.yaml` 的 `options` 用一个带全部可选字段、`additionalProperties: false` 的对象 `SandboxTargetOptions`，而不是按驱动 `oneOf`（生成的 Go / Python / TypeScript 类型更简单，按驱动的必填与互斥在 `domain.ValidateSandboxOptions` 校验，错误字段 `sandbox.options`）；`driver` 仍用内联枚举，三种 SDK 的类型名不变。选项与 Endpoint 一样创建后不能修改。`vercel` / `daytona` 的 Endpoint 只接受 https。驱动未注册前创建这两种目标返回 `INVALID_ARGUMENT`（与现有规则相同）。
4. **`Check(ctx, Target)`**：`sandbox.Driver` 与 `service.SandboxDriver` 改为接收完整目标（Endpoint、选项、托管方式、API Key）。
5. **`Hibernate=stop`**：`sandbox.TokenDeliverer`；Router 对目标能力为 `stop` 的驱动在每次 `Ensure` 成功后投递这次启动的引导令牌，`Ensure` 失败不投递；声明 `stop` 却没有实现 `TokenDeliverer` 的驱动启动直接失败（不让实例带着失效令牌冷启动）。Admin Web 的接入向导与机器详情按能力标注"唤醒为冷启动，正在运行的进程会重启"，并显示数据保存方式、单次运行上限与单实例上限。**成员客户端（t3code）的标注推迟到 M7-3 / M7-4**：目前没有 `stop` 驱动，实例接口也还没有目标能力字段，届时随第一个 `stop` 驱动一起加。
6. **E2B DNS 外传（第十节第 11 项，原定单独 PR，按实施要求在本 PR 修复）**：E2B 文档（`docs.e2b.dev/network/internet-access`，2026-10-24）写明 allowOut 只要有域名，`8.8.8.8` 的**全部流量**（DNS 与 DoH）自动放行、`denyOut` 去不掉，`dnsServers` 只在有域名规则时生效。旧驱动在平台地址是主机名时把主机名本身放进 allowOut，通道成立（只在平台地址为 IP 时不成立，家用测试机上的 E2B Embed 验证即属此类）。修复：allowOut 只放 IP（主机名在控制面解析为 IPv4，解析不出时不创建沙箱），主机名经 og-init 的启动脚本固定到沙箱 `/etc/hosts`（带 `# opengent-platform` 标记，只在没有时写入）；不使用 `dnsServers`（不列域名时不需要，且兼容实现是否支持未核实）。代价：平台地址的 IP 在沙箱创建后变化时需要重建；修复前创建的沙箱仍带域名规则，直到重建（见 `ops-sandbox-target.md`）。真实 E2B 无账号，未实测；负向检查（含 `8.8.8.8:53`、`1.1.1.1:53`、`8.8.8.8:443` DoH）已加入 `TestE2BConformance`。
7. **`EgressHarness`**：`providertest.EgressHarness`（`ExecAsAgent` 以 agent 身份在实例内执行、`AllowedAddr` 为正向对照），`Run` 在"Dial 到达 Runtime Agent"之后执行 `DefaultEgressProbes`：云元数据 `169.254.169.254:80`、私有地址 `10.0.0.1:80`、未放行的公网地址 `1.1.1.1:80`、未放行的域名 `example.com:443`、直连 `8.8.8.8:53` / `1.1.1.1:53` 的 DNS 递归、`8.8.8.8:443`（DoH）。"到达"只以对端应答判断（HTTP 有应答字节、TLS 握手完成、DNS 返回带答案的 NOERROR），因为 E2B 文档写明被拒绝的连接在沙箱内也可能显示为已连接；正向对照连不上或实例内没有探测工具时测试失败而不是通过。探测工具：测试镜像带 `og-egress-probe`（`server/test/testdata/egressprobe`），真实 Runtime 镜像用等价的 Node.js 脚本。OpenSandbox 与 E2B 的一致性测试都已接入（仍只在设置环境变量时运行）。
8. **补测存量驱动的结果**：`TestOpenSandboxConformance`（本机 Linux 测试容器，Docker 后端 release-1.1.1）在原测试配置下**未通过**——实例能直连 `1.1.1.1:80`。原因是 OpenSandbox 服务端 `[egress].mode` 默认 `dns`，出站 sidecar 只按 DNS 过滤域名，不拦截直连 IP；改为 `dns+nft` 后全部负向检查通过（DNS 在两种模式下都被 sidecar 截走、对未放行域名返回 NXDOMAIN）。测试配置、`scripts/e2e-m1a.sh` 与 `ops-sandbox-target.md` 已改为要求 `dns+nft`（`用户待确认下.md` 第 110 项）。E2B 无账号未运行；E2B Embed / CubeSandbox 的补测留到 M7-2（家用测试机）。

## M7-2 实施记录（2026-10-24）

在家用测试机的嵌套 KVM 虚拟机 `e2b-vm`（Ubuntu 24.04，扩到 7 vCPU / 13 GiB / 180 GB）中按 SPACE 文档部署 Kind 参考环境（提交 20d32138，0.8.0；国内网络下为 apt、crates、rustup 与 Docker Hub 换用镜像源，只改测试机上的检出）。`TestE2BConformance` 全部通过，含 M7-1 的全部出站负向检查：SPACE 按 allowOut / denyOut 生成 `NetworkPolicyV1` 并由沙箱外的网关执行，**没有静默忽略网络限制**。运行条件与结果写入 `ops-sandbox-target.md`"Perplexity SPACE（E2B 兼容实现）"与"验证"。

方言处理（`e2b` 驱动，单元测试 `TestSpaceDialect`、`TestAccountScript`）：

1. 数据面只按 Host 路由，请求头路由返回 404：Host 回退的条件从 400 扩到 404（一致性测试的执行工具同样处理）。
2. 没有模板详情接口（501）：别名可查即已发布，视为就绪。
3. 由 OCI 镜像构建模板时 `/etc/passwd`、`/etc/group` 被替换为 SPACE 基础系统的账号：启动 og-init 的脚本补齐 agent（10001）与 og-runtime（10002），已有或 UID 被占用时不改动。og-init 按数字 UID 切换不受影响，但按名称查找的程序（envd 的进程用户、ssh、`os.userInfo()`）会失败。
4. `pause` 在暂停已提交、旧 Pod 回收中时返回 503，随后沙箱可能短暂不在"运行中 / 已暂停"的列表中：与 409 一样等待进入 paused，最多容忍 30 次查询看不到沙箱。

不能在驱动内处理的限制（文档化）：

- **模板镜像来源**：`fromImage` 只接受 Docker Hub 可匿名拉取的镜像或 SPACE 构建服务 `SPACE_BUILDER_ECR_REPOSITORIES` 中登记的 AWS ECR 仓库，平台仓库不可用；`fromImageRegistry` 返回 400，自定义镜像不可用（`用户待确认下.md` 第 156 项）。测试中让构建服务把 Docker Hub 域名解析到测试仓库绕过，生产不可用。驱动对所有 `e2b` 目标声明相同能力，`CustomImage` 没有按 SPACE 关闭：识别 SPACE 需要额外探测，第 156 项确定之前只文档化。
- 没有 `PUT /sandboxes/{id}/network`（501）：SPACE 目标只能用 tunnel 出站；`sandbox.e2b_platform_egress` 打开时把 SPACE 目标改为 platform 会在恢复时失败（不会静默放开）。
- 没有 `DELETE /templates/{id}`（501）：自定义镜像模板的清理记为失败并重试。
- 参考部署的 Kubernetes NetworkPolicy 拒绝私有、CGNAT 与链路本地网段，平台地址必须在这些网段之外（测试用虚拟机上的 `198.18.0.1`）。
- 环境要求：构建节点 containerd 数据目录至少 52 GiB 可用（OCI 拉取准入写死）；宿主（嵌套时为 L1）时钟源须为 `tsc`，否则 Firecracker 快照恢复缺少 `clock_realtime`，暂停的沙箱无法唤醒。
- 未核实：空闲 6 小时 suspend 是否把实例主动隧道的流量计为活动（驱动每 5 分钟续期，不依赖它）。

## M7-6 实施记录（2026-10-24）

按第五节实施；方案未写明处按"更安全 / 更简单"选择，记录如下（需要确认的已同步到 `用户待确认下.md` 第 111–118 项）。

1. **翻译**：`domain.TranslatePlatformEgress(rules, platformAddrs, spec) (provider.NativeEgress, []EgressLoss, error)`，`spec` 为 `provider.EgressSpec`（域名、通配及是否含顶级域、按域名匹配的端口、明文 HTTP、IPv6、CIDR / 域名拒绝及是否优先、是否固定拒绝私有段、是否放开公共解析器、条数上限）。输入是 `BuildEgressPolicy` 的规则（不含平台为实例隐式放行的端点）；平台地址单独放行、由驱动表达（E2B 仍只按 IP 放行并固定到 `/etc/hosts`）。损失按代码汇总（`code`、`dropped`、受影响的规则），被拒绝规则去掉的放行不再报告其端口类损失。方案未写明的取舍：
   - **CIDR 放行一律丢弃**（`cidr_ports`）：出站规则的 CIDR 总是限定端口（未写为 80、443），而所有平台的 CIDR 规则都不分端口，表达成整个网段即放宽（第 111 项）。因此 `NativeEgress` 没有 CIDR 放行字段，只有平台地址。
   - **公网 CIDR 拒绝在"放行优先"的平台上丢弃全部域名放行**（`deny_not_expressible`）：任何放行域名都可能解析到该网段，平台的放行又优先于拒绝（E2B）；与"拒绝落在通配放行之内则丢弃该通配"同一原则（第 112 项）。完全落在私有 / 元数据网段内的拒绝无需表达（平台固定拒绝或已有红线拒绝）。
   - 拒绝规则完全覆盖某条放行（含平台放开的全部端口）时直接去掉该放行，不算损失；只拒绝部分端口时按不能表达处理。
   - 平台的域名规则不分端口：规则端口少于平台匹配的端口记 `port_not_enforced`，平台不能按域名匹配的端口（E2B 只在 80 / 443）记 `port_unreachable`，全部端口都不可达时丢弃；只按 SNI 匹配的平台（Vercel）对 80 端口记 `plain_http_unsupported`。
   - 可能匹配云元数据主机名的通配一律丢弃（`metadata_host`，例如 `*.internal`、`*.goog`、`*.com`——出站代理在匹配时排除元数据主机名，平台做不到）；放行私有地址段（含与之相交的网段）的规则丢弃。
   - 红线：平台必须"固定拒绝私有与元数据地址"（`PrivateDenied`，E2B）或"有优先于所有放行的 CIDR 拒绝"（此时总是追加红线网段，另含 `0.0.0.0/8` 与不在这些网段内的 Oracle 元数据 `192.0.0.192/32`），否则返回 `ErrEgressRedLineUnenforceable`。
   - E2B 列出域名时完全放开 `8.8.8.8`：作为损失 `dns_resolver_open` 展示，不阻止选择 `platform`（第 113 项）。
2. **数据与接口**：迁移 `20261024040000_sandbox_egress_mode.sql`：`target_sandbox_configs.egress_mode`（`tunnel` 默认 / `platform`，CHECK）与 `instance_platform_egress`（已下发的策略与摘要、未完成的更新与第一次失败时间、次数、错误；FORCE RLS）。`openapi.yaml`：`SandboxEgressMode`、目标的 `egress_mode` / `egress_modes` / `egress_pending`、驱动的 `egress_modes`、`updateTarget` 的 `egress_mode` 与 `acknowledge_egress_losses`、预览 `getTargetEgressTranslation`（`EgressTranslation`、`EgressTranslationLoss`）、实例警告 `egress_policy_fallback` / `egress_policy_unenforced`。只能在修改目标时选择（创建时总是 `tunnel`：预览需要已有目标）。切换到 `platform` 校验租户级规则与预设的翻译（失败为 `INVALID_STATE`，`details.reason` 为 `egress_platform_unsupported` / `egress_policy_too_large` / `egress_red_line_unenforceable`），项目级规则在实例启动与同步时翻译（第 114 项）。**没有新增错误码** `EGRESS_POLICY_TOO_LARGE`：切换用 `INVALID_STATE` + 原因，启动失败沿用提供方失败（消息中带 `EGRESS_POLICY_TOO_LARGE`），预览用 `error` 字段（第 115 项）。审计：`updateTarget` 的参数含 `egress_mode`、确认与损失代码。
3. **驱动接口**：可选接口 `sandbox.EgressApplier`（`PlatformEgressEnabled`、`EgressSpec`、`ApplyEgress`）与 `EnsureRequest.Egress`。Router 在 `Ensure` 前经 `Router.Egress`（`EgressService.PlatformEgressFor`）计算策略，成功后经 `EgressApplied` 记录；目标为 `platform` 而驱动不支持时启动失败。E2B：创建时把域名放进 `allowOut`，恢复后先 `PUT /sandboxes/{id}/network`（E2B OpenAPI 的整体替换接口）再启动 og-init，失败即启动失败；`ApplyEgress` 对运行中的沙箱整体替换，已暂停时返回 `ErrNoRunningSandbox`（恢复时下发）。**E2B 的 platform 能力由部署开关 `sandbox.e2b_platform_egress` 控制，默认关闭**：方案 5.4 第 2 点要求红线一致性测试通过后才开放，而真实 E2B 尚未运行该测试；兼容实现是否支持该接口也未核实（第 116 项）。Vercel / Daytona 留给 M7-3 / M7-4 / M7-7。
4. **同步与失败收紧**：出站同步任务（`EgressService.SyncEgressRetry`，规则变更时立即、每 30 秒）调和 `platform` 目标上运行中的实例与此前下发过原生策略的实例（目标改回 `tunnel` 时下发最小策略并删除记录），摘要与已下发的相同时不调用平台。收紧（去掉放行、增加拒绝、平台地址变化、翻译失败）失败时任务以 River snooze 10 秒后再次执行，从第一次失败起满 60 秒下发最小策略（实例警告 `egress_policy_fallback`、审计 `fallbackPlatformEgress`、通知租户管理员；之后目标策略按放宽照常重试），最小策略也失败则发起系统停止（实例警告 `egress_policy_unenforced`、审计 `stopInstance`、通知租户管理员与所有者）。放宽失败只记录与重试。实例警告只经事件流推送，没有像 `image_warning` 那样保存在实例上（第 117 项）。
5. **Runtime Agent**：`platform` 目标上的实例环境带 `OPENGENT_EGRESS_MODE=platform`（`BootstrapEnv`）。Runtime Agent 不给 Agent 进程设置代理、不启用回环 DNS 与透明入口，**保留 CONNECT 入口**供自己经隧道访问对象存储（对象存储常是非 80 / 443 端口或私有地址，平台策略表达不了；Gateway 的隧道判定仍然开启，规则相同）。环境在启动时确定，切换出站方式后运行中的实例下次启动才改变（两条路径都受规则约束）。
6. **Admin Web**：机器详情的"出站方式"（`EgressModeEditor`）：驱动不支持时"平台原生"不可选并说明；选择时加载预览（加载 Skeleton、错误可重试、结果：放行数量、整体错误、"没有拦截记录"的说明与逐类损失），确认后才能保存；显示策略未下发的实例数。中英文案齐全；Vitest 与 Playwright（mock）覆盖。
7. **一致性测试**：`providertest.PlatformEgressHarness` 与 `CheckPlatformEgress`（第四节第 6 点的 platform 部分）；`TestE2BConformance` 在设置 `OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN`（与元数据 / 私有测试域名）时运行，没有 E2B 账号，未实测（第 118 项）。

## M7-3 实施记录（2026-10-24）

没有 Daytona 账号：按 Daytona 的官方 OpenAPI 规范（`https://www.daytona.io/docs/openapi.json` 与 `toolbox-openapi.json`）、文档与已归档开源仓库最后一次代码提交（`daytonaio/daytona@b5a5d9e`，v0.190.0，2026-06-23）实现驱动与替身（`server/internal/provider/sandbox/daytona/daytonatest`）。以下"已在替身上验证"指单元测试与一致性测试在替身上通过；"待真实验证"必须在 Tier 3 账号上运行 `TestDaytonaConformance` 后才能确认。需要确认的决定已同步到 `用户待确认下.md`（第 119–125 项）。来源访问日期均为 2026-10-24。

### 与方案（第三节 3.3）不同或方案未写明的平台事实

1. **资源由 snapshot 决定**：从 snapshot 创建沙箱时，请求中的 CPU / 内存 / 磁盘被忽略，沙箱用 snapshot 的资源（开源实现 `sandbox.service.ts` `createFromSnapshot`）。因此与 E2B 相同按"Runtime 镜像 × 规格 × 区域"命名 snapshot（`opengent-<摘要>-c<vCPU>-m<GiB>-d<GiB>`，资源向上取整到整数 GiB），复用 `TemplatePreparer` / `sandbox_templates` 的展示。snapshot 名在组织内唯一而只存在于创建时的区域，区域计入摘要。
2. **容器入口**：Daytona 的守护进程（daemon）替换镜像的 ENTRYPOINT 成为容器的 PID 1，把 snapshot 的 `entrypoint`（没有时为镜像的 ENTRYPOINT）放进内部的"entrypoint session"执行（`container_configs.go`、`daemon/main.go`）。也就是说 Runtime 镜像的 `tini -- og-init` 会被执行，但看不到这次启动的引导令牌（驱动不把令牌写进创建参数，见第 5 点）。驱动把 snapshot 的入口设为 `sleep infinity`，og-init 只由驱动经 Toolbox 的 `/process/execute` 以 root 启动（`setsid` 脱离会话，pid 文件 + 命令行核对避免重复）。守护进程本身回收孤儿进程。
3. **root 与特权**：文档写明容器沙箱内代码以 root 运行；守护进程以镜像的用户运行（Runtime 镜像没有 `USER`，即 root），创建参数的 `user` 只是 Daytona 侧的标注（驱动不设置）。开源实现中非 GPU 沙箱以特权容器运行，驱动据此把 `/var/lib/opengent-runtime` 挂为 tmpfs（失败时继续，写一行日志）：停止后文件系统留在 runner 上、7 天后归档到 Daytona 的对象存储，实例证书私钥不随之落盘，与 Docker 目标的 tmpfs 语义一致。待真实验证：og-init 切换到 og-runtime / agent、tmpfs 挂载。
4. **Tier 判定**：组织对象有布尔字段 `sandboxLimitedNetworkEgress`（Tier 1 / 2 的组织级网络限制），没有分级数字。`Check` 读 `GET /api-keys/current` 拿到组织 ID 后读 `GET /organizations/{id}`：为 true 时目标 `not_ready`（错误以 `daytona_network_tier` 开头）；Key 无权读取组织或字段缺失时只给提示 `daytona_network_tier_unknown`（Tier 1 / 2 下实例会因连不上平台停在启动中，属于"失败即收紧"）。Tier 1 / 2 时沙箱对象仍显示保存的放行列表，驱动无法从沙箱判断。
5. **引导令牌不进创建参数**：Daytona 保存创建时的 `env` 并在沙箱接口中返回，停止 / 启动也沿用；驱动不传 `env`，引导变量只在启动 og-init 的那次 Toolbox 命令的 `envs` 中传入，令牌另经 `TokenDeliverer` 写入 `bootstrap-token`（`Hibernate=stop` 的框架要求）。
6. **网络字段互斥**：`networkBlockAll`、`networkAllowList`、`domainAllowList` 只能设置一个（否则 400），空的放行列表等于不限制。驱动只用 `networkAllowList`（IPv4 /32，最多 10 条），没有平台地址时用 `networkBlockAll`。不用 `domainAllowList`：按域名放行需要沙箱内的 DNS，且开源实现的放行列表是 runner 上 `DOCKER-USER` 链的 iptables 规则（按目的 IP `RETURN`、其余 `DROP`），域名规则的实现未开源。平台主机名在控制面解析为 IPv4，写入沙箱 `/etc/hosts`（每次启动替换带标记的行，IP 变化时随之更新）。云元数据、回环、链路本地与 IPv6 地址拒绝放行（启动失败）。
7. **运行时修改**：`POST /sandbox/{id}/network-settings` 只对 Tier 3 / 4 开放；驱动在每次 Ensure 时核对沙箱的网络设置与自动停止，平台地址的 IP 变化（或有人在 Daytona 控制台改动）时原地更新，自动停止被打开时经 `POST /sandbox/{id}/autostop/0` 关闭。创建后读回的设置与下发的不一致时，删除这个刚创建（没有数据）的沙箱并报错（`ErrNetworkNotApplied`）。
8. **生命周期参数**：`autoStopInterval=0` 不自动停止（文档"Running indefinitely"，默认 15 分钟，只有 Toolbox、预览与 SSH 计为活动）；`autoDeleteInterval=-1` 显式关闭（0 表示停止即删除）；`autoArchiveInterval=10080`（7 天；0 表示取最大值而不是关闭）。组织区域若配置了最长存活时间（`maxSandboxLifespan`，`ttlMinutes` 被强制且不能关闭），沙箱在任何状态下到期即销毁、数据丢失：驱动发现新沙箱带 `autoDestroyAt` 时删除它并报错，不在这样的组织上运行实例。
9. **状态与操作**：状态取值见 `SandboxState`（`started`、`stopped`、`archived`、`error`、`destroying` / `destroyed` 等），`POST /start` 同时用于停止、归档（较慢，从对象存储取回）与暂停（VM 类）；可恢复的 `error` 经 `POST /recover`，不可恢复时报错，**任何情况下都不用空沙箱替代**。实例应有沙箱而平台上没有时（`AllowCreateData=false`）返回 `ErrSandboxMissing`，由管理员从快照重建。删除等到平台报告 `destroyed`（或 404）。沙箱按名称 `og-<实例 ULID>` 寻址（组织内唯一），以标签 `opengent.instance` 核对归属，同名而标签不符的沙箱不做任何改动。
10. **镜像**：snapshot 镜像必须带版本标签或摘要，拒绝 `latest` / `lts` / `stable`；默认按公开镜像拉取（私有仓库要 `POST /docker-registry` 登记，M7-8），镜像须为 linux/amd64；snapshot 长期不用（组织默认 20160 分钟）会被停用（`inactive`），驱动发现后激活；构建失败的 snapshot 先删除再重建。
11. **API Key 与 Toolbox**：Bearer API Key（JWT 才需要 `X-Daytona-Organization-ID`）。驱动需要的权限名为 `write:sandboxes`、`delete:sandboxes`、`write:snapshots`、`delete:snapshots`（方案第六节"M7-3 核对权限名"），`Check` 缺任一项时不通过；Key 30 天内到期时提示 `daytona_api_key_expiring`。**Toolbox 不受权限范围限制**：组织内任何有效的 API Key（包括没有任何权限的 Key）都能在该组织的运行中沙箱里执行命令、读写文件（`api-keys.md`），接入指南要求为 OpenGent 单独建组织。Toolbox 地址取沙箱的 `toolboxProxyUrl`，驱动只把 Key 发往 https 地址。
12. **单沙箱上限与默认规格**：4 vCPU / 8 GiB / 10 GiB（`sandbox.Limits`；组织的 `maxCpuPerSandbox` 等更低时 `Check` 报告，调度取较严者）。**默认规格 `standard-2c4g` 的磁盘为 20 GiB，超出上限**：只有 `small-1c2g`（10 GiB）等规格能调度到 Daytona，默认规格的实例 `NO_CAPACITY`；`Prepare` 对超限规格什么也不做。
13. **自托管**：GitHub 上 `daytonaio/daytona` 为只读归档，最后一次代码提交 2026-06-23（v0.190.0），之后只有维护说明。

### 实施与验证

| 项 | 已在替身上验证 | 待真实验证 |
| --- | --- | --- |
| `Check`：Key、权限、`sandboxLimitedNetworkEgress`、暂停、区域、组织上限、到期提示 | 单元测试 `TestCheck`；`TestDaytonaSandboxTarget`（Tier 1 时 `not_ready`、Tier 3 时 `ready` 且组织上限 2 vCPU 生效） | `GET /organizations/{id}` 对 API Key 是否可读、`sandboxLimitedNetworkEgress` 是否返回 |
| snapshot 准备（按镜像 × 规格 × 区域、失败重建、停用后激活、`sleep infinity` 入口） | `TestEnsureCreatesSnapshotAndSandboxAndStartsInit`、`TestSnapshotFailureIsRecordedAndRetried`、`TestInactiveSnapshotIsActivated` | 阿里云公开仓库的 Runtime 镜像能否拉取、构建耗时 |
| 创建 / 幂等 / 409 / 停止 / 启动（含归档、可恢复错误）/ 删除 | 单元测试；`TestDaytonaConformanceFake`（`providertest.Run`） | 真实状态推进与耗时（记录唤醒耗时，归档后的唤醒） |
| `autoStopInterval=0`、`autoDeleteInterval=-1`、`autoArchiveInterval=10080`、拒绝强制 TTL | 单元测试 | 隧道长时间无 Toolbox 调用时不被停止 |
| `Hibernate=stop`：停止清空 tmpfs、唤醒以新令牌重新注册（Router 投递令牌） | `TestHibernateStopRedeliversTokenThroughRouter`；`TestDaytonaConformanceFake`（两次注册）；`TestDaytonaSandboxTarget`（经控制器休眠 / 唤醒） | 真实冷启动后 og-init 与 Runtime Agent 恢复 |
| og-init 经 Toolbox 以 root 启动、`/etc/hosts` 固定解析、tmpfs | 替身按脚本模拟 | **全部**（守护进程的用户、`runuser` / 切换用户、特权挂载） |
| 出站只放行平台 IPv4 /32；元数据 / 私有 / 未放行地址 / 外部 DNS / DoH 不可达；沙箱自身解析器不能递归 | 请求构造与地址过滤（单元测试） | `TestDaytonaConformance` 的 `EgressHarness` 与解析器探测（替身没有网络可测） |

一致性测试框架的改动：`providertest.EnvRefresher`（可选）——休眠为停止的目标在停止之后的再次 Ensure 前取得这次启动的新引导变量（控制器每次 Ensure 都签发新令牌，测试也必须如此；冷启动后旧令牌已用过）。Daytona 的两个 Harness 都实现了它；M7-4（Vercel）同样需要。

注册：按任务要求，驱动已在控制面注册（`GET /sandbox-drivers` 列出 `daytona`），与第七节"真实一致性测试通过后注册"不同；`daytona` 只允许 SaaS，套餐默认不开放 SaaS 沙箱，等于仍由超级管理员把关（`用户待确认下.md` 第 119 项）。成员客户端（t3code）的"唤醒为冷启动"标注（第 109 项）本 PR 未做：范围限定在驱动、注册、Admin Web 与文档。`egress=platform`（M7-6 / M7-7）对 Daytona 未实现。

接口：`SandboxCheck.warnings` 枚举增加 `daytona_network_tier_unknown`、`daytona_api_key_expiring`（`make gen` 更新三种 SDK），`error` 的原因代码写入接口说明；平台入口提示 `platform_entry_private` 同样适用于直连入口的 Daytona 目标（Daytona Cloud 只能访问公网地址）。驱动报告的提示不再被入口提示覆盖（`checkSandbox` 改为追加）。

来源（2026-10-24）：OpenAPI <https://www.daytona.io/docs/openapi.json>、Toolbox OpenAPI <https://www.daytona.io/docs/toolbox-openapi.json>、网络限制 <https://www.daytona.io/docs/en/network-limits.md>、限制与分级 <https://www.daytona.io/docs/en/limits.md>、沙箱生命周期 <https://www.daytona.io/docs/en/sandboxes.md>、snapshot <https://www.daytona.io/docs/en/snapshots.md>、API Key <https://www.daytona.io/docs/en/api-keys.md>、隔离 <https://www.daytona.io/docs/en/isolation.md>、进程执行 <https://www.daytona.io/docs/en/process-code-execution.md>；开源实现 `daytonaio/daytona@b5a5d9e78d76`：`apps/runner/pkg/docker/container_configs.go`（入口与特权）、`apps/daemon/cmd/daemon/main.go`（entrypoint session、PID 1 回收）、`apps/runner/pkg/netrules/set.go`（放行列表的 iptables 实现）、`apps/api/src/sandbox/services/sandbox.service.ts` 与 `snapshot.service.ts`（资源、命名、镜像校验）、`apps/api/src/organization/entities/organization.entity.ts`（`sandboxLimitedNetworkEgress`）。

## M7-4 实施记录（2026-10-24）

没有 Vercel 账号：按 Vercel 的官方 OpenAPI（`https://vercel.com/openapi.json`）、Sandbox 文档与官方 SDK `vercel/sandbox`（`@vercel/sandbox` 3.9.0，提交 `8910e62`，2026-10-22；`packages/vercel-sandbox/src/api-client/`）实现驱动 `server/internal/provider/sandbox/vercel` 与替身 `vercel/verceltest`（REST + 基于 go-containerregistry 的 VCR 与源仓库）。"已在替身上验证"指单元测试与一致性测试在替身上通过；"待真实验证"必须在 Pro team 上运行 `TestVercelConformance` 后才能确认。需要确认的决定已同步到 `用户待确认下.md`（第 126–133 项）。来源访问日期均为 2026-10-24。

### 与方案（第三节 3.2）不同或方案未写明的平台事实

1. **寻址与版本**：创建用 `POST /v3/sandboxes`（`/v2` 是需要 `runtime` 的旧接口；`/v4` 默认快照 7 天过期）。只有沙箱级调用按名称（`/v2/sandboxes/{name}`，名称项目内唯一、`[a-zA-Z0-9_-]{1,128}`）；命令、停止、续期、网络策略都按**当前会话 ID**（`/v2/sandboxes/sessions/{sbx_…}/…`），因此停止要先读 `currentSessionId`。`teamId` 是每个请求的查询参数；`projectId` 在创建请求体中、按名称的读写在查询参数中、列表为 `?project=`。认证 `Authorization: Bearer <Access Token>`。
2. **自动恢复是 SDK 的逻辑，服务端不会自动恢复**（方案第 3.2 节"需要注意"的核对结论）：只有 `GET /v2/sandboxes/{name}?resume=true` 恢复已停止的沙箱，没有独立的 start / resume 接口；不带 `resume` 的读取、列表、PATCH、停止、删除都不唤醒。驱动的观察、续期、令牌投递、策略下发、校验都只用不恢复的读取（单元测试 `TestObservationAndMaintenanceNeverResume` 断言），只有 `Ensure` 恢复。
3. **快照保留**：`persistent` 默认 true；`snapshotExpiration`（毫秒，`0` 永不过期）；`keepLastSnapshots` 是对象 `{count: 1..10, expiration?, deleteEvicted?}` 而不是整数。驱动创建时设 `persistent: true`、`snapshotExpiration: 0`、`keepLastSnapshots: {count: 1, deleteEvicted: true}`，每次 Ensure 核对，被改动（例如在 Vercel 控制台）时经 PATCH 改回，改不回时启动失败。快照过期或丢失时恢复返回 410 `snapshot_not_found`：驱动返回 `ErrSnapshotLost`，**不创建空沙箱**（数据只能经 OpenGent 快照重建）。实例已有数据而沙箱不存在时（`AllowCreateData=false`）同样不创建。
4. **删除不级联**：`DELETE /v2/sandboxes/{name}` 默认不删快照；`deleteOrphanSnapshots=true` 在后台删除不被其他沙箱使用的快照。驱动带上该参数，再按沙箱名列出快照（`GET /v2/sandboxes/snapshots?name=`）逐个删除，直到沙箱与快照都不存在才算清除完成；1 分钟内确认不了（或快照删除失败）返回 `DATA_CLEANUP_REQUIRED`，控制器重试。`KeepData` 返回 `DATA_NOT_PROTECTED`（没有独立卷）。
5. **会话上限与续期**：Hobby 45 分钟，Pro / Enterprise 24 小时（按会话，停止再恢复即重置）；默认超时 5 分钟。续期是 `POST …/extend-timeout {duration}`（毫秒），超过套餐上限返回 400 `sandbox_timeout_invalid`。驱动创建时超时 1 小时（`TTL`），`Renew` 每 5 分钟把剩余时长补到 1 小时但不超过"会话开始 + 24 小时"（Vercel 已加入 `SandboxRenewer` 的驱动列表）；到上限时平台停止沙箱（自动快照），下一次进入冷启动。控制面停止工作时平台在 1 小时内停止沙箱、不会一直计费。**M7-5 接入点**：`Driver.SessionDeadline(ctx, t, inst)` 返回运行中会话的硬上限，供控制器做到期前的计划内轮换，本 PR 不实现轮换。
6. **镜像（VCR）**：仓库 `vcr.vercel.com`，docker 登录名为 **team ID**、密码为 Access Token；路径是 `vcr.vercel.com/<team slug>/<project name>/<repo>`（不是 ID，驱动经 `GET /v2/teams/{id}` 与 `GET /v9/projects/{id}` 读名称），推送即建仓库；VCR 是标准 OCI 分发接口。驱动用 go-containerregistry 把 Runtime 镜像的 `linux/amd64` 清单（多架构 index 中选取，清单字节不变）复制到 `opengent-runtime`（tag `rt-<digest 前 12 位>`），按 digest `HEAD` 判断已存在（幂等），同一目标与镜像的并发同步合并；等待 VCR 的 tag 状态 `ready` / `unoptimized`（`GET /v1/vcr/repository/{repo}/tags/{tag}`，状态字段**未核实**，读不到时不等待），创建时 `image_not_ready` 等待后重试。创建引用 `<team slug>/<project>/opengent-runtime@sha256:…`。同步状态写入 `sandbox_templates`（CPU / 内存为 0，机器详情显示"镜像同步"）。源镜像匿名拉取（平台发布的 Runtime 镜像是公开的）。层只能 gzip / zstd、单层 ≤ 2 GB、镜像 ≤ 15 GB。
7. **资源**：`resources: {vcpus, memory}`，vCPU 为 1 或偶数，内存必须等于 `vcpus × 2048`（MB）；驱动取同时满足规格 CPU 与内存的最小值（因此实例实际资源可能大于规格，见第 129 项）。单沙箱上限 Pro 8 vCPU / 16 GB、Enterprise 32 vCPU / 64 GB，磁盘 64 GB：驱动声明 Enterprise 的上限，`Check` 按 team 的 `billing.plan` 报告 Pro 的上限（取较严者）。并发 Pro / Enterprise 10,000；控制面请求 Pro 10,000 次 / 分钟；vCPU 分配速率 Pro 起步 150 / 分钟。
8. **命令接口与 og-init**：`POST …/cmd {command, args, env, sudo, wait}`，`command` 不经 shell；不带 `wait` 立即返回（分离运行），带 `wait` 时应答是 JSON 行流。单条命令的 `timeout` 最长 5 小时、到期 SIGKILL，因此 og-init 的启动命令**不设超时**。每次创建或恢复后：先以 `sudo` 执行准备脚本，把 `/var/lib/opengent-runtime` 挂为 og-runtime 所有的 tmpfs（失败即启动失败，不让证书私钥落到会进入快照的 rootfs），og-init 已在运行时（同一会话的重复 Ensure）不再启动；再以 `sudo` 分离运行 `tini -s -- og-init`，引导变量只在这条命令的 `env` 中（创建参数不带 `env`：恢复时会重放），随后读一次命令状态确认 og-init 没有立即退出。Router 随后经 `TokenDeliverer` 把令牌写入 tmpfs 中的 `bootstrap-token`。文件接口以镜像的默认非 root 用户运行，不使用。
9. **网络策略**：请求格式 `{allow: [域名…], subnets: {allow, deny}}`（或 `{mode: allow-all|deny-all}`），应答总是旧格式（`mode`、`allowedDomains`、`allowedCIDRs`、`deniedCIDRs`）。更新有两处：`POST …/sessions/{id}/network-policy`（整体替换运行中会话）与 `PATCH /v2/sandboxes/{name} {networkPolicy}`（之后的会话）；驱动两处都下发，摘要一致时不调用。已停止的沙箱先 PATCH 再恢复，新会话直接带上策略。域名按 SNI，`*.x.com` 匹配任意深度子域、不含 `x.com`；`subnets.deny` 只能去掉放行带来的访问且优先；只有 deny 的策略等于 `deny-all`；`deny-all` 也拦 DNS；`subnets.allow` 完全放开 DNS 并绕过 SNI。**未写明条数上限与默认是否拦截元数据 / 私有段**（按不拦截处理，总是下发红线拒绝）。
10. **平台地址只能按域名放行**（第 127 项）：tunnel 方式下实例只需要平台地址，驱动把注册服务、Tunnel Hub、凭据代换端点的**主机名**与实例 TLS 的 SNI（`tunnel.server_name`）放进 `allow`，红线网段放进 `subnets.deny`；平台地址是 IP 时不创建沙箱（按 CIDR 放行要用 `subnets.allow`，会放开 DNS 外传通道），`Check` 提示 `vercel_platform_ip`。与 E2B、Daytona 只按 IP 放行相反。
11. **错误**：`{"error":{"code","message"}}`；已核实的码：410（会话已停止）、410 `snapshot_not_found`、422 `sandbox_stopping` / `sandbox_snapshotting`（等待后重试）、400 `sandbox_timeout_invalid`、`image_not_ready`、402（付款）、429（`Retry-After` 秒）。名称冲突 OpenAPI 写 409，SDK 测试 fixture 是 400 `bad_request`"already exists"，两者都按已存在处理（读取后恢复）。驱动对 429 按 `Retry-After`（≤ 20 秒）重试，对 GET / DELETE 的 5xx 重试两次（400 / 800 毫秒），POST 不在 5xx 时重试。令牌不进入错误与日志（错误只带方法与路径）。
12. **区域**：19 个区域，创建字段 `region`；为空时用项目默认区域，再其次 `iad1`；快照只在所在区域。驱动选项增加可选的 `region`（`domain.ValidateSandboxOptions`，与 Endpoint 一样创建后不能修改）。
13. **校验**：`GET /v2/teams/{id}`（授权与 `billing.plan`：`hobby` 不通过，原因代码 `vercel_plan_hobby`；为空时提示 `vercel_plan_unknown` 并按 Pro 上限）、`GET /v9/projects/{id}`（`vercel_project_not_found`）、`GET /v2/sandboxes?project=&limit=1`（Sandbox 接口权限）、`GET /v5/user/tokens/current`（没有过期时间时提示 `vercel_token_no_expiry`）。`GET /v9/projects/{id}` 不在研究的 Sandbox 接口范围内，按 Vercel 项目接口的通常形状实现（未核实）。

### 实施与验证

| 项 | 已在替身上验证 | 待真实验证 |
| --- | --- | --- |
| `Check`：Token、team、套餐、project、Sandbox 权限、Token 过期、IP 平台地址提示 | 单元测试 `TestCheck`；`TestVercelSandboxTarget`（Hobby 不通过、Pro 通过并报告 8 vCPU） | `billing.plan` 对 Access Token 是否可读；`/v9/projects` 形状 |
| VCR 镜像同步（按 digest 幂等、tag 状态、`image_not_ready` 重试、记录到 `sandbox_templates`） | `TestImageSyncIsIdempotentByDigest`、`TestRetriesRateLimitsAndWaitsForImagePreparation`；`TestVercelSandboxTarget`（校验后预先同步） | **全部**：VCR 对 team ID + Token 的 Basic 认证、tag 状态接口与字段名、VCR 准备耗时 |
| 持久沙箱、快照永不过期、只保留 1 份、保留策略被改后恢复 | `TestEnsureSyncsImageCreatesPersistentSandboxAndStartsInit`、`TestEnsureRestoresTheSnapshotRetention`、`TestStopAndStartIsAColdStartWithTokenRedelivery` | 真实快照耗时与保留 |
| 创建 / 幂等 / 停止 / 恢复 / 删除；观察不唤醒 | 单元测试；`TestVercelConformanceFake`（`providertest.Run`，含 `EnvRefresher`、恢复只发生一次） | 状态推进与唤醒耗时 |
| `Hibernate=stop`：tmpfs 与进程丢失、恢复以新令牌冷启动、Router 投递令牌 | `TestStopAndStartIsAColdStartWithTokenRedelivery`；`TestVercelConformanceFake`（两次注册）；`TestVercelSandboxTarget`（经控制器休眠 / 唤醒） | `sudo` 是否得到能 `mount -t tmpfs` 的 root；og-init 切换到 og-runtime / agent（`UserIsolation=true` 的前提） |
| 清除确认（`deleteOrphanSnapshots`、逐个删除快照、`DATA_CLEANUP_REQUIRED`） | `TestDeletePurgesSandboxAndSnapshots`、`TestDeleteReportsCleanupRequiredWhenSnapshotsRemain`；`TestVercelSandboxTarget`（清除后没有快照） | 后台删除的时延（超过 1 分钟时控制器重试） |
| 续期到会话上限、`SessionDeadline` | `TestRenewExtendsUpToTheSessionCap` | `startedAt` 与 `timeout` 的语义（超时是否从会话开始计） |
| 网络策略：平台域名 + SNI、红线拒绝、不用 `subnets.allow`；`egress=platform` 创建 / 恢复前 / 运行时下发 | `TestEnsureSyncs…`、`TestPlatformEgressIsAppliedOnCreateResumeAndAtRuntime`、`TestEgressSpecTranslationKeepsRedLines` | `TestVercelConformance` 的 `EgressHarness`、沙箱解析器探测、按 SNI 放行的伪造探测，以及设置测试域名时的 `PlatformEgressHarness`（替身不执行网络策略） |

`EgressApplier`：`EgressSpec` 为域名（SNI，任意端口，不含明文 HTTP）、通配不含顶级、IPv6、CIDR 拒绝且优先于放行、没有域名拒绝；红线由 `subnets.deny` 显式下发。由部署开关 `sandbox.vercel_platform_egress`（`OPENGENT_SANDBOX__VERCEL_PLATFORM_EGRESS`）开放，**默认关闭**，直到真实平台上的红线一致性测试通过（第 128 项）。

注册：与 M7-3 相同，驱动已在控制面注册（`GET /sandbox-drivers` 列出 `vercel`），只允许 SaaS，套餐默认不开放 SaaS 沙箱（第 126 项）。成员客户端（t3code）的"唤醒为冷启动"标注（第 109、124 项）本 PR 仍未做。

接口：`SandboxTargetOptions.region` 说明扩展到 Vercel；`SandboxCheck.warnings` 枚举增加 `vercel_plan_unknown`、`vercel_token_no_expiry`、`vercel_platform_ip`，`error` 的原因代码 `vercel_plan_hobby`、`vercel_project_not_found` 写入说明（`make gen` 更新三种 SDK）。没有数据库迁移。Admin Web：接入向导的 Vercel 选项拆为独立组件 `VercelTargetOptions`（team、project、区域与接入要求），选择驱动时填入默认 Endpoint 与数据处理方；校验原因与提示按代码显示；机器详情把镜像同步记录标为"镜像同步"。

来源（2026-10-24）：OpenAPI <https://vercel.com/openapi.json>；SDK <https://github.com/vercel/sandbox>（`packages/vercel-sandbox/src/api-client/api-client.ts`、`validators.ts`、`base-client.ts`、`sandbox.ts`、`network-policy.ts`）；文档 <https://vercel.com/docs/sandbox>（`concepts/persistent-sandboxes`、`concepts/snapshots`、`concepts/firewall`、`concepts/images`、`concepts/authentication`、`concepts/regions`、`pricing`）；REST <https://vercel.com/docs/rest-api/sandboxes>；VCR <https://vercel.com/docs/container-registry/getting-started>；时长 <https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence>。

## M7-5 实施记录（2026-10-24）

按第四节第 5 点与 `用户待确认下.md` 第 100 项实施（"轮换"在代码与文档中称为"计划内重启"，复用现有的 `restart` 操作）。没有 E2B / Vercel 账号：在驱动替身与控制面集成测试上验证，真实平台上的到期行为待验收。需要确认的决定已同步到 `用户待确认下.md`（第 134–139 项）。

1. **驱动能力**：可选接口 `sandbox.SessionLimiter`（`SessionDeadline(ctx, 目标, 实例) (上限, ok, err)`，只用不唤醒沙箱的读取）；`Router.SessionDrivers()` / `Router.SessionDeadline()`。Vercel 沿用 M7-4 的实现（会话开始 + 24 小时）。E2B 新增 `Driver.SessionCap`（部署配置 `sandbox.e2b_session_cap`，默认 24 小时 = Pro 的连续运行上限；`0` 表示平台不限，自托管未限制时使用），上限为列表接口 `startedAt` + `SessionCap`，`Capabilities.MaxRun` 随之报告（Admin Web 的"单次运行上限"）。Daytona、OpenSandbox 不实现，不参与。E2B 恢复后 `startedAt` 是否为恢复时间（会话是否重置）按文档推断，**待真实验证**。
   - 调整（2026-10-24，第 136 项）：部署配置只作为 E2B 云（`hosting=saas`）目标的默认值，自托管目标（E2B Embed、CubeSandbox）默认不限；`e2b` 目标增加可选选项 `session_cap`（Go 时长，`0` 不限，1 分钟–720 小时，须长于重启窗口，创建后不能修改，与其他驱动选项相同），覆盖两者。驱动实现新的可选接口 `sandbox.RunLimiter`（`MaxRunFor(目标)`），`CapabilitiesFor` 与 `SessionDeadline` 共用它；驱动列表中的默认能力按自托管计算（`MaxRun=0`）。Admin Web 接入向导为 `e2b` 增加"单次运行上限"输入，机器详情对不限的 `e2b` 目标显示"不限"。
2. **判定（纯函数）**：`domain.DecideSessionRestart(policy, input)`，输入为上限、当前时间（调用方注入）、最近访问（`last_active_at` 与转为运行的时间中较晚者）、实例内活跃度（可选）。窗口起点 `planned = 上限 − 30 分钟 + 按实例 ID 确定的错开（0–10 分钟）`，强制时间 `上限 − 5 分钟`。结果：上限未知或窗口前 → `none`；窗口内最近 10 分钟有访问 → `none`；否则需要活跃度，没有进行中的回合、终端前台进程、IDE 连接、待确认的权限请求、15 分钟内没有定时任务且活跃度可读 → `restart_when_idle`；到强制时间（含上限已过）→ `force_restart`。参数在 `config`（`sandbox.session_restart_window` / `_force_margin` / `_idle_quiet` / `_restart_jitter` / `_max_restarts`）中带默认值与校验（强制余量 ≥ 1 分钟，窗口 > 强制余量 + 错开，E2B 上限为 0 或长于窗口）。表驱动测试覆盖全部边界（窗口起点前 1 秒 / 正好、无访问时长正好 / 差 1 秒、强制时间前 1 秒 / 正好、上限已过）与注入时钟推进。
3. **周期任务**：River 周期任务 `sandbox_session_sweep`（每分钟，唯一、不重试）调用 `service.SandboxSessionService.SweepSessions`：跨租户列出 `SessionDrivers` 目标上运行中的实例 → 对记录过期的（属于上一次运行、从未读取或超过 15 分钟）并发（8 个）读取会话上限，写入 `agent_instances.session_deadline` / `session_checked_at`（迁移 `20261024070000_instance_sandbox_session.sql`，只写入仍是同一次运行的实例）→ 判定 → 先按上限由近到远强制重启，再在目标的并发上限内（默认 5 个正在重启的实例，含成员发起的重启）查询活跃度并做空闲重启。重启经 `lifecycle.Begin(OpRestart)`，与其他重启一样先排空（R6）再停止、启动：E2B 为暂停 + 恢复（进程保留），Vercel 为停止（平台快照）+ 冷启动（进程重启）；启动不允许创建数据（`AllowCreateData=false`），走持久数据的路径。实例已有进行中的变更类操作（409 的同一条件）或状态已变化时本轮不发起，下一轮再判断。强制重启不受目标并发上限限制（错过上限时平台直接停止沙箱，而实例在控制面仍显示运行中）。
4. **审计、警告与通知**：每次发起写审计 `restartInstance`（`actor_id=sandbox-session`，参数 `reason=platform_session_limit`、`mode=idle|forced`、`decision`、`operation_id`、`target_id`、`session_deadline`）。强制重启另发实例警告 `platform_session_limit`（`session_deadline`、`operation_id`、`target_id`）并给**所有者**发站内通知（`instance.platform_session_limit`，中英文案，按所有者语言），空闲重启不通知。
5. **接口与界面**：`Instance.session_deadline` / `planned_restart_at`（只对运行中、记录属于当前运行的实例给出，按同一组参数计算；`make gen` 更新三种 SDK）；事件流说明增加警告代码。Admin Web 实例详情的"规格与位置"显示会话上限与计划内重启时间及说明（中英文）。**成员客户端（t3code）的展示本 PR 未做**（与第 133 项"实例接口加能力字段 + t3code 标注"一起做）。（2026-10-24：t3code#48、#49 完成冷启动标注、单次运行上限与强制重启时间的展示，子模块已更新到 92e397cef。）
6. **续期**：`SandboxRenewer` 不变（每 5 分钟续期到会话上限为止），与计划内重启互不依赖；控制面停止工作时平台仍在 TTL 后停止沙箱。
7. **测试**：单元 `TestDecideSessionRestart`、`TestSessionRestartFollowsTheClock`、`TestSessionRestartPlanJitter`、`TestSessionRestartPolicyValidate`、`TestSessionDeadline`（E2B 替身）、`TestRouterSessionDeadline`、`TestSessionTimes`、`TestSandboxSessionRestartConfig`；集成（`integration`）`TestSandboxSessionIdleRestart`（E2B 驱动名的替身：记录与展示、跨租户 404、忙时不重启、空闲时排空后重启、数据保留且不删除、重启后显示新会话的上限）、`TestSandboxSessionForcedRestart`（Vercel 驱动名的替身：冲突时推迟、操作结束后强制重启、警告 / 审计 / 所有者通知）、`TestSandboxSessionRestartConcurrency`（目标并发上限只限制空闲重启）。真实平台上待验收：Vercel 以缩短的会话上限模拟 24 小时（第七节验收清单），E2B 恢复后 `startedAt` 的语义。

## M7-8 实施记录（2026-10-24）

与 plan-custom-images 的 CI7 剩余项（沙箱目标的私有仓库拉取）合并实施。没有任何沙箱平台账号：按各平台的接口文档与源码实现，"已在替身上验证"指单元测试与集成测试在替身上通过。需要确认的决定已同步到 `用户待确认下.md`（第 140–147 项）。来源访问日期均为 2026-10-24。

### 核对结论（私有仓库拉取）

| 驱动 | 平台接口 | 结论 |
| --- | --- | --- |
| `vercel` | 只能从 VCR 拉取（M7-4） | 控制面以机器人凭据从平台仓库拉取构建（经 token 接口换取只能拉取该租户仓库的令牌），用目标的 Token 推送到租户 VCR 的 `opengent-images`；机器人凭据不离开控制面 |
| `daytona` | `POST /docker-registry {name, url, username, password}`（权限 `write:registries`）、`PATCH /docker-registry/{id}`（密码可选）；snapshot 构建按镜像名前缀匹配组织的仓库条目（开源实现 `docker-registry.service.ts` `findRegistryByUrlMatch`：URL 去掉协议后是镜像名前缀，且后接 `/`、`:` 或结尾），runner 以条目的用户名 / 密码拉取 | 条目 URL 为该租户的仓库前缀 `<仓库>/<namespace>/t-<租户>`，只匹配该租户的镜像 |
| `opensandbox` | 生命周期规范 `ImageSpec.auth {username, password}`（release-1.1.1 与 main 相同）；Docker 后端作为 `docker pull` 的 `auth_config`，Kubernetes 后端写成以 CR 为属主的 imagePullSecret | 支持；只接受登录凭据，下发机器人凭据（不是短期令牌，第 141 项） |
| `e2b` | E2B infra OpenAPI `TemplateBuildStartV2.fromImageRegistry`（`oneOf` aws / gcp / `registry {username, password}`）；API 只把凭据交给模板管理器，构建记录（`dockerfileStore`）不含它 | 支持 |
| CubeSandbox（`e2b` 方言） | CubeAPI `POST /templates` 的 `registryUsername` / `registryPassword`（v0.7.3 与 master）；CubeMaster 保存请求快照时去掉密码（`marshalTemplateImageJobRequest`） | 支持 |

### 实施

1. **能力与调度**：四个驱动 `CustomImage=true`。`sandbox.Router.CapabilitiesOf(Target)` 供控制器（`Options.SandboxCapabilities`）在 `pickSandbox` 中过滤：实例使用自定义镜像时只考虑驱动支持、且构建架构为 `sandbox.ImageArch`（amd64）的目标；全部被排除时 `NO_CAPACITY`（消息写明自定义镜像）。原来按类型排除全部沙箱目标的判断只保留给节点型目标。创建实例指定机器、`:upgrade` 换到自定义镜像时，沙箱目标按驱动能力判断（`TargetService.SandboxSupportsCustomImage`），不支持为 `custom_image_unsupported`。
2. **凭据**：沙箱目标沿用 CI2 的"目标 × 租户"机器人凭据（`RegistryService.PullAuthForInstance` 的默认分支），`provider.RegistryAuth` 增加 `Scope`（该租户的仓库前缀，Daytona 登记用）与 `Robot()`。轮换沿用 CI2（60 天有效、剩余 30 天时签发新凭据、旧的保留到过期）：Daytona 每次为自定义镜像准备 snapshot 时列出组织的仓库条目，名称 `opengent-t-<租户>` 或 URL 相同的条目用户名不同即 `PATCH`（Daytona 不返回密码，同一用户名视为同一凭据），没有则 `POST`。
3. **准备**：Vercel 推送到 `opengent-images`（tag `ci-<digest 前 12 位>`，按 digest 幂等，校验镜像配置为 amd64）；Daytona 先登记仓库再按"构建 × 规格 × 区域"准备 snapshot（命名规则不变，镜像引用即构建）；E2B 构建模板时带 `fromImageRegistry`，CubeSandbox 带 `registryUsername` / `registryPassword`；OpenSandbox 创建请求带 `image.auth`。准备失败的错误以 `IMAGE_PREPARE_FAILED:` 开头（`sandbox.ImagePrepareError`），控制器重试后以同名原因失败（第 144 项）。
4. **回收**：`sandbox.TemplateRemover`（Vercel 删除 VCR 清单；Daytona / E2B 在没有沙箱由它创建时删除 snapshot / 模板，否则 `ErrTemplateInUse`）。构建产物回收任务在每次回收后调用 `TargetService.SweepSandboxTemplates`：镜像引用只属于已回收构建的 `sandbox_templates` 记录逐个删除，成功删除记录并审计 `removeSandboxTemplate`，失败或仍被使用时记为 `failed`（`error` 以 `cleanup:` 开头），24 小时后重试（第 146 项）。没有新迁移。
5. **接口与界面**：`SandboxCheck.warnings` 增加 `daytona_registry_permission`；`custom_image` 能力、`createInstance` / `upgradeInstance` 与 `status_reason` 的说明更新（`make gen` 更新三种 SDK）。Admin Web 机器详情增加"自定义镜像：支持 / 不支持"与按驱动的说明，Daytona 接入要求写明 `write:registries`，中英文案。
6. **与方案的差别**：OpenSandbox 用机器人凭据而不是方案 5.2 写的"短期 registry token"（第 141 项）；`write:registries` 不是 Daytona 接入的必要条件（第 143 项）；Daytona 组织中的仓库条目不随目标删除（删除目标后平台没有 API Key）。

### 验证

| 项 | 已在替身上验证 | 待真实验证 |
| --- | --- | --- |
| Vercel：机器人凭据拉取、推送到 VCR、按 digest 幂等、架构检查、凭据不进入发给 Vercel 的请求、回收删除 VCR 清单 | `TestEnsurePushesTheCustomImageBuildToTheTeamVCR`、`TestCustomImageMustBeAMD64`；集成 `TestSandboxCustomImageOnVercel`（真实 token 接口 + 按令牌放行的仓库替身，经调度器放到 Vercel 目标） | VCR 是否支持 OCI 删除 |
| Daytona：登记、只匹配本租户前缀、凭据范围（其他租户的镜像拉不到）、轮换后 PATCH、`write:registries` 提示、snapshot 按构建 × 规格、回收时仍被使用则保留 | `TestCustomImageRegistersTheTenantRegistryAndBuildsASnapshotPerBuild`、`TestCustomImageRegistryFollowsRobotRotation`、`TestCustomImageNeedsTheRegistryPermission`、`TestRemoveTemplateKeepsSnapshotsInUse`；集成 `TestSandboxCustomImageOnDaytona`（runner 拉取经真实 token 接口；驱动不支持时 `custom_image_unsupported` 与 `NO_CAPACITY`） | 真实 runner 对 URL 带路径的条目的匹配、`IsUrl` 对仓库地址的校验 |
| E2B / CubeSandbox：构建请求带凭据、标准镜像不带、回收与仍被使用 | `TestCustomImageTemplateCarriesRegistryCredentials`、`TestCubeSandboxCustomImageTemplateCarriesRegistryCredentials` | E2B 云 / Embed、CubeSandbox 上的真实拉取 |
| OpenSandbox：`image.auth` 只放机器人凭据 | `TestCustomImageUsesImageAuth` | Docker / Kubernetes 后端的真实拉取 |

## 管理员开关（D-083，2026-10-24）

确认事项第 99、119 / 126、121 / 130 / 143、129、140 项改为管理员开关，默认值保持上述实施记录中的行为：平台设置 `sandbox_drivers`（隐藏的驱动不能用于新目标）与目标设置 `settings`（`strict_account_checks`、`custom_images`，Vercel 的 `snapshot_retention`、`snapshot_expiration_days`、`resource_shape`）。这些开关需要在创建后调整，因此没有放进创建后不可修改的 `options`，而是单独的可修改列；语义见 `arch-provider.md`"目标设置与平台提供的驱动"，运维说明见 `ops-sandbox-target.md`"管理员开关"。

## 九、风险

| 风险 | 应对 |
| --- | --- |
| 平台静默忽略网络配置（SPACE ECW 已实测执行，M7-2；Daytona Tier 差异） | `EgressHarness` 负向检查是注册驱动的前提；驱动创建后读回策略核对 |
| Vercel 的观察调用意外唤醒休眠沙箱 | M7-4 先核对哪些接口触发恢复；离线测试断言观察路径只用元数据接口 |
| 24 小时轮换打断长任务 | 只在空闲时轮换，到期前才强制，并通知所有者；大多数实例在此之前已因空闲休眠 |
| Vercel 快照过期或丢失导致数据丢失 | 快照永不过期；OpenGent 定时快照（M5 P1）作为兜底；租户策略可要求沙箱目标开启定时快照 |
| Daytona 10 GiB 磁盘不够 | 按驱动上限过滤规格；接入指南写明 |
| Daytona Tier 3 成本高（预充值）、Tier 规则变化 | Tier 检查在 `Check` 中，规则变化时目标转为 `not_ready` 而不是静默失效 |
| E2B 列出域名时自动放行 `8.8.8.8`，现有 `egress=tunnel` 可能存在 DNS 外传通道 | 已在 M7-1 修复（见"M7-1 实施记录"第 6 点）：E2B 文档写明该放行覆盖 8.8.8.8 的全部流量、`denyOut` 去不掉，平台地址为主机名时通道成立；驱动改为只按 IP 放行、平台主机名固定到 `/etc/hosts`。真实 E2B 上的负向检查待 M7-2 / 有账号时运行 |
| 平台能力与价格变化快 | 驱动只依赖第三节列出的行为；每次驱动升级重跑一致性测试 |
| 平台条款与数据出境 | §8.8.4 不变：SaaS 默认关闭、显式开启、标注数据处理方与地域、默认不注入密钥 |

## 十、需要产品负责人确认

已同步到 `用户待确认下.md`（第 95–105 项）；不回复则按推荐默认值推进。

1. Daytona 只接 Daytona Cloud，不支持自托管（开源仓库已归档）；PRD §8.8.2 的托管方式改为 SaaS。（默认：是。）
2. Daytona 目标要求组织为 Tier 3 及以上（Tier 1 / 2 无法连到 Gateway）；`*.x.com` 含顶级域的放宽在 `egress=platform` 下接受并展示。（默认：是。）
3. Vercel 只支持 Pro / Enterprise（Hobby 45 分钟会话不满足常驻）。（默认：是。）
4. Vercel 镜像经控制面用租户 Token 同步到租户自己的 VCR（Runtime 镜像与之后的自定义镜像会存放在租户的 Vercel 账号中）。（默认：是。）
5. Vercel 持久沙箱的快照永不过期、只保留最近 1 份，恢复兜底依赖 OpenGent 快照。（默认：是。）
6. 单次运行上限轮换：到期前 30 分钟起空闲时轮换，到期前 5 分钟强制并通知所有者；E2B 一并适用。（默认：是。）
7. `egress=platform` 的翻译规则按"失败即收紧"（第五节 5.3），丢弃的规则在界面展示，不自动改回 `tunnel`。（默认：是。）
8. `egress=platform` 没有拦截记录与一键申请，只由租户管理员按目标显式开启，默认仍为 `tunnel`。（默认：是。）
9. M7 的 `egress=platform` 先做 Vercel 与 E2B，OpenSandbox、Daytona、SPACE 视核对结果。（默认：是。）
10. SPACE 只做自托管验证（无公开托管服务），通过后在 `e2b` 驱动的覆盖列表中写明。（默认：是。）
11. E2B 现有 `egress=tunnel` 可能存在经 `8.8.8.8` 的 DNS 外传通道（文档推断）：M7-1 的负向检查先核实，成立时单独 PR 修复。（默认：是。）
