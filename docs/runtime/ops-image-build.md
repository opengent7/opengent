# 自定义镜像构建机运维

> 状态：有效
> 最后核对：2026-10-23（CI6a：Admin Web 机器详情中的构建机设置；基线提交 19e8520；自定义镜像 CI3：Docker 构建机、一次性 rootless BuildKit、日志、取消与超时、构建分钟）
> 关联代码：admin-web/src/features/machines/components/BuilderCard.tsx、server/internal/service/custom_image_build.go、server/internal/domain/image_build.go、server/internal/nodeagent/build.go、server/internal/provider/docker/build.go、server/internal/store/migrations/20261023180000_custom_image_build_pipeline.sql、server/internal/lifecycle/queue.go、server/proto/tunnel/v1/tunnel.proto

自定义镜像（PRD §9.6，D-081）的构建在**构建机**上进行：超级管理员登记的 Docker 机器，运行普通的 Node Agent，不运行实例。方案见 `docs/design/plan-custom-images.md` 第四节；本文是部署与排障。

## 前提

- 部署配置：`OPENGENT_IMAGE_BUILD__ENABLED=true`，并启用平台内置仓库（`OPENGENT_REGISTRY__ENABLED=true`，见 `ops-deploy-compose.md`"平台内置镜像仓库"）。两者缺一时构建服务视为关闭，`:build` 返回 503 `BUILD_SERVICE_UNAVAILABLE`（只开启构建、没有仓库时控制面启动日志有警告）。
- `OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS`（默认 `true`）：构建容器只在上报了 gVisor（`runsc`）或 Kata 运行时的构建机上运行，并以该运行时启动。多租户部署必须保持开启；单租户部署或本地开发可以关闭，此时构建容器以 runc 运行（L1）。
- `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS`（默认 `false`）：允许 `build_enabled` 的租户机器构建本租户的镜像（单租户部署，同一主机不能运行两套 Node Agent）。
- 构建机能访问：平台仓库（推送产物；基础 Runtime 镜像在平台仓库时还要拉取）、基础 Runtime 镜像所在仓库、Docker Hub 或其镜像（拉取 `moby/buildkit:v0.25.1-rootless`，digest 固定；内网用 Node Agent 参数 `--buildkit-image` / `OPENGENT_NODE_BUILDKIT_IMAGE` 指向同步副本）。构建容器本身只经出站代理访问外网。
- 限额在平台设置 `platform_settings.image_build`（默认 2 vCPU / 4 GiB、构建步骤 30 分钟、整次构建 45 分钟、日志 10 MiB、保留 30 天、每租户同时 1 个构建）；配额 `image_build_minutes` 默认每月 600 分钟（只计手动与修订触发的构建）。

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
| publish | Node Agent 进程（受信） | 产物必须以基础镜像的层开头（否则 `rejected` / `IMAGE_BASE_MODIFIED`），新增层不超过 `max_added_gib`（否则 `IMAGE_TOO_LARGE`）；以控制面签发的单仓库推送令牌推送到 `<namespace>/t-<租户>/<key>:staging-<构建 ID>`，构建记为 `built`、`image_ref` 为按 digest 的引用 |

扫描、2.3 的完整结构检查、在线验证与发布在 CI4；`built` 的构建还不能被实例使用。

构建容器的加固（当前实现）：`--cap-drop ALL` 后只加回 `SETUID` / `SETGID`（rootless BuildKit 的 `newuidmap`），`seccomp=unconfined`、`apparmor=unconfined`（rootless BuildKit 需要创建用户命名空间与挂载；放宽只作用于该容器），不设置 `no-new-privileges`（`newuidmap` 是 setuid 程序），`BUILDKITD_FLAGS=--oci-worker-no-process-sandbox`（容器本身是隔离边界），CPU / 内存 / 进程数上限，不自动重启。多租户部署下容器运行在 gVisor / Kata 中，放宽的系统调用只到达沙箱内核。**未实现**：临时磁盘上限（`disk_gib` 只用作解包产物的大小上限；Docker 需要 xfs + pquota 才能限制容器可写层）。

网络：每次构建一个独立网络 `og-<构建 ID>-net`（与实例相同的 /28，出站代理接入），构建容器使用固定地址（主机号 2），Node Agent 先把"构建 ID → 地址 → 租户出站规则"写入代理的策略文件，等待 6 秒让代理加载后才启动容器。规则 = 租户级规则 + 项目自用镜像所在项目的规则 + 租户启用的预设；**不含**平台为实例放行的端点（注册服务、凭据代换、对象存储），平台内部服务对构建不可达；私有地址段与云元数据地址的处理与实例相同。构建被拦截的连接目前只出现在代理日志中（不写入 `egress_blocks`），构建日志里表现为命令的网络错误。

凭据：推送令牌与基础镜像的拉取令牌只在 Node Agent 进程内存中，不进入任何容器；Node Agent 对日志中出现的这两个令牌做掩码。v1 不支持构建期私有源凭据（第 44 项）。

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
| `PUBLISH_FAILED` | 构建机推送到平台仓库失败：检查 `registry.host` 对构建机可达、仓库 token 签名证书一致 |
| `BUILDER_LOST` | 构建机离线或 Node Agent 重启；构建机恢复后重新发起构建 |
| 构建容器启动失败（rootless BuildKit 报 `newuidmap` 或 `unshare` 权限错误） | 宿主机需要允许非特权用户命名空间（`kernel.unprivileged_userns_clone=1`，Ubuntu 24.04 还需要 `kernel.apparmor_restrict_unprivileged_userns=0` 或为 BuildKit 加 AppArmor 配置） |

已验证：本机 Docker（runc，arm64）上的真实 rootless BuildKit 构建（`TestCustomImageBuildRealBuildKit`，`OPENGENT_TEST_BUILDKIT=1`）。gVisor / Kata 下的 rootless BuildKit 尚未在测试机上验证（见 `plan-custom-images.md` CI3 进度说明）。
