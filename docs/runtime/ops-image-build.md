# 自定义镜像构建机运维

> 状态：有效
> 最后核对：2026-10-23（CI5：实例使用自定义镜像、Runtime 发布后的自动重建、节点侧镜像回收；CI6b：Admin Web 平台区"镜像构建"页（限额、架构与扫描下限）与漏洞报告中的库过期提示；CI6a：Admin Web 机器详情中的构建机设置；自定义镜像 CI4：结构检查与规范化、冒烟、Trivy 扫描与策略、豁免与重新扫描、在线验证、发布、存储配额与回收；CI3：Docker 构建机、一次性 rootless BuildKit、日志、取消与超时、构建分钟）
> 关联代码：server/internal/service/custom_image_build.go、server/internal/service/custom_image_gate.go、server/internal/service/runtime_verification.go、server/internal/service/registry.go、server/internal/domain/image_build.go、server/internal/domain/image_scan.go、server/internal/domain/image_check.go、server/internal/nodeagent/build.go、server/internal/nodeagent/image_check.go、server/internal/nodeagent/image_scan.go、server/internal/provider/docker/build.go、server/internal/provider/docker/scan.go、server/internal/store/migrations/20261023180000_custom_image_build_pipeline.sql、server/internal/store/migrations/20261023190000_custom_image_scan_publish.sql、server/internal/lifecycle/queue.go、server/proto/tunnel/v1/tunnel.proto、admin-web/src/features/machines/components/BuilderCard.tsx、server/internal/service/instance_image.go、server/internal/lifecycle/image.go、server/internal/domain/instance_image.go、server/internal/provider/docker/image_cache.go、server/internal/provider/systemd/rootfs_gc.go、server/internal/nodeagent/image_gc.go、server/internal/store/migrations/20261023210000_custom_image_instances.sql

自定义镜像（PRD §9.6，D-081）的构建在**构建机**上进行：超级管理员登记的 Docker 机器，运行普通的 Node Agent，不运行实例。方案见 `docs/design/plan-custom-images.md` 第四节；本文是部署与排障。

## 前提

- 部署配置：`OPENGENT_IMAGE_BUILD__ENABLED=true`，并启用平台内置仓库（`OPENGENT_REGISTRY__ENABLED=true`，见 `ops-deploy-compose.md`"平台内置镜像仓库"）。两者缺一时构建服务视为关闭，`:build` 返回 503 `BUILD_SERVICE_UNAVAILABLE`（只开启构建、没有仓库时控制面启动日志有警告）。
- `OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS`（默认 `true`）：构建容器只在上报了 gVisor（`runsc`）或 Kata 运行时的构建机上运行，并以该运行时启动。多租户部署必须保持开启；单租户部署或本地开发可以关闭，此时构建容器以 runc 运行（L1）。
- `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS`（默认 `false`）：允许 `build_enabled` 的租户机器构建本租户的镜像（单租户部署，同一主机不能运行两套 Node Agent）。
- 构建机能访问：平台仓库（推送产物；基础 Runtime 镜像在平台仓库时还要拉取）、基础 Runtime 镜像所在仓库、Docker Hub 或其镜像（拉取 `moby/buildkit:v0.25.1-rootless` 与 `aquasec/trivy:0.76.1`，都按 digest 固定；内网用 Node Agent 参数 `--buildkit-image` / `OPENGENT_NODE_BUILDKIT_IMAGE` 与 `--trivy-image` / `OPENGENT_NODE_TRIVY_IMAGE` 指向同步副本）、漏洞库仓库（见下文"漏洞库"）。构建容器本身只经出站代理访问外网；冒烟与扫描容器没有网络。
- 限额在平台设置 `platform_settings.image_build`（Admin Web 平台区"镜像构建"，或 `PUT /platform/image-build-settings`；默认 2 vCPU / 4 GiB、构建步骤 30 分钟、整次构建 45 分钟、日志 10 MiB、保留 30 天、每租户同时 1 个构建）；配额 `image_build_minutes` 默认每月 600 分钟（只计手动与修订触发的构建）。

## 登记构建机

1. 超级管理员在资源池租户（`X-OpenGent-Tenant: platform-pool`）中创建 Docker 机器并按向导安装 Node Agent（与普通 Docker 机器相同，出站代理模式与宿主机防火墙保持默认）。
2. Admin Web 平台区"资源池"→ 机器详情 →"设置"中的"自定义镜像构建机"选择"构建机"，或直接调用 `PATCH /targets/{target}`，body `{"role": "builder"}`：只有超级管理员可以设置，只接受资源池中的 Docker 机器，机器上仍有实例时返回 `INVALID_STATE`。构建机不再参与实例调度（调度查询排除 `role = builder`），也不应分配给租户。
3. 多租户部署在构建机上安装 gVisor（`runsc` 注册为 Docker 运行时）；节点上报运行时后才会被选中。单租户部署可以改为在租户机器上设置 `{"build_enabled": true}`（超级管理员在该租户的机器详情"设置"中打开"兼作本租户的构建机"；同样只限超级管理员，并需要 `ALLOW_TENANT_BUILDERS`）。

调度：控制面的 River 周期任务 `image_build_sweep`（15 秒，新构建排队后立即执行一次）按创建顺序派发排队中的构建：每租户不超过并发上限；选择同架构、满足沙箱要求、还有容量（按 CPU / 内存可容纳的构建数）的在线节点，进行中构建最少者优先；没有可用构建机时构建留在 `queued`。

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

构建容器的加固（当前实现）：`--cap-drop ALL` 后只加回 `SETUID` / `SETGID`（rootless BuildKit 的 `newuidmap`），`seccomp=unconfined`、`apparmor=unconfined`（rootless BuildKit 需要创建用户命名空间与挂载；放宽只作用于该容器），不设置 `no-new-privileges`（`newuidmap` 是 setuid 程序），`BUILDKITD_FLAGS=--oci-worker-no-process-sandbox`（容器本身是隔离边界），CPU / 内存 / 进程数上限，不自动重启。多租户部署下容器运行在 gVisor / Kata 中，放宽的系统调用只到达沙箱内核。**未实现**：临时磁盘上限（`disk_gib` 只用作解包产物的大小上限；Docker 需要 xfs + pquota 才能限制容器可写层）。

网络：每次构建一个独立网络 `og-<构建 ID>-net`（与实例相同的 /28，出站代理接入），构建容器使用固定地址（主机号 2），Node Agent 先把"构建 ID → 地址 → 租户出站规则"写入代理的策略文件，等待 6 秒让代理加载后才启动容器。规则 = 租户级规则 + 项目自用镜像所在项目的规则 + 租户启用的预设；**不含**平台为实例放行的端点（注册服务、凭据代换、对象存储），平台内部服务对构建不可达；私有地址段与云元数据地址的处理与实例相同。构建被拦截的连接目前只出现在代理日志中（不写入 `egress_blocks`），构建日志里表现为命令的网络错误。

凭据：推送令牌与基础镜像的拉取令牌只在 Node Agent 进程内存中，不进入任何容器；Node Agent 对日志中出现的这两个令牌做掩码。v1 不支持构建期私有源凭据（第 44 项）。

## 漏洞库

- Node Agent 把 Trivy 漏洞库（OCI 制品）缓存在 `<state-dir>/image-builds/trivy/db/`（Java 索引库在 `java-db/`），`metadata.json` 的 `NextUpdate` 过期后在下一次扫描前重新下载（失败后至少隔 1 小时再试）；下载失败时继续用已有的库，扫描报告中带着库的更新时间，超过 7 天时 `scan_summary.db_stale = true`（构建详情的"漏洞"标签页提示库已过期）。没有可用的漏洞库时扫描失败、构建被阻断。
- 库按内容复制进只读 Docker 卷 `opengent-trivy-db-<摘要>` / `opengent-trivy-java-db-<摘要>`（带 `opengent.trivy_db` 标签），库更新后换新卷并删除旧卷。
- 来源是控制面配置 `OPENGENT_IMAGE_BUILD__TRIVY_DB_REPOSITORY` 与 `OPENGENT_IMAGE_BUILD__TRIVY_JAVA_DB_REPOSITORY`（逗号分隔、按顺序尝试，默认与 Trivy 相同：`mirror.gcr.io/aquasec/trivy-db:2,ghcr.io/aquasecurity/trivy-db:2` 与对应的 `trivy-java-db:1`），随每次构建下发；构建机按 Node Agent 进程的 `HTTPS_PROXY` 访问。漏洞库约 1.6 GB、Java 索引库约 1.5 GB（解包后），首次下载较慢。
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
- 验证用的项目与所有者：镜像设置 `verification`（项目、所有者、可选规格）；没有设置时项目自用镜像用该项目与构建的发起人；租户公用镜像没有设置时跳过在线验证（只做构建机上的检查与冒烟，`verification_status = skipped`）。
- 清理遵循 D-068：OpenSandbox 目标返回 `DATA_CLEANUP_REQUIRED` 时保留数据与记录，待人工确认。

## 发布

- `POST /custom-images/{image}:publish {"revision": N}`：修订必须不需要审批或已批准（`IMAGE_APPROVAL_REQUIRED`），且在仍为 published 的 Runtime 版本上有 `succeeded` 的构建（否则最近一次构建被扫描阻断时 `IMAGE_SCAN_BLOCKED`，其他情况 `IMAGE_NOT_READY`）。发布同时把弃用的镜像恢复为可用；`:deprecate` 停止新选择。成员如何按发布的修订解析构建在 CI5。
- 成功的构建由构建清扫任务（`image_build_sweep`，需要 `OPENGENT_REGISTRY__URL`）在仓库中再打排查标签 `r<修订>-<Runtime 版本>-<架构>`（记在 `image_tag`）；实例只按 digest 引用，`staging-<构建 ID>` 标签保留。

## 实例使用自定义镜像（CI5）

- 选择顺序：创建实例请求中的 `custom_image_id` → 项目默认镜像（`PATCH /projects/{project}` 的 `default_custom_image_id`，项目管理员）→ 租户默认镜像（`PATCH /tenants/{tenant}` 的 `default_custom_image_id`，租户管理员，只能是租户公用镜像）→ 平台标准镜像。默认镜像已弃用、未发布或不再对项目可用时跳过（审计 `createInstance` 的 `image_source` 与 `skipped_default_images`）。项目 `member_image_choice = false` 时成员不能显式选择（`PERMISSION_DENIED`），项目管理员与租户管理员不受限制。成员可见的可选镜像与实际默认镜像：`GET /projects/{project}/images`。
- 构建：已发布修订在平台默认 Runtime 版本上的最近成功构建；没有时取最新一个仍为 published、且有构建的版本（实例的 Runtime 版本随之确定）；都没有时 `409 IMAGE_NOT_READY`。架构按指定机器的节点架构或平台设置 `platforms`；调度器只把实例放到与构建同架构的节点（K8s 目标按 Operator 上报的节点架构，Pod 尚未设置 `kubernetes.io/arch` 选择器）。沙箱目标仍不能运行自定义镜像（指定时 `INVALID_ARGUMENT`，`details.reason=custom_image_unsupported`）。
- 换镜像与升级：`:upgrade` 的 `custom_image_id`（null 为标准镜像）与 Runtime 版本一起待生效，下次启动应用，持久卷不变；目标版本上没有构建时 `IMAGE_NOT_READY`。修订发布后使用该镜像的实例下次启动换到新修订的构建。
- Runtime 发布：`:publish` 之后为所有 `auto_rebuild` 的已发布镜像排队构建（`trigger = runtime_published`，平台设置的每个架构一个，按每租户并发上限派发，租户之间轮转；不计构建分钟）。建议发布与设为默认 / 创建发布计划之间留出构建时间。发布计划对还没有构建的实例记为 `waiting_image`，构建成功后继续；构建失败时租户管理员收到站内信，修正后手动 `:build` 该版本即可继续。
- Runtime 拉黑：先为推荐版本重建（`trigger = runtime_blocked`）；失败、构建服务不可用或 24 小时未就绪时实例回退到推荐版本的标准镜像（实例警告 `custom_image_unavailable`、所有者站内信、审计 `fallbackCustomImage`）。镜像重建并发布后，成员可用 `:upgrade` 换回。

## 节点侧镜像回收（CI5）

- Docker 节点：Node Agent 每小时检查平台仓库中的租户镜像（仓库路径含 `/t-<租户>/`）：没有任何容器（含已停止的容器）使用、最近 1 小时没有被实例拉取或启动的镜像，未用超过 7 天的删除，其余在合计超过 20 GiB 时按最近使用时间从旧到新删除。最近使用时间只在 Node Agent 内存中，重启后从启动时间重新计算（只会推迟删除）。平台 Runtime 镜像、出站代理与构建用的镜像不受影响。
- SSH 节点：展平的 rootfs（`<data-dir>/runtimes/<digest>`）按实例单元的引用计数回收：没有任何实例（含保留卷、尚未彻底删除的实例）引用的目录记下开始时间（`<data-dir>/runtimes-unreferenced.json`），满 24 小时后删除；中断的拉取留下的 `.pull-*` 临时目录直接删除。回收与实例的拉取 / 启动互斥，被引用的 rootfs 永不删除。

## 存储配额、计量与回收

- 口径：仍有产物的构建（`built` / `verifying` / `succeeded` / `rejected` / `failed` 且 `image_ref` 非空，未回收）的新增层，按层 digest 在租户内去重后的压缩大小之和；基础层归平台。被拒绝的构建在回收前同样占用配额。派发构建时控制面把剩余配额与已存放的层下发给构建机，推送前拒绝；推送后再确认一次。
- 计量：用量汇总任务每次采样每个镜像的占用（`usage_events.kind = image_storage`，共用的层只计入 ID 最小的镜像），汇总为 `image_storage_gib_hours`（报表与界面在 CI6）。
- 回收（`image_gc`，每小时，`image_build.enabled` 且仓库启用时）：保留——任一未清除的实例（含验证实例）当前引用的构建、已发布修订在 published / deprecated Runtime 版本上（按架构）的最新成功构建、每个镜像最近 3 次成功构建；其余仍有产物的构建（含被扫描 / 验证拒绝的）不再被引用 7 天后标记 `pruned`，再经仓库 API 删除 manifest（同一产物仍被其他未回收的构建引用时——重新扫描与源构建共用——只标记不删除）。豁免与重新扫描只能在回收前进行。
- 仓库 blob 回收：删除 manifest 不释放空间，需要在维护窗口以只读模式运行 Distribution 的 `garbage-collect`（Compose 命令见 `ops-deploy-compose.md`"平台内置镜像仓库"；Helm 部署在 registry Deployment 缩容为 0 后用同一镜像运行一次性 Job：`registry garbage-collect --delete-untagged /etc/distribution/config.yml`，S3 后端同样适用）。建议每周一次；外部仓库（Harbor 等）用其自带的 GC 计划。

## 日志、取消与超时

- 构建输出（含 Node Agent 写入的 `[prepare]` / `[build]` / `[publish]` 行）按行切成 ≤ 64 KiB 的分块，约每秒经隧道上报；控制面写入 `custom_image_build_logs`（只追加，超过 `log_mib` 截断并标记 `log_truncated`），30 天后由清扫任务删除。读取：`GET /custom-image-builds/{build}/logs`（JSON 分页，`after_seq`）或 `?follow=true`（SSE，`Last-Event-ID` 续传，结束时 `end` 事件），读取写审计。
- 取消：`POST /custom-image-builds/{build}:cancel`。排队中的构建立即 `cancelled`；进行中的构建通知构建机终止并清理，构建机回报后（或 2 分钟宽限后）`cancelled`。
- 超时：构建机按 `build_timeout_minutes` 终止构建步骤（`BUILD_TIMEOUT`）；控制面按整次构建的截止时间（`total_timeout_minutes`）通知取消并标记 `BUILD_TIMEOUT`。
- 构建机失联：Node Agent 在心跳中上报进行中的构建；某个构建 3 分钟没有任何回报（心跳、阶段或日志）时控制面标记 `failed` / `BUILDER_LOST`。Node Agent 重启时删除遗留的构建容器、网络与工作目录。
- 计量：每个结束的构建写一条 `usage_events`（`kind = image_build`，`value` 为秒），汇总为 `image_build_seconds` 与 `image_build_vcpu_seconds`；构建耗时（派发到结束）记在 `build_seconds`。

## 排障

| 现象 | 处理 |
| --- | --- |
| 构建一直 `queued` | 没有可用构建机：确认构建机 `role = builder` 且在资源池租户、节点 Ready、上报了 `runsc`（`/targets/{id}/nodes` 的 `sandbox_runtimes`），或关闭 `REQUIRE_SANDBOXED_BUILDERS`（仅单租户）；同租户已有进行中的构建时按并发上限排队 |
| `PREPARE_FAILED` | 拉取基础镜像失败（构建机到仓库的网络、平台仓库令牌）或节点与控制面版本不一致（Dockerfile 摘要不同） |
| `BUILD_FAILED` | 规范中的命令失败；看构建日志。域名解析失败或连接被拒通常是出站规则没有放行（补租户或项目级规则，或启用预设） |
| `PUBLISH_FAILED` | 构建机推送到平台仓库失败：检查 `registry.host` 对构建机可达、仓库 token 签名证书一致；或构建机没有配置扫描器（旧版 Node Agent） |
| `IMAGE_PROTECTED_PATH` / `IMAGE_CONFIG_MODIFIED` / `IMAGE_USERS_MODIFIED` | 规范中的命令改动了平台组件、镜像配置或用户条目；`error` 给出路径或字段，改规范后重新构建 |
| `IMAGE_SMOKE_FAILED` | 构建日志中 `[smoke] FAIL` 行给出失败的检查（例如某个包覆盖了 `node`，或 profile 脚本报错）；`rejected` 时产物本身有问题，`failed` 时冒烟容器没能运行（构建机的 Docker / 沙箱运行时） |
| `IMAGE_SCAN_FAILED` | 漏洞库不可用或 Trivy 出错：看构建日志 `[scan]` 行与 Node Agent 日志；修复漏洞库来源或离线库后 `:rescan` |
| `IMAGE_SCAN_BLOCKED` | 看扫描报告中新增层的阻断级漏洞：升级规范中的包后重新构建，或由租户管理员豁免 |
| `IMAGE_VERIFICATION_FAILED` | 看验证记录（`verification_id`）的报告；常见原因：验证项目没有可用机器或配额不足（实例创建失败）、15 分钟未就绪、自检失败 |
| `QUOTA_EXCEEDED`（构建结束） | 本月构建分钟用尽，或推送会超出镜像存储配额（`error` 区分）；删除不用的镜像或等待回收 |
| `BUILDER_LOST` | 构建机离线或 Node Agent 重启；构建机恢复后重新发起构建 |
| 构建容器启动失败（rootless BuildKit 报 `newuidmap` 或 `unshare` 权限错误） | 宿主机需要允许非特权用户命名空间（`kernel.unprivileged_userns_clone=1`，Ubuntu 24.04 还需要 `kernel.apparmor_restrict_unprivileged_userns=0` 或为 BuildKit 加 AppArmor 配置） |

已验证：本机 Docker（runc，arm64）上的真实 rootless BuildKit 构建与真实冒烟（`TestCustomImageBuildRealBuildKit`，`OPENGENT_TEST_BUILDKIT=1`，可加 `OPENGENT_TEST_TRIVY_CACHE=<Trivy 缓存目录>` 同时真实扫描）；真实 Trivy 0.76.1 对含 lodash 4.17.11 的产物重新扫描并按默认策略阻断（`TestCustomImageScanRealTrivy`，`OPENGENT_TEST_TRIVY=1` 与 `OPENGENT_TEST_TRIVY_CACHE`）。gVisor / Kata 下的 rootless BuildKit 尚未在测试机上验证（见 `plan-custom-images.md` CI3 进度说明）。
