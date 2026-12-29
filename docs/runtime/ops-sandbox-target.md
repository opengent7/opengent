# 沙箱平台目标运维

> 状态：有效
> 最后核对：2026-12-29（基线提交 a10786438；同步 D-154 25 个扩展驱动四级准入台账、Track 2A cloudvm BYOC 与 gpucontainer 运维契约）
> 关联代码：`server/internal/provider/sandbox/`、`server/internal/oginit/`、`server/internal/service/`、`server/internal/relay/`、`deploy/relay/`、`admin-web/src/features/machines/`

沙箱平台目标（`type=sandbox`）的管理员开关见下文"管理员开关"。模型、调度与生命周期见 `arch-provider.md`"沙箱平台目标"，出站见 `arch-egress.md`"实例主动隧道上的接入"。本文记录接入各平台时平台侧需要的配置与已知限制。已注册的驱动：`opensandbox`（自托管）、`e2b`（E2B 云与 E2B Embed）、`cubesandbox`（腾讯云 CubeSandbox，自托管）、`space`（Perplexity SPACE，自托管，不支持自定义镜像）、`daytona`（Daytona Cloud，只允许 SaaS，M7-3，见下文"Daytona Cloud"）与 `vercel`（Vercel Sandbox，只允许 SaaS，带 `options`，M7-4，见下文"Vercel Sandbox"）。新增驱动的步骤见 `arch-provider.md`"新增沙箱驱动"。

机器详情显示目标的能力（休眠方式、数据保存方式、单次运行上限）与单实例资源上限。上限是驱动声明与最近一次凭据校验从平台账号读到的上限中较严的一组；实例规格超出所有可用沙箱目标的上限时，实例启动失败（`NO_CAPACITY`，消息写明目标与超出的项），改用更小的规格或其他机器。休眠方式为"停止"的目标唤醒是冷启动，运行中的进程会重启；实例响应以 `sandbox.wake=cold` 告知成员（成员看不到目标时也给出，见 `spec-instance-state-machine.md`"沙箱目标的唤醒方式"）。

沙箱平台在错误应答中回显请求里的凭据时，平台在写入校验结果、操作记录与日志之前把它们替换为 `[redacted]`：全部 **6 个已注册驱动**（`opensandbox`、`e2b`、`cubesandbox`、`space`、`daytona`、`vercel`）的 API 错误都去掉目标的 API Key；后台执行的启动另外去掉这次带给平台的引导令牌与平台仓库的拉取凭据。

> **目录**：[管理员开关（D-083）](#管理员开关d-083) · [自定义镜像（M7-8）](#自定义镜像m7-8) · [OpenSandbox（自托管）](#opensandbox自托管) · [E2B（E2B 云、E2B Embed）](#e2be2b-云e2b-embed) · [Daytona Cloud（SaaS）](#daytona-cloudsaas) · [Vercel Sandbox（SaaS）](#vercel-sandboxsaas) · [计划内重启的部署配置（M7-5）](#计划内重启的部署配置m7-5) · [公网中继 opengent-relay（D-080）](#公网中继-opengent-relayd-080) · [多云与扩展驱动四级准入台账（D-154）](#多云与扩展驱动四级准入台账d-154) · [真实账号验收边界与运维注意](#真实账号验收边界与运维注意)

## 管理员开关（D-083）

默认值都是确认时的行为，升级后不变；修改都写审计。语义与存储见 `arch-provider.md`"目标设置与平台提供的驱动"。

- **平台提供的驱动**（超级管理员，系统设置"沙箱平台驱动"，`PUT /platform/sandbox-driver-settings`）：默认提供全部 **6 个** 已注册驱动。其中 `opensandbox`、`e2b` 与 `daytona` 已在真实平台验收（见文末「真实账号验收记录」），`vercel`、`cubesandbox` 与 `space` 当前仅在替身或拆分前兼容层验证；需要等待真实平台验收的部署可先在平台设置中隐藏对应驱动（`hidden_drivers`）：租户不能再用它们接入新机器（`driver_not_offered`），已接入的目标与实例照常工作，机器详情提示"平台已不再提供这个驱动"。
- **严格账号校验**（租户管理员，机器详情"机器设置"，`settings.strict_account_checks`，默认关闭）：Daytona 读不到组织网络分级（`daytona_network_tier_unknown`）、API Key 缺少 `write:registries`（`daytona_registry_permission`），Vercel 读不到 team 套餐（`vercel_plan_unknown`）默认只提示、目标可用；开启后按校验失败处理，目标 `not_ready`，`check.error` 以该代码开头。开关立即按最近一次校验结果生效，无需重新校验；条件确认后（例如 Daytona 控制台确认 Tier 3、补上权限）重新校验即可恢复。
- **自定义镜像**（`settings.custom_images`，默认开启）：某个平台的私有仓库拉取尚未验证时可以按目标关闭，使用自定义镜像的实例不调度到这里，标准镜像不受影响。
- **Vercel 快照保留**（`settings.snapshot_retention` 1–10，默认 1；`settings.snapshot_expiration_days` 0–365，默认 0 永不过期）：多保留几份快照会增加 Vercel 存储费用；设置过期天数后长期休眠的实例在快照过期后无法唤醒，只能从 OpenGent 快照重建，应同时开启定时快照。修改在实例下一次启动或唤醒时生效。
- **Vercel 资源配比**（`settings.resource_shape`，默认 `round_up`）：见下文"平台侧的行为"的取整规则；改为 `reject` 时不符合配比的规格不调度到该目标（`NO_CAPACITY`，消息写明会取整成的资源），已有实例照常启动。

## 自定义镜像（M7-8）

6 个沙箱驱动中有 **5 个**（`opensandbox`、`e2b`、`cubesandbox`、`daytona`、`vercel`）支持运行租户的自定义镜像（`space` 驱动原生 `CustomImage=false`，不支持私有仓库拉取；各驱动的做法见 `arch-provider.md`"沙箱目标上的自定义镜像"）。使用自定义镜像的实例只调度到支持它、且构建为 linux/amd64 的沙箱目标。部署与接入时注意：

- **平台镜像仓库须对沙箱平台可达**（Vercel 除外：由控制面拉取）：Daytona 的 runner、E2B / CubeSandbox 的模板构建器、OpenSandbox 的 Docker 主机或集群节点直接从平台仓库（`registry.host`）拉取，仓库的 token 接口（`/api/v1/registry/token`）也必须可达。E2B 云与 Daytona 在公网上，需要公网可达的仓库地址与有效证书；控制面拉取（Vercel）时 token 接口应与仓库同一主机（Compose 与 Helm 都经 Gateway 发布 `/v2/` 与 `/api/v1/`），或是公网地址——go-containerregistry 拒绝指向私有地址的其他 realm。
- **凭据**：按"目标 × 租户"签发的机器人凭据（只能换取该租户仓库与平台目录的拉取令牌，60 天有效，剩余 30 天时签发新的一份，旧的保留到过期）。Daytona 把它保存在组织的镜像仓库条目中（`opengent-t-<租户>`，URL 为该租户的仓库前缀；API Key 需要 `write:registries`，缺少时校验提示 `daytona_registry_permission`，使用自定义镜像的实例失败），每次为自定义镜像准备 snapshot 时核对并刷新凭据。名称和完整仓库前缀须同时匹配唯一条目，且条目 ID 有效、唯一。若名称或前缀冲突，先在 Daytona 核对组织内的登记和引用，再重试；E2B / CubeSandbox 只在模板构建请求中带上；OpenSandbox 放在创建请求的 `image.auth`（Kubernetes 后端写成随沙箱删除的 imagePullSecret，Pod 被重新调度到其他节点时用它重新拉取，凭据过期后会失败）；Vercel 的机器人凭据不离开控制面。
- **准备与失败**：Vercel 把构建推送到租户 VCR 的 `opengent-images`（tag `ci-<digest 前 12 位>`）；Daytona 与 E2B 按"构建 × 规格（× 区域）"各准备一个 snapshot / 模板，记录在机器详情的模板列表中。准备失败时实例以 `IMAGE_PREPARE_FAILED` 失败，消息带平台给出的原因（例如仓库拉取被拒绝、仓库不可达、架构不是 amd64）。
- **换镜像与升级**：沙箱已存在时驱动只恢复它，`:upgrade` 换的镜像（与新的 Runtime 版本）在沙箱重新创建之后才实际运行。控制面记录每个沙箱创建时的镜像与 Runtime 版本（`agent_instances.sandbox_image` / `sandbox_runtime_version_id`，迁移时按当前记录回填），与实例记录不同、或已有沙箱而还有待生效的变更时，实例响应给出 `sandbox.upgrade_pending`，实例详情提示"升级待重建后生效"。租户策略 `sandbox_upgrade_apply`（租户设置 → 安全，D-084）决定何时重建：
  - `on_rebuild`（默认）：保持上述行为，由成员或管理员 `:rebuild`。
  - `auto_rebuild`：有待生效变更的沙箱实例在下一次启动、唤醒或重启时（含运行中实例的 `:upgrade`，返回的操作类型为 `rebuild`）改为受保护的重建——先做重建前快照，再删除沙箱、以新镜像新建并从快照恢复（与 `platform_entry_migration=rebuild_on_next_wake` 同一条路径，D-079 的数据保护与 `rebuild_snapshot_fallback` 同样适用），审计 `rebuildInstance`（`reason=sandbox_image_changed`）。不能安全重建（没有快照存储、有未完成的恢复、快照配额已满）时照常启动并发出实例警告 `sandbox_upgrade_rebuild_skipped`。自定义镜像在目标版本上还没有可用构建时不重建（启动保留当前镜像）。没有独立数据卷的平台（E2B、Vercel、Daytona）上重建依赖快照恢复，打开前确认快照存储可用。
- **模板回收**。构建进入 `pruned` 后（见 `ops-image-build.md`），清扫任务按创建时的目标范围和资源标识核对模板。E2B、CubeSandbox、SPACE 和 Daytona 都须查清全部引用。别名消失或删除请求返回后，E2B 和 CubeSandbox 按原模板 ID 复查，SPACE 按原模板和构建 ID 复查，Daytona 按原快照 ID 复查。旧版 SPACE 调用只有模板 ID 时，须先确认别名指向该 ID，删除成功后再确认别名已消失。Vercel 核对团队、项目、仓库、标签和摘要，按摘要删除。标签消失或删除已受理时还要按原摘要复查。资源仍存在或复查失败时保留登记，等待重试。VCR 的 OCI 删除能力仍待真实账号验证。
- **换钥与重试**。升级前先排空旧版清扫任务，待所有写入和清扫副本升级后恢复调度。换钥后需重新核实原资源身份。遇到旧登记缺少标识、同名资源已替换、引用分页不完整、凭据不可用或驱动缺失时，查看目标模板列表的 `cleanup:` 原因和 `removeSandboxTemplate` 审计。失败项保留登记并在 24 小时后重试。可恢复原账号的凭据或驱动。历史资源无法证明归属时，在厂商控制台核对创建记录和引用后人工处理。Daytona 的组织仓库条目由运维在下线目标后单独清理，`opengent-t-<租户>` 凭据在 60 天内过期。
- **登记与续建**。按目标查 `registerSandboxTemplate` 审计，确认驱动、配置版本和状态。E2B 和 SPACE 的 `startSandboxTemplateBuild` 表示已取得启动资格，完成情况以模板状态为准。启动请求超时、断连或收到 503 后，原登记保留为 `building`。重新预热会按原模板和构建 ID 查证状态，即使别名暂时不可见也能恢复。构建停在 `waiting` 时，平台会复核镜像、规格和目标配置，启动资格由一个副本持有两分钟。首次构建和续建都要等别名指向登记的模板才能使用。确认失败的任务不能再次启动，重新预热须取得新的构建标识。Daytona 若在清理失败快照时中断，下一次预热会重新核对快照身份、状态和引用，确认原快照已清除后重建。遇到 `reconciliation required` 时，在厂商端核对创建记录和实际引用，先处理未能登记的构建，再重新预热。只要仍有资源归属证明，数据库就会拒绝回退模板身份迁移。
- **验证状态**：E2B 云与 Daytona 已在真实账号上验证（见文末"自定义镜像与出站红线、会话上限"）；其余只在替身上验证（`TestSandboxCustomImageOnVercel`、`TestSandboxCustomImageOnDaytona` 与各驱动的单元测试）；真实 Vercel / CubeSandbox / OpenSandbox 上的私有仓库拉取待有账号或测试环境时验证。

## OpenSandbox（自托管）

平台以 OpenSandbox 的生命周期 API（`/v1/sandboxes`，认证头 `OPEN-SANDBOX-API-KEY`）管理沙箱：

- 创建：镜像为实例的 Runtime 版本，入口与 Runtime 镜像相同（`tini -- og-init`，OpenSandbox 在其前注入 execd，两者共存）；资源上限按实例规格；元数据 `opengent.instance` 标记实例；家目录与 Workspace 是两个命名卷（`og-<实例 ULID>-home` / `-workspace`；实例换用第 N 组卷后为 `og-<实例 ULID>-g<N>-home` / `-workspace`，见下文"Failed 沙箱的重建"），设置 `deleteOnSandboxTermination=false`，并以 `opengent.storage=retained-v1` 标记沙箱；卷独立于计算资源保留，不设置自动过期。
- 出站：创建时的网络策略为默认拒绝，只放行平台的注册服务、Tunnel Hub 与凭据代换端点（`tunnel.enroll_public_addr`、`tunnel.hub_public_addr`、`tunnel.credential_public_addr`，按主机与端口）；目标的 `egress_policy=cluster` 时不下发网络策略，由管理员在集群中限制（见下文"Kubernetes 后端与 gVisor"）。实例的其他出站经实例主动隧道交给 Gateway：OpenSandbox 的出站组件会截走实例的 DNS，Agent 进程经 `HTTPS_PROXY`（Runtime Agent 的 CONNECT 入口）出站，明文 HTTP 的转发代理请求不可用（`arch-egress.md`）。
- 休眠为暂停（`/pause`；Docker 后端保留进程，Kubernetes 后端把容器提交为镜像后删除 Pod，数据在 PVC 中），唤醒为恢复；暂停后平台又报告运行（Kubernetes 后端提交镜像失败）时休眠操作立即失败；只有带 `retained-v1` 标记的 Failed 沙箱可自动替换计算资源，等待旧沙箱终止后重新挂载原卷，禁止补建缺失卷；旧版或未知保留策略的 Failed 沙箱保持不动并报错。最终清除不能确认卷已删除时报告清理未完成，见下文。

OpenSandbox 服务端的要求（Docker 后端）：

- `[server].api_key` 必须设置（平台以它校验与调用）。
- `[egress].mode = "dns+nft"`（**必须**）：默认的 `dns` 只按 DNS 过滤域名，实例直连 IP（任意公网地址、绕过 Gateway 的出站规则）不受限制；`dns+nft` 才用 nftables 按 IP 执行默认拒绝。2026-10-24 的出站负向检查（M7-1）在默认配置下测到实例能直连 `1.1.1.1:80`，改为 `dns+nft` 后全部拦截。控制面无法经 API 看到这项配置，接入前由管理员确认；已按默认配置部署的服务端修改后，新建的沙箱才生效（出站 sidecar 在创建时启动），已有实例需要重建。
- `[docker].network_mode = "bridge"`（网络策略需要出站 sidecar）；`[docker].host_ip` 设为服务端访问沙箱发布端口的地址（服务端在容器中运行时通常是宿主机在默认网桥上的地址）。
- 沙箱必须能访问平台的 Tunnel Hub 与注册服务（上述公开地址）。

接入：租户管理员创建 `type=sandbox`、`driver=opensandbox`、`hosting=self-hosted` 的目标（Endpoint 为 OpenSandbox 服务地址、并发限额），再填写 API Key；校验通过后目标就绪，自有机器没有容量时实例调度到这里。

### Failed 沙箱的重建（D-079）

重建无论如何不能丢数据。OpenSandbox 1.1.1 没有单独保留或删除卷的接口，但卷按名称独立创建（`createIfNotExists`）且 `deleteOnSandboxTermination=false` 时不随沙箱删除，平台借此"只删计算资源、换用新卷名"：

| 情况 | 行为 |
| --- | --- |
| 沙箱仍可读取（运行、暂停，或带 `retained-v1` 的 Failed 沙箱替换计算资源后能启动） | 先做重建前快照，再替换计算资源、恢复该快照（原卷名不变） |
| 原为 `failed`，重建前快照做不出来，有可用快照（显式 `snapshot_id` 或最近一份） | 只删除计算资源，原卷保留；实例 `data_generation` 加 1，新沙箱挂载 `og-<ULID>-g<N>-*` 新卷并从该快照恢复；发出 `rebuild_from_earlier_snapshot` 警告 |
| 同上，但租户安全策略 `rebuild_snapshot_fallback=require_confirmation` 且请求没有带 `confirm_snapshot_fallback=true` | 不回退：操作与实例原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，警告 `rebuild_data_not_protected`（`reason=confirmation_required`，附将要使用的 `snapshot_id`），不删除任何东西；成员再次发起并确认后按上一行处理 |
| 原为 `failed`，做不出快照且没有可用快照 | 拒绝（`DATA_NOT_PROTECTED`，警告 `reason=no_snapshot`），不删除任何东西 |
| 旧版沙箱（无 `retained-v1`，卷随沙箱删除）且做不出快照 | 驱动拒绝删除（`DATA_NOT_PROTECTED`，警告 `reason=volumes_not_retained`），沙箱与卷保持不动 |

管理员处理：

- **找回快照之后的写入**：`rebuild_from_earlier_snapshot` 警告中的 `previous_data_generation` 指出旧卷组（0 为 `og-<ULID>-home` / `-workspace`，N 为 `og-<ULID>-gN-*`）。Docker 后端是同名 Docker 卷，Kubernetes 后端是沙箱命名空间中的同名 PVC；把需要的文件导出（例如临时容器 / Pod 只读挂载该卷后复制），交给成员在实例中合并。确认无需保留后再按下文"最终清除"的手工流程删除旧卷。
- **`DATA_NOT_PROTECTED`**：先在后端导出或修复数据——修复沙箱使其能启动后重新 `:rebuild`（会先做重建前快照）；或手工导出卷内容、为实例做一份快照后再重建。旧版沙箱也可以在后端把卷数据复制到 `og-<ULID>-*` 同名的新卷保全后再处理。不要删除沙箱或卷来"解除"阻断。

### Kubernetes 后端与 gVisor

以 OpenSandbox 1.1.1 的 Helm Chart（`manifests/charts/opensandbox`，控制器 + 服务端）安装在集群中，`[runtime].type = "kubernetes"`、`workload_provider = "batchsandbox"`，`[secure_runtime]` 为 `type = "gvisor"`、`k8s_runtime_class = "gvisor"`。服务端版本必须与控制器 Chart 同一个发布（旧版 Chart 缺少新版服务端需要的 RBAC，凭据校验返回 503）。

- 网络策略：OpenSandbox 的出站 sidecar 需要 iptables nat 表，gVisor 不支持，服务端拒绝带 `networkPolicy` 的创建请求（400）。这种部署创建目标时选择 `egress_policy=cluster`（只用于 OpenSandbox），平台不下发网络策略；管理员在沙箱命名空间中用 NetworkPolicy 只放行平台的注册服务、Tunnel Hub 与凭据代换端点。实例的元数据会成为 Pod 标签，按 `opengent.instance` 选择 Pod，避免影响 OpenSandbox 自己的任务（例如提交镜像的 Pod 要访问镜像仓库）。平台地址经 DNAT 发布时（Docker 发布端口、NodePort），网络策略看到的是 DNAT 之后的地址与端口，两者都要放行：

  ```yaml
  apiVersion: networking.k8s.io/v1
  kind: NetworkPolicy
  metadata:
    name: opengent-sandbox-egress
    namespace: opensandbox-dataplane        # [kubernetes].namespace
  spec:
    podSelector:
      matchExpressions: [{key: opengent.instance, operator: Exists}]
    policyTypes: [Egress]
    egress:
      - to: [{ipBlock: {cidr: 203.0.113.10/32}}]   # 平台公开地址
        ports: [{protocol: TCP, port: 8443}, {protocol: TCP, port: 8444}, {protocol: TCP, port: 8446}]
  ```

  实例的出站规则仍由 Gateway 执行（Agent 进程经 CONNECT 入口）；集群的网络策略保证绕过 CONNECT 入口的连接（包括 DNS）到不了平台以外的地址。
- 休眠：控制器把容器提交为镜像并推送到 `controller.snapshot.registry`，恢复时从那里拉取；K3s 上 `controller.snapshot.containerdSocketPath` 必须设为 `/run/k3s/containerd/containerd.sock`（默认路径在装有 Docker 的主机上会连到 Docker 的 containerd），节点必须能以镜像仓库要求的方式（HTTP 时在 `registries.yaml` 中声明）拉取快照镜像。
- 家目录与 Workspace 是 PVC（默认存储类），新版本不随沙箱删除。普通启动与快照准备必须挂载已有 PVC；只有首次创建或受保护快照恢复阶段允许创建缺失 PVC。此设置不改变存储类本身的冗余、备份和故障恢复能力。

### 已知限制

- **最终清除未自动实现**：OpenSandbox 1.1.1 没有单独删除卷的 API（实例可能有多组卷 `og-<ULID>-*` 与 `og-<ULID>-g<N>-*`，清理时都要核对）。新卷独立保留后，驱动不能只删除沙箱就宣称数据清除成功；最终 purge / 归档清理报告 `DATA_CLEANUP_REQUIRED`，保留实例记录、资源归属与配额。已无沙箱也不代表卷已清除。后端卷清理与控制面确认流程尚未自动实现，不能靠手工删库或解除恢复引用绕过。
- **旧版数据须安全迁移**：旧沙箱的卷可能仍为 `deleteOnSandboxTermination=true`，升级不会修改其既有删除行为；不要手改 `retained-v1` 元数据假装已迁移。旧沙箱可正常运行时，重建先生成并保护完整快照，再删除旧资源、以新保留策略恢复。旧沙箱已 Failed 时，禁止普通启动或快照准备自动删除它；须先在后端保全卷与数据，恢复原卷可读性，或在确认已有完整恢复来源后迁移。历史快照不包含之后的写入，不能静默替代最新数据。
- **缺卷即失败**：普通启动和快照准备不会补空卷。保留卷恢复仍要求底层卷可挂载；存储损坏、PVC 丢失等问题须修复存储或使用受保护快照恢复，不能删除旧资源来掩盖错误。
- **恢复镜像也须升级**：新版控制面只接受 `staged-v1` 安全恢复能力及成功标记。旧实例仍固定旧镜像，缺能力时保留恢复来源并失败；发布包含本修复的 Runtime 后，可在受保护重试的 `:rebuild` 请求中指定 `runtime_version_id` 继续从同一快照恢复，不能解除保护后直接启动。升级顺序与暂存空间要求见 `spec-snapshots.md`。
- 启动和补投都要验证三个独立的 tmpfs 挂载。/var/lib/opengent-runtime 由 og-runtime（10002）持有，/run/opengent/secrets 和 /run/opengent/t3-ephemeral 由 agent（10001）持有。目录权限均为 0700，挂载要求 rw、nosuid、nodev、noexec、容量不超过 16 MiB。后端须预挂载或支持在受管入口创建挂载。检查失败会阻止启动或投递。恢复时重新验证挂载并签发身份，实例证书和临时密钥均留在内存文件系统。
- 控制面通过服务端代理调用沙箱内的 execd，把本次引导令牌写入 /var/lib/opengent-runtime/identity/bootstrap-token（og-runtime 所有，0600）。Runtime Agent 注册前将其原子移为同目录的 bootstrap-token.pending。注册取消、注册失败或证书保存失败时保留 pending 供重试。成功后只删除本次 pending，保留并发新投递的令牌。
- OpenSandbox 的出站 sidecar 把实例的 DNS（53 端口）重定向到它自己的解析器，实例内 Runtime Agent 的回环 DNS（`127.0.0.53`，D-061）不会被使用；按域名的出站目前只对显式使用 CONNECT 入口（`127.0.0.1:3128`）的工具生效。

### 验证

`scripts/e2e-m1a.sh` 的 `E2E_TARGET=opensandbox`：不设置 `E2E_OPENSANDBOX_ENDPOINT` 时在本机启动 Docker 后端；设置 `E2E_OPENSANDBOX_ENDPOINT`、`E2E_OPENSANDBOX_KEY_FILE`（与 `E2E_OPENSANDBOX_EGRESS_POLICY=cluster`、`E2E_OPENSANDBOX_EXEC=opensandbox-k8s`）时使用已部署的 OpenSandbox。2026-10-19 在家用测试机上 Docker 后端通过成员 Web 用例与 M2 检查，K3s 1.36 上的 Kubernetes 后端 + gVisor 通过 M2 检查。这些是 D-068 修复前的历史结果，不能作为保留卷、缺卷拒绝、连续故障恢复及清理未完成行为的验收证据。

`TestOpenSandboxConformance`（`OPENGENT_TEST_OPENSANDBOX=1`，在 Linux 测试容器中运行）使用 Docker 后端的 OpenSandbox release-1.1.1。当前用例检查创建、幂等、经实例主动隧道访问 Runtime Agent、出站隔离（M7-1 `EgressHarness`，测试镜像带 `og-egress-probe`；2026-10-24 在本机 Linux 测试容器中以 `[egress].mode = "dns+nft"` 通过，元数据、私有地址、`1.1.1.1:80`、`example.com`、直连 `8.8.8.8` / `1.1.1.1` 的 DNS 与 `8.8.8.8:443` 都被拦截；默认 `dns` 模式下 `1.1.1.1:80` 可达）、暂停恢复后的数据完整，并对最终删除检查“明确报告清理未完成、持久数据仍保留”；它不再用“删除沙箱后卷消失”作为通过条件。测试结束仅由测试 Harness 显式清理本次新建实例的后端资源，这不是生产卷清理接口。

上线前须在 Docker 与 Kubernetes 后端分别验证：连续 Failed 后替换计算资源仍保留两处文件内容；缺卷拒绝且不生成空卷；旧版 Failed 沙箱不被删除；恢复过程中断并重复重建后仍使用原快照，手动删除与 GC 无法删除恢复来源；最终实际加载历史对话、回滚检查点并继续 CLI 会话。单元测试或测试程序已更新，不等于这些真机验收已执行。

## E2B（E2B 云、E2B Embed）

平台以标准 E2B API（认证头 `X-API-KEY`）管理沙箱（CubeSandbox 与 Perplexity SPACE 已拆为独立驱动 `cubesandbox`、`space`，见下文）：

- 模板：E2B 的沙箱由模板创建，CPU 与内存由模板决定。平台按"Runtime 镜像 × 规格"命名模板（`opengent-<镜像摘要>-c<vCPU>-m<MiB>`），用目标自己的 API Key 构建（平台不持有各沙箱平台的构建凭据）：凭据校验通过后后台构建默认 Runtime 版本 × 租户默认规格；其他组合在实例首次启动时构建，构建期间实例停在启动中，失败按启动失败处理。构建状态显示在机器详情中。Runtime 镜像必须能被平台拉取。
- 启动：沙箱以 `autoPause` 创建（单次运行到期时暂停而不是销毁），元数据 `opengent.instance` 标记实例。模板的启动命令在构建期执行并随快照保存，看不到创建时的变量，因此平台在创建或恢复后经 envd（沙箱内 49983 端口，经平台的沙箱流量入口）以 root 启动 og-init，已在运行时不重复启动。
- 沙箱流量入口：E2B 云按官方约定推导（`https://sandbox.<域名>`）；自托管平台必须在目标上填写 `sandbox_url`（E2B Embed 为 client-proxy 的 `http://<主机>:3002`）。
- 传输安全：E2B Embed 只提供 HTTP。`e2b` 目标的 Endpoint 与沙箱流量地址只允许 https，或私有 / 回环 IP 上的 http（平台 API Key 与 envd 令牌不经公网明文传输）。
- 出站：`denyOut 0.0.0.0/0`，只按 **IP** 放行本次注入实例的注册服务、Tunnel Hub 与凭据代换端点（按目标的平台入口选择，直连或公网中继；E2B 的出站规则不区分端口）。地址是主机名时，控制面在创建沙箱时把它解析为 IPv4 后放行这些地址，并由启动 og-init 的脚本把"IP 主机名"写入沙箱的 `/etc/hosts`（行尾标记 `# opengent-platform`，已有时不改）；解析不出 IPv4 时不创建沙箱（启动失败，日志写明 `has no IPv4 address`）。**不放行任何域名**：E2B 的 allowOut 只要列出域名，平台就自动放行 `8.8.8.8` 的全部流量（DNS 与 DoH，`denyOut` 去不掉），实例可以借公共解析器把数据编码进查询名外传（M7-1 修复，见 [plan-m7-sandbox-drivers.md](../archive/plan-m7-sandbox-drivers.md)"M7-1 实施记录"第 6 点）。因此沙箱内没有可用的 DNS 服务器，Agent 进程的出站一律经 CONNECT 入口由 Gateway 解析。
  - 平台地址的 IP 在沙箱创建之后变化时，已有沙箱连不上平台，需要重建实例（重建前做快照）；用固定 IP 或稳定的负载均衡地址公布平台。
  - 控制面按自己的 DNS 解析：使用内网 DNS（分离解析）时，`tunnel.*_public_addr` 或中继地址应写成公网 IP，或保证控制面解析到公网地址。
  - 此修复之前创建、平台地址为主机名的 E2B 沙箱仍带域名规则（`8.8.8.8` 仍放行），恢复时不重新下发出站规则。处理方式（D-084，确认事项 106）：
    - E2B 云（`hosting=saas`）：机器详情 → 节点 → "重新下发出站规则"（`POST /targets/{id}:reapply-egress`，租户管理员，写审计 `reapplyTargetSandboxEgress`）。对运行中的沙箱先经 envd 把平台主机名固定到 `/etc/hosts`，再 `PUT /sandboxes/{id}/network` 整体替换为当前规则（只按 IP 放行平台地址）；逐个实例返回 `applied` / `not_running`（休眠或停止，未改动，实例运行后再执行一次）/ `failed`。也可以由超级管理员打开平台设置 `egress_reapply_on_startup`（系统设置 → 沙箱实例，默认关闭）：控制面每次启动约 1 分钟后对全部 tunnel 方式目标执行一次（系统审计，`trigger=startup`），处理完后关闭。
    - E2B Embed、CubeSandbox（`hosting=self-hosted`）与其他驱动：是否实现该接口未核实，结果为 `unsupported`，请重建这些实例（或删除重建沙箱）。
    - 平台地址本来就是 IP 的部署（例如家用测试机上的 E2B Embed）不受影响。
- **平台地址必须是公网地址**：E2B 固定拒绝沙箱访问私有与本地地址段（`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`100.64.0.0/10`、回环、链路本地），放行规则不能覆盖。`tunnel.enroll_public_addr`、`tunnel.hub_public_addr`、`tunnel.credential_public_addr` 解析到私有地址时，E2B 上的实例连不上平台、一直停在启动中。平台不能对公网开放时改用下文的"公网中继"，并把目标的平台入口设为"公网中继"。直连入口的 `e2b` 目标在凭据校验（填写 / 更换 / 重新校验 API Key）时，如果三个地址中任一是（或在控制面解析为）私有、回环、链路本地、CGNAT 或唯一本地地址，校验结果带提示 `platform_entry_private`（机器详情中显示为警告），不影响校验是否通过，也不会自动切换入口（CubeSandbox 等平台可以放行私有地址；控制面使用内网 DNS 时可能误报）。
- 出站方式 `platform`（M7-6，可选；默认仍为上一条的 tunnel 方式）：部署开关 `sandbox.e2b_platform_egress`（`OPENGENT_SANDBOX__E2B_PLATFORM_EGRESS`，默认关闭）打开后，`e2b` 目标的机器详情才能选择"平台原生"。**只在该部署的 E2B 平台通过下文"验证"中 platform 模式的一致性测试后打开**（红线：放行域名解析到元数据 / 私有地址时仍不可达）；开关对部署内所有 `e2b` 目标生效，CubeSandbox、E2B Embed 等兼容实现分别验证。机器详情选择"平台原生"，确认翻译损失后保存（`arch-egress.md`"沙箱平台原生策略"）。驱动把翻译出的域名放进 `allowOut`（平台地址仍只按 IP 放行），新沙箱创建时就带上，恢复暂停的沙箱后先经 `PUT /sandboxes/{id}/network` 整体替换再启动 og-init，运行中的实例由出站同步任务更新。代价：列出域名时 E2B 完全放开 `8.8.8.8`（DNS 外传通道，界面标为损失），沙箱的 `/etc/resolv.conf` 指向它；按 CIDR 放行的规则与非 80 / 443 端口的域名规则不下发；没有拦截记录。Perplexity SPACE 不实现 `PUT /sandboxes/{id}/network`（返回 501，M7-2 实测），SPACE 目标不能使用 platform；CubeSandbox、E2B Embed 是否实现未核实：不实现时恢复与收紧都会失败（实例启动失败、运行中的实例回退到只放行平台地址后停止），这类平台保持 tunnel。从未使用 platform 的 tunnel 目标不调用该接口（与之前相同）；改回 tunnel 的目标上，此前下发过原生策略的实例在收回（下发最小策略）时调用。关闭部署开关后已是 platform 的目标上的实例不能再启动（驱动不再支持原生策略），先把这些目标改回 tunnel。
  - 回退版本前先把 `platform` 目标改回 tunnel 并等待一个同步周期（机器详情的"策略未下发"为 0）：迁移 `20261024040000` 的 down 删除出站方式与已下发记录，旧版本不会收回已下发的原生策略。
- 休眠为暂停（保留文件系统与内存），唤醒为恢复；删除即删除沙箱与数据，没有独立的数据卷。
- 续期：控制面每 5 分钟把运行中实例的剩余时长重置为 1 小时；续期失败时平台到期自动暂停，下一次进入实例时唤醒。
- 单次运行上限（M7-5，按目标）：E2B Pro 一次运行最长 24 小时（暂停再恢复即重置），到上限时平台暂停沙箱。目标的上限按以下顺序确定（机器详情的"单次运行上限"即生效值）：
  1. 目标选项 `session_cap`（创建时填写，之后不能修改）：Go 时长（如 `1h`、`6h`、`1h30m`），`0` 表示不限；非 0 时在 1 分钟到 720 小时之间，且必须长于 `sandbox.session_restart_window`。E2B 账号上限不同（例如 Base 1 小时）或自托管平台确实限制了时长时填写。
  2. 未填写时，E2B 云（`hosting=saas`）用部署配置 `sandbox.e2b_session_cap`（`OPENGENT_SANDBOX__E2B_SESSION_CAP`，默认 `24h`，`0` 关闭）。
  3. 未填写时，自托管目标（E2B Embed、CubeSandbox 等）不限，不做计划内重启，读取会话上限时也不访问平台。M7-5 起到本次调整之前，`sandbox.e2b_session_cap` 对自托管目标同样生效；依赖它限制自托管时长的部署，需要重新创建目标并填写 `session_cap`。

  有上限的目标在上限前计划内重启运行中的实例：上限前 30 分钟起实例空闲时暂停 + 恢复（进程保留），一直不空闲则上限前 5 分钟排空后强制重启并通知所有者（参数见下文"计划内重启的部署配置"）。上限按 E2B 列表接口的 `startedAt` 计算；恢复后 `startedAt` 是否为恢复时间未在真实 E2B 上核实。

### CubeSandbox（独立驱动 `cubesandbox`）

腾讯云 CubeSandbox 使用独立驱动 `cubesandbox`（仅自托管，`hosting=self-hosted`），与 `e2b` 共用底层 `e2bwire` 通道，不再通过 404 方言探测：

- 模板：直接调用 CubeSandbox 的 `POST /templates`（CPU 毫核、内存 MiB、可写层按磁盘规格，主进程为镜像中的 envd，探针 `49983 /health`），模板详情按 `status` 判断就绪；自定义镜像在请求中携带 `registryUsername` / `registryPassword`。CubeSandbox 不会为镜像注入 envd，Runtime 镜像自带一份（`/usr/bin/envd`，取自 `cubesandbox-base`，E2B 上会被 E2B 自己的 envd 覆盖）。明文仓库在 CubeSandbox 中需要 `http://` 前缀，驱动只对回环地址上的仓库自动加（开发与测试用）。可写层向上取整到 GiB，最小 1 GiB。模板名包含该值。升级后首次使用会按规格新建模板，旧模板仍按原登记的名称和资源 ID 回收。
- 沙箱流量：目标的 `sandbox_url` 填 CubeProxy 的明文入口（单机版为宿主机的 80 端口，例如 `http://<主机>:80`）。驱动直接按 `Host: 49983-<沙箱>.<域名>` 路由到 CubeProxy。启动和单独投递引导令牌时均使用该 Host。配置了数据面入口时，沙箱会话必须返回路由域名。
- 出站：仅支持 tunnel 出站（`egress_modes=[tunnel]`）。CubeSandbox 同样默认拒绝私有地址段，但显式的放行规则可以覆盖，因此平台地址可以是内网地址（凭据校验不报 `platform_entry_private` 警告）。
- 鉴权：CubeSandbox 默认不启用鉴权，任何 Key 都能通过；生产环境用 `AUTH_CALLBACK_URL` 接入鉴权回调后再填写 API Key。
- 单机版的 `cube-dev` 网卡占用 `192.168.0.0/18`，与使用该网段的局域网冲突（宿主机访问不到这些地址）；部署前确认网段。

### Perplexity SPACE（独立驱动 `space`）

SPACE（`perplexityai/SPACE`，Apache-2.0，只能自托管）使用独立驱动 `space`（`hosting=self-hosted`，经 ECW 接口），原生声明 `CustomImage=false` 与仅 `tunnel` 出站：

- 沙箱流量：驱动直接按 Host `<端口>-<沙箱>.<ECW 域名>` 路由。`sandbox_url` 填数据面地址（参考 Kind 部署为 `http://<主机>:8090`），Endpoint 填 API 地址（`:8080`）；Endpoint 的主机名必须在 SPACE 的 `SPACE_ECW_HOSTS` 的 `apiHost` 中（参考部署包含 `127.0.0.1`），否则 ECW 接口不可用。启动和补投令牌共用沙箱会话返回的路由域名。
- 模板：不调用未实现的模板详情接口（`GET /templates/{id}`），直接以别名查询 200 视为已发布就绪，未发布时经 `POST /v3/templates` 与 `POST /v2/templates/{id}/builds/{buildID}`（仅传 `fromImage`）构建。已登记的构建中途断开时，重试先按模板 ID 和构建 ID 查询状态，只有等待启动的构建需要重新申请启动。由 OCI 镜像构建时 SPACE 用自己的基础系统账号替换 `/etc/passwd` 与 `/etc/group`，镜像中的 agent（10001）与 og-runtime（10002）丢失；`space` 驱动的启动脚本在缺少时补齐这两个账号（已有或 UID 被占用时不改动）。
- 暂停：`pause` 偶尔在暂停已提交、旧 Pod 还在回收时返回 503，暂停随后完成，期间沙箱可能短暂不在列表中；`space` 驱动显式容忍 503 并轮询等待进入 paused（最多容忍 30 次看不到沙箱）。暂停是 SPACE 的 suspend（内存与文件系统都保存），恢复后进程仍在。删除和缺失核验会覆盖同样的 30 次列表缺失，已知沙箱 ID 时同时查询该 ID。核验超时会保留回收任务。
- 鉴权：ECW 的 API Key 由运维用 SPACE 的 `scripts/seed-api-key.sh` 登记（SPACE 只保存哈希）。

限制：

- **模板镜像来源（部署前提）**：SPACE 的模板构建（`fromImage`）只接受 Docker Hub 上可匿名拉取的镜像，或运维在 SPACE 构建服务的 `SPACE_BUILDER_ECR_REPOSITORIES` 中登记的 AWS ECR 仓库（以 IAM 拉取）；其他仓库（包括 OpenGent 平台仓库）构建失败（`OCI registry validation failed`）。因此 Runtime 镜像必须发布到这两类仓库之一并按该引用登记 Runtime 版本，否则 SPACE 目标上的实例启动失败（`IMAGE_PREPARE_FAILED`）。`space` 驱动原生声明 `CustomImage=false`（且拒绝携带私有仓库凭据的构建请求），**自定义镜像（M7-8）不会调度到 SPACE 目标**。按 D-090，Runtime 镜像同时发布到 Docker Hub 公开仓库，有 SPACE 目标的部署按该引用登记 Runtime 版本：
  1. 发布（`docker login` 到 Docker Hub 后）：`make runtime-image-multiarch PUSH=1 RUNTIME_PUBLISH_IMAGE=docker.io/<命名空间>/runtime:<版本>`，输出 `docker.io/<命名空间>/runtime@sha256:<index>`；至少包含 `linux/amd64`（SPACE 主机为 x86_64）。在 Docker Hub 中把仓库设为公开，并在未登录的环境中 `docker pull` 确认可匿名拉取。
  2. 登记：超级管理员在"Runtime 版本"中以上一步的 digest 引用登记（声明与阿里云版本相同的 `features`），验证后发布、设为默认。同一部署的其他目标也会从 Docker Hub 拉取该版本。
  3. 接入时直接选择 `space` 驱动即可（自定义镜像与原生出站已自动关闭）。
  - 验证状态：产品负责人 2026-11-06 决定不再验证"Runtime 镜像发布到 Docker Hub 后由 SPACE 直接拉取"这一步（一致性测试已用自建镜像中转通过，见下文"验证"）；上面的部署前提保留，按 SPACE 接入的部署须自行发布公开镜像并按以上步骤登记。
- 出站方式只能是 tunnel：`space` 驱动不实现 `EgressApplier`（SPACE ECW 无 `PUT /sandboxes/{id}/network`）。
- SPACE 沿用 E2B 协议按创建时的模板 ID 请求回收。若部署的 ECW 未提供 `DELETE /templates/{id}`，应核对模板归属及全部引用后在厂商端清理。本轮使用协议替身验证。
- "重新下发出站规则"对 SPACE 目标结果为 `unsupported`。
- 平台地址：参考部署给沙箱 Pod 的 Kubernetes NetworkPolicy（`space-sandbox-network-policy` 的 `internetExcept`）拒绝 `10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`100.64.0.0/10`、`169.254.0.0/16`，即使 allowOut 列出也不可达（实测）；平台地址必须在这些网段之外（与 E2B 相同，或用公网中继，直连私网时凭据校验会提示 `platform_entry_private`），或者由运维调整该 NetworkPolicy。SPACE 的出站网关本身固定拒绝元数据、链路本地、回环与 SPACE 自己的槽位网段，其余私有网段由默认拒绝覆盖。

主机要求（SPACE 文档）：Linux x86_64、`/dev/kvm`、`/dev/net/tun`、loop 设备、btrfs、可运行特权容器的 Docker；参考部署为 Kind（1 个控制面 + 5 个 worker）或 EKS。实测补充：构建节点的 containerd 数据目录需要至少 52 GiB 可用空间（SPACE 的 OCI 拉取准入：20 GiB 余量 + 32 GiB 镜像上限，写死在代码中）；宿主机（嵌套虚拟化时为 L1 虚拟机）的时钟源必须是 `tsc`——SPACE 恢复 Firecracker 快照时要求 `clock_realtime`，时钟源为 `kvm-clock` 时恢复失败（`clock_realtime requested but not present in the snapshot state`），暂停的沙箱无法唤醒。

E2B Embed 的主机要求见其文档（KVM、`/dev/net/tun`、内核 ≥ 6.8：模板构建使用 overlayfs 的 `lowerdir+`，6.1 内核上构建失败）。

### 验证

2026-10-18：在家用测试机上的 Ubuntu 24.04 虚拟机（内核 6.8，嵌套 KVM，6 vCPU / 10 GiB）中部署 E2B Embed（v0.14 API、编排器 v0.16），`TestE2BConformance` 全部通过（快照步骤同其他目标跳过）：由 Runtime 镜像构建模板（首次约数分钟）、创建（之后约 0.5 秒）、幂等、经实例主动隧道访问 Runtime Agent、暂停后数据保留、恢复后数据完整、删除与续期。测试平台以 E2B 不拒绝的地址（虚拟机上的 `198.18.0.1`）公布。2026-10-19：同一台虚拟机中部署 CubeSandbox 单机版（v0.7.3，`/data/cubelet` 为 80 GB XFS 数据盘，启用鉴权回调），`TestE2BConformance` 全部通过（模板经 CubeSandbox 的模板接口由 Runtime 镜像构建，约 1 分钟；平台地址为虚拟机的内网地址并显式放行）；随后 E2B Embed 用同一份驱动与镜像重跑，仍全部通过。

2026-10-24（M7-2）：同一台虚拟机（扩到 7 vCPU / 13 GiB、180 GB 磁盘，时钟源改为 `tsc`）中按 SPACE 文档部署 Kind 参考环境（SPACE 提交 20d32138，0.8.0），`TestE2BConformance` 全部通过（快照步骤同其他目标跳过）：由 Runtime 镜像构建模板约 2 分钟、创建约 0.5 秒、幂等、经实例主动隧道访问 Runtime Agent、出站隔离的全部负向检查（元数据、私有地址、`1.1.1.1:80`、`example.com:443`、直连 `8.8.8.8` / `1.1.1.1` 的 DNS 与 `8.8.8.8:443`）都被拦截、暂停后数据保留、恢复（约 1–3 秒）后数据完整、删除与续期；平台地址分别用 IP `198.18.0.1` 与主机名 `198-18-0-1.nip.io`（固定到 `/etc/hosts`）各跑一遍。因为上文的模板镜像来源限制，测试中让 SPACE 构建服务把 Docker Hub 的域名解析到测试机上的镜像仓库（仅测试手段，生产不可用）。`egress=platform` 的检查未运行（SPACE 不支持）。

`TestE2BConformance` / `TestCubeSandboxConformance` / `TestSpaceConformance`：分别通过环境变量 `OPENGENT_TEST_E2B_*`、`OPENGENT_TEST_CUBESANDBOX_*`、`OPENGENT_TEST_SPACE_*`（`ENDPOINT`、`SANDBOX_URL`、`API_KEY`、`IMAGE` 与 `PLATFORM_HOST`）指定对应平台运行，覆盖创建（含模板构建）、幂等、经实例主动隧道访问、出站隔离（M7-1：元数据、私有地址、未放行的地址与域名、直连 `8.8.8.8` / `1.1.1.1` 的 DNS 与 `8.8.8.8` 的 DoH 都必须不可达，探测在真实 Runtime 镜像中用 Node.js）、暂停后数据保留、恢复后数据完整、删除与续期。M7-1 的出站检查与 DNS 修复尚未在真实 E2B 上运行（没有 E2B 账号）；要验证 `8.8.8.8` 通道，`OPENGENT_TEST_E2B_PLATFORM_HOST` 须是主机名（例如 `nip.io` 形式）而不是 IP。另设置 `OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN`（放行后必须可达的公网域名）与自有测试域名 `OPENGENT_TEST_EGRESS_METADATA_DOMAIN`（解析到 `169.254.169.254`）、`OPENGENT_TEST_EGRESS_PRIVATE_DOMAIN`（解析到私有地址）时，`TestE2BConformance` 另外检查 `egress=platform`（M7-6）：放行可达、红线域名不可达、删除规则后 60 秒内不可达；尚未在真实 E2B 上运行。

## Daytona Cloud（SaaS）

平台以 Daytona REST API（`https://app.daytona.io/api`，`Authorization: Bearer <API Key>`，资源归属 Key 所在的组织）管理沙箱，经沙箱的 Toolbox（`toolboxProxyUrl`，同一个 Key）在沙箱内执行命令。只接 Daytona Cloud：开源仓库已归档，不支持自托管。

### 接入要求

- **组织为 Tier 3 及以上**：Tier 1 / 2 的组织级网络限制优先于沙箱设置，沙箱只能访问 Daytona 列出的基础服务，连不上平台。凭据校验读组织的 `sandboxLimitedNetworkEgress`：为 true 时校验不通过（错误 `daytona_network_tier: …`，目标 `not_ready`）；API Key 读不到组织时只提示 `daytona_network_tier_unknown`，请在 Daytona 控制台确认分级（开启严格账号校验时按失败处理，见"管理员开关"）。
- **单独的组织**：Daytona 的 Toolbox 不受 API Key 权限限制，组织内任何有效 Key 都能在运行中的沙箱里执行命令、读写文件。为 OpenGent 单独建一个组织，不与其他用途共用。
- **API Key 权限**：`write:sandboxes`、`delete:sandboxes`、`write:snapshots`、`delete:snapshots`（缺任一项时校验不通过，错误 `daytona_api_key_permissions`）；运行自定义镜像另需 `write:registries`（缺少时只提示 `daytona_registry_permission`）；建议设置到期时间，30 天内到期时校验结果提示 `daytona_api_key_expiring`。
- **区域**：目标选项 `region` 为 Daytona 的区域 ID（例如 `us`、`eu`；留空用组织默认区域），校验时核对组织可用的区域（`daytona_region`）。选项创建后不能修改；snapshot 与沙箱都在这个区域。
- **不能有最长存活时间**：组织区域若配置了最长存活时间（Daytona 的 `maxSandboxLifespan`），沙箱到期即销毁、数据丢失；驱动发现新沙箱带销毁时间时删除它，实例启动失败（`maximum sandbox lifespan`）。
- **平台地址必须是公网 IPv4**：沙箱在 Daytona 的云上，只按 IPv4 放行平台的注册服务、Tunnel Hub 与凭据代换端点（见下文"出站"）。平台不能对公网开放时使用"公网中继"，并把目标的平台入口设为中继；直连入口而平台地址是私有地址时，校验结果带提示 `platform_entry_private`。
- **实例规格**：单个沙箱最多 4 vCPU / 8 GiB 内存 / 10 GiB 磁盘（组织上限更低时以组织为准，校验时读取）。**默认规格 `standard-2c4g` 的磁盘为 20 GiB，不会调度到 Daytona**（`NO_CAPACITY`，消息写明 disk）；为 Daytona 目标使用 `small-1c2g` 或自建磁盘不超过 10 GiB 的规格。10 GiB 要容纳 Runtime 镜像增量、家目录与 Workspace。
- **Runtime 镜像**：Daytona 须能公开拉取（阿里云的公开仓库即可），linux/amd64，带版本标签或摘要（拒绝 `latest` / `lts` / `stable`）。自定义镜像在平台仓库中，经组织的镜像仓库条目拉取（上文"自定义镜像"）。
- 套餐须开放 SaaS 沙箱（`allow_saas_sandbox`），租户管理员创建时确认数据处理（数据处理方默认填 `Daytona Platforms Inc.`），Endpoint 只接受 https。

### 平台侧的行为

- **snapshot**：Daytona 的沙箱由 snapshot（镜像模板）创建，CPU / 内存 / 磁盘由 snapshot 决定。平台按"Runtime 镜像 × 规格 × 区域"命名 snapshot（`opengent-<摘要>-c<vCPU>-m<GiB>-d<GiB>`），凭据校验通过后为默认 Runtime 版本 × 默认规格准备（默认规格超出上限时跳过），其他组合在实例首次启动时准备；状态显示在机器详情的模板列表中。snapshot 长期不用被 Daytona 停用时自动激活，构建失败的 snapshot 删除后重建。snapshot 的入口为 `sleep infinity`：Daytona 的守护进程是容器的 PID 1，在内部会话中执行入口，og-init 改由平台启动（下一条）。
- **启动**：沙箱名 `og-<实例 ULID>`，标签 `opengent.instance` / `opengent.tenant`，`autoStopInterval=0`（Daytona 只把 Toolbox、预览与 SSH 计为活动，实例隧道与后台进程不算，空闲休眠由 OpenGent 的生命周期策略负责）、`autoDeleteInterval=-1`、`autoArchiveInterval=10080`、预览不公开。创建或启动后，平台经 Toolbox 以 root 执行启动脚本：刷新 `/etc/hosts` 中的平台固定解析、把 `/var/lib/opengent-runtime` 挂为 tmpfs、以 `setsid` 启动 og-init（已在运行时不重复）。og-init 启动后，平台通过独立的 Toolbox 命令将引导令牌写入 tmpfs，可在投递失败后补投。令牌文件位于 `/var/lib/opengent-runtime/identity/bootstrap-token`；不写进沙箱的创建参数（Daytona 会保存并在接口中返回创建时的环境变量）。
- **休眠为停止**：容器沙箱没有暂停。休眠停止沙箱（进程结束，文件系统保留在 runner 上），唤醒是冷启动：运行中的进程会重启，实例证书在 tmpfs 中随之消失，Runtime Agent 用这次投递的令牌重新注册。停止满 7 天后 Daytona 把文件系统归档到对象存储，之后唤醒需要先取回，明显更慢。停止的容器沙箱仍占用组织的磁盘配额，归档后释放。
- **恢复与删除**：可恢复的错误状态经 Daytona 的 recover 恢复，不可恢复时启动失败；实例应有沙箱而平台上已没有（例如在 Daytona 控制台删除）时启动失败（`no longer exists`），不会创建空沙箱冒充原实例，从快照重建。删除即删除数据（没有独立卷，`KeepData` 的重建返回 `DATA_NOT_PROTECTED`），平台等到 Daytona 报告已销毁。同名而标签不属于该实例的沙箱，驱动不做任何改动。

### 出站

- 创建时 `networkAllowList` 只含平台地址的 IPv4 `/32`（主机名在控制面解析为 IPv4，取第一个地址，并写入沙箱 `/etc/hosts`），没有平台地址时 `networkBlockAll=true`（空的放行列表等于不限制）。云元数据、回环、链路本地与 IPv6 地址不放行（启动失败），Daytona 的放行列表最多 10 条。
- **不使用 `domainAllowList`**：按域名放行要求沙箱内能解析域名，会给实例留下 DNS 通道（E2B 的教训，第 105 项）；Agent 进程的出站一律经 CONNECT 入口由 Gateway 判定（D-061）。
- 每次启动核对沙箱的网络设置：平台地址的 IP 变化或有人在 Daytona 中改动时原地更新（Daytona 只对 Tier 3 / 4 开放运行时修改）；新建沙箱读回的设置与下发不一致时删除该沙箱并报错。
- 平台地址的 IP 变化后，已停止的沙箱在下一次启动时更新；运行中的沙箱要等下一次启动（或休眠 / 唤醒）。

### 验证

2026-10-24（M7-3）：没有 Daytona 账号，驱动按 Daytona 的 OpenAPI 规范与已归档开源实现 v0.190.0 编写；`TestDaytonaConformanceFake`（替身 `daytonatest`，经真实的实例注册与实例主动隧道）与 `TestDaytonaSandboxTarget`（接入、Tier 判定、默认规格超限、休眠 / 唤醒以新令牌重新注册、清除）通过。以下**尚未在真实 Daytona 上验证**：og-init 的启动与用户切换、tmpfs 挂载、出站隔离与沙箱自身解析器的 DNS 递归、Tier 判定字段对 API Key 是否可读、唤醒（尤其归档后）耗时。

`TestDaytonaConformance`：设置 `OPENGENT_TEST_DAYTONA_API_KEY`、`OPENGENT_TEST_DAYTONA_IMAGE`（Daytona 能拉取的 Runtime 镜像）、`OPENGENT_TEST_DAYTONA_PLATFORM_HOST`（沙箱访问测试平台的公网 IPv4 或主机名，一般是公网中继或带公网地址的主机）时运行，可选 `OPENGENT_TEST_DAYTONA_ENDPOINT`（默认 `https://app.daytona.io/api`）与 `OPENGENT_TEST_DAYTONA_REGION`。覆盖凭据校验（含错误 Key）、snapshot 准备、创建、幂等、经实例主动隧道访问、出站隔离（M7-1 的全部负向检查）、停止后数据保留、以新令牌冷启动后数据完整、删除，另外检查沙箱 `/etc/resolv.conf` 中的解析器不能递归解析未放行的域名。

## Vercel Sandbox（SaaS）

平台以 Vercel REST API（`https://api.vercel.com`，`Authorization: Bearer <Access Token>`，每个请求带 `?teamId=`）管理沙箱，经沙箱的命令接口（`/v2/sandboxes/sessions/{会话}/cmd`）在沙箱内执行命令。接口事实与来源见 [plan-m7-sandbox-drivers.md](../archive/plan-m7-sandbox-drivers.md)"M7-4 实施记录"。

### 接入要求

- **Pro 或 Enterprise team**：Hobby 每次会话最长 45 分钟，校验不通过（错误 `vercel_plan_hobby`）。凭据校验读 team 的 `billing.plan`，读不到时提示 `vercel_plan_unknown` 并按 Pro 的单实例上限（8 vCPU / 16 GB）调度（开启严格账号校验时按失败处理）；Enterprise 为 32 vCPU / 64 GB；磁盘都是 64 GB。
- **单独的 team 与 project**：Access Token 覆盖整个 team，不能限定到项目。为 OpenGent 建一个 team（或至少一个 project），Token 设置过期时间（没有过期时间时提示 `vercel_token_no_expiry`），到期前在机器详情中更换。目标选项 `team_id`、`project_id` 必填，`region` 可选（Vercel 区域，例如 `iad1`、`fra1`；为空时使用 project 的默认区域，再其次 `iad1`）。选项创建后不能修改：快照只在所在区域，换区域只能经 OpenGent 快照重建。
- **平台地址必须以公网可达的主机名公布**：Vercel 只能按域名（TLS SNI）放行平台的注册服务、Tunnel Hub 与凭据代换端点；按 IP 放行要用 CIDR 规则，会放开沙箱内全部 DNS 解析（DNS 外传通道），平台拒绝这样做。`tunnel.*_public_addr`（或中继地址）是 IP 时实例启动失败（`the platform address … is an IP address`），凭据校验提示 `vercel_platform_ip`。实例 TLS 的 SNI（`tunnel.server_name`）也一并放行，因此它应当是平台自己控制的域名。
- **Runtime 镜像**：控制面能匿名拉取、含 `linux/amd64`（多架构镜像中只复制 amd64）。镜像同步到租户的 Vercel Container Registry（下一节），租户的 Vercel 账号因此会保存 Runtime 镜像；使用自定义镜像时还会保存租户的自定义镜像构建（`opengent-images`）。
- 套餐须开放 SaaS 沙箱（`allow_saas_sandbox`），租户管理员创建时确认数据处理（接入向导默认填 `https://api.vercel.com` 与数据处理方 `Vercel Inc.`），Endpoint 只接受 https。

### 平台侧的行为

- **镜像同步**。凭据校验通过后，控制面用目标的 Token（docker 登录名为 team ID）把默认 Runtime 版本的 `linux/amd64` 清单按 digest 原样复制到 `vcr.vercel.com/<team slug>/<project name>/opengent-runtime`（tag `rt-<digest 前 12 位>`，已存在时不再推送）。其他 Runtime 版本在实例首次启动时同步。VCR 返回 `ready` 或 `unoptimized` 后还须复核标签指向的摘要，随后才能创建沙箱。状态缺失、查询失败或摘要不符时，先核查项目权限、VCR 状态和标签，再重试。已登记的自定义镜像会按原摘要恢复同步。状态显示在机器详情的“镜像同步”记录中。
- **启动**：每个实例一个持久沙箱，名 `og-<实例 ULID>`（去掉 `ins_`），标签 `opengent-instance` / `opengent-tenant`；资源为 vCPU（1 或偶数）与每 vCPU 2 GB 内存，取能满足规格 CPU 与内存的最小值（例如 2 vCPU / 4 GiB 的规格为 2 vCPU / 4 GB，1 vCPU / 6 GiB 为 4 vCPU / 8 GB；目标设置 `resource_shape=reject` 时这样的规格不调度到这里）。快照的过期时间与保留份数按目标设置，默认永不过期（`snapshotExpiration=0`）、只保留最近 1 份（`keepLastSnapshots.count=1`）；每次启动核对，与设置不符时（在 Vercel 控制台被修改，或管理员改了设置）改为设置值，改不回时启动失败。Vercel 不执行镜像的 ENTRYPOINT：创建或恢复后，平台经命令接口以 `sudo` 把 `/var/lib/opengent-runtime` 挂为 tmpfs（失败即启动失败，实例证书私钥不进入 Vercel 的快照），再分离启动 og-init（同一会话中已在运行时不重复）。og-init 启动后，平台通过独立命令将引导令牌写入 tmpfs，可在投递失败后补投。令牌文件位于 `identity/bootstrap-token`；不写进沙箱的创建参数（恢复时会重放）。
- **休眠为停止**：休眠停止当前会话，Vercel 自动快照文件系统（进程与内存丢失）；唤醒恢复为新会话（冷启动：运行中的进程会重启，Runtime Agent 以这次的令牌重新注册）。只有唤醒会恢复沙箱，机器详情、续期与出站同步都不会意外唤醒已休眠的实例（Vercel 只在显式 `resume=true` 时恢复）。
- **会话上限**：每次会话最长 24 小时。控制面每 5 分钟把运行中实例的剩余时长补到 1 小时，但不超过会话开始后 24 小时；到上限时 Vercel 停止沙箱（数据随快照保留），下一次进入实例时冷启动。上限前由控制面计划内重启（M7-5）：上限前 30 分钟起实例空闲时停止 + 恢复（冷启动，数据随快照保留），一直不空闲则上限前 5 分钟排空后强制重启并通知所有者（参数见下文"计划内重启的部署配置"）。控制面停止工作时沙箱最多 1 小时后被停止，不会持续计费。
- **快照丢失**：快照过期或在 Vercel 控制台被删除时实例无法唤醒（`snapshot is gone`），平台不会用空沙箱代替，从 OpenGent 快照重建；实例应有沙箱而平台上已没有时同样启动失败。
- **删除与最终清除**：删除沙箱（`deleteOrphanSnapshots=true`）后按沙箱名列出快照逐个删除，确认沙箱与快照都不存在才报告清除完成；1 分钟内确认不了或快照删除失败时报告 `DATA_CLEANUP_REQUIRED`，控制器重试，实例记录与配额保留到清除完成。没有独立卷：`KeepData` 的重建返回 `DATA_NOT_PROTECTED`。

### 出站

- tunnel 方式（默认）：网络策略为 `{allow: [平台主机名…, SNI], subnets: {deny: 红线网段}}`——默认拒绝，只按 SNI 放行平台地址，`subnets.deny` 拒绝 `169.254.0.0/16`、RFC 1918、`100.64.0.0/10`、`127.0.0.0/8`、`0.0.0.0/8`、`192.0.0.192/32`、`fc00::/7`、`fe80::/10`（Vercel 未写明默认是否拦截元数据与私有段，因此总是显式下发）。从不使用 `subnets.allow`。Agent 进程的出站经 CONNECT 入口由 Gateway 判定（D-061）。策略创建时就带上；已停止的沙箱先保存本次策略再恢复，运行中的会话不一致时整体替换。
- 出站方式 `platform`（可选）：部署开关 `sandbox.vercel_platform_egress`（`OPENGENT_SANDBOX__VERCEL_PLATFORM_EGRESS`，默认关闭）打开后，`vercel` 目标的机器详情才能选择"平台原生"。**只在该部署通过下文 platform 模式的一致性测试后打开**。翻译出的域名加入 `allow`（按 SNI，任意端口；明文 HTTP 与 CIDR 放行不下发，域名拒绝落在通配之内时丢弃该通配），公网 CIDR 拒绝与红线放进 `subnets.deny`；运行中的会话与沙箱的保存配置同时更新。没有拦截记录。
- 待真实核实：防火墙是否把 SNI 规则绑定到解析出的目的地址（否则任何人都能借放行的 SNI 连接任意 IP），沙箱解析器是否只应答放行的域名；`TestVercelConformance` 包含这两项探测。

### 验证

2026-10-24（M7-4）：没有 Vercel 账号，驱动按 Vercel 的 OpenAPI 与 `@vercel/sandbox` 3.9.0 编写；`TestVercelConformanceFake`（替身 `verceltest`：REST、VCR 与源仓库，经真实的实例注册与实例主动隧道）与 `TestVercelSandboxTarget`（接入、Hobby 不通过、镜像同步、持久沙箱与快照保留、休眠 / 唤醒以新令牌重新注册、清除后无快照）通过。以下**尚未在真实 Vercel 上验证**：VCR 推送认证与准备状态接口、`sudo` 挂载 tmpfs 与 og-init 的用户切换、出站隔离（含解析器与 SNI 伪造）、`billing.plan` 是否可读、唤醒耗时。

`TestVercelConformance`：设置 `OPENGENT_TEST_VERCEL_TOKEN`、`OPENGENT_TEST_VERCEL_TEAM_ID`、`OPENGENT_TEST_VERCEL_PROJECT_ID`、`OPENGENT_TEST_VERCEL_IMAGE`（控制面能拉取、含 linux/amd64 的 Runtime 镜像）与 `OPENGENT_TEST_VERCEL_PLATFORM_HOST`（沙箱访问测试平台用的公网**主机名**，例如 nip.io 形式或公网中继）时运行，可选 `OPENGENT_TEST_VERCEL_REGION`。覆盖凭据校验（含错误 Token）、镜像同步、创建、幂等、经实例主动隧道访问、出站隔离（M7-1 的全部负向检查）、停止后数据保留、冷启动后数据完整、删除与快照清除、续期与会话上限、沙箱解析器与 SNI 伪造探测；另设 `OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN`（与 `_METADATA_DOMAIN`、`_PRIVATE_DOMAIN`）时检查 `egress=platform` 的放行、红线与 60 秒内收紧。

## 计划内重启的部署配置（M7-5）

E2B 与 Vercel 目标上的运行中实例在会话上限前计划内重启（规则见 `spec-instance-state-machine.md`"沙箱单次运行上限前的计划内重启"）。控制面配置（启动时校验）：

| 配置（环境变量） | 默认 | 说明 |
| --- | --- | --- |
| `sandbox.e2b_session_cap`（`OPENGENT_SANDBOX__E2B_SESSION_CAP`） | `24h` | E2B 云（`hosting=saas`）目标一次运行的默认上限；`0` 表示不限，否则必须长于重启窗口。自托管目标默认不限；目标选项 `session_cap` 覆盖两者（见上文"单次运行上限"） |
| `sandbox.session_restart_window`（`OPENGENT_SANDBOX__SESSION_RESTART_WINDOW`） | `30m` | 上限前多久开始寻找空闲时机；必须长于强制余量 + 错开 |
| `sandbox.session_force_margin`（`OPENGENT_SANDBOX__SESSION_FORCE_MARGIN`） | `5m` | 上限前多久强制重启（至少 `1m`，留给排空、停止与平台快照）；实例响应的 `forced_restart_at` 按它计算 |
| `sandbox.session_idle_quiet`（`OPENGENT_SANDBOX__SESSION_IDLE_QUIET`） | `10m` | 判定空闲所需的无访问时长 |
| `sandbox.session_restart_jitter`（`OPENGENT_SANDBOX__SESSION_RESTART_JITTER`） | `10m` | 窗口起点按实例错开的最大时长，避免同时启动的实例一起重启 |
| `sandbox.session_max_restarts`（`OPENGENT_SANDBOX__SESSION_MAX_RESTARTS`） | `5` | 同一目标上同时进行的重启数上限（只限制空闲重启，强制重启不受限） |

强制重启的通知（平台设置，系统设置 → 沙箱实例，超级管理员，D-084）：`session_restart_notify_tenant_admins`（默认关闭）打开后强制重启的站内通知同时发给租户管理员；`session_restart_warning_minutes`（默认 0 = 不提醒，最大 240）大于 0 时，实例一直不空闲、进入强制时间前这么多分钟时提醒所有者一次（实例警告 `platform_session_restart_soon`，带 `forced_restart_at`；站内通知；审计 `warnInstanceRestart`；同一次运行只提醒一次）。

排查：审计 `restartInstance`（`actor_id=sandbox-session`，`mode=idle|forced`）；日志组件 `sandbox-session`（`session restart waits for an idle moment` 为 Debug，`session restart postponed: another operation is in progress` 为 Info）。实例详情显示会话上限、计划内重启与最迟强制重启时间（`session_deadline`、`planned_restart_at`、`forced_restart_at`）。

## 公网中继 opengent-relay（D-080）

平台不能对公网开放时，E2B 上的实例可以经公网中继访问平台（方案见 [plan-e2b-public-relay.md](../archive/plan-e2b-public-relay.md)）。组成：中继本体（`server/cmd/relay`）、签发命令 `opengent-server relay sign`、Gateway 内的连接器，以及按执行目标选择的"平台入口"。启用步骤：

1. 部署中继并签发证书（下文"中继主机部署"）；
2. Gateway 配置 `relay.peers`（下文"Gateway 连接器"）；
3. 控制面配置中继公布给沙箱的地址 `tunnel.relay_entry`（下文"按目标启用"）；
4. 租户管理员在机器详情（或接入向导）中把沙箱目标的平台入口改为"公网中继"（谁可以选择见下文"平台的中继设置"）。

### 平台的中继设置（管理员开关）

产品负责人将中继默认行为开放为平台开关（D-084），默认值保持原行为。平台级设置在 Admin Web"系统设置 → 公网中继"中修改（超级管理员，`GET/PUT /platform/relay-settings`，写审计 `updateRelaySettings`；保存在 `platform_settings.relay`，读取时无法识别的取值按默认值）：

| 设置 | 取值 | 行为 |
| --- | --- | --- |
| `platform_entry_chooser`：谁可以为沙箱目标选择平台入口 | `tenant_admin`（默认） | 租户管理员在自己的沙箱目标上选择直连或中继 |
| | `super_admin_only` | 只有超级管理员可以修改入口（两个方向都限制；入口不变的修改与直连新建不受影响）。租户管理员修改时 `403 PERMISSION_DENIED`（`details.reason=platform_entry_super_admin_only`），界面上入口只读 |
| | `by_plan` | 套餐开启 `allow_relay`（"套餐定义"页，默认关闭）的租户管理员可以选择中继，否则 `403`（`details.reason=relay_not_in_plan`）；改回直连始终允许。中继带宽由平台承担，按套餐开放 |
| `cert_renewal`：中继证书在线续期 | `auto`（默认） | 见下文"在线续期" |
| | `manual` | 见下文"在线续期"的人工确认模式 |

- 设置只约束之后的修改：收回权限或套餐开关后，已选择中继的目标与已有实例不变。超级管理员总是可以修改入口（经"进入租户视图"）。
- 目标接口返回 `sandbox.platform_entry_editable` 与 `sandbox.relay_selectable`，驱动列表返回 `relay_selectable`，界面据此禁用选项并说明原因；判断以服务端为准。
- 中继连接状态暂不在界面显示：会话状态只在各 Gateway 副本的内存与指标中，控制面没有可读的状态；继续按指标告警（下文"指标"与"Gateway 连接器"）。

### 按目标启用（`platform_entry`）

控制面配置（默认不启用；只描述"沙箱从哪里进来"，托管的 TCP 透传服务也填在这里）：

| 配置（环境变量） | 说明 |
| --- | --- |
| `tunnel.relay_entry.enroll_addr`（`OPENGENT_TUNNEL__RELAY_ENTRY__ENROLL_ADDR`） | 中继的注册端口，例如 `relay.example.com:8443` |
| `tunnel.relay_entry.hub_addr`（`OPENGENT_TUNNEL__RELAY_ENTRY__HUB_ADDR`） | 中继的 Hub 端口，例如 `relay.example.com:8444`；与注册地址必须同时填写 |
| `tunnel.relay_entry.credential_addr`（`OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR`） | 中继的代换端口，例如 `relay.example.com:8446`；平台启用了 `tunnel.credential_public_addr` 时必填，没有启用时不能填写 |

Helm 为 `tunnel.relayEntry.{enrollAddr,hubAddr,credentialAddr}`，Compose 为 `.env` 的 `OPENGENT_RELAY_ENTRY_{ENROLL,HUB,CREDENTIAL}_ADDR`。

- 目标的平台入口（`platform_entry`，`direct` 默认 / `relay`）在创建沙箱目标时或之后由租户管理员修改（`PATCH /targets/{id}`，写审计 `updateTarget`）。只用于沙箱平台目标（其他类型 `INVALID_ARGUMENT`）；部署没有配置 `tunnel.relay_entry` 时选择 `relay` 返回 `INVALID_STATE`（`details.reason=relay_not_configured`），界面上该选项不可选。
- 选择 `relay` 后，之后新建的沙箱得到中继的三个地址（`OPENGENT_TUNNEL_ENROLL` / `OPENGENT_TUNNEL_HUB` / `OPENGENT_CREDENTIAL_ENDPOINT`），驱动的出站放行也只放行这些地址（E2B 仍同时放行主机名与创建时解析出的 IPv4）。`tunnel.server_name`、CA 指纹与实例侧代码都不变。
- 生效时机：实例记录沙箱创建时使用的入口（`agent_instances.platform_entry`），暂停后恢复、重新拉起同一实例都沿用它；重建与恢复归档清除放置时一并清除，新沙箱按目标当前的入口创建。所以修改入口不影响已有实例，机器详情显示"N 个实例在重建前仍使用原入口"。迁移期间两种入口都要保持可用；E2B 没有独立数据卷，重建前提醒成员。
- 修改入口后已有实例的处理（目标级 `platform_entry_migration`，租户管理员在机器详情或创建时设置，写审计 `updateTarget`）：
  - `keep_until_rebuild`（默认）：如上，重建前沿用原入口，不提供批量重建。
  - `rebuild_on_next_wake`：沙箱记录了另一个入口的实例，下一次启动（`:start`）或唤醒（`:wake`、访问唤醒、定时任务唤醒、保持唤醒）时改为重建：返回的操作类型为 `rebuild`，先做重建前快照（`pre_rebuild`），再删除沙箱、按目标当前的入口新建并从快照恢复，与手动 `:rebuild` 相同（D-079 的数据保护同样适用），写审计 `rebuildInstance`（`reason=platform_entry_changed`）。重建期间实例状态为 `rebuilding`，与手动重建相同（触发唤醒的访问返回 `INSTANCE_WAKING`，之后的连接按状态矩阵等待重建完成）。不能安全重建时按原入口照常启动并发出实例警告 `platform_entry_rebuild_skipped`（`reason`：`snapshots_unavailable` 没有配置快照存储、`unfinished_recovery` 有未完成的恢复、`snapshot_quota_exceeded` 快照配额已满）。重建前快照失败时本次启动失败（`SNAPSHOT_FAILED`），下一次启动会再次尝试；要停止尝试，把目标改回 `keep_until_rebuild`。
- 已记录 `relay` 的实例在部署删除 `tunnel.relay_entry` 后无法启动（启动日志写明 `tunnel.relay_entry is not set`），恢复配置或把目标改回 `direct` 后重建。

中继运行在平台集群之外的公网主机上，监听三个服务端口与一个连接器端口，只透传 TCP，不终止平台 TLS，也不主动向外连接：

| 端口（默认） | 用途 |
| --- | --- |
| `listen.enroll` `:8443`、`listen.hub` `:8444`、`listen.credential` `:8446` | 沙箱连接，按端口对应注册服务、Tunnel Hub、凭据代换端点 |
| `listen.connector` `:7443` | 平台连接器（gRPC，mTLS），可用防火墙限制为平台出口地址 |
| `listen.metrics` `127.0.0.1:9464` | `/metrics`（Prometheus）与 `/healthz`（至少有一条连接器会话时 200，否则 503），不对公网开放 |

- 首次签发（线下，中继连不到平台）：
  1. 中继主机：`opengent-relay init --name hk-1 --csr-file hk-1.csr [--key-file …]` 生成 ECDSA P-256 私钥（默认 `/var/lib/opengent-relay/relay-key.pem`，0600，已存在时复用）与 CSR，stderr 打印 `spki_sha256`。私钥不离开中继。
  2. 把 CSR 拷到控制面，在控制面容器内签发（需要平台 CA 私钥，Gateway 与中继都不能做）：`opengent-server relay sign --name hk-1 --csr-file hk-1.csr --out hk-1.pem --ca-out platform-ca.pem`（Compose：`docker compose exec -T server opengent-server relay sign --name hk-1 < hk-1.csr > hk-1.pem`；Helm：`kubectl exec -i deploy/<fullname>-server -- opengent-server relay sign --name hk-1 < hk-1.csr > hk-1.pem`）。CSR 默认从 stdin 读、证书默认写到 stdout；`--ttl` 默认 `2160h`（24h–8784h）。stderr 打印证书序列号、到期时间、`spki_sha256` 与 `platform_ca_fingerprint`。证书只有 URI SAN `opengent://relay/<名称>`、只有 ServerAuth，名称只取 `--name`、忽略 CSR 的主题。每次签发写一条平台范围审计（`signRelayCertificate`，`resource_type=relay`，参数只有指纹、序列号与到期时间）；审计写不进数据库时不输出证书。
  3. 证书与 `platform-ca.pem` 拷回中继（`cert_file`、`platform_ca_file`；`platform_ca_fingerprint` 填上面打印的值）；核对 `init` 与 `sign` 打印的 `spki_sha256` 相同，再把它写进 Gateway 的 `relay.peers`。中继启动时校验证书链、名称格式与私钥是否一致。
- 运行：`opengent-relay serve [--config FILE]`。配置项见 `server/internal/config/relay.go`，环境变量前缀 `OPENGENT_RELAY_`，层级用双下划线（例如 `OPENGENT_RELAY_LISTEN__HUB`、`OPENGENT_RELAY_LIMITS__OPEN_TIMEOUT`，`OPENGENT_RELAY_ALLOW_CIDRS` 用逗号分隔）。必填：`server_name`（等于平台的 `tunnel.server_name`）、`platform_ca_file` 与 `platform_ca_fingerprint`（平台 CA 证书及其 DER 的 SHA-256，启动时比对）。
- 镜像：`deploy/docker/Dockerfile` 的 `relay` 目标（`registry.cn-hangzhou.aliyuncs.com/opengent/relay`），非 root，数据卷 `/var/lib/opengent-relay` 保存私钥与证书。
- 过滤与限额：先做来源检查（`allow_cidrs`；每个来源的新建速率 `limits.per_ip_rate` / `per_ip_burst`，默认 50/s、突发 200；每个来源并发 `per_ip_concurrent` 2000；全局并发 `max_concurrent` 20000；IPv6 按 /64 计为一个来源），再在 `hello_timeout`（5 秒）内只读取 ClientHello（最多 `max_hello_bytes`，16 KiB）：SNI 必须等于 `server_name`（不区分大小写），必须支持 TLS 1.3，注册与 Hub 端口的 ALPN 必须含 `h2`。检查期间中继不向沙箱写任何字节；通过后已读字节原样转发。没有可用的连接器会话、`open_timeout`（10 秒）内连接器没有回连、或连接器拒绝时直接关闭，不排队。转发中的连接两个方向都超过 `idle_timeout`（10 分钟，0 为不限）没有数据时关闭。
- 连接器端口只接受平台 CA 签发、名称为 `relay-connector` 的平台组件证书（`opengent://platform/relay-connector`），其他证书在 TLS 握手阶段被拒绝。
- 在线续期：中继证书剩余不到三分之一有效期时，中继在控制流上用同一把私钥请求续期。Gateway 只在以下条件都满足时签发：CSR 公钥的 SPKI 等于 `relay.peers[].spki_sha256`；名称取配置（不看 CSR）；当前证书剩余不到一半有效期；距该中继上次签发超过 10 分钟。签发写平台范围审计（`renewRelayCertificate`，`actor_id=gateway:<副本>`），审计写不进去就不交付证书（中继一小时后重试）。新证书原地写回 `cert_file`，私钥与指纹不变，Gateway 配置不用改。
  - 人工确认模式（中继设置 `cert_renewal=manual`）：Gateway 每次收到续期请求时读取设置，在上面的条件检查之后、签发之前登记续期申请（`relay_cert_renewals`，每个中继同时只有一条未结束的申请；重复请求只累计次数并更新 `last_requested_at` 与中继当前证书的到期时间，新申请写平台审计 `requestRelayCertificateRenewal`），回复中继"等待批准"，中继继续使用当前证书、一小时后重试。超级管理员在"系统设置 → 中继证书续期申请"中批准（`POST /platform/relay-cert-renewals/{id}:approve`，审计 `approveRelayCertRenewal`）后，中继下一次请求时签发，申请变为 `issued`（在线续期与 `relay sign` 都会结束该中继未结束的申请）；驳回（`:reject`）后中继下一次请求会登记新的申请，要停用中继应从 `relay.peers` 中移除。中继换了私钥（SPKI 变化）时已有的批准作废、回到待批准。读取设置或登记失败时不签发（`renewal could not be authorized`）。
  - 临近到期的告警：中继在剩余三分之一（90 天证书约 30 天）时开始请求，批准前证书照常到期，到期后中继整体断开。申请的当前证书剩余不到 14 天时界面突出显示，Gateway 记 `Error` 日志（`relay certificate expires soon and its renewal awaits approval`）；另按下文的 Gateway 指标 `opengent_gateway_relay_renewals_total{result="awaiting_approval"}` 与 `opengent_gateway_relay_cert_expiry_seconds`，或中继侧的 `opengent_relay_cert_expiry_seconds` 配置告警。也可以随时改用线下签发：在控制面运行 `opengent-server relay sign`（见上文"首次签发"），把证书拷回中继并重启。换私钥或吊销中继：重新 `init` / `sign`，更新 `relay.peers` 的指纹并重启 Gateway，旧中继随即被所有连接器拒绝。
- 指标：`opengent_relay_connector_sessions{peer}`、`opengent_relay_connections_total{service,result}`（`forwarded`、`sni_mismatch`、`bad_hello`、`rate_limited`、`cidr_denied`、`no_connector`、`open_timeout`、`rejected_by_connector`）、`opengent_relay_active_connections{service}`、`opengent_relay_bytes_total{service,direction}`（`upstream` 为沙箱到平台）、`opengent_relay_open_seconds`、`opengent_relay_cert_expiry_seconds`。日志只有连接元数据：会话上下线为 `Info`，逐连接为 `Debug`，拒绝按服务与原因每分钟汇总一条 `Warn`。

### 公网中继真实环境验收摘要

2026-10-30 已在私网 Compose 控制面 + 公网 `deploy/relay/` + E2B 云（`hosting=saas`、`platform_entry=relay`）环境完成全链路验收（含 8443/8444/8446/7443 抓包核验仅见 TLS、休眠唤醒与中继/Gateway 重启自动重连）；完整流水见 [acceptance-logs-2026-10.md](../archive/acceptance-logs-2026-10.md#公网中继真实环境验收2026-10-30)。前置：租户套餐需开启 `allow_saas_sandbox`，E2B 云目标需填 `region` 与 `data_processor`。

### 中继主机部署（`deploy/relay/`）

`deploy/relay/` 提供两种运行方式，共用配置模板 `relay.env.example`（只有 `OPENGENT_RELAY_SERVER_NAME`、`OPENGENT_RELAY_PLATFORM_CA_FINGERPRINT` 必须填写，其余为默认值）：

- `docker-compose.yml`：镜像 `registry.cn-hangzhou.aliyuncs.com/opengent/relay:${OPENGENT_RELAY_IMAGE_TAG:?...}`（必填，例如 `OPENGENT_RELAY_IMAGE_TAG=v0.1.15`，固定与平台控制面一致的版本标签），发布 8443 / 8444 / 8446 / 7443，指标与 `/healthz` 只发布到主机 `127.0.0.1:9464`；`./data` 挂载为 `/var/lib/opengent-relay`；只读根文件系统、`cap_drop: ALL`、`restart: unless-stopped`、2 CPU / 1 GiB、`nofile` 65536。健康检查运行 `opengent-relay health`（请求本机 `/healthz`），没有 Gateway 连接器会话时为 unhealthy，只作提示，不会触发重启。沙箱经 IPv6 访问而容器没有 IPv6 时，Docker 用户态代理会改写来源地址（每 IP 限额与 `allow_cidrs` 失效），改用 `network_mode: host`。
- `opengent-relay.service`：systemd 单元，直接运行静态二进制 `/usr/local/bin/opengent-relay`（`make build` 的 `bin/relay`，或从镜像取出：`docker create` 后 `docker cp <容器>:/usr/local/bin/opengent-relay .`），用户 `opengent-relay`，配置 `/etc/opengent-relay/relay.env`，状态目录 `/var/lib/opengent-relay`（0700）；配置无效（退出码 2）时不重启。

端到端步骤（以 Compose、中继名 `hk-1` 为例；systemd 方式把 `docker compose run --rm -T relay` 换成 `sudo -u opengent-relay opengent-relay`）：

1. 中继主机：`cp relay.env.example relay.env`，设置版本标签（例如 `export OPENGENT_RELAY_IMAGE_TAG=v0.1.15` 或写入同目录 `.env`），`install -d -m 0700 -o 65532 -g 65532 data`（镜像以 65532 运行），然后 `docker compose run --rm -T relay init --name hk-1 > hk-1.csr`，记下 stderr 的 `spki_sha256`。
2. 控制面：按上文"首次签发"运行 `opengent-server relay sign --name hk-1`，得到 `hk-1.pem`、平台 CA 证书（`--ca-out`）与 stderr 中的 `spki_sha256`、`platform_ca_fingerprint`；核对 `spki_sha256` 与第 1 步相同。
3. 中继主机：`install -m 0644 -o 65532 -g 65532 hk-1.pem data/relay.pem`、`install -m 0644 platform-ca.pem data/platform-ca.pem`；在 `relay.env` 中填写 `OPENGENT_RELAY_SERVER_NAME`（平台的 `tunnel.server_name`）与 `OPENGENT_RELAY_PLATFORM_CA_FINGERPRINT`。
4. 启动：`docker compose up -d`；日志出现 `relay started`（带证书到期时间）。防火墙对公网开放 8443 / 8444 / 8446，7443 只放行平台出口地址。
5. Gateway：按下文"Gateway 连接器"配置 `relay.peers`（`hk-1@<中继主机>:7443#<spki_sha256>`；Helm 见 [ops-deploy-helm.md](ops-deploy-helm.md)"公网中继连接器"，Compose 见 `deploy/compose/.env.example` 的 `OPENGENT_RELAY__PEERS`）与 `relay.enroll_upstream`，重启 Gateway；`curl -s 127.0.0.1:9464/healthz` 返回 `ok`，容器变为 healthy。
6. 控制面：按上文"按目标启用"配置 `tunnel.relay_entry`（中继的 8443 / 8444 / 8446 地址），重启控制面。
7. 租户管理员把沙箱目标的平台入口改为"公网中继"；之后新建的沙箱经中继连接平台。

证书续期在线完成（写回 `data/relay.pem`），不需要人工操作；换私钥或吊销见上文"在线续期"。

### Gateway 连接器

连接器运行在每个 Gateway 副本内，只在配置了 `relay.peers` 时启用；只需要出站访问中继的连接器端口，不新增任何对外端口。

| 配置（环境变量） | 默认 | 说明 |
| --- | --- | --- |
| `relay.peers`（`OPENGENT_RELAY__PEERS`） | 空（不启用） | 环境变量写作 `名称@host:port#指纹`，多个中继用逗号分隔；配置文件中写成 `name` / `addr` / `spki_sha256` 列表。名称与 `--name` 相同，指纹是 `relay sign` 打印的 `spki_sha256` |
| `relay.enroll_upstream`（`OPENGENT_RELAY__ENROLL_UPSTREAM`） | 无，启用时必填 | 控制面注册服务（Compose `server:8443`，Helm `<fullname>-enroll:8443`），注册流量 TCP 透传，TLS 由注册服务终止 |
| `relay.connections_per_peer` | `2` | 每个副本到每个中继的连接数（1–16） |
| `relay.max_streams` | `2048` | 每条连接同时承载的数据流上限（1–65535），超出时拒绝，中继随即关闭该沙箱连接 |
| `relay.cert_ttl` | `2160h` | 在线续期签发的中继证书有效期 |
| `relay.replica` | 主机名（Pod 名） | 中继日志与指标中的副本名 |
| `relay.metrics_listen_addr` | 空 | 非空时提供连接器的 `/metrics`，只在内网开放 |

- 校验中继：TLS 1.3；中继证书必须由平台 CA 签发、URI SAN 是 `opengent://relay/<名称>` 且名称等于配置、SPKI 等于配置的指纹。任一不符时握手失败，日志 `relay connection failed` 写明原因（`relay name mismatch`、`SPKI fingerprint mismatch: relay presents …, configured …`、链校验失败）。连接器自己的 `relay-connector` 证书由 Gateway 用平台 CA 就地签发，只在内存中，24 小时有效、到期前自动换新。
- 转发：中继只能请求注册、Hub、代换三种服务的枚举。Hub 与代换端点的连接经进程内 listener 交给 Gateway 现有的 TLS 服务（实例证书 mTLS 照常由 Hub / 代换端点终止）；注册透传到 `enroll_upstream`；Gateway 没有监听代换端点（`tunnel.credential_listen_addr` 为空）时拒绝代换连接。中继声明的沙箱地址只出现在日志（`relay_client_addr`）里，不参与鉴权或限流。
- 会话：keepalive 30 秒探测、10 秒超时；断开后按退避重连（1 秒起、上限 30 秒、带抖动）；连续 5 分钟没有任何会话时记一条 `Error` 日志（`relay connector has no session to any relay`），需要人工检查中继、平台出口与指纹。Gateway 退出时先发 `Drain`（中继不再分配新连接），最多等 5 秒让已有数据流结束。
- 指标（`relay.metrics_listen_addr`）：`opengent_gateway_relay_sessions{peer}`、`opengent_gateway_relay_streams{service}`、`opengent_gateway_relay_open_total{service,result}`（`forwarded`、`max_streams`、`unknown_service`、`upstream_unavailable`、`stream_failed`）、`opengent_gateway_relay_renewals_total{peer,result}`（`issued`、`refused`、`awaiting_approval`）、`opengent_gateway_relay_cert_expiry_seconds{peer}`（连接器在握手与续期时看到的中继证书剩余有效期）。

排障：

| 现象 | 检查 |
| --- | --- |
| 中继 `/healthz` 503、`no_connector` 增加 | Gateway 日志 `relay connection failed` 的原因；Gateway 能否访问中继 `:7443`（防火墙只放行平台出口地址时核对出口）；中继日志中连接器证书被拒（平台 CA 不一致） |
| `SPKI fingerprint mismatch` | 中继换过私钥（重新 `init`）：重新 `sign` 并更新 `relay.peers` 的指纹 |
| 注册经中继失败、Hub 正常 | `relay.enroll_upstream` 是否可达；`opengent_gateway_relay_open_total{service="enroll",result="upstream_unavailable"}` |
| `max_streams` 增加 | 调大 `relay.max_streams` 或 `relay.connections_per_peer`，或增加 Gateway 副本 |
| 中继日志 `relay certificate renewal refused by the platform`（`awaits approval`） | 中继设置为人工确认：在"系统设置 → 中继证书续期申请"中批准，或改回自动续期 |

## 多云与扩展驱动四级准入台账（D-154）

除上述 6 个内置直连驱动（`Stage 3`）外，平台已注册 **25 个扩展驱动**（总计 31 个注册驱动），按 [D-154](../design/decisions.md) 与 [plan-multi-cloud-providers.md](../design/plan-multi-cloud-providers.md) 执行四级准入：`Stage 1` 仅代表协议替身通过 `providertest.Run` + `EgressHarness` + 迁移句柄与脱敏契约，**不等同于真实云环境或云账单验收**；生产模式（`mode=production`）下 7 个调度与管理入口一律由 `domain.RequireProductionSchedulable` 阻断非 `Stage 3` 驱动（`DRIVER_STAGE_NOT_PRODUCTION_READY`），超级管理员并可经 `platform_settings.quarantined_drivers` 秒级熔断任意驱动（`DRIVER_QUARANTINED`）。

| 家族 | 驱动键 | 轨道 / 计费停机模式 | 当前阶段 | 晋升 Stage 3 真机前必过项 |
| --- | --- | --- | --- | --- |
| 原生沙箱直连（11） | `modal`, `cloudflare`, `sprites`, `railway`, `instabox`, `agent37`, `microsandbox`, `freestyle`, `boat`, `boxd`, `cubicle` | Track 1 / `managed_sandbox` | `Stage1_FakeVerified` | 真机 `providertest.Run` + 非 `report-only` `EgressHarness` + 2 次冷启唤醒 + 账单与零残留回收实证 |
| 聚合路由（1） | `computesdk`（19 非 `troubled` 静态子后端，硬拒 12 `troubled` 与动态 `/market`） | Track 1 / `managed_sandbox` | `Stage1_FakeVerified` | 逐个子后端完成 Stage 2–3 真机与出站红线验收（已与内置重叠的 `daytona`/`e2b`/`vercel` 除外） |
| 公有云 VM — 停机免算力费（7） | `aliyun-ecs`, `tencent-cvm`, `volcengine-ecs`, `huaweicloud-ecs`, `aws-ec2`, `gcp-gce`, `azure-vm` | Track 2A / `deallocated_storage_only`（`idle_sleep_saves_compute=true`，`IsBYOCVM=true`） | `Stage1_FakeVerified` | 预制禁 IMDS 镜像 + `NoCloud` Ed25519 主机密钥 + `tokendrop.sock` + `opengent-netguard` + 真实停机停计费（Azure 强制 `Deallocate`）与删盘零残留实证 |
| 公有云 VM — 关机全额计费（4） | `hetzner`, `digitalocean`, `vultr`, `linode` | Track 2A / `powered_off_full_rate`（`idle_sleep_saves_compute=false`，`IsBYOCVM=true`） | `Stage1_FakeVerified` | 同上；维持 `idle_sleep_saves_compute=false` 按常驻主机披露，不纳入休眠省钱比价 |
| 容器化 GPU（2） | `vastai`, `runpod` | Track 1 / `managed_sandbox`（持久卷 + 强制 `VerifyTmpfsMount`） | `Stage1_FakeVerified` | 真机验证三目录 `tmpfs`（`<=16 MiB` `rw,nosuid,nodev,noexec`）、`0700 0:0 /var/lib/opengent-control` 与非 `report-only` `EgressHarness` |

### Track 2A `cloudvm` BYOC 与 `gpucontainer` 接入运维红线

- **零 IMDS 与零 TOFU**：`cloudvm` 基础镜像构建期必须清空 `/etc/ssh/ssh_host_*` 并由 `NoCloud` 的 cloud-init 原生 `ssh_keys` 在 `ssh_deletekeys: true` 之后安装每 placement 独立 Ed25519 主机密钥；启用 `Before=network-pre.target` 的 `opengent-netguard.service` 永久阻断 `169.254.0.0/16`、`100.64.0.0/10`（含 `100.100.100.200/32`）、`fd00:ec2::254/128`、`fd20:ce::254/128`、`fe80::/10` 与私网，并通过 `opengent-runtime-mounts.service` 与 `opengent-tokendrop.service` 保证每次冷启/保盘唤醒均重建三处 `tmpfs` 与 `/run/opengent/tokendrop.sock`。控制面每 placement 预生成 Ed25519 主机密钥按精确 placement ID 持久化至 `sandbox_instance_placements`/`sandbox_creation_intents` 并经本地块 `NoCloud` 注入后立即清零私钥内存；SSH 投递按 `TokenDropAllowedCIDRs` 开关临时投递窗口（`tokendrop-window/open` → `ssh.FixedHostKey` + `tokendrop.sock`［`0660 root:og-tokendrop`、`SO_PEERCRED`、单行 JSON ≤ 512B］→ `defer close`）。注：VM 基础镜像内 `og-tokendrop-client`、`cmd/og-init tokendrop-serve` 打包接线与服务端配置注入生产控制面出口 `/32` `TokenDropAllowedCIDRs` 为 Stage 2 真机前置项。
- **BYOC 扩容与销毁权限（D-149）**：新建付费 VM 必须由目标显式设置 `extra_options.allow_auto_provision_vms=true`（唤醒已有停机 VM 无需此项）；`data_class=ephemeral` 绝不触发 BYOC 新开付费 VM；Azure VM 停机必须执行 `Deallocate`（裸 `PowerOff` 仍计全额费，驱动直接报错拦截）；`Delete(KeepData=false)` 全部路径强制分别校验 VM 与独立磁盘接口（`/v1/vms/{id}/disks`，要求 HTTP 200 与显式非 `null` 磁盘数组）均缺席（缺少磁盘证据、空响应或存在孤儿磁盘一律 Fail-Closed，条件删除前置契约接入前 `SupportsAtomicConditionalBYOCDelete` 保持 `false`）；租户自有 BYOC 物理销毁仅允许该租户 `tenant_admin` 确认，平台超管禁止代为物理销毁租户 BYOC。
- **GPU 容器三目录 `tmpfs` 强校验**：`vastai` 与 `runpod` 共享宿主容器在 `Ensure` 与独立 `DeliverToken` 均必须绑定已确认的真实容器句柄（发现缺失或启动后句柄变化即 Fail-Closed，绝不回退 `inst.ID` 别名），且必须通过 `/var/lib/opengent-runtime`、`/run/opengent/secrets`、`/run/opengent/t3-ephemeral`（`tmpfs` `<=16 MiB` `rw,nosuid,nodev,noexec`）及 `/var/lib/opengent-control`（持久非 `tmpfs`）校验，失败时 Fail-Closed 拒投递令牌。

## 真实账号验收边界与运维注意

2026-10-28 免费账号实测（E2B 云与 Daytona 的实例全生命周期、自定义镜像拉取、M7-5 会话上限空闲/强制轮换与出站红线；Vercel Hobby 按预期拒绝、Pro/Enterprise 付费生命周期与 VCR 尚未真机验收）的完整流水见 [acceptance-logs-2026-10.md](../archive/acceptance-logs-2026-10.md#沙箱平台免费账号与出站红线验收2026-10-28)。当前持续适用的运维注意：

- **E2B 云 MMDS 红线**：Firecracker MMDS（`169.254.169.254:80`，返回 HTTP 401）不受 `denyOut` 约束，因此保持 `OPENGENT_SANDBOX_E2B_PLATFORM_EGRESS` 默认关闭，不要对 E2B 云目标启用 `egress=platform`（一致性测试以 `OPENGENT_TEST_EGRESS_REPORT_ONLY="cloud metadata"` 仅报告该项）。
- **Daytona 隧道排查**：若偶发成员进入实例卡在"正在连接…"且服务端报 `node is not connected`，先保留实例，从 Daytona 控制台或 Toolbox 检查沙箱内 `/var/log/opengent-init.log` 与 Runtime Agent 日志，并对照 Gateway 的 `instance tunnel disconnected` / `connected` 时间线。
- **外部资源清理**：平台删除沙箱目标时不会删除上游平台已创建的 E2B 模板或 Daytona snapshot / `opengent-t-<租户>` 镜像仓库条目，下线目标后需在对应云控制台按需手工清理。

## R6 OpenSandbox 三目录、身份与新旧脚本矩阵

OpenSandbox 的三项受管目录必须在每个沙箱的实际 mount namespace 中独立存在，并由两段受管脚本共同维护。

- `/var/lib/opengent-runtime` 使用 `0700`、`10002:10002`，保存实例身份与由 `og-runtime` 读取的引导令牌。
- `/run/opengent/secrets` 使用 `0700`、`10001:10001`，只承载 T3 运行期的短期密钥注入。
- `/run/opengent/t3-ephemeral` 使用 `0700`、`10001:10001`，只承载 T3 临时密钥存储材料。

三个目录都必须是独立的真实 `tmpfs`，容量大于 0 且不超过 16 MiB，并带有 `rw,nosuid,nodev,noexec`。脚本会拒绝符号链接、异常子挂载、非 tmpfs、超限容量、只读挂载、错误用户或错误属主。预挂载成功后，启动脚本和投递前校验脚本都会重新核对实际状态，发现历史错误权限时先校正再复核。

启动脚本在 OpenSandbox 创建入口执行。自定义入口会被受管前置包装，不能绕过三目录校验。令牌投递脚本在每次令牌写入前执行。令牌只通过 OpenSandbox execd 的 stdin 文件上传进入 `/var/lib/opengent-runtime/identity/bootstrap-token`，文件要求 `0600`、`10002:10002`、单链接。令牌不进入创建请求环境变量、命令参数、日志或持久卷。

### 创建、暂停恢复与重登记

创建、已有运行沙箱的补投、暂停恢复、Pending 或 Resuming 等待完成后的补投，以及有界重试都要绑定同一实例、租户、项目、目标和运行代次。控制面通过 `Driver.WithDispatch` 在每次副作用前开启短事务，复验实例和目标修订号、操作尝试、取消状态及 fencing 序号。校验事务提交后才发起网络请求。OpenSandbox 侧用 `EnsureWithToken` 将发现、恢复或创建与令牌投递保持在一次驱动操作内，避免两次查询之间选中替换资源。

恢复前必须同时确认当前授权、租户与实例归属、运行代次、三目录实际就绪状态、T3 进程回执、实际配置和撤销状态。缺少任一证明时继续阻断。仅修正目录属主不能代替进程回执，也不能强停仍存活的 T3 进程。

升级时先停用旧启动和投递副本，关闭旧投递入口及凭据，排空在途命令和重试。隔离脚本验证中，新启动后再执行旧投递的两组目录权限均再次降级。恢复前重新查询三项就绪状态、实际配置和进程回执，核对归属与当前代次，再开放新投递。回退时也要执行同样的检查。

### 运行时故障定位

1. 从控制面记录的实例、租户、项目、目标和运行代次开始核对 OpenSandbox 元数据。缺少或冲突的 `opengent.instance`、`opengent.tenant`、`opengent.project` 或 `opengent.target` 时停止操作并人工核验。
2. 在目标沙箱的实际 namespace 中检查 `stat -c '%a:%u:%g'`、`stat -f`、`/proc/self/mounts` 与 `/proc/self/mountinfo`。不要只检查 OpenSandbox 控制面响应。
3. 先检查 T3 `OpStatus` 的 `RuntimeIdentityReady`、`SecretInjectionReady`、`T3EphemeralReady`、当前进程启动代次和运行回执，再决定是否允许重登记。
4. 失败重试必须重新查询归属、代次、授权、目录和进程状态。传输异常只允许有限次重试，超过上限保留未确认状态和清理意图。
5. 持久卷由 OpenSandbox 1.1.1 保留。删除计算资源不等于数据清除。最终清除需要后端卷清理证据，驱动继续报告 `DATA_CLEANUP_REQUIRED`，不以无沙箱响应推断卷已清除。

### 隔离 Linux VM 的新旧脚本矩阵

在隔离 Linux VM 中准备与目标 Runtime 同代且包含 `agent` UID 10001、`og-runtime` UID 10002 的本地镜像，不要使用生产凭据。运行真实脚本矩阵：

```sh
cd server
OPENGENT_OPENSANDBOX_MATRIX_IMAGE=<local-runtime-image> \
  env -u OPENGENT_TEST_DATABASE_URL \
  go test ./internal/provider/sandbox/opensandbox \
  -run '^TestOpenSandboxLinuxNewOldScriptMatrix$' -count=1 -v
```

矩阵覆盖新启动加新投递、新启动加旧投递、旧启动加新投递和新启动加连续两次新投递。预期结果是三项新路径通过，新启动加旧投递失败并保持失败状态可见。该测试使用独立 tmpfs、无网络、只读根文件系统、无特权和受限能力运行，不连接外部 OpenSandbox 服务。
