# M2 执行计划：K8s / K3s 目标、统一 Provider 与沙箱平台、数据可靠性

> 状态：已完成
> 最后核对：2026-10-19（M2 全部任务与完成标准第 1–7 项通过，移入 archive；有效内容已在 `runtime/` 的 arch-provider、arch-egress、ops-k8s-target、ops-sandbox-target、ops-deploy-helm 等文档中）
> 关联代码：server/cmd/operator/、server/internal/provider/、server/internal/lifecycle/、server/internal/tunnel/、server/internal/gateway/、server/internal/runtimeagent/、server/internal/oginit/、server/proto/tunnel/v1/、deploy/

本文把需求文档（`prd-opengent.md`）§17.1 中的 M2 阶段拆成可执行的任务。需求与验收口径以 PRD 为准（§8.1 统一 Provider 接口、§8.3 Kubernetes 目标、§8.6 沙箱与出站、§8.8 沙箱平台接入、§5.3.7 快照重建恢复、§7.5 隧道与多副本、§14 非功能需求），工程约定以 `AGENTS.md` 为准；Provider 接口与 `Capabilities` 见 `plan-execution-runtime.md` 第 1 节，K8s 资源映射的初版设计见第 3 节；沙箱平台的评估与接入门槛见 `research-sandbox-providers.md`（D-046）。M2 的前置是 M1a（已完成），可与 M1b、M3 并行；M3 的 R6（排空）已在 M2 之前完成，快照一致性直接复用。

## 〇、进度

| 编号 | 状态 | 代码 / PR | 说明 |
| --- | --- | --- | --- |
| U1 | 已完成 | 主仓库 PR #52 | `lifecycle.Provider`（Ensure / Stop / Delete 异步下发、Dial、Capabilities）与共享类型 `internal/provider`；节点型实现 `provider/node` 包装原有的 EnsureInstance / StopInstance / DeleteInstance 控制消息与 `OpenStream`；控制器经 `Options.ProviderFor` 按实例选择实现，默认用 `Options.Nodes` 包装。现有测试未改断言全部通过；节点级的出站策略消息仍经 `NodeControl`。调度器与 Gateway 依据能力声明工作随 U3 / U5 完成 |
| U2 | 已完成（Docker、K8s 模式 A 与模式 B） | 主仓库 PR #53 | `provider/providertest`：同一张用例表（能力声明、创建、同一次尝试重复下发幂等、`Dial` 到 Runtime Agent、写入家目录与 Workspace、停止后保留、再启动数据完整、删除后无残留），快照 / 恢复在 S3 / S4 前显式跳过；`TestProviderConformanceDockerNode` 经真实 Tunnel Hub 驱动真实 Node Agent（Docker）通过。后续 K8s 模式 A / B 与沙箱驱动各自提供 Harness；K8s 模式 A：`TestProviderConformanceKubernetesOperator`（`OPENGENT_TEST_KUBECONTEXT`，平台与 Operator 在测试进程中、实例在真实集群上）在 OrbStack K8s 1.36 上全部通过（快照 / 恢复同样跳过），主仓库 PR #66；模式 B 随 B2。2026-10-19 补模式 B：`TestProviderConformanceKubernetesAPI`（TunnelOnly 的 Operator + 控制面 `RunPlatformReconciler`）在 OrbStack Kubernetes 上通过，与模式 A 同进程运行时需要关闭控制器名称的全局唯一检查（Operator 与平台调和器一致；完成标准第 4 项） |
| K1 | 已完成 | 主仓库 PR #54 | CRD `AgentInstance`（`opengent.io/v1alpha1`，controller-gen 生成 DeepCopy 与 CRD，接入 `make gen`）；`provider/k8s` 纯函数渲染命名空间（`og-<租户>-<项目>`、Pod Security baseline、ResourceQuota）与实例资源（引导 Secret、PVC、Headless Service、NetworkPolicy、StatefulSet），加固与 Docker 目标一致；golden 测试；`OPENGENT_TEST_KUBECONTEXT` 集成测试在真实 API Server（OrbStack K8s 1.36）上验证 CRD 校验、资源被接受、Pod 通过 baseline、启停只改副本数。`runAsNonRoot` 的取舍见第六节第 9 项 |
| S1 | 已完成 | 主仓库 PR #55 | `internal/objectstore`（`minio-go`，只用通用 S3 操作）：租户 / 平台作用域与键校验（跨租户、`..`、空段一律拒绝）、读写与元数据、未知大小的流式分片上传、按前缀列举、幂等删除、预签名 PUT / GET；`config.ObjectStore`（Endpoint、HTTPS、区域、桶、凭据、寻址风格、自定义 CA、预签名有效期）；Compose 可选 `objectstore` 服务（PGSTY Silo，D-049）。兼容用例在 Silo 上通过；阿里云 OSS 等真实服务的同一用例（`OPENGENT_TEST_S3_*`）待提供凭据后运行。控制面接入随 S2 |
| H1 | 已完成（多副本 Gateway 随 H2） | 主仓库 PR #56 | `deploy/helm/opengent`：server（可多副本，迁移加 PostgreSQL advisory lock）、Gateway、自带 PostgreSQL 或外部数据库、可选 Silo / 外部 S3、Ingress、节点注册与隧道的 TCP Service；密钥与 CA 首次生成、升级沿用（`lookup`，`pki.LoadCA` 增加 PKCS#1 / SEC1 私钥）；initContainer 等待数据库与迁移。OrbStack Kubernetes 1.36 安装 0 重启、登录通过、升级后 CA 与密钥不变。Gateway 多副本随 H2；Redis 子 Chart 随 H2 |
| K2 | 已完成 | 主仓库 PR #58 | `cmd/operator` + `internal/operator`：Lease 选主，主副本用注册令牌注册（身份存 Secret `opengent-operator-identity`）并以整个集群为一个节点连接 Tunnel Hub，复用节点控制消息（EnsureInstance 新增 `project_id`，NodeInfo 新增 `cluster`）；`provider/k8s` 的 `Reconciler` 与 `Cluster`（模式 B 共用）把指令写成 `AgentInstance` 并按尝试编号回报；控制面允许 `kubernetes` 目标，安装命令为 Helm；Operator Chart `deploy/helm/opengent-operator` 与镜像目标 `operator`（D-051）。OrbStack K8s 1.36 上平台 Chart + Operator Chart：安装后 5 秒目标 `Ready`；真实 Runtime 镜像实例约 12 秒 `running`，停止 / 启动 / 休眠 / 唤醒 / 删除 / 清除通过；删除主副本后新主接管，实例 Pod 与资源不重复。集群明细的存储与展示、接入向导留给 K5，出站代理留给 N1，空的租户 + 项目命名空间暂不回收 |
| H3 | 已完成 | 主仓库 PR #59 | 镜像目标 `operator` 随 CI `images` 发布到阿里云；阿里云个人版仓库拒绝 Helm OCI 制品，因此 Operator Chart 打包进 Gateway 镜像，由 `/install/opengent-operator.tgz` 提供并与平台同版本；K8s 安装命令先用 `curl` 下载再从本地文件安装（helm 直接装 URL 会因本机仓库缺少索引缓存失败），`tunnel.operator_chart` 可改为自有仓库并按 `version.ChartVersion` 固定版本（D-052）。CI 不可用期间手动发布了 `229dbb3` 的五个多架构镜像，在 OrbStack 上用平台 Chart（`image.tag=229dbb3`）+ 新格式安装命令（下载 Gateway 中的 Chart、拉取已发布的 `operator` 镜像）验证目标 `Ready`。`opengent/operator` 仓库已由产品负责人改为公开（匿名拉取已验证）。平台 Chart 发布到 GitHub Releases（第六节第 10 项，D-054） |
| S2 | 已完成（创建移到 S4） | 主仓库 PR #60 | `snapshots` 表（租户 / 项目 / 实例 / 所有者、类型、状态、对象键、密文大小、被封装的数据密钥、Runtime 版本、操作，RLS）；`GET /instances/{id}/snapshots`（倒序游标分页）、`GET /instances/{id}/snapshots/{snapshot}`、`DELETE …`（先标记 deleting 再删对象与记录，对象存储不可用时可重试）；快照密文大小计入三级 `storage_gib`（`domain.CheckSnapshotQuota` 供创建时使用）；语义见 `docs/runtime/spec-snapshots.md`。`POST /instances/{id}:snapshot` 需要实例侧打包（S3）与快照状态机（S4）才能执行，随 S4 一起交付，避免上线一个只会卡住的操作 |
| H2 | 已完成 | 主仓库 PR #61 | `internal/cache`（进程内 / Redis，比较后续期与删除）；Hub 维护隧道归属（45 秒 TTL、15 秒续期、会话结束比较后删除）；`tunnel.Router` 让任一副本到达任意节点（本地 Hub 或以平台证书转发到持有副本，转发不再转发）；控制面的 NodeControlService 与实例代理都经 Router；Helm：`gateway.replicas > 1` 要求 Redis（外部地址或自带 Valkey），副本以 Pod IP 登记（D-053）。OrbStack K8s 上 2 副本 + Valkey + Operator：经非持有副本发送控制消息并打开到实例的数据流成功；删除持有副本后归属切换，两个副本仍可达，停止 / 启动正常 |
| U3 | 已完成 | 主仓库 PR #63 | 一次性引导令牌（`instance_tunnel_tokens`，哈希、30 分钟、单次使用，RLS）由生命周期在 Provider 声明 `access=instance-tunnel` 时随 Ensure 签发；注册服务兑换令牌签发实例证书（URI SAN `opengent://instance/<ID>`）并登记序列号，只有最新证书能连接、实例删除后拒绝并结束会话；Hub 以实例 ID 为会话键，只允许本实例的数据流与事件（越界即关闭）、只下发数据流与出站策略；Runtime Agent 有引导令牌时主动连入（`runtimeagent.RunInstanceTunnel`）；Gateway 对没有节点的实例以实例 ID 为隧道键；`provider/instancetunnel` 供沙箱驱动的 `Dial` 使用。集成测试：Gateway 经实例隧道访问没有节点的实例，令牌重用 / 过期 / 伪造、旧证书、删除后连接全部被拒，跨租户读写令牌被 RLS 拒绝 |
| K4 | 已完成 | 主仓库 PR #58 / #66 | 休眠（副本 0、PVC 保留）、唤醒、重启、停止、删除与到期清除在 K2 验收中通过；排空（R6）与配置下发经 `Provider.Dial` 到达实例 Runtime Agent，由 K8s 一致性测试的 Dial 用例覆盖。真实 T3 上的 R6 用例已在 K3 的 OrbStack 验收中通过，E2 在家用测试机上通过 |
| K5 | 已完成（模式 A） | 主仓库 PR #64 | `targets.type=kubernetes` 的注册与 Helm 安装命令（K2 / H3）；集群信息保存在 `target_nodes.cluster` 并经节点接口返回；调度器按实例规格的 `allowed_target_types` 选择 K8s 目标、以集群容量判断（K2 验收）；Admin Web 接入向导支持 Kubernetes（安装命令、Operator 连接 / 集群就绪进度），机器详情显示集群版本、节点、StorageClass、RuntimeClass，K8s 机器接入后不再添加节点；Playwright 用例覆盖向导与集群明细。模式 B 的向导随 B1 |
| N1 | 已完成 | 主仓库 PR #65 | Operator Chart 部署代理 DaemonSet + Service（`internalTrafficPolicy: Local`，端口映射到非特权端口）；Operator 把 `EgressPolicy` 换成实例 Pod 地址写入 ConfigMap，代理直接 watch（即时生效）；实例 DNS 指向代理 Service，NetworkPolicy 只放行代理端口；拦截记录由 Operator 跟随代理日志上报；`egress.BlockBatcher` / `BuildPolicyFile` 由 Node Agent 与 Operator 共用。OrbStack 上真实实例通过负向验收（白名单外域名、直连 IP、元数据、集群 DNS 均不可达，白名单内 DNS 引流与 CONNECT 可用，拦截写入 `egress_blocks`）。限制：直连 IP 被 NetworkPolicy 丢弃，不产生拦截记录 |
| S3 | 已完成 | 主仓库 PR #67 | `internal/snapshot`：tar + zstd 打包与安全解包（`os.Root`，拒绝穿越、设备、硬链接，去掉 setuid）、分块 AES-256-GCM（截断 / 重排 / 替换 / 拼接可检测）、固定大小分段；og-init 新增 `stop_runtime`、`pack_volumes`、`unpack_volumes`（以 agent 身份运行 `snapshot-pack` / `snapshot-unpack`，分帧的流）；Runtime Agent 新增 `POST` / `GET /v1/snapshot`、`/v1/restore` 异步任务，经出站代理用预签名地址直传（D-055）。往返集成测试：加固容器中的真实 og-init 与 Runtime Agent 打包、加密、分段上传到 Silo，对象只有密文，错误密钥恢复失败，新卷恢复后文件、权限、属主、内容与符号链接一致。对象存储地址的出站放行与 K8s 的 `OPENGENT_EGRESS_PROXY` 注入随 S4 |
| S4 | 已完成 | 主仓库 PR #69 | `POST /instances/{id}:snapshot`、`:rebuild`（D-056）：运行中先排空、停 T3 打包后重启 T3，其他状态只启动容器打包后再停止，失败回到原状态；重建前快照成功后才删除旧资源，重新调度（可换执行目标）、恢复后启动；`unavailable` 跳过删除重建到其他节点。数据密钥以主密钥封装，预签名地址按磁盘规格签发；对象存储地址对所有实例隐式放行，K8s 实例注入 `OPENGENT_EGRESS_PROXY`；快照删除清理全部段。Docker 端到端测试：运行中 / 已停止快照回到原状态、重建（新卷、数据为重建前最新）、从较早快照重建回到当时的数据、对象只有密文；模拟节点覆盖权限、快照失败回到原状态、重建前快照失败不删数据、跳过快照从最近快照重建。Admin Web：实例详情的"创建快照""重建"与快照列表（从指定快照重建、删除）。遗留：失联节点恢复后清理迁走实例的旧资源 |
| V1 | 已完成 | 主仓库 PR #71 | 每次 Ensure 为所有目标签发引导令牌（节点型不带隧道标记；平台未配置注册地址时节点型照常启动、没有证书）；Runtime Agent 兑换实例证书并保存在 `og-runtime` 的 0700 tmpfs 目录（重启沿用，agent 用户读不到），节点型 / K8s 实例经出站代理的 CONNECT 注册，平台隐式放行注册服务地址；`/v1/status` 报告 `identity`。测试：真实 Docker 实例持有证书（目录 700 og-runtime、agent 读不到私钥、控制面登记序列号）；经 CONNECT 代理兑换、重启后从目录读取、他人证书不被使用；U3 负向用例照常通过。节点型实例的证书续期随 V2 的代换端点 |
| V2 | 已完成 | 主仓库 PR #72 | Gateway 代换端点（独立 8446 端口，mTLS 只接受实例证书，D-059）：每次请求校验证书序列号、实例状态与供应商项目范围，Key 不缓存；按供应商写认证头，SSE 立即刷新、WebSocket 直通，按实例限流，日志无正文；`POST /v1/certificate` 为节点型实例续期，Runtime Agent 续期循环与按证书切换连接池；控制面注入 `OPENGENT_CREDENTIAL_ENDPOINT` 并隐式放行；Helm / Compose 增加 8446 与 Gateway 主密钥。测试：认证头改写、拒绝（节点证书、无证书、停止、未允许项目、证书被取代）、流式不缓冲、WebSocket、限流、续期，日志不含 Key 与正文 |
| V3 | 已完成（真实模型回合在 E2 中通过：Docker、K8s 与 OpenSandbox 目标） | 主仓库 PR #73 | Runtime Agent 回环模型端点 `127.0.0.1:7447`（占位凭据每次容器启动生成并持久到证书目录，校验后以实例证书转给代换端点，流式与 WebSocket）；代换方式的供应商只下发 ID 与模型，适配器写本地地址与占位值，`NO_PROXY` 含回环；控制面按 `/v1/status` 的 `credential_proxy` 选择（ready 代换、pending 等待、空则直接注入，兼容旧版 Runtime）。测试：Runtime Agent 单元测试（环境只有占位值并通过 og-init 校验、转发不带占位凭据、错误占位值 401、证书前未就绪）；模拟节点（pending 等待、ready 不带 Key 且不记审计、旧版直接注入）；真实 Docker 实例中 T3 环境只有占位值，容器内经本地端点的请求带真实 Key 到达供应商，容器被杀后重建的实例重新取得证书。真实 Claude Code / Codex 回合在测试主机验收（E2） |
| V4 | 已完成 | 主仓库 PR #74 | 供应商 `credential_mode`（默认代换 / 直接注入）与租户安全策略 `allow_direct_model_keys`（关闭前不能存在直接注入的供应商）；下发规则：直接注入只在租户允许且目标能做用户隔离时使用，否则代换，都不行时不下发；代换方式的供应商不进入模型供应商出站预设（平台未配置代换端点时除外）；Admin Web 供应商表单与列表、安全策略开关；运行时文档更新。测试：下发规则表驱动、API（默认、无效值、策略冲突、403 / 404、旧客户端省略字段）、预设、不能代换且不允许直接注入时不下发、就绪时全部代换；Playwright 覆盖表单与策略冲突提示 |
| E3 | 已完成 | 本项 | 新增 `arch-provider.md`（Provider 接口与尝试、能力声明、沙箱平台目标与驱动的续期 / 模板、实例证书与实例主动隧道、一致性测试与运行条件）与 `arch-k8s.md`（两种接入方式对比、资源映射、Operator 与 API 直连的调和与凭据健康），相应小节从 `arch-platform.md` 迁出并更新其"当前范围与限制"；`ops-k8s-target.md` 补集群要求（StorageClass、执行 NetworkPolicy 的 CNI、可达性、Pod Security）、接入 / 升级 / 移除与排障；`spec-snapshots.md` 定稿（记录沙箱目标暂不能快照）；`spec-instance-state-machine.md` 补快照 / 重建、经 Provider 下发与沙箱目标调度。`ops-sandbox-target.md`（U6 / U7）与 `ops-deploy-helm.md`（H 线）已随各项更新 |
| E2 | 已完成（家用测试机） | 本项 | 2026-10-19 在家用测试机（8C16G，Debian 12）的单节点 K3s 1.36.1 + gVisor（`E2E_SANDBOX_LEVEL=gvisor`，满足 4C8G 单节点 K3s 的要求）上运行 `make e2e-m2` 的平台部分（`run-e2.sh`）与 M3 成员用例。§8.3.3：安装 Operator 后注册即 Ready（≤ 2 分钟）；模式 B 提交凭据后 36 秒 Ready（≤ 2 分钟）；吊销 Token 后 1 分 42 秒 NotReady（≤ 5 分钟）、租户管理员收到 `k8s.credential.failed` 通知、运行中的实例不受影响，重新执行清单并提交新 Token 后恢复；创建实例后 PVC / StatefulSet / Service / NetworkPolicy 齐全，删除（含立即删除）后全部清理；休眠后 Pod 删除、PVC 保留，唤醒后数据完整；隧道（Operator）断开 3 分钟后恢复 4 秒内对齐、无重复资源（模式 B 的组件由平台每 30 秒重新部署，缩容被自动恢复）。出站负向、重建往返在两种模式下通过。重建后数据恢复（真实 T3 与模型，完成标准第 2 项）：新用例 `member-rebuild.spec.ts`（Codex 起草、审核后修订）——重建后同一线程的模型回复、Workspace 文件、T3 检查点（工作区仓库中的隐藏 ref）与 Agent CLI 会话文件都在；在 K8s（gVisor 实例、OrbStack）与 Docker 目标（家用测试机）上都通过。Docker 目标上成员 Web、member-recovery、member-runtime-sync 也全部通过，模型供应商为凭据代换方式（完成标准第 6 项的真实回合部分）。成员 Web、member-recovery（8 项）、member-runtime-sync 在 gVisor 上通过（R13 的一次失败为模型没有按提示回复，重跑两次通过）。为此：Compose 的对象存储可发布在 `E2E_K8S_PLATFORM_HOST` 上（K3s 的 Pod 不能访问 Compose 容器地址）；ogctl 增加 `target-ready`、`k8s-tunnel-outage`、`k8s-api-revoke` 与实例资源 / 清理检查 |
| E1 | 已完成（本机：模式 A、模式 B；家用测试机：OpenSandbox 目标） | 本项 | `make e2e-m2`（`E2E_M2=1` + `E2E_TARGET=k8s` + `E2E_M3=1`）：本机一次性集群（OrbStack Kubernetes）上 Operator 接入（模式 A），成员 Web 用例对 K8s 实例运行一遍；`ogctl e2e-m1a m2` 检查租户放行规则、白名单外域名 / 直连 IP / 元数据地址被拦截、写入数据后重建（快照 → 删除重建 → 恢复）数据完整、休眠唤醒后数据仍在。Compose 的本地对象存储改为固定地址（实例按预签名 URL 直接访问）。修复两处真实问题：Runtime Agent 访问 http:// 对象存储时 Go 按转发代理发送绝对 URI、被只接受 CONNECT 的出站代理拒绝（改为一律经 CONNECT 隧道）；K8s 的 subPath 卷根目录由 kubelet 以 root 创建，恢复时修改其权限失败（卷根目录不能修改时保持原样）。2026-10-18 本机通过。第二步：同一次运行中随后卸载 Operator，以 API 直连（模式 B）接入同一集群（执行 RBAC 清单、Token 凭据、平台部署本地构建的隧道组件与出站代理），对模式 B 的实例做同样的检查，本机通过；修复模式 B 隧道组件缺少删除 Pod 的权限（停止 / 休眠失败）。第三步（2026-10-19，家用测试机）：`E2E_TARGET=opensandbox`（脚本在宿主机启动 OpenSandbox release-1.1.1 的 Docker 后端，平台经默认网桥的网关公开隧道与对象存储地址）——成员 Web、member-recovery、member-rebuild 共 10 项在沙箱实例上通过（真实模型、凭据代换），`ogctl e2e-m1a m2 --exec opensandbox` 的出站负向（租户规则放行、白名单外域名与直连 IP 在 Gateway 被拒、元数据地址不可达）、重建往返、休眠唤醒通过（完成标准第 5 项）。修复：沙箱里实例的 DNS 被 OpenSandbox 的出站组件截走，T3 首次打开浏览器标签页时下载 chrome-headless-shell 失败（预览一直不可用）；Runtime Agent 为实例主动隧道的实例在 Agent 进程环境中写入 `HTTPS_PROXY` / `HTTP_PROXY`（本地 CONNECT 入口）与 `NODE_USE_ENV_PROXY=1` |
| U7 | 已完成（E2B Embed 与 CubeSandbox 均通过一致性测试） | [#90](https://github.com/opengent7/opengent/pull/90)、本项 | 第一步：`provider/sandbox/e2b`（E2B 协议，按 E2B 官方行为实现）：模板按"镜像 × 规格"命名（E2B 的 CPU 与内存由模板决定），没有或最近一次构建失败时用目标自己的 API Key 构建（`/v3/templates` + `/v2/templates/{id}/builds/{build}`，轮询状态），构建中时等待；沙箱以 `autoPause` 创建（到期暂停而不是销毁），出站 `denyOut 0.0.0.0/0` + 只放行 Gateway 的主机；模板启动命令在构建期执行看不到创建时的变量，因此创建或恢复（`/connect`）后经 envd 的进程接口（Connect 服务端流，`E2b-Sandbox-Id` / `X-Access-Token`）以 root 幂等启动 og-init；休眠为 `/pause`，删除为 `DELETE`。平台：`target_sandbox_configs.sandbox_url`（自托管的 client-proxy），`e2b` 的地址只允许 https 或私有 / 回环 IP 上的 http；`sandbox_templates` 记录构建状态（RLS），凭据校验通过后后台预先构建默认 Runtime 版本 × 租户默认规格的模板，目标详情显示模板；`SandboxRenewer` 每 5 分钟为运行中的实例续期（`/timeout`）；Router 的上限与控制器的启动上限一致。Admin Web：E2B 的沙箱流量地址、明文 HTTP 提示与模板列表。测试：驱动单元测试（假 API 与 envd：构建 / 复用 / 失败后重建模板、创建参数、以 root 启动、幂等与恢复、暂停、续期只处理运行中、删除）；集成测试 `TestE2BSandboxTarget`（sandbox_url 规则、预先构建与记录、RLS）与续期查询；`TestE2BConformance` 已写好（环境变量指定平台）。驱动在 E2B Embed 与 CubeSandbox 通过一致性测试后注册（第二步）。2026-10-18 在家用测试机部署 E2B Embed：Debian 12 的 6.1 内核缺少 overlayfs `lowerdir+`，模板构建失败（Embed 要求 ≥ 6.8）；改用 backports 6.12 内核重启后主机未恢复联网（无线网卡）。第二步：改在该主机上的 Ubuntu 24.04 虚拟机（libvirt NAT、嵌套 KVM、内核 6.8）中部署 E2B Embed，`TestE2BConformance` 全部通过（模板由 Runtime 镜像构建、创建 / 幂等 / 经隧道访问 / 暂停与恢复后数据完整 / 删除 / 续期），驱动在控制面注册。验证中发现并处理：列表的 `state` 是非 explode 的数组参数（`running,paused`）；E2B 固定拒绝沙箱访问私有地址段且不能被放行规则覆盖——平台地址必须是公网地址（写入 `ops-sandbox-target.md`），驱动同时按解析出的地址放行主机名（实例的 TLS 服务名是平台证书名）。第三步：CubeSandbox 单机版（v0.7.3，同一台虚拟机，80 GB XFS 数据盘）。方言差异在驱动内处理：模板接口为 `POST /templates`（`/v3/templates` 返回 404 时自动切换，主进程为 envd、探针 49983），Runtime 镜像自带 CubeSandbox 的 envd（它的公开接口不注入）；CubeProxy 不接受请求头路由时按 Host 路由重试；回环明文仓库加 `http://`。CubeSandbox 的私有地址段可被显式放行规则覆盖。`TestE2BConformance` 在 CubeSandbox 上全部通过，E2B Embed 用同一份驱动与镜像重跑仍通过 |
| U6 | 已完成（Docker 后端；Kubernetes 后端 + gVisor） | [#87](https://github.com/opengent7/opengent/pull/87) | `provider/sandbox/opensandbox`：以 Runtime 镜像创建沙箱（入口 tini + og-init，与注入的 execd 共存），家目录与 Workspace 为命名卷（随沙箱删除），休眠为暂停、唤醒为恢复、失败的沙箱删除后重建，出站策略默认拒绝、只放行注册服务 / Hub / 凭据代换端点；通过一致性测试后在控制面注册。`TestOpenSandboxConformance`（OpenSandbox release-1.1.1，Docker 后端）全部通过（快照步骤同其他目标跳过）。同时修复：og-init 在没有 tmpfs 的平台上创建并交给 og-runtime `/var/lib/opengent-runtime`（父目录以 0755 创建）；Runtime Agent 先确认证书目录可写再兑换一次性令牌。已知限制见 `ops-sandbox-target.md`（OpenSandbox 的 DNS 重定向使实例内回环 DNS 不生效）。沙箱实例的快照与重建（完成标准第 5 项，本项后续 PR）：快照与重建以"已放置"（节点或沙箱目标）代替"有节点"判断，Runtime Agent 在实例主动隧道的实例中经本地 CONNECT 入口（D-061）访问对象存储；`TestInstanceSnapshotAndRebuildOnOpenSandbox`（真实控制面 + 本机 OpenSandbox + 对象存储）中运行中快照、重建（删除沙箱与命名卷后重新创建并恢复）数据完整。接入向导已随 U5 第三步完成。K8s 后端 + gVisor（2026-10-19，家用测试机 K3s 1.36，OpenSandbox 1.1.1 Helm Chart）：`ogctl e2e-m1a m2 --exec opensandbox-k8s` 通过——出站负向（含绕过 Gateway 的直连被集群 NetworkPolicy 拦截）、重建往返、休眠（容器提交为镜像后删除 Pod）与唤醒后数据完整。为此：沙箱目标增加 `egress_policy=cluster`（gVisor 运行时拒绝网络策略，D-063）；恢复后驱动经 execd 补发引导令牌（重新创建的容器没有实例证书）；暂停失败（平台回到 Running）时休眠立即失败。已知限制见 `ops-sandbox-target.md` |
| U5 | 已完成 | [#85](https://github.com/opengent7/opengent/pull/85) | 第一步：`execution_targets.type=sandbox` 与 `target_sandbox_configs`（驱动、托管方式、Endpoint、地域、数据处理方、并发限额，API Key 信封加密只写不读、末 4 位、校验结果，RLS）；套餐 `allow_saas_sandbox`；`POST /targets` 的 `sandbox` 配置（SaaS 需套餐开放并确认数据处理）、`GET /sandbox-drivers`（只列出已注册的驱动）、`/targets/{id}/sandbox-credential`（PUT / GET / `:verify`，更换健康的 Key 时新 Key 须通过校验）；沙箱目标没有注册令牌，状态按凭据判断。集成测试覆盖驱动未注册、SaaS 门槛、Key 生命周期、成员 403、跨租户 404 与 RLS。模板表 `sandbox_templates` 随 U7（E2B 需要模板，OpenSandbox 直接用镜像）。第二步（[#86](https://github.com/opengent7/opengent/pull/86)）：调度在自有机器没有容量时使用沙箱目标（凭据健康、未达并发限额、负载比例最低），放置后没有节点；`ProviderFor` 按目标类型选择，沙箱目标经 `provider/sandbox.Router` 调用驱动并异步回报结果（`RecordOperationProviderResult`），`Dial` 经实例主动隧道。集成测试 `TestSandboxInstanceLifecycle`（假平台以真实隧道客户端连入）：创建到 running、配对凭据、并发限额拒绝第二个实例、休眠暂停 / 唤醒恢复、删除停止、清除删除平台沙箱。第三步（[#88](https://github.com/opengent7/opengent/pull/88)）：Admin Web 接入向导增加"沙箱平台"（有可用驱动时可选；驱动、托管方式、Endpoint、并发限额，SaaS 的地域 / 处理方 / 确认），创建后填写 API Key 并显示校验结果；机器详情以平台卡片代替节点与安装命令（配置、并发占用、末 4 位、重新校验、更换 Key，健康时失败的新 Key 不替换）。Playwright 覆盖向导与详情 |
| S5 | 已完成 | [#84](https://github.com/opengent7/opengent/pull/84) | Gateway 增加 `objectstore.*` 配置，更新源优先从桶中的 `platform/downloads/desktop/<channel>/<file>` 读取并经 Gateway 转发（URL、缓存头、Range 不变），没有的文件回退本地目录，对象存储读取失败返回 502；Compose 与 Helm 把对象存储配置同时传给控制面与 Gateway（Compose 之前没有传给任何容器）。404 不再带长期缓存头。单元测试覆盖对象存储 / 回退 / 失败与 Range，S3 集成测试确认读取结果可 Seek |
| U4 | 已完成 | [#83](https://github.com/opengent7/opengent/pull/83) | 按 D-061：隧道协议增加 `TunnelService.Egress`（只接受实例证书，实例的会话须在本 Hub）；Gateway 进程内的 `egress.TunnelEgress` 以证书身份执行与节点型目标相同的判定（`Proxy.ConnectAs` / `TransparentAs`），拦截记录合并后写入 `egress_blocks`；控制面出站同步为每个隧道实例下发只含本实例的策略，Hub 截下不转发给实例，实例隧道连上时立即触发同步；Runtime Agent 在实例内提供回环 DNS（`127.0.0.53`，A 记录一律应答 `127.0.0.2`）、透明入口（80 / 443）与 CONNECT（3128），全部经隧道交给平台。集成测试 `TestInstanceTunnelEgress`：白名单内域名经 SNI 与 CONNECT 可达，白名单外域名、直连 IP、云元数据、私有地址被拒并出现在 `/egress-blocks`，删除规则后不再放行 |
| N2 | 已完成 | [#80](https://github.com/opengent7/opengent/pull/80)、t3code [#31](https://github.com/opengent7/t3code/pull/31)、本项 | 映射与调度在 K2 / K5 中已实现：Operator 把各 RuntimeClass 的 handler 上报为沙箱运行时，规格 `sandbox_level=gvisor` 映射为 handler `runsc` 对应的 RuntimeClass，没有该 RuntimeClass 的集群不能调度（`domain` 调度用例覆盖）。本项补 K3s 指引（`ops-k8s-target.md`）与真实验收：家用测试机（8C16G，Debian 12）上的临时单节点 K3s 1.36.1 + gVisor release-20260727（systrap），`E2E_TARGET=k8s E2E_SANDBOX_LEVEL=gvisor`，实例 Pod `runtimeClassName=gvisor`。最初 4 项失败（回合完成但页面没有回复）的原因不在 gVisor：进入实例时客户端总是重新配对，配对替换环境的连接，进入后马上发送的第一条消息的 `launchThread` 请求被中断，线程页没有打开（服务端回合照常完成）；gVisor 中配对更慢，第一条消息更容易落在替换窗口内。t3code #31 改为保存的环境已连接时直接复用（正在连接时最多等 5 秒），只在未连接时重新配对；会话撤销用例相应不再要求重新进入时一定调用 `:connect`。2026-10-18 修复后 gVisor 上成员 Web、member-recovery、member-runtime-sync 全部通过；断网恢复用例单独重复 20 余次，偶发失败为模型没有按提示拼接两段标记（两端页面与刷新后都显示同一回复），与平台无关 |
| K3 | 已完成（本地 OrbStack） | [#79](https://github.com/opengent7/opengent/pull/79) | 端口访问经 Operator 隧道数据流到实例 Pod（K2 与一致性测试的 Dial 用例已覆盖），本项补真实 T3 验收：`scripts/e2e-m1a.sh` 增加 `E2E_TARGET=k8s`（以本地镜像 Helm 安装 Operator、规格只允许 Kubernetes、模型凭据经代换），Compose 的隧道端口、网段与镜像标签可配置，以便与 `make dev` 同机运行。2026-10-18 OrbStack Kubernetes 1.36 + 真实 Runtime（t3code d144a5d277）+ 真实模型（gpt-6-luna、glm-5.3-flash）：`member-web.spec.ts` 通过，`member-recovery.spec.ts`（断网恢复与双客户端、关闭重开、休眠唤醒回到上次线程、重启、审批保留、会话撤销后保留草稿、终端、浏览器预览）与 `member-runtime-sync.spec.ts`（R6、R13）全部通过（11 通过；桌面端与长 TTL 用例跳过）。没有模型供应商时，恢复用例中"回到上次线程"的两项必然失败（未发送的草稿线程不存在于 Runtime，客户端按设计不恢复），需带 `E2E_MODEL_PROVIDERS` 运行 |
| B3 | 已完成 | [#78](https://github.com/opengent7/opengent/pull/78) | `K8sAPIRunner` 每 2 分钟重新校验模式 B 凭据，结果写入 `healthy`；不健康时停止调和、调度排除、目标 `not_ready`（隧道组件与已运行 Pod 不受影响），翻转时写系统审计并通知租户管理员（站内信 + 邮件，失效 / 恢复），多副本只通知一次；更换健康凭据时新凭据须先通过校验，否则保留原凭据并在向导中列出新凭据缺少的权限。OrbStack K8s 上 `TestKubernetesAPIMode` 覆盖轮换被拒、收回权限后 NotReady 与通知、恢复后 Ready |
| B2 | 已完成 | [#77](https://github.com/opengent7/opengent/pull/77) | 按 D-060：控制面 `K8sAPIRunner` 为凭据校验通过的模式 B 集群运行与 Operator 相同的 Reconciler（集群内 Lease 选主），并以平台账号部署 / 升级隧道 Deployment（Operator 隧道模式，`OPENGENT_OPERATOR_TUNNEL_ONLY=1`）与出站代理 DaemonSet / Service，未注册时签发注册令牌；RBAC 清单增加 CRD 与 `opengent-tunnel` / `opengent-egress` 账号，平台账号不再需要创建 ServiceAccount。测试：组件渲染；OrbStack K8s 1.36 上执行清单后以受限平台账号校验通过、部署组件并在控制面调和，隧道组件以受限隧道账号注册并通过整套一致性测试（模式 B），模式 A 一致性测试照常通过 |
| B1 | 已完成 | 主仓库 PR #76 | 目标 `access_mode`（agent / api，api 只用于 kubernetes，API 直连目标不生成注册令牌）；`target_k8s_credentials`（kubeconfig 或 API Server + CA + Token，主密钥信封加密、只写不读，RLS）；解析拒绝 exec 插件、本机文件与客户端证书，生产模式拒绝跳过 TLS；SelfSubjectAccessReview 逐项校验（与 Operator Chart 的权限一致，另加 `opengent-system` 中部署集群内组件的权限）、版本、StorageClass / RuntimeClass；最小权限 RBAC 清单接口；Admin Web 向导选择接入方式、复制清单、填写凭据与逐项结果，机器详情的凭据卡片（重新校验、更换）。测试：解析表驱动、清单覆盖全部所需权限、假 API Server 上的逐项校验；接口（403 / 404 / 409、跳过 TLS 被拒、响应与存储不含 Token、补齐后重新校验通过、RLS）；在 OrbStack K8s 1.36 上执行清单后校验全部通过；Playwright 覆盖向导与详情 |
| S6 | 已完成 | 主仓库 PR #75 | 格式 v2（D-058）：og-init 输出未压缩 tar 流，Runtime Agent 自行实现的 FastCDC 切块、实例快照密钥 + HKDF、HMAC 块 ID、逐块 zstd + AES-GCM、64 MiB pack 预签名直传、加密索引、以前一份 v2 索引增量上传、Range 恢复；控制面按 Runtime 报告选择格式，登记 pack 与引用、校验结果、失败清理、删除时按引用回收，配额按去重后字节；API 增加 `format_version`、`referenced_bytes`，Admin Web 显示新增与引用总量。测试：切块边界稳定、去重与往返、错误密钥 / 篡改 / 换位 / 缺失 pack / 索引绑定检测；计量去重与 RLS；Docker 端到端：v2 快照、第二份只上传变化块（32 MiB 大文件不重复）、删除第一份后从第二份重建、删除全部后 pack 全部回收、对象只有密文；v1 路径由模拟节点与 S3 往返测试覆盖：模型凭据代换最小版（D-057，P0）与快照格式 v2（D-058，P0），见第三节 V 线与 S6 |
| — | 未开始 | — | 待确认事项已全部确认（2026-10-17），可以开始第 1 步。初稿（K、B、N、S、H、E 线）与按 D-046 增加的 U 线（统一 Provider 接口与沙箱平台驱动）已于 2026-10-17 合并为本文 |

## 一、目标与完成标准

**目标**：租户管理员可以把 Kubernetes / K3s 集群接入为执行目标（Operator 出站隧道或 API 直连两种方式），成员在其上创建、休眠、唤醒、删除实例，行为与 Docker 目标一致；所有目标经同一个控制面 Provider 接口驱动，租户还可以接入自托管的 OpenSandbox、E2B 兼容平台（CubeSandbox、E2B）作为沙箱目标；实例数据可以快照到对象存储，并在重建（换规格、换版本、换机器或节点故障）后完整恢复；平台本身可以用 Helm 多副本部署。

**完成标准**（PRD §17.1）：

1. §8.3.3 验收全部通过，包括 **4C8G 单节点 K3s**：

   | 场景 | 期望 |
   | --- | --- |
   | 模式 A：Helm 安装 Operator | 2 分钟内目标 `Ready` |
   | 模式 B：填写 kubeconfig 或 API Server 地址 + Token | 权限校验逐项可见；通过后 2 分钟内集群内组件部署完成、目标 `Ready` |
   | 模式 B：吊销 ServiceAccount Token | 5 分钟内目标 `NotReady` 并通知租户管理员，已运行实例不受影响 |
   | 创建 / 删除实例 | PVC、StatefulSet、Service、NetworkPolicy 正确生成；宽限期后完全清理 |
   | 休眠 / 唤醒 | 休眠后 Pod 删除、PVC 保留；唤醒后会话历史与 Workspace 完整 |
   | 隧道断开后 5 分钟内恢复 | 状态自动对齐，无重复创建 |

2. §5.3.7 重建后数据恢复验收通过：重建后线程列表与历史、检查点回滚、Workspace 文件、Agent CLI 会话恢复（如 `claude --resume`）全部可用；Docker 与 K8s 目标各跑一遍。

3. 平台 Helm Chart 以 2 副本 Gateway 部署时，隧道连在任一副本上，请求落到另一副本仍能到达实例（§7.5）。

4. 控制器只经 Provider 接口驱动目标（§8.1）：Docker、K8s 模式 A、K8s 模式 B 通过同一套 Provider 一致性测试；M1a 的 `make e2e-m1a` 回归通过。

5. （P1，不阻塞首个可用版本）OpenSandbox 驱动与 E2B 兼容驱动通过一致性测试；成员在沙箱目标上创建、休眠、唤醒、删除实例，经实例主动隧道进入 T3 Web 对话，出站白名单经实例隧道生效；重建后数据恢复（完成标准第 2 项）在至少一个沙箱目标上通过。

6. 模型凭据代换（§6.5，D-057）：Docker 与 K8s 实例上 Claude Code、Codex 经凭据代换完成真实回合（流式输出、工具调用）；实例内文件、环境变量、进程参数与快照中都没有真实 Key；修改或解绑供应商、停止实例后旧的占位凭据立即失效。

7. 快照格式 v2（§5.3.7，D-058）：同一实例连续两次快照，第二次只上传变化的块（未改动的大文件不重复上传）；删除中间一份快照后其余快照都能恢复，且不再被引用的 pack 被回收；v1 快照仍能恢复；对象存储中只有 pack、索引的密文。

以上流程固化为 `make e2e-m2`（本机 K3s / OrbStack Kubernetes + Compose 平台，或 Helm 部署的平台），需要真实 T3 与模型的部分在测试主机验收。

**负向验收**：

| 场景 | 期望结果 |
| --- | --- |
| 实例之间互访（同命名空间） | NetworkPolicy 拒绝 |
| 实例直连公网或云元数据地址 | 拒绝；只能经出站代理访问白名单域名（§8.6.7） |
| 模式 B 保存跳过 TLS 校验的凭据（生产模式） | 服务端拒绝 |
| API 返回集群凭据 | 只返回 API Server 地址与 Token 末 4 位 |
| 对象存储或控制面数据库中出现快照明文 | 不允许：只有实例侧加密后的密文与被封装的数据密钥（D-017） |
| 恢复快照到另一个租户的实例 | 拒绝（数据密钥与对象前缀都按租户隔离） |
| Pod 安全设置 | 只读根文件系统、`drop: [ALL]` 后只加 SETUID / SETGID、`allowPrivilegeEscalation: false`、`seccompProfile: RuntimeDefault`；不设 `runAsNonRoot`（og-init 以 root 启动，D-050） |
| 实例主动隧道的证书打开其他实例的数据流，或发送其他实例的事件 | Hub 拒绝（证书只对本实例有效；越界事件即关闭会话）——U3 已验证 |
| 实例引导令牌重用、过期或伪造；被取代的旧证书；已删除实例的证书 | 注册服务 / Hub 拒绝——U3 已验证 |
| 引导令牌重放、过期后使用 | 拒绝 |
| 沙箱目标上的实例绕过实例隧道直连公网 | 失败（平台侧出站只放行 Gateway） |
| 租户未显式开启 SaaS 沙箱平台，或套餐未开放 | 不能创建该目标；已有目标上不能调度新实例 |
| `user_isolation=false` 的目标直接注入租户 / 项目级密钥 | 拒绝，界面说明原因（模型 Key 只能代换） |
| API 返回沙箱平台凭据 | 只返回 Endpoint 与 API Key 末 4 位 |
| 实例内（文件、环境变量、`/proc/*/environ`、快照）出现代换方式供应商的真实 Key | 不允许：只有占位凭据（D-057） |
| 不带实例证书或以其他实例证书访问凭据代换端点；占位凭据用于其他实例或本实例停止之后 | 拒绝 |
| 凭据代换端点日志或指标中出现请求 / 响应正文、提示词 | 不允许：只有实例、供应商、状态码、耗时、字节数 |
| `user_isolation=false` 的目标把供应商设为直接注入 | 拒绝，界面说明原因 |
| 对象存储中出现可识别的块 ID 或明文哈希；控制面看到块 ID | 不允许：块 ID 只在加密索引中，控制面只记录 pack 名与大小（D-058） |
| 删除一份快照后，其他快照引用的 pack 被删除 | 不允许：按引用回收 |

## 二、范围边界与待确认事项

| 能力 | PRD 中的要求 | M2 的处理方式（建议） |
| --- | --- | --- |
| 接入方式 | 模式 A（Operator）与模式 B（API 直连）均为 P0 | 共用一套调和逻辑（`provider/k8s`），模式 A 在 Operator 进程中运行，模式 B 在控制面运行；先完成模式 A，再接模式 B |
| 同集群模式 | P0 | Helm Chart 的开关：平台与 Operator 一起安装，Operator 以集群内地址连接 Tunnel Hub |
| 沙箱 | gVisor（K8s / K3s）P0；Kata P2 | RuntimeClass `gvisor` 按实例规格映射；K3s 的 containerd 配置模板写入安装指引 |
| 出站白名单 | K8s / K3s P0 | 出站代理 DaemonSet + NetworkPolicy（只放行代理与 DNS）+ Pod `dnsConfig` 指向代理；不依赖宿主机 nftables |
| 快照存储 | 平台对象存储（S3 兼容）；租户自带 S3 为 P2 | 兼容任意 S3 协议的对象存储（`minio-go`，自定义 Endpoint、路径 / 虚拟主机风格、区域），只用通用 S3 操作；Compose 增加可选的 MinIO，Helm 支持外部 S3；对象前缀 `tenants/{tenant}/instances/{instance}/snapshots/{snapshot}` |
| 快照类型 | 手动、重建前 P0；回收前、定时 P1 | 只做手动与重建前；从快照新建实例（P1）不做 |
| 多副本 Gateway | Redis 记录隧道归属（AGENTS §3.4） | 引入 Redis（`cache.Cache` / 归属表），单副本仍用内存；记一条决策 |
| 更新源迁移 | M3 的 P4 先用本地目录 | 桌面端更新源改为对象存储，Gateway 保持 `/downloads/desktop/{channel}/` 路径不变 |
| 节点 Agent Package 缓存 | P1 | 不做 |
| 统一 Provider 接口 | §8.1，P0（v1.26） | 第 1 步先把现有控制器收敛到 Provider 接口（节点型实现包装现有隧道控制消息），K8s 模式 A / B 与沙箱驱动都在此之上实现 |
| 沙箱平台 | §8.8；OpenSandbox 与 E2B 兼容驱动 P1（M2），其余 P2（M7） | 首批只做两个驱动；只接自托管或租户显式开启的 SaaS；平台公开端口、`egress=platform`、Vercel / Daytona / SPACE 不做 |
| 沙箱目标的出站 | §8.8.3 第 6 点 | 平台侧只放行 Gateway，出站经实例隧道交给平台侧 `opengent-egress`，复用规则、审批与拦截记录 |

**待确认事项**：第 1–10 项均已于 2026-10-17 由产品负责人确认，见第六节（技术取舍记为 D-047、D-050、D-054）。

## 三、任务清单

任务编号用于提交信息与 PR 标题。每项任务都要求有对应的测试；新接口同时覆盖成功、无权限（403）与跨租户（404）。

### U：统一 Provider 接口与沙箱平台（§8.1、§8.8）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| U1 | 控制面 Provider 接口（`lifecycle` 中定义，见 `plan-execution-runtime.md` 第 1 节）与 `Capabilities`；节点型实现 `provider/node` 包装现有的隧道控制消息与轮询；控制器、调度器、Gateway 改为只经 Provider 与能力声明工作 | 现有 lifecycle 测试与 Docker 集成测试不改断言即通过；`make e2e-m1a` 回归通过 | — |
| U2 | 一致性测试 `provider/providertest`：同一张用例表（创建、就绪、`Dial`、停止 / 启动后数据完整、快照、恢复、删除后无残留），能力不支持的用例显式跳过；先对 Docker 运行 | Docker 通过；快照、恢复用例在 S3 完成后启用 | U1 |
| U3 | 实例主动隧道：一次性引导令牌（哈希存储、过期、单次使用）→ 只对本实例有效的 mTLS 证书 → Runtime Agent 主动连接 Tunnel Hub，以单实例虚拟节点注册；多副本归属表与节点隧道共用（H2） | 负向验收中隧道与令牌的条目通过；Gateway 经实例隧道进入 T3 Web | U1 |
| U4 | 实例隧道出站：Runtime Agent 在回环地址提供 DNS 与 CONNECT 入口，经实例隧道交给平台侧 `opengent-egress`，拦截记录写入 `egress_blocks` | M1b 的出站负向验收在实例隧道上通过 | U3 |
| U5 | 沙箱目标模型与接入：`execution_targets.type=sandbox`、`driver`、`hosting`；`sandbox_templates`（目标 × Runtime 版本 → 模板标识、构建状态）；平台凭据信封加密、只写不读；SaaS 托管由套餐开放 + 租户显式开启，标注数据处理方与驻留地域；无节点的容量（并发限额）参与调度；Admin Web 接入向导（选择驱动、填写 Endpoint 与 API Key、连通性与门槛检查） | 接口成功 / 403 / 404；未开启的 SaaS 平台不能创建；凭据只返回末 4 位 | U1 |
| U6 | OpenSandbox 驱动（P1）：以 OpenGent Runtime 镜像创建沙箱，PVC / 命名卷挂载 `/home/agent` 与 `/workspace`，暂停 / 恢复映射休眠；验证 og-init 以 root 启动与平台注入的 execd 共存；出站只放行 Gateway | 自托管 OpenSandbox（Docker 后端，本机）通过一致性测试；K8s 后端 + gVisor 在本机 K3s 上通过 | U2–U5 |
| U7 | E2B 兼容驱动（P1）：控制面用目标的平台凭据由 OCI 镜像构建模板（接入时构建默认版本，版本变更后首次启动前补建，见第六节第 8 项）；暂停（保留文件系统与内存）映射休眠；`Renew` 在单次运行上限前续期；CubeSandbox 的方言差异在驱动内处理 | KVM 主机上的 E2B Embed 与 CubeSandbox 各自通过一致性测试（第六节第 6 项）；E2B Embed 只提供 HTTP，驱动在生产模式下要求 HTTPS 或经内网地址访问，与 K8s 直连禁止跳过 TLS 的规则一致 | U2–U5 |

### K：K8s Provider 与 Operator（模式 A）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| K1 | CRD `AgentInstance`（`opengent.io/v1alpha1`，controller-gen 生成）与 `provider/k8s` 骨架：按 `plan-execution-runtime.md` 第 3 节把实例规格映射为 Namespace（每个租户 + 项目一个，`og-<租户 ULID>-<项目 ULID>`，项目配额映射为 ResourceQuota，见第六节第 4 项）、StatefulSet（replicas 0/1）、PVC、Headless Service、NetworkPolicy、引导 Secret；Pod 安全设置与 `runtimeClassName` | 渲染结果的单元测试（快照比对）；envtest 中创建 / 更新 / 删除 CRD 后资源正确 | — |
| K2 | Operator（`cmd/operator`，controller-runtime，选主）：注册令牌换 mTLS 证书、连接 Tunnel Hub，复用隧道协议中节点的那套控制消息（Ensure / Stop / Delete / 对账 / 心跳），把指令转为 CRD 期望状态；上报集群版本、节点、StorageClass、RuntimeClass、容量 | 本机 K3s 上 Helm 安装后 2 分钟内目标 `Ready`；隧道断开恢复后无重复创建 | K1 |
| K3 | 实例端口访问：经 Operator 的隧道数据流转发到实例 Pod 的 Runtime Agent 转发端口（Headless Service）；Gateway、`:connect`、`og_ticket` 路径不变 | 成员 Web 进入 K8s 实例，M3 的 `member-web.spec.ts` 通过 | K2 |
| K4 | 休眠 / 唤醒 / 重启 / 删除：replicas 0/1，PVC 保留；删除宽限后清理；排空（R6）在缩容前执行 | §8.3.3 的创建、休眠、唤醒、删除条目通过；R6 用例在 K8s 实例上通过 | K2 |
| K5 | 调度与目标：`targets.type=k8s` 的注册、节点与容量模型（以集群为单位，节点只用于展示与 `nodeSelector`）、可见范围复用现有查询；Admin Web 接入向导（模式 A：生成 Helm 命令） | Admin Web 走查；调度器按 `allowed_target_types` 选择 K8s 目标 | K2 |

### B：K8s API 直连（模式 B）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| B1 | 凭据：kubeconfig 或 API Server + CA + Token，信封加密、只写不读（末 4 位）；生产模式拒绝跳过 TLS；逐项权限校验（SelfSubjectRulesReview）并在向导中展示缺失权限；最小权限 RBAC 清单 | 接口成功 / 403 / 404；跳过 TLS 被拒；缺权限逐项列出 | K1 |
| B2 | 控制面运行 `provider/k8s` 调和（与 Operator 共用代码，作为 API 型 Provider 实现 U1 的接口）；自动部署集群内隧道 Deployment 与出站代理 DaemonSet，并负责其升级 | 填写凭据后 2 分钟内组件部署完成、目标 `Ready`；模式 A / B 均通过一致性测试（U2） | B1、K2、U2 |
| B3 | 凭据健康检查：定期校验 Token 与权限，失效时目标 `NotReady` 并通知租户管理员；在线轮换（先校验新凭据） | 吊销 Token 后 5 分钟内 `NotReady`，已运行实例不受影响 | B2 |

### N：K8s 上的网络与沙箱

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| N1 | 出站代理 DaemonSet（复用 `cmd/egress`）与策略下发；Pod `dnsPolicy: None` + `dnsConfig` 指向代理；NetworkPolicy 只放行代理与 DNS；拦截记录写入 `egress_blocks` | M1b 的出站负向验收在 K8s 上通过（白名单外域名失败、直连 IP 与元数据地址失败） | K1 |
| N2 | gVisor：RuntimeClass 探测与上报，按实例规格的沙箱等级映射 `runtimeClassName`；K3s containerd 配置模板与安装指引 | gVisor 实例中 T3、Agent CLI、无头 Chrome 可用（§8.6.5、8.6.6）；未安装 RuntimeClass 的集群不能调度 L2 规格 | K4 |

### S：快照、重建与恢复（§5.3.7）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| S1 | 对象存储抽象（`internal/objectstore`，`minio-go`）与配置：Endpoint、区域、路径 / 虚拟主机风格、可选 TLS CA；只用单对象读写、分片上传与预签名 URL 这类通用 S3 操作；Compose 增加可选 MinIO；按租户前缀隔离 | 单元测试 + 兼容矩阵集成测试（MinIO 与阿里云 OSS 的 S3 兼容模式，其余兼容服务按同一用例表补测）；跨租户前缀拒绝 | — |
| S2 | 快照数据模型与接口：`snapshots` 表（租户 / 项目 / 实例、类型、状态、大小、对象位置、被封装的数据密钥，RLS）、`POST /instances/{id}:snapshot`、列表 / 删除、配额计入存储 | 接口成功 / 403 / 404；配额超限拒绝 | S1 |
| S3 | 实例侧打包与加密：og-init 以 agent 身份读取 `/home/agent` 与 `/workspace`，`tar` + `zstd` + 分块 AES-GCM，由 Runtime Agent 用控制面签发的短时效、单对象预签名 URL 直接上传到对象存储（数据不经控制面中转）；恢复为逆过程；Docker 与 K8s 共用（K8s 在 Pod 内执行，Docker 在实例容器内执行） | 往返测试：恢复后文件、权限、符号链接、T3 home 一致；对象存储中只有密文 | S2 |
| S4 | 快照与重建的生命周期操作：`POST /instances/{id}:snapshot`（自 S2 移入）、`snapshotting`（排空 → 停止 → 打包 → 恢复到原状态）、`:rebuild`（重建前快照 → 销毁计算资源与卷 → 按当前规格 / 版本 / 机器重建 → 恢复）；状态矩阵按 §5.2.1 | 状态机表驱动测试；重建后数据恢复验收（完成标准第 2 项） | S3、K4 |
| S6 | 快照格式 v2（D-058）：Runtime Agent 在 og-init 的 tar 流上做 FastCDC 切块（512 KiB / 2 MiB / 8 MiB）；实例快照密钥（主密钥封装，存实例记录，HKDF 派生块 ID 密钥与加密密钥），块 ID = HMAC-SHA256，块先 zstd 再 AES-256-GCM（附加数据为块 ID）；约 64 MiB 的 pack 经预分配的预签名 PUT 直传，加密索引按 tar 流顺序列出全部块；控制面为最近一份 v2 快照的索引签发预签名 GET 以实现增量；`snapshots.format_version`、快照 ↔ pack 引用表、按引用回收、配额按去重后字节；恢复按索引以 Range 读取；v1 快照照常恢复与删除；`docs/runtime/spec-snapshots.md` 同 PR 更新 | 单元测试：切块边界稳定（插入 / 修改少量字节只影响相邻块）、块 ID 与加密、索引往返、错误密钥 / 篡改块 / 缺失 pack 检测；集成测试（Silo）：连续两次快照第二次只上传变化块、删除中间快照后其余均可恢复且孤立 pack 被回收、v1 快照恢复；完成标准第 7 项 | S3、S4 |
| S5 | 桌面端更新源迁到对象存储（M3 P4 的后续） | `/downloads/desktop/{channel}/` 行为不变，安装包来自对象存储 | S1 |

### V：模型凭据代换（§6.5，D-057，P0）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| V1 | 实例证书扩展到所有目标：Ensure 时为每个实例签发引导令牌（复用 U3 的令牌与注册服务；节点型目标只用于凭据代换，不建立实例隧道）；Runtime Agent 兑换后证书存于 `og-runtime` 的 0700 目录 | 节点型与 K8s 实例都持有实例证书；`agent` 用户读不到；U3 的令牌与证书负向用例在节点型实例上通过 | U3 |
| V2 | Gateway 凭据代换端点（`internal/gateway`，独立监听或路径前缀，只接受实例证书）：按证书中的实例 ID 与路径中的供应商查找绑定的供应商配置，确认实例运行中；剥离占位凭据、写入真实认证头、转发到供应商 Base URL；SSE 流式与 WebSocket 升级；真实 Key 内存缓存 5 分钟，供应商变更 / 解绑 / 实例停止时经事件立即失效；按实例限流；日志与指标不含正文；多副本下各副本独立工作 | 单元测试：认证头改写（Anthropic `x-api-key`、Bearer）、跨实例与未绑定供应商拒绝、缓存失效、正文不进日志；集成测试：真实流式响应逐块到达（不缓冲） | V1 |
| V3 | Runtime Agent 本地模型端点：`127.0.0.1` 明文 HTTP `/p/{provider}/…`，每次启动随机生成占位凭据并校验；以实例证书经 mTLS 转给凭据代换端点（节点型经本节点出站代理，平台隐式放行 Gateway 的代换地址，同 D-056 对对象存储的处理；沙箱目标经实例隧道）；适配器（`adapter/claudecode`、`adapter/codex`、OpenCode）把 Base URL 指向本地端点、Key 写为占位值；Cursor 保持直接注入 | 适配器单元测试：配置文件与环境变量中只有占位凭据；Docker / K8s 实例中 Claude Code、Codex 完成真实回合；Agent 自行设置的代理环境变量不影响本地端点 | V2 |
| V4 | 控制面与 Admin Web：供应商配置增加"凭据使用方式"（代换，默认 / 直接注入）；`user_isolation=false` 的目标与租户策略"禁止直接注入"时只允许代换；代换方式的供应商不再自动加入实例出站白名单预设；平台模式的 T3 设置不变（`customModels` 仍由平台写入）；运行时文档：`arch-gateway-auth.md` 增加凭据代换一节，`arch-egress.md` 更新预设规则 | 接口成功 / 403 / 404；切换方式后在 Provider 空闲时生效（D-045）；完成标准第 6 项 | V3 |

### H：Helm 与高可用

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| H1 | 平台 Helm Chart（`deploy/helm/opengent`）：server、gateway（≥ 2 副本）、迁移 Job、可选 MinIO / Redis 子 Chart 或外部地址；同集群模式开关 | `helm install` 后平台可用；Admin Web 与用户 Web 可访问 | — |
| H2 | Gateway 多副本隧道路由：Redis 记录 `target_id/node_id → gateway_pod`，非持有副本内部转发到持有副本；单副本仍用内存（AGENTS §3.4） | 2 副本时请求落到任一副本都能到达实例；持有副本重启后隧道重连、归属更新 | H1 |
| H3 | Operator Helm Chart（`deploy/helm/opengent-operator`）与镜像发布：镜像 `registry.cn-hangzhou.aliyuncs.com/opengent/operator`，Chart 以 OCI 方式发布到同一仓库 | §8.3.1 模式 A 的安装命令可直接使用 | K2 |

### E：收尾

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| E1 | `make e2e-m2`：本机 K3s + 平台，覆盖接入（A / B）、实例生命周期、出站负向、快照 / 重建往返；M3 的成员 Web 用例对 K8s 实例运行一遍；本机 OpenSandbox 目标跑一遍成员 Web 与出站负向 | 本机通过 | 全部 |
| E2 | 测试主机验收（暂以测试主机 4C6G 的较小规格进行，产品负责人之后提供更大内存的机器再补 4C8G 单节点 K3s，见第六节第 3 项）：§8.3.3 全部条目、重建后数据恢复（真实 T3 与模型）、gVisor | 结果写入本文进度表 | 全部 |
| E3 | 运行时文档：`arch-provider.md`（Provider 接口、能力声明、实例主动隧道、一致性测试）、`ops-sandbox-target.md`（沙箱平台接入、门槛检查、SaaS 开启）、`arch-k8s.md`（资源映射、两种模式、调和）、`ops-k8s-target.md`（接入、RBAC、K3s 与 gVisor 指引）、`ops-helm.md`、`spec-snapshot.md`（格式、加密、对象布局）；更新 `arch-platform.md`、`spec-instance-state-machine.md` | 文档与代码一致 | 全部 |

## 四、推进顺序

```text
第 1 步（地基，可并行）：U1 → U2；K1、S1、H1
第 2 步（四条线并行）：
  ├─ K8s 线：K2 → K3、K4、K5 → N1、N2
  ├─ 快照线：S2 → S3 → S4（K4 之后接 K8s）；S5
  ├─ 部署线：H2；H3（K2 之后）
  ├─ 沙箱线：U3 → U4；U5
  └─ 凭据代换线：V1 → V2 → V3 → V4（U3 已完成，可立即开始）；快照线追加 S6（S4 之后）
第 3 步：B1 → B2 → B3（复用 K 线的调和代码与 U1 接口）；U6 → U7（P1，可与 B 线并行）
第 4 步：E1 → E2、E3
```

PR 策略沿用 M3：按开发线分别提交，每个 PR 合入后后续分支从最新 `main` 开出；GitHub Actions 恢复前，合入前在本地跑完对应检查（含 Linux 容器中的集成测试）。

## 五、风险

| 风险 | 应对 |
| --- | --- |
| 模型请求全部经 Gateway 代换，Gateway 成为模型调用的单点与瓶颈 | 代换端点随 Gateway 多副本部署、各副本无状态；只流式转发不缓冲；监控延迟与错误率；供应商可切回直接注入作为应急 |
| 各 Agent 对 Base URL / 认证头的处理差异（如 Claude Code 自定义地址只接受 Bearer、Codex 的 Responses 协议与 WebSocket） | 适配器按 Agent 处理，V3 在真实回合中逐个验证；新 Agent 版本纳入版本验证门禁（§9.4） |
| 切块与去重的实现缺陷导致快照不可恢复 | 每块解密后校验块 ID；快照完成前校验索引引用的 pack 全部存在，否则快照失败；重建沿用 D-056 的顺序（新快照成功后才删除旧卷），实现缺陷只会导致快照失败，不会丢失现有数据；S6 的集成测试覆盖修改、删除、截断与跨快照引用 |
| 部分仍被引用的 pack 占用空间 | 配额按 pack 实际字节计算，用户可见；repack 为 P1 |
| U1 重构影响已上线的 Docker 路径 | 节点型实现只包装现有控制消息，不改协议；lifecycle 测试不改断言、`make e2e-m1a` 作为合入门禁 |
| 沙箱平台能力、价格、条款变化快；E2B 兼容实现之间有差异 | 驱动只依赖接入门槛条目；每个驱动与每个兼容实现各自跑一致性测试；开发前复核 `research-sandbox-providers.md` 平台表 |
| 沙箱平台不允许 root init，用户隔离失效 | U6、U7 开始前先验证；不满足时声明 `user_isolation=false`：模型 Key 只能代换（V 线），禁止直接注入租户 / 项目级密钥 |
| 沙箱目标出站经 Gateway，带宽成本与延迟（已接受，第六节第 7 项） | Gateway 出站流量计入用量计量；能力标注；M7 评估 `egress=platform` |
| 沙箱驱动拖慢 M2 的 P0 交付 | U6、U7 为 P1，不在完成标准第 1–4 项内；K8s 线优先 |
| 两种接入模式的调和逻辑分叉 | `provider/k8s` 只依赖 `client.Client` 接口，Operator 与控制面各自注入；共用 envtest 测试 |
| gVisor 下 T3、Agent CLI、Chrome 的兼容性与性能 | N2 逐项验证；不兼容时按 Agent 降级，L2 保持可选（PRD §18 风险表） |
| K3s `local-path` 卷把实例固定在首次调度的节点 | 调度记录节点并在唤醒时固定；文档推荐 Longhorn 以支持漂移 |
| 快照体积大、上传慢，影响停止耗时 | 流式打包上传；进度经操作详情展示；快照期间实例处于 `snapshotting`，不影响其他实例 |
| 对象存储凭据与预签名 URL 泄露 | 预签名 URL 短时效、单对象、只写或只读；只在实例侧使用；日志不记录 URL |
| 引入 Redis 增加运维负担 | 只有多副本 Gateway 需要；单机 Compose 保持纯 PostgreSQL（D-004） |
| GitHub Actions 当前不运行 | 本地按 CI 步骤验证（`docs` 与记忆中的 Linux 容器跑法），恢复后补跑 |

## 六、已确认事项

第二节的待确认事项均已确认。

| # | 事项 | 决定（2026-10-17，产品负责人） | 影响的任务 |
| --- | --- | --- | --- |
| 1 | 对象存储 SDK | 兼容所有 S3 协议的对象存储：采用 `minio-go`（面向通用 S3 协议，自定义 Endpoint、路径 / 虚拟主机风格），只使用通用 S3 操作；验收覆盖 MinIO 与阿里云 OSS（S3 兼容模式），其余服务按同一用例表补测（D-047） | S1、S5 |
| 2 | 快照格式与加密 | `tar` + `zstd` 流式打包、分块 AES-256-GCM，每个实例一个数据密钥，由控制面以租户主密钥信封封装；Runtime Agent 直接使用短时效、单对象的预签名 URL 上传 / 下载，数据不经控制面中转（D-047） | S3、S4 |
| 3 | 4C8G K3s 验收机器 | 暂时接受在测试主机（4C6G）上以较小规格验收；产品负责人之后提供更大内存的机器，届时补 4C8G 单节点 K3s 验收 | E2 |
| 4 | 命名空间策略 | 每个租户 + 项目一个命名空间：私有化部署常见一个集群只给一个租户，SaaS 常见所有租户共用一个可扩容集群，按租户 + 项目划分在两种形态下规则一致，项目之间天然隔离，项目配额直接映射为 ResourceQuota。命名 `og-<租户 ULID>-<项目 ULID>`（小写，去掉类型前缀，56 个字符，K8s 上限 63），完整 ID 写入标签（D-047） | K1、N1、B2 |
| 5 | Operator 镜像与 Helm Chart 发布 | 发布到现有阿里云仓库：镜像 `opengent/operator`，Chart 以 OCI 方式发布到同一仓库 | H3 |
| 6 | E2B 兼容驱动的验收环境 | 产品负责人另提供一台支持 KVM 的主机，在其上部署两套 E2B 协议的自托管环境：**E2B Embed**（官方单机版，`e2b-dev/runtime` 仓库的 `embed/compose`，原 `e2b-dev/infra`）作为官方行为基准，**CubeSandbox 单机版**验证兼容实现的方言差异。主机要求（取两者较高者）：x86-64（arm64 需内核 ≥ 6.10）、Ubuntu 24.04、内核 ≥ 6.8、cgroup v2、`/dev/kvm` 与 `/dev/net/tun`（虚拟机须开启嵌套虚拟化）、Docker Engine 27+ / Compose 2.24+、内存 ≥ 12 GiB、空闲磁盘 ≥ 20 GiB；两套不同时运行时可共用。E2B 云 Hobby 账号只在主机到位前用于开发期调试 | U7、E2 |
| 7 | 沙箱目标的出站 | 接受：全部出站经实例隧道与 Gateway 交给平台侧出站代理（`egress=tunnel`），带宽与延迟由平台承担；平台自身白名单直连（`egress=platform`）留到 M7。Gateway 的出站流量计入用量计量（§6.9），便于后续核算 | U4、H2 |
| 8 | 沙箱模板的构建 | 模板按目标构建：租户接入沙箱目标时，控制面用该目标的平台凭据（租户自己的账号）构建当前默认 Runtime 版本的模板；之后 Runtime 版本变更时，在该目标上首次启动新版本实例前补建（构建期间实例停在 `Starting` 并展示进度，失败按启动失败处理）。模板标识按"目标 × Runtime 版本"记录，平台不持有各沙箱平台的构建凭据，CI 只发布 OCI 镜像 | U5、U7 |
| 9 | Pod 是否设置 `runAsNonRoot` | 按方案（a）：接受 og-init 以 root 启动（`drop: [ALL]` 后只保留 SETUID / SETGID，切换到 og-runtime 与 agent 后不再持有特权），不设 `runAsNonRoot`，命名空间 Pod Security 为 baseline；PRD §8.3.2 已修订。不采用（b）拆成两个非 root 容器（改动 og-init 与 Runtime Agent ↔ T3 的通信，且与 Docker 目标分叉）；需要更强隔离时用 L2 / L3 沙箱等级（D-050） | K1、K2 |
| 10 | 平台 Chart 的发布渠道 | GitHub Releases：标签 `v*` 时 CI 打包平台 Chart 与 Operator Chart 上传为 Release 附件（阿里云个人版仓库不接受 Helm OCI 制品，D-052）。主仓库私有，附件下载需要凭据，可用 `CHART_RELEASE_REPO` 发布到公开的发布仓库（D-054） | H3 |
| 11 | 模型凭据代换（2026-10-17） | 从 P2 提前到 P0，M2 交付最小版（V 线）：只覆盖模型 API，平台侧只改写认证头；虚拟 Key、路由与用量仍由模型网关方案负责（D-057） | V1–V4 |
| 12 | 快照格式（2026-10-17） | M2 改为切块格式 v2（S6）：按内容切块、按实例去重、pack 直传、按引用回收；v1 保留可恢复（D-058） | S6 |
