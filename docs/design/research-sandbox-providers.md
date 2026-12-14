# 沙箱平台接入评估：统一 Provider 接口与首批驱动

> 状态：有效
> 最后核对：2026-12-12（基线提交 978e594c；历史选型快照，其中“两驱动覆盖四平台”结论已由 D-128 拆分为 6 个独立驱动修订，现状见 `ops-sandbox-target.md`）
> 关联代码：server/internal/lifecycle/、server/internal/tunnel/、server/internal/provider/

> **历史快照注记**：本文保留 M2 / M7 选型评估原文。后续实施中 D-128 已将 CubeSandbox 与 Perplexity SPACE 从 `e2b` 拆为独立驱动 `cubesandbox` / `space`（公共底层抽入 `e2bwire`），当前 6 驱动能力与验收状态以 [ops-sandbox-target.md](../runtime/ops-sandbox-target.md) 与 [arch-provider.md](../runtime/arch-provider.md) 为准。

本文评估"保留自研 K8s / K3s 沙箱能力，同时接入 OpenSandbox、E2B、CubeSandbox、Perplexity SPACE、Vercel Sandbox、微软沙箱（Azure Container Apps 动态会话）等第三方沙箱平台，并抽象统一接口"的提议，给出结论、接入门槛、首批范围与架构改动。需求口径以 PRD §8.1、§8.8 为准，决策见 `decisions.md` D-046，任务拆分见 `archive/plan-m2-k8s-reliability.md` U 线。

## 一、结论

**提议合理，建议采纳，但要调整做法：**

1. **自研 K8s / K3s 仍是 M2 主线，验收口径不变。** 沙箱平台是执行目标的补充，不替代 Operator、NetworkPolicy、出站代理与 gVisor。原因：OpenGent 的实例是"私有、常驻、带持久卷、关掉浏览器任务继续跑"的环境，而多数沙箱平台为"短时、可抛弃的代码执行"设计（单次运行时长上限、默认超时销毁）；数据完全自控、私有化部署也只能靠自有基础设施。
2. **按协议写驱动，不按厂商写。** E2B 的 API 已成事实标准：CubeSandbox（腾讯云）与 Perplexity SPACE 都提供 E2B 兼容接口；OpenSandbox 有自己的开放协议（OpenAPI 规范）。两个驱动即可覆盖提议中的 5 个平台中的 4 个；Vercel Sandbox、Daytona 需要专用驱动；Azure 动态会话与常驻实例模型不匹配，不建议接入。
3. **统一接口放在控制面的 Provider 层，并且必须现在做。** 当前控制面通过隧道 `tunnel.NodeControl` 向节点下发指令，没有与节点无关的 Provider 接口；M2 的 K8s API 直连模式（模式 B）本来就要求控制面直接驱动一个"没有节点"的执行目标，与沙箱平台的形态相同。在 M2 一次做好接口，比 K8s 写完再抽象成本低。
4. **平台差异只用 `Capabilities` 表达，平台不变量作为接入门槛。** 成员私有、两层鉴权、出站默认拒绝、快照只存密文这些约束不因平台而改变；做不到的平台通过能力声明降级，并由租户策略限制使用（例如模型 Key 只能代换、禁止直接注入其他密钥，D-057）。
5. **优先级**：统一接口、实例主动隧道、一致性测试为 **P0（M2）**；OpenSandbox 驱动与 E2B 兼容驱动为 **P1（M2 并行交付，不阻塞首个可用版本）**；Vercel Sandbox、Daytona、SPACE 为 **P2（M7）**；Azure 动态会话为 **P3（暂不接入）**。M7 的实施方案见 `archive/plan-m7-sandbox-drivers.md`；2026-10-24 复核的变化见第六节（Daytona 自托管已不可行，Vercel 只能从 VCR 拉取镜像）。

## 二、OpenGent 实例对沙箱平台的接入门槛

实例的内部布局见 PRD §8.2。一个平台要承载 OpenGent 实例，按以下条目判定（"必须"不满足则不接入；"应当"不满足则以能力声明降级）：

| # | 条目 | 级别 | 说明 | 不满足时 |
| --- | --- | --- | --- | --- |
| 1 | 自定义镜像 / 模板 | 必须 | 能以 OpenGent Runtime 镜像（T3 Runtime + Runtime Agent + og-init）启动；平台注入的守护进程（如 OpenSandbox 的 execd）不得替代我们的 init | 不接入 |
| 2 | 长时运行 | 必须 | 单次运行 ≥ 数小时，或可由控制面续期 / 暂停后重置时长；后台任务不因前端断开被中止 | 不接入 |
| 3 | 主动出站到 Gateway | 必须 | Runtime Agent 能以 mTLS 主动连接平台 Tunnel Hub（实例主动隧道，见第四节）；不依赖平台公开端口 | 不接入（平台公开端口方案 P2 再评估） |
| 4 | 数据持久 | 必须 | 暂停 / 停止后保留文件系统，或允许以 OpenGent 快照（§5.3.7）在启动时恢复 | 不接入 |
| 5 | 出站限制 | 应当 | 平台能把出站限制为只到 Gateway（域名或 IP 白名单），其余出站经实例隧道交给平台的出站代理（第四节）；或平台自身支持域名白名单 | `egress=none`：租户策略默认禁用该目标 |
| 6 | root init | 应当 | 容器内能以 root 启动 og-init 并切换到 `og-runtime` / `agent` 用户（§8.2 用户隔离） | `isolation=provider-managed-degraded`：平台凭据与 Agent 同用户，模型 Key 只能代换（D-057），禁止直接注入租户 / 项目级密钥 |
| 7 | 暂停语义 | 应当 | 原生暂停（保存内存或文件系统），恢复在秒级 | `hibernate=stop`：唤醒变慢，界面标注 |
| 8 | 自托管 | 加分 | 开源可部署在租户自己的基础设施中，数据不出租户 | SaaS 平台须按 PRD §8.8.4 显式开启并标注数据处理方与驻留地域 |

## 三、候选平台评估

能力变化快，下表 Vercel Sandbox、Daytona、E2B、SPACE 四行以 2026-10-24 的公开资料为准（来源见第六节），其余行为 2026-10-17 的资料；驱动开发前逐项复核。

| 平台 | 接口协议 | 部署形态 / 许可 | 隔离 | 自定义镜像 | 运行时长 | 持久化 / 休眠 | 出站控制 | 门槛判定 | 建议 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| [OpenSandbox](https://github.com/alibaba/OpenSandbox)（阿里，现 opensandbox-group） | 自有开放协议（生命周期 API + 执行 API 的 OpenAPI 规范），多语言 SDK 含 Go | 开源 Apache-2.0，自托管 Docker 或 K8s 后端；CNCF Landscape | runc / gVisor / Kata / Firecracker（服务端统一配置） | 任意 OCI 镜像（创建时注入 execd，不改镜像） | 自托管可配置（待复核 TTL 是否可关闭） | PVC / 命名卷；暂停 / 恢复（rootfs 快照） | 每沙箱出站控制 | 1–8 均可满足（6 待复核 execd 与我们 init 的关系） | **首批（M2，P1）** |
| [E2B](https://e2b.dev/docs/sandbox/persistence) | E2B 协议（事实标准） | SaaS（境外）；运行时 [`e2b-dev/runtime`](https://github.com/e2b-dev/runtime)（原 `e2b-dev/infra`）开源 Apache-2.0，官方单机版 **E2B Embed** 可用 Docker Compose、Terraform（GCP / AWS / Azure）或 K8s 单节点部署（需要 KVM，建议 12 GiB 内存，只提供 HTTP）；多节点为企业版 BYOC（AWS / GCP / Azure，由 E2B 管理） | Firecracker microVM | 模板，由 Dockerfile / Template SDK / OCI 镜像构建；`fromImage` 可带通用仓库用户名与密码 | 连续运行 ≤ 24 小时（Pro）/ 1 小时（Hobby），暂停后重置 | 暂停保存文件系统 + 内存，无期限保留、不计费；可只保存文件系统；暂停约 4 秒 / GiB 内存，恢复约 1 秒；恢复后入站连接断开 | 每沙箱 `allowOut` / `denyOut`（IP、CIDR、域名；域名只在 80 / 443 按 Host / SNI，支持 `*.`；放行优先于拒绝）；`updateNetwork` 运行时整体替换；列出域名时自动放行 `8.8.8.8`；固定拒绝私有段 | 1–7 满足（root 经 envd 以 `user=root` 执行） | **首批（E2B 兼容驱动，已注册）** |
| [CubeSandbox](https://github.com/tencentcloud/CubeSandbox)（腾讯云） | E2B 兼容（设置 `E2B_API_URL` 即可） | 开源 Apache-2.0（2026-04），单机 / 集群，v0.6 支持 K8s 部署 | RustVMM + KVM microVM，每沙箱独立内核 | 模板（含别名） | 待复核 | CubeCoW 写时复制快照；E2B 兼容 Volume | CubeVS（eBPF）网络隔离，策略粒度待复核 | 预计满足 1–5、8；需要 KVM（裸金属或嵌套虚拟化） | **首批覆盖**（同 E2B 驱动），自托管国内可用 |
| [Perplexity SPACE](https://github.com/perplexityai/SPACE) | 自有 HTTP + SSE API；E2B 兼容包装 ECW（只对 Python SDK 测试（M7-2：Go 驱动经方言处理通过一致性测试），支持创建、连接、超时、pause = suspend / resume、模板构建、envd 兼容的命令与文件接口；拒绝 `volumeMounts`、`allowPublicTraffic=true`、不保存内存的暂停） | 开源 Apache-2.0（Rust，0.8.0）；只能自托管（Kind 或参考 EKS），无公开托管服务 | Firecracker / Cloud Hypervisor / gVisor | 由 OCI 镜像构建模板，忽略 CMD / ENTRYPOINT；私有仓库认证未核实 | 无上限；空闲 6 小时自动 suspend | `pause`（内存常驻，非持久）与 `suspend`（内存 + rootfs 持久快照）；快照 / 回滚为未公开的孵化功能 | VM 外的每沙箱网关执行 `NetworkPolicyV1`（默认动作、IP / CIDR / 精确域名的允许与拒绝，拒绝优先，可 TLS 拦截注入凭据）；ECW 把 allowOut / denyOut 翻译为该策略并实际执行（M7-2 实测），也可在创建时经元数据 `network.policy` 传完整策略；ECW 没有运行时更新接口 | 1–7 满足（M7-2 一致性测试通过）；需要 KVM、btrfs、特权容器、`tsc` 时钟源；模板镜像只能来自 Docker Hub 公开镜像或登记的 AWS ECR，平台仓库与自定义镜像不可用 | P2（M7）：`e2b` 驱动已验证（M7-2），tunnel 出站 |
| [Vercel Sandbox](https://vercel.com/docs/sandbox/pricing) | 自有 REST v2 / SDK（JS、Python），沙箱按项目内唯一的 `name` 寻址；认证为 OIDC（只在 Vercel 部署内）或 Access Token + team + project | SaaS（境外），19 个区域（默认 `iad1`），快照只在所在区域 | Firecracker microVM | 只能从 Vercel Container Registry（VCR）拉取，`linux/amd64`，**不执行 ENTRYPOINT / CMD**；不能拉取外部私有仓库 | 每会话 ≤ 24 小时（Pro / Enterprise）/ 45 分钟（Hobby），停止再恢复即重置 | 持久沙箱（默认）停止时自动快照文件系统（不含内存与进程）；快照默认最后使用后 30 天过期，可设永不过期、保留最近 1–10 份；Drives 公测 | 防火墙在宿主机侧：`allow-all`（默认）/ `deny-all`（含 DNS）/ 自定义（默认拒绝：按 SNI 的域名放行，通配不含顶级域；CIDR 放行与拒绝，拒绝优先），运行时更新不重启；不分端口，明文 HTTP 只能按 CIDR | 1–6 满足（`sudo` 得 root）；7 降级为 `stop`；需 Pro | P2（M7），专用驱动；镜像经 VCR 同步 |
| [Daytona](https://www.daytona.io/docs/en/sandboxes.md) | 自有 REST（Bearer API Key，按组织），多语言 SDK | Daytona Cloud（区域 `us` / `eu`，企业版 BYOC 自定义区域）；**开源仓库 2026-10-03 归档、不再维护**（最后 v0.190.0，AGPL-3.0），自托管不再可行 | 默认容器（文档称每沙箱独立内核，技术未写明）；另有 Linux VM / Windows 类 | 镜像模板（Daytona 称 snapshot），可由镜像、Dockerfile 或声明式构建；`POST /docker-registry` 登记通用私有仓库；拒绝 `latest` 标签；入口是否执行未写明 | `autoStopInterval=0` 时不限；默认空闲 15 分钟停止，只有 Toolbox API、预览、SSH 计为活动（后台进程不算） | 停止保留文件系统（容器无暂停）；停止 7 天后自动归档到对象存储（最长 30 天）；VM 类可暂停（含内存）；Volumes 为 FUSE / S3，不适合工作区 | `networkBlockAll` / `networkAllowList`（IPv4 CIDR ≤ 10）/ `domainAllowList`（≤ 100，`*.x.com` 含 `x.com`）；运行时更新与沙箱级覆盖只在 Tier 3 / 4，Tier 1 / 2 只能访问平台列出的基础服务 | 1–6 满足，但 3 要求 Tier 3+；单沙箱上限 4 vCPU / 8 GiB / 10 GiB | P2（M7），专用驱动，只接 Cloud；只调用其 API，不链接其代码 |
| [Azure Container Apps 动态会话](https://learn.microsoft.com/en-us/azure/container-apps/sessions-custom-container)（自定义容器） | Azure 管理面 + 会话数据面 | SaaS | Hyper-V 沙箱 | 自定义镜像 | `Timed`：空闲 5–60 分钟后销毁；`OnContainerExit`：有最长存活时间 | 无持久卷、无暂停，会话结束即销毁 | 只能整体开关 | 2、4 不满足 | **不接入**（P3，若出现"无状态短任务"需求再评估） |

另有 Blaxel、Fly.io Sprites、Modal 等平台未在提议中，暂不评估；新平台按第二节门槛判定后加入本表。

## 四、架构改动

### 4.1 控制面 Provider 接口

PRD §8.1 的 Provider 接口目前只存在于设计中，代码里控制器直接调用 `tunnel.NodeControl`。M2 把它落为控制面接口（定义在使用方 `lifecycle` 包，AGENTS §3.2），实现按家族划分：

| 家族 | 实现 | 控制方式 | 实例访问 |
| --- | --- | --- | --- |
| 节点型 | `provider/node`：Docker（现有）、SSH（M4）、K8s 模式 A（Operator 复用节点控制消息） | 经隧道向 Node Agent / Operator 下发期望状态，等待上报 | 经节点隧道（`OpenStream(node, instance, port)`） |
| API 型 | `provider/k8s`（模式 B，控制面直连 API Server） | 控制面直接调和 | 经集群内隧道组件 |
| API 型 | `provider/sandbox/opensandbox`、`provider/sandbox/e2b`，后续 `vercel`、`daytona` | 控制面调用平台 API | 经实例主动隧道 |

接口与 `Capabilities` 字段见 [arch-provider.md](../runtime/arch-provider.md)（历史初版归档于 [archive/plan-execution-runtime.md](../archive/plan-execution-runtime.md)）。所有实现共用一套一致性测试（`provider/providertest`）：创建 → 就绪 → 访问 → 停止 → 启动后数据完整 → 快照 → 恢复 → 删除；能力声明为不支持的条目必须显式跳过，不允许静默通过。

### 4.2 实例主动隧道

沙箱平台上没有节点，也不能安装 Node Agent。实例创建时注入一次性引导令牌，Runtime Agent 用它换取**只对本实例有效**的 mTLS 证书，然后主动连接 Tunnel Hub，以"单实例虚拟节点"身份注册；Gateway 的 `OpenStream` 与两层鉴权、`og_ticket`、实例域名不变。多副本 Gateway 的归属表（M2 H2）同时记录节点隧道与实例隧道。

### 4.3 出站：经实例隧道回到平台出站代理

沙箱平台无法套用 NetworkPolicy / nftables。推荐做法：平台侧出站白名单只放行 Gateway 地址；实例内 Runtime Agent 在回环地址提供 DNS 与 HTTP CONNECT 入口，经实例隧道交给平台侧的 `opengent-egress`。这样出站规则、审批、拦截记录（§8.6.7）全部复用，只要求平台支持"只允许访问一个地址"。代价是出站流量经过 Gateway（带宽与延迟），由能力 `egress=tunnel` 标注；平台不支持任何出站限制时为 `egress=none`，租户策略默认禁止使用。

### 4.4 持久化与休眠

- 平台原生暂停（E2B、OpenSandbox）映射为休眠，唤醒快；只支持停止的平台（Vercel）为 `hibernate=stop`。
- 重建、换目标迁移与"数据在平台侧丢失"的兜底统一用 OpenGent 快照（§5.3.7，M2 S 线），快照仍在实例内加密，平台与对象存储只见密文。平台原生快照只是性能优化，不作为恢复的唯一依据。
- 单次运行时长有上限的平台，控制器在到期前续期（E2B `setTimeout`、Vercel `extendTimeout`）；续期失败时按休眠处理，不直接销毁。

### 4.5 目标模型与版本

- `execution_targets.type` 增加 `sandbox`，`config.driver` 取 `opensandbox` / `e2b` / `vercel` / `daytona`，`hosting` 取 `self-hosted` / `saas`。SaaS 托管默认关闭：超级管理员在套餐中开放、租户管理员显式开启，并标注数据处理方与驻留地域（§8.8.4）。
- 平台凭据（API Key、Endpoint）信封加密，只写不读。容量以平台账号的并发限额表示，没有节点。
- OpenSandbox 直接使用 OCI 镜像；E2B / CubeSandbox 需要模板；Vercel 只能使用其 VCR 中的镜像（需要先同步），Daytona 需要由镜像创建 snapshot（2026-10-24 复核）。模板按目标构建：租户接入沙箱目标时，控制面用该目标的平台凭据（租户自己的账号）构建当前默认 Runtime 版本的模板；之后 Runtime 版本变更时，在该目标上首次启动新版本实例前补建（构建期间实例停在 `Starting` 并展示进度，失败按启动失败处理）。模板标识按"目标 × Runtime 版本"记录，平台不持有各沙箱平台的构建凭据，CI 只发布 OCI 镜像（2026-10-17 确认）。升级为下次启动生效，没有热升级。
- 沙箱等级：沙箱目标显示 `provider-managed`，并附平台实际的隔离技术（Firecracker、Kata 等）。实例规格可以限定 `allowed_target_types`，要求 `gvisor` 及以上的规格只有在租户把 `provider-managed` 视为满足时才能调度到沙箱目标。

## 五、风险

| 风险 | 应对 |
| --- | --- |
| 统一接口重构影响已上线的 Docker 路径 | M2 第 1 步完成，`make e2e-m1a` 与 Docker 集成测试作为回归门禁 |
| 第三方平台能力、价格、条款变化快 | 驱动只依赖第二节的门槛条目；一致性测试纳入每次驱动升级；本文表格接入前复核 |
| E2B 兼容实现之间存在差异（CubeSandbox、SPACE） | E2B 驱动以 E2B 官方行为为准，各实现的差异用驱动内的方言开关处理，并各自跑一遍一致性测试 |
| 出站经 Gateway 增加带宽成本与延迟 | 能力标注；平台自身域名白名单可信时，P2 允许改为 `egress=platform`（规则下发到平台） |
| 代码与密钥进入第三方 SaaS | SaaS 托管默认关闭、显式开启、审计；默认禁止向境外平台注入密钥（§8.8.4） |
| 平台不允许 root init，用户隔离失效 | 降级标注 + 模型 Key 只能代换、禁止直接注入租户 / 项目级密钥；首批两个驱动开发前先验证 |

## 六、M7 复核（2026-10-24）

与 2026-10-17 相比影响方案的变化（方案见 [plan-m7-sandbox-drivers.md](../archive/plan-m7-sandbox-drivers.md)）：

1. **Daytona 自托管不再可行**：`daytonaio/daytona` 已归档，核心开发自 2026-06 转为私有。只评估 Daytona Cloud。
2. **Daytona 的网络分级是硬门槛**：Tier 1 / 2 组织只能访问平台列出的基础服务，沙箱级放行列表不生效，实例主动隧道连不到 Gateway；需要 Tier 3 及以上。
3. **Daytona 自动停止不看后台进程**：隧道流量不计为活动，必须关闭自动停止，由 OpenGent 的空闲策略负责休眠。
4. **Vercel 只能从 VCR 拉取镜像，且不执行 ENTRYPOINT**：Runtime 镜像要同步到租户的 VCR，og-init 经命令接口启动。会话上限 Pro 为 24 小时、Hobby 为 45 分钟，停止再恢复即重置。
5. **SPACE 没有公开托管服务**：只能自托管验证；E2B 兼容包装只对 Python SDK 测试过，网络策略字段未公开。
6. **四个平台都没有写明元数据与私有地址段的默认处理**（E2B 固定拒绝私有段为 M2 实测结论，D-062）：`egress=platform` 下红线必须由我们显式下发并由一致性测试验证。

未能核实（接入时实测）：Vercel 是否默认拦截元数据与私有段、规则条数上限、哪些接口会自动恢复已停止的沙箱、VCR 用 Access Token 推送的方式；Daytona 域名匹配机制、元数据默认处理、og-init 能否以 root 启动、阿里云仓库实际可用性（容器入口与 API Key 权限名已在 M7-3 按 OpenAPI 与开源实现核对，见 [plan-m7-sandbox-drivers.md](../archive/plan-m7-sandbox-drivers.md)"M7-3 实施记录"）；E2B 元数据默认处理与当前单价；SPACE 的空闲判定（M7-2 已核实：ECW 执行网络限制、没有运行时更新、模板不支持私有仓库认证）。

来源（访问日期均为 2026-10-24）：

- Vercel：定价与配额 <https://vercel.com/docs/sandbox/pricing>；镜像 <https://vercel.com/docs/sandbox/concepts/images>；防火墙 <https://vercel.com/docs/sandbox/concepts/firewall>；持久沙箱 <https://vercel.com/docs/sandbox/concepts/persistent-sandboxes>；认证 <https://vercel.com/docs/sandbox/concepts/authentication>；区域 <https://vercel.com/docs/sandbox/concepts/regions>；创建接口 <https://vercel.com/docs/rest-api/sandboxes/create-a-named-sandbox>；VCR <https://vercel.com/docs/container-registry/getting-started>
- Daytona：沙箱生命周期 <https://www.daytona.io/docs/en/sandboxes.md>；网络限制 <https://www.daytona.io/docs/en/network-limits.md>；资源限制 <https://www.daytona.io/docs/en/limits.md>；隔离 <https://www.daytona.io/docs/en/isolation.md>；OpenAPI <https://www.daytona.io/docs/openapi.json>；定价 <https://www.daytona.io/pricing>；仓库归档说明 <https://github.com/daytonaio/daytona>
- E2B：持久化 <https://docs.e2b.dev/sandbox/persistence.md>；运行时长 <https://docs.e2b.dev/faq/sandbox-lifetime.md>；网络 <https://docs.e2b.dev/network/internet-access.md>；套餐 <https://docs.e2b.dev/billing.md>
- SPACE：仓库 <https://github.com/perplexityai/SPACE>；E2B 兼容包装 <https://github.com/perplexityai/SPACE/blob/main/docs/ecw.md>；架构 <https://github.com/perplexityai/SPACE/blob/main/docs/architecture.md>；文档 <https://space.docs.perplexity.ai>；托管合作报道（未核实）<https://www.unite.ai/perplexity-open-sources-space-its-in-house-agent-sandbox-platform/>

## 参考

- OpenSandbox：<https://github.com/alibaba/OpenSandbox>，安全运行时配置 <https://github.com/alibaba/OpenSandbox/blob/main/docs/secure-container.md>
- CubeSandbox：<https://github.com/tencentcloud/CubeSandbox>
- E2B 持久化：<https://e2b.dev/docs/sandbox/persistence>；模板：<https://e2b.dev/docs/template/how-it-works>
- Perplexity SPACE：<https://www.perplexity.ai/hub/blog/secure-sandboxes-for-agents>
- Vercel Sandbox 时长与持久化：<https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence>；快照：<https://vercel.com/docs/sandbox/concepts/snapshots>
- Azure Container Apps 自定义容器会话：<https://learn.microsoft.com/en-us/azure/container-apps/sessions-custom-container>；会话池：<https://learn.microsoft.com/en-us/azure/container-apps/session-pool>
