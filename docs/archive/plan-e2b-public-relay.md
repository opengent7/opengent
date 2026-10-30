# 沙箱目标的公网中继（E2B 兼容回退）

> 状态：已完成（PR1–PR3 已实现，真实环境验收 2026-10-30 通过，运行时说明见 `docs/runtime/ops-sandbox-target.md`"公网中继"）
> 最后核对：2026-10-30（真实环境验收通过并移入 archive，结果见下文"真实环境验收"末尾与 ops-sandbox-target.md"公网中继真实环境验收"）。此前 2026-10-23（PR3 补充：`deploy/relay/`；PR3：目标级平台入口、控制面 relay_entry、Helm / Compose、Admin Web；同日 PR2：Gateway 连接器、relay sign 与在线续期；PR1：中继本体与协议）
> 关联代码：server/internal/tunnel/、server/internal/provider/sandbox/、server/internal/provider/instancetunnel/、server/internal/service/instance_tunnel.go、server/internal/gateway/credential.go、server/internal/app/gateway.go、server/internal/app/server.go、server/internal/pki/、server/internal/config/config.go、server/proto/tunnel/v1/、server/cmd/runtime-agent/main.go、server/proto/relay/v1/、server/internal/relay/、server/internal/tunnel/stream/、server/cmd/relay/、server/internal/config/relay.go、server/internal/relay/connector.go、server/internal/relay/listener.go、server/internal/app/relay_connector.go、server/cmd/server/relay.go

## 一、背景与目标

E2B 固定拒绝沙箱访问私有与本地地址段，放行规则也覆盖不了（D-062，`ops-sandbox-target.md`"E2B 协议"）。E2B 上的实例只能主动连接平台，因此平台的注册服务、Tunnel Hub 与凭据代换端点必须能从公网访问。产品负责人 2026-10-23 确认两点：

1. 接受"平台需要公网入口"，这是 E2B 目标的默认部署方式；
2. 另做**公网中继**，作为平台无法对公网开放时的兼容回退方案。

本文只覆盖第 2 点。它属于 PRD §17.1 M2 的 U7（E2B 兼容驱动，P1）的后续，前置的 U3（实例主动隧道）、U4（`egress=tunnel`）、U7（驱动通过一致性测试）、V2（凭据代换）、H2（Gateway 多副本）都已完成。

目标：

- 中继部署在一台小型公网主机上（或使用托管的 TCP 透传服务）。**平台只向外连接中继**，不需要任何入站暴露。
- 中继只透传 TCP，不终止平台 TLS，看不到明文，也不持有平台的任何密钥。注册令牌、实例证书、模型凭据仍在沙箱与平台之间端到端传输。
- 实例侧（Runtime Agent、og-init、Runtime 镜像）**不改代码**，只是环境变量里的地址换成中继地址。
- 按执行目标选择：同一个平台上，可以有的沙箱目标直连公网入口，有的经中继。

不做：

- 节点型目标（Docker / SSH / K8s）经中继接入。节点本来就能主动连平台，只有"平台在内网、节点在公网"时才需要中继，见第十节待确认事项。
- 用 SNI 区分服务、只开一个端口（见第三节）。
- 中继作为通用的内网穿透工具。它只转发三个固定服务。

## 二、沙箱需要访问什么

现状（`service.InstanceTunnelService.BootstrapEnv`、`cmd/runtime-agent/main.go`）：沙箱上的实例启动时从环境变量得到下面这些值，并**直接拨号**这三个地址（`OPENGENT_EGRESS_PROXY` 为空）。

| 服务 | 环境变量 | 平台侧上游 | 协议与认证 | 连接形态 |
| --- | --- | --- | --- | --- |
| 注册服务 | `OPENGENT_TUNNEL_ENROLL` | 控制面 `tunnel.enroll_listen_addr`（8443） | gRPC over TLS 1.3。实例用 `OPENGENT_TUNNEL_CA_FINGERPRINT` 固定平台 CA（`tunnel.PinnedTLSConfig`），按 `tunnel.server_name` 校验服务端证书；一次性 `ogi_` 引导令牌 + CSR 换实例证书，私钥不离开实例 | 短连接：首次启动时；恢复后重建容器、需要补发令牌时也会再连 |
| Tunnel Hub | `OPENGENT_TUNNEL_HUB` | Gateway `tunnel.hub_listen_addr`（8444） | gRPC over mTLS（实例证书，URI SAN `opengent://instance/<ID>`）：`Connect` 控制流、`OpenData` 数据流（平台访问 Runtime Agent 7443 / 7444，也就是全部 T3 流量）、`Egress`（实例的全部出站，D-061，包括对象存储上的快照、npm / git 等）、`RenewCertificate` | 每个实例一条长连接，HTTP/2 在其中多路复用 |
| 凭据代换 | `OPENGENT_CREDENTIAL_ENDPOINT` | Gateway `tunnel.credential_listen_addr`（8446） | HTTPS + mTLS（实例证书）：`/p/`、`/m/`，支持 SSE 与 WebSocket（D-057、D-059、D-077） | 按模型请求建立，客户端有连接池 |

结论：

- 只需要这三个 TCP 端口。出站没有单独的端点，它在 Hub 连接内经 `TunnelService.Egress` 交给 Gateway，由 Gateway 自己连目标。对象存储同理。
- 三个服务的 TLS 服务名都是同一个 `tunnel.server_name`，所以中继**只能按端口区分服务**，不能按 SNI 区分。三者的 ALPN 都可能是 `h2`，也无法用 ALPN 区分。
- 平台对 E2B 的调用（E2B API、经沙箱流量入口访问 envd）都是平台向外的连接，与中继无关。平台仍需要能访问公网上的 E2B。
- Gateway 与注册服务都不按来源地址做鉴权或限流：Hub 与代换端点只从证书取身份（`tunnel.peerIdentity`、`CredentialProxy` 按实例 ID 限流），注册服务只认令牌。所以经中继之后来源地址变成 Gateway 自己，不影响任何判定。

## 三、方案概览

```text
E2B 沙箱 ──TCP（内含实例↔平台的 TLS）──► 中继 :8443 / :8444 / :8446
                                          │  只看 ClientHello（SNI / ALPN），不终止 TLS
                                          │  按端口选服务，选一条连接器会话，发 Open
                                          ▼
                                 RelayService（中继上的 gRPC 服务，mTLS）
                                          ▲  Connect 控制流 + 每条转发一个 OpenData 流
                                          │  （由平台发起：Gateway 向外连接中继）
Gateway 副本 1..N（中继连接器）───────────┘
   ├─ hub        → 本进程 Hub 的 TLS 监听（内存 listener，TLS 照常由 Hub 终止）
   ├─ credential → 本进程代换端点的 TLS 监听（同上）
   └─ enroll     → 控制面注册服务（relay.enroll_upstream，例如 server:8443，TCP 透传）
```

- **中继** `opengent-relay`（新组件，`server/cmd/relay`，单个 Go 二进制）运行在公网主机上，监听三个公开端口和一个连接器端口。
- **连接器**运行在 Gateway 进程内，只在配置了 `relay.peers` 时启用。每个 Gateway 副本向每个中继建立 N 条（默认 2 条）mTLS gRPC 连接。中继收到沙箱的 TCP 连接后，挑一条连接器会话发 `Open`；连接器回连一条 `OpenData` 流，然后接到对应的上游。之后两端双向复制字节。
- 这与现有节点隧道是同一个模式（D-015：Hub 发 `OpenStream`，节点回连 `OpenData`），只是角色对调：中继相当于 Hub，连接器相当于节点，上游是固定的三个服务。

### 为什么连接器放在 Gateway 进程内

| 方案 | 优点 | 缺点 |
| --- | --- | --- |
| **A. Gateway 内置连接器（采用）** | 不新增平台侧部署；Gateway 已经持有平台 CA，可以就地签发连接器自己的平台组件证书，CA 私钥不扩散到新的 Pod；Hub 与代换端点在同一进程，可以用内存 listener 交给现有 TLS 服务，不用回环端口；副本数随 Gateway 伸缩，多副本时天然可用 | Gateway 多一项职责；注册服务在控制面，需要一个上游地址 |
| B. 独立的连接器 Deployment | Gateway 不变；可以单独伸缩 | 需要平台组件证书，要么把 CA 私钥挂进新 Pod，要么新增签发流程；多一个部署与一跳 |
| C. 使用 frp / rathole 等现成反向代理 | 成熟 | 认证是共享令牌，不能接入平台 CA 与固定指纹；没有 SNI 校验、服务白名单与平台指标；运维上多一个第三方组件 |

托管服务：任何"不终止 TLS、能把三个公网端口反向转发到平台"的服务（例如托管的 TCP 隧道）都可以代替 `opengent-relay`。目标侧的设置只是"公布给沙箱的一组地址"（第五节），不绑定中继的实现。文档只提供自有中继的部署方式。

### 为什么不用 SNI 分流

如果改成按 SNI 分流，三个服务都要换成独立的服务名（证书 SAN、实例环境变量、E2B 放行规则都要跟着改），还要处理旧 Runtime 的兼容。按端口分流不需要改实例侧任何东西，E2B 的出站规则本来也不区分端口。只开 443 一个端口可以以后再加（不同服务名 + 中继按 SNI 选服务），不在本方案范围内。

## 四、协议与认证

### 4.1 中继与连接器之间

新增 `server/proto/relay/v1/relay.proto`（buf 生成，与 `tunnel/v1` 同一套工具链）：

```proto
service RelayService {
  // 连接器发起的控制流：ConnectorHello / Drain / RenewResponse ↔ RelayHello / Open / RenewRequest（续期由中继请求）。
  rpc Connect(stream ConnectorMessage) returns (stream RelayMessage);
  // 每条转发一个数据流，第一帧只带 stream_id（与节点隧道的 OpenData 相同；连接器拒绝时带 error）；帧沿用 tunnel.v1.DataFrame。
  rpc OpenData(stream tunnel.v1.DataFrame) returns (stream tunnel.v1.DataFrame);
}
// Open{stream_id, service: SERVICE_ENROLL | SERVICE_HUB | SERVICE_CREDENTIAL, client_addr}
```

- **复用**：`tunnel` 包中把 gRPC 流适配为 `net.Conn` 的 `streamConn`（有界关闭、超时、32 KiB 分帧）、`pipe` 与退避（`backoff.go`）抽到 `internal/tunnel/stream`（只搬代码不改行为），Hub 与中继共用。多路复用继续用 HTTP/2，不引入 yamux（D-015）。
- **服务是枚举，不是地址**：中继只能请求 `ENROLL` / `HUB` / `CREDENTIAL` 三者之一。上游地址只在 Gateway 配置里，中继无法让连接器连接任意地址，不会形成 SSRF。
- `client_addr`（沙箱的来源地址）只用于 Gateway 的日志与指标（`relay_client_addr`），不参与任何鉴权或限流，因为它是中继声明的、不可信的值。
- 并发与流控：连接器为每条会话声明 `max_streams`（默认 2048），超出时拒绝 `Open`，中继随即关闭沙箱连接。连接器的 gRPC 客户端调大窗口（流 1 MiB、连接 16 MiB），减轻 T3 交互与快照传输之间的队头阻塞；每个副本多条连接（`connections_per_peer`）进一步分散。
- 心跳：沿用节点隧道的 gRPC keepalive 参数（`tunnel/agent.go`：客户端 30 秒探测、10 秒超时，服务端最短 20 秒）。控制流断开后，连接器按退避重连（1 秒起，上限 30 秒，带抖动）。
- 排空：Gateway 收到退出信号时先发 `Drain`，中继不再给这条会话分配新连接，已有连接保持到 Gateway 退出。

### 4.2 双向认证与固定

| 方向 | 校验 |
| --- | --- |
| 连接器 → 中继（连接器是 TLS 客户端） | 中继证书必须同时满足三项：由平台 CA 签发；URI SAN 是 `opengent://relay/<名称>`，且名称等于配置；SPKI SHA-256 等于配置中固定的值（`relay.peers[].spki_sha256`）。TLS 1.3 |
| 中继 → 连接器 | 客户端证书由平台 CA 签发（中继只持有 CA **证书**，并固定其指纹），且 `pki.PlatformNameFromCertificate` 等于 `relay-connector`。证书由 Gateway 用 `IssuePlatformClient` 就地签发 |

中继证书（新增 `pki.SignRelay` / `RelayURI` / `RelayNameFromCertificate`）：

- **只有 URI SAN，没有 DNS / IP SAN**，ExtKeyUsage 只有 ServerAuth。实例、节点和 Gateway 副本校验平台服务端证书时都按 `tunnel.server_name` 做主机名校验，中继证书通不过。所以即使中继被攻破，它也冒充不了平台。
- 现有的服务端都只接受特定类型的客户端证书：Hub 只认节点 / 实例证书，NodeControlService 与 Runtime Agent 的写接口只认平台组件证书，代换端点只认实例证书或控制面证书。中继证书的 ExtKeyUsage 没有 ClientAuth，链校验阶段就会被拒绝。PR1 为每一处补上反向测试。
- 首次签发在线下完成。中继主机连不到平台，所以不能用注册令牌在线注册。流程是：中继上运行 `opengent-relay init --name hk-1`，生成私钥与 CSR，私钥不离开中继；管理员在控制面容器中运行 `opengent-server relay sign --name hk-1 < hk-1.csr`，命令输出证书和 SPKI 指纹；证书拷回中继，指纹写入 Gateway 配置。签发写审计（平台范围）。
- 续期：证书 90 天，剩余不到三分之一时，中继在已认证的控制流上发 `RenewRequest`（**用同一把私钥**的新 CSR）；Gateway 校验名称与 SPKI 后用 `SignRelay` 签发。私钥不变，所以固定的指纹不用改。换私钥或吊销中继时，要重新 `init` / `sign` 并更新指纹，旧中继随即被所有连接器拒绝。

### 4.3 沙箱与平台之间（不变）

- 注册：实例仍按 `OPENGENT_TUNNEL_CA_FINGERPRINT` 固定平台 CA，并校验 `server_name`。中继看不到令牌，也做不了中间人：它没有平台 CA 签发、带 `server_name` 的证书。
- Hub 与代换端点：实例仍用实例证书做 mTLS，TLS 由 Gateway 现有监听终止（经内存 listener 交入）。中继只看到 ClientHello 与密文记录。
- 实例环境变量、Runtime 镜像、`tunnel.server_name`、CA 指纹都不变，只是三个地址换成中继的地址。

## 五、配置

### 5.1 中继主机（`opengent-relay`）

```yaml
listen:
  enroll: ":8443"
  hub: ":8444"
  credential: ":8446"
  connector: ":7443"        # 只给平台连接器使用，可用防火墙限制为平台出口地址
  metrics: "127.0.0.1:9464" # Prometheus 与健康检查，不对公网开放
server_name: tunnel.example.com   # 期望的 SNI，必须等于平台的 tunnel.server_name
platform_ca_file: /etc/opengent-relay/platform-ca.pem
platform_ca_fingerprint: "…"      # 与安装命令中的指纹相同
cert_file: /var/lib/opengent-relay/relay.pem
key_file: /var/lib/opengent-relay/relay-key.pem
allow_cidrs: []            # 可选：只接受这些来源（例如沙箱平台公布的出口地址段）
limits:
  hello_timeout: 5s        # 读完 ClientHello 的上限
  max_hello_bytes: 16384   # ClientHello 检查阶段最多读取的字节数
  per_ip_rate: 50          # 每个来源 IP 每秒新建连接数（IPv6 按 /64 计）
  per_ip_burst: 200
  per_ip_concurrent: 2000
  max_concurrent: 20000
  open_timeout: 10s        # 等连接器回连 OpenData 的上限
  idle_timeout: 10m        # 转发中的连接两个方向都没有数据时关闭；0 为不限
  default_max_streams: 2048 # 连接器未声明 max_streams 时每条会话的上限
```

环境变量前缀为 `OPENGENT_RELAY_`，与其他组件一样通过 koanf 加载，启动时校验。E2B 等平台的沙箱可能共用少量出口地址，所以每个 IP 的限额默认偏宽；收紧时以指标为依据。

### 5.2 平台

Gateway（连接器）：

```yaml
relay:
  peers:
    - name: hk-1
      addr: relay.example.com:7443
      spki_sha256: "…"
  connections_per_peer: 2
  max_streams: 2048
  enroll_upstream: server:8443   # Helm：<release>-enroll:8443
```

控制面（公布给沙箱的地址）：

```yaml
tunnel:
  relay_entry:
    enroll_addr: relay.example.com:8443
    hub_addr: relay.example.com:8444
    credential_addr: relay.example.com:8446
```

`relay_entry` 只描述"沙箱从哪里进来"，与中继的实现无关，托管的 TCP 隧道也填在这里。三个地址要么都填，要么都不填；`credential_addr` 只在 `tunnel.credential_public_addr` 也启用时有意义。

### 5.3 执行目标

- `target_sandbox_configs` 增加 `platform_entry text NOT NULL DEFAULT 'direct' CHECK (platform_entry IN ('direct', 'relay'))`。OpenAPI 的沙箱配置增加同名字段，`make gen` 更新三种 SDK；Admin Web 的接入向导与机器详情增加"平台入口"选项，文案中英文同时提供。
- 只有部署配置了 `tunnel.relay_entry` 时才能选 `relay`，否则返回参数校验错误（`details.reason=relay_not_configured`）。修改目标时照常写审计。
- 实现：`InstallInfo` 的三个地址改为按目标解析（新增 `PlatformEntry(target)`，返回注册 / Hub / 代换地址）。`BootstrapEnv` 与驱动的出站放行都用它：`sandbox.Target` 增加 `PlatformAddrs`，`e2b.Driver.allowHosts` 与 OpenSandbox 的网络策略改为读目标的地址，不再读全局的 `Allow`。E2B 仍然同时放行主机名与创建时解析出的 IPv4。
- 生效时机：沙箱的环境变量与 E2B 的出站规则都在**创建时**确定；暂停后恢复，沿用原来的地址。修改 `platform_entry` 只影响之后新建的沙箱，已有实例要 `:rebuild` 才能换入口。E2B 没有独立数据卷，重建前要提醒成员。界面显示"N 个实例仍使用原入口"。所以迁移期间两种入口都要保持可用。
- 凭据校验时提示：`driver=e2b`、`platform_entry=direct`，且平台地址解析到私有或保留地址段时，校验结果给出警告 `platform_entry_private`，提示改用中继或开放公网入口。这只是提示，不阻止接入，因为 CubeSandbox 可以放行私有地址。

## 六、中继的行为、限制与防滥用

1. 只监听配置的三个服务端口和连接器端口。中继自己从不主动向外连接。
2. 接受连接后，在 `hello_timeout` 内只读取 ClientHello，不终止 TLS：用 `crypto/tls` 的 `GetConfigForClient` 回调在只读的记录连接上取得 `ClientHelloInfo` 后中止，再把已读字节原样回放给上游，不引入新依赖。要求：TLS 记录合法；SNI 等于 `server_name`；支持 TLS 1.3；注册与 Hub 端口的 ALPN 含 `h2`。任一不满足就直接关闭，不占用连接器的流。
3. 先做来源检查（`allow_cidrs`、每 IP 速率与并发、全局并发），超限直接关闭。
4. 没有可用的连接器会话时立即关闭。实例侧本来就有重连退避，不在中继排队。
5. 选会话：在没有排空的会话中选活跃流最少的一条（跨副本、跨连接）。Hub 连接是长连接，新加入的副本只承接之后的新连接；副本退出后，实例重连时会均匀分散到其余副本。Hub 会话归属仍由 Redis 归属表处理（D-053），跟沙箱从哪个副本进来无关。
6. 不做任何缓存或重试：连接中途断开，就同时关闭两端。

## 七、可观测性

- 中继（`/metrics`，只在 `listen.metrics` 上提供）：`opengent_relay_connector_sessions{peer}`、`opengent_relay_connections_total{service,result}`（`result` 取 `forwarded`、`sni_mismatch`、`bad_hello`、`rate_limited`、`cidr_denied`、`no_connector`、`open_timeout`、`rejected_by_connector`）、`opengent_relay_active_connections{service}`、`opengent_relay_bytes_total{service,direction}`、`opengent_relay_open_seconds`、`opengent_relay_cert_expiry_seconds`。`/healthz` 只在至少有一条连接器会话时返回 200，可以接主机监控。
- Gateway：`opengent_gateway_relay_sessions{peer}`、`opengent_gateway_relay_streams{service}`、`opengent_gateway_relay_open_total{service,result}`。连接器连续 5 分钟没有任何会话时记一条 `Error` 日志（需要人工处理）。
- 日志（`slog` JSON）：中继只记录连接元数据，包括来源地址、服务、字节数、时长、关闭原因（逐连接为 `Debug`，拒绝按原因聚合后每分钟一条 `Warn`），以及会话上下线（`Info`）。不记录任何负载字节。
- 平台管理界面上的中继状态页不在本方案内（见待确认事项）。先用指标与告警覆盖。

## 八、中继能看到什么、看不到什么

| 能看到 | 看不到 |
| --- | --- |
| 沙箱的公网出口地址、连接时间、时长、字节数、按端口区分的连接数（可以推断实例数量与活跃程度） | 注册令牌、CSR 之外的任何身份材料、实例证书私钥 |
| ClientHello：SNI（`server_name`）、ALPN、密码套件 | TLS 1.3 下服务端证书与之后的全部内容：T3 会话、提示词、文件、快照、出站目标域名（在 Hub 连接内） |
| 连接器会话：Gateway 的出口地址、副本数 | 模型供应商 Key（只在 Gateway 内存中代换，D-057 / D-059） |
| 自己的私钥、平台 CA **证书**（公开） | 平台 CA 私钥、`secrets.master_key`、数据库与 Redis 地址 |

中继被攻破的后果：可以丢弃或延迟流量（拒绝服务），可以做流量分析；可以用自己的身份向连接器请求三种上游，效果等同于一个公网客户端访问这三个端口，而这正是"平台直接开放公网入口"时本来就有的暴露面，仍然需要令牌或证书。它不能解密，也不能冒充平台。处置：停掉中继，在 Gateway 配置中删除该 peer（或更换指纹），重新 `init` / `sign`。

## 九、安全红线对照（AGENTS.md §3.6）

- 密钥只写不读、不进日志：中继不持有任何平台密钥。连接器证书在 Gateway 内存中签发，不落盘。配置中只有公开的 CA 证书与指纹。
- 凭据代换：真实 Key 仍只在 Gateway 的代换端点内存中使用，中继只转发密文。
- 不保存、不解析会话与文件明文：中继不终止 TLS，只解析 ClientHello，不记录负载。
- 出站：中继不主动向外连接；连接器只连接配置的中继地址与三个固定上游，中继发来的只是枚举。云元数据与私有地址的出站规则仍由 Gateway 的出站执行（D-061），不变。
- 审计：中继证书的签发与续期、目标 `platform_entry` 的修改都写审计。
- 不提交凭据：中继的私钥与证书在部署时生成；仓库只提交示例配置。

## 十、故障模式

| 故障 | 表现 | 处理 / 恢复 |
| --- | --- | --- |
| 中继宕机或主机失联 | 新实例注册不了，停在启动中，超过就绪上限后按启动失败处理；运行中的实例 Hub 会话断开（访问 T3 失败、出站与模型调用中断） | 实例侧按退避重连，中继恢复后自动恢复。高可用做法：两台中继放在同一 DNS 名下（多个 A 记录），每个 Gateway 副本连接所有中继；E2B 的放行规则包含创建时解析出的全部 IPv4 |
| 连接器与中继之间断开（平台出口故障） | 同上；中继报告 `no_connector` | 连接器退避重连；连续 5 分钟没有会话时记 `Error` 日志并告警 |
| 单个 Gateway 副本退出 | 经它转发的连接断开 | 先 `Drain`；实例重连后落到其他副本，Hub 归属表随之更新 |
| 中继证书过期，或指纹与配置不一致 | 连接器拒绝连接，效果等同中继宕机 | 剩余三分之一有效期时自动续期；`cert_expiry_seconds` 低于 14 天时告警；指纹不一致时连接器日志写明原因 |
| SNI 配置错误 | 所有连接都因 `sni_mismatch` 被拒 | 中继启动时检查配置是否完整；指标能直接看出原因 |
| 中继地址（IP）变更 | 已创建的 E2B 沙箱的放行规则仍是旧 IP，恢复后连不上 | 中继使用固定公网 IP；迁移期间新旧中继并行，直到旧沙箱都已重建 |
| 带宽不足 | T3 交互卡顿，快照与出站变慢 | 中继承载经它接入的沙箱的**全部**流量（T3、出站、快照、模型请求），按"并发实例数 × 峰值带宽"选机型；中继尽量靠近沙箱平台所在区域。平台自己的出口带宽通常是另一个瓶颈 |
| 遭受滥用（扫描、TLS 握手洪泛） | 中继 CPU 与连接数升高，Gateway 握手增多 | 先过滤 SNI 再转发，有每 IP 与全局限额，可选 `allow_cidrs`；连接器的 `max_streams` 保护 Gateway |

## 十一、组件位置与部署

- `server/cmd/relay`：子命令 `serve`、`init`。`server/internal/relay`：中继服务端（监听、ClientHello 检查、限额、会话选择）与连接器客户端。`server/internal/app/relay.go` 负责组装，`server/internal/app/gateway.go` 接入连接器。`server/cmd/server` 增加 `relay sign` 子命令（需要平台 CA 私钥，只能在控制面容器内运行）。
- 镜像：`deploy/docker/Dockerfile` 增加 `relay` 目标，与其他组件一起发布到阿里云仓库（多架构）。
- 中继主机：
  - 提供 `deploy/relay/`：`docker-compose.yml`（单容器、host 网络或发布 4 个端口、数据卷保存私钥）和 systemd 单元（直接运行二进制）。
  - 中继不属于平台 Chart，它运行在平台集群之外。需要时可以用同一镜像部署到任意 K8s 集群。
- 平台：
  - Helm：`gateway.relay.*` 生成 Gateway 的 `relay` 配置；`tunnel.relayEntry.*` 下发给控制面。
  - Compose：`.env.example` 增加对应变量。连接器只需要出站，不新增任何对外端口。
- 文档：
  - 实施时把 E2B 一节的"平台地址必须是公网地址"改为"公网地址或经中继"，并增加"公网中继"小节（部署、签发、指纹、监控、排障），写在 `ops-sandbox-target.md`。
  - `arch-platform.md` 的通信路径补一行。
  - `ops-deploy-helm.md` / `ops-deploy-compose.md` 补配置项。
  - 本方案完成后删除。

## 十二、PR 拆分与验收

| PR | 内容 | 测试 |
| --- | --- | --- |
| **PR1 中继本体与协议**（`feat(relay): …`，**已实现**，见下方说明） | `proto/relay/v1` 与生成代码；`internal/tunnel/stream` 抽取（无行为变化）；`pki.SignRelay` 等；`internal/relay` 服务端；`cmd/relay serve / init`；配置与校验；`relay` 镜像目标；D-080 定稿 | 单元：ClientHello 检查（合法 TLS 1.3 放行且回放字节无损；SNI 不符、非 TLS、超时、缺 `h2` 时拒绝）；每 IP 与全局限额、`allow_cidrs`；会话选择与排空；`Open` 超时。反向：中继证书过不了 `server_name` 主机名校验，被 Hub `peerIdentity`、`PlatformNameFromCertificate`、`InstanceIDFromCertificate`、代换端点拒绝；没有 ClientAuth 时 mTLS 握手失败 |
| **PR2 Gateway 连接器与签发**（`feat(gateway): …`，**已实现**，见下方说明） | 连接器（多 peer、多连接、退避、keepalive、`Drain`、`max_streams`）；内存 listener 接入 Hub 与代换端点；`enroll_upstream` 透传；`opengent-server relay sign` 与审计；在线续期；Gateway 指标 | 进程内端到端（`server/test`，`integration` 标签）：真实 Hub + EnrollmentServer + 代换端点 + 中继 + 连接器，以实例主动隧道客户端经中继完成注册、`Connect`、平台 `OpenStream` 到实例端口、`Egress`、代换请求（含 SSE）；中继重启后自动恢复；两个连接器副本的负载分布与单副本退出；指纹不符、名称不符、非 `relay-connector` 客户端都被拒绝；中继无法请求枚举以外的上游；抓取中继两侧字节，断言没有出现测试用的令牌与正文标记 |
| **PR3 目标级入口、部署与文档**（`feat(server): …` + `feat(admin-web): …`，**已实现**，见下方说明） | 迁移 `platform_entry`（含 down）与 sqlc；OpenAPI 字段与 `make gen`；`PlatformEntry` 解析、`BootstrapEnv` 与驱动放行按目标；`platform_entry_private` 警告；Admin Web 选项与 i18n；`deploy/relay/`、Helm 与 Compose 配置；上述运行时文档 | 集成：创建与修改带 `platform_entry` 的目标（未配置中继时拒绝、成员 403、跨租户 404、RLS）；`BootstrapEnv` 与 E2B `createRequest` 的放行使用中继地址；已有实例不受修改影响。Playwright：向导选择平台入口 |
| **验收（随 PR3 或单独的小 PR，只改测试脚本）** | `TestE2BConformance` 增加 `OPENGENT_TEST_E2B_RELAY_*`（经中继公布平台）；`scripts/e2e-m1a.sh` 的 E2B 场景支持中继 | 见下文 |

PR1 实现说明（2026-10-23）：

- 协议 `server/proto/relay/v1/relay.proto`；`internal/tunnel/stream` 抽出 `Conn` / `Pipe` / `Backoff`（`tunnel.Backoff` 保留为别名）；`pki.SignRelay`、`RelayURI`、`RelayNameFromCertificate`、`SPKIFingerprint`、`RelayConnectorName`；`internal/relay`（ClientHello 检查、来源限额、会话选择与排空、`Open` 超时、空闲超时、续期、指标与 `/healthz`）；`internal/app/relay.go`；`cmd/relay serve / init / version`；`config.LoadRelay`（前缀 `OPENGENT_RELAY_`）；镜像目标 `relay`（CI 一并发布）。运行方式写在 `ops-sandbox-target.md`"公网中继"。
- 测试：`internal/relay` 的进程内端到端测试用假连接器（`relay-connector` 证书、固定中继名称与 SPKI）与三个假上游（平台 CA 签发、带 `server_name` 的 TLS，Hub 与代换要求实例证书）验证：三个端口的透传与按端口路由，中继两侧字节完全一致且不含明文标记；SNI 不符、缺 `h2`、非 TLS、只连不发被拒且不占用连接器；错误证书（其他平台组件、其他 CA、实例证书、中继证书、无证书）连不上连接器端口；无连接器、`open_timeout`、连接器拒绝；排空与最少活跃会话选择、`max_streams`；每 IP 并发、`allow_cidrs`、空闲超时；续期（同一私钥、原地写回、拒绝换钥或换名）。反向测试：Hub（mTLS 与 `peerIdentity`）、NodeControlService（`platformPeer`）、代换端点、`PinnedTLSConfig` 都拒绝中继证书。
- 与上文的差异：限额改为数值（`per_ip_rate` + `per_ip_burst`），新增 `max_hello_bytes`、`idle_timeout`、`default_max_streams`；`max_streams` 已满时按 `no_connector` 处理。

PR2 实现说明（2026-10-23）：

- 连接器 `relay.Connector`（`internal/relay/connector.go`）：每个中继 `connections_per_peer` 条会话，每条会话一个独立的 gRPC 连接（keepalive 30 秒 / 10 秒，窗口 1 MiB / 16 MiB），断开后按 `stream.Backoff` 重连；`ConnectorHello` 声明 `max_streams` 与副本名（Pod 名）；退出时先 `Drain`，最多等 5 秒让已有数据流结束；连续 5 分钟没有会话记 `Error`。中继证书在 `VerifyConnection` 中校验链（平台 CA、ServerAuth）、名称与 SPKI；连接器证书由 Gateway 用平台 CA 就地签发（`relay-connector`，24 小时，只在内存中）。
- 转发：Hub 与代换端点经进程内 `relay.Listener` 交给现有服务（`app.ServeHub` / `ServeCredentials` 增加附加 listener 参数，同一个 gRPC / http 服务器同时服务两个 listener）。交付时用 `net.Pipe` 隔开：数据流适配器的读写超时是终结性的，而 `net/http` 会反复设置并清除读超时（例如中止后台读）。枚举以外的服务、未启用的服务（例如没有代换监听）在占用配额之前拒绝；`max_streams` 满时拒绝。注册透传到 `relay.enroll_upstream`（拨号上限 5 秒，小于中继的 `open_timeout`）。
- 签发与续期：`opengent-server relay sign`（`cmd/server/relay.go` → `app.SignRelay`）读取 CSR，签发后先写平台范围审计 `signRelayCertificate` 再输出证书，可选 `--ca-out` 输出平台 CA 证书，stderr 打印 SPKI 与 CA 指纹。在线续期由收到 `RenewRequest` 的连接器处理：CSR 公钥的 SPKI 必须等于配置、名称取配置，当前证书剩余不到一半有效期、同一中继 10 分钟内只签发一次，审计 `renewRelayCertificate` 写入失败时不交付证书。
- 配置 `relay.*`（`config.GatewayRelay`）：`peers`（环境变量 `OPENGENT_RELAY__PEERS=名称@host:port#指纹,…`）、`connections_per_peer`、`max_streams`、`enroll_upstream`（启用时必填）、`cert_ttl`、`replica`、`metrics_listen_addr`（Gateway 没有现成的 `/metrics`，连接器指标在单独的内部端口提供）。Helm `gateway.relay.*`、Compose `OPENGENT_RELAY__*`，默认不启用；`scripts/package-charts.sh` 检查启用时能渲染、缺指纹时失败。
- 测试（`internal/relay/connector_test.go`，进程内，不需要数据库）：真实中继 + 真实连接器 + 真实 Hub、`EnrollmentServer` 与 `CredentialProxy`，实例经中继完成注册、实例隧道（平台 `OpenStream` 到实例端口）与 SSE 模型请求，中继两侧字节中没有令牌、正文与真实 Key；连接器端口重启后自动重连；指纹或名称不符时握手失败且日志写明原因；续期（同一私钥、审计、拒绝换钥 / 未到期 / 过频 / 审计失败）；枚举以外的服务、未启用的服务、超出 `max_streams` 都回连 error 帧；退出时发 `Drain`。`relay sign` 的签发逻辑与 Gateway 配置解析有单元测试。
- 与上文的差异：端到端测试放在 `internal/relay`（不是 `server/test` 的 integration 测试），没有覆盖 `Egress`、两个副本的负载分布与单副本退出、中继进程重启；这些留到 PR3 之后的真实环境验收。

PR3 实现说明（2026-10-23）：

- 数据：迁移 `20261023160000_sandbox_platform_entry.sql`：`target_sandbox_configs.platform_entry`（`direct` 默认 / `relay`）；另加 `agent_instances.platform_entry`（可空），记录实例的沙箱创建时使用的入口。控制面配置 `tunnel.relay_entry.{enroll_addr,hub_addr,credential_addr}`（注册与 Hub 必须同时填写；启用了 `credential_public_addr` 时代换地址必填，未启用时不能填写），`service.InstallInfo.PlatformEntry(entry)` 返回三个地址。
- 地址选择：`BootstrapEnv` 在签发令牌的同一事务中确定入口——实例已记录时沿用，否则取目标当前的入口并记录（`ClaimInstancePlatformEntry`）；`ClearInstancePlacement`（重建、恢复归档）清空记录。这样暂停后恢复（E2B 冷启动时 og-init 会以新的环境变量重启）也不会拿到与出站规则不一致的地址。
- 与上文的差异：驱动不读 `sandbox.Target.PlatformAddrs`，而是从本次注入的环境变量取地址（`sandbox.PlatformAddrs(env, fallback)`），放行与实例实际拨号的地址必然一致；驱动的 `Allow` 只在环境中没有地址时作为回退。参数错误码：部署未配置中继时为 `INVALID_STATE`（`details.reason=relay_not_configured`），非沙箱目标为 `INVALID_ARGUMENT`。`deploy/relay/` 在后续小 PR 中补齐（见下）。
- 接口：`SandboxTargetInput.platform_entry`、`UpdateTargetRequest.platform_entry`、`SandboxTargetConfig.{platform_entry,relay_available,instances_on_other_entry}`、`SandboxDriverList.relay_available`、`SandboxCheck.warnings`（`platform_entry_private`：`e2b`、直连、平台地址是或解析为私有 / 回环 / 链路本地 / CGNAT / ULA 地址；只提示，改用中继后不再显示）。修改入口写审计 `updateTarget`。
- Admin Web：接入向导与机器详情的"平台入口"选项（部署没有中继时不可选并说明），保存前提示只影响新建沙箱，显示仍使用原入口的实例数，凭据校验结果显示提示。
- 测试：domain（取值与非公网地址判断）、service（入口解析、提示、显示过滤）、驱动（E2B `allowOut` 与 OpenSandbox 网络策略使用注入的中继地址）、config；集成 `TestSandboxPlatformEntry`（未配置中继时创建 / 修改被拒、配置后租户管理员修改并写审计、成员 403、跨租户 404、非沙箱目标 400、私有地址提示）与 `TestSandboxPlatformEntryLifecycle`（修改入口后新实例拿到中继地址、已有实例暂停恢复仍为直连、清除放置清空记录）；Vitest 覆盖平台入口控件与提示。Playwright 与 `TestE2BConformance` 的中继变量留给验收。
- 中继主机部署（PR3 补充，`chore(deploy): …`）：`deploy/relay/docker-compose.yml`（发布 4 个服务 / 连接器端口，指标只发布到主机回环；`./data` 保存私钥与证书；只读根文件系统、`cap_drop: ALL`、资源与 `nofile` 限制）、`opengent-relay.service`（systemd，静态二进制，加固选项）与共用的 `relay.env.example`。distroless 镜像没有 shell 与 curl，因此中继新增子命令 `opengent-relay health [--addr]` 供容器健康检查请求本机 `/healthz`。操作步骤写在 ops-sandbox-target.md"中继主机部署"。

真实环境验收（需要 E2B 环境时进行）：

- 平台部署在测试机上（私有地址，不做任何入站映射）；中继部署在公网主机上；沙箱平台用 **E2B 云**（E2B Embed 不拒绝私有地址，不能证明中继的必要性）。
- 依次检查：
  - 模板构建与创建；经中继注册与建立隧道；成员 Web 打开 T3 并完成一轮 Agent 对话（模型经代换端点）；
  - 出站检查（`ogctl` 的 npm / git / PyPI，以及被拒绝的地址）；
  - 暂停与恢复后数据完整；
  - 重启中继、杀掉一个 Gateway 副本后实例都能自动恢复；
  - 在中继上抓包，确认只有 TLS 记录。
- 还要确认实例在 E2B 上没有访问三个端点之外的平台地址：E2B 拒绝的连接会表现为启动或功能失败。
- **需要产品负责人提供**：
  - 一台公网主机：固定公网 IPv4，开放 TCP 8443 / 8444 / 8446 / 7443；1 vCPU / 1 GiB 起，带宽按预期并发确定；可选一个域名；
  - 一个 E2B 云账号的 API Key（测试额度即可）。
  - 测试机按 CLAUDE.md 的时段规则选择。

验收结果（2026-10-30）：通过，记录见 `docs/runtime/ops-sandbox-target.md`"公网中继真实环境验收"。与上文清单的差异：PyPI 未测（Runtime 镜像没有 pip）；Gateway 只有一个副本，"杀掉一个副本"改为重启 Gateway；抓包按明文标记检查。

## 十三、待确认

产品层面的事项记在 `用户待确认下.md`：

- 谁可以为目标选择中继——已确认（第 34 / 53 项），2026-10-24 改为平台开关 `platform_entry_chooser`（默认租户管理员，另有只限超级管理员、按套餐），见 `ops-sandbox-target.md`"平台的中继设置"；
- 由谁运营中继；
- 节点型目标是否也支持中继；
- 是否需要在管理界面显示中继状态——已确认（第 36 项）先只用指标与告警；会话状态只在 Gateway 内存中，控制面没有可读的状态，界面状态卡片仍未做。

2026-10-24 另改为开关的已确认事项：中继证书在线续期 `cert_renewal`（默认自动，可要求超级管理员批准，第 49 项）；修改入口后已有实例 `platform_entry_migration`（默认重建前沿用，可下一次唤醒时自动重建，第 54 项）。

技术取舍见 D-080（草稿）。评审通过后改为"有效"。
