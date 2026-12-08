# OpenGent 实施设计：执行层与 Runtime

> 状态：进行中
> 最后核对：2026-10-25（基线提交 a9a48d58；按代码核对：第 1、3、4 节已实现，现状见 `docs/runtime/arch-provider.md`、`arch-k8s.md`、`arch-platform.md`；第 5 节已被 M4 的实现取代（D-065，`docs/runtime/ops-ssh-target.md`）；第 6 节的 Agent Package 分发按 6.1 已实施，平台开关默认仍使用 Runtime 镜像预装的 CLI；同日家用测试机上 amd64 的 Docker 与 SSH 节点真实验收通过，修复 #311；随后 arm64 的 Docker 与 SSH 节点也通过）。此前 2026-10-17（基线提交 a606755；第 3 节补充 K1 的渲染实现与加固）
> 关联代码：server/proto/、server/cmd/、server/internal/tunnel/、server/internal/lifecycle/

本文从需求设计文档 [prd-opengent.md](prd-opengent.md) 的早期版本拆出，已按当前 v1.18（含 M0 结论）核对，承载执行目标与实例 Runtime 的实现设计。需求与验收口径以 PRD 为准；文中出现的章节号（如 5.3.7、8.6）均指 PRD 章节。本文随实现推进修订，代码落地后，仍然有效的内容沉淀到 `docs/runtime/`。

## 1. Provider 接口（原 PRD §8.1）

Provider 是控制面接口：定义在使用方 `lifecycle` 包（AGENTS §3.2），共享类型在 `internal/provider`，由生命周期控制器调用（调度器与 Gateway 在 U3 起改为依据能力声明）。M2 第 1 步（任务 U1，已实现）把控制器直接经 `tunnel.NodeControl` 发送控制消息的路径收敛为下面的接口，Docker 路径行为不变（D-046）。

```go
type Provider interface {
    Ensure(ctx, provider.EnsureRequest) error                 // 创建或调和到期望状态（幂等）
    Stop(ctx, provider.StopRequest) error                     // 休眠与停止共用，区别在控制面；hibernate=pause 时映射平台暂停
    Delete(ctx, provider.DeleteRequest) error
    Dial(ctx, inst provider.Instance, port uint32) (net.Conn, error) // 节点隧道或实例主动隧道（见 8.8.3）
    Capabilities() provider.Capabilities                      // 能力声明，见下表
}
```

语义：`Ensure` / `Stop` / `Delete` 只下发这一次尝试（`AttemptID` 为 `<操作 ID>.<发送次数>`）并在受理后返回；执行结果按 `AttemptID` 异步回报到操作记录（节点经 NodeService 写入 `node_result`），控制器在等待阶段读取，控制面重启后操作仍能继续。返回错误表示目标暂时不可达，控制器按重试规则处理；同一个 `AttemptID` 可能被重复下发，实现必须幂等。API 型实现调用平台接口后经同一回报路径写入结果。控制器经 `Options.ProviderFor` 按实例选择实现，未设置时使用 `Options.Nodes` 包装的节点型实现。

随后的任务按需扩展接口：`Snapshot` / `Restore`（S3、S4，加密在实例内完成）、`Status`（对账）、`Renew`（单次运行有上限的平台，U7）、`Logs`、`Capacity`（无节点目标的并发限额，U5）。（2026-10-25 核对：`lifecycle.Provider` 仍只有上面五个方法。快照与恢复经 Runtime Agent 的 `/v1/snapshot`、`/v1/restore` 在实例内完成；续期是沙箱驱动的可选接口 `Renewer` / `SessionLimiter`；无节点目标的并发限额在调度中按目标配置计算；`Logs` 未做。见 `docs/runtime/arch-provider.md`。）

实现：

| 家族 | 包 | 目标 | 控制方式 | 实例访问 |
| --- | --- | --- | --- | --- |
| 节点型 | `provider/node` | Docker（现有 `provider/docker` 在节点侧执行）、SSH（M4）、K8s 模式 A | 经隧道向 Node Agent / Operator 下发期望状态并等待上报，即现有的控制消息与轮询 | 节点隧道 `OpenStream(node, instance, port)` |
| API 型 | `provider/k8s` | K8s 模式 B | 控制面以 `client.Client` 直接调和（与 Operator 共用调和代码） | 集群内隧道组件 |
| API 型 | `provider/sandbox/{opensandbox,e2b,daytona,vercel}`（Daytona、Vercel 为 M7-3 / M7-4，#244、#245） | 沙箱平台 | 控制面调用平台 API；平台差异（E2B 兼容实现之间的方言）只在驱动内处理 | 实例主动隧道 |

一致性测试 `provider/providertest`：同一张用例表对每个实现运行（创建 → 就绪 → `Dial` → 停止 → 启动后 `/home/agent` 与 `/workspace` 完整 → 快照 → 恢复 → 删除后无残留资源）；能力不支持的用例必须显式跳过并给出原因。

`Capabilities` 的关键字段：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `persistence` | `disk` / `pause` / `snapshot` | 数据如何跨停止保留：持久卷、平台暂停状态，或只靠 OpenGent 快照在启动时恢复 |
| `hibernate` | `pause` / `stop` | 休眠是原生暂停（恢复快）还是停止后冷启动 |
| `access` | `node-tunnel` / `instance-tunnel` | 实例端口经节点隧道还是实例主动隧道到达；平台公开端口不作为 P0 / P1 方式 |
| `egress` | `proxy` / `tunnel` / `platform` / `none` | 出站控制：节点上的出站代理 + NetworkPolicy / nftables；经实例隧道回到平台出站代理；规则下发到平台（P2）；无法限制（租户策略默认禁用） |
| `isolation` | `l1` / `l2` / `l3` / `provider-managed` | 隔离等级；沙箱平台为 `provider-managed`，另附 `isolation_tech`（如 `firecracker`） |
| `user_isolation` | bool | 能否以 root 启动 og-init 并切换到 `og-runtime` / `agent`；为 false 时模型 Key 只能以代换方式使用（D-057），禁止直接注入租户 / 项目级密钥 |
| `max_run` | 时长，0 = 不限 | 单次运行上限；非 0 时控制器周期调用 `Renew` |
| `nodes` | bool | 是否有节点概念；沙箱平台为 false，容量以平台账号并发限额表示 |
| `hosting` | `self-hosted` / `saas` | 托管方式；`saas` 受 PRD 8.8.4 约束 |
| `exec` / `port_preview` / `custom_image` | bool | 是否支持执行命令、端口预览、自定义镜像 |

实例主动隧道：实例创建时注入一次性引导令牌（与节点注册令牌同样的哈希存储与过期规则），Runtime Agent 换取只对本实例有效的 mTLS 证书（SAN 带实例 ID），主动连接 Tunnel Hub，以"单实例虚拟节点"注册；Hub 只允许该连接打开本实例的数据流，控制消息只接受本实例的生命周期事件与心跳。证书续期、吊销与节点证书相同；实例删除时吊销。已实现（M2 U3），细节见 `docs/runtime/arch-platform.md`"实例主动隧道"。

## 2. 实例内部布局（原 PRD §8.2）

| 路径 | 持久 | 内容 |
| --- | --- | --- |
| `/home/agent` | 是 | `HOME`：`.claude`、`.codex`、`.cursor` 等 CLI 配置与会话；用户安装的 npm/pip 包 |
| `/home/agent/.t3` | 是 | T3 home：`userdata/statev2.sqlite`（事件日志、投影、会话与配对记录，WAL 模式）、`environment-id`、签名密钥、Runtime 设置。快照前必须排空并停止服务（WAL 未合并） |
| `/workspace` | 是 | Workspace 根目录，每个 Workspace（T3 Project）一个子目录；T3 管理的 worktree 也放在此处 |
| `/opt/opengent/agents/{agent}/{version}` | 否（节点缓存） | Agent Package 安装目录 |
| `/opt/opengent/runtime/{version}` | 否（镜像内） | T3 Runtime（`t3` 命令，npm 包内为原生二进制）、Runtime Agent、`og-init` |
| `/opt/opengent/chrome/{version}` | 否（镜像内） | T3 固定版本的 chrome-headless-shell（预装，经 Runtime 设置或 T3 home 的 `tools/` 目录指向它，M0 后确认方式） |
| `/run/opengent/secrets` | 否（tmpfs） | 注入给 Agent 的密钥，`agent` 用户可读 |
| `/var/lib/opengent-runtime` | 否（tmpfs） | Runtime Agent 私有凭据（隧道证书、mTLS 密钥），仅 `og-runtime` 用户可读 |
| `/run/opengent/init.sock` | 否（tmpfs） | `og-init` 的本地套接字，属主 root、属组 `og-runtime`、权限 0660；只接受"签发配对凭据"与"吊销会话" |
| `/etc/resolv.conf` | 否（挂载） | 由 Node Agent / Operator 生成，`nameserver` 指向出站代理（不依赖 Docker 内置 DNS） |

进程与用户：

| 进程 | 用户 | 说明 |
| --- | --- | --- |
| `og-init`（tini 之后） | root，只保留 `CAP_SETUID` / `CAP_SETGID` | 以对应用户启动下面两个进程、转发信号；以 `agent` 身份执行 `t3 auth pairing create --scopes …` 与会话吊销（只经 `init.sock` 接受请求）。容器其余 capabilities 全部去掉，因此 root 也进不了 `agent` 的 0700 目录，`agent` 目录下的初始化都以 `agent` 身份执行 |
| Runtime Agent | `og-runtime`（UID 10002） | 监听容器网卡地址的转发端口（只接受 mTLS），把入站流量转到 `127.0.0.1:{runtime_port}`；管理 T3 Runtime 生命周期；不执行任何 `agent` 可控的文件 |
| T3 Runtime 及其拉起的 Agent CLI、终端、无头 Chrome | `agent`（UID 10001） | 成员的全部工作负载 |

端口：T3 Runtime 只监听 `127.0.0.1:3773`（默认端口，M0 已确认），启动参数 `t3 serve --host 127.0.0.1 --port 3773 --no-browser`，`T3CODE_HOME=/home/agent/.t3`。gVisor 下宿主侧无法访问沙箱内回环，因此入站一律经 Runtime Agent 的转发端口（例如 7443，mTLS）。密钥通过环境变量白名单传给 `agent` 进程（如 `runuser -w`），不出现在进程参数中。平台模式还必须跳过 T3 启动时的 Token / Pairing URL 签发与日志输出；T3 自身的 T3 Connect、Tailscale、配对链接展示等对外暴露功能在私有镜像中关闭。

## 3. Kubernetes 资源映射（原 PRD §8.3.2）

Operator 管理 CRD `AgentInstance`（`opengent.io/v1alpha1`），每个实例生成：

| K8s 资源 | 说明 |
| --- | --- |
| Namespace | 每个租户 + 项目一个：`og-<租户 ULID>-<项目 ULID>`（小写、去掉类型前缀，K8s 名称上限 63），完整的租户 / 项目 ID 写入标签（D-047） |
| StatefulSet（replicas 0/1） | 休眠 = 0，运行 = 1 |
| PVC | `home`（含 `/home/agent` 与 `/workspace`），大小来自实例规格，支持扩容（P1） |
| Service（ClusterIP，Headless） | 暴露 Runtime Agent 的 mTLS 转发端口，供 Operator / 隧道组件访问（不暴露 T3 端口） |
| Secret | Runtime Agent 引导令牌（不放模型密钥） |
| NetworkPolicy | 默认禁止实例之间互访；出站只允许访问出站代理与 DNS，其余由出站白名单控制（见 8.6.7） |
| ResourceQuota / LimitRange | 每个命名空间一份，由项目配额生成（控制面仍按租户、项目、成员三级校验配额，这里是集群侧兜底） |

Pod 设置 `dnsPolicy: None` 与 `dnsConfig.nameservers`，DNS 直接指向出站代理（8.6.7）。

渲染实现在 `server/internal/provider/k8s`（CRD 类型 `provider/k8s/api/v1alpha1`，CRD 清单 `provider/k8s/crd/`，由 `make gen` 生成）。资源名为 `ins-<实例 ULID>`（K8s 名称不允许下划线），引导 Secret、PVC 分别加 `-bootstrap`、`-home` 后缀；一个 PVC 以 `home`、`workspace` 两个子目录挂载到 `/home/agent` 与 `/workspace`。加固与 Docker 目标一致：`drop: [ALL]` 后只加 SETUID / SETGID、禁止提权、只读根文件系统、seccomp RuntimeDefault、`/tmp`、`/run`、`/var/lib/opengent-runtime`、`/run/opengent/secrets` 为内存卷、不挂载 ServiceAccount 令牌、`fsGroup` 为 agent。命名空间的 Pod Security 为 baseline（og-init 需要 SETUID / SETGID，不设 `runAsNonRoot`，见 D-050）。

调和由 `provider/k8s.Reconciler` 完成（Operator 与模式 B 共用）：实例操作把期望状态与尝试编号写入 `AgentInstance`，调和器以 server-side apply 应用上述资源并回写阶段（`Pending` / `Running` / `Stopped` / `Failed`）与已完成的尝试，Operator 据此回报结果（M2 K2，D-051；实现细节见 `docs/runtime/arch-platform.md`"实例（K8s / K3s）"）。

集群级组件（每个目标集群一套，部署在 `opengent-system` 命名空间）：

| 组件 | 模式 A：Operator | 模式 B：API 直连 |
| --- | --- | --- |
| 实例调和控制器 | 集群内 Operator（Deployment，选主） | 运行在平台控制面，经 K8s API 操作 |
| 隧道 | 由 Operator 承担 | 平台自动部署的隧道 Deployment，主动出站连接 Tunnel Hub |
| 出站代理 `opengent-egress` | DaemonSet，由 Operator 部署 | DaemonSet，由平台自动部署 |
| CRD `AgentInstance` | 由 Helm 安装 | 由平台在接入时安装 |

## 4. Docker 资源映射（原 PRD §8.4.2）

| Docker 资源 | 说明 |
| --- | --- |
| 网络 `og-int-{tenant}` | 内部网络（`--internal`，无外网路由），开启 `icc=false`；实例只接入这个网络 |
| 出站代理容器 `opengent-egress` | 每个节点一个，同时接入各租户内部网络与外网，固定内部地址（8.6.7） |
| resolv.conf | 每个实例挂载，`nameserver` 指向本租户内部网络中的出站代理地址 |
| 卷 `og-{instanceId}-home`、`og-{instanceId}-workspace` | 持久卷，分别挂载 `/home/agent` 与 `/workspace`（两个卷而不是一个卷的子路径：卷子路径需要 Docker 26+，PRD 要求支持 Docker 24） |
| 容器 `og-{instanceId}` | 带标签 `opengent.instance_id` 等，用于对账；不发布端口，Node Agent 经内部网络以 mTLS 访问 Runtime Agent 的转发端口；不对运行中的实例使用 `docker cp` |

## 5. SSH Host 实例实现（原 PRD §8.5.3）

> 2026-10-25：本节是初版设计，已被 M4 的实现取代（D-065）：实例以 systemd 单元运行在展平的 Runtime 镜像 rootfs 上，每实例两个 UID、独立的网络命名空间，与 Docker 目标共用 og-init 与 Runtime Agent，不再用 Runtime tarball 与共享主机网络。现状以 `docs/runtime/ops-ssh-target.md` 为准。

| 要素 | 实现 |
| --- | --- |
| 隔离身份 | 每实例一个 Linux 用户 `og-{shortId}`，无登录 shell，无 sudo |
| 目录 | `/var/lib/opengent/instances/{id}/{home,workspace}`，权限 `0700` |
| 进程 | systemd 模板单元 `opengent-instance@{id}.service`，以实例用户运行 T3 Runtime；Runtime Agent 的职责由主机上的 `opengent-node`（系统用户）代为承担，平台凭据不落入实例用户可读的位置 |
| 无头 Chrome | 需执行一次 `t3 browser setup`（AppArmor 配置与依赖库），由 Node Agent 安装时完成 |
| 资源限制 | systemd cgroup：`CPUQuota`、`MemoryMax`、`TasksMax`、`IOWeight` |
| 磁盘配额 | XFS 项目配额或 ext4 用户配额（可用时）；否则统计 + 告警 |
| 文件系统隔离 | systemd 沙箱选项：`ProtectSystem=strict`、`ProtectHome=tmpfs`、`PrivateTmp`、`NoNewPrivileges`、`ReadWritePaths=` 实例目录 |
| 网络 | 共享主机网络；端口通过 Runtime Agent 分配，避免冲突；出站白名单由 Node Agent 下发 nftables 规则 + 出站代理实现（P1，见 8.6.7） |
| 运行时分发 | Runtime 以 tarball 下发到 `/opt/opengent/runtime/{version}`，符号链接切换版本 |

## 6. 实例内安装流程（原 PRD §9.7）

> 2026-10-25：第 1–3 步的 Agent Package 分发已按 6.1 实施（实现方式与下面的初版步骤有差别，见 6.1；平台开关默认 `image`，即沿用 Runtime 镜像预装的 CLI），其余步骤已由 og-init 与 Runtime Agent 实现。

0. `og-init` 以 `agent` 身份创建 `/home/agent/.t3` 等目录（容器无 `CAP_DAC_OVERRIDE`，root 不能代为创建），再以各自用户启动 Runtime Agent。
1. 实例启动，Runtime Agent 从控制面获取期望的 Agent 列表与版本。
2. 检查节点缓存，缺失时通过隧道从对象存储下载（预签名 URL 或隧道流式），校验 SHA-256。
3. 安装到 `/opt/opengent/agents/{agent}/{version}`，在 `/opt/opengent/bin` 生成包装脚本，并通过 `/etc/profile.d/opengent.sh` 把该目录加入非交互登录 shell 的 `PATH`。
4. 写入 T3 Runtime 的环境级设置文件 `~/.t3/userdata/settings.json`（M0 已确认格式）：`providerInstances.<driver>`（`codex`、`claudeAgent` 等）下写入 `config.binaryPath`（`/opt/opengent/bin/…`）、`config.customModels`（模型供应商提供的模型列表）与环境变量引用；未安装的 Provider 设为禁用。以 `agent` 身份写入，T3 启动后读取。
5. 生成密钥文件与环境变量（见 6.5）。
6. 同步 Skill、MCP 与 Agent 插件（9.8）：按实例启用的条目下载 Skill 并校验 SHA-256，写入各 Agent 的 Skill 目录；按各 Agent 的格式写入 MCP 托管配置段，密钥只以环境变量引用；下载实例选中的 Agent 插件并校验 SHA-256，安装为该 Agent 的平台托管本地插件源并启用（首批支持 Claude Code 与 Codex）。
7. 平台模式检查：确认包装脚本拦截订阅登录子命令，清理残留的订阅凭据文件（6.5）。
8. 启动 T3 Runtime。
9. 健康检查（环境描述符可访问、Provider 状态正常）通过后，上报 `Running` 与实际版本。

### 6.1 Agent Package 分发（PRD §9.3、§9.7）

> **状态更新（2026-12-08，D-131 Phase 3）**：本节所述的通道 B（`agent-packages` 节点只读挂载制品分发机制）已正式标记为**废弃（deprecated）**，由 **[D-131 方案](plan-runtime-provider-catalog.md)** 的 **通道 A（Runtime 镜像薄层预装）+ 通道 C（通用 `runtime_cli_overrides` / `~/.opengent/cli/<key>` 全目标覆盖安装器，支持 Docker、SSH、Kubernetes 与全部沙箱平台）** 取代。既有 OpenAPI 端点（`/platform/agent-package-settings`、`/agent-package-policy`、`/instances/{instance}/agent-versions`、制品拉取与上传）保留兼容并标记 `deprecated: true`，不再扩展新目标或新 Agent。

> 2026-10-25：已实施（#300 数据模型、拉取与上传；#304 平台开关、版本解析与 Docker 节点缓存；#305 SSH 节点；第 243–266 项的管理员开关见下表）。现状以 `docs/runtime/arch-platform.md`"Agent 制品"为准，运维见 `ops-deploy-compose.md`、`ops-ssh-target.md`，操作见 `guide-admin-platform.md`"Agent 目录"与 `guide-admin-tenant.md`"Agent 版本"。待确认事项为 `用户待确认下.md` 第 243–252 项。

与上面第 1–3 步的差别：期望的 Agent 与版本由控制面在 Ensure 与配置时解析，节点（不是 Runtime Agent）下载并只读挂载制品，Runtime Agent 只核对清单并通过 `OPENGENT_AGENT_HOME_<KEY>` 告诉包装脚本；不新增 `/etc/profile.d` 的 PATH 设置（og-init 已让 `/opt/opengent/bin` 排在最前）。平台开关"Agent CLI 来源"默认 `image`，即仍使用 Runtime 镜像预装的 CLI。

**管理员开关（2026-10-25 确认第 243–266 项，默认值保持已确认的行为）：**

| 项 | 开关 | 默认 | 另一种做法 |
| --- | --- | --- | --- |
| 243 | 平台 `allow_tenant_override` + 租户策略 `cli_source`（inherit / image / package） | 关 / inherit：只有平台开关 | 平台允许时租户覆盖 Agent CLI 来源 |
| 248 | 平台 `start_wait`（bounded / always / never）与 `start_wait_seconds`，经 Ensure 下发 | bounded，180 秒 | 一直等到下载完成，或从不等待 |
| 249 | 租户策略 `member_version_choice`；`setInstanceAgentVersions`、`createInstance.agent_versions` | 关 | 成员为自己的实例选择已发布的版本（T3 客户端实例详情，t3code#63；界面数据 `getInstanceAgentVersions`） |
| 250 | 平台 `compatible_fallback` + 租户策略覆盖（inherit / enabled / disabled） | 关 | 不兼容时选用通道中兼容的最新发布版本 |
| 251 | 平台 `gc_unreferenced_objects`，River 任务 `agent_artifact_gc`（每 6 小时） | 关 | 删除不再被任何制品记录引用的对象（写入前登记、24 小时宽限，写审计） |
| 252 | 平台 `fetch_verified_only` | 关 | 只允许为已验证的版本拉取或上传制品 |
| 262 | 平台 `fail_on_noncompliant_image`，经 Ensure 下发 | 关 | SSH 节点上挂载点越出镜像 rootfs 时启动失败 |
| 263 | 部署配置 `agents.artifact_presign_ttl` | 0：沿用 `objectstore.presign_ttl` | 制品下载地址单独的有效期 |
| 264 | 部署配置 `agents.npm_tarball_hosts` | 空：不限制 | 只允许这些主机与 npm 源的主机（含重定向） |
| 266 | 节点配置 `OPENGENT_NODE_AGENT_PACKAGE_REVERIFY` / `--agent-package-reverify` | 关 | 复用缓存前按下载时记录的目录摘要重新校验，不一致时重新下载 |

**未做：**

- K8s 与沙箱目标的制品（PRD §8.3 把 K8s 节点缓存列为 P1；沙箱只能每实例下载，第 247 项）。
- 自动发现上游新版本（§9.3）、`when-idle` 升级策略。

**改默认值之前的真实验收**（测试机，Docker 与 SSH 节点各一次）：登记声明 `agent-packages` 的 Runtime 镜像并设为默认；开关改为 `package`；拉取 Claude Code 与 Codex 的制品；启动、休眠后唤醒、重启实例，确认 `claude --version` / `codex --version` 是制品的版本且 T3 中两个 Provider 可用；租户改通道或固定版本后重启，确认容器 / 单元按新版本挂载；对象存储不可达或制品未拉取时实例照常启动、使用镜像版本并出现 `agent_package_unavailable` 提示；arm64 与 amd64 节点各验证一次。

**验收结果（2026-10-25，家用测试机 Debian 12 amd64 + Docker 29.6；SSH 节点为同机 libvirt 中的 Rocky 9.8 虚拟机，SELinux enforcing）：** `scripts/e2e-m1a.sh` 起平台（`E2E_RUNTIME_FEATURES=agent-packages`、`E2E_OBJECTSTORE=1`，T3 制品 d026d67361），镜像预装 Claude Code 2.1.300、Codex 0.162.1；目录中发布 Claude Code 2.1.308（stable）/ 2.1.310（beta）与 Codex 0.163.0 / 0.164.0（stable），从 registry.npmjs.org 拉取全部 8 个制品（每个 135–170 MB）。确认事项第 269–276 项；arm64 节点的验收（同日，同样的平台配置与版本，Runtime 镜像为本地构建的 arm64 镜像）为第 277–282 项。

| 检查 | Docker 节点 | SSH 节点 |
| --- | --- | --- |
| 拉取制品 | 首次全部失败：`GuardTransport` 复制未设置 TLS 的 Transport 后在 ALPN 中带 h2 却不启用 HTTP/2（"malformed HTTP response"），#311 修复后全部就绪 | 同左（控制面共用） |
| 创建 / 休眠后唤醒 / 重启 | 通过：只读挂载 `/opt/opengent/agents/{agent}/{version}`，T3 进程环境带 `OPENGENT_AGENT_HOME_*`，`--version` 为制品版本（入口解析到制品目录），T3 的 Provider 状态为 ready 且版本相同；写入挂载目录被拒（只读） | 通过：单元带 `BindReadOnlyPaths=`，其余同左 |
| 订阅登录拦截 | `claude login` / `auth login` / `setup-token`、`codex login` 均被包装脚本拒绝 | `claude login`、`codex login` 被拒绝 |
| 改通道 / 固定版本 | 运行中不变，重启后改为 2.1.310 / 0.163.0（含 Codex 降级） | 同左 |
| 制品未拉取 | 照常启动，镜像 CLI，`reason=not_fetched`；没有发布版本的 Agent 每次启动也提示 `no_version`（第 271 项），之后改为静默使用镜像 CLI（只在租户固定了版本时提示） | — |
| 对象存储停止（连接被拒） | 照常启动，镜像 CLI，`reason=not_installed`；恢复后下次启动改用制品 | 同左 |
| 对象存储丢包（连接超时） | 启动多等约 2 分钟（TCP 连接超时，早于 3 分钟上限）后用镜像 CLI 与警告；下次启动正常（第 272 项）。之后节点下载加了连接（含 TLS）10 秒、响应头 30 秒的上限（可配置），丢包时约 10 秒后回退 | 未测（同一份代码） |
| 真实模型回合（凭据代换 `/p/`） | 成员 Web 中两个 Agent 各一回合，T3 拉起的进程是制品中的 CLI；另以 T3 的进程环境直接运行 `claude -p` / `codex exec`；账本有对应记录 | 同左 |
| 节点缓存 7 天回收 | 没有时钟钩子，把缓存目录与 `.used` 的时间改到 8 天前：下一次每小时回收删除未被引用的制品，保留被已停止容器引用的 | 同左（按实例记录的摘要保留） |
| IDE（code-server）终端 | 默认 `proxy_only` 的终端里 `claude --version` 是镜像版本，与 T3 不同（第 275 项）；之后 code-server 也带上 `OPENGENT_AGENT_HOME_*`，与 T3 一致 | 同左 |
| 没有对象存储时改为 `package` | 可以保存但不起作用、不提示（第 276 项）；之后保存时拒绝（`OBJECT_STORAGE_NOT_CONFIGURED`），已改的设置响应 `effective=false`，Admin Web 提示 | — |
| arm64（第 273、277–282 项） | 通过（Apple 芯片上 OrbStack 的 Debian 12 arm64 机器，Docker 29.9；平台在家用测试机上，节点经局域网接入）：8 个制品就绪，节点下载 `linux-arm64` 制品并只读挂载；创建、休眠后唤醒、重启后两个 CLI 都是制品版本；T3 中两个 Agent 各一回合（经 `/p/`），T3 拉起的是制品中的 CLI（Codex 为 `aarch64-unknown-linux-musl` 二进制），账本有记录；订阅登录被拒；改 beta / 固定 Codex 0.163.0 后重启生效；制品未拉取（`not_fetched`）、对象存储停止（`not_installed`）时用镜像 CLI，节点已缓存的制品照常挂载，恢复后下次启动改用制品。安装脚本把 OrbStack 机器识别为 lxc 而拒绝 Docker 模式，验收时跳过了这项检查（第 278 项） | 通过（另一台 OrbStack arm64 机器，systemd 252）：单元带 `BindReadOnlyPaths=` 挂载 `linux-arm64` 制品；唤醒、重启、改通道 / 固定版本、对象存储停止时回退与恢复、T3 中两个 Agent 的真实回合、订阅登录拦截同左 |

结论：amd64 与 arm64 的 Docker、SSH 节点都满足改默认值的条件；代码默认值暂不改（没有对象存储的部署不能使用制品），配置了对象存储的部署建议切到 `package`，见第 270 项。第 271、272、275、276 项已按默认做法实施（2026-10-25）。

**成员客户端的真实验收（2026-10-26，家用测试机 Debian 12 amd64 + Docker，`scripts/e2e-m1a.sh` 起平台：Docker 目标、`E2E_RUNTIME_FEATURES=agent-packages`、对象存储、部署开启模型网关，T3 制品 e7eca0defd；成员 Web 用 Playwright 从开发机经 SSH 转发访问）：** 三项都通过，没有发现缺陷。① Agent CLI 来源为 `package`、Claude Code 2.1.310 已发布但未拉取：成员连接实例后输入框上方出现“Claude Code 正在使用镜像自带的 CLI……Claude Code 2.1.310（平台还没有下载这个版本）”（t3code#62）。② 租户打开网关专用模式与 `model_gateway_restart_changes=warn`，实例在没有发布路由组时启动，之后发布第一个路由组：成员看到“重启实例以应用组织的模型变更”，点“重启实例”并确认后实例重启、客户端重连、提示消失，模型选择器出现路由组的模型。③ 拉取 Claude Code 2.1.308 / 2.1.310 与 Codex 0.163.0 / 0.164.0 的 `linux-x64` 制品，租户打开 `member_version_choice`：实例详情的“Agent 版本”列出“组织默认（2.1.308 / 0.164.0）”与可选版本，成员选择非默认的 Claude Code 2.1.310 与 Codex 0.163.0 后保存并在面板中重启（t3code#63）；重启后容器只读挂载这两个版本，以 T3 进程的环境运行 `claude --version` / `codex --version` 为 2.1.310 / 0.163.0，之前的退回镜像 CLI 提示消失。

## 7. 关键时序（原 PRD 附录 A）

### 7.1 创建实例（Docker 目标）

```mermaid
sequenceDiagram
  participant U as 用户前端
  participant GW as Gateway
  participant S as Control Plane
  participant N as opengent-node
  participant R as 实例(Runtime Agent + Runtime)

  U->>GW: POST /api/v1/instances
  GW->>S: 转发
  S->>S: 配额校验、调度、写 instances(Pending)、operations
  S-->>U: 202 + operation_id
  S->>N: EnsureInstance(spec) 经隧道
  N->>N: 拉镜像、建卷、建容器
  N->>R: 启动容器
  R->>S: GetDesiredConfig / FetchSecrets（经隧道）
  R->>R: 安装 Agent Package、写 Runtime 设置、启动 T3 Runtime
  R->>S: ReportReady(actual versions, environment id)
  S->>S: 状态 Running
  S-->>U: SSE 推送 instance.running
  U->>GW: POST /api/v1/instances/{id}:connect
  GW->>S: 转发
  S->>R: IssueRuntimeSession(scopes)（经隧道）
  R-->>S: 一次性配对凭据
  S-->>U: 配对凭据 + https://{id}.env.{domain}
  U->>GW: 向 {id}.env.{domain} 兑换 T3 会话（X-OpenGent-Authorization）
  GW->>N: OpenStream(instance, runtime_port)
  N->>R: mTLS 连接 Runtime Agent 转发端口，转入沙箱内 127.0.0.1:3773
  U->>GW: WSS {id}.env.{domain}（og_ticket + T3 会话凭据）
  GW->>N: OpenStream(instance, runtime_port)
```

### 7.2 访问休眠实例

```mermaid
sequenceDiagram
  participant U as 用户前端
  participant GW as Gateway
  participant S as Control Plane
  participant P as Provider(node/operator)

  U->>GW: WSS {id}.env.{domain}（OpenGent 线路重连）
  GW->>GW: 平台层鉴权、查询实例状态=Hibernated
  GW->>S: wake(id)（去重）
  GW-->>U: 503 INSTANCE_WAKING, Retry-After
  S->>P: Start(id)
  P-->>S: Running
  S-->>U: SSE instance.running
  U->>GW: 立即重连 WS（沿用已有 T3 会话凭据）
  GW->>P: OpenStream
  Note over U,P: T3 订阅机制补齐线程状态，界面回到上次的线程
```

### 7.3 空闲休眠

```mermaid
sequenceDiagram
  participant R as Runtime Agent
  participant S as Control Plane
  participant P as Provider

  loop 每 30 秒
    R->>S: ReportActivity(active_runs=0, terminals=0, browser_tabs=0, ...)
  end
  S->>S: 空闲时长 >= idle_timeout、WS 连接数为 0 且无 keep-awake
  S->>R: Drain
  R->>R: T3 Runtime 排空（拒绝新的 run，等待在途事件与 outbox 提交）
  R-->>S: Drained
  S->>P: Stop(id, graceful=60s)
  P->>R: SIGTERM
  R->>R: 停止 T3 Runtime（关闭 CLI、终端、无头 Chrome）
  P-->>S: Stopped（卷保留）
  S->>S: 状态 Hibernated
```
