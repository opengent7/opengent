# OpenGent 实施设计：执行层与 Runtime

> 状态：进行中
> 最后核对：2026-10-25（基线提交 a9a48d58；按代码核对：第 1、3、4 节已实现，现状见 `docs/runtime/arch-provider.md`、`arch-k8s.md`、`arch-platform.md`；第 5 节已被 M4 的实现取代（D-065，`docs/runtime/ops-ssh-target.md`）；第 6 节的 Agent Package 分发（第 1–3 步）按 6.1 的设计实施中，平台开关默认仍使用 Runtime 镜像预装的 CLI）。此前 2026-10-17（基线提交 a606755；第 3 节补充 K1 的渲染实现与加固）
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

> 2026-10-25：第 1–3 步的 Agent Package 分发按 6.1 的设计实施（平台开关默认 `image`，即沿用 Runtime 镜像预装的 CLI），其余步骤已由 og-init 与 Runtime Agent 实现。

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

### 6.1 Agent Package 分发（PRD §9.3、§9.7，2026-10-25 设计）

目标是 Agent CLI 版本与 Runtime 镜像解耦，同时保留镜像预装的 CLI 作为回退。只针对内置 Agent（`kind=builtin`：Claude Code、Codex 等）；ACP Agent 仍按 M6 A2 的固定制品由 og-init 安装（`arch-platform.md`"经审核的 ACP Agent"）。待确认事项见 `用户待确认下.md` 第 243–252 项。

**开关。** 平台设置"Agent CLI 来源" `cli_source`：`image`（默认，沿用镜像预装的 CLI，Agent 目录只记录版本）或 `package`（实例启动、唤醒、重启时按解析出的版本挂载制品）。真实测试机验收通过前默认保持 `image`。另一个开关 `auto_fetch_on_publish`（默认关）：发布版本时如果还没有就绪的制品，自动拉取。两者都只有平台级，修改写审计。

**制品格式。** 每个 Agent × 版本 × 平台（`linux-x64`、`linux-arm64`）一个 tar.gz：

- `node_modules/<包名>/…`：主包、按 `os` / `cpu` / `libc`（glibc）匹配本平台的 `optionalDependencies`，以及 `dependencies`（扁平放置，同名不同版本时拉取失败，改用手动上传）。不执行任何安装脚本。
- `opengent-package.json`：`format`（1）、`agent`、`version`、`platform`、`entry`、来源包列表（名称、版本、integrity）。
- `opengent-entry`：指向入口的相对符号链接，入口权限 0755。入口取 Agent 定义 `source.entry` 模板（`{platform}` 替换为平台名；Claude Code 指向平台包中的原生二进制，因为它的 postinstall 不执行），没有模板时取主包 `bin` 中与 `executable` 同名的命令。
- 打包是确定的（固定修改时间、属主 0、按来源顺序），SHA-256 针对整个 tar.gz。对象存储键为 `platform/agent-artifacts/sha256/<hex>.tar.gz`（内容寻址，已存在时不重复上传）。
- 记录在 `agent_artifacts`：平台级资源，与 `agent_versions` 一样没有租户列、不启用 RLS，只有超级管理员能写。字段：平台、状态（`pending` / `fetching` / `ready` / `failed`）、来源（`fetch` / `upload`）、SHA-256、大小、入口、错误。版本接口在 `artifacts` 中返回它们。

**拉取制品。** 超级管理员调用 `POST /agents/{agent}/versions/{version}:fetch`（可选 `platforms`，默认两种；`force` 重新拉取已就绪的平台）。接口把这些平台置为 `pending`，并立即放入 River 任务 `agent_artifact_sweep`；另有每分钟一次的周期任务兜底。任务领取时加 30 分钟租约，失败重试 3 次后置为 `failed`。

- 拉取在控制面进程内完成，不需要 npm 或容器：按 `agents.npm_registry` 读取版本元数据（可以配置私有源或国内镜像，§9.3），下载每个 tarball 并校验 `dist.integrity`（sha512），边读边改写为制品 tar，不落地中间目录；计算 SHA-256 后上传对象存储。
- 只支持 npm 来源的内置 Agent（Claude Code、Codex、OpenCode）。Cursor 是安装脚本来源，离线环境同样不能拉取，两者都用手动上传：`PUT /agents/{agent}/versions/{version}/artifacts/{platform}`，`application/gzip`，上限 1 GiB。控制面检查格式后才保存：清单中的 Agent、版本、平台必须与路径一致，入口存在且是普通文件；不能有绝对路径、`..`、越出目录的链接、硬链接或设备文件。
- 拉黑的版本不能拉取或上传；对象存储未配置时返回 `UNAVAILABLE`。拉取、上传与开关修改写审计；任务结束时写一条系统审计（成功或失败）。

**版本解析。** 控制面在实例启动、唤醒、重启时解析，规则集中在 `domain`。前提是开关为 `package`，并且实例的 Runtime 版本在 `features` 中声明了 `agent-packages`（镜像带有新的包装脚本）；旧镜像一律使用镜像 CLI。对每个有包装脚本的内置 Agent（目前是 Claude Code 与 Codex）：

1. 租户固定的版本（`tenant_agents.pinned_version_id`；`package` 模式下内置 Agent 也可以固定）。固定的版本被拉黑后，退回下一步的通道推荐版本（§9.5"拉黑后强制升级到推荐版本"）。
2. 否则取租户默认通道（`tenant_agents.channel`，默认 `stable`，可选 `beta`）上最新发布的版本。
3. 成员为自己的实例选择版本（§9.5"策略允许时"）本轮不做。
4. 兼容性：版本的 `compatible_runtime` 与 Runtime 的 `agent_constraints[<agent>]` 都必须满足（semver 约束，忽略 `rt-` 前缀；空表示不限制；无法解析的约束视为不满足）。
5. 版本必须有本实例平台的 `ready` 制品。

任一条件不满足时，该 Agent 使用镜像 CLI，并发出 `instance.warning`（`code=agent_package_unavailable`，`reason` 为 `no_version` / `incompatible` / `not_fetched`；节点没有挂载时由 Runtime Agent 报告缺失，为 `not_installed`）。

**下发与安装。**

- **Docker（节点缓存）：** `EnsureInstance` 增加 `agent_packages`，每项包括 Agent、版本、各平台的 SHA-256、大小和预签名 GET 地址（有效期为 `objectstore.presign_ttl`）。Node Agent 在 `<state-dir>/agent-packages/<sha256>/` 维护只读缓存，步骤是：经宿主机网络下载（不经实例的出站代理）→ 校验 SHA-256 → 安全解压到临时目录 → 校验清单 → 原子改名。同一个 SHA-256 并发时只下载一次。Ensure 最多等 3 分钟；超时后下载在后台继续，本次不挂载，下次启动生效。制品以只读 bind 挂载到 `/opt/opengent/agents/{agent}/{version}`。挂载列表计入容器规格摘要，版本变化时在下次启动重建容器（卷保留）。缓存每小时检查一次，删除没有容器引用且 7 天未使用的目录。
- **SSH 节点：** 共用同一个缓存（默认 `<data-dir>/runtimes/.agent-packages`，与 rootfs 同为 SELinux `bin_t`），以 systemd `BindReadOnlyPaths=` 挂进实例，挂载点预先在 rootfs 中创建。
- **K8s / 沙箱平台：** 节点缓存（hostPath / 共享 PVC，PRD §8.3 为 P1）与每实例下载本轮不做。驱动声明不支持，这些实例使用镜像 CLI，只记日志。
- **Runtime Agent：** `ConfigRequest` 增加 `agent_packages`（Agent、版本）。Runtime Agent 检查 `/opt/opengent/agents/{agent}/{version}/opengent-package.json` 与期望一致、入口可执行后，在 T3 进程环境中设置 `OPENGENT_AGENT_HOME_<KEY>`（如 `OPENGENT_AGENT_HOME_CLAUDE_CODE`）。检查结果在配置响应与 `GET /v1/status` 的 `agent_packages` 中报告（`ready` / `missing`）；`missing` 时控制面发出 `reason=not_installed` 的警告。
- **包装脚本：** `/opt/opengent/bin/claude`、`codex` 在 `OPENGENT_AGENT_HOME_<KEY>/opengent-entry` 可执行时执行它，否则执行镜像中的 CLI。拦截订阅登录不变（R8）。PATH 不变：og-init 已经让 `/opt/opengent/bin` 排在最前。

**失败行为。** 没有版本、不兼容、未拉取、下载或校验失败、超时、目标不支持，都不阻止启动：该 Agent 使用镜像 CLI 并告警（目标不支持时只记日志）。镜像中也没有这个 CLI 时，T3 中该 Provider 不可用，与现在相同。

**快照与出站。** 制品只读挂载在 `/opt/opengent/agents`，不在持久卷中，快照自然不包含它；重建或恢复后按当时解析的版本重新挂载。下载由 Node Agent 在宿主机侧完成，不经实例出站代理，也不需要实例的出站规则。预签名地址只经节点 mTLS 隧道发给承载该实例的节点，单对象、短时效。

**后续。** 成员选择版本、租户级开关、K8s 与沙箱平台的制品、自动发现（§9.3）、`when-idle` 升级策略、对象存储中旧制品的回收。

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
