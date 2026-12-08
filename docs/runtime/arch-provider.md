# 执行目标与 Provider

> 状态：有效
> 最后核对：2026-12-08（收口机器接入流程：新增 `POST /sandbox-drivers:check`、`GET /k8s-rbac`、`POST /k8s-credential:check` 与 `POST /targets` 一步原子校验创建，支持可选 `visibility` / `sandbox_credential` / `k8s_credential`，探测全部移出数据库事务并接入多副本 PostgreSQL 探测预算 `target_probe_buckets` / `target_probe_leases`）。此前 2026-12-07（将原 E2B 兼容聚合驱动拆分为独立驱动：`e2b`（标准 E2B 云与 E2B Embed）、`cubesandbox`（腾讯云 CubeSandbox，仅自托管）与 `space`（Perplexity SPACE，仅自托管，`CustomImage=false`），公共底层协议抽到 `e2bwire/`，消除运行时方言猜测）。此前 2026-12-04（补充沙箱目标配置可经 `PATCH /targets/{target}` 的 `sandbox` 修改：地址、流量地址、并发限额、出站策略、地域、数据处理方、驱动选项；无未清除实例时也可改驱动、托管方式与寻址选项，修改连接相关字段且已配置 API Key 时自动重新校验）。此前 2026-12-02（基线提交 13de2009；补充 K8s `UNSCHEDULABLE` 调度等待上报与撤回确认语义、单调命令序号及 `AllowCreateData` 持久证据判定）。此前 2026-11-17（新增"新增沙箱驱动"清单；已注册驱动补上 Vercel；驱动在应用组装时只登记一次）。此前 2026-10-25（K8s 目标的引导变量只写进引导 Secret，模式 B 由 `k8s.APIBootstrap` 在下发 Ensure 前写入，见 `arch-k8s.md`"引导 Secret"）。此前 2026-10-24（可选接口 `sandbox.TunnelEgressReapplier`（D-084，确认事项 106，E2B 云）；沙箱目标上 Ensure 成功后记录沙箱创建时的镜像与 Runtime 版本（确认事项 145）；同日沙箱目标的管理员开关（D-084，第 99、119 / 126、121 / 130 / 143、129、140 项）：可修改的目标设置 `settings` 与不可修改的 `options` 的分工，`sandbox.Settings`、`sandbox.AccountChecker` / `StrictCheck`、`sandbox.ShapeFitter` 与调度过滤，平台提供的驱动 `sandbox_drivers`；同日 `sandbox.RunLimiter`：E2B 的 `MaxRun` 按目标的托管方式与 `session_cap` 选项计算，自托管默认 0；同日 M7-8：沙箱目标的自定义镜像——按目标驱动的 `CustomImage` 与 linux/amd64 调度过滤、`IMAGE_PREPARE_FAILED`、`sandbox.TemplateRemover` 与构建回收后的模板清理；同日 M7-5：`sandbox.SessionLimiter` 与单次运行上限前的计划内重启，E2B 的 `SessionCap` / `MaxRun`；同日 M7-4：Vercel 驱动注册、`stop` / `snapshot` 能力、24 小时会话上限与续期（`SessionDeadline` 供 M7-5）、VCR 镜像同步、清除确认快照、`EgressApplier`（部署开关，默认关闭）；同日 M7-3：Daytona 驱动注册、`stop` / `disk` 能力与 4 vCPU / 8 GiB / 10 GiB 上限、一致性测试的 `EnvRefresher`；同日 M7-6 `egress=platform` 核心：目标的出站方式 `egress_mode`、`sandbox.EgressApplier` 与 `EnsureRequest.Egress`、一致性测试的 `PlatformEgressHarness`；同日 M7-1 驱动框架：按目标的能力 `CapabilitiesFor`、单实例资源上限 `sandbox.Limits` 与调度过滤、`Check(ctx, Target)` 与驱动选项、`Hibernate=stop` 的令牌重投、一致性测试的 `EgressHarness`）。此前 2026-10-23（`EnsureRequest.Arch`：K8s 的 `kubernetes.io/arch` 选择器；自定义镜像 CI2：`CustomImage` 能力语义与 `EnsureRequest.RegistryAuth`；同日 D-080：沙箱目标的平台入口）。此前 2026-10-19（基线提交 36da987；D-068：数据保留与清理语义）
> 关联代码：server/internal/provider/sandbox/vercel/、server/internal/provider/sandbox/e2bwire/、server/internal/provider/sandbox/cubesandbox/、server/internal/provider/sandbox/space/、server/internal/store/migrations/20261207230000_sandbox_split_e2b_drivers.sql、server/internal/store/migrations/20261208130000_target_probe_budget.sql、server/internal/service/target_probe_budget.go、server/test/target_atomic_connect_integration_test.go、server/internal/domain/instance.go（PickSandboxTarget）、server/internal/store/migrations/20261024030000_sandbox_driver_options.sql、server/test/sandbox_driver_framework_integration_test.go、server/test/testdata/egressprobe/、server/internal/lifecycle/provider.go、server/internal/provider/、server/internal/provider/node/、server/internal/provider/sandbox/、server/internal/provider/instancetunnel/、server/internal/provider/providertest/、server/internal/app/server.go、server/internal/service/target_sandbox.go、server/internal/service/sandbox_renew.go、server/internal/service/instance_tunnel.go、server/test/provider_conformance_*_integration_test.go、server/internal/provider/egress.go、server/internal/domain/egress_platform.go、server/internal/service/egress_platform.go、server/test/sandbox_egress_platform_integration_test.go、server/internal/service/sandbox_session.go、server/internal/domain/sandbox_session.go、server/test/sandbox_session_restart_integration_test.go、server/internal/provider/sandbox/daytona/registry.go、server/test/sandbox_custom_image_integration_test.go、server/internal/domain/sandbox_settings.go、server/internal/service/target_sandbox_settings.go、server/test/sandbox_target_switches_integration_test.go、server/internal/provider/sandbox/reapply.go、server/internal/provider/sandbox/e2b/reapply.go

需求来源：PRD §8.1、§8.8；决策 D-046（统一 Provider 接口与实例主动隧道）。本文描述生命周期控制器如何驱动不同的执行目标。各目标的实现细节见 `arch-platform.md`"实例容器（Docker）"、`arch-k8s.md` 与本文"沙箱平台目标"；状态与操作见 `spec-instance-state-machine.md`。

## Provider 接口

生命周期控制器只经 `lifecycle.Provider` 驱动实例所在的执行目标，不判断目标类型：

| 方法 | 语义 |
| --- | --- |
| `Ensure` | 让实例达到运行状态（创建或调和，幂等）：镜像、资源、沙箱运行时与引导变量（平台 CA、实例 ID、实例证书的引导令牌） |
| `Stop` | 停止实例并保留持久数据（休眠与停止共用，区别只在控制面） |
| `Delete` | 最终清除计算资源与持久数据；`DeleteRequest.Rebuild=true` 表示已有受保护快照的重建阶段，允许保留独立持久卷。不能确认最终数据清理时必须报错 |
| `Dial` | 打开到实例端口（Runtime Agent 的 7443 / 7444）的连接：节点隧道或实例主动隧道 |
| `Capabilities` | 目标的能力声明（下表） |

每次 `Ensure` / `Stop` / `Delete` 只下发一次尝试，尝试编号为 `<操作 ID>.<命令序号>`（`operations.attempts` 按 `GREATEST(attempts, max_dispatched_attempt) + 1` 单调递增，新版创建或从默认队列在同一事务内交接完成的操作在 `instance_operation_v2` 队列上只由新版 worker 推进，新旧版本副本均按同一编号匹配回报；`operations.phase_attempts` 单独记录当前阶段已使用的尝试次数）。实现可以异步执行：节点型目标由节点经 NodeService 回报结果，沙箱平台由 Router 在后台调用平台后以 `Controller.RecordProviderResult` 写回；两者都写到操作记录（只接受当前等待阶段这一次发送），控制器在等待阶段读取，超过上限（`lifecycle.ensure_timeout`，默认 15 分钟）按失败处理。重复下发同一次尝试不改变结果。K8s / K3s 目标的隧道 Agent 在 Pod 等待调度（`WaitingForScheduling`）时向控制面上报等待状态，离开调度等待进入拉镜像 / 启动时立即更新状态以清除等待标记；若超过调度等待时限（模式 A 的 `scheduleTimeout` 或模式 B 的 `lifecycle.schedule_timeout`）仍无法调度，调和器在同一尝试上锁存 `Failed + unschedulable:` 终态（防止撤回前集群恢复容量回刷 `Running`），Agent 以期望尝试编号、运行意图与乐观锁资源版本为前置条件经 `WithdrawAttempt` 把 `AgentInstance` 撤回为 `Running=false`（保留 PVC，已被新尝试接替时不覆盖）并经 `WaitStopped` 等待观察到停止或资源不存在确认：确认成功后附带 `[withdrawn]` 标记回报 `UNSCHEDULABLE`（若最终回报因断线丢失，已停止对账状态携带 `[withdrawn_attempt=<op>.<n>]`，控制面直接以 `NO_CAPACITY` 收尾、不再重发 `Ensure`）；若撤回写入或确认失败（回报带 `[withdraw_pending]` 的 `UNSCHEDULABLE`，Agent 锁存待撤回尝试并在重连对账与心跳轮询中自愈补写 `Running=false`）、收到旧版组件未带已撤回证明的 `UNSCHEDULABLE`，或因断线丢失最终回报后由对账观察到 `[withdrawing_attempt=<op>.<n>]` / `Failed: [attempt=<op>.<n>] unschedulable: ...`（旧版无标签 `Failed: unschedulable:` 或 `Stopped` 保留已记录的 `WaitingUnschedulable`），新版控制面均将待撤回原因持久化到操作记录并转入停止阶段，持续重试幂等 `Stop` 直至确认计算资源已停止或消失后再以 `NO_CAPACITY` 结束操作，避免集群恢复或扩容后遗留自行启动的 Pod。同一实例在等待调度期间收到 `Stop`（如取消容量等待）会立即抢占正在等待的 `Ensure`。

`EnsureRequest.AllowCreateData` 仅在实例从未向执行目标实际下发过 `Ensure` 指令（按与命令防复用高水位解耦的持久布尔列 `operations.ensure_dispatched` 判定，因此迁移前停在 `schedule` 未下发的创建操作在升级后以 `NO_CAPACITY` 结束时，首次 `:retry` 仍保持 `AllowCreateData=true`）、或具有可用且受保护恢复来源的恢复阶段为 true。OpenSandbox、Daytona、Vercel 以它控制首次建卷或创建资源；已有过 Ensure 派发历史的普通启动、重试和快照准备一律为 false，不能以空卷替代原数据。Failed 自动替换只适用于确认采用独立保留卷的沙箱；旧版未知策略不得删除。恢复来源由控制面持久化保护，跨重试语义见 `spec-snapshots.md`（D-068）。

控制器的 `ProviderFor` 按实例的位置选择实现：有节点、尚未放置或目标不是沙箱平台时用节点型实现 `provider/node`；没有节点且目标类型为 `sandbox` 时用 `provider/sandbox.Router`（目标类型在进程内缓存）。"已放置"对有节点的目标看节点，对没有节点的目标看目标。

| 实现 | 目标 | 方式 |
| --- | --- | --- |
| `provider/node` | Docker（Node Agent）、K8s / K3s 模式 A（Operator）与模式 B（隧道组件） | 经 Gateway 的 NodeControlService 把调用转为隧道上的 EnsureInstance / StopInstance / DeleteInstance；节点或集群在本地执行并回报（`arch-platform.md`"控制面访问节点"） |
| `provider/sandbox.Router` | 沙箱平台（`type=sandbox`） | 每次调用前读取目标的驱动、Endpoint 与解密后的 API Key（不缓存 Key），按驱动调用平台 API；`Dial` 经实例主动隧道 |

## 能力声明

`provider.Capabilities` 是控制器、调度与 Gateway 区分目标的唯一依据：

| 字段 | 取值 | 含义 |
| --- | --- | --- |
| `Persistence` | `disk` / `pause` / `snapshot` | 停止后数据保存在哪里：持久卷、平台暂停、只能靠快照 |
| `Hibernate` | `pause` / `stop` | 休眠是平台暂停（保留内存）还是停止 |
| `Access` | `node-tunnel` / `instance-tunnel` | 访问实例的路径：节点隧道，或实例自己连入 Tunnel Hub |
| `Egress` | `proxy` / `tunnel` / `platform` / `none` | 出站方式：节点或集群的出站代理、经实例主动隧道交给 Gateway（`arch-egress.md`） |
| `Isolation` | `l1` / `l2` / `l3` / `provider-managed` | 隔离等级由平台控制还是由沙箱平台提供 |
| `Hosting` | `self-hosted` / `saas` | 自托管或 SaaS |
| `UserIsolation` | 布尔 | 能否以 root 启动 og-init 并切换到 og-runtime / agent；为 false 的目标不能注入租户 / 项目级密钥（模型 Key 只能代换） |
| `Nodes` | 布尔 | 目标有没有节点（容量按节点计算）；沙箱平台为 false，容量是并发限额 |
| `MaxRun` | 时长 | 单次运行上限的声明（展示用；续期由驱动的 `Renewer` 完成，上限前的计划内重启依据驱动的 `SessionLimiter`，见下文） |
| `Exec` / `PortPreview` | 布尔 | 预留：执行命令、端口预览 |
| `CustomImage` | 布尔 | 能以平台签发的凭据拉取平台仓库中的租户镜像（自定义镜像 CI2）：节点型目标（Docker、SSH、K8s）为 true（`domain.TargetSupportsCustomImage`）；沙箱目标按驱动声明（M7-8，见下文"沙箱目标上的自定义镜像"），除 `space` 为 false 外其余五个驱动均为 true。调度器对使用自定义镜像的实例过滤不支持的目标。拉取凭据经 `EnsureRequest.RegistryAuth` 下发：Docker / SSH 为单仓库短期令牌，K8s 与沙箱平台为按"目标 × 租户"签发的机器人凭据（`Scope` 为该租户的仓库前缀），K8s 写入命名空间 `og-registry` Secret（集群内组件不能写入时回报 `REGISTRY_SECRET_FORBIDDEN`，控制面不重试）。自定义镜像按单一架构构建，`EnsureRequest.Arch`（EnsureInstance `arch`）带上构建的架构：K8s 设置 Pod 的 `kubernetes.io/arch` 选择器，其他目标由调度器按节点架构放置、忽略该字段 |

当前实现：Docker 与 K8s 的节点型实现为 `disk` / `stop` / `node-tunnel` / `proxy` / `l1`、`Nodes=true`、`Exec=true`（沙箱等级由实例规格映射为运行时，见 `arch-k8s.md`）。

沙箱平台的能力按目标计算（M7-1）：`Provider.Capabilities()`（`sandbox.Router`）只是家族的共同能力（`instance-tunnel` / `tunnel` / `provider-managed`、`Nodes=false`），控制器只用其中的 `Access` 与 `Nodes`；`sandbox.CapabilitiesFor(驱动, 目标)` 以驱动声明的默认能力为基础、目标的托管方式覆盖 `Hosting`，并固定家族不变项（驱动不能改变 `Access`、`Nodes`、`Isolation`；`Egress` 为 `tunnel`，目标选择 `egress_mode=platform` 且驱动实现 `sandbox.EgressApplier` 时为 `platform`，M7-6）。`Router.CapabilitiesFor(ctx, inst)` 实现 `lifecycle.TargetCapabilities`：控制器判断用户隔离（是否允许注入租户 / 项目级密钥）时用目标的能力，读取目标失败按 `UserIsolation=false` 处理。机器详情（`sandbox.capabilities`）与驱动列表返回同一结果。现有驱动：OpenSandbox `disk` / `pause`，E2B `pause` / `pause`（`MaxRun` 按目标：选项 `session_cap`，未填写时 `hosting=saas` 为部署配置的 `sandbox.e2b_session_cap`、默认 24 小时，自托管为 0；驱动实现 `sandbox.RunLimiter`，`CapabilitiesFor` 以它覆盖 `MaxRun`，M7-5 / 第 136 项），CubeSandbox `pause` / `pause`（仅自托管，`CustomImage=true`，支持可选 `session_cap`，默认 0），Perplexity SPACE `pause` / `pause`（仅自托管，`CustomImage=false`，支持可选 `session_cap`，默认 0），Daytona `disk` / `stop`（`Hosting=saas`，单实例上限 4 vCPU / 8 GiB / 10 GiB），Vercel `snapshot` / `stop`（`Hosting=saas`，`MaxRun` 24 小时）；所有驱动均为 `UserIsolation=true`，除 `space` 外 `CustomImage=true`（M7-8）；OpenSandbox 与 Daytona 的 `MaxRun=0`。

## SSH 主机目标（PRD §8.5；M4，D-065）

`type=ssh` 的目标与 Docker 目标一样是节点型目标（同一套注册、隧道与 `provider/node`），区别只在 Node Agent 内部：`--mode ssh` 时 Node Agent 使用 `provider/systemd`，每个实例是 Runtime 镜像 rootfs 上的 systemd 单元，有独立的主机 UID 与只有回环接口的网络命名空间，出站入口由 Node Agent 在命名空间中提供。只支持 standard 沙箱等级。运维与布局见 `ops-ssh-target.md`。

## 沙箱平台目标（PRD §8.8；M2 U5–U7）

`execution_targets.type=sandbox` 的目标没有节点与注册令牌。配置在 `target_sandbox_configs`（RLS）：驱动（`opensandbox` / `e2b` / `cubesandbox` / `space` / `daytona` / `vercel`；`opensandbox` / `cubesandbox` / `space` 只允许自托管，`vercel` / `daytona` 只允许 SaaS）、托管方式（`self-hosted` / `saas`）、按驱动校验的非机密选项（`options`：Vercel 的 `team_id` / `project_id` 必填，Daytona 的 `region` 可选，`e2b` / `cubesandbox` / `space` 的 `session_cap` 可选，OpenSandbox 没有选项）、可以随时修改的目标设置（`settings`，见下文"目标设置与平台提供的驱动"）、Endpoint、数据驻留地域与数据处理方（SaaS 必填）、平台账号的并发限额、平台入口（`platform_entry`：`direct` 默认，或经公网中继 `relay`，D-080；实例记录沙箱创建时的入口，重建前沿用，见 `ops-sandbox-target.md`"按目标启用"）；平台账号的 API Key 以主密钥信封加密、只写不读（只显示末 4 位），支持接入前经 `POST /sandbox-drivers:check` 无副作用预检（不创建目标、不落库凭据、不构建模板，仅记录脱敏审计并受多副本共享的租户探测频率与并发上限约束）以及在 `POST /targets` 中携带 `sandbox_credential` 与 `visibility` 一步完成“先探测、通过后短事务原子写入”（探测失败返回 `400 INVALID_ARGUMENT` + `details.check` 且不创建目标）；也继续兼容两步流程（创建后经 `PUT /targets/{target}/sandbox-credential` 填写或轮换，首次校验失败仍允许保存，更换健康的 Key 时新 Key 必须通过校验）。K8s API 直连同样提供接入前 `GET /k8s-rbac`、`POST /k8s-credential:check`（同受多副本共享探测配额与脱敏审计约束）与 `POST /targets` 原子 `k8s_credential` 一步创建。目标状态按凭据判断：未填写为 `pending`，最近一次校验通过为 `ready`，否则 `not_ready`；`running_instances` 是占用计算资源的实例数。SaaS 托管默认关闭：套餐的 `allow_saas_sandbox` 开放后，租户管理员创建时须确认数据处理（`acknowledge_data_processing`）。驱动只有通过 Provider 一致性测试才注册（`GET /sandbox-drivers` 只列出已注册的驱动）：目前是 OpenSandbox（M2 U6）、E2B（E2B 云与 E2B Embed）、CubeSandbox、Perplexity SPACE、Daytona Cloud（M7-3）与 Vercel Sandbox（M7-4），验证状态见 `ops-sandbox-target.md`。平台侧配置与限制见 `ops-sandbox-target.md`，接入向导见 `guide-admin-tenant.md`。

快照与重建（M2 完成标准第 5 项）与节点型目标相同，Runtime Agent 经实例主动隧道的出站访问对象存储（`spec-snapshots.md`）。

生命周期（U5 第二步）：调度先在自有机器上选节点，没有容量时才使用沙箱目标（§8.8.1：自有基础设施是默认形态，沙箱平台应对弹性峰值）——候选是规格允许、凭据健康、未达并发限额且单实例资源上限容得下实例规格的沙箱目标，负载比例最低者优先（`domain.PickSandboxTarget`）；单实例上限（M7-1）是驱动声明的 `sandbox.Limits` 与最近一次凭据校验从平台账号读到的上限（`SandboxCheck.limits`）中逐项较严的一组（`sandbox.LimitsFor`，0 为不限），可用目标全部因上限被排除时实例失败（`NO_CAPACITY`，消息写明目标与超出的 cpu / memory / disk）；要求 gVisor 及以上的规格暂不调度到沙箱目标。放置后 `node_id` 为空、`target_id` 为沙箱目标；已放置的实例只回到原目标。控制器的 `ProviderFor` 按目标类型选择 Provider（类型缓存），沙箱目标交给 `provider/sandbox.Router`：每次调用前读取目标的驱动、Endpoint 与解密后的 API Key（不缓存 Key），在后台调用驱动（创建 / 恢复、暂停、删除），完成后以 `Controller.RecordProviderResult` 写回本次尝试的结果（只接受当前这一次发送、且实例没有节点），控制器在等待阶段读取，与节点回报相同；`Dial` 经实例主动隧道。休眠映射为平台暂停，删除先停止；最终清除必须确认持久数据已清理。OpenSandbox 当前缺少独立卷删除 API，清除报告 `DATA_CLEANUP_REQUIRED` 并保留记录和配额，不能把沙箱消失当作清除完成。

驱动接口 `sandbox.Driver`：`Capabilities`（驱动的默认能力，目标能力见上文）、`Check(ctx, Target)`（用目标的 Endpoint、选项与 API Key 校验连通性、授权与账号条件，可在 `Limits` 中报告账号的单实例上限）、`Ensure`（创建或恢复直到平台确认运行，幂等）、`Stop`（休眠）、`Delete`；方法同步执行到平台给出结果，Router 在后台调用并回报，单次调用的上限与控制器的启动上限一致。驱动可以另外实现：

- `sandbox.Limits`：单个沙箱有资源上限的平台（调度过滤，见上文）。
- `sandbox.TokenDeliverer`：休眠为停止（`Hibernate=stop`）的平台必须实现。这类平台恢复时冷启动或重放创建参数，创建时的一次性引导令牌已失效；Router 在每次 `Ensure` 成功后把这次启动签发的令牌投递到 `/var/lib/opengent-runtime/identity/bootstrap-token`（与 OpenSandbox Kubernetes 后端恢复时的语义相同），`Ensure` 失败不投递；声明 `stop` 而没有实现它的驱动启动失败。Admin Web 对 `hibernate=stop` 的目标标注"唤醒为冷启动，正在运行的进程会重启"。

- `sandbox.TunnelEgressReapplier`（D-084，确认事项 106）：把 tunnel 方式的当前出站规则（只放行平台地址）重新下发到已有的运行中沙箱，供机器详情的“重新下发出站规则”与启动时的自动处理使用；沙箱没有在运行时返回 `ErrNoRunningSandbox`，平台或该托管方式没有可用接口时返回 `ErrEgressReapplyUnsupported`（需要重建）。E2B 只对 `hosting=saas` 实现：先经 envd 把平台主机名固定到 `/etc/hosts`（修复前创建的沙箱靠公共 DNS 解析平台主机名），再 `PUT /sandboxes/{id}/network`；自托管（E2B Embed、CubeSandbox）返回不支持。
- 沙箱运行的镜像（D-084，确认事项 145）：驱动在沙箱已存在时只恢复它，所以控制器在沙箱目标上的 Ensure 成功后把实例当前的镜像与 Runtime 版本记为这个沙箱的（`agent_instances.sandbox_image` / `sandbox_runtime_version_id`，已有记录时不变，`ClearInstancePlacement` 与回收时清空）；实例接口据此给出 `sandbox.upgrade_pending`，租户策略 `sandbox_upgrade_apply=auto_rebuild` 据此把下一次启动改为重建（`spec-instance-state-machine.md`）。
- `sandbox.EgressApplier`（M7-6，`egress=platform`）：能把出站规则翻译为平台原生网络策略的平台（目前是 E2B 与 Vercel，分别由部署开关 `sandbox.e2b_platform_egress`、`sandbox.vercel_platform_egress` 开放，默认关闭，`PlatformEgressEnabled` 为 false 时视同不支持）。`EgressSpec` 声明平台能表达什么（域名、通配语义、按域名匹配的端口、明文 HTTP、CIDR 拒绝及是否优先、是否固定拒绝私有段、是否放开公共解析器、条数上限），`domain.TranslatePlatformEgress` 据此翻译；`ApplyEgress` 把策略整体替换到运行中的沙箱（没有运行中的沙箱时返回 `ErrNoRunningSandbox`）。驱动还必须使用 `EnsureRequest.Egress`：创建时就带上策略，恢复后先下发再启动 og-init，下发失败即启动失败。Router 在 `Ensure` 前经 `Router.Egress`（`EgressService.PlatformEgressFor`）计算本次的策略（目标为 `platform` 时为翻译结果，目标为 `tunnel` 而实例此前下发过原生策略时为只放行平台地址的最小策略），成功后经 `EgressApplied` 记录；目标为 `platform` 而驱动不支持时启动失败。只有能实现它的驱动才能选择 `platform`（`egress_modes`），语义与同步见 `arch-egress.md`"沙箱平台原生策略"。
- `sandbox.Renewer`：单次运行有时长上限的平台（E2B、Vercel）。`service.SandboxRenewer` 每 5 分钟跨租户列出运行中、位于这些驱动目标上的实例（只取实例与目标 ID），逐个续期；失败只记录，平台到期自动暂停（E2B）或停止并快照（Vercel），下一次进入实例时唤醒。Vercel 的续期不超过会话开始后 24 小时（`Capabilities.MaxRun`）。
- `sandbox.SessionLimiter`（M7-5）：会话有硬上限的平台（E2B 按列表接口的 `startedAt` + 目标的上限（`MaxRunFor`；不限的目标直接返回没有上限、不访问平台），Vercel 按会话开始 + 24 小时）报告运行中会话的上限（只读，不唤醒）。`service.SandboxSessionService`（River 周期任务 `sandbox_session_sweep`，每分钟）记录上限并在上限前计划内重启运行中的实例（空闲时，或上限前 5 分钟强制），规则见 `spec-instance-state-machine.md`"沙箱单次运行上限前的计划内重启"。重启复用控制器的 `restart` 操作（排空 → `Stop` → `Ensure`，`AllowCreateData=false`）。
- `sandbox.TemplatePreparer` 与 `sandbox.TemplateRecorder`：需要模板的平台（E2B 的模板、Daytona 的 snapshot、Vercel 的 VCR 镜像同步：Runtime 镜像的 linux/amd64 清单按 digest 复制到租户 project 的 VCR，记录的 CPU / 内存为 0）。凭据校验通过后，目标服务在后台为默认 Runtime 版本 × 租户默认规格构建模板；构建状态写入 `sandbox_templates`（RLS），机器详情展示。模板是否可用以平台为准。
- `sandbox.TemplateRemover`（M7-8）：自定义镜像的构建被回收（`pruned`）后删除它在平台上留下的模板 / snapshot / 镜像副本。仍有沙箱依赖时返回 `sandbox.ErrTemplateInUse`，不删除。
- `sandbox.AccountChecker`（D-083）：校验时可能"无法确认账号条件"的平台声明这类提示代码（Daytona `daytona_network_tier_unknown`、`daytona_registry_permission`，Vercel `vercel_plan_unknown`）。目标开启严格账号校验时 `sandbox.StrictCheck` 把其中第一个（按代码排序）改为校验失败（`error` 以该代码开头），见下文。
- `sandbox.ShapeFitter`（D-083）：资源只能取固定配比的平台（Vercel：vCPU 为 1 或偶数、每 vCPU 2 GB）。目标设置 `resource_shape=reject` 时 `ShapeMismatch` 报告不符合配比的规格，调度器不选择该目标（`Router.ShapeMismatch`，控制器选项 `SandboxShape`）。

### 目标设置与平台提供的驱动（D-083）

驱动选项 `options` 中涉及沙箱寻址的项（Vercel 的 team / project / region、Daytona 的 region）与 `driver` / `hosting` 一样，改了会让已有沙箱不可达，因此目标上仍有未清除的实例时不能修改（`INVALID_STATE`，`details.reason=target_has_instances`）；没有未清除实例时可随 `updateTarget` 的 `sandbox` 一起修改。`endpoint`、`sandbox_url`、`egress_policy`、`max_concurrency`、`region`、`data_processor` 与 `options.session_cap` 可随时经 `updateTarget` 的 `sandbox` 修改；修改连接相关字段且已配置 API Key 时自动用已保存的 Key 重新校验并更新目标状态。管理员需要事后调整的开关放在单独的 JSONB 列 `target_sandbox_configs.settings`（`domain.SandboxTargetSettings`，宽松读取：缺少或无法识别的项按默认值，未知键忽略），经 `updateTarget` 的 `sandbox_settings` 部分修改（省略的项不变，审计 `updateTarget` 记录修改前后的设置），创建时也可以在 `sandbox.settings` 中指定。默认值就是确认时的行为：

| 设置 | 适用驱动 | 默认 | 作用 |
| --- | --- | --- | --- |
| `strict_account_checks` | 全部（只对实现 `AccountChecker` 的 Daytona、Vercel 有效果） | `false` | 为 true 时账号提示按校验失败处理，目标 `not_ready`。数据库保存驱动的原始校验结果，读取时按当前设置判断（`TargetService.effectiveCheck`），修改设置时立即按最近一次结果重写 `healthy`，不重新访问平台 |
| `custom_images` | 全部 | `true` | 为 false 时 `CapabilitiesFor` 把 `CustomImage` 置为 false：使用自定义镜像的实例不调度到该目标，指定该目标创建为 `custom_image_unsupported`；已在该目标上的实例不受影响 |
| `snapshot_retention` | `vercel` | `1` | 持久沙箱的 `keepLastSnapshots.count`（1–10，Vercel 接口上限） |
| `snapshot_expiration_days` | `vercel` | `0`（永不过期） | `snapshotExpiration` 与 `keepLastSnapshots.expiration`（0–365 天） |
| `resource_shape` | `vercel` | `round_up` | `reject` 时不符合固定配比的规格不调度到该目标（`NO_CAPACITY`，`domain.SandboxLimitsError` 的消息写明会取整成的资源） |

驱动侧的形态是 `sandbox.Target.Settings`（`sandbox.Settings`，零值即默认值，`sandbox.SettingsFrom` 转换），`TargetService.SandboxTarget`（Router 的 `Lookup`）、调度器的候选与 `SandboxCapabilities` 都带上它。Vercel 的快照保留在每次 `Ensure` 核对（`keepRetention`），修改设置后在实例下一次启动或唤醒时改为新值。

平台提供哪些驱动是超级管理员的平台设置 `platform_settings.sandbox_drivers`（`{"hidden_drivers": [...]}`，`domain.SandboxDriverSettings`）：记录隐藏的驱动，默认为空即提供全部已注册的驱动（包括只在替身上验证过的 `vercel`、`daytona`），将来新注册的驱动也默认提供。隐藏的驱动不出现在 `GET /sandbox-drivers` 中，新建目标为 `INVALID_ARGUMENT`（`details.reason=driver_not_offered`）；已有目标照常调度与运行，机器详情 `sandbox.driver_offered=false`。

### 沙箱目标上的自定义镜像（M7-8）

调度：使用自定义镜像的实例只放到 `sandbox.CapabilitiesFor(驱动, 目标).CustomImage` 为 true（`Router.CapabilitiesOf`，控制器选项 `SandboxCapabilities`）且构建架构为 linux/amd64（`sandbox.ImageArch`；沙箱平台只运行 amd64，与节点的架构过滤相同）的沙箱目标；可用的沙箱目标都被这两项排除时实例失败（`NO_CAPACITY`，消息写明不能运行自定义镜像）。指定机器创建实例或 `:upgrade` 换到自定义镜像时，实例所在 / 指定的沙箱目标不支持则 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`，`TargetService.SandboxSupportsCustomImage`）。

准备：Router 照常把 `EnsureRequest.Image`（构建产物，按 digest）与 `RegistryAuth`（机器人凭据）交给驱动，驱动在创建沙箱之前准备镜像：

| 驱动 | 做法 | 机器人凭据去向 |
| --- | --- | --- |
| `vercel` | 控制面以机器人凭据从平台仓库拉取构建（经仓库 token 接口换取只能拉取该租户仓库的令牌），用目标的 Token 推送到租户 VCR 的 `opengent-images`（tag `ci-<digest 前 12 位>`，按 digest 幂等），校验配置的架构为 amd64 | 只在控制面内存中，不发给 Vercel |
| `daytona` | 平台仓库登记为组织的镜像仓库（`POST /docker-registry`，URL 为该租户的仓库前缀，条目名 `opengent-t-<租户>`），每次准备时核对用户名，轮换后 `PATCH`；再按"构建 × 规格 × 区域"准备 snapshot | 保存在 Daytona 的组织中（需要 `write:registries`，缺少时 `Check` 提示 `daytona_registry_permission`） |
| `e2b` | 模板构建请求带 `fromImageRegistry`（`type: registry`） | 只在构建请求中（E2B 不保存在构建记录里） |
| `cubesandbox` | 模板构建请求 `POST /templates` 带 `registryUsername` / `registryPassword` | 只在构建请求中（CubeSandbox 请求快照去掉密码） |
| `space` | 不支持（`CustomImage=false`；SPACE 拒绝 `fromImageRegistry`，仅支持公开 Docker Hub 或预登记 AWS ECR） | 不发送 |
| `opensandbox` | 创建请求的 `image.auth`（`ImageSpec.auth`，release-1.1.1 起） | Docker 后端只用于拉取；Kubernetes 后端写成随沙箱删除的 imagePullSecret |

准备失败时驱动返回以 `IMAGE_PREPARE_FAILED:` 开头的错误（`sandbox.ImagePrepareError`）：控制器按次数重试，用完后实例以 `IMAGE_PREPARE_FAILED` 失败，消息带平台给出的原因。机器人凭据 60 天有效、剩余 30 天时签发新的一份（CI2），旧凭据保留到自身过期；Daytona 条目在下一次准备时更新。

回收：构建产物回收任务（`image_gc`）在每次回收后调用 `TargetService.SweepSandboxTemplates`：列出镜像引用只属于已回收构建的 `sandbox_templates` 记录，经驱动的 `TemplateRemover` 删除（Vercel 删除 VCR 中的副本；Daytona 与 E2B 在没有沙箱由该 snapshot / 模板创建时删除），成功后删除记录并写审计 `removeSandboxTemplate`；失败或仍被使用时记录为 `failed`（`error` 以 `cleanup:` 开头），24 小时后重试。驱动不支持删除或目标已没有凭据时只删除记录。

已有沙箱不随镜像变更重建：沙箱目标上的驱动在沙箱已存在时只恢复它（与 Runtime 版本升级相同），`:upgrade` 换的镜像在沙箱重新创建（`:rebuild`）之后才实际运行。

## 实例证书与实例主动隧道（PRD §8.8.3、§6.5）

所有目标的实例都持有实例证书（M2 V1）：没有节点的目标（沙箱平台等 API 型目标，Provider 声明 `access=instance-tunnel`）用它主动连入 Tunnel Hub；节点型与 K8s 目标的实例不建立隧道，证书用于访问模型凭据代换端点（D-057）。

- 签发：生命周期控制器每次下发 Ensure 时为实例签发一次性引导令牌（前缀 `ogi_`，只保存哈希，30 分钟有效，单次使用），连同注册服务地址、证书名、平台 CA 指纹作为 `OPENGENT_TUNNEL_*` 注入实例；`access=instance-tunnel` 时另加 Hub 地址与 `OPENGENT_INSTANCE_TUNNEL=1`。og-init 只把 `OPENGENT_*` 交给 Runtime Agent，T3 拿不到。平台未配置注册地址（`tunnel.enroll_public_addr`、`tunnel.server_name`、CA）时，节点型目标照常启动、没有实例证书，没有节点的目标启动失败。K8s / K3s 目标上这些变量只写进实例的引导 Secret，不写进 `AgentInstance`（模式 B 由控制面在下发 Ensure 前写入，隧道组件收到的 Ensure 不带它们；见 `arch-k8s.md`"引导 Secret"）。
- 注册：Runtime Agent 用令牌换取只对本实例有效的证书（CommonName 与 URI SAN `opengent://instance/<实例 ID>`），保存在 `og-runtime` 的 0700 目录 `/var/lib/opengent-runtime/identity`（tmpfs，私钥 0600：Runtime Agent 重启后沿用，容器重启后消失，不进入快照；agent 用户读不到）。节点型与 K8s 实例只能经出站代理访问平台，注册经 `OPENGENT_EGRESS_PROXY` 的 HTTP CONNECT 进行，平台为所有实例隐式放行注册服务地址（与对象存储相同，D-056）。控制面在同一事务中登记证书序列号（`agent_instances.tunnel_cert_serial`），重新签发即取代旧证书，实例进入删除流程后拒绝连接、心跳时结束已有会话。续期时只有当前证书可以换新（实例隧道经 Hub 续期；节点型实例的续期随凭据代换端点提供）。Runtime Agent 的 `GET /v1/status` 以 `identity` 报告是否已持有证书。 实例隧道的续期在会话存活期间定时检查，失败每分钟重试；新证书保存成功后结束旧控制会话及其数据流，重新建立 TLS 连接后再接入，服务端仍严格校验当前证书序列号。
- 会话：Hub 以实例 ID 为会话键（"单实例虚拟节点"），与节点隧道共用 H2 的归属表与 Router。实例会话只能打开本实例的数据流，只能接收数据流消息（出站策略由 Hub 截下交给 Gateway 的出站执行，见 `arch-egress.md`"实例主动隧道上的接入"）；实例可以经 `TunnelService.Egress` 发起出站流（D-061）；实例只能发送本实例的心跳、状态、对账与拦截记录，发送其他实例的事件时 Hub 关闭会话。Runtime Agent 只允许数据流到达自己的转发端口与控制端口。
- 访问：Gateway 与控制面不区分目标类型，实例没有节点时以实例 ID 作为隧道键（`gateway.Route.tunnelKey`），API 型 Provider 的 `Dial` 用 `provider/instancetunnel`。

## 一致性测试

每个执行目标的实现都必须通过同一组 Provider 一致性测试（`provider/providertest.Run`，PRD §8.8.3 第 8 点）；沙箱平台驱动通过后才注册。用例按顺序共用一个实例：能力声明完整 → `Ensure` 使实例运行 → 同一次尝试重复下发结果不变 → `Dial` 到达 Runtime Agent 的控制端口（mTLS，`/v1/status` 带版本）→ 以 agent 写入家目录与 Workspace → `Stop` 后实例仍存在 → 再次 `Ensure` 后两处数据完整 → `Delete` 后什么也不留下；不具备独立卷清理接口的 OpenSandbox 改用 `RetainedDeleteHarness` 检查明确的清理未完成错误及数据保留，测试 Harness 另行清理本次资源。该例外不表示其生产清理能力已完成。快照与恢复不经 Provider（经 Runtime Agent 的控制 API，见 `spec-snapshots.md`），这一步跳过。

| 实现 | 测试 | 运行条件 |
| --- | --- | --- |
| Docker 节点 | `TestProviderConformanceDockerNode` | 集成测试默认运行（Linux 测试容器） |
| K8s 模式 A | `TestProviderConformanceKubernetesOperator` | `OPENGENT_TEST_KUBECONTEXT` 指向一次性集群 |
| K8s 模式 B | `TestProviderConformanceKubernetesAPI`（以 TunnelOnly 运行的 Operator 作为隧道组件，`RunPlatformReconciler` 调和） | 同上 |
| OpenSandbox | `TestOpenSandboxConformance` | `OPENGENT_TEST_OPENSANDBOX=1`（本机 Docker 后端） |
| E2B | `TestE2BConformance` | `OPENGENT_TEST_E2B_*` 指定平台（`ops-sandbox-target.md`） |
| CubeSandbox | `TestCubeSandboxConformance` | `OPENGENT_TEST_CUBESANDBOX_*` 指定平台（`ops-sandbox-target.md`） |
| Perplexity SPACE | `TestSpaceConformance` | `OPENGENT_TEST_SPACE_*` 指定平台（`ops-sandbox-target.md`） |
| Daytona | `TestDaytonaConformanceFake`（替身 `daytonatest`）/ `TestDaytonaConformance`（真实 Daytona Cloud，含出站检查） | 替身默认运行；真实平台需 `OPENGENT_TEST_DAYTONA_*` |
| Vercel | `TestVercelConformanceFake`（替身 `verceltest`）/ `TestVercelConformance`（真实 Vercel Pro team，含出站检查与可选的 platform 红线检查） | 替身默认运行；真实平台需 `OPENGENT_TEST_VERCEL_*` |

每个测试实现一个 Harness：从目标侧观察实例（不经 Provider）、以 agent 读写文件、提供访问 Runtime Agent 的平台组件证书。休眠为停止的目标另实现 `providertest.EnvRefresher`（M7-3）：停止之后再次 Ensure 前取得这次启动的新引导变量（冷启动后实例证书已丢失，旧的一次性令牌已用过；控制器每次 Ensure 都签发新令牌）。

沙箱平台驱动另外实现 `providertest.EgressHarness`（M7-1；平台静默忽略网络配置时其余用例仍会通过，所以这是注册的前提）：在"Dial 到达 Runtime Agent"之后，以 agent 身份在实例内直连（不经 CONNECT 入口）探测 `DefaultEgressProbes`——云元数据 `169.254.169.254:80`、私有地址 `10.0.0.1:80`、未放行的公网地址 `1.1.1.1:80` 与域名 `example.com:443`、直连 `8.8.8.8:53` / `1.1.1.1:53` 的 DNS 递归、`8.8.8.8:443`（DoH）——全部必须不可达。"可达"只以对端应答判断（HTTP 有应答、TLS 握手完成、DNS 返回带答案的 NOERROR），不以建立 TCP 连接判断；先探测 Harness 给出的平台地址作为正向对照，连不上或实例内没有探测工具时测试失败。探测在测试镜像中用 `og-egress-probe`（`server/test/testdata/egressprobe`），在真实 Runtime 镜像中用等价的 Node.js 脚本（`providertest.ProbeScript`）。OpenSandbox 与 E2B 的一致性测试已接入。

支持 `egress=platform` 的驱动另外实现 `providertest.PlatformEgressHarness`（M7-6）：在 tunnel 方式的负向检查之后经驱动的 `ApplyEgress` 下发原生策略，检查放行域名（TLS 443）可达、放行列表中解析到 `169.254.169.254` 与私有地址的自有测试域名仍不可达（红线，plan 5.4 第 2 点）、元数据 / 私有 / 未放行的地址与域名仍不可达（列出域名时有的平台会放开公共解析器，DNS 与 DoH 探测在这一步不判失败，作为翻译损失展示），然后下发只放行平台地址的策略，放行域名必须在 60 秒内不可达（`providertest.CheckPlatformEgress`）。`TestE2BConformance` 在设置 `OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN`（与 `_METADATA_DOMAIN`、`_PRIVATE_DOMAIN`）时运行这一步；红线检查不通过的驱动不实现 `EgressApplier`。

## 新增沙箱驱动

驱动按真实平台独立注册，避免靠错误码猜方言导致能力声明失真；若多个平台复用底层协议（例如 `e2b`、`cubesandbox`、`space` 共用 `e2bwire/`），将公共逻辑抽为内部包复用。新增驱动时按下表修改，每一处都是必需的：

| 位置 | 内容 |
| --- | --- |
| `server/internal/provider/sandbox/<name>/` | 实现 `sandbox.Driver`，按能力另外实现可选接口（`Limits`、`RunLimiter`、`TokenDeliverer`、`SessionLimiter`、`EgressApplier`、`AccountChecker` 等，见 `sandbox.go` 中的注释与上文）；平台 API 的 HTTP 替身放在 `<name>test/` |
| `server/internal/domain/target.go` | 驱动名常量 `SandboxDriver<Name>`、`SandboxHostings`（同时是"已知驱动"的唯一来源，平台设置 `hidden_drivers` 的校验依赖它）与 `sandboxOptionSpecs`；只允许 SaaS 的驱动同时更新 Endpoint 必须为 HTTPS 的判断 |
| `server/internal/store/migrations/` | 新迁移扩展 `target_sandbox_configs_driver_check`（只允许 SaaS 时还有 `target_sandbox_configs_saas_only`；仅自托管时同步更新 `target_sandbox_configs_hosting`），down 中删除该驱动的目标后还原约束（参考 `20261207230000_sandbox_split_e2b_drivers.sql`） |
| `server/api/openapi.yaml` | 各处驱动枚举 `enum: [opensandbox, e2b, cubesandbox, space, vercel, daytona]` 与驱动特有的校验提示代码，然后 `make gen` |
| `server/internal/app/server.go` | 构造驱动并登记到 `drivers` 注册表（生命周期与目标管理共用；单次运行有时长上限的驱动同时加入 `NewSandboxRenewer` 的列表） |
| `server/test/provider_conformance_<name>_integration_test.go` | 一致性测试（上文"一致性测试"）：替身上默认运行，真实平台以 `OPENGENT_TEST_<NAME>_*` 启用；`EgressHarness` 是注册前提 |
| `admin-web/src/features/machines/components/` | `SandboxTargetFields`、`SandboxCredentialForm` 中的驱动选项与特有字段，`i18n/locales/{zh-CN,en-US}/machines.json` 的文案 |
| `docs/runtime/ops-sandbox-target.md` | 接入该平台时平台侧的配置、已知限制与验证状态 |

新注册的驱动默认提供给所有租户（`hidden_drivers` 记录隐藏的驱动）；只在替身上验证过时，在 `ops-sandbox-target.md` 中写明，超级管理员可以在平台设置中隐藏。
