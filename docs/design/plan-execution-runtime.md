# OpenGent 实施设计：执行层与 Runtime

> 状态：进行中
> 最后核对：2026-10-11（基线提交：f40a16d）
> 关联代码：server/proto/、server/cmd/、server/internal/tunnel/

本文从需求设计文档 [prd-opengent.md](prd-opengent.md) 的早期版本拆出，已按当前 v1.18（含 M0 结论）核对，承载执行目标与实例 Runtime 的实现设计。需求与验收口径以 PRD 为准；文中出现的章节号（如 5.3.7、8.6）均指 PRD 章节。本文随实现推进修订，代码落地后，仍然有效的内容沉淀到 `docs/runtime/`。

## 1. Provider 接口（原 PRD §8.1）

```go
type Provider interface {
    EnsureInstance(ctx, spec InstanceSpec) (Status, error)   // 创建或调和到期望状态
    Start(ctx, id) error
    Stop(ctx, id, graceful time.Duration) error              // 休眠与停止共用，区别在控制面
    Delete(ctx, id, keepVolume bool) error
    Snapshot(ctx, id, dst ObjectRef) (SnapshotInfo, error)   // P0，见 5.3.7
    Restore(ctx, id, src ObjectRef) error                    // P0，见 5.3.7
    Status(ctx, id) (Status, error)
    Dial(ctx, id, port int) (net.Conn, error)                // 连到实例端口：自有目标经隧道，托管目标经平台 SDK/代理（见 8.8）
    Logs(ctx, id, opts LogOptions) (io.ReadCloser, error)    // Runtime 运行日志，不含会话正文
    Capacity(ctx) (Capacity, error)
    Capabilities(ctx) (Capabilities, error)                  // 能力声明：持久化方式、休眠语义、访问方式、隔离等级等
}
```

`Capabilities` 的关键字段：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `persistence` | `disk` / `snapshot` / `none` | 实例数据如何持久化 |
| `hibernate` | `pause` / `stop` | 休眠是原生暂停（恢复快）还是停止后冷启动 |
| `access` | `tunnel` / `platform` | 实例端口经隧道到达，还是经平台自身的访问机制 |
| `isolation` | `l1` / `l2` / `l3` / `provider-managed` | 隔离等级；托管平台由平台负责隔离 |
| `exec` / `port_preview` / `custom_image` | bool | 是否支持执行命令、端口预览、自定义镜像 |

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
| Namespace | 默认每个租户一个（`og-{tenant}`）；可选每项目一个（隔离更强） |
| StatefulSet（replicas 0/1） | 休眠 = 0，运行 = 1 |
| PVC | `home`（含 `/home/agent` 与 `/workspace`），大小来自实例规格，支持扩容（P1） |
| Service（ClusterIP，Headless） | 暴露 Runtime Agent 的 mTLS 转发端口，供 Operator / 隧道组件访问（不暴露 T3 端口） |
| Secret | Runtime Agent 引导令牌（不放模型密钥） |
| NetworkPolicy | 默认禁止实例之间互访；出站只允许访问出站代理与 DNS，其余由出站白名单控制（见 8.6.7） |
| ResourceQuota / LimitRange | 命名空间级兜底 |

Pod 设置 `dnsPolicy: None` 与 `dnsConfig.nameservers`，DNS 直接指向出站代理（8.6.7）。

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
