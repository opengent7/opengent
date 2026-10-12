# 出站代理 opengent-egress

> 状态：有效
> 最后核对：2026-10-12（M1b N1）
> 关联代码：server/internal/egress/、server/internal/app/egress.go、server/cmd/egress/、deploy/docker/Dockerfile（target `egress`）

需求来源为 PRD §8.6.7；设计决策见 D-027。本文描述代理本身的行为。Docker 内部网络与实例 resolv.conf 的接入（N2）、规则模型与下发（N3）、审批（N4）、拦截记录的保存与查询（N5）尚未实现。

## 工作方式

实例只接入没有外网路由的内部网络，DNS 指向代理。代理提供三类监听：

| 监听 | 默认端口 | 行为 |
| --- | --- | --- |
| DNS（UDP / TCP） | 53 | 只为允许的域名应答，应答地址是代理自身（`--proxy-ip`，TTL 30 秒）；AAAA 与其他类型返回空结果（强制 IPv4）；其余域名 NXDOMAIN；未知来源 REFUSED |
| 透明转发 | 80、443（`--ports`） | 从 TLS ClientHello 的 SNI 或 HTTP 请求的 Host 取目标域名，再次核对规则后由代理自行解析（上游 DNS，`--upstream-dns`）并连接同一端口；已读取的字节原样补发。取不到域名（如 SSH）的连接直接关闭 |
| HTTP CONNECT | 3128（`--connect-port`，0 关闭） | 供显式使用代理的工具（`HTTPS_PROXY`、SSH `ProxyCommand`）访问任意端口：目标为域名时按域名规则，目标为 IP 时按 IP / CIDR + 端口规则；拒绝时返回 403 |

## 判定规则

- 规则：域名（精确或 `*.` 通配，通配不匹配根域名本身）或 CIDR，端口默认 80 / 443，动作允许 / 拒绝（**拒绝优先**），可设到期时间。
- 域名放行之后，代理解析得到的地址还要再判定一次：云元数据地址（`169.254.169.254`、`169.254.170.2`、`100.100.100.200`、`fd00:ec2::254`）**永不放行**；私有与特殊地址段（RFC 1918、回环、链路本地、CGNAT、组播等）只有被 CIDR 允许规则显式覆盖（含端口）时才放行，防止域名解析到内网（DNS 重绑定）；命中 CIDR 拒绝规则的地址拒绝。
- 直连 IP（CONNECT）必须有覆盖该地址与端口的 CIDR 允许规则。
- 覆盖元数据地址的 CIDR 允许规则在加载时被拒绝（整份策略文件不生效，保留上一份）。
- 伪造 SNI 无效：代理连接的是 SNI / Host 中域名的真实解析结果，而不是实例想去的地址。

## 策略文件

代理按来源地址识别实例。策略文件（`--policy-file`，JSON）由 Node Agent 根据控制面下发的规则写入（N3）；代理每 5 秒检查修改时间与大小，变化时校验并原子替换，满足"60 秒内生效、不重启实例"。加载失败时保留原有规则并记录错误日志。

```json
{
  "instances": [{"ip": "172.30.0.5", "instance_id": "ins_…", "tenant_id": "tnt_…", "project_id": "prj_…", "policy": "prj_…"}],
  "policies": {"prj_…": {"rules": [{"domain": "*.github.com", "action": "allow"}, {"cidr": "10.20.0.0/16", "ports": [22], "action": "allow", "expires_at": "2026-11-01T00:00:00Z"}]}}
}
```

## 拦截记录

被拦截的访问记录实例、租户、项目、目标域名或地址、端口与原因（`unknown_client`、`dns_not_allowed`、`no_target_host`、`domain_not_allowed`、`address_not_allowed`、`resolve_failed`），不记录内容。目前写入代理的结构化日志（`egress blocked`），N5 改为上报并保存 7 天。

## 已知限制

- 基于 SNI / Host 的判定无法识别"域前置"（同一 CDN 上的其他站点通过允许的 SNI 访问）；需要更强隔离时应收窄规则或使用专用出口。
- 只转发 IPv4；目标只有 IPv6 地址时连接失败。
- 透明端口只识别 TLS 与 HTTP；其他协议需要通过 CONNECT 端口显式使用代理。

## 运行

```bash
opengent-egress run --proxy-ip 172.30.0.2 --policy-file /etc/opengent-egress/policy.json
```

参数也可用环境变量提供（`OPENGENT_EGRESS_PROXY_IP`、`OPENGENT_EGRESS_POLICY_FILE`、`OPENGENT_EGRESS_PORTS`、`OPENGENT_EGRESS_CONNECT_PORT`、`OPENGENT_EGRESS_DNS_PORT`、`OPENGENT_EGRESS_UPSTREAM_DNS`、`OPENGENT_EGRESS_LISTEN_IP`）。镜像 `--target egress` 以非 root（UID 65532）运行，可执行文件带 `cap_net_bind_service`，在不允许非特权进程绑定低端口的运行时（`ip_unprivileged_port_start=1024`）也能监听 53 / 80 / 443。停止时关闭全部活动连接。
