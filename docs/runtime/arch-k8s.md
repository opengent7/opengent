# K8s / K3s 执行目标

> 状态：有效
> 最后核对：2026-12-16（补充控制面热点优化、ValidatingAdmissionPolicy 准入护栏、L1 User Namespaces 与 `ephemeral` 轻量裸 Pod 路径）
> 关联代码：`server/internal/provider/k8s/`、`server/internal/operator/`、`server/cmd/operator/`、`server/internal/service/`、`deploy/helm/opengent-operator/`、`deploy/k8s/admission-policies.yaml`、`deploy/k8s/admission-policies.static.yaml`

需求来源：PRD §8.3；决策 D-051（Operator 接入）、D-060（API 直连）。集群侧的配置（RBAC、gVisor）与排障见 `ops-k8s-target.md`，接入步骤见 `guide-admin-tenant.md`，出站见 `arch-egress.md`"K8s / K3s 集群上的接入"，Provider 的统一语义见 `arch-provider.md`。

## 两种接入方式

| | 模式 A：Operator（`access_mode=agent`） | 模式 B：API 直连（`access_mode=api`） |
| --- | --- | --- |
| 谁调和 | 集群内的 Operator（`cmd/operator`，Lease 选主） | 控制面的 `K8sAPIRunner`，每个集群一个 controller-runtime manager |
| 平台怎么连到集群 | Operator 主动连入 Tunnel Hub（出站） | 控制面用租户提交的 kubeconfig / 令牌访问 API Server；数据流仍经集群内的隧道组件 |
| 安装 | 管理员执行 `helm upgrade --install`（Chart `deploy/helm/opengent-operator`） | 管理员执行平台生成的 RBAC 清单，平台部署隧道组件与出站代理 |
| 凭据 | 注册令牌换取的节点证书（Secret `opengent-operator-identity`） | 信封加密保存的集群凭据，定期校验健康 |

两种方式在平台中都表现为"一个节点 = 一个集群"：指令、结果、对账、心跳、数据流与出站策略的协议相同，调和逻辑是同一个 `provider/k8s.Reconciler`。同一个集群只能用一种方式接入（两者都在 `opengent-system` 部署组件并调和同一类资源）。

## 资源映射

实例在租户 + 项目命名空间 `og-<租户 ULID>-<项目 ULID>` 中（Pod Security `baseline`：og-init 需要 SETUID / SETGID），资源名为 `ins-<实例 ULID>`，标签 `opengent.io/instance-id`、`opengent.io/tenant-id`、`opengent.io/project-id` 与 `app.kubernetes.io/managed-by=opengent`：

| 资源 | 名称 | 内容 |
| --- | --- | --- |
| `AgentInstance`（CRD `opengent.io/v1alpha1`） | `ins-<ULID>` | 期望状态（是否运行）、尝试编号、镜像、资源、RuntimeClass、引导 Secret 的名称（`spec.bootstrapSecretName`，不含引导变量本身）、出站代理地址、`spec.ephemeral`（D-144 临时轻量模式，创建后不可变）与 `spec.hostUsers`（L1 User Namespaces）；状态回写阶段与结果 |
| Secret | `ins-<ULID>-bootstrap` | 引导变量（平台 CA、实例 ID、实例证书的一次性引导令牌），以 `envFrom` 注入。引导变量只在这里，不写进 `AgentInstance`；写入方与兼容见下文"引导 Secret" |
| Secret（命名空间级） | `og-registry` | 只在实例使用平台仓库中的镜像（自定义镜像）时存在：`kubernetes.io/dockerconfigjson`，按"目标 × 租户"签发的机器人凭据。由集群内组件（模式 A 的 Operator、模式 B 的隧道组件）在 Ensure 时以 server-side apply 写入，`AgentInstance.spec.imagePullSecret` 只带名称，Pod 以 `imagePullSecrets` 引用 |
| PersistentVolumeClaim | `ins-<ULID>-home` | 单个卷（集群默认 StorageClass，ReadWriteOnce，容量为规格磁盘），子路径 `home` 挂到 `/home/agent`、`workspace` 挂到 `/workspace`（`ephemeral=true` 时不创建） |
| Service（Headless） | `ins-<ULID>` | Runtime Agent 的 7443 / 7444；不暴露 T3 端口（`ephemeral=true` 时不创建，Operator 直连 `pod.Status.PodIP`） |
| NetworkPolicy | `ins-<ULID>` / `opengent-ephemeral` | 入站只允许 `opengent-system` 访问 7443 / 7444；出站只允许出站代理（DNS、CONNECT、80 / 443 透明入口）。`ephemeral=true` 时改为命名空间级共享 `opengent-ephemeral`（无单实例 OwnerReference，按 `app.kubernetes.io/component=ephemeral-instance` 选择） |
| StatefulSet / Pod | `ins-<ULID>`（Pod `ins-<ULID>-0`） | `durable` 使用 StatefulSet 副本 1（运行）或 0（停止 / 休眠）；`ephemeral=true` 跳过 StatefulSet，由 `AgentInstance` 直接创建裸 Pod `ins-<ULID>-0`（`/home/agent` 与 `/workspace` 使用两个带 `sizeLimit` 的独立 `emptyDir`，不用 `subPath` 以兼容 Kata `block-plain`，容器同时设置 `ephemeral-storage` requests/limits 为 `1× DiskBytes` 并在 `ResourceQuota` 补齐 `count/pods`，通过 `opengent.io/pod-spec-hash` 与 `opengent.io/pod-attempt-id` 检测模板或尝试代次变化并重建）；容器 `runtime`：只读根文件系统，只加 SETUID / SETGID，`/tmp`、`/run`、`/var/lib/opengent-runtime`、`/run/opengent/secrets` 为内存 emptyDir；DNS 指向出站代理；规格的沙箱等级映射为 RuntimeClass（`gvisor` → handler 为 `runsc` 的 RuntimeClass）；L1（未设 RuntimeClass，仅模式 A）支持通过 `spec.hostUsers: false` 启用 User Namespaces；停止宽限 120 秒 |

停止只把副本数降为 0（`ephemeral=true` 时直接删除裸 Pod，且优先于启动前置资源写入），`durable` 的 PVC 保留；删除时前台级联删除 `AgentInstance`，`WaitGone` 通过直连 API 确认 `AgentInstance`、实例 Pod（及持久路径 PVC）全部消失后才返回成功。`spec.ephemeral` 创建后不可变（CRD 服务端 CEL transition rule + 控制面/Operator 在写引导 Secret 前预检返回 `ErrImmutableField`，严禁 `durable ↔ ephemeral` 互转；旧 CRD 拒绝或裁剪 `spec.ephemeral` 时记录 Warn 并以 `opengent.io/ephemeral-fallback=true` 保持 StatefulSet 布局以便重试）。`spec.hostUsers: false` 为显式安全边界，旧 CRD 拒绝或默认 `fieldValidation=Warn` 静默裁剪时一律 fail-closed（`ErrUserNamespacesUnsupported`），绝不静默退回宿主机用户命名空间。

## 模式 A：Operator

K8s / K3s 目标（`targets.type = kubernetes`）在模式 A 中由 Operator 接入（PRD §8.3.1；D-051）。安装命令是 `helm upgrade --install opengent-operator … --namespace opengent-system`（Chart `deploy/helm/opengent-operator`，令牌经 `--set-file` 从临时文件读取）。

- 身份：选主成功的副本首次启动时用注册令牌注册（与 Node Agent 相同的 CSR 流程），身份、平台 CA、证书与私钥保存在 Secret `opengent-operator-identity` 中，证书轮换后写回；换 Pod 或换主后沿用。只有主副本连接 Tunnel Hub。
- 节点模型：整个集群是一个节点。Hello 上报集群版本、各节点（就绪、架构、内核、可分配资源、标签）、StorageClass 与 RuntimeClass（`ClusterInfo`）；容量为就绪节点可分配 CPU / 内存之和，沙箱运行时为 `runc` 加各 RuntimeClass 的 handler。Operator 同时列出集群中已绑定节点、尚未结束的 Pod，按调度器的口径计算 requests（普通容器之和与 init 容器最大值取大，sidecar init 容器计入，加 Pod overhead）：每个节点的总请求量写入 `ClusterNode.requested`，就绪节点上非实例 Pod 的请求量之和写入 `NodeInfo.external`。控制面把 `external` 计入已分配，并按 `allocatable − requested` 要求至少一个就绪节点能放下规格（`spec-instance-state-machine.md`"调度"）。实例 Pod 不能被调度时，调和器把等待原因写入实际状态（控制面在操作上显示 `UNSCHEDULABLE`），超过 `ScheduleTimeout`（模式 A 为 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT`，模式 B 为 `lifecycle.schedule_timeout`，默认 10 分钟）后把副本数调回 0（保留 PVC）并回报 `UNSCHEDULABLE` 失败。控制面把集群信息保存在 `target_nodes.cluster`（JSONB，限制条目数），节点接口以 `cluster` 字段返回，Admin Web 在机器详情中展示（M2 K5）。心跳的宿主防火墙状态固定为不需要（隔离由 NetworkPolicy 保证）。
- 指令：控制面仍用节点型 Provider 下发 EnsureInstance / StopInstance / DeleteInstance（EnsureInstance 带 `project_id`）。Operator 在租户 + 项目命名空间 `og-<租户>-<项目>` 中写入 `AgentInstance`（期望状态与尝试编号：首次创建使用严格 `Create`，更新已有对象使用带实时 `resourceVersion` 乐观锁的 Merge Patch，显式清除退出期望规格的可选字段并拒绝已过期的旧命令序号），写入 `AgentInstance` 之前先把引导变量写进引导 Secret；调和器（`provider/k8s.Reconciler`，模式 B 共用）渲染并以 server-side apply 应用 PVC、Headless Service、NetworkPolicy 与 StatefulSet，给引导 Secret 补上属主引用（属主均为 `AgentInstance`），并回写阶段：Pod 就绪且来自当前模板版本为 `Running`，副本为 0 且 Pod 已删除为 `Stopped`，镜像拉取失败、配置错误、反复崩溃或无法调度为 `Failed`。Operator 按尝试编号等待阶段后回报结果；停止时按请求的宽限时间删除 Pod（模板宽限为 120 秒），删除用携带已核对 `UID` 与 `resourceVersion` 前置条件的前台级联（拒绝已过期的旧序号），`AgentInstance` 在 StatefulSet、Pod 与 PVC 都删除后消失。同一实例的操作串行执行；重复下发同一实例只会更新同名资源，隧道断开或换主后不会重复创建。
- 对账与数据流：全量对账以 `AgentInstance` 为准（带 `DeletionTimestamp` 的删除中 CR 上报 `deleting` 状态，防止控制面在宽限期内提前判为 `missing` 而触发 D-144 提前提交 `purged`）；OpenStream 由 Operator 直连实例 Pod 的地址与端口（Runtime Agent 的 7443 / 7444），实例 NetworkPolicy 只放行来自 `opengent-system` 的入站。
- 权限：ClusterRole 管理命名空间、`AgentInstance`、StatefulSet、Service、PVC、NetworkPolicy 与 Pod（含 `pods` `create` 供轻量 `ephemeral` 裸 Pod；模式 B 仅写入 `RBACManifest` 不计入健康检查 `RequiredPermissions`，缺失时返回非阻塞告警 `ephemeral_pod_create`，旧清单集群不掉线，隧道组件仍无 `pods` `create`）；Secret 只能创建与 apply（引导 Secret 与 `og-registry`），不能跨命名空间读取或列举；身份 Secret 与 Lease 的读写权限只在 `opengent-system`。只缓存带 `app.kubernetes.io/managed-by=opengent` 标签的 Pod 与 StatefulSet，并在 Operator / 平台调和器 / 构建调和器的 informer 缓存中统一通过 `TransformStripManagedFields` 剥离 `managedFields` 降内存。
- 控制面热点优化：`k8s.Cluster` 维护带身份核验、规范键权威判定与分批 FIFO 淘汰的有界 `(instanceID → Namespace/Name)` 键缓存，使 `FindDirect` / `WaitStopped` / `WaitGone` 走 O(1) 精确 `Get` 而非 250ms 级全集群 `LIST`；`ClusterInfo.podRequests` 按 `status.phase!=Succeeded,status.phase!=Failed` 过滤并按 500 条分页拉取（遇 `410 Gone` 重置累计并重试一次，中途失败绝不上报半截结果，改用最后一次完整快照或首次失败时按保守容量上报）。

## 模式 B：API 直连

模式 B 的集群由控制面调和：`service.K8sAPIRunner` 每 30 秒读取凭据校验通过的 `access_mode=api` 目标，为每个集群运行一个与 Operator 相同 `Reconciler` 的 controller-runtime manager（平台账号，集群内 Lease `opengent-platform-reconciler` 选主），并以 server-side apply 部署 / 升级集群内组件：隧道组件（Deployment `opengent-tunnel`，Operator 以 `OPENGENT_OPERATOR_TUNNEL_ONLY=1` 运行，不调和）与出站代理（DaemonSet + Service `opengent-egress`）。隧道组件未注册时控制面签发注册令牌写入 Secret `opengent-tunnel-registration`，注册后身份保存在 `opengent-tunnel-identity`。隧道组件注册为集群节点，之后的指令、结果、对账、心跳、数据流与出站策略与模式 A 相同。组件的 ServiceAccount 与权限、AgentInstance CRD 由管理员随 RBAC 清单执行（`k8s.RBACManifest`）。隧道组件的 ClusterRole 对 Secret 只有 `resourceNames: [og-registry]` 的 `create` / `patch`：`Cluster.Ensure` 以 server-side apply 写入，PATCH 按名字鉴权，对象不存在时 API Server 再以 create + 名字鉴权，因此 create 也能按名字限定（不带名字的普通 POST 创建不匹配该规则，仍被拒绝）；它不能读取、列举或删除任何实例命名空间的 Secret。实例命名空间按租户 + 项目动态创建，这条规则只能是集群级的。被拒绝时（清单早于该规则）Ensure 返回 `k8s.ErrRegistrySecretForbidden`，不写入 `AgentInstance`，隧道组件回报错误码 `REGISTRY_SECRET_FORBIDDEN`，控制面不重试，以同名原因使操作与实例失败，消息中带有修复方法；标准镜像的实例不写该 Secret，不受影响；组件镜像默认为与平台同版本的公开镜像，可用 `tunnel.k8s_operator_image` / `tunnel.k8s_egress_image` 覆盖。

凭据健康检查（M2 B3）：`K8sAPIRunner` 对 `checked_at` 超过 2 分钟的凭据重新校验（并发最多 8 个集群，每个 30 秒超时），结果写入 `target_k8s_credentials.check_result` 与 `healthy`。`healthy=false` 的集群停止调和、不部署组件，调度查询 `ListSchedulableNodes` 排除它，目标状态由 `domain.APITargetStatus` 从 `ready` 降为 `not_ready`；隧道组件用自己的账号运行，已运行的 Pod 与端口访问不受影响。健康状态翻转时写系统审计 `k8sCredentialHealthChanged` 并给租户管理员发站内信与邮件（`k8s_credential_failed` / `k8s_credential_recovered`）；`RecordTargetK8sCredentialCheck` 在行锁下返回写入前的值，多个控制面副本只有翻转的那一次通知，校验期间凭据被更换时不写入。更换凭据时当前凭据健康而新凭据未通过校验，返回 `INVALID_ARGUMENT`（`details.check`），保留原凭据。

凭据检查还给出不影响健康的告警（`check_result.warnings`，不改变 `healthy` 与目标状态）：
- `custom_image_pull_secret`：平台以 SubjectAccessReview 核对隧道组件（`system:serviceaccount:opengent-system:opengent-tunnel`）能否在任意命名空间 `create` / `patch` Secret `og-registry`。平台账号的 `subjectaccessreviews` `create` 只在清单中、不计入必需权限；清单早于它时 SubjectAccessReview 被拒绝，同样视为缺少权限（新旧清单这两项一起出现）。告警集合变化时写系统审计 `k8sCredentialWarningsChanged`，凭据健康而出现该告警时（含恢复健康后仍存在）给租户管理员发站内信与邮件 `k8s_custom_image_permission_missing`（要求重新执行 RBAC 清单；凭据不健康时只有失效通知，`service.newK8sWarnings`）；通知只在平台开启了自定义镜像构建服务（`image_build.enabled` 且启用平台仓库，`TargetService.SetCustomImagesEnabled`）时发送，未开启时只写审计。判定与健康翻转共用 `RecordTargetK8sCredentialCheck` 在行锁下返回的写入前结果。
- `ephemeral_pod_create`：平台以 SelfSubjectAccessReview 核对平台账号（`opengent-platform`）是否具备集群级 `pods create` 权限（轻量临时实例裸 Pod 所需）；缺失时仅写入告警提示重新执行 RBAC 清单，不影响持久实例与集群就绪状态。

凭据接口（`getTargetK8sCredential` / `setTargetK8sCredential` / `verifyTargetK8sCredential`）的 `check.warnings` 返回 `{code, message, detail?}`：`message` 按 `Accept-Language` 本地化（`i18n` 键 `k8s_warning.<code>`），`detail` 是校验时的英文原文；Admin Web 机器详情的凭据卡片与接入向导显示它。

## 引导 Secret

实例每次启动的引导变量（平台 CA、实例 ID、注册地址，以及换取实例证书的一次性引导令牌，30 分钟有效，见 `arch-provider.md`"证书体系与实例主动隧道"）只写进引导 Secret `ins-<ULID>-bootstrap`，不写进 `AgentInstance`：能读取 `agentinstances`、不能读取 Secret 的集群用户不能在 Pod 启动前（例如拉取镜像期间）抢先兑换令牌。

- 写入方在写入 `AgentInstance` 之前写入 Secret（字段管理者 `opengent-bootstrap`，内容为 `data`，并在 `metadata.annotations["opengent.io/attempt-id"]` 记录本次命令序号：首次创建用 `Create`，已有对象先经空 Merge Patch 探测实时 `resourceVersion` 与序号注解，核对实时 `AgentInstance` 未被同一操作的更高序号或更新操作接管后再以带 `resourceVersion` 乐观锁的 Merge Patch 更新），Pod 创建时读到的就是本次启动的变量：模式 A 是 Operator（`Cluster.Ensure`，Chart 已有集群级 Secret `create` / `patch`）；模式 B 是控制面（`k8s.APIBootstrap` 包装节点型 Provider：客户端通过 `k8s.ClientScheme` 同时注册核心类型与 `v1alpha1`，以平台账号先 apply 命名空间并按尝试序号受保护地写入 Secret，再经隧道下发不带引导变量的 EnsureInstance，令牌不经过隧道组件，隧道组件的 Secret 权限仍只有 `og-registry`）。取不到模式 B 集群的凭据或尝试序号已被取代时 Ensure 直接失败，不下发。
- `AgentInstance.spec.bootstrapSecretName` 只带名称，调和器只接受约定的名字（为空也按约定的名字）：不能借这个字段把同命名空间的其他 Secret（例如 `og-registry`）注入实例。调和器以 merge patch 只改 Secret 的 `ownerReferences`（属主为 `AgentInstance`，随实例级联删除），不读取、不改写内容；Secret 不存在时 Pod 以配置错误失败并回报。
- 兼容一个版本（之后删除兼容代码与已废弃的 `spec.bootstrapEnv`）：
  - **旧资源 / 旧写入方**：`AgentInstance` 仍带 `spec.bootstrapEnv`（升级前写入的资源，或滚动升级期间模式 B 旧控制面副本下发、旧隧道组件写入的资源）时，新调和器先核对实时 `AgentInstance` 未被其他尝试或新操作接管且 `spec.bootstrapEnv` 仍一致，再把它写进引导 Secret 并以带 `resourceVersion` 乐观锁的 merge patch 清除 `spec.bootstrapEnv`，令牌不再留在自定义资源中且滞后调和不会覆盖后续尝试或新操作的凭据。
  - **旧 CRD**：Operator Chart 升级不更新 `crds/`，模式 B 的 CRD 随 RBAC 清单执行。CRD 早于 `bootstrapSecretName` 时，默认字段校验下 API Server 在 `Create` / Merge Patch 时直接裁剪未知的 `spec.bootstrapSecretName` 并接受请求（不会输出拒绝告警日志；开启严格字段校验返回 `unknown field "spec.bootstrapSecretName"` 或 `field not declared in schema` 时 `Cluster.Ensure` 记 Warn 并清空该字段重试），调和器按约定的名字引用 Secret，行为相同；执行新的 `crds/`（或重新执行 RBAC 清单）后保留该字段。
  - **模式 B 的新隧道组件收到旧控制面的引导变量**（滚动升级期间）：它没有写入引导 Secret 的权限，写入被拒绝时记 Warn 并退回旧做法写进 `spec.bootstrapEnv`，由调和器按上一条移入 Secret。
  - **旧调和器遇到新资源**（回滚 Operator，或模式 B 回滚控制面）：旧调和器按空的 `spec.bootstrapEnv` apply 一个没有内容的同名 Secret；它的字段管理者是 `opengent`，不会删除新写入方以 `opengent-bootstrap` 写入的变量，Pod 仍以 `envFrom` 引用同名 Secret，照常启动；之后的启动由旧写入方按旧做法写入。回滚到旧版本期间令牌重新出现在 `AgentInstance` 中。

自定义镜像按单一架构构建：控制面在 EnsureInstance 中带上构建的架构（`arch`，标准镜像为空），`Cluster.Ensure` 把它写成 `AgentInstance.spec.nodeSelector`（`kubernetes.io/arch`），共用的渲染写入 Pod 模板，因此混合架构集群中实例只会调度到与构建相同架构的节点（Operator 上报各就绪节点的去重架构列表与每节点架构，调度器按目标架构匹配就绪成员节点及其剩余容量，见 `ops-image-build.md`）。

## 高可用与安全上下文

- **多副本与 PDB**：Operator Chart 在 `replicas > 1` 时通过 Lease 选主并自动创建 `PodDisruptionBudget`（`minAvailable: 1`），防止节点维护驱逐导致集群隧道中断。
- **Pod 安全上下文**：Operator 与 `opengent-egress` 均以非 root 用户、只读根文件系统（`readOnlyRootFilesystem: true`）、`seccompProfile: RuntimeDefault` 及 `capabilities.drop: [ALL]` 运行（`opengent-egress` 使用无特权端口映射，无需 `CAP_NET_BIND_SERVICE`）。
- **L1 User Namespaces 与准入护栏**：`OPENGENT_OPERATOR_L1_USER_NAMESPACES=1`（仅模式 A，Chart `security.l1UserNamespaces: true`，默认关闭）为 L1（`runc`）实例设置 `hostUsers: false`（K8s v1.36 GA，gVisor / Kata 自动忽略，旧 CRD 下 fail-closed）；另提供三套互不冲突、按需三选一的 `ValidatingAdmissionPolicy` 清单——常规 API 清单 [admission-policies.yaml](../../deploy/k8s/admission-policies.yaml)、KEP-5793 防篡改静态清单 [admission-policies.static.yaml](../../deploy/k8s/admission-policies.static.yaml)（带 `.static.k8s.io` 后缀）及 Chart `admissionPolicies.enabled`——固化 `og-*` 实例命名空间安全红线与标签不可变性，并将 OpenGent 账号写权限死锁在 `og-*` / `opengent-system` / `opengent-builds` 内（详见 [ops-k8s-target.md](ops-k8s-target.md)）。
