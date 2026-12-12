# Helm 部署

> 状态：有效
> 最后核对：2026-12-12（同步 `images` 工作流按 `scripts/detect-publish-targets.sh` 增量构建发布受影响组件、未改动组件零上传别称复用前序标签）。此前 2026-12-10（补齐 `runtime.bootstrapImageRef` / `bootstrapManifestFile` / `privateRegistries` / `insecureRegistries` 模板透传与校验，控制面启动按固定摘要自动幂等登记并支持瞬时网络故障退避重试，D-131）。此前 2026-12-03（基线提交 13de2009；自带 PostgreSQL 默认升级为 `postgres:18-alpine` 与 `/var/lib/postgresql` 挂载布局，D-119；修正发布检查中 `modelGateway.enabled` 默认值，补充 `imageBuild.allowTenantBuilders` / `requireSandboxedBuilders`、`database.app_role` 与 `rollout environment-id` 前置条件）。此前 2026-11-27（Operator Chart `scheduleTimeout`：实例 Pod 无法调度时的等待时间，D-115）。此前 2026-11-17（链接到生成的配置参考 `server/internal/config/REFERENCE.md`）。此前 2026-11-06（`images` 工作流：runner 上交叉编译、`latest` 只跟随 main 最新提交，D-097）。此前 2026-11-05（`modelGateway.enabled` 默认改为 `true`，D-095；实例地址只在默认端口提供；模型网关的 Helm 升级与多副本实测）。此前 2026-10-25（`modelGateway.backendCostSyncInterval`（第 202 项，默认 `0s` 不做周期同步，`OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL`，只有控制面使用，`1h`–`24h`）；同日`modelGateway.managementLockoutRecovery`（第 172 项，`restart` 默认 / `cooldown`，只下发给 Gateway：`OPENGENT_MODEL_GATEWAY__MANAGEMENT_LOCKOUT_RECOVERY`）；同日发布检查“外部 connector 兼容性”：已知情况与部署条件以兼容性记录为准，Admin Web 读插件目录显示；同日 `modelGateway.continuationTTL`：有状态 continuation 绑定的有效期（`OPENGENT_MODEL_GATEWAY__CONTINUATION_TTL`，默认 `168h`）；同日 `sub2api.enabled` 时设置 `OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS`（平台自带的 Sub2API 不能用于租户连接的专属后端级别））。此前 2026-10-24（`modelGateway.pluginDigestMismatch`（D-084 第 92 项）；同日 `modelGateway.metricsPort`：模型网关 `/metrics`；同日 Operator Chart 按 `builds.enabled` 设置 `OPENGENT_OPERATOR_BUILDS_ENABLED`，默认安装不再因 ImageBuild CRD 存在而监视构建、Operator 不再退出；同日滚动升级跨越 `20261023150000_custom_images` 不再需要先停旧 server：套餐的镜像配额移到 `plans.image_quotas`（迁移 `20261024020000_plan_image_quotas`），读取已保存的配额忽略未知键，升级实测增加 preimg 版本与 `TestPlanQuotasRollingUpgrade`；同日模型网关发布检查：升级 / 回滚实测 `scripts/verify-model-gateway-upgrade.sh`，迁移范围、滚动升级窗口与 `down-to` 的影响按实测更正；同日 `og-registry` 权限告警显示在机器详情，只在开启构建服务时通知）。此前 2026-10-23（K8s 拉取凭据 `og-registry` 的写入权限：模式 B RBAC 清单与凭据检查告警，Operator Chart 无需改动；Operator Chart `builds.*`，自定义镜像 CI7a；平台内置镜像仓库 `registry.*` 与 `imageBuild.enabled`，自定义镜像 CI2；同日公网中继：`gateway.relay.*` 与控制面 `tunnel.relayEntry.*`，D-080）。此前 2026-10-22（可选的 Sub2API：`sub2api.enabled`；外部 connector 放行；M6 L：模型网关配置项与发布检查）
> 关联代码：deploy/helm/opengent/、deploy/helm/opengent/templates/registry.yaml、server/internal/registry/、deploy/helm/opengent/templates/sub2api.yaml、deploy/helm/opengent/files/sub2api-init-db.sh、scripts/package-charts.sh、scripts/detect-publish-targets.sh、scripts/publish-changed.sh、.github/workflows/charts.yml、server/internal/tunnel/router.go、server/internal/cache/、deploy/helm/opengent-operator/、.github/workflows/images.yml、server/internal/gateway/gateway.go、deploy/docker/Dockerfile、server/internal/store/store.go、server/internal/pki/pki.go、server/internal/config/config.go、server/internal/store/migrations/、server/internal/modelgateway/UPSTREAM.md、server/internal/app/gatewayapp/relay_connector.go、server/internal/config/relay.go、scripts/verify-model-gateway-upgrade.sh、server/test/mgupgrade/

全部配置项、对应的环境变量与默认值见 [`server/internal/config/REFERENCE.md`](../../server/internal/config/REFERENCE.md)（由代码生成）；本文只说明部署相关的取值。

平台 Chart `deploy/helm/opengent` 部署控制面（server）、Gateway（含 Tunnel Hub 与 NodeControlService、Admin Web、用户 Web），以及可选的自带 PostgreSQL 与对象存储。执行目标集群的 Operator Chart 是 `deploy/helm/opengent-operator`（见下文"执行目标集群：Operator"）；Gateway 可以多副本（见下文"Gateway 多副本"）。

## 安装

```bash
helm install opengent deploy/helm/opengent -n opengent --create-namespace \
  --set publicURL=https://opengent.example.com \
  --set envDomain=opengent-env.example.net \
  --set tunnel.enrollPublicAddr=tunnel.example.com:8443 \
  --set tunnel.hubPublicAddr=tunnel.example.com:8444 \
  --set tunnel.serverName=tunnel.example.com
```

- **HTTP 入口**：平台域名与实例泛域名（`*.{envDomain}`）都指向 Service `<release>-gateway`。可用 `ingress.enabled` + `ingress.hosts`，或把 `service.http.type` 设为 LoadBalancer；TLS 在 Ingress 终止时 `envScheme` 仍为 `https`。实例地址不带端口（Chart 固定 `OPENGENT_HTTP__ENV_PORT=0`），对外入口必须是 `envScheme` 的默认端口（80 / 443）；`service.http.port` 改成其他端口时平台页面可用，但进不了实例。
- **节点接入**：注册（8443，`<release>-enroll`，指向 server）与隧道（8444，`<release>-hub`，指向 Gateway）是 TCP，默认 `service.tunnel.type=LoadBalancer`；节点访问到的地址写入 `tunnel.enrollPublicAddr` / `tunnel.hubPublicAddr`，`tunnel.serverName` 为节点校验的证书名。
- **数据库**：默认带一个单实例 PostgreSQL（`postgresql.enabled`，默认 `postgres:18-alpine`，PVC 挂载 `/var/lib/postgresql` 并使用镜像内置的版本化 `PGDATA=/var/lib/postgresql/18/docker`；已有自带 PostgreSQL 16 PVC 升级大版本前需先 `pg_dump` 导出并在新卷恢复，或迁往外部库）；生产建议外部高可用 PostgreSQL ≥ 15，设置 `database.url`（或放进 `secrets.existingSecret` 的 `database-url`）。server 启动时迁移，迁移由 PostgreSQL advisory lock 串行化，`server.replicas` 可以大于 1；server 与 Gateway 的 initContainer 分别等待数据库可连接、迁移创建应用角色，避免启动顺序导致的重启。生产模式下 server 与 Gateway 都要求 `database.app_role` 非空（默认 `opengent_app`，连接池切换为无登录权限角色以受 PostgreSQL RLS 约束），设为空会拒绝启动。
- **对象存储**：`objectstore.endpoint` 指向任意 S3 兼容服务（D-047），或 `objectstore.silo.enabled` 启用自带的 PGSTY Silo（AGPL-3.0，独立服务，D-049）。控制面（快照）与 Gateway（桌面端更新源）使用同一组配置。
- **Runtime 自动启动引导**（D-131）：`runtime.bootstrapImageRef` 随 Chart 发布携带对应版本的多架构 Runtime 镜像固定摘要（`repo@sha256:<64 位十六进制>`，仅填标签会直接拒绝渲染），经 `OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF` 注入控制面。控制面启动时从镜像 OCI Labels 读取版本号、T3 版本、能力声明与预装 CLI 清单并幂等登记（已存在同摘要则跳过；若启动瞬间遇到外部仓库瞬时网络故障，控制面不阻塞启动并在后台按退避策略自动重试）。默认晋升策略为 `manual`（登记并触发验证，待管理员确认发布或灰度）；私有化单租户可在「平台管理 → Runtime 版本 → 注册与校验策略」开启 `on_verified` 并配置验证项目，实现验证通过后自动发布并设为默认。离线环境可将 `runtime.bootstrapImageRef` 置空，或配合 `runtime.bootstrapManifestFile`（镜像内 `/opt/opengent/runtime.json` 副本）、`runtime.privateRegistries` / `runtime.insecureRegistries` 使用。
- **模型网关**（M6 L，[arch-model-gateway.md](arch-model-gateway.md)）：`modelGateway.enabled`（默认 `true`，D-095；`false` 时 `/m/` 一律 404）同时下发给控制面与 Gateway（`OPENGENT_MODEL_GATEWAY__ENABLED`），`attemptUnknownAfter` 下发给控制面（`OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER`，默认 `1h`，最短 `5m`）；`backendCostSyncInterval`（`OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL`，默认 `0s`：外部后端实际费用不做周期同步；`1h`–`24h` 时对开启了“记录后端实际费用”的租户周期同步，第 202 项）；打开时 Gateway 另得到 `maxRequestBytes`、`requestReadTimeout`、`maxAttempts`、`accountMaxConcurrency`、`accountMaxRPM`、`affinityTTL`、`continuationTTL`、`managementLockoutRecovery`（`restart` 默认 / `cooldown`，其他取值渲染失败；外部后端管理请求连续被拒后的暂停是否 30 分钟后自动解除）（对应 `model_gateway.*`，默认值与校验范围见该文档“运维”）；`metricsPort` 大于 0（默认 `0`）时 Gateway 在该端口提供模型网关的 `/metrics`（`OPENGENT_MODEL_GATEWAY__METRICS_LISTEN_ADDR`，容器端口 `mg-metrics`，只在 Pod 网络内，例如允许列表之外被拒的端点计数）。`pluginDigestMismatch`（`fail` 默认 / `disable_plugin`，其他取值渲染失败）同时下发给控制面与 Gateway（`OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH`），决定插件 manifest 摘要不一致时拒绝启动还是只停用该插件（`arch-model-gateway.md`“插件目录”）。模型网关挂在代换端点 8446 上，Chart 只在 `tunnel.credentialPublicAddr` 非空时监听 8446，因此打开但该地址为空时 Chart 直接失败。

## 执行目标集群：Operator

把 K8s / K3s 集群接入为执行目标（模式 A）：在 Admin Web 的接入向导（或 API）中创建 `kubernetes` 类型的机器并生成注册令牌，在能访问该集群、装有 `curl` 与 `helm` 的终端执行响应中的安装命令：它把令牌写入临时目录，用 `curl` 从平台下载 Operator Chart（`{publicURL}/install/opengent-operator.tgz`，打包在 Gateway 镜像中，版本与平台相同；生产环境只允许 HTTPS），再执行 `helm upgrade --install opengent-operator <下载的 Chart> --namespace opengent-system --create-namespace --set-string platform.* … --set-file registration.token=…`。先下载再安装是因为 helm 直接安装 URL 时会先遍历本机配置的 Chart 仓库，任一仓库缺少索引缓存就会失败。内网环境可用控制面配置 `tunnel.operator_chart` 改为自己的 Chart 仓库或 OCI 地址，此时由 helm 获取并带 `--version` 固定为控制面的版本。

- 必须装在 `opengent-system`：实例的 NetworkPolicy 只放行该命名空间的入站，Chart 在其他命名空间安装时直接失败。
- CRD `AgentInstance` 位于 Chart 的 `crds/`，由 Helm 在首次安装时创建（升级不修改 CRD，CRD 变更时需先 `kubectl apply -f crds/`）。卸载 Chart 不删除 CRD 与实例命名空间。
- 出站代理（`egress.enabled`，默认开启）：DaemonSet `opengent-egress` 与 Service 随 Chart 部署，镜像为同版本的 `egress`；实例出站只能经它访问白名单域名（`arch-egress.md`）。
- 默认两个副本以 Lease 选主；只有主副本调和实例并连接 Tunnel Hub。Operator 需要能访问 `platform.enrollAddr`（首次注册）与 `platform.hubAddr`，地址与证书名同 Node Agent 的安装参数。
- 自定义镜像构建机（CI7a）：在登记为构建机的集群上加 `--set builds.enabled=true`（创建命名空间 `opengent-builds` 与 Operator 在其中的权限，并设置 `OPENGENT_OPERATOR_BUILDS_ENABLED=1`）。默认 `builds.enabled=false` 时 Chart 设置 `OPENGENT_OPERATOR_BUILDS_ENABLED=0`：CRD 照常安装，Operator 不监视 ImageBuild（没有构建命名空间与权限），派发到该集群的构建以 `PREPARE_FAILED` 结束并提示开启；已有安装升级时先 `kubectl apply -f crds/`（Helm 不升级 CRD）。`builds.buildkitImage` / `builds.trivyImage` 可指向内网同步的 BuildKit / Trivy 镜像（digest 固定），`builds.javaDB=true` 时每次构建也下载 Java 索引库。见 `ops-image-build.md`"K8s / K3s 构建机"。
- `scheduleTimeout`（默认 `10m`，环境变量 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT`）：实例 Pod 无法调度时等待的时间，超过后撤回这次启动（StatefulSet 缩到 0，卷保留），实例以 `NO_CAPACITY` 失败。应小于控制面的 `lifecycle.ensure_timeout`（默认 15 分钟）；节点自动扩缩器加节点较慢时调大。
- 身份保存在 Secret `opengent-operator-identity`（注册后令牌即失效）。迁移到另一个平台：卸载 Chart、删除该 Secret，用新令牌重新安装。
- Operator 镜像仓库 `opengent/operator` 必须是公开的（与其他平台镜像一致），否则集群匿名拉取失败（`ImagePullBackOff`）；私有仓库需要通过 `image.pullSecrets` 提供凭据。
- 本地验证：OrbStack Kubernetes 1.36 上平台 Chart + Operator Chart，安装后 5 秒内机器 `Ready`；在其上创建实例（真实 Runtime 镜像）约 12 秒 `running`，停止、启动、休眠、唤醒、删除与到期清除均正常；删除主副本 Pod 后新的主副本接管，实例 Pod 不变、资源无重复。

## Gateway 多副本

`gateway.replicas` 大于 1 时必须配置 Redis 协议的缓存（Chart 在未配置时直接失败）：`redis.url`、`redis.existingSecret`（键 `redis-url`），或 `redis.bundled.enabled=true` 启用自带的 Valkey（BSD 许可的 Redis 分支，单实例、不持久化，密码由 Chart 生成）。

- 节点（Node Agent、Operator）经 `<release>-hub` 连到任一副本；该副本把"节点 → 本副本 Pod 地址:8445"写入 Redis（45 秒有效、每 15 秒续期，会话结束时只删除自己写入的记录）。
- 控制面经 `<release>-gateway-control`、用户经 HTTP 入口到达任一副本；节点不在本副本时，按归属记录以平台组件证书转发到持有隧道的副本（转发请求带标记，接收方只在本地处理，不会循环转发）。
- 持有隧道的副本退出时，节点在其终止宽限期结束后重连到其他副本并覆盖记录；期间请求仍由正在终止的副本处理。Redis 重启后记录在下一次续期时恢复（最多 15 秒内转发失败，按节点离线重试）。
- 本地验证：OrbStack Kubernetes 1.36，Gateway 2 副本 + 自带 Valkey + Operator：经不持有隧道的副本发送控制消息并打开到实例 Runtime Agent 的数据流成功；删除持有隧道的 Pod 后约 35 秒归属切到新副本，两个副本仍都能到达实例，停止 / 启动各 4 秒完成。

## 公网中继连接器（可选）

平台不能对公网开放、又要接入 E2B 时，Gateway 向外连接公网中继（D-080；中继的部署、签发与排障见 [ops-sandbox-target.md](ops-sandbox-target.md)"公网中继"）。`gateway.relay.peers` 为空时不启用（默认）。

```yaml
gateway:
  relay:
    peers:
      - name: hk-1                    # opengent-relay init --name
        addr: relay.example.com:7443  # 中继的连接器端口
        spkiSha256: "…"               # opengent-server relay sign 打印的 spki_sha256
    connectionsPerPeer: 2
    maxStreams: 2048
    certTTL: 2160h
    metricsPort: 0                    # >0 时在该端口提供连接器的 /metrics（Pod 网络内）
```

- Chart 生成 Gateway 的 `OPENGENT_RELAY__*`：`PEERS`（`名称@地址#指纹`，缺任一字段时 Chart 直接失败）、`ENROLL_UPSTREAM=<fullname>-enroll:8443`（注册流量透传到控制面）、`CONNECTIONS_PER_PEER`、`MAX_STREAMS`、`CERT_TTL`、`REPLICA`（Pod 名）、`METRICS_LISTEN_ADDR`。
- 只需要 Gateway Pod 能出站访问中继的连接器端口；不新增 Service 或对外端口。每个副本都连接所有中继，多副本时天然分担。
- 签发在控制面 Pod 内运行：`kubectl exec -i deploy/<fullname>-server -- opengent-server relay sign --name hk-1 < hk-1.csr > hk-1.pem`。
- 沙箱目标经中继接入还需要控制面的中继地址：`tunnel.relayEntry.enrollAddr` / `hubAddr` / `credentialAddr`（默认为空，不启用；生成控制面的 `OPENGENT_TUNNEL__RELAY_ENTRY__*`）。注册与 Hub 必须同时填写；`tunnel.credentialPublicAddr` 非空时代换地址也必须填写（控制面启动时校验）。之后租户管理员在机器详情中把目标的平台入口改为"公网中继"（ops-sandbox-target.md"按目标启用"）。

## 平台内置镜像仓库（可选，自定义镜像）

`registry.enabled=true` 部署 CNCF Distribution v3（`registry.image`，digest 固定）作为自定义镜像（D-081）的平台仓库：

- 鉴权：token 模式，控制面是唯一的签发方（`GET /api/v1/registry/token`，realm 为 `publicURL`）。签名私钥与自签名证书
  在 Secret `<release>-registry-token`（键 `token.key`、`token.crt`）中，首次安装时由 Chart 生成（RSA）并在升级时沿用；
  也可用 `registry.existingSecret` 自行提供（ECDSA P-256 或 RSA）。仓库只挂载证书。
- 访问：仓库只有 ClusterIP Service，经 Gateway 的 `/v2/` 对外提供；镜像引用中的仓库地址 `registry.host` 默认为 `publicURL`
  的主机（令牌接口 realm 与仓库同主机，SSH 节点的 go-containerregistry 才接受）。Ingress 需要允许大请求体（镜像层），
  例如 nginx 的 `proxy-body-size: "0"` 与较长的读写超时。
- 存储：`registry.storage=s3`（默认）复用 `objectstore` 的连接与桶，前缀 `registry/`，可多副本；blob 不重定向到对象存储的
  预签名地址（节点只需要能访问平台地址）。`filesystem` 使用 PVC，只能 1 个副本。
- 拉取凭据：Docker / SSH 节点每次拉取一个单仓库、10 分钟的令牌；K8s 实例命名空间中的 `og-registry` Secret 保存按
  "目标 × 租户"签发的机器人凭据（模式 A 由 Operator、模式 B 由隧道组件写入，Pod 以 `imagePullSecrets` 引用）。
  模式 A 的 Operator Chart 已有集群级 `secrets` `create` / `patch`（引导 Secret 也需要），无需改动；模式 B 的隧道组件
  需要 RBAC 清单中 `resourceNames: [og-registry]` 的 `create` / `patch`（2026-10-23 加入）：此前执行清单的集群要从机器详情
  重新获取并执行清单，否则使用自定义镜像的实例以 `REGISTRY_SECRET_FORBIDDEN` 失败（标准镜像不受影响，集群保持 Ready，
  凭据检查给出告警 `custom_image_pull_secret`，显示在机器详情的凭据卡片中，开启构建服务时并通知租户管理员）。
- 回收与构建机安全：`imageBuild.enabled=true` 时控制面每小时把不再被引用 7 天的构建标记为 `pruned` 并删除 manifest；blob 用仓库的
  `registry garbage-collect --delete-untagged /etc/distribution/config.yml`（先把仓库缩容到 0，或切换只读模式）在
  维护窗口执行。`imageBuild.requireSandboxedBuilders` 默认 `true`（构建机必须提供 gVisor / Kata 沙箱）、`imageBuild.allowTenantBuilders` 默认 `false`（禁止租户自有机器登记为构建机）；生产模式下开启 `imageBuild.enabled=true` 时，若关闭 `requireSandboxedBuilders` 而未同时显式开启单租户自建的 `allowTenantBuilders=true`，控制面拒绝启动（注意开关本身不校验部署中实际只有一个租户；资源池 `role=builder` 构建机始终独立强制沙箱）。

## 发布

CI 工作流 `images` 在 main 与 `v*` 标签上按 `scripts/detect-publish-targets.sh` 推导的改动范围，将多架构镜像 `{server,gateway,node,egress,operator,relay}:{版本}` 增量推送到 `registry.cn-hangzhou.aliyuncs.com/opengent`（D-047）：只重新交叉编译并构建推送受影响组件，未改动组件通过 `docker buildx imagetools create` 服务端零上传复用前序版本标签（缺失时自动回退构建），无组件改动时直接跳过构建。镜像标签即二进制版本：标签构建为 `v0.2.0`，main 上的构建为短提交号；该提交仍是 main 最新提交时仅移动本次改动组件的 `latest`（每个提交单独成组、可能并行完成，旧提交不覆盖新提交）。Go 可执行文件在 runner 上按目标子集交叉编译（`scripts/build-image-binaries.sh --targets …`，Go 构建缓存持久），镜像以 `GO_BINARIES=go-prebuilt` 打包，仅在改动 `node` 时启用 QEMU（D-097）。

- **Operator Chart** 在构建 Gateway 镜像时打包进 `/opt/opengent/install/opengent-operator.tgz`（由 `/install/opengent-operator.tgz` 提供）：Chart 版本 `v0.2.0` → `0.2.0`、提交号 → `0.0.0-g{提交号}`，appVersion 为镜像标签，因此 Operator 总是使用与平台同版本的镜像（D-052）。
- **平台 Chart 与 Operator Chart** 在打 `v*` 标签时由 CI 工作流 `charts` 打包（`scripts/package-charts.sh`：Chart 版本 = 标签去掉 `v`，appVersion = 标签），上传为 GitHub Release 附件，同时附 SHA-256 校验文件（D-054）。默认发布到本仓库的同名 Release；仓库变量 `CHART_RELEASE_REPO` 可改为公开的发布仓库（需要 Secret `CHART_RELEASE_TOKEN`）。本仓库是私有的，附件需要 GitHub 凭据才能下载：私有化交付前应启用公开的发布仓库，或把 Chart 随交付物一起提供。
- 安装发布版：`helm install opengent https://github.com/<发布仓库>/releases/download/v0.2.0/opengent-0.2.0.tgz -n opengent --create-namespace …`（私有仓库可先 `gh release download v0.2.0 -R opengent7/opengent -p 'opengent-*.tgz'`）。开发中的版本从仓库目录 `deploy/helm/opengent` 安装，并用 `--set image.tag=<提交号>` 指定 main 上发布的镜像。

### 发布检查：模型网关（M6 L）

模型网关默认开启（D-095：首版只支持 API Key 供应商，订阅账户按供应商逐个开放）；租户安全策略 `instance_model_gateway` 自 D-123 起默认开启（升级迁移对已有单连接供应商且未发布路由组的存量租户显式保留 `false`）。每次发布逐项确认：

1. **镜像**：自有内核编入 `cmd/gateway`，随 `gateway` 镜像发布，没有单独的镜像，也不部署原版 Magpie。上游同步与本地补丁记录在 `server/internal/modelgateway/UPSTREAM.md`，发布说明列出本次是否同步了上游（upstream / fork SHA 是否变化）。
2. **配置**：Chart 默认 `modelGateway.enabled=true`（D-095；若已有 release values 或 `--reuse-values` 显式保留了历史 `false`，升级后仍以显式值为准）。开启时确认 `tunnel.credentialPublicAddr` 可从实例访问；其余配置项的默认值为 128 MiB、`60s`、`3`、`0`（不限）、`0`（不限）、`1h`，超出范围时 Gateway 启动失败（`config.Gateway.Validate`）。控制面与 Gateway 必须使用同一个 `enabled` 值。
3. **迁移顺序**：模型网关与 LLM 用量的迁移（`20261021120000_llm_usage` 起，目前到 `20261023140000_llm_usage_request_detail`；其中 `20261022120000`、`20261022200000` 属于其他功能）只增加表、列与约束，由新版本 server 启动时执行，先于 Gateway 就绪（Gateway 的 initContainer 等待迁移）。小时汇总 `llm_usage_hourly` 的唯一键两次增加维度：`20261022090000_llm_usage_cost`（路由组与费用口径）与 `20261023100000_llm_usage_served_model`（服务模型）。
   - 滚动升级期间仍在运行的、早于 `20261022090000` 的 server，其 `usage_rollup` 写小时汇总会失败（`ON CONFLICT` 找不到旧唯一键，SQLSTATE `42P10`，不写入任何行，River 以 INFO 级 `jobexecutor.JobExecutor: Job errored`、`job_kind=usage_rollup` 记录并重试），直到它被替换；新版本启动后重新计算最近的小时，不丢数据也不重复。滚动升级窗口内出现该错误属预期。介于 `20261022090000` 与 `20261023100000` 之间的版本按"先删后写"重算整小时，不会失败（其写入的 `served_model` 为空，新版本下一次汇总补齐；按代码核对，未实测）。
   - 旧版本二进制可以在迁移后的数据库上启动（goose 不拒绝它不认识的新版本），模型网关与 LLM 用量之外的新迁移也要保持它可用。`20261023150000_custom_images` 曾把自定义镜像的三项套餐配额（`custom_images`、`image_storage_gib`、`image_build_minutes`）写进 `plans.default_quotas`，而早于它的 server 以严格模式解析该列，窗口内读取套餐配额的接口（`GET /tenants/{tenant}`、新建项目等）返回 `500`（`unknown field "custom_images"`）；`20261024020000_plan_image_quotas` 把这三项原样移到 `plans.image_quotas`（生效配额与接口返回不变），从早于自定义镜像的版本滚动升级时不再需要先停旧 server（2026-10-24 实测，见第 6 项）。仍然要注意：窗口内不要在新版本中给租户或项目设置这三项配额覆盖（`tenants.quota_overrides`、`projects.quota_overrides`），旧 server 读到这些键时对该租户 / 项目仍返回 `500`，滚动升级完成后再设置。从本版本起，读取已保存的配额时忽略未知键、只在 API 输入上严格校验，之后新增的配额项不再影响旧版本。
4. **回滚**：
   - 首选关闭开关：`modelGateway.enabled=false` 后 `helm upgrade`，Gateway 的 `/m/` 回到 `404`，不需要回退数据库，模型网关的配置、账本与小时汇总都保留，`/p/` 不受影响；租户策略 `instance_model_gateway` 已关闭的租户，实例在下一次启动类操作（start、wake、restart、rebuild、restore）时改回模型供应商（代换 / 直接注入）；策略仍开启的租户只走模型网关，下一次启动类操作后不再下发模型（`instance.warning`，`code=no_model_route`、`reason=gateway_unavailable`），需要租户管理员关闭策略才恢复模型供应商。运行中的实例在重启前调用 `/m/` 会失败。重新打开开关即恢复，不需要重新配置。
   - 回退二进制到不含这些迁移的版本时，先停掉全部 server 与 Gateway，用当前版本的迁移文件以表所有者（server 启动时执行迁移的数据库账号）身份在 `server/` 目录执行 `go tool goose -dir internal/store/migrations postgres "$DATABASE_URL" down-to <目标版本的最后一个迁移>`（每个迁移都有 down），再部署旧镜像；旧二进制不认识新迁移，不能自己回退。`down-to` 回退目标之后的**全部**迁移，包括与模型网关无关的（例如自定义镜像、镜像仓库凭据），它们的数据随之删除，执行前核对目标版本与要删除的迁移（`goose … status`）。
   - 回退 `20261023100000` 与 `20261022090000` 会把只在服务模型 / 路由组 / 费用维度上不同的小时汇总合并回旧键：请求、Token 合计不变，小时汇总的费用列删除（费用合计丢失），事件表的费用列保留。回退 `20261021180000_model_gateway` 会删除模型网关的连接、账户（含密文与账户密钥）、目录、路由组与发布版本；回退 `20261021120000_llm_usage` 会删除全部 LLM 用量（事件、尝试、小时汇总，包括 `/p/` 的记录）。执行前先导出或确认不再需要。再次升级时迁移重新执行，模型网关需要重新配置，账本从空开始。
5. **外部 connector 兼容性**：三个 connector 锁定外部后端版本——CLIProxyAPI `v8.0.36`、New API `v1.0.0-rc.44`、Sub2API `0.2.16`（版本、错误分类与部署条件见 arch-model-gateway.md“外部 connector 与发布状态”，fixture 在 `server/internal/modelgateway/connector/`）。三者都已放行成员流量（产品负责人 2026-10-22）；已知情况与部署条件记在各插件的兼容性记录（`server/internal/modelgateway/catalog/compatibility/<plugin_key>.json` 的 `known_issues`：外部后端在上游出错时把上游错误文本写进它自己的日志；Sub2API openai 平台分组需要 `allow_messages_dispatch` 才接受 Messages；New API OpenAI 渠道上 Messages 客户端在 `conversion=backend` 时流缺 `message_stop`，用 `conversion=opengent`；CLIProxyAPI 未配置的模型为 400），Admin Web 在连接的新建 / 编辑对话框与详情页读插件目录显示锁定版本与这些说明（文案按 `code` 本地化）。升级 connector 的锁定版本时，同时修改兼容性记录、`admin-web/src/features/model-gateway/connectorCompat.ts`（目录读不到时的版本与管理级别）、arch-model-gateway.md 与本清单。CLIProxyAPI、New API 的镜像由服务运维方按锁定版本（建议用摘要固定）自行部署；Sub2API 可由本 Chart 按需部署（见下节），只引用其官方仓库的锁定镜像，不转存。
6. **升级 / 回滚实测**：`scripts/verify-model-gateway-upgrade.sh`（不在 `make test` / `make test-int` 中运行，约 1 分钟）从 git 构建四个版本的 server 与 gateway——old（模型网关迁移之前的 main）、mid（`20261022090000` 之前的 main）、preimg（`20261023150000_custom_images` 之前的 main）与当前检出——在本机直接运行（只监听 127.0.0.1 的随机端口），数据库是临时 PostgreSQL 容器（标签 `opengent.test=mgup`，结束时删除），执行 `server/test/mgupgrade` 的两个测试（`MGUP_RUN` 可只运行其一）。`TestModelGatewayUpgradeRollback`：old 经 API 建租户、项目、成员与代换供应商，实例注册后 `/p/` 正常 → 新版本 server 在 old 仍运行时迁移（old 的 `GET /tenants/acme` 与新建项目必须成功，其余写操作只记录）→ 开关默认关闭时旧数据不变、`/m/` `404`、`/p/` 正常 → 打开开关，经 API 配置自有连接、账户、带价格的目录与路由组并发布，`/m/anthropic` 与 `/m/chat` 经假上游成功，核对事件、尝试、小时汇总与 `GET /usage/llm` → mid 的小时汇总失败且不写入，新版本重算后不重复 → 回滚 A → `down-to` mid 的最后一个迁移并运行 mid（`/m/`、`/p/` 与汇总正常）→ `down-to` old 的最后一个迁移并运行 old → 再次升级。实例不是真实容器：实例行与引导令牌由测试写入数据库，再用 Runtime Agent 的注册代码换取实例证书，以该证书调用凭据代换监听；上游是假上游；模型网关连接与代换供应商的地址在库中指向假上游（管理接口拒绝回环地址）；小时汇总所需的"已结束的小时"由测试把事件时间前移两小时模拟。没有覆盖：Helm 的 `helm upgrade` / initContainer、多副本、真实 Runtime 与 Agent 的实例配置下发（关闭开关后的下一次启动由集成测试覆盖）、外部 connector。`TestPlanQuotasRollingUpgrade`：preimg 建租户 → 新版本 server 在 preimg 仍运行时迁移，`pln_default` 的 `default_quotas` 中没有镜像配额键，preimg 的 `GET /tenants/acme`、`GET /plans`、`GET /quotas` 与新建项目成功；新版本的租户详情、套餐列表与 `GET /quotas` 仍是 10 / 20 / 600 → 新版本修改套餐的镜像配额（写入 `image_quotas`）后 preimg 照常，preimg 修改套餐不影响镜像配额 → `down-to 20261024010000` 合并回 `default_quotas`、再次升级移出且值不变 → `down-to` preimg 的最后一个迁移并运行 preimg。2026-10-24 在当前 main（`d7954b22`，old = `37ac6f12`，mid = `c21535d5`）上通过，结论已写入上面第 3、4 项；同日加入 `TestPlanQuotasRollingUpgrade` 后在修复分支上通过（见第 3 项）。
7. **Helm 部署实测（2026-11-05）**：main 的 Chart（模型网关默认关）`helm upgrade` 到默认开启的 Chart，`gateway.replicas=2` + 自带 Valkey，Operator 接入的 K8s 机器上真实 Runtime 的实例：`/p/` 与 `/m/`（原生与跨协议）的真实回合、账本与正文红线检查通过，两个副本都处理了模型流量（`plan-model-gateway-plugins.md` §10）。

### 发布闸门：实例环境 ID（D-118）

迁移默认把 `platform_settings.environment_id_rollout` 设为 `pending`。**常规升级（含合入 #481 之后）不要执行 `complete`**——当前阶段只交付 `pending`，所有实例继续对外返回 `environment_id_status=confirming`、`environment_id_pending=true`。

仅在后续"被动访问不唤醒"的服务端改动（worker、Gateway 与配对 API，`plan-client-instance-environment.md` 步骤 6）已在全部副本部署完毕、旧流量与旧队列作业排空、且数据库迁移已由 server 正常完成后，才在控制面 Pod 内切换闸门（该 CLI 子命令本身不执行数据库迁移）：

```bash
kubectl -n opengent exec deploy/<fullname>-server -- opengent-server rollout environment-id complete
# 紧急停止对外暴露 applied（写审计 setEnvironmentIdRollout）：
kubectl -n opengent exec deploy/<fullname>-server -- opengent-server rollout environment-id pending
```

注意：把闸门切回 `pending` 只停止对外暴露 `applied` 并通知在线客户端重新同步，**不能**使不支持"被动访问不唤醒"的旧版本成为安全回滚目标。

## Sub2API（可选）

Sub2API（模型网关的外部后端 `plugin_key=sub2api`，LGPL-3.0，作为独立服务运行、不修改）默认不部署。运维方选择接入时：

```bash
helm upgrade --install opengent deploy/helm/opengent -n opengent --reuse-values --set sub2api.enabled=true
```

- **组成**：StatefulSet `<release>-sub2api`（1 副本）运行锁定镜像 `sub2api.image`（`weishaw/sub2api:0.2.16@sha256:799e9b4e…`）与 Valkey 边车（只监听 Pod 回环，AOF 持久化到 PVC `redis-data`，`sub2api.storage` 默认 1Gi）；Service `<release>-sub2api:8080`。Sub2API 以 `AUTO_SETUP` 启动，每次启动按环境变量写配置并执行自己的迁移（幂等），`/app/data` 不持久化。
- **数据库**：Sub2API 0.2.16 的迁移写死 `public` schema，不能放进平台库的 schema，因此使用同一 PostgreSQL 实例上的独立数据库 `sub2api`（`sub2api.database.name`）与专用登录角色 `sub2api`（`sub2api.database.user`：不是超级用户，不能建库、建角色，不继承其他角色、不能 `SET ROLE opengent_app`，对平台库的表没有任何权限）。平台库、RLS 与 `opengent_app` 不变。
  - 自带 PostgreSQL（`postgresql.enabled`，`sub2api.database.host` 为空）：Pod 的 init 容器以平台库所有者 `opengent` 执行 `files/sub2api-init-db.sh`（与 Compose 同一脚本），幂等建立角色与数据库并同步密码。
  - 外部 PostgreSQL：必须设置 `sub2api.database.host`（未设置时 Chart 渲染失败），并由 DBA 预先执行一次（密码与 Secret 的 `db-password` 一致）：
    ```sql
    CREATE ROLE sub2api LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD '<db-password>';
    CREATE DATABASE sub2api OWNER sub2api;
    REVOKE ALL ON DATABASE sub2api FROM PUBLIC;
    GRANT CONNECT, TEMPORARY ON DATABASE sub2api TO sub2api;
    ```
    迁移需要 `CREATE EXTENSION pg_trgm`（受信任扩展，数据库所有者即可创建；托管数据库需允许该扩展）。
- **密钥**：Secret `<release>-sub2api`（`db-password`、`redis-password`、`admin-password`、`jwt-secret`）首次安装时生成、升级时沿用；也可用 `sub2api.existingSecret` 提供。
- **部署条件**（plan-model-gateway-plugins.md §2.4）：Chart 设置 `GATEWAY_LOG_UPSTREAM_ERROR_BODY=false`、`OPS_ENABLED=false`、`LOG_OUTPUT_TO_FILE=false`、`GATEWAY_MAX_ACCOUNT_SWITCHES=1`；Prompt Audit 是 Sub2API 控制台中的设置，默认关闭，保持关闭。已知情况：上游出错时 Sub2API 仍把上游错误文本写到标准输出与其 `ops_system_logs` 表（无配置可关，默认保留 30 天），产品负责人 2026-10-22 接受，不阻塞成员流量。
- **接入**：`kubectl -n opengent port-forward svc/<release>-sub2api 18080:8080` 打开控制台，以 `sub2api.adminEmail` 与 Secret 中的 `admin-password` 登录；首次须完成 Sub2API 的"部署与运营合规承诺"确认（运营方自己的确认），再建 group、上游账户与推理 Key（推理 Key 按所属用户的余额计费，余额为 0 时返回 403）。在 Admin Web 新建 Sub2API 连接，地址填 `http://<release>-sub2api:8080`，推理凭据填该 Key。Gateway 到 Sub2API 与 Sub2API 到上游供应商的出站由集群网络控制。
- **专属后端级别**：`sub2api.enabled` 时 Chart 为控制面与 Gateway 设置 `OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS`（Service `<release>-sub2api` 的短名、`.<namespace>`、`.svc`、`.svc.cluster.local` 四种写法，端口 8080）：指向它的租户连接不能使用 dedicated 管理级别，Admin API Key 不交给租户（产品决定 165，arch-model-gateway.md“专属后端级别”）。
- **本地验证**（2026-10-22，OrbStack Kubernetes）：只应用 Chart 渲染出的 PostgreSQL 与 Sub2API 资源，init 容器建库后 Sub2API 两个容器就绪，`/health` 正常、管理员可登录，删除 Pod 后重建正常（迁移与管理员初始化幂等）。三种协议的 connector 冒烟在 Compose 上运行（ops-deploy-compose.md）。

## 密钥与 CA

未指定 `secrets.existingSecret` 时，Chart 首次安装生成签名密钥、主密钥、初始管理员密码与数据库密码（Secret `<release>-secrets`）；未指定 `ca.existingSecret` 时生成平台内部 CA（Secret `<release>-ca`，PKCS#1 RSA）。两者带 `helm.sh/resource-policy: keep`，升级时用 `lookup` 沿用原值：**签名密钥变化会使令牌失效，主密钥变化会使已加密的密钥无法解密，CA 变化会使已注册节点失效**。生产环境建议自行管理这些 Secret：

| Secret | 键 |
| --- | --- |
| `secrets.existingSecret` | `signing-key`、`master-key`（各为 32 字节的 Base64）、`admin-password`、外部数据库时 `database-url` |
| `ca.existingSecret` | `ca.pem`、`ca-key.pem`（PKCS#8、PKCS#1 RSA 或 SEC1 EC 私钥） |

初始管理员密码：`kubectl -n <ns> get secret <release>-secrets -o jsonpath='{.data.admin-password}' | base64 -d`。

## 安全设置

server 与 Gateway 以 distroless nonroot 镜像运行：`runAsNonRoot`、只读根文件系统、`drop: [ALL]`、禁止提权、seccomp RuntimeDefault、不挂载 ServiceAccount 令牌。

## 限制（当前）

- 桌面端更新源：配置对象存储后 Gateway 从桶中的 `platform/downloads/desktop/` 提供（M2 S5，发布方法见 `ops-desktop-release.md`）；Gateway 的本地下载目录仍是 emptyDir，只作为回退。
- 本地 / 测试验证：OrbStack Kubernetes 1.36 上 server 2 副本 + 自带 PostgreSQL + Silo 安装 0 重启，健康检查与登录通过，`helm upgrade` 后 CA 与密钥不变、原令牌仍有效。
