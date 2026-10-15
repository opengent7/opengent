# Gateway 路由与实例访问鉴权

> 状态：有效
> 最后核对：2026-10-15（用户 Web CSP 允许 wasm-unsafe-eval）
> 关联代码：server/internal/gateway/、server/internal/lifecycle/、server/internal/service/instance_access.go、server/internal/service/instance_connect.go、server/internal/app/gateway.go、server/internal/store/queries/gateway_tickets.sql、server/internal/store/queries/instances.sql

需求来源为 PRD §7.2、§7.3、§7.6、§7.7；实现决策见 D-019、D-021、D-023、D-038。错误码见 `spec-api-errors.md`。

## 路由

Gateway 按 `Host` 分流：

| Host | 处理 |
| --- | --- |
| 平台域名 | `/api/v1/*` 反向代理到控制面（`http.control_plane_url`）；`/install/*` 下载节点安装文件（`http.install_dir` 白名单：`node.sh`、`uninstall-node.sh`、`opengent-node-linux-{amd64,arm64}`）；`/healthz`；`/admin/` 为 Admin Web；其他路径为用户 Web（`http.web_root`，T3 改造版客户端的 `OPENGENT_REMOTE=1` 构建，单页应用回退到 `index.html`；未配置或目录中没有 `index.html` 时首页跳转到 `/admin/`）。平台域名响应带 HSTS、CSP、`X-Frame-Options: DENY`、`nosniff` |
| `{实例 ID}.{env_domain}` | 实例代理（本文其余部分）；实例域名上的 `/api/v1` 不会到达控制面 |

用户 Web 的 CSP 只放宽它需要的部分：首屏内联脚本按启动时从 `index.html` 计算的 SHA-256 哈希放行（不使用 `unsafe-inline`）；允许 `wasm-unsafe-eval`（终端以 WebAssembly 运行，只允许编译 Wasm）；样式允许内联；图片、字体、Worker 允许 `data:` / `blob:`；`connect-src` 与 `frame-src` 只允许实例地址 `{public_scheme}://*.{env_domain}[:{env_port}]` 及对应的 `ws(s)`。Admin Web、平台 API 与其他响应保持 `default-src 'self'`。

平台 API 的跨域访问：`http.allowed_origins` 中的来源（例如桌面端渲染进程 `t3code://app`）的预检返回 204，响应带 `Access-Control-Allow-Origin`；只允许 Bearer 访问，不返回 `Access-Control-Allow-Credentials`，平台 Cookie 不会随跨域请求发送；其他来源的预检返回 403。Compose 默认的 `allowed_origins` 为平台地址与 `t3code://app`（`OPENGENT_ALLOWED_ORIGINS` 可覆盖）。

转发到控制面时，客户端带来的 `X-Forwarded-*` 被丢弃，由 Gateway 重新设置；控制面只信任 `http.trusted_proxies` 中的 Gateway 地址。到控制面的连接与响应头有超时上限，事件流建立后持续传输。访问日志记录主机、方法、路径、状态、字节数与耗时，不记录查询串。

## 两层鉴权

访问实例需要同时通过两层：Gateway 校验平台身份与实例归属（本节），T3 Runtime 校验自己的会话凭据（T3 自身的 `Authorization` 原样透传）。

### 平台层凭据

| 凭据 | 携带方式 | 用途与规则 |
| --- | --- | --- |
| 平台 Access Token | 请求头 `X-OpenGent-Authorization: Bearer …` | 任意请求 |
| 一次性票据 `og_ticket` | 查询参数 | 只用于 WebSocket 升级与 `/_og/session`；由 `POST /instances/{id}/gateway-tickets` 签发，60 秒有效、只能使用一次、绑定租户、实例与签发时的登录会话；数据库只存哈希，兑换是一条原子 UPDATE |
| `og_gw` Cookie | 浏览器自动携带 | 由 `GET /_og/session` 建立；host-only（无 Domain）、HttpOnly、Path=/；公开协议为 https 时 `Secure; SameSite=None`，为 http（仅本地）时 `SameSite=Lax`；内容为实例、用户、登录会话与过期时间，用从平台签名密钥派生的 HMAC 密钥签名；15 分钟有效，剩余不足一半时随响应续期 |

优先级：请求头 > 票据（仅 WebSocket 升级）> Cookie。每次校验都检查：登录会话未吊销、用户未停用且已修改初始密码、租户未停用、用户是实例所有者、所有者仍是租户有效成员与项目成员。因此会话吊销、成员停用、移出项目后，已发出的 Cookie 立即失效。

### 授权结果

| 情况 | 响应 |
| --- | --- |
| 没有平台层凭据、凭据无效、票据已使用或不属于该实例 | `401 UNAUTHENTICATED` |
| 不是实例所有者（包括租户管理员、超级管理员、其他租户的用户），或实例不存在 | `404 NOT_FOUND`（成员私有，PRD §3.2；Break-glass 为 P1） |
| 所有者已被停用或移出项目 | `403 PERMISSION_DENIED` |
| 租户已停用 | `403 TENANT_SUSPENDED` |
| 只有 Cookie 的状态变更请求（非 GET / HEAD）或 WebSocket 升级 | `403 PERMISSION_DENIED` |
| 实例休眠 | 通过平台层鉴权（所有者）后发起唤醒，返回 `503 INSTANCE_WAKING`，`Retry-After: 3`；并发访问只唤醒一次。唤醒被拒绝（配额不足、项目已归档）返回 `409 INSTANCE_WAKE_FAILED` 与 `details.reason` |
| 实例启动 / 唤醒中 | `503 INSTANCE_WAKING`，`Retry-After: 3` |
| 唤醒失败（实例因唤醒操作失败进入 `failed`） | `409 INSTANCE_WAKE_FAILED`，`details.reason` 为失败原因码 |
| 实例已停止 | `409 INSTANCE_STOPPED` |
| 其他不可访问的状态，或实例未响应 | `409 INSTANCE_UNAVAILABLE` |

**只有 Cookie 时只读（D-038）**：成员客户端（用户 Web 与桌面端）的 HTTP 请求带 `X-OpenGent-Authorization`，WebSocket 升级带 `og_ticket`；`og_gw` 只用于浏览器直接读取实例资源。只有 Cookie 时，非 GET / HEAD 请求与 WebSocket 升级一律拒绝，不判断 `Origin`。M1a 的同源例外（D-023）已取消，因此直接打开 `{environment_url}` 使用实例自带的 T3 Web 不再可用。

### `:connect` 与 `/_og/session`

1. 所有者调用 `POST /instances/{id}:connect`：控制面经 Runtime Agent → og-init 以 `agent` 身份签发一次性配对凭据（12 项成员权限，不含 `access:*` 与 `relay:*`），返回 `environment_url`（`{env_scheme}://{实例 ID}.{env_domain}[:{env_port}]`）与 `pairing_url`（`…/pair#token=…`）。凭据只在响应体中，审计只记录配对 ID。管理员调用返回 `PERMISSION_DENIED`。
2. 所有者调用 `POST /instances/{id}/gateway-tickets` 取得票据。
3. 浏览器打开 `{environment_url}/_og/session?og_ticket=…&return_to=…`：Gateway 兑换票据、建立 `og_gw`，跳转到 `return_to`（只接受站内路径）；没有 `return_to` 时返回 204。该端点不转发到实例。

## 转发

- 经 Tunnel Hub 打开到实例 7443 端口的数据流，以 Gateway 的平台组件证书完成 mTLS（`opengent://platform/gateway`）。
- 不改写路径与 `Host`；重设 `X-Forwarded-For` / `X-Forwarded-Host`，`X-Forwarded-Proto` 取 `http.public_scheme`。
- 转发前移除 `X-OpenGent-Authorization`、查询参数 `og_ticket` 与 Cookie `og_gw`（保留其他 Cookie）。
- 响应：删除 Runtime 返回的 `Access-Control-*`，只对 `http.allowed_origins` 中的来源按白名单重新生成 CORS 头；丢弃 Runtime 试图设置的 `og_gw`；补 `X-Content-Type-Options: nosniff`。T3 Web 页面由 Runtime 提供，因此不对 HTML 响应加 `sandbox`。
- CORS 预检（`OPTIONS` + `Access-Control-Request-Method`）由 Gateway 处理，不需要凭据：白名单来源返回 204 并允许 `X-OpenGent-Authorization`、`Authorization`、`DPoP` 等请求头，其他来源 403。
- WebSocket 原样透传，每个实例最多 20 条并发连接（超出 `RATE_LIMITED`）；HTTP 响应头超时 300 秒。连接建立后，Gateway 每 30 秒以原用户、平台登录会话和实例重新执行完整平台层鉴权，重验本身不唤醒实例。会话吊销、账号停用、成员移除、租户停用、实例删除或所有权转移时，Gateway 取消代理上下文并关闭连接，同时经 Runtime Agent 吊销该实例内的全部 T3 会话；吊销调用幂等，失败时最多重试 3 次并记录错误。临时数据库或网络错误以及实例停止、休眠、不可用等状态变化同样按失效关闭 WebSocket，但不会据此吊销 Runtime 会话。
- 会触发策略停止的授权变化（停用租户或成员、归档项目、移出项目成员）在同一数据库事务中递增实例的待撤销版本，包含已经停止或休眠但仍保留工作卷的实例；实例删除也会递增该版本。生命周期控制器先向 Runtime Agent 撤销会话，再向 Node 下发 Stop；Runtime 暂不可达时最多尝试 3 次，之后保留版本并继续停止。下次启动时必须在下发 T3 配置前成功消费该版本，否则实例不能进入就绪状态。消费使用版本比较更新，撤销调用期间发生的更新不会被旧调用结果清除。
- 客户端取消的请求（例如页面跳转）不记录为错误。
