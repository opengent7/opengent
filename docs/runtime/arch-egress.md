# 出站代理 opengent-egress

> 状态：有效
> 最后核对：2026-10-21（M6 A2：Agent 制品预设 agent_packages）
> 关联代码：server/internal/egress/、server/internal/service/egress.go、server/internal/domain/egress.go（预设）、server/internal/nodeagent/egress.go、server/internal/provider/docker/、server/internal/app/egress.go、server/internal/app/egress_k8s.go、server/internal/operator/egress.go、server/internal/operator/egressblocks.go、server/internal/provider/k8s/render.go、server/internal/egress/tunnel.go、server/internal/runtimeagent/egress.go、server/internal/tunnel/hub.go（`Egress`）、server/cmd/egress/、deploy/docker/Dockerfile（target `egress`）、deploy/helm/opengent-operator/templates/egress.yaml

需求来源为 PRD §8.6.7；设计决策见 D-027（代理）、D-031（Docker 接入）、D-041 / D-042（路由隔离与故障保护）。

## Docker 节点上的接入（D-031、D-041、D-042）

默认路由模式要求 Docker Engine 28+（协商 API ≥ 1.48）。代理的 `opengent-egress-out` endpoint 设置 `GwPriority=1`，实例网络 endpoint 为 0，防止连接多个路由网络后默认网关变为实例网桥。低版本在 Node Agent 安装宿主机防火墙之前即被拒绝（不留下 nftables 表）；显式 `--host-firewall=off` 的 internal 模式不依赖此能力，但不能生成宿主机直接 IP 拦截记录，已有路由网络也不能直接切换为该模式。off 模式启动时若没有路由实例网络，会删除之前 nftables 模式或应急保护留下的 `inet opengent` 表：表中对整个地址池的默认拒绝会挡住 internal 网络中实例与出站代理的通信（DNS 与 CONNECT 均超时）；没有 `nft` 时只记录警告。

- 每个实例一个隔离网络 `og-{实例}-net`（IPv4 /28，网关 `.1`），网络里只有实例与出站代理（固定为 `.14`），实例之间互不可达；删除实例时删除其网络。默认的 `nftables` 模式使用带宿主机默认路由的 bridge，使绕过代理的公网直连真实到达宿主机默认拒绝规则并留下目标 IP / 端口记录；新路由网络显式关闭地址伪装（`enable_ip_masquerade=false`），网络创建参数与实例 sysctl 都显式禁用 IPv6，防止绕过 IPv4 防火墙；宿主机内核未加载 IPv6（`/proc/sys/net/ipv6` 不存在，如 `ipv6.disable=1`）时不存在 IPv6 路径，也无法设置这些 sysctl，Node Agent 启动时检测到后不再设置。关闭宿主机防火墙时改用没有外网路由的 Docker internal 网络；兼容 Docker 自动为旧 internal 网络附加的 IPv6 ULA，但代理仍只使用其中唯一的 IPv4 /28。实例的 DNS 指向代理（经 Docker 内置 DNS 转发，来源地址仍是实例；gVisor 实例看不到 Docker 为内置 DNS `127.0.0.11` 设置的转发规则，改为只读挂载一份直接指向代理的 resolv.conf，文件在策略目录的 `resolv/` 下），并有环境变量 `OPENGENT_EGRESS_PROXY=http://<代理>:3128`。
- 每个节点一个代理容器 `opengent-egress`（Node Agent 按需创建，镜像 `--egress-image`），同时接入外网网络 `opengent-egress-out` 与各实例网络；以 `--proxy-ip auto` 运行。
- 平台隧道与 Node Agent 访问实例都不经过代理（宿主机可以直接访问实例隔离网络中的容器）。
- 路由模式的主隔离边界（`--host-firewall=nftables`，默认）：Node Agent 先只读枚举已有托管路由网络，再原子安装 nftables 表 `inet opengent` 的默认拒绝，之后才允许创建或启动网络与实例。规则同时覆盖当前 `--subnet-pool` 和所有旧路由子网；修改地址池配置不会在策略重发前暴露旧实例，旧范围会保留到相应 Docker 网络删除。实例只能与自己网络中的代理通信（集合 `instance_proxy`，随策略文件更新），其余进出实例地址池的转发流量丢弃；实例不能主动连接宿主机上的任何端口，宿主机发起的连接（Node Agent 访问实例）不受影响。每个实例的动态集合记录被丢弃的目标 IPv4、端口与计数，Node Agent 将增量写入 `egress_blocks`。Collector 每 10 秒检查所需集合、链和规则；检测到系统 nftables reload / flush 清除规则后，会重放最近一次成功策略。Node Agent 需要 `nft` 与 `CAP_NET_ADMIN`（Compose 中为 `cap_add: NET_ADMIN`），枚举网络失败时记录错误并拒绝启动，不猜测操作其他资源。安装或恢复规则失败时记录 Error、阻止启动并尝试停止严格识别的托管路由实例；保留网络与持久卷，停止失败持续重试。失败的 nft 事务不会替换原有成功规则。排查用 `nft list table inet opengent`。
- 路由网络中的实例容器使用 Docker `restart=no`，避免宿主重启时先于 nftables 自动启动。Node Agent 在连接建立及每个心跳周期（默认 15 秒）先上报防火墙健康、再全量对账，覆盖隧道未断开时容器退出、OOM 和 Docker 重启。恢复默认拒绝后，控制面只为 `state=running`、`desired_state=running` 且实际为 stopped 的实例创建系统恢复操作；用户已停止、已休眠、待删除和缺失实例不会恢复。节点故障期间暂停新调度、自动恢复和已排队的启动操作；每次 Ensure 都先验证防火墙。节点 API 与列表区分 `healthy`、`unhealthy`、`unknown`，后二者都禁止调度和自动恢复。重连先置为 `unknown`；缺少健康字段的旧 Agent 必须升级，不能仅凭心跳恢复调度。新版 Agent 的 `host-firewall=off` 内部网络模式在确认没有遗留路由网络并通过网络模式校验后显式报告健康，不以字段缺失代替健康。显式启用的本地开发开放模式也会上报该配置的启动检查已通过；这不表示已启用出站过滤，生产环境仍拒绝开放模式。明确的旧版零序号健康报告可以恢复；带序号的报告仍按递增序号处理，旧报告只能补齐历史事件，不能覆盖当前健康状态。控制面对同一故障只向本租户管理员发送一次站内通知并写审计，当前故障恢复时另发通知。
- 从旧版 internal 网络或仍启用地址伪装的路由网络升级时，不自动重建仍在运行的实例；先停止实例，再启动即可迁移网络，home / workspace 卷会保留。迁移完成前旧实例仍由 internal 网络隔离。检测到启用 IPv6 的旧路由网络时拒绝启动，需先停止实例并删除该空闲网络，再启动以重建为仅 IPv4。已有路由网络时把 `--host-firewall` 改成 `off` 会先恢复覆盖这些网络的默认拒绝，再拒绝启动；恢复失败时记录错误并尝试停止这些路由实例，保留网络与卷。
- 开放模式（`--egress=open`）只用于本地开发，需要 `OPENGENT_NODE_DEV=1`。

## K8s / K3s 集群上的接入（M2 N1）

- 部署：Operator Chart 在 `opengent-system` 中部署 DaemonSet `opengent-egress`（每节点一个 Pod，非 root、只读根文件系统、`drop: [ALL]`）与 Service `opengent-egress`（`internalTrafficPolicy: Local`，流量留在本节点的代理 Pod，代理看到实例 Pod 的源地址）。Service 的 53 / 80 / 443 / 3128 映射到代理的 5353 / 8080 / 8443 / 3128（`--ports 80=8080,443=8443 --dns-port 5353`），代理不需要低端口能力；镜像中另有不带文件能力的 `opengent-egress-unprivileged` 供这种容器执行。
- 实例：Operator 在 Ensure 时把 Service 的 ClusterIP 写入 `AgentInstance.spec.egressProxy`，实例 Pod 设置 `dnsPolicy: None` 并只用它做 DNS；实例 NetworkPolicy 的出站只放行代理 Pod 的上述端口（按目标 Pod 端口匹配），其余地址（直连 IP、云元数据、集群 DNS、其他 Pod）一律不可达。
- 策略：Operator 把控制面下发的 `EgressPolicy` 中的实例 ID 换成实例 Pod 的地址（`egress.BuildPolicyFile`，与 Node Agent 相同），以 server-side apply 写入 ConfigMap `opengent-egress-policy`（键 `policy.json`），策略或实例 Pod 地址变化时重写；代理以 `--policy-configmap` 直接 watch 该 ConfigMap（不经卷挂载，没有 kubelet 同步延迟），以 `--proxy-ip service:<ns>/opengent-egress` 取 DNS 应答地址。Operator 重启后保留原 ConfigMap，控制面在同步周期内重新下发策略。
- 拦截记录：Operator 跟随各代理 Pod 的日志（`pods/log`），经 `egress.BlockBatcher` 合并后上报。直连 IP 被 NetworkPolicy 丢弃，不经过代理，因此 K8s 上不记录这类拦截（Docker 节点由宿主机 nftables 计数记录）。

## 实例主动隧道上的接入（M2 U4，D-061）

沙箱目标上的实例只能访问 Gateway，出站经实例隧道交给平台，执行规则的一方在实例之外：

- 实例内：Runtime Agent（`OPENGENT_INSTANCE_TUNNEL=1`）在回环上提供 DNS `127.0.0.53:53`（所有 A 查询应答 `127.0.0.2`，AAAA 返回空结果）、透明入口 `127.0.0.2:80` / `:443` 与 CONNECT 入口 `127.0.0.1:3128`，连接一律经 `TunnelService.Egress` 流交给持有隧道会话的 Gateway（元数据 `og-egress`：`connect` 或 `transparent:<端口>`），实例内不判定规则。沙箱驱动负责把实例的 DNS 设为 `127.0.0.53`、只放行 Gateway；沙箱不允许绑定低端口时对应入口不可用（记录错误，其余入口照常）。沙箱里实例的 DNS 不一定能指向 Runtime Agent（OpenSandbox 的出站组件用 iptables 把 53 端口截给自己的 DNS 代理，E2B 不能改 DNS），透明入口因此可能收不到连接；Runtime Agent 另把 `HTTPS_PROXY` / `HTTP_PROXY`（CONNECT 入口）与 `NODE_USE_ENV_PROXY=1` 写入 Agent 进程（T3、终端、Agent CLI）的环境（管理员已设置的代理优先），读取代理变量的工具都经 CONNECT 入口出站。CONNECT 入口只接受 `CONNECT`：按转发代理发送绝对 URI 的明文 HTTP 请求（例如 `curl http://…`、apt 的 http 源）返回 405。
- Gateway：进程内的 `egress.TunnelEgress` 以证书中的实例 ID 识别客户端，判定与转发复用代理代码（`Proxy.ConnectAs` / `TransparentAs`），放行后由 Gateway 解析域名并连接目标。只接受实例证书，且实例的控制通道必须连在同一副本上。
- 流回收：请求头 / ClientHello 读取超过 10 秒、读写期限到期或实例控制会话结束时，Hub 结束对应的出站 RPC，解除阻塞中的 gRPC 读写；转发上下文同时取消并关闭上游连接，两个复制方向与转发协程随之退出。正常完成时先发送完响应数据，再结束 RPC。
- 规则：控制面的出站同步为每个运行中的隧道实例（没有节点、持有实例证书）生成只含本实例的 `EgressPolicy`，经 `SendControl` 发到持有会话的副本；Hub 截下交给 `TunnelEgress`，不转发给实例。实例隧道连上时立即触发一次同步，收到策略之前拒绝一切出站；会话结束时清除策略。
- 拦截记录：`TunnelEgress` 经 `BlockBatcher` 合并后每 10 秒直接写入 `egress_blocks`（只接受没有节点的实例）。实例内的 DNS 不按规则应答，因此不存在的域名也会解析，连接时被拒并记录 `domain_not_allowed`，不产生 `dns_not_allowed`。

## 规则与下发（N3）

- 规则：`/egress-rules`（租户级与项目级；域名或 CIDR、端口、允许 / 拒绝、到期时间），内置预设 `/egress-presets`（模型供应商、Agent 制品、Agent 服务端点、Git 托管、包管理器、系统软件源，默认全部启用；Agent 服务端点暂时为 `opengent.com` 与 `*.opengent.com`）。Agent 制品预设（`agent_packages`，M6 A2）按本租户已启用、有生效版本的 ACP Agent 生成：npm 制品为控制面配置 `agents.npm_registry` 的主机（默认 `registry.npmjs.org`，可改为内网或国内镜像，制品仍按 `dist.integrity` 校验），binary 制品为下载地址的主机；不依赖包管理器预设是否开启。启用或停用 ACP Agent 后，最迟在下一次周期同步（30 秒）时下发。模型供应商预设只收集实例可能直接访问的供应商的端点域名：直接注入方式的供应商，以及平台没有配置凭据代换端点时的全部供应商（代换方式的供应商只经 Gateway 访问，D-057）；空 `base_url` 的 `anthropic` / `openai` 分别使用 `api.anthropic.com` / `api.openai.com`，自定义地址使用其主机名。平台另为所有实例隐式放行实例注册服务、凭据代换端点与对象存储的地址（租户规则之外，不可关闭）。项目管理员可以直接添加拒绝规则与已被租户白名单覆盖的放行规则，超出的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，改为提交申请（N4）。
- 实例的规则 = 启用的预设 + 租户级规则 + 所在项目的规则（拒绝优先）。控制面按节点生成 `EgressPolicy`（实例 ID 与每个"租户 / 项目"的规则，内容摘要作为版本）：规则或预设变化、实例放到节点时立即下发，另每 30 秒周期执行（覆盖规则到期与补发）；节点重连后重新下发。Node Agent 换成容器地址后原子写入策略文件，容器创建后再次生成；代理 5 秒内加载。

## 工作方式

实例的 DNS 指向代理；默认模式下即使实例尝试走 bridge 默认路由，宿主机 nftables 也会先于 Docker 放行规则丢弃该流量。代理提供三类监听：

| 监听 | 默认端口 | 行为 |
| --- | --- | --- |
| DNS（UDP / TCP） | 53 | 只为允许的域名应答，应答地址是代理自身（`--proxy-ip`，TTL 30 秒）；AAAA 与其他类型返回空结果（强制 IPv4）；其余域名 NXDOMAIN；未知来源 REFUSED |
| 透明转发 | 80、443（`--ports`） | 从 TLS ClientHello 的 SNI 或 HTTP 请求的 Host 取目标域名，再次核对规则后由代理自行解析（上游 DNS，`--upstream-dns`）并连接同一端口；已读取的字节原样补发。取不到域名（如 SSH）的连接直接关闭 |
| HTTP CONNECT | 3128（`--connect-port`，0 关闭） | 供显式使用代理的工具（`HTTPS_PROXY`、SSH `ProxyCommand`）访问任意端口：目标为域名时按域名规则，目标为 IP 时按 IP / CIDR + 端口规则；拒绝时返回 403 |

## 项目申请与审批（N4）

- 项目管理员用 `POST /egress-rule-requests` 申请租户白名单之外的放行（理由必填，可设到期时间）；云元数据地址不受理，已被白名单覆盖的返回 `CONFLICT`。提交后租户管理员收到站内信与邮件，审批前不生效。
- 租户管理员 `:approve`（可修改范围，或 `to_tenant` 升级为租户级规则）或 `:reject`（必须填写原因）；批准时生成来源为 `request` 的规则，60 秒内下发；申请人收到站内信与邮件。申请私有地址段时 `private` 为真，界面高亮风险。
- 临时规则（直接添加或经审批）在到期前 1 天提醒创建者与申请人（River 定时任务）；到期后不再下发，代理也按到期时间忽略。

## Skill、MCP 与插件需要的域名（S3）

- 远程 MCP Server 的地址（域名与端口，缺省 443）与 Agent 插件审查摘要中的远程域名（443）需要在出站白名单中。新建、修改、查看远程 MCP 与上传插件版本时，响应中的 `uncovered_domains` 列出尚未放行的域名，界面据此提示管理员确认；`GET /mcp-servers/{id}/egress`、`GET /agent-plugins/{id}/egress?version_id=` 返回每个域名的状态：`allowed`（租户规则、启用的预设或本项目规则已放行）、`pending`（项目的放行申请待审批）、`missing`、`denied`（被拒绝规则拦截，拒绝优先）。
- 只有管理员确认后才加入白名单：`POST /mcp-servers/{id}/egress:allow`、`POST /agent-plugins/{id}/egress:allow`，或在 `:approve` 发布插件版本时用 `allow_domains` 一并确认。租户公用条目由租户管理员确认，加入租户级规则；项目自用 MCP 由租户管理员确认时加入项目级规则，由项目管理员确认时为每个域名提交放行申请（N4）。规则来源为 `capability`，描述记录条目；已放行、待审批与 `denied` 的域名不处理，60 秒内下发到节点。
- stdio 型 MCP 的安装来源（npm / PyPI）由包管理器预设覆盖，不在这里确认。

## 判定规则

- 规则：域名（精确或 `*.` 通配，通配不匹配根域名本身）或 CIDR，端口默认 80 / 443，动作允许 / 拒绝（**拒绝优先**），可设到期时间。
- 元数据域名（`instance-data.ec2.internal`、`metadata`、`metadata.google.internal`、`metadata.goog`、`metadata.tencentyun.com`）及其子域**永不放行**：指向这些名称的精确规则和落在其名下的通配规则（如 `*.metadata.google.internal`）在规则校验阶段拒绝；更宽的通配规则（如 `*.com`、`*.google.internal`）允许保存，代理在 DNS 与 SNI / Host 匹配时排除元数据域名。匹配统一处理大小写与尾点。
- 域名放行之后，代理解析得到的地址还要再判定一次：云元数据地址（`169.254.0.23`、`169.254.169.254`、`169.254.170.2`、`192.0.0.192`、`100.100.100.200`、`fd00:ec2::254`、`fd20:ce::254`）**永不放行**，IPv4-mapped IPv6 形式同样拒绝；私有与特殊地址段（RFC 1918、回环、链路本地、CGNAT、组播等）只有被 CIDR 允许规则显式覆盖（含端口）时才放行，防止域名解析到内网（DNS 重绑定）；命中 CIDR 拒绝规则的地址拒绝。
- 直连 IP（CONNECT）必须有覆盖该地址与端口的 CIDR 允许规则。
- 覆盖元数据地址的 CIDR 允许规则在加载时被拒绝（整份策略文件不生效，保留上一份）。
- 伪造 SNI 无效：代理连接的是 SNI / Host 中域名的真实解析结果，而不是实例想去的地址。

## 策略文件

代理按来源地址识别实例。策略文件（`--policy-file`，JSON）由 Node Agent 根据控制面下发的规则写入；代理每 5 秒检查修改时间与大小，变化时校验并原子替换，满足"60 秒内生效、不重启实例"。加载失败时保留原有规则并记录错误日志。

```json
{
  "instances": [{"ip": "172.30.0.5", "instance_id": "ins_…", "tenant_id": "tnt_…", "project_id": "prj_…", "policy": "prj_…"}],
  "policies": {"prj_…": {"rules": [{"domain": "*.github.com", "action": "allow"}, {"cidr": "10.20.0.0/16", "ports": [22], "action": "allow", "expires_at": "2026-11-01T00:00:00Z"}]}}
}
```

## 拦截记录（N5）

被拦截的访问记录实例、目标域名或地址、端口与原因（`dns_not_allowed`、`no_target_host`、`domain_not_allowed`、`address_not_allowed`、`resolve_failed`），不记录内容。代理写入结构化日志（`egress blocked`）；绕过代理的直连由宿主机 nftables 动态集合记录地址、端口与计数。Node Agent 合并两种来源的相同记录（实例、目标、端口、原因）后每 10 秒经隧道上报。两次上报之间，每个节点最多保留 2000 条不同记录（`maxBlockKeys`），已有记录继续累加计数，新记录在下次上报前被丢弃；这只影响可观测性，不影响拦截本身，但一个频繁被拦截的实例可能在该时段内挤掉同节点其他实例的记录。控制面只接受该节点上的实例的记录，保存 7 天。`GET /egress-blocks` 查询：租户管理员看本租户全部，其他成员看自己的实例，项目管理员另看所管理项目中的实例；可按实例、目标、时间筛选。来源未知（不属于任何实例）的访问只留在代理日志中。

## 已知限制

- nftables 是路由模式的主隔离边界。规则丢失到检测之间仍有检测窗口（默认检查周期 10 秒，另加检查与执行耗时）；关闭地址伪装不保证隔离有回程路由的内网或单向数据包。停止保护依赖 Docker API 可用，失败会持续记录 Error 并重试；站内告警依赖隧道可用。宿主维护前先排空节点，不要直接 flush OpenGent 规则。

- 基于 SNI / Host 的判定无法识别"域前置"（同一 CDN 上的其他站点通过允许的 SNI 访问）；需要更强隔离时应收窄规则或使用专用出口。
- 只转发 IPv4；目标只有 IPv6 地址时连接失败。
- 透明端口只识别 TLS 与 HTTP；其他协议需要通过 CONNECT 端口显式使用代理。

## 验证

- 判定与代理：`server/internal/egress` 的单元测试（白名单内外、直连 IP、伪造 SNI、元数据地址、私有地址段）；规则、申请与下发：`server/test/egress_integration_test.go`。
- 实例主动隧道：`server/test/instance_tunnel_egress_integration_test.go`（真实的隧道客户端与出站入口：白名单内域名经 SNI 与 CONNECT 可达，白名单外域名、直连 IP、云元数据与私有地址被拒并写入 `/egress-blocks`，删除规则后不再放行）；Hub 的出站流与策略截取见 `server/internal/tunnel` 的单元测试。
- K8s：OrbStack Kubernetes 1.36 + 平台 Chart + Operator Chart（含代理 DaemonSet）+ 真实 Runtime 实例：白名单内 `https://example.com` 经 DNS 引流与 CONNECT 均 200，白名单外域名 DNS 失败、CONNECT 被拒，直连 IP、`169.254.169.254` 与集群 DNS Pod 不可达，拦截记录出现在 `/egress-blocks`（M2 N1，2026-10-17）。
- 真实 Docker 节点：`make e2e-m1b` 在实例内检查 DNS 引流、白名单外域名与直连 IP / 元数据地址 / 宿主机端口不可达、租户规则 60 秒内生效与撤回、项目申请审批前不生效、伪造 SNI 与 Host 被拦截并出现在 `/egress-blocks`（`ops-deploy-compose.md`）。

## 运行

```bash
opengent-egress run --proxy-ip 172.30.0.2 --policy-file /etc/opengent-egress/policy.json        # Docker 节点（Node Agent 启动）
opengent-egress-unprivileged run --proxy-ip service:opengent-system/opengent-egress \
  --policy-configmap opengent-system/opengent-egress-policy --ports 80=8080,443=8443 --dns-port 5353   # K8s（Operator Chart）
```

参数也可用环境变量提供（`OPENGENT_EGRESS_PROXY_IP`、`OPENGENT_EGRESS_POLICY_FILE`、`OPENGENT_EGRESS_PORTS`、`OPENGENT_EGRESS_CONNECT_PORT`、`OPENGENT_EGRESS_DNS_PORT`、`OPENGENT_EGRESS_UPSTREAM_DNS`、`OPENGENT_EGRESS_LISTEN_IP`）；端口变量不是 0–65535 的整数时代理拒绝启动。镜像 `--target egress` 以非 root（UID 65532）运行，可执行文件带 `cap_net_bind_service`，在不允许非特权进程绑定低端口的运行时（`ip_unprivileged_port_start=1024`）也能监听 53 / 80 / 443。停止时关闭全部活动连接。
