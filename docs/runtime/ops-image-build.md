# 自定义镜像构建机运维

> 状态：有效
> 最后核对：2026-12-03（基线提交 13de2009；排查标签按同修订×Runtime×架构的最新成功构建落标并清理被不同 digest 新构建取代的旧记录，日志清理优先于仓库打标且打标带独立超时预算）。此前 2026-12-02（混合架构 K8s 集群按就绪成员节点架构参与构建机选择与自定义镜像实例容量估算，全成员封锁调度的集群不参与构建派发，显式指定沙箱目标时固定按 amd64 解析自定义镜像构建）。此前 2026-11-26（关闭 require_sandboxed_builders 只放宽 build_enabled 的租户机器，资源池构建机总是要求沙箱运行时）。此前 2026-11-25（生产模式下关闭 require_sandboxed_builders 须同时开启 allow_tenant_builders）。此前 2026-11-06（资源池中的独立 Docker 构建机真实验收：构建、扫描、SSH 主机上的在线验证与成员实例，见"已验证"）。此前 2026-10-31（CI7 账号无关项：K8s / K3s 构建机支持可选 PVC 跨构建缓存；出站代理的拦截日志已由 Operator 经隧道采集，实例与构建 ID 都能写入 `egress_blocks`；租户级构建没有项目 / 所有者时按空值归属，仅租户管理员可见）。此前 2026-10-29（Docker 构建机的构建器启动失败归为 `PREPARE_FAILED` 并带原因，构建命令因网络错误失败时提示检查出站规则，见"排障"）。此前 2026-10-26（漏洞库来源切换的原因：每个来源下载失败时构建日志写一行原因分类与脱敏详情及接着尝试的来源，Docker 构建机的 Node Agent 另记结构化 Warn，见"漏洞库"与"排障"）。此前同日（Docker 机器上的成员实例使用发布的自定义镜像：gVisor Docker 构建机构建与在线验证、单仓库拉取令牌、成员 Web 用例，回环地址上的平台仓库不需要改 Docker 守护进程配置，见"已验证"与"实例使用自定义镜像"）。此前同日（#333 之后的构建机复验：K3s 上 runc 与 gVisor 构建机的完整构建与重新扫描、Docker 构建机以 Kata 为运行时不可用（#335）、成员实例使用发布的自定义镜像，见"已验证"）。此前同日（Node Agent 与 Operator 在连接期间每分钟重新读取能力，沙箱运行时与 RuntimeClass 变化后 1 分钟内上报，不再需要重启，见"登记构建机"第 3 步）。此前同日（Docker 构建机不再使用 Kata：只注册了 Kata 的 Docker 构建机视为没有沙箱运行时，构建不派发给它，见"前提"与"排障"）。此前同日（Kata 构建机测试机验收：K3s + kata-deploy 4.2.0 的 `kata-qemu` 上构建、扫描、发布与重新扫描通过，Kata 配置需要 virtiofsd `--xattr` 与 `emptydir_mode = "block-plain"`，见"准备 K8s / K3s 构建机"第 4 步与"已验证"；同日 K8s 构建机上的重新扫描：ImageBuild CRD 不再要求推送目标，旧 CRD 下 `:rescan` 以 `PREPARE_FAILED` 结束，升级时 `kubectl apply -f crds/`；K8s 构建 Pod 不再使用 subPath：扫描容器把漏洞库卷整体只读挂载并在缓存目录中链接，Kata 以块设备挂载 emptyDir 时也能读到漏洞库）。此前同日（镜像存储配额换算与剩余额度采用饱和计算，防止整数溢出）。此前同日（修订发布的 `when_idle` 重启前读取实例内活跃度，第 329 项）。此前 2026-10-25（构建日志的保留天数按平台设置 `log_retention_days`）。此前 2026-10-24（gVisor 构建机测试机验收：Docker 与 K3s 构建机在 runsc release-20260727（systrap）下真实构建通过，runsc 须注册为 Docker 运行时，构建产物与扫描报告改写到随容器删除的匿名卷，见"一次构建在构建机上做什么"与"已验证"；同日管理开关：租户镜像策略与平台镜像构建设置中的在线验证频率、租户公用镜像必须验证、审批前构建、疑似密钥检测范围、Runtime 拉黑的处理与等待时长、`:upgrade` 等待镜像构建、修订发布的 when_idle、成员显式选择标准镜像、超级管理员只读、仓库令牌逐次审计、构建服务开启后补发 K8s 告警通知、节点回收阈值下发，见"管理开关"；同日 K8s 构建机开关：Operator 只在 `builds.enabled=true`（`OPENGENT_OPERATOR_BUILDS_ENABLED`）或自动检测到 CRD 与构建命名空间权限时调和构建，构建调和使用独立缓存、失败不影响 Operator，默认安装的集群派发构建以"image builds are not enabled"结束；同日 M7-8：沙箱目标运行自定义镜像，构建回收后清理沙箱目标上的副本；套餐的镜像配额存放在 `plans.image_quotas`；镜像用量：`GET /quotas` 的 `images`、项目级 `custom_images`、报表的 `image_build_seconds` / `image_storage_gib_hours`；K8s 构建机日志：容器结束后完整读取日志，结果行不再依赖跟随流；K8s 实例：Pod 的 `kubernetes.io/arch` 选择器、模式 B `og-registry` 写入权限与 `REGISTRY_SECRET_FORBIDDEN`；CI6c：平台区跨租户构建队列 `GET /platform/image-builds`；CI7a：K8s / K3s 构建机，含与 CI4 相同的结构检查、冒烟、扫描与存储配额；CI5：实例使用自定义镜像、Runtime 发布后的自动重建、节点侧镜像回收；CI6b：Admin Web 平台区"镜像构建"页（限额、架构与扫描下限）与漏洞报告中的库过期提示；CI6a：Admin Web 机器详情中的构建机设置；自定义镜像 CI4：结构检查与规范化、冒烟、Trivy 扫描与策略、豁免与重新扫描、在线验证、发布、存储配额与回收；CI3：Docker 构建机、一次性 rootless BuildKit、日志、取消与超时、构建分钟）
> 关联代码：server/internal/service/custom_image_build.go、server/internal/service/custom_image_gate.go、server/internal/service/runtime_verification.go、server/internal/service/registry.go、server/internal/domain/image_build.go、server/internal/domain/image_scan.go、server/internal/domain/image_check.go、server/internal/nodeagent/build.go、server/internal/nodeagent/image_check.go、server/internal/nodeagent/image_scan.go、server/internal/provider/docker/build.go、server/internal/provider/docker/scan.go、server/internal/store/migrations/20261023180000_custom_image_build_pipeline.sql、server/internal/store/migrations/20261023190000_custom_image_scan_publish.sql、server/internal/lifecycle/queue.go、server/proto/tunnel/v1/tunnel.proto、admin-web/src/features/machines/components/BuilderCard.tsx、server/internal/service/instance_image.go、server/internal/lifecycle/image.go、server/internal/domain/instance_image.go、server/internal/provider/docker/image_cache.go、server/internal/provider/systemd/rootfs_gc.go、server/internal/nodeagent/image_gc.go、server/internal/store/migrations/20261023210000_custom_image_instances.sql、server/internal/imagebuild/（漏洞库来源失败原因：scan_source.go）、server/internal/operator/build.go、server/internal/operator/egress.go、server/internal/provider/k8s/build.go、server/internal/provider/k8s/build_reconcile.go、server/internal/provider/k8s/build_controller.go、server/internal/provider/k8s/build_client.go、server/internal/provider/k8s/api/v1alpha1/imagebuild_types.go、deploy/helm/opengent-operator/templates/builds.yaml、server/internal/store/migrations/20261023230000_platform_image_builds.sql、admin-web/src/features/platform/components/ImageBuildQueue.tsx、server/internal/service/quota.go、admin-web/src/features/custom-images/components/ImageQuotaCard.tsx、server/internal/app/operatorapp/operator.go、server/internal/domain/image_switches.go、server/internal/service/image_switches.go、server/internal/store/migrations/20261024140000_image_switches.sql

自定义镜像（PRD §9.6，D-081）的构建在**构建机**上进行：超级管理员登记的 Docker 机器（运行普通的 Node Agent）或 K8s / K3s 集群（Operator 模式 A 或 API 直连模式 B，见下文"K8s / K3s 构建机"），不运行实例。方案见 `docs/archive/plan-custom-images.md` 第四节；本文是部署与排障。

## 前提

- 部署配置：`OPENGENT_IMAGE_BUILD__ENABLED=true`，并启用平台内置仓库（`OPENGENT_REGISTRY__ENABLED=true`，见 `ops-deploy-compose.md`"平台内置镜像仓库"）。两者缺一时构建服务视为关闭，`:build` 返回 503 `BUILD_SERVICE_UNAVAILABLE`（只开启构建、没有仓库时控制面启动日志有警告）。
- `OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS`（默认 `true`）：构建容器只在上报了沙箱运行时的构建机上运行，并以该运行时启动：Docker 构建机只用 gVisor（`runsc`），K8s / K3s 构建机用 gVisor 或 Kata 的 RuntimeClass。Docker 构建机上注册的 Kata 运行时不用于构建（只有 Kata 的 Docker 构建机视为没有沙箱运行时，见"排障"）。多租户部署必须保持开启；单租户部署或本地开发可以关闭，此时 `build_enabled` 的租户机器上的构建容器以 runc 运行（L1）。资源池构建机（`role = builder`）为全部租户构建，不受这个开关影响，总是要求沙箱运行时。生产模式下只有同时开启 `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS`（单租户部署）时才允许关闭，否则启动时配置校验失败。
- `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS`（默认 `false`）：允许 `build_enabled` 的租户机器构建本租户的镜像（单租户部署，同一主机不能运行两套 Node Agent）。
- 构建机能访问：平台仓库（推送产物；基础 Runtime 镜像在平台仓库时还要拉取）、基础 Runtime 镜像所在仓库、Docker Hub 或其镜像（拉取 `moby/buildkit:v0.25.1-rootless` 与 `aquasec/trivy:0.76.1`，都按 digest 固定；内网用 Node Agent 参数 `--buildkit-image` / `OPENGENT_NODE_BUILDKIT_IMAGE` 与 `--trivy-image` / `OPENGENT_NODE_TRIVY_IMAGE` 指向同步副本）、漏洞库仓库（见下文"漏洞库"）。构建容器本身只经出站代理访问外网；冒烟与扫描容器没有网络。
- 限额在平台设置 `platform_settings.image_build`（Admin Web 平台区"镜像构建"，或 `PUT /platform/image-build-settings`；默认 2 vCPU / 4 GiB、构建步骤 30 分钟、整次构建 45 分钟、日志 10 MiB、保留 30 天、每租户同时 1 个构建）；配额 `image_build_minutes` 默认每月 600 分钟（只计手动与修订触发的构建）。

## 登记构建机

1. 超级管理员在资源池租户（`X-OpenGent-Tenant: platform-pool`）中创建 Docker 机器并按向导安装 Node Agent（与普通 Docker 机器相同，出站代理模式与宿主机防火墙保持默认）。
2. Admin Web 平台区"资源池"→ 机器详情 →"设置"中的"自定义镜像构建机"选择"构建机"，或直接调用 `PATCH /targets/{target}`，body `{"role": "builder"}`：只有超级管理员可以设置，只接受资源池中的 Docker 机器与 K8s / K3s 集群（SSH 与沙箱目标返回 `INVALID_ARGUMENT`），机器上仍有实例时返回 `INVALID_STATE`。构建机不再参与实例调度（调度查询排除 `role = builder`），也不应分配给租户。
3. 多租户部署在构建机上安装 gVisor，并把 `runsc` 注册为 Docker 运行时：`runsc install`（在 `/etc/docker/daemon.json` 的 `runtimes` 中加入 `runsc`）后 `systemctl reload docker`（`runtimes` 支持热加载，不需要重启 Docker、不影响运行中的容器），`docker info` 的 Runtimes 中应出现 `runsc`。只装了 `runsc` 二进制、没有注册时节点不上报，构建一直 `queued`。Docker 构建机不能用 Kata 代替 gVisor：Kata 容器的卷与根文件系统总是经 virtio-fs 共享，rootless BuildKit 读不了基础镜像中子 UID 所有的文件（K8s 构建机可以用块设备 emptyDir 避开，Docker 没有对应设置）。Node Agent 每分钟重新读取 `docker info`，运行时有变化时在 1 分钟内重新上报（`/targets/{id}/nodes` 的 `sandbox_runtimes`），之后才会被选中；早于 2026-10-26 的 Node Agent / Operator 只在连接时上报，注册运行时（或增删 RuntimeClass）后要重启 Node Agent（K8s：`kubectl -n opengent-system rollout restart deploy/opengent-operator`）。单租户部署可以改为在租户机器上设置 `{"build_enabled": true}`（超级管理员在该租户的机器详情"设置"中打开"兼作本租户的构建机"；同样只限超级管理员，并需要 `ALLOW_TENANT_BUILDERS`）。

调度：控制面的 River 周期任务 `image_build_sweep`（15 秒，新构建排队后立即执行一次）按创建顺序派发排队中的构建：每租户不超过并发上限；选择同架构、满足沙箱要求、还有容量（按 CPU / 内存可容纳的构建数）的在线节点，进行中构建最少者优先；没有可用构建机时构建留在 `queued`。K8s 集群作为一个节点参与选择：成员节点快照完整且非空时（未标记 `nodes_truncated=true`，且无标记旧快照未达 500 条成员保存上限）按同架构就绪成员可分配资源（`allocatable`）各自能容纳的构建槽位之和与集群总容量取小；快照被截断（标记 `nodes_truncated=true` 或无标记旧快照达到 500 条成员保存上限）或未上报成员明细时按集群可分配资源总量计算（其中缺少 `ready_arches` 的旧截断快照补齐平台支持架构后交由集群调度器判定），沙箱运行时取自 RuntimeClass 的 handler；模式 B 的集群凭据不健康时不派发。

构建队列：Admin Web 平台区"镜像构建"→"构建队列"（`GET /platform/image-builds`，超级管理员，每次查询写审计 `listPlatformImageBuilds`）按创建时间倒序列出所有租户的构建，可按状态（"进行中"为 queued 到 verifying，"失败、被拒绝或已取消"）、租户与构建机筛选。只含元数据：租户、镜像名与 key、修订、Runtime 版本与架构、触发方式、状态与错误码、扫描状态、派发到的机器、耗时；不含规范、日志、漏洞明细与失败说明正文。长时间停在 `queued` 而构建机列为空的构建说明没有可用构建机（检查构建机在线、沙箱运行时与架构）。

## 一次构建在构建机上做什么

| 步骤 | 位置 | 内容 |
| --- | --- | --- |
| prepare | Node Agent 进程（受信） | 用与控制面相同的渲染函数从规范生成构建上下文，核对 Dockerfile 的 SHA-256；按 digest 拉取基础镜像（指定架构）为 OCI layout，缓存在 `<state-dir>/image-builds/base/<digest>`（只读平台内容，跨租户共享） |
| build | 一次性容器 `og-<构建 ID>`（不可信） | `moby/buildkit` rootless 的 `buildctl-daemonless.sh`，内置 Dockerfile 前端，`context:base=oci-layout://…@<digest>`，`--output type=oci`；输入经 `docker cp` 复制进容器（不挂载主机路径或 Docker 套接字），产物在退出后复制出来并只按 OCI layout 的文件名解包 |
| check（`scanning` 阶段） | Node Agent 进程（受信） | 产物必须以基础镜像的层开头（`IMAGE_BASE_MODIFIED`）；镜像配置的 Entrypoint、User（空 / root）、WorkingDir、StopSignal、Env、Volumes、ExposedPorts、Healthcheck 与基础镜像相同，Cmd 相同或为空（`IMAGE_CONFIG_MODIFIED`）；新增层不得修改、删除或经 opaque whiteout 遮盖基础镜像中 `/opt/opengent`、`/opt/t3`、`/opt/code-server`、`/usr/local/bin`、`/usr/local/lib/node_modules`、`/usr/bin/tini`、`/usr/bin/envd`、`/etc/qwen-code` 下已有的文件，不得替换或改权限 / 属主这些位置的上级目录，不得写入 `/etc/ld.so.preload`（`IMAGE_PROTECTED_PATH`）；`/etc/passwd`、`/etc/group` 中 root、agent、og-runtime 的条目不变、其他条目不占用 0 / 10001 / 10002（`IMAGE_USERS_MODIFIED`）。基础镜像中与检查有关的路径按 digest 缓存在 `<state-dir>/image-builds/base/<digest>.index.json`。然后去掉新增层中的 setuid / setgid 位与 `security.capability` 扩展属性（重写这些层，基础层不变），文件列在 `stripped_files` |
| smoke（`scanning` 阶段） | 一次性容器 `og-<构建 ID>-smoke`（产物，不可信） | 规范化后的产物 `docker load` 为 `opengent-build-smoke/<构建 ID>:latest`，以 agent（10001）、无网络、`cap-drop ALL`、`no-new-privileges`、构建机的沙箱运行时运行：og-init 与 runtime-agent 可执行、`og-init selfcheck t3`、`t3` / `node` / `codex` / `claude --version`、登录 shell 中能找到 `t3`、规范中的环境变量在登录 shell 中可见。失败为 `rejected` / `IMAGE_SMOKE_FAILED`（看构建日志中的 `[smoke] FAIL` 行）。容器与载入的镜像随后删除 |
| scan（`scanning` 阶段） | 一次性容器 `og-<构建 ID>-scan`（Trivy，受信代码） | 产物（docker-archive）复制进容器，漏洞库以只读卷挂载，`trivy image --input … --skip-db-update --offline-scan --scanners vuln`，无网络、`cap-drop ALL`、1 vCPU / 2 GiB、20 分钟。Node Agent 解析报告：每条漏洞按 diff ID 标记所在层（基础层 / 新增层），新增层与严重级别高的在前，最多 3000 条。扫描失败（库不可用、扫描器出错）不结束构建，结果上报后由控制面按扫描失败阻断 |
| publish | Node Agent 进程（受信） | 新增层不超过 `max_added_gib`（`IMAGE_TOO_LARGE`）；镜像存储配额：新增层中租户尚未存放的部分（按 digest 去重）超过剩余配额时 `rejected` / `QUOTA_EXCEEDED`，不推送；以控制面签发的单仓库推送令牌推送到 `<namespace>/t-<租户>/<key>:staging-<构建 ID>`，回报 `built` 与扫描结果 |

推送后控制面在同一事务中判定（见下文"扫描策略与判定"）；只有 `succeeded` 的构建能让修订发布。重新扫描（`:rescan`）的构建只有 prepare（拉取基础镜像与已推送的产物）与 scan。

构建容器的加固（当前实现）：`--cap-drop ALL` 后只加回 `SETUID` / `SETGID`（rootless BuildKit 的 `newuidmap`），`seccomp=unconfined`、`apparmor=unconfined`（rootless BuildKit 需要创建用户命名空间与挂载；放宽只作用于该容器），不设置 `no-new-privileges`（`newuidmap` 是 setuid 程序），`BUILDKITD_FLAGS=--oci-worker-no-process-sandbox`（容器本身是隔离边界），CPU / 内存 / 进程数上限，不自动重启。多租户部署下容器运行在 gVisor / Kata 中，放宽的系统调用只到达沙箱内核。

产物与扫描报告写在卷中：构建容器的产物目录 `/home/user/out` 与扫描容器的 `/scan` 是匿名卷，Node Agent 在容器退出后经 `docker cp` 从卷中读取。原因是 gVisor 默认把容器根文件系统的写入放在沙箱内的覆盖层中（`runsc --overlay2=root:self`），容器退出后 `docker cp` 读不到写在根文件系统中的文件（2026-10-24 测试机验收发现：构建在 BuildKit 导出成功后以 `BUILD_FAILED`"internal error on the build machine"结束，Node Agent 日志为 `Could not find the file /home/user/out/image.tar`）；卷经 gofer 写到主机，runc 与 gVisor 下都能读取。构建、冒烟与扫描容器删除时连同匿名卷一起删除（`docker rm -v`）：除了产物卷与扫描卷，BuildKit 镜像声明的 `VOLUME /home/user/.local/share/buildkit`（构建缓存，一次构建可达数 GB）也是匿名卷，此前每次构建都会在主机上留下一个。冒烟容器不导出文件，不受影响。

**未实现**：临时磁盘上限（`disk_gib` 只用作解包产物的大小上限；Docker 需要 xfs + pquota 才能限制容器可写层）。

网络：每次构建一个独立网络 `og-<构建 ID>-net`（与实例相同的 /28，出站代理接入），构建容器使用固定地址（主机号 2），Node Agent 先把"构建 ID → 地址 → 租户出站规则"写入代理的策略文件，等待 6 秒让代理加载后才启动容器。规则 = 租户级规则 + 项目自用镜像所在项目的规则 + 租户启用的预设；**不含**平台为实例放行的端点（注册服务、凭据代换、对象存储），平台内部服务对构建不可达；私有地址段与云元数据地址的处理与实例相同。代理日志中的拦截行由 Operator 的 `EgressBlocks` 采集并经隧道上报，实例与构建请求都会写入 `egress_blocks`。构建请求使用 `cib_…` 作为策略客户端 ID；服务端按构建节点与租户校验构建归属，租户级构建没有项目 / 所有者时使用空归属，只对租户管理员可见。构建日志里仍表现为命令的网络错误。

凭据：推送令牌与基础镜像的拉取令牌只在 Node Agent 进程内存中，不进入任何容器；Node Agent 对日志中出现的这两个令牌做掩码。v1 不支持构建期私有源凭据（第 44 项）。

## 漏洞库

- Node Agent 把 Trivy 漏洞库（OCI 制品）缓存在 `<state-dir>/image-builds/trivy/db/`（Java 索引库在 `java-db/`），`metadata.json` 的 `NextUpdate` 过期后在下一次扫描前重新下载（失败后至少隔 1 小时再试）；下载失败时继续用已有的库，扫描报告中带着库的更新时间，超过 7 天时 `scan_summary.db_stale = true`（构建详情的"漏洞"标签页提示库已过期）。没有可用的漏洞库时扫描失败、构建被阻断。
- 库按内容复制进只读 Docker 卷 `opengent-trivy-db-<摘要>` / `opengent-trivy-java-db-<摘要>`（带 `opengent.trivy_db` 标签），库更新后换新卷并删除旧卷。
- 来源是控制面配置 `OPENGENT_IMAGE_BUILD__TRIVY_DB_REPOSITORY` 与 `OPENGENT_IMAGE_BUILD__TRIVY_JAVA_DB_REPOSITORY`（逗号分隔、按顺序尝试，默认与 Trivy 相同：`mirror.gcr.io/aquasec/trivy-db:2,ghcr.io/aquasecurity/trivy-db:2` 与对应的 `trivy-java-db:1`），随每次构建下发；构建机按 Node Agent 进程的 `HTTPS_PROXY` 访问。漏洞库约 1.6 GB、Java 索引库约 1.5 GB（解包后），首次下载较慢。
- 某个来源下载失败时，构建日志写一行原因后再试下一个来源（Docker 构建机为 `[scan]`，K8s 构建机为 `[prepare]`），例如 `[scan] could not download the db vulnerability database from mirror.gcr.io/aquasec/trivy-db:2 (timeout): Get "https://mirror.gcr.io/v2/": dial tcp …: i/o timeout; trying ghcr.io/aquasecurity/trivy-db:2`。括号中是原因分类：`timeout`、`dns lookup failed`、`connection refused`、`tls error`、`unauthorized`（401 / 403）、`not found`、`http <状态码>`、`canceled`、`error`；冒号后是脱敏（漏洞库令牌替换为 `[redacted]`）、截断到 300 字节的原始错误；最后一个来源没有 `trying`。Docker 构建机的 Node Agent 同时记录 Warn `vulnerability database source unavailable`（字段 `build_id`、`kind`、`repo`、`reason`、`next`、`error`）；K8s 构建机只写构建日志（失败发生在构建 Pod 中）。
- 内网 / 离线部署：
  1. 推荐：把库同步到平台仓库的平台命名空间（例如 `oras cp ghcr.io/aquasecurity/trivy-db:2 <仓库>/opengent/platform/trivy-db:2`，Java 库同理），把来源设为 `<仓库>/opengent/platform/trivy-db:2`；控制面为构建签发该仓库的只读令牌。定期同步（官方每 6 小时更新）。
  2. 或者把来源设为空串（Compose：`OPENGENT_IMAGE_BUILD_TRIVY_DB_REPOSITORY=`；Helm：`imageBuild.trivyDBRepository: ""`），构建机不下载，运维把联网机器上 `trivy image --download-db-only`（与 `--download-java-db-only`）得到的缓存目录中的 `db/`、`java-db/` 复制到构建机的 `<state-dir>/image-builds/trivy/` 下。
- 没有 Java 索引库时跳过 jar / war / ear / par（`scan_summary.java_db = false`），其余照常扫描。

## 扫描策略与判定

- 判定（控制面，构建回报 `built` 的同一事务）：先按层 digest 去重确认镜像存储配额（`image_storage_gib`，超出为 `rejected` / `QUOTA_EXCEEDED`）；再按"租户策略叠加平台下限"判定扫描：扫描失败为 `rejected` / `IMAGE_SCAN_FAILED`（`scan_status = failed`）；新增层中有达到阈值的漏洞为 `rejected` / `IMAGE_SCAN_BLOCKED`（`scan_status = blocked`）；否则进入在线验证或直接 `succeeded`。基础层（Runtime）的漏洞只展示、从不阻断。
- 租户策略 `PUT /tenants/{tenant}/image-policy`（租户管理员）：`scan_block_severity`（默认 `CRITICAL`；`HIGH` / `MEDIUM` / `LOW` 更严格，`NONE` 不阻断）、`scan_block_unfixed`（默认 false：只阻断有修复版本的）、`allow_scan_waiver`（默认 true）、`require_project_approval`。
- 平台下限 `PUT /platform/image-build-settings`（超级管理员，与限额在同一份设置中，Admin Web 平台区"镜像构建"）：`scan_min_block_severity`（默认 `CRITICAL`，租户阈值不能比它宽松；设为 `NONE` 才允许租户不阻断）、`scan_block_unfixed`（为 true 时所有租户都阻断无修复版本的漏洞）、`allow_scan_waiver`（为 false 时任何租户都不能豁免）。比下限宽松的租户设置被拒绝（`INVALID_ARGUMENT`，`details.field` / `floor`）；下限之后被提高时执行时取更严格的一方。策略只对之后完成的扫描生效，已判定的构建可以重新扫描。
- 豁免 `POST /custom-image-builds/{build}:waive-scan`（租户管理员，必须填写原因，只对该构建有效，写审计）：只适用于 `IMAGE_SCAN_BLOCKED` 的构建；扫描失败不能豁免。豁免后进入在线验证或直接成功。
- 重新扫描 `POST /custom-image-builds/{build}:rescan`：新建 `trigger = rescan` 的构建记录（`source_build_id` 指向源构建，产物相同），用构建机当前的漏洞库扫描，不重建、不计构建分钟。适用于扫描失败、被阻断或已成功的构建。
- 扫描报告 `GET /custom-image-builds/{build}/scan`（可按 `severity`、`layer` 筛选），读取写审计。

## 在线验证（D-070 泛化）

- 扫描通过（或豁免）后，修订还没有通过验证的构建（手动、修订触发或重新扫描；Runtime 发布或拉黑触发的自动重建不做）进入 `verifying`：控制面写一条 `runtime_verifications`（`custom_image_build_id` 非空），由 Runtime 验证的同一个周期任务（每分钟）以构建产物建一个正常受配额约束的实例（`custom_image_id` / `custom_image_build_id` 指向该构建，拉取凭据照常签发），实例运行后经 og-init `selfcheck` 检查，再强制删除。通过为 `succeeded` / `verification_status = passed`，失败或 15 分钟未就绪为 `rejected` / `IMAGE_VERIFICATION_FAILED`。
- 验证用的项目与所有者：镜像设置 `verification`（项目、所有者、可选规格）；没有设置时项目自用镜像用该项目与构建的发起人；租户公用镜像没有设置时跳过在线验证（只做构建机上的检查与冒烟，`verification_status = skipped`；租户开关 `require_tenant_image_verification` 打开时改为拒绝，见"管理开关"）。
- 验证频率是租户开关 `verification_mode`（默认 `first_build_per_revision`，即上一条；`every_build` 每个构建都验证，含自动重建与重新扫描；`never` 不做在线验证），不能比平台下限 `verification_min_mode` 宽松。
- 清理遵循 D-068：OpenSandbox 目标返回 `DATA_CLEANUP_REQUIRED` 时保留数据与记录，待人工确认。

## 发布

- `POST /custom-images/{image}:publish {"revision": N}`：修订必须不需要审批或已批准（`IMAGE_APPROVAL_REQUIRED`），且在仍为 published 的 Runtime 版本上有 `succeeded` 的构建（否则最近一次构建被扫描阻断时 `IMAGE_SCAN_BLOCKED`，其他情况 `IMAGE_NOT_READY`）。发布同时把弃用的镜像恢复为可用；`:deprecate` 停止新选择。成员如何按发布的修订解析构建在 CI5。
- 成功的构建由构建清扫任务（`image_build_sweep`，需要 `OPENGENT_REGISTRY__URL`）在过期日志清理完成后、以独立超时预算按完成时间倒序向仓库补打排查标签 `r<修订>-<Runtime 版本>-<架构>`：优先指向同一镜像下映射到该标签的最新成功产物并记在 `image_tag`，被不同 digest 的更新构建取代或历史遗留重复的旧记录清空该字段；若较新成功构建的清单在仓库中暂时不可用（例如未找到或拉取超时），清扫游标会继续向后推进，该标签可能暂时指向较早但清单仍可用的成功构建，待更新构建可打标后再覆盖。实例始终按 digest 引用，`staging-<构建 ID>` 标签保留。

## 实例使用自定义镜像（CI5）

- 选择顺序：创建实例请求中的 `custom_image_id` → 项目默认镜像（`PATCH /projects/{project}` 的 `default_custom_image_id`，项目管理员）→ 租户默认镜像（`PATCH /tenants/{tenant}` 的 `default_custom_image_id`，租户管理员，只能是租户公用镜像）→ 平台标准镜像。默认镜像已弃用、未发布或不再对项目可用时跳过（审计 `createInstance` 的 `image_source` 与 `skipped_default_images`）。项目 `member_image_choice = false` 时成员不能显式选择（`PERMISSION_DENIED`），项目管理员与租户管理员不受限制。成员可见的可选镜像与实际默认镜像：`GET /projects/{project}/images`。
- 构建：已发布修订在平台默认 Runtime 版本上的最近成功构建；没有时取最新一个仍为 published、且有构建的版本（实例的 Runtime 版本随之确定）；都没有时 `409 IMAGE_NOT_READY`。架构按指定机器的架构（沙箱目标固定为 `amd64`，节点型目标按节点架构，K8s 集群含各就绪成员节点架构；被截断——标记 `nodes_truncated=true` 或无标记旧快照达到 500 条成员保存上限——且尚未携带 `ready_arches` 的旧快照保留已确认架构并补齐平台支持的实例架构）或平台设置 `platforms`；调度器只把实例放到有同架构就绪容量的目标（K8s 目标在成员节点快照完整且非空时——未标记 `nodes_truncated=true`，且无标记旧快照未达 500 条成员保存上限——要求至少一个同架构就绪成员节点的 `allocatable − requested` 能容纳实例规格；快照被截断或未上报成员明细时退回按集群总剩余容量校验——其中携带 `ready_arches` 的截断快照仍校验存在同架构就绪成员，缺少 `ready_arches` 的旧截断快照不预先按架构排除——单节点能否放下交由 Kubernetes 调度器决定；Ensure 带上构建的架构，Pod 设置 `kubernetes.io/arch` 选择器，混合架构集群中只调度到同架构节点；集群确认没有该架构的就绪节点时淘汰该目标，或由集群调度超时后以无容量失败，见 `spec-instance-state-machine.md`"调度"）。K8s 实例的拉取凭据写入命名空间的 `og-registry` Secret：模式 B 需要 2026-10-23 之后的 RBAC 清单（见 `ops-deploy-helm.md`"平台内置镜像仓库"与 `arch-k8s.md`）。沙箱目标（M7-8）：只调度到驱动支持自定义镜像、且构建为 linux/amd64 的目标（目前四个驱动都支持），平台仓库须对沙箱平台可达，见 `ops-sandbox-target.md`"自定义镜像"；指定的机器不能运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`），沙箱平台准备镜像失败时实例以 `IMAGE_PREPARE_FAILED` 失败。
- Docker / SSH 节点的拉取凭据不是机器人凭据：控制面每次下发 Ensure 时签发单仓库、10 分钟的拉取令牌（Docker 节点经 `X-Registry-Auth` 的 `registrytoken` 交给 Docker），Node Agent 不落盘。平台仓库地址（`OPENGENT_REGISTRY__HOST`）对外部署应为 HTTPS；回环地址（单机 Compose 的 `localhost:<Gateway 端口>`）Docker 默认按 insecure 处理，不需要额外配置；非回环的明文 HTTP 地址要在 Docker 节点的 `/etc/docker/daemon.json` 中加入 `insecure-registries` 并重启 Docker，否则拉取以 "server gave HTTP response to HTTPS client" 失败。
- 换镜像与升级：`:upgrade` 的 `custom_image_id`（null 为标准镜像）与 Runtime 版本一起待生效，下次启动应用，持久卷不变；目标版本上没有构建时 `IMAGE_NOT_READY`（租户开关 `upgrade_when_image_not_ready = wait` 时改为待生效并排队构建）。修订发布后使用该镜像的实例下次启动换到新修订的构建（`rollout` / 租户开关 `revision_rollout = when_idle` 时运行中的实例空闲后由平台重启）。
- Runtime 发布：`:publish` 之后为所有 `auto_rebuild` 的已发布镜像排队构建（`trigger = runtime_published`，平台设置的每个架构一个，按每租户并发上限派发，租户之间轮转；不计构建分钟）。建议发布与设为默认 / 创建发布计划之间留出构建时间。发布计划对还没有构建的实例记为 `waiting_image`，构建成功后继续；构建失败时租户管理员收到站内信，修正后手动 `:build` 该版本即可继续。
- Runtime 拉黑：先为推荐版本重建（`trigger = runtime_blocked`）；失败、构建服务不可用或 24 小时（租户开关 `blocked_runtime_grace_hours`）未就绪时实例回退到推荐版本的标准镜像（实例警告 `custom_image_unavailable`、所有者站内信、审计 `fallbackCustomImage`）。镜像重建并发布后，成员可用 `:upgrade` 换回。平台允许时租户可以选择 `blocked_runtime_action = stay`：不回退，留在被拉黑的版本上直到镜像在推荐版本上有可用构建。

## 节点侧镜像回收（CI5）

- 阈值是平台设置 `node_image_gc`（默认值即下面的 1 小时 / 7 天 / 20 GiB 与 24 小时），见"管理开关"。
- Docker 节点：Node Agent 每小时检查平台仓库中的租户镜像（仓库路径含 `/t-<租户>/`）：没有任何容器（含已停止的容器）使用、最近 1 小时没有被实例拉取或启动的镜像，未用超过 7 天的删除，其余在合计超过 20 GiB 时按最近使用时间从旧到新删除。最近使用时间只在 Node Agent 内存中，重启后从启动时间重新计算（只会推迟删除）。平台 Runtime 镜像、出站代理与构建用的镜像不受影响。
- SSH 节点：展平的 rootfs（`<data-dir>/runtimes/<digest>`）按实例单元的引用计数回收：没有任何实例（含保留卷、尚未彻底删除的实例）引用的目录记下开始时间（`<data-dir>/runtimes-unreferenced.json`），满 24 小时后删除；中断的拉取留下的 `.pull-*` 临时目录直接删除。回收与实例的拉取 / 启动互斥，被引用的 rootfs 永不删除。

## 管理开关（2026-10-24）

产品负责人 2026-10-24 确认待确认清单第 29–89 项，并要求"有合理替代做法的做成管理员开关"。下表的默认值就是此前确认的行为，已有部署不变；安全红线（AGENTS.md §3.6）不做开关。租户开关在 `PUT /tenants/{tenant}/image-policy`（Admin Web"租户设置 → 镜像"），平台开关在 `PUT /platform/image-build-settings`（平台区"镜像构建 → 设置"）；两个接口都可以省略这些字段（省略时保持当前值），修改都写审计（`setTenantImagePolicy` / `updateImageBuildSettings`，参数含修改前的值）。已保存的 JSON 中不认识的键忽略、已知开关的未知取值按默认值读取（回退或滚动升级窗口内较新版本写入的值）。

| 开关 | 级别 | 默认 | 替代做法 | 执行位置 |
| --- | --- | --- | --- | --- |
| `build_before_approval`（第 50 项） | 租户 | true：待审批的项目自用镜像修订可以构建 | false：批准后才能构建与重新扫描（`IMAGE_APPROVAL_REQUIRED`，`details.reason=build_before_approval_disabled`） | `:build`、`:rescan` |
| `secret_scan_scope`（第 52 项） | 租户 | `files_env_run`：文件内容、环境变量值与构建命令都检测疑似密钥 | `files_only`：只检测文件内容（允许 URL 中带账号密码的公开镜像源） | 创建镜像、新修订、`:render`；构建机重新渲染时只按文件内容核对 |
| `verification_mode`（第 42 项） | 租户，平台下限 `verification_min_mode` | `first_build_per_revision` | `every_build`（含自动重建与重新扫描）、`never`（平台下限为 `never` 时才可选） | 扫描通过后的门禁 |
| `require_tenant_image_verification`（第 65 项） | 租户 | false：租户公用镜像没有验证项目时跳过在线验证 | true：需要验证而没有验证项目的构建 `rejected` / `VERIFICATION_NOT_CONFIGURED`，修订不能发布；设置验证项目后重新构建 | 扫描通过后的门禁（只对之后判定的构建生效） |
| `blocked_runtime_action` / `blocked_runtime_grace_hours`（第 41 项） | 租户，平台限制 `allow_blocked_runtime_stay`（默认 false）与 `blocked_runtime_max_grace_hours`（默认 24） | `fallback`，24 小时 | `stay`：不回退到标准镜像；等待时长 1 至平台上限（构建失败或构建服务不可用时 `fallback` 立即回退） | 拉黑清扫（发布计划周期任务） |
| `upgrade_when_image_not_ready`（第 76 项） | 租户 | `error`：`:upgrade` 返回 `IMAGE_NOT_READY` | `wait`：版本与镜像记为待生效、按需排队构建（`trigger = runtime_published`，不计构建分钟；构建服务未开启时仍返回错误），响应 `200` + `waiting_image=true`，运行中的实例不重启，构建就绪后下次启动生效 | `:upgrade` |
| `revision_rollout`（第 78 项） | 租户；发布时 `rollout` 可覆盖 | `on_next_start` | `when_idle`：待生效标记带 `when_idle`，发布计划周期任务（5 分钟）对运行中、构建已就绪、空闲（与 `when_idle` 发布计划相同的判断，包括实例内活跃度：进行中的回合、待处理的权限确认、终端前台进程、打开的 IDE 或读取失败都不重启，第 329 项）且未固定的实例发起重启（审计 `applyCustomImageWhenIdle`） | `:publish`、发布计划周期任务 |
| `standard_image_choice`（第 77 项） | 项目（`PATCH /projects/{project}`） | false：有默认镜像时成员不能显式选择标准镜像 | true：成员（同时需要 `member_image_choice`）可以在 `createInstance` 中传 `use_standard_image=true`；项目管理员与租户管理员总是可以；没有默认镜像时总是允许 | 创建实例（审计 `image_source = member_standard`） |
| `super_admin_tenant_image_access`（第 64 项） | 平台 | `full`：与租户管理员相同 | `read_only`：不是该租户管理员的超级管理员在租户视图中对自定义镜像（新建、修改、删除、修订、审批、构建、取消、豁免、重新扫描、发布、弃用）与租户镜像策略的写操作返回 `PERMISSION_DENIED`（`details.reason=super_admin_read_only`）；项目 / 租户默认镜像属于项目与租户设置，不受影响 | 服务端 `CustomImageService` |
| `audit_registry_tokens`（第 57 项） | 平台 | false：令牌签发只写 Debug 日志 | true：每次签发写审计 `issueRegistryToken`（主体为机器人凭据，参数为目标与授予的仓库，不含令牌；审计写不进去时不返回令牌） | `GET /registry/token` |
| `notify_existing_k8s_warnings`（第 88 项） | 平台 | false：告警只在新出现时通知 | true：控制面启动时构建服务由关闭变为开启（`platform_settings.image_build_service_on` 记录上次状态，条件更新保证多副本只执行一次），对凭据健康的模式 B 集群上已存在的 `custom_image_pull_secret` 告警给租户管理员补发一次通知（审计 `notifyExistingK8sCredentialWarning`）；设置要在开启构建服务、重启控制面之前打开 | 控制面启动 |
| `node_image_gc`（第 78 项） | 平台 | 1 小时 / 168 小时 / 20 GiB；SSH rootfs 24 小时 | 最短保留分钟（1–10080）、最长保留小时（1–8760）、合计上限 GiB（1–10240）、rootfs 保留小时（1–8760） | 出站同步周期任务（30 秒）按摘要下发 `NodeSettings` 到在线节点（节点重连时清空摘要并补发），Node Agent 下一轮回收（每小时）生效 |

决策（第 42 项）：在线验证频率采用"平台下限 + 租户不能更宽松"，与扫描策略相同；默认下限等于确认的默认值，所以租户默认只能改得更严格（`every_build`），超级管理员把下限设为 `never` 后租户才能关闭在线验证。下限之后提高时，已保存的租户值在执行时按下限处理（`effective_switches`）。拉黑处理的平台限制同理：平台默认不允许 `stay`、等待不超过 24 小时。

升级注意：`secret_scan_scope = files_only` 的规范需要 Node Agent 与 Operator 也升级到本版本（旧版本在构建机上重新渲染时仍检测环境变量与命令，构建以 `PREPARE_FAILED` 结束）；`NodeSettings` 对旧 Node Agent 只是一条被忽略的控制消息（记 Warn 日志），旧节点继续使用内置默认阈值。

## 存储配额、计量与回收

- 口径：仍有产物的构建（`built` / `verifying` / `succeeded` / `rejected` / `failed` 且 `image_ref` 非空，未回收）的新增层，按层 digest 在租户内去重后的压缩大小之和；基础层归平台。被拒绝的构建在回收前同样占用配额。派发构建时控制面把剩余配额与已存放的层下发给构建机，推送前拒绝；推送后再确认一次。GiB 配额换算成字节时最大按 `MaxInt64` 封顶，检查与剩余额度使用同一口径；新增用量相加溢出时按超额拒绝。
- 计量：用量汇总任务每次采样每个镜像的占用（`usage_events.kind = image_storage`，共用的层只计入 ID 最小的镜像），汇总为 `image_storage_gib_hours`；构建耗时汇总为 `image_build_seconds`。两项都在用量报表（`getUsageReport` / CSV）与 Admin Web 用量页中（见 `spec-usage-metering.md`）。
- 当前用量：`GET /quotas` 的 `images`（租户管理员）返回镜像数、镜像存储字节数（与上面的配额判定同一查询）与本月计入配额的构建秒数及各自上限，Admin Web 配额页"自定义镜像配额"显示。项目配额 `custom_images` 另行限制项目自用镜像数（`createCustomImage` 时检查，`QUOTA_EXCEEDED` 的 `details.scope = project`）。套餐的三项镜像配额（`custom_images`、`image_storage_gib`、`image_build_minutes`，默认套餐 10 / 20 / 600）存放在 `plans.image_quotas` 而不是 `plans.default_quotas`（迁移 `20261024020000_plan_image_quotas`，使早于自定义镜像的 server 在滚动升级窗口内能读取套餐配额，见 ops-deploy-helm.md"发布检查：模型网关"第 3 项）；接口中它们仍是套餐 `default_quotas` 的一部分，生效配额 = 两列合并后叠加租户覆盖。
- 回收（`image_gc`，每小时，`image_build.enabled` 且仓库启用时）：保留——任一未清除的实例（含验证实例）当前引用的构建、已发布修订在 published / deprecated Runtime 版本上（按架构）的最新成功构建、每个镜像最近 3 次成功构建；其余仍有产物的构建（含被扫描 / 验证拒绝的）不再被引用 7 天后标记 `pruned`，再经仓库 API 删除 manifest（同一产物仍被其他未回收的构建引用时——重新扫描与源构建共用——只标记不删除）。豁免与重新扫描只能在回收前进行。回收后同一任务删除这些构建在沙箱目标上的副本（Vercel VCR 中的清单、Daytona 的 snapshot、E2B / CubeSandbox 的模板；仍有沙箱使用时保留并在 24 小时后重试，审计 `removeSandboxTemplate`，见 `arch-provider.md`"沙箱目标上的自定义镜像"）。
- 仓库 blob 回收：删除 manifest 不释放空间，需要在维护窗口以只读模式运行 Distribution 的 `garbage-collect`（Compose 命令见 `ops-deploy-compose.md`"平台内置镜像仓库"；Helm 部署在 registry Deployment 缩容为 0 后用同一镜像运行一次性 Job：`registry garbage-collect --delete-untagged /etc/distribution/config.yml`，S3 后端同样适用）。建议每周一次；外部仓库（Harbor 等）用其自带的 GC 计划。
## K8s / K3s 构建机（CI7a）

集群作为构建机时，每次构建是命名空间 `opengent-builds` 中的一个一次性 Pod。两种接入模式的分工与实例相同：集群内的隧道组件（模式 A 的 Operator，或模式 B 由平台部署的隧道组件）受理 `RunImageBuild`，写入 `ImageBuild`（CRD `opengent.io/v1alpha1`，`kubectl get ogb -n opengent-builds`）与构建 Secret；调和器（模式 A 为 Operator，模式 B 为控制面）把 `ImageBuild` 渲染为 Pod 并回写阶段；隧道组件跟随各容器的日志、按阶段回报，结束后删除 `ImageBuild`（属主引用级联删除 Pod 与 Secret）。日志按容器的执行顺序读取：先跟随（`follow`），跟随流在容器仍在运行时断开则重新连接；容器结束后再完整读取一次（不跟随），补上跟随流遗漏的部分（两次读取都从头开始，按已处理的字节数去重，断在行中间的读取不拆行）。publish 的结果行因此总是从结束后的完整日志中读取，跟随流断开或少给末尾几行不会导致 `PUBLISH_FAILED`（"the publish step reported no result"）。kubelet 轮转过的日志（单个容器输出超过 `containerLogMaxSize`，默认 10 MiB）完整读取只能拿到当前文件，这种情况下不补。

| 容器 | 镜像 | 受信 | 做什么 |
| --- | --- | --- | --- |
| prepare（init，`preparing`） | Operator 镜像（`opengent-operator build-step prepare`） | 是 | 与 Docker 构建机相同的渲染函数写出构建上下文并核对 Dockerfile 摘要；以拉取令牌按 digest 拉取基础镜像为 OCI layout（`base` 卷）；从 `trivy_db_repository` 下载漏洞库到 `trivy-db` 卷（失败只记录，扫描随后以"库不可用"失败）。重新扫描时改为按 digest 拉取已推送的产物 |
| build（init，`building`） | `moby/buildkit:v0.25.1-rootless`（digest 固定） | **否** | `buildctl-daemonless.sh`，参数与 Docker 构建机相同；`base` 卷只读，不挂载构建 Secret，不带代理变量 |
| check（init，`scanning`） | Operator 镜像（`build-step check`） | 是 | 在只属于自己的 `scratch` 卷中按白名单解包产物（拒绝链接），执行与 Docker 构建机相同的 plan 2.3 结构检查与规范化（共用 `internal/imagebuild`：基础层前缀、配置、受保护路径、用户条目、`ld.so.preload`，去掉 setuid / setgid 与文件能力并记入 `stripped_files`）与新增层上限，把最终镜像（OCI layout 与 docker-archive）、冒烟上下文与检查结果写到 `checked` 卷 |
| smoke（init，`scanning`） | 与 build 相同的 BuildKit 镜像 | **否** | K8s 不能直接用本地产物启动容器：在最终镜像上 `RUN --network=none` 以 agent（10001）运行与 Docker 构建机相同的冒烟脚本（不导出产物，3 分钟上限），`checked` 卷只读。失败为 `rejected` / `IMAGE_SMOKE_FAILED` |
| scan（init，`scanning`） | `aquasec/trivy:0.76.1`（digest 固定，与 Docker 构建机相同） | 受信代码 | 与 Docker 构建机相同的离线参数扫描 `checked` 卷中的 docker-archive，漏洞库只读挂载，报告与退出状态写到 `scan` 卷；总是以 0 退出，扫描失败由 publish 回报 `ok = false`，控制面按扫描失败阻断 |
| publish（主容器，`publishing`） | Operator 镜像（`build-step publish`） | 是 | 解析扫描报告（与 Docker 构建机相同：按 diff ID 区分基础层 / 新增层，最多 3000 条）；镜像存储配额（新增层中租户尚未存放的部分按 digest 去重，超出 `rejected` / `QUOTA_EXCEEDED`，不推送）；以单仓库推送令牌推送最终镜像到 `staging-<构建 ID>`；把回报状态（层、新增大小、`stripped_files`、扫描结果）写成带随机数的结果行（protojson 经 gzip / base64 分行，随机数只在构建 Secret 中） |

重新扫描（`:rescan`）的 Pod 只有 prepare → scan → publish，不运行不可信容器、不推送，回报的 digest 必须与原产物相同。

卷与令牌：每个 emptyDir 或可选 PVC 只挂载进需要它的容器，不可信的 build / smoke 对之后受信步骤要读的卷（`base`、`checked`）只读或看不到（`trivy-db`、`scan`、`scratch`），因此 publish 信任 check 的结果、check 信任 prepare 写的基础镜像。令牌（拉取、推送、漏洞库、重新扫描）、规范、请求（限额、存储配额、漏洞库来源）与结果随机数只在构建 Secret 中，按键分别挂载进 prepare、check 与 publish，不写入 `ImageBuild`、Pod 参数与日志（日志再做掩码）。选择这种方式而不是让 Operator 进程执行受信步骤：基础镜像、漏洞库与产物（GB 级）不必经 API Server 复制进出 Pod；代价是 Pod 网络共享，仓库对 build 也可达（仓库拒绝匿名推送，build 拿不到令牌，plan 4.4 已接受），扫描容器不是 Docker 构建机那样的无网络容器（离线参数，只能到出站代理）。各容器按 init 顺序执行，任一时刻只有一个在运行。配置 PVC 时保持同样的挂载边界；如果多个构建 Pod 并行使用共享 claim，claim 必须支持并发挂载。构建 Pod 的挂载都不使用 subPath：扫描容器把 `trivy-db` 卷整体只读挂载在 `/trivy-db`，在可写的 Trivy 缓存目录中把 `db`、`java-db` 链接过去。原因是 Kata 以块设备挂载 emptyDir（`emptydir_mode = "block-plain"`，见"准备 K8s / K3s 构建机"）时，subPath 由 kubelet 在主机侧解析，容器看到的是主机上的空目录（2026-10-26 Kata 验收发现：扫描以"漏洞库不可用"失败）。

漏洞库：默认仍使用每个 Pod 的 `emptyDir`，每次构建由 prepare 经出站代理下载 `trivy_db_repository`（约 1.6 GB 解包）；Java 索引库默认不下载（跳过 jar / war，`java_db = false`），Operator Chart `builds.javaDB=true`（`OPENGENT_OPERATOR_BUILD_JAVA_DB=1`）时也遵循同一缓存策略。需要跨构建复用时，先在 `opengent-builds` 命名空间预置一个 PVC，再设置 Helm 的 `builds.trivyCacheClaim`；prepare 以读写方式更新库，scan / publish 只读挂载。`metadata.json` 的 `NextUpdate` 仍决定是否刷新，下载失败时继续使用现有副本。PVC 必须允许构建 Pod 的并发访问（例如 RWX）；未配置 claim 时保持原有 `emptyDir` 行为。

基础镜像缓存：设置 `builds.baseCacheClaim` 后，prepare 按“基础镜像 digest + 目标平台”的哈希在 PVC 中保存 OCI layout；后续构建先复用该 layout，缺失时经出站代理拉取并原子写入。build / check 只读挂载缓存，不能写入；缓存只含平台公开的基础镜像层，不含租户凭据。未配置 claim 时仍使用每次构建的 `emptyDir`。

Pod 加固：`restartPolicy: Never`、`automountServiceAccountToken: false`、`enableServiceLinks: false`，不挂载主机路径（只有带大小上限的 emptyDir、可选的预置缓存 PVC 与构建 Secret），全部以 uid 1000 非 root 运行；受信容器与扫描容器只读根文件系统、禁止提权、`drop ALL`；build 与 smoke 容器 `drop ALL` 后只加回 `SETUID` / `SETGID`，seccomp 与 AppArmor 为 Unconfined（与 Docker 构建机相同，rootless BuildKit 需要；AppArmor 用注解以兼容 1.30 之前的集群）；build 容器的 CPU / 内存 requests = limits，临时存储 limit 与各 emptyDir 的 sizeLimit = `disk_gib`（Docker 构建机做不到的临时磁盘上限在 K8s 上由 kubelet 驱逐执行）；`activeDeadlineSeconds` = build 步骤上限 + 45 分钟；`REQUIRE_SANDBOXED_BUILDERS` 时 `runtimeClassName` 为 handler 是 runsc / Kata 的 RuntimeClass；`nodeSelector` 按目标架构。因为 seccomp Unconfined 不满足 Pod Security baseline，`opengent-builds` 的 Pod Security 为 `privileged`，能在其中创建 Pod 的只有 Operator / 平台。

网络：命名空间的 NetworkPolicy 选择全部 Pod，禁止入站，出站只到 `opengent-system` 中的出站代理（DNS、CONNECT、HTTP / HTTPS 透明入口），在创建第一个 Pod 之前应用；Pod 的 DNS 指向代理。隧道组件把"构建 ID → 构建 Pod 地址 → 规则"写入代理的策略 ConfigMap，规则 = 控制面下发的租户规则（与 Docker 构建机相同，不含平台端点）+ 推送仓库（重新扫描时为产物仓库）、基础镜像仓库与漏洞库仓库的地址（域名解析到私有地址时追加该地址的 CIDR 规则）+ 没有平台令牌的仓库在质询中给出的令牌服务地址。受信步骤经代理的 CONNECT 端口访问仓库（`OPENGENT_BUILD_PROXY`），Pod 启动时策略可能还没加载，prepare 最多重试 3 分钟。集群没有出站代理时构建以 `PREPARE_FAILED` 结束。

阶段与超时：调和器按容器状态回写 `preparing` → `building` → `scanning`（check / smoke / scan）→ `publishing` → `built` / `failed` / `rejected`（重新扫描只有 `preparing` → `scanning`）；受信容器的失败原因来自其终止消息（`PREPARE_FAILED`、`IMAGE_BASE_MODIFIED`、`IMAGE_CONFIG_MODIFIED`、`IMAGE_PROTECTED_PATH`、`IMAGE_USERS_MODIFIED`、`IMAGE_TOO_LARGE`、`QUOTA_EXCEEDED`、`PUBLISH_FAILED`），build 与 smoke 只看退出码与 OOM（`BUILD_FAILED`、`IMAGE_SMOKE_FAILED`）。隧道组件把 publish 的结果（含扫描结果）原样回报，控制面的门禁（`custom_image_gate.go`）与 Docker 构建机一样判定扫描、验证与发布。build 容器运行超过 `build_timeout_minutes` 时调和器删除 Pod 并以 `BUILD_TIMEOUT` 结束；`activeDeadlineSeconds` 到期（`DeadlineExceeded`）同样是 `BUILD_TIMEOUT`；被驱逐（超出磁盘或内存）为 `BUILD_FAILED`；镜像拉取失败等不能启动的情况 3 分钟后、无法调度 10 分钟后以 `PREPARE_FAILED` 结束；Pod 被外部删除时不重建（`BUILD_FAILED`）。取消与整次构建的截止时间由控制面发 `CancelImageBuild`，隧道组件删除 `ImageBuild`。隧道组件重启或换主时删除遗留的 `ImageBuild`（日志序号无法续接），控制面按 `BUILDER_LOST` 结束；调和器删除结束超过 1 小时、隧道组件没有回收的 `ImageBuild`。

### 准备 K8s / K3s 构建机

1. 构建 CRD：`deploy/helm/opengent-operator/crds/opengent.io_imagebuilds.yaml`。Helm 只在首次安装时安装 `crds/`，已安装 Operator 的集群升级时先 `kubectl apply -f crds/`。模式 B 重新执行 Admin Web 中的 RBAC 清单（其中包含 CRD、`opengent-builds` 命名空间与两组新权限）。没有 CRD 的集群照常运行实例，只是不能构建（构建以 `PREPARE_FAILED` 结束，消息为 "the ImageBuild CRD is not installed"）；之后安装 CRD 或执行 RBAC 清单时，调和器在 2 分钟内自动开始调和构建，不需要重启。
2. 权限：模式 A 以 `--set builds.enabled=true` 安装 / 升级 Operator Chart，创建 `opengent-builds`（Pod Security privileged）与 Operator 在其中的 Role（`imagebuilds`、`pods` create、`pods/log`、`secrets` delete），并设置 `OPENGENT_OPERATOR_BUILDS_ENABLED=1`。Chart 默认 `builds.enabled=false`（`OPENGENT_OPERATOR_BUILDS_ENABLED=0`）：Chart 总会安装 ImageBuild CRD，但没有构建命名空间与其中的权限，Operator 因此不监视 ImageBuild、不受理构建，派发到该集群的构建立即以 `PREPARE_FAILED` 结束（"image builds are not enabled on this cluster … builds.enabled=true"）。没有设置该变量时（模式 B 的隧道组件、旧版 Chart）为自动：调和器以 SelfSubjectAccessReview 确认 CRD 已安装、并能在 `opengent-builds` 中 list / watch `imagebuilds` 与 Pod、创建 Pod、回写状态后才开始调和；隧道组件写入构建前同样核对 `imagebuilds` 与 Secret 的写入权限，缺少时构建以 `PREPARE_FAILED`（"image builds are not enabled on this cluster (no permission to …)"）结束，且不会自行创建 `opengent-builds`（否则之后以 `builds.enabled=true` 升级 Chart 会因该命名空间没有 Helm 归属标签而失败）。构建调和是可选功能，使用独立的 manager 与缓存（只覆盖 `opengent-builds`）：条件不满足时只记录原因（`builds.enabled=true` 时为告警）并每 2 分钟重新检查，缓存不能同步或控制器失败时只重试它自己，不影响实例调和、隧道注册与健康检查。模式 B 的权限在 RBAC 清单中：平台 ServiceAccount 在 `opengent-builds` 中创建 Pod、回写 `imagebuilds/status`；隧道组件写入 `imagebuilds` 与构建 Secret、读取 `pods/log`。这些权限不计入凭据健康检查。缺少权限时构建以 `PREPARE_FAILED` 结束并给出被拒绝的操作。
3. 镜像：构建 Pod 的受信步骤使用 Operator 自身的镜像（Chart 注入 `OPENGENT_OPERATOR_IMAGE`，模式 B 的组件部署同样注入）；BuildKit 与 Trivy 镜像可用 `builds.buildkitImage` / `builds.trivyImage`（`OPENGENT_OPERATOR_BUILDKIT_IMAGE` / `OPENGENT_OPERATOR_TRIVY_IMAGE`）指向内网同步副本，必须以 digest 固定。节点要能拉取这三个镜像。
4. 沙箱：多租户部署安装 gVisor 或 Kata 并创建 RuntimeClass（handler `runsc` / `kata-*`），集群上报后才会被选中。平台选择 Kata 的顺序与实例相同（`ops-k8s-target.md`"Kata"，kata-deploy 安装的集群通常是 `kata-qemu`）。Kata 构建机还要改两项 Kata 配置（作用于所选 handler 的配置文件，kata-deploy 安装的集群用该 handler 的 `config.d/` 片段，例如 `/opt/kata/share/defaults/kata-containers/runtimes/qemu/config.d/`，新 Pod 生效，不需要重启）：
   ```toml
   # 50-opengent-builds.toml
   [hypervisor.qemu]
   # rootless BuildKit 的 newuidmap / newgidmap 靠文件能力（security.capability）提权，virtio-fs 只在 --xattr 时把扩展属性交给客户机
   virtio_fs_extra_args = ["--thread-pool-size=1", "--announce-submounts", "--xattr"]
   [runtime]
   # emptyDir 作为客户机中的块设备（ext4）：virtiofsd 按客户机中的原始 UID 检查权限，用户命名空间中 root 的能力不起作用，
   # BuildKit 的状态目录放在 virtio-fs 上时读不了子 UID 所有的文件
   emptydir_mode = "block-plain"
   ```
   `virtio_fs_extra_args` 先照抄该文件中原有的值再加 `--xattr`（kata-clh 等其他 handler 的段名分别是 `[hypervisor.clh]` 等）。`block-plain` 只影响落盘的 emptyDir：实例 Pod 用 PVC 与内存型 emptyDir，不受影响；构建 Pod 不使用 subPath（见上文"卷与令牌"）。缺少这两项时构建以 `BUILD_FAILED` 结束，日志分别为 `newuidmap: Could not set caps` 与 `mount callback failed … permission denied`（见"排障"）。
5. 出站代理（`egress.enabled`，默认开启）与平台仓库：仓库地址对构建 Pod 经代理可达（公网域名，或解析到私有地址的域名 / IP）；基础 Runtime 镜像与漏洞库所在仓库同样要可达，并且不能把 blob 重定向到另一个主机（代理只放行登记的仓库主机；平台内置仓库已关闭重定向，`ghcr.io` 会重定向到 `pkg-containers.githubusercontent.com`，K8s 构建机应使用 `mirror.gcr.io` 或平台仓库中的副本）。

已验证（2026-10-23）：OrbStack Kubernetes 1.36（docker 运行时，arm64，NetworkPolicy 生效）上的真实构建 `TestCustomImageBuildOnKubernetesRealBuildKit`（`OPENGENT_TEST_K8S_BUILDKIT=1`，模式 B 拓扑：控制面调和器 + 隧道侧 + 集群内真实出站代理 + registry:2；`OPENGENT_TEST_TRIVY_CACHE` 指向本机 Trivy 缓存时把漏洞库作为制品推送到集群内仓库）：受信步骤经代理 CONNECT 拉取基础镜像与漏洞库并推送，build 容器内绕过代理直连仓库被 NetworkPolicy 拒绝、白名单外域名解析失败，结构检查通过，冒烟在真实 BuildKit 中以 agent 用户、无网络执行全部检查，真实 Trivy 扫描报告 162 个漏洞（全部在基础层），产物以基础层开头，结束后 Pod / Secret / 策略条目清理干净；构建以集群默认运行时运行。控制面门禁（通过、`IMAGE_SCAN_BLOCKED`、`IMAGE_SCAN_FAILED` 后在 K8s 构建机上重新扫描通过）由 `TestCustomImageBuildOnKubernetesBuilder` 覆盖。gVisor 与 Kata RuntimeClass 下的 K3s 测试机验收见下文"已验证"。

## 日志、取消与超时

- 构建输出（含 Node Agent 写入的 `[prepare]` / `[build]` / `[publish]` 行）按行切成 ≤ 64 KiB 的分块，约每秒经隧道上报；控制面写入 `custom_image_build_logs`（只追加，超过 `log_mib` 截断并标记 `log_truncated`），超过平台设置的保留天数（`log_retention_days`，默认 30）后由清扫任务删除。读取：`GET /custom-image-builds/{build}/logs`（JSON 分页，`after_seq`）或 `?follow=true`（SSE，`Last-Event-ID` 续传，结束时 `end` 事件），读取写审计。
- 取消：`POST /custom-image-builds/{build}:cancel`。排队中的构建立即 `cancelled`；进行中的构建通知构建机终止并清理，构建机回报后（或 2 分钟宽限后）`cancelled`。
- 超时：构建机按 `build_timeout_minutes` 终止构建步骤（`BUILD_TIMEOUT`）；控制面按整次构建的截止时间（`total_timeout_minutes`）通知取消并标记 `BUILD_TIMEOUT`。
- 构建机失联：Node Agent 在心跳中上报进行中的构建；某个构建 3 分钟没有任何回报（心跳、阶段或日志）时控制面标记 `failed` / `BUILDER_LOST`。Node Agent 重启时删除遗留的构建容器、网络与工作目录。
- 计量：每个结束的构建写一条 `usage_events`（`kind = image_build`，`value` 为秒），汇总为 `image_build_seconds` 与 `image_build_vcpu_seconds`；构建耗时（派发到结束）记在 `build_seconds`。

## 排障

| 现象 | 处理 |
| --- | --- |
| 构建一直 `queued` | 没有可用构建机：确认构建机 `role = builder` 且在资源池租户、节点 Ready、上报了 `runsc`（`/targets/{id}/nodes` 的 `sandbox_runtimes`），或关闭 `REQUIRE_SANDBOXED_BUILDERS`（仅单租户，且只对 `build_enabled` 的租户机器生效，资源池构建机仍要求沙箱运行时）；同租户已有进行中的构建时按并发上限排队 |
| `PREPARE_FAILED` | 拉取基础镜像失败（构建机到仓库的网络、平台仓库令牌）、节点与控制面版本不一致（Dockerfile 摘要不同），或 Docker 构建机没能把构建器跑起来（消息以 `the build machine could not run the build:` 开头并带原因，例如全新构建机首次构建要拉取出站代理与 BuildKit 镜像，拉取失败时先在构建机上 `docker pull` 这两个镜像） |
| `BUILD_FAILED` | 规范中的命令失败；看构建日志。域名解析失败或连接被拒通常是出站规则没有放行（补租户或项目级规则，或启用预设）；构建日志里出现这类字样时，Docker 构建机的状态消息会提示检查出站规则与预设 |
| `PUBLISH_FAILED` | 构建机推送到平台仓库失败：检查 `registry.host` 对构建机可达、仓库 token 签名证书一致；或构建机没有配置扫描器（旧版 Node Agent） |
| `IMAGE_PROTECTED_PATH` / `IMAGE_CONFIG_MODIFIED` / `IMAGE_USERS_MODIFIED` | 规范中的命令改动了平台组件、镜像配置或用户条目；`error` 给出路径或字段，改规范后重新构建 |
| `IMAGE_SMOKE_FAILED` | 构建日志中 `[smoke] FAIL` 行给出失败的检查（例如某个包覆盖了 `node`，或 profile 脚本报错）；`rejected` 时产物本身有问题，`failed` 时冒烟容器没能运行（构建机的 Docker / 沙箱运行时） |
| `IMAGE_SCAN_FAILED` | 漏洞库不可用或 Trivy 出错：看构建日志 `[scan]` 行与 Node Agent 日志；修复漏洞库来源或离线库后 `:rescan` |
| 构建日志 `could not download the … vulnerability database from <来源> (<原因>)` 后接 `trying <下一个来源>`（扫描照常完成） | 第一个来源对构建机不可用，已改用下一个来源；只影响下载时间。`timeout` / `dns lookup failed` / `connection refused`：构建机到该仓库的网络（Docker 构建机看 Node Agent 进程的 `HTTPS_PROXY`，K8s 构建机看出站代理），例如 mirror.gcr.io 在直连国内网络时超时；`unauthorized`：仓库要求认证，来源指向平台仓库副本时确认主机与平台仓库地址一致（控制面只为平台仓库签发只读令牌）；`not found`：离线部署没有同步该标签。来源不可达是常态时调整 `trivy_db_repository` 的顺序或改用平台仓库中的副本（见"漏洞库"） |
| `IMAGE_SCAN_BLOCKED` | 看扫描报告中新增层的阻断级漏洞：升级规范中的包后重新构建，或由租户管理员豁免 |
| `IMAGE_VERIFICATION_FAILED` | 看验证记录（`verification_id`）的报告；常见原因：验证项目没有可用机器或配额不足（实例创建失败）、15 分钟未就绪、自检失败 |
| `QUOTA_EXCEEDED`（构建结束） | 本月构建分钟用尽，或推送会超出镜像存储配额（`error` 区分）；删除不用的镜像或等待回收 |
| `BUILDER_LOST` | 构建机离线或 Node Agent 重启（K8s：隧道组件重启或换主）；构建机恢复后重新发起构建 |
| K8s 构建 `PREPARE_FAILED`："image builds are not enabled on this cluster" / "the ImageBuild CRD is not installed" / "does not allow creating build pods" / "no egress proxy" | 按"准备 K8s / K3s 构建机"安装 CRD、以 `builds.enabled=true` 升级 Chart（模式 B 重新执行 RBAC 清单）、开启出站代理 |
| K8s 构建 `PREPARE_FAILED`："cannot start the prepare step: ImagePullBackOff" 或 "no node in the cluster can run the build" | 节点拉不到 Operator / BuildKit 镜像，或没有同架构、满足 RuntimeClass 与资源的节点（`kubectl -n opengent-builds describe pod`） |
| K8s 构建机上的 `:rescan` 立即以 `PREPARE_FAILED` 结束，消息含 "spec.pushTag: Invalid value: \"\": spec.pushTag in body should be at least 1 chars long" | 集群中的 ImageBuild CRD 早于 2026-10-26（要求推送目标，而重新扫描不推送）：`kubectl apply -f deploy/helm/opengent-operator/crds/`（模式 B 重新执行 RBAC 清单）后重新发起 |
| K8s 实例失败，原因 `REGISTRY_SECRET_FORBIDDEN` | 集群内组件不能写入实例命名空间的 `og-registry` 拉取 Secret：模式 B 从机器详情重新获取并执行 RBAC 清单（隧道组件需要 `resourceNames: [og-registry]` 的 `create` / `patch`），模式 A 检查 Operator 的 ClusterRole 是否被改动；之后重新启动实例。凭据检查的告警 `custom_image_pull_secret`（机器详情的凭据卡片显示，开启构建服务时并通知租户管理员）在下一次校验（2 分钟内）或手动"重新校验"后消失 |
| K8s 实例使用自定义镜像时无法调度 | Pod 的 `kubernetes.io/arch` 选择器要求与构建相同的架构：集群没有该架构的就绪节点，在平台设置中增加该架构的构建或为集群加入对应节点 |
| K8s 构建在 prepare 中反复 "registry not reachable yet" | 出站代理策略没有加载（`kubectl -n opengent-system get cm opengent-egress-policy`），或基础镜像仓库把 blob 重定向到其他主机 |
| gVisor 构建机上构建在 BuildKit 导出成功后以 `BUILD_FAILED`（"internal error on the build machine"）结束，Node Agent 日志 `Could not find the file /home/user/out/image.tar` | Node Agent 早于 2026-10-24 的修复：产物写在 gVisor 根文件系统的覆盖层中，`docker cp` 读不到。升级 Node Agent（产物与扫描报告改写到匿名卷）；旧版本每次构建留下的匿名卷（BuildKit 缓存，数 GB）可用 `docker volume ls -f dangling=true` 找出后按名称删除 |
| 构建容器启动失败（rootless BuildKit 报 `newuidmap` 或 `unshare` 权限错误） | 宿主机需要允许非特权用户命名空间（`kernel.unprivileged_userns_clone=1`，Ubuntu 24.04 还需要 `kernel.apparmor_restrict_unprivileged_userns=0` 或为 BuildKit 加 AppArmor 配置） |
| Kata 构建机上构建以 `BUILD_FAILED` 结束，日志 `[rootlesskit:parent] error: failed to setup UID/GID map: newuidmap … failed: newuidmap: Could not set caps` | virtio-fs 没有把文件能力交给客户机：所选 Kata handler 的 `virtio_fs_extra_args` 加 `--xattr`（"准备 K8s / K3s 构建机"第 4 步） |
| Kata 构建机上构建以 `BUILD_FAILED` 结束，日志 `failed to compute cache key: mount callback failed on /run/user/1000/containerd-mount…: … permission denied` | emptyDir 经 virtio-fs 共享，用户命名空间中的 BuildKit 读不了子 UID 所有的文件：Kata 配置 `emptydir_mode = "block-plain"`（同上） |
| Docker 构建机只注册了 Kata（没有 `runsc`）时构建一直 `queued`；2026-10-26 之前的控制面会派发到它，构建以 `BUILD_FAILED` 结束，日志先是 `newuidmap: Could not set caps`，加 `--xattr` 后为 `mount callback failed … permission denied` | Docker 构建机不使用 Kata：注册 `runsc`（"登记构建机"第 3 步），或改用 K8s / K3s 的 Kata 构建机 |
| Kata 构建机上每次扫描都以 `IMAGE_SCAN_FAILED`（"the vulnerability database is not available"）结束，而 prepare 日志没有下载失败 | Operator 早于 2026-10-26：扫描容器以 subPath 挂载漏洞库，`block-plain` 时看到的是空目录。升级 Operator（模式 B 升级控制面）后 `:rescan` |

已验证：本机 Docker（runc，arm64）上的真实 rootless BuildKit 构建与真实冒烟（`TestCustomImageBuildRealBuildKit`，`OPENGENT_TEST_BUILDKIT=1`，可加 `OPENGENT_TEST_TRIVY_CACHE=<Trivy 缓存目录>` 同时真实扫描）；真实 Trivy 0.76.1 对含 lodash 4.17.11 的产物重新扫描并按默认策略阻断（`TestCustomImageScanRealTrivy`，`OPENGENT_TEST_TRIVY=1` 与 `OPENGENT_TEST_TRIVY_CACHE`）。测试机验收（2026-10-24，家用测试机：Debian 12、内核 6.1、Docker 29.6、gVisor runsc release-20260727 systrap、K3s v1.36.1，amd64；平台以 Compose 部署在同一主机上，基础镜像为 t3code 92e397cef 的真实 Runtime）：

- Docker 构建机（`runsc` 注册为 Docker 运行时，`require_sandboxed_builders=true`）：rootless BuildKit 以现有加固参数在 runsc 中运行（容器 `HostConfig.Runtime=runsc`，`/proc/version` 为 gVisor 内核），构建 apt `postgresql-client` 与 npm `pnpm@12.15.0` 的规范：排队到 `succeeded` 6 分 47 秒（构建、结构检查、冒烟、含首次下载 1.6 GB 漏洞库的扫描、推送与在线验证；扫描 587 个漏洞全部在基础层）。成员实例中 `psql --version`（17.11）与 `pnpm --version`（12.15.0）可用。发布新 Runtime 后自动重建（`runtime_published`）4 分 19 秒成功，实例 `:upgrade` 重启后换到新构建，工作区与家目录中的文件保留。修复前（产物写在根文件系统中）构建以 `BUILD_FAILED` 结束，见上文"产物与扫描报告写在卷中"。
- K3s 构建机（模式 A，Operator Chart `builds.enabled=true`，RuntimeClass `gvisor` / handler `runsc`）：构建 Pod 以 `runtimeClassName: gvisor` 运行，prepare → build → check → smoke → scan → publish 全部通过（冒烟在 rootless BuildKit 中以 agent 执行，扫描用同步到平台主机本地仓库的漏洞库），6 分 40 秒成功，结束后 `ImageBuild` 与 Pod 清理干净。K8s 的产物在 emptyDir 卷中，不受 gVisor 根文件系统覆盖层的影响。K3s 节点要能访问平台仓库与基础 Runtime 镜像所在仓库（测试中都发布在 cni0 网关地址上）。
- K3s Kata 构建机（2026-10-26，办公测试机：Debian 13、内核 6.12、K3s v1.36.4、kata-deploy 4.2.0；模式 A，平台以 Compose 部署在同一主机上，基础镜像为 t3code 2d87371ee2 的真实 Runtime）：集群上报 `kata-runtime`，构建 Pod 以 `runtimeClassName: kata-qemu` 运行。kata-deploy 默认配置下先后以 `newuidmap: Could not set caps` 与 `mount callback failed … permission denied` 失败，按"准备 K8s / K3s 构建机"第 4 步改配置、并修复扫描容器的 subPath 挂载与重新扫描的 CRD 校验（#333）后：apt `postgresql-client` 与 npm `pnpm@12.15.0` 的规范从排队到 `succeeded` 4 分 47 秒（build 约 3 分 40 秒；结构检查、冒烟、扫描与推送约 50 秒；扫描 580 个漏洞全部在基础层），修订发布；对该构建 `:rescan` 59 秒成功；结束后 `ImageBuild`、Pod 与 Secret 清理干净。同一规范用 `pnpm@10.18.3` 时被扫描策略按新增层中的 CRITICAL（pnpm 自带的 `tar` 7.5.1，CVE-2026-59873）阻断（`IMAGE_SCAN_BLOCKED`），门禁按预期工作。隔离：build 容器中 `uname -r` 为客户机内核 6.18.35（主机 6.12.107）；云元数据 169.254.169.254、主机 SSH 与 kubelet、集群 API Server、cni0 网关上的平台 Gateway / 仓库与 SSH 都连不上，白名单外的域名解析失败，只有租户规则放行的 `registry.npmjs.org` 可达；出站代理日志中另有 Kata 客户机对 `*.ntp.ubuntu.com` 的解析被拒（`dns_not_allowed`，无害）。
- #333 之后的复验（2026-10-26，办公测试机：Debian 13、内核 6.12、Docker CE 29.7.2、K3s v1.36.4；模式 A，平台以 Compose 部署在同一主机上，基础镜像为 t3code e7eca0defd 的真实 Runtime，规范同上：apt `postgresql-client`、npm `pnpm@12.15.0`、一个环境变量）：

  | 构建机 | 运行时 | 完整构建（prepare → build → check → smoke → scan → publish） | `:rescan` |
  | --- | --- | --- | --- |
  | K3s，集群默认运行时 | runc（`runtimeClassName` 为空；`require_sandboxed_builders=false`） | `succeeded` 4 分 48 秒：构建 181 秒，其后在线验证实例（K3s 上的真实实例）约 110 秒通过；扫描 594 个漏洞全部在基础层 | 40 秒 `succeeded` |
  | K3s，RuntimeClass `gvisor`（handler `runsc`，gVisor release-20261012） | runsc | `succeeded` 5 分 40 秒（build 约 3 分 30 秒；check / smoke / scan / 推送约 1 分 50 秒，比 runc 慢）；同一修订已验证，不再在线验证 | 100 秒 `succeeded` |
  | Docker，Kata 4.2.0 注册为 Docker 运行时（`runtimeType` 为 kata 的 shim，`ConfigPath` 为 qemu 配置） | kata | 默认配置 `newuidmap: Could not set caps`；按第 4 步加 `--xattr` 后 `mount callback failed … permission denied`（见"排障"）。Docker 下卷与根文件系统总是经 virtio-fs 共享，`block-plain` 不适用；最小复现中 BuildKit 状态目录放在 tmpfs 时能构建，但真实 Runtime 基础镜像放不进 4 GiB 构建内存。结论：Docker 构建机不使用 Kata（#335） | — |

  每次构建与重新扫描后 `opengent-builds` 中没有遗留的 `ImageBuild`、Pod 与 Secret。成员实例（K3s，runc）：项目默认镜像设为该自定义镜像后，成员 Web 用例 `member-web.spec.ts` 通过（审计 `createInstance` 的 `image_source = project_default`、`custom_image_build_id` 为 gVisor 构建的重新扫描记录）；成员经 API 新建的实例拉取平台仓库中的产物（Pod 镜像为 `<仓库>/opengent/t-<租户>/pg-pnpm@sha256:…`），agent 登录 shell 中 `psql --version` 为 17.11、`pnpm --version` 为 12.15.0、规范中的环境变量可见。同时发现 Node Agent / Operator 只在连接时上报沙箱运行时与 RuntimeClass，增删后要重启才生效（#336 改为每分钟重新上报）。
- 资源池中的独立构建机（2026-11-06，办公测试机：Debian 13、内核 6.12、Docker CE 29.7.2、gVisor release-20261012，amd64；平台以 Compose 部署在同一主机上，`scripts/e2e-m1a.sh` 的 `E2E_IMAGE_BUILDS=pool` + `E2E_TARGET=ssh`，基础镜像为 t3code `3db64122c6` 的真实 Runtime）：主机的 Docker 接入平台资源池并设为 `role=builder`，同一主机上的 Rocky 9.8 虚拟机以 SSH 主机接入租户。租户公用镜像（apt `jq`、环境变量、文件）的 3 次构建都派发到资源池构建机（平台构建队列中的构建机即该机器），构建容器以 runsc 运行，从排队到成功约 5–9 分钟，扫描通过；构建机上始终没有实例。镜像没有设置验证项目时在线验证为 `skipped`（按设计）；设置后在线验证在 SSH 主机上建实例、5 项自检通过（虚拟机已有一个 2c4g 实例时验证实例 `NO_CAPACITY`、构建以 `IMAGE_VERIFICATION_FAILED` 拒绝——容量不足即失败，属预期）。修订发布并设为项目默认后，成员新建的实例调度到 SSH 主机，审计 `image_source = project_default`，实例中 `jq --version` 为 1.7、规范中的文件与环境变量都在。
- Docker 机器上的成员实例（2026-10-26，办公测试机：Debian 13、内核 6.12、Docker CE 29.7.2、gVisor release-20261012，amd64；平台以 Compose 部署在同一主机上，`scripts/e2e-m1a.sh` 的 `E2E_IMAGE_BUILDS=1`（#338），平台仓库为 `localhost:<Gateway 端口>`，基础镜像为 t3code e7eca0defd 的真实 Runtime；同一主机的 Docker 机器兼作本租户的构建机（`allow_tenant_builders`，`require_sandboxed_builders=true`）；规范同上）：构建容器以 runsc 运行；从排队到 `succeeded` 21 分 39 秒：构建约 12 分钟（几乎都在 npm 下载 pnpm 的元数据：测试机直连 registry.npmjs.org 只有约 50 KB/s），首次下载漏洞库约 5 分钟（mirror.gcr.io 在该网络中连接超时，回退到 ghcr.io），扫描与推送约 2 分钟，在线验证（同一 Docker 机器上的真实实例）1 分 47 秒；扫描 594 个漏洞全部在基础层。超过 10 分钟的部分是测试机的外网带宽与首次下载漏洞库，2026-10-24 家用测试机上同一规范为 6 分 47 秒。修订发布并设为项目默认镜像后，成员 Web 用例 `member-web.spec.ts` 通过（审计 `createInstance` 的 `image_source = project_default`、`custom_image_build_id` 为该构建）；成员经 API 新建的 Docker 实例（runc）的容器镜像为 `localhost:<端口>/opengent/t-<租户>/pg-pnpm@sha256:…`（与构建的 `image_ref` 相同），agent 登录 shell 中 `psql --version` 为 17.11、`pnpm --version` 为 12.15.0、规范中的环境变量可见。拉取凭据：删除主机上的该镜像后新建实例，Docker 以 Ensure 带来的单仓库令牌重新拉取成功；匿名读取 manifest 返回 401（`WWW-Authenticate` 指向平台的令牌接口），匿名请求令牌接口返回 401。Docker 守护进程配置没有改动（回环地址上的仓库默认按 insecure 处理，见"实例使用自定义镜像"）。
- 结论：gVisor 与 Kata 都不需要 rootful BuildKit 等退路；K8s / K3s 的 Kata 构建机需要上述两项配置；Docker 构建机只用 gVisor，Kata 不用于 Docker 构建机。

回归测试：`TestCustomImageBuildRealBuildKit` 设置 `OPENGENT_TEST_BUILDKIT_RUNTIME=runsc` 时构建、冒烟与扫描容器以 runsc 运行，并检查构建没有在主机上留下容器与匿名卷。
