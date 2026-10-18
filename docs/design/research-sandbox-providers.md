# 沙箱平台接入评估：统一 Provider 接口与首批驱动

> 状态：草稿（评审中）
> 最后核对：2026-10-17（基线提交 356d02c；平台能力为当日公开文档与报道，接入前须复核）
> 关联代码：server/internal/lifecycle/、server/internal/tunnel/、server/internal/provider/

本文评估"保留自研 K8s / K3s 沙箱能力，同时接入 OpenSandbox、E2B、CubeSandbox、Perplexity SPACE、Vercel Sandbox、微软沙箱（Azure Container Apps 动态会话）等第三方沙箱平台，并抽象统一接口"的提议，给出结论、接入门槛、首批范围与架构改动。需求口径以 PRD §8.1、§8.8 为准，决策见 `decisions.md` D-046，任务拆分见 `archive/plan-m2-k8s-reliability.md` U 线。

## 一、结论

**提议合理，建议采纳，但要调整做法：**

1. **自研 K8s / K3s 仍是 M2 主线，验收口径不变。** 沙箱平台是执行目标的补充，不替代 Operator、NetworkPolicy、出站代理与 gVisor。原因：OpenGent 的实例是"私有、常驻、带持久卷、关掉浏览器任务继续跑"的环境，而多数沙箱平台为"短时、可抛弃的代码执行"设计（单次运行时长上限、默认超时销毁）；数据完全自控、私有化部署也只能靠自有基础设施。
2. **按协议写驱动，不按厂商写。** E2B 的 API 已成事实标准：CubeSandbox（腾讯云）与 Perplexity SPACE 都提供 E2B 兼容接口；OpenSandbox 有自己的开放协议（OpenAPI 规范）。两个驱动即可覆盖提议中的 5 个平台中的 4 个；Vercel Sandbox、Daytona 需要专用驱动；Azure 动态会话与常驻实例模型不匹配，不建议接入。
3. **统一接口放在控制面的 Provider 层，并且必须现在做。** 当前控制面通过隧道 `tunnel.NodeControl` 向节点下发指令，没有与节点无关的 Provider 接口；M2 的 K8s API 直连模式（模式 B）本来就要求控制面直接驱动一个"没有节点"的执行目标，与沙箱平台的形态相同。在 M2 一次做好接口，比 K8s 写完再抽象成本低。
4. **平台差异只用 `Capabilities` 表达，平台不变量作为接入门槛。** 成员私有、两层鉴权、出站默认拒绝、快照只存密文这些约束不因平台而改变；做不到的平台通过能力声明降级，并由租户策略限制使用（例如模型 Key 只能代换、禁止直接注入其他密钥，D-057）。
5. **优先级**：统一接口、实例主动隧道、一致性测试为 **P0（M2）**；OpenSandbox 驱动与 E2B 兼容驱动为 **P1（M2 并行交付，不阻塞首个可用版本）**；Vercel Sandbox、Daytona、SPACE 为 **P2（M7）**；Azure 动态会话为 **P3（暂不接入）**。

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

能力变化快，下表以 2026-10-17 的公开资料为准，驱动开发前逐项复核。

| 平台 | 接口协议 | 部署形态 / 许可 | 隔离 | 自定义镜像 | 运行时长 | 持久化 / 休眠 | 出站控制 | 门槛判定 | 建议 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| [OpenSandbox](https://github.com/alibaba/OpenSandbox)（阿里，现 opensandbox-group） | 自有开放协议（生命周期 API + 执行 API 的 OpenAPI 规范），多语言 SDK 含 Go | 开源 Apache-2.0，自托管 Docker 或 K8s 后端；CNCF Landscape | runc / gVisor / Kata / Firecracker（服务端统一配置） | 任意 OCI 镜像（创建时注入 execd，不改镜像） | 自托管可配置（待复核 TTL 是否可关闭） | PVC / 命名卷；暂停 / 恢复（rootfs 快照） | 每沙箱出站控制 | 1–8 均可满足（6 待复核 execd 与我们 init 的关系） | **首批（M2，P1）** |
| [E2B](https://e2b.dev/docs/sandbox/persistence) | E2B 协议（事实标准） | SaaS（境外）；运行时 [`e2b-dev/runtime`](https://github.com/e2b-dev/runtime)（原 `e2b-dev/infra`）开源 Apache-2.0，官方单机版 **E2B Embed** 可用 Docker Compose、Terraform（GCP / AWS / Azure）或 K8s 单节点部署（需要 KVM，建议 12 GiB 内存，只提供 HTTP）；多节点为企业版 / BYOC | Firecracker microVM | 模板，可由 OCI 镜像构建，带启动命令 | 单次 ≤ 24 小时（Pro）/ 1 小时（Hobby），暂停后重置 | 暂停保存文件系统 + 内存，无期限保留；可只保存文件系统；恢复约 1 秒 | 每沙箱 nftables 出站防火墙 + 按 SNI / Host 的域名允许 / 拒绝列表 | 1–5、7 满足；6 待复核（默认用户 `user` + sudo） | **首批（E2B 兼容驱动）** |
| [CubeSandbox](https://github.com/tencentcloud/CubeSandbox)（腾讯云） | E2B 兼容（设置 `E2B_API_URL` 即可） | 开源 Apache-2.0（2026-04），单机 / 集群，v0.6 支持 K8s 部署 | RustVMM + KVM microVM，每沙箱独立内核 | 模板（含别名） | 待复核 | CubeCoW 写时复制快照；E2B 兼容 Volume | CubeVS（eBPF）网络隔离，策略粒度待复核 | 预计满足 1–5、8；需要 KVM（裸金属或嵌套虚拟化） | **首批覆盖**（同 E2B 驱动），自托管国内可用 |
| [Perplexity SPACE](https://www.perplexity.ai/hub/blog/secure-sandboxes-for-agents) | 自有 + E2B 兼容包装 | 开源 Apache-2.0（2026-10-15 刚开源，Rust） | Firecracker microVM | 待复核 | 待复核 | 快照：暂停 / 恢复 / 分支 | 网络与凭据由沙箱外网关持有 | 成熟度未知 | P2（M7）：用 E2B 驱动验证兼容性 |
| [Vercel Sandbox](https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence) | 自有 SDK / REST | SaaS（境外） | Firecracker microVM | 自定义 OCI 镜像（Vercel 镜像仓库） | 单次 ≤ 24 小时（Pro），停止 / 恢复后重置 | 持久沙箱停止时自动快照文件系统（不含内存），快照默认 30 天过期，可设为永不过期 | `networkPolicy`：deny-all 或域名白名单 | 1–5 满足；7 降级为 `stop` | P2（M7），专用驱动 |
| Daytona | 自有 API | 开源 AGPL-3.0 + 云 | 容器（取决于部署） | OCI 镜像 | 长时运行，可自动停止 | 停止 / 归档后保留 | 待复核 | 预计满足 1–5 | P2（M7），专用驱动；只调用其 API，不链接其代码 |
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

接口与 `Capabilities` 字段见 `plan-execution-runtime.md` 第 1 节。所有实现共用一套一致性测试（`provider/providertest`）：创建 → 就绪 → 访问 → 停止 → 启动后数据完整 → 快照 → 恢复 → 删除；能力声明为不支持的条目必须显式跳过，不允许静默通过。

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
- OpenSandbox、Vercel 直接使用 OCI 镜像；E2B / CubeSandbox 需要模板。模板按目标构建：租户接入沙箱目标时，控制面用该目标的平台凭据（租户自己的账号）构建当前默认 Runtime 版本的模板；之后 Runtime 版本变更时，在该目标上首次启动新版本实例前补建（构建期间实例停在 `Starting` 并展示进度，失败按启动失败处理）。模板标识按"目标 × Runtime 版本"记录，平台不持有各沙箱平台的构建凭据，CI 只发布 OCI 镜像（2026-10-17 确认）。升级为下次启动生效，没有热升级。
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

## 参考

- OpenSandbox：<https://github.com/alibaba/OpenSandbox>，安全运行时配置 <https://github.com/alibaba/OpenSandbox/blob/main/docs/secure-container.md>
- CubeSandbox：<https://github.com/tencentcloud/CubeSandbox>
- E2B 持久化：<https://e2b.dev/docs/sandbox/persistence>；模板：<https://e2b.dev/docs/template/how-it-works>
- Perplexity SPACE：<https://www.perplexity.ai/hub/blog/secure-sandboxes-for-agents>
- Vercel Sandbox 时长与持久化：<https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence>；快照：<https://vercel.com/docs/sandbox/concepts/snapshots>
- Azure Container Apps 自定义容器会话：<https://learn.microsoft.com/en-us/azure/container-apps/sessions-custom-container>；会话池：<https://learn.microsoft.com/en-us/azure/container-apps/session-pool>
