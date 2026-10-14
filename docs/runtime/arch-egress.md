# 出站代理 opengent-egress

> 状态：有效
> 最后核对：2026-10-14（M1b 收尾，含官方模型端点修复）
> 关联代码：server/internal/egress/、server/internal/service/egress.go、server/internal/nodeagent/egress.go、server/internal/provider/docker/、server/internal/app/egress.go、server/cmd/egress/、deploy/docker/Dockerfile（target `egress`）

需求来源为 PRD §8.6.7；设计决策见 D-027（代理）、D-031（Docker 接入）。

## Docker 节点上的接入（D-031）

- 每个实例一个内部网络 `og-{实例}-net`（没有外网路由，/28，网关 `.1`），网络里只有实例与出站代理（固定为 `.14`），实例之间互不可达；删除实例时删除其网络。实例的 DNS 指向代理（经 Docker 内置 DNS 转发，来源地址仍是实例），并有环境变量 `OPENGENT_EGRESS_PROXY=http://<代理>:3128`。
- 每个节点一个代理容器 `opengent-egress`（Node Agent 按需创建，镜像 `--egress-image`），同时接入外网网络 `opengent-egress-out` 与各实例网络；以 `--proxy-ip auto` 运行。
- 平台隧道与 Node Agent 访问实例都不经过代理（宿主机可以直接访问内部网络中的容器）。
- 宿主机侧补充防线（`--host-firewall=nftables`，默认）：Node Agent 维护 nftables 表 `inet opengent`。实例只能与自己网络中的代理通信（集合 `instance_proxy`，随策略文件更新），其余进出实例地址池的转发流量丢弃；实例不能主动连接宿主机上的任何端口，宿主机发起的连接（Node Agent 访问实例）不受影响。Node Agent 需要 `nft` 与 `CAP_NET_ADMIN`（Compose 中为 `cap_add: NET_ADMIN`），无法安装规则时拒绝启动；排查用 `nft list table inet opengent`（`counter` 显示丢弃数）。e2e 验证实例连不上宿主机上的临时监听。
- 开放模式（`--egress=open`）只用于本地开发，需要 `OPENGENT_NODE_DEV=1`。

## 规则与下发（N3）

- 规则：`/egress-rules`（租户级与项目级；域名或 CIDR、端口、允许 / 拒绝、到期时间），内置预设 `/egress-presets`（模型供应商、Agent 服务端点、Git 托管、包管理器、系统软件源，默认全部启用；Agent 服务端点暂时为 `opengent.com` 与 `*.opengent.com`）。模型供应商预设只收集已配置供应商的实际端点域名：空 `base_url` 的 `anthropic` / `openai` 分别使用 `api.anthropic.com` / `api.openai.com`，自定义地址使用其主机名。项目管理员可以直接添加拒绝规则与已被租户白名单覆盖的放行规则，超出的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，改为提交申请（N4）。
- 实例的规则 = 启用的预设 + 租户级规则 + 所在项目的规则（拒绝优先）。控制面按节点生成 `EgressPolicy`（实例 ID 与每个"租户 / 项目"的规则，内容摘要作为版本）：规则或预设变化、实例放到节点时立即下发，另每 30 秒周期执行（覆盖规则到期与补发）；节点重连后重新下发。Node Agent 换成容器地址后原子写入策略文件，容器创建后再次生成；代理 5 秒内加载。

## 工作方式

实例只接入没有外网路由的内部网络，DNS 指向代理。代理提供三类监听：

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
- 域名放行之后，代理解析得到的地址还要再判定一次：云元数据地址（`169.254.169.254`、`169.254.170.2`、`100.100.100.200`、`fd00:ec2::254`）**永不放行**；私有与特殊地址段（RFC 1918、回环、链路本地、CGNAT、组播等）只有被 CIDR 允许规则显式覆盖（含端口）时才放行，防止域名解析到内网（DNS 重绑定）；命中 CIDR 拒绝规则的地址拒绝。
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

被拦截的访问记录实例、目标域名或地址、端口与原因（`dns_not_allowed`、`no_target_host`、`domain_not_allowed`、`address_not_allowed`、`resolve_failed`），不记录内容。代理写入结构化日志（`egress blocked`）；Node Agent 跟随 `opengent-egress` 的日志，合并相同的记录（实例、目标、端口、原因）后每 10 秒经隧道上报；控制面只接受该节点上的实例的记录，保存 7 天。`GET /egress-blocks` 查询：租户管理员看本租户全部，其他成员看自己的实例，项目管理员另看所管理项目中的实例；可按实例、目标、时间筛选。来源未知（不属于任何实例）的访问只留在代理日志中。

## 已知限制

- 基于 SNI / Host 的判定无法识别"域前置"（同一 CDN 上的其他站点通过允许的 SNI 访问）；需要更强隔离时应收窄规则或使用专用出口。
- 只转发 IPv4；目标只有 IPv6 地址时连接失败。
- 透明端口只识别 TLS 与 HTTP；其他协议需要通过 CONNECT 端口显式使用代理。

## 验证

- 判定与代理：`server/internal/egress` 的单元测试（白名单内外、直连 IP、伪造 SNI、元数据地址、私有地址段）；规则、申请与下发：`server/test/egress_integration_test.go`。
- 真实 Docker 节点：`make e2e-m1b` 在实例内检查 DNS 引流、白名单外域名与直连 IP / 元数据地址 / 宿主机端口不可达、租户规则 60 秒内生效与撤回、项目申请审批前不生效、伪造 SNI 与 Host 被拦截并出现在 `/egress-blocks`（`ops-deploy-compose.md`）。

## 运行

```bash
opengent-egress run --proxy-ip 172.30.0.2 --policy-file /etc/opengent-egress/policy.json
```

参数也可用环境变量提供（`OPENGENT_EGRESS_PROXY_IP`、`OPENGENT_EGRESS_POLICY_FILE`、`OPENGENT_EGRESS_PORTS`、`OPENGENT_EGRESS_CONNECT_PORT`、`OPENGENT_EGRESS_DNS_PORT`、`OPENGENT_EGRESS_UPSTREAM_DNS`、`OPENGENT_EGRESS_LISTEN_IP`）。镜像 `--target egress` 以非 root（UID 65532）运行，可执行文件带 `cap_net_bind_service`，在不允许非特权进程绑定低端口的运行时（`ip_unprivileged_port_start=1024`）也能监听 53 / 80 / 443。停止时关闭全部活动连接。
