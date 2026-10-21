# Gateway 路由与实例访问鉴权

> 状态：有效
> 最后核对：2026-10-22（M6 L 阶段 4：`/p/` 与 `/m/` 每次请求校验实例所有者的账号、租户成员、项目成员与项目状态，撤销与生效时机；Codex `setupMode=existing`；同日模型网关流的终止事件判定：Anthropic / Responses 缺终止事件为流中断，Chat 维持 `[DONE]` 的已知限制；同日M6 L 阶段 2：New API connector（`new-api`）；同日M6 L 阶段 2 第 3 步：`sub2api` 连接参与 `/m/` 路由、Sub2API 的错误分类与槽位等待后的流内失败）。此前同日（M6 L 阶段 2 第 1 步：`/m/` 的外部 connector 与 CLIProxyAPI 连接参与路由、外部连接的推理凭据与关联头）。此前 2026-10-21（M6 L 阶段 1：模型网关调用前持久的尝试记录与崩溃后的 unknown 状态；模型网关路径 `/m/` 的路由、账户凭据、首字节前切换与会话粘连；实例经模型网关使用路由组与模型变量保护；`weighted` 策略与账户级限额）
> 关联代码：server/internal/gateway/、server/internal/lifecycle/、server/internal/service/instance_access.go、server/internal/service/break_glass.go、server/internal/service/instance_connect.go、server/internal/service/trusted_issuer.go、server/internal/auth/assertion.go、server/internal/app/gateway.go、server/internal/store/queries/gateway_tickets.sql、server/internal/store/queries/instances.sql、server/internal/store/queries/instance_tunnels.sql、server/internal/gateway/credential.go、server/internal/modelgateway/、server/internal/config/config.go、server/internal/gateway/preview.go、server/internal/service/instance_preview.go、server/internal/runtimeagent/preview.go、server/internal/service/credential.go、server/internal/service/model_route.go、server/internal/gateway/modelgateway.go、server/internal/service/llm_usage.go、server/internal/runtimeagent/identity.go、server/internal/runtimeagent/model.go、server/internal/runtimeagent/config.go、server/internal/service/model_gateway_instance.go、server/internal/gateway/mcp.go、server/internal/service/mcp_endpoint.go、server/internal/modelgateway/connector/

需求来源为 PRD §7.2、§7.3、§7.6、§7.7；实现决策见 D-019、D-021、D-023、D-038。错误码见 `spec-api-errors.md`。

## 路由

Gateway 按 `Host` 分流：

| Host | 处理 |
| --- | --- |
| 平台域名 | `/api/v1/*` 反向代理到控制面（`http.control_plane_url`）；`/install/*` 下载节点安装文件（`http.install_dir` 白名单：`node.sh`、`uninstall-node.sh`、`opengent-node-linux-{amd64,arm64}`）；`/healthz`；`/admin/` 为 Admin Web；其他路径为用户 Web（`http.web_root`，T3 改造版客户端的 `OPENGENT_REMOTE=1` 构建，单页应用回退到 `index.html`；未配置或目录中没有 `index.html` 时首页跳转到 `/admin/`）。平台域名响应带 HSTS、CSP、`X-Frame-Options: DENY`、`nosniff` |
| `{实例 ID}.{env_domain}` | 实例代理（本文其余部分）；实例域名上的 `/api/v1` 不会到达控制面 |
| `{端口}-{实例 ID}.{preview_domain}` | 端口预览（见"端口预览"一节）；`http.preview_domain` 为空时不提供 |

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

### 受控访问（Break-glass）

持有实例生效中、未到期的受控访问授权的申请人，按所有者同样的方式通过平台层鉴权（Access Token、`og_ticket` 与 `og_gw`），申请人须仍是该租户的有效成员。授权到期或吊销后，下一次请求与已建立连接的定期重验都会拒绝。

申请人经 `POST /break-glass-grants/{id}:connect` 拿到的配对凭据只含 `orchestration:read`（申请时选择文件时另加 `filesystem:read`），带标签 `opengent-break-glass-<授权 ID>`。授权结束后，回收任务按标签吊销实例内的这类会话。规则见 `spec-access-control.md`"受控访问"。

### 授权结果

| 情况 | 响应 |
| --- | --- |
| 没有平台层凭据、凭据无效、票据已使用或不属于该实例 | `401 UNAUTHENTICATED` |
| 不是实例所有者（包括租户管理员、超级管理员、其他租户的用户），也没有该实例生效中的受控访问授权，或实例不存在 | `404 NOT_FOUND`（成员私有，PRD §3.2） |
| 所有者已被停用或移出项目 | `403 PERMISSION_DENIED` |
| 租户已停用 | `403 TENANT_SUSPENDED` |
| 只有 Cookie 的状态变更请求（非 GET / HEAD）或 WebSocket 升级 | `403 PERMISSION_DENIED` |
| 实例休眠 | 通过平台层鉴权（所有者）后发起唤醒，返回 `503 INSTANCE_WAKING`，`Retry-After: 3`；并发访问只唤醒一次。唤醒被拒绝（配额不足、项目已归档、节点正在排空）返回 `409 INSTANCE_WAKE_FAILED` 与 `details.reason` |
| 实例启动 / 唤醒中 | `503 INSTANCE_WAKING`，`Retry-After: 3` |
| 唤醒失败（实例因唤醒操作失败进入 `failed`） | `409 INSTANCE_WAKE_FAILED`，`details.reason` 为失败原因码 |
| 实例已停止 | `409 INSTANCE_STOPPED` |
| 其他不可访问的状态，或实例未响应 | `409 INSTANCE_UNAVAILABLE` |

**只有 Cookie 时只读（D-038）**：成员客户端（用户 Web 与桌面端）的 HTTP 请求带 `X-OpenGent-Authorization`，WebSocket 升级带 `og_ticket`；`og_gw` 只用于浏览器直接读取实例资源。只有 Cookie 时，非 GET / HEAD 请求与 WebSocket 升级一律拒绝，不判断 `Origin`。M1a 的同源例外（D-023）已取消，因此直接打开 `{environment_url}` 使用实例自带的 T3 Web 不再可用。

### `:connect` 与 `/_og/session`

1. 所有者调用 `POST /instances/{id}:connect`：控制面经 Runtime Agent → og-init 以 `agent` 身份签发一次性配对凭据（12 项成员权限，不含 `access:*` 与 `relay:*`），返回 `environment_url`（`{env_scheme}://{实例 ID}.{env_domain}[:{env_port}]`）与 `pairing_url`（`…/pair#token=…`）。凭据只在响应体中，审计只记录配对 ID。管理员调用返回 `PERMISSION_DENIED`。
   - **受信签发方（R9，D-071）：** 实例的 Runtime 版本声明了 `trusted_issuer` 时，控制面不经隧道，直接签发连接断言放在同一位置（`pairing_credential` 与 `pairing_url`），权限范围相同，审计记录断言 ID（`asr_`）。
   - 实例启动配置中带 `T3CODE_OPENGENT_TRUSTED_ISSUER`、`T3CODE_OPENGENT_TRUSTED_AUDIENCE` 与 `T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY`，T3 用它们校验断言，并且每个断言只能兑换一次。
   - 受控访问的 `:connect` 同样适用，断言带授权标签。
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

## MCP 端点（M6 M，D-073）

把实例作为 MCP 端点供外部 Agent 使用。租户安全策略 `allow_mcp_endpoint` 默认关闭；修改时通知租户全体成员，并写审计 `setTenantSecurityPolicy`。

- **启动配置：** 策略开启、且实例的 Runtime 版本同时声明 `trusted_issuer` 与 `mcp_assertion` 时，实例启动配置带 `T3CODE_MCP_ENDPOINT=1`，T3 注册 `/mcp` 与断言兑换端点 `/api/opengent/mcp-client-session`。运行中的实例重启后生效。
- **连接：** 所有者调用 `POST /instances/{id}:mcp-connection`（只接受登录会话，不接受服务账号与个人 API Token），得到 `mcp_url`、`exchange_url` 与一次性 MCP 连接断言。
  - 断言用 R9 的签名密钥签发，`typ=opengent-mcp+jwt`，`aud` 为实例，带 `access`（MCP 客户端会话的权限，默认 `approval-required`）与 `label`，2 分钟有效。
  - 审计 `createMcpConnection` 只记录断言 ID、权限与显示名。
  - 客户端带平台凭据向 `exchange_url` 提交断言，T3 消费 `jti` 后签发 `mcp-client` 会话（30 天，可在客户端吊销）。连接断言与 MCP 断言互不接受。
- **Gateway：** 路径先清理（`path.Clean`、转小写）再判断，`//mcp`、`/./mcp` 之类的写法按 `/mcp` 处理。
  - `/oauth/mcp/*` 与 `/.well-known/oauth-protected-resource/mcp`（T3 的浏览器授权与发现）一律 `404`。浏览器授权依赖平台 Cookie 之外的会话，放行会绕过 D-038。
  - `/mcp` 与兑换端点只在租户策略开启时放行，只允许所有者本人：受控访问与分享的持有人、WebSocket 升级、策略关闭都返回 `404`，与 T3 未注册该端点时一致。关闭策略后，运行中的实例虽仍注册了 `/mcp`，Gateway 立即拒绝。
  - `/mcp` 额外接受个人 API Token（`X-OpenGent-Authorization: Bearer ogt_…`，需要 `write` 范围，只读 Token 返回 `403`），因为外部 MCP 客户端只能配置静态请求头。其他路径（包括兑换端点）仍只接受登录会话的 Access Token。T3 的 `Authorization`（`mcp-client` 令牌）原样转发。

## 端口预览（M6 P）

- **入口：** 所有者调用 `POST /instances/{id}/previews {port}`（端口 1024–65535，实例须在运行中），得到 `https://{port}-{实例 ID}.{preview_domain}/_og/preview-session?og_ticket=…`。
  - 60 秒内打开后，Gateway 兑换一次性票据，建立 `og_pv` Cookie，然后跳回预览首页。`og_pv` 是 host-only、HttpOnly、SameSite=Lax 的，绑定实例、端口与登录会话，15 分钟有效，剩余不足一半时续期。
  - 签名密钥与 `og_gw` 分开派生，两种 Cookie 不能互换。
  - 也可以直接带 `X-OpenGent-Authorization` 访问。
- **授权：** 只有所有者可以打开；受控访问与只读分享的持有人一律 404。
  - 预览域名与平台域名、实例域名都不同源，Cookie 跨站时不会随状态变更请求发送，因此 `og_pv` 可以用于预览中的全部方法与开发服务器的 WebSocket。
  - 实例内服务设置的同名 Cookie 会被删除。
- **转发：**
  - Gateway 经隧道连接 Runtime Agent 的 7443 端口，以 ALPN `opengent-preview` 声明预览，在 SNI 中给出端口（`port-{n}.preview.opengent`）。
  - Runtime Agent 只对平台组件证书接受预览，拒绝 T3 与自身端口，然后把连接转到 `127.0.0.1:{n}`。
  - 旧版 Runtime Agent 不协商该 ALPN，Gateway 拒绝连接（提示升级实例），不会误连到 T3。
  - 请求的 `Host` 改为 `localhost:{n}`，避免开发服务器的主机名检查；原始主机放在 `X-Forwarded-Host` 中。
  - 平台请求头与 `og_pv` 不会转发。
- **部署：** 需要泛域名 DNS 与证书 `*.{preview_domain}`。`preview_domain` 不能与 `env_domain` 互相包含（配置校验），控制面与 Gateway 都要配置。

## 模型凭据代换端点（D-057）

Gateway 在独立的端口（`tunnel.credential_listen_addr`，Helm / Compose 为 8446）提供 HTTPS 端点，mTLS 只接受平台 CA 签发的客户端证书，处理方再要求是实例证书（URI SAN `opengent://instance/<实例 ID>`）。实例经 `tunnel.credential_public_addr` 访问（控制面注入 `OPENGENT_CREDENTIAL_ENDPOINT`，并为所有实例隐式放行该地址）。

- `/p/{供应商 ID}/{路径}`：每次请求都查库校验：证书序列号必须是实例当前登记的序列号（`agent_instances.tunnel_cert_serial`，证书被取代后旧证书立即失效）、实例处于占用计算资源的状态、实例所有者仍能访问实例（与 Gateway 访问实例的条件相同：租户未暂停、项目未归档、账号与租户成员关系未停用、仍是项目成员，`GetInstanceCredentialIdentity`）、供应商属于实例所在租户且供应商与其密钥都允许实例所在项目使用；任何一项不满足返回 `403`（不区分原因）。通过后在本次请求中解密 Key（不缓存），剥离实例发来的 `Authorization`、`X-Api-Key`、`Api-Key` 与 `X-Forwarded-*`，写入真实认证头，转发到供应商地址（未填写时为官方地址）+ 路径，保留查询参数，路径中的 `.` / `..` 被拒绝。认证头按供应商决定，与直接注入时 Agent 的行为一致：Anthropic 官方地址用 `x-api-key`，Anthropic 兼容地址与 OpenAI 兼容接口用 `Authorization: Bearer`。
- 转发：`httputil.ReverseProxy`，响应立即刷新（SSE 逐块到达），WebSocket 升级直通；按实例限流（每分钟 600 次，超出 `429`）。请求与响应正文不记录、不保存、不解析；日志只有实例、租户、供应商、方法、状态码、耗时与字节数。各副本无状态，独立工作。
- 请求事件（M6 L 阶段 0，口径见 [spec-usage-metering.md](spec-usage-metering.md#模型请求)）：除日志外，每个请求在响应结束后（`ReverseProxy` 返回或中途中断的 panic 被拦下之后）写一条 `llm_usage_events`，字段只有请求 ID（`lrq_`）、租户、项目、成员（实例所有者）、实例、`target_scope`、供应商（找到供应商时）、方法、协议路径类别（`messages` / `chat_completions` / `responses` / `models` / `embeddings` / `other`，不记完整路径）、写给实例的状态码、终态与错误分类、耗时、请求 / 响应字节数、是否客户端中止。不含正文、任何请求头的值与上游错误详情。被拒绝的请求（`403`）也记一条 `status=denied`，供应商不存在时 `provider_id` 为空；实例不存在、证书不是实例证书与按实例限流的 `429` 不记（还没有归属）。写入使用脱离请求取消、5 秒超时的 ctx，失败只记 `Warn`，不影响已经发出的响应。
- `/m/{protocol}/{路径}`：模型网关插件（M6 L，D-077）的路径，与 `/p/` 共用监听、mTLS 与按实例限流（两者合计每分钟 600 次）。由 Gateway 配置 `model_gateway.enabled`（环境变量 `OPENGENT_MODEL_GATEWAY__ENABLED`）开关，**默认关闭**：关闭时 `/m/` 下的任何路径都返回与未知路径相同的 `404`，不鉴权、不记账；开启时要求 `tunnel.credential_listen_addr`。`protocol` 为 `anthropic`（Anthropic Messages）、`chat`（OpenAI Chat Completions）或 `responses`（OpenAI Responses），其他取值 `404`；`{路径}` 是协议的推理路径（`v1/messages`、`v1/chat/completions`、`v1/responses`）。开启后每个请求（`gateway/modelgateway.go`）：
  1. 鉴权是 `/p/` 的第一段：证书序列号是实例当前的序列号、实例占用计算资源、实例所有者仍能访问实例，不满足 `403`。客户端不能经请求头或正文指定租户、项目或路由版本。
  2. 读取请求体（上限 `model_gateway.max_request_bytes`，默认 128 MiB，解压后计；读取空闲时限 `model_gateway.request_read_timeout`，默认 60 秒；超限 `413`），只经 `modelgateway/meter.ReadRequestMeta` 取 `model` 与 `stream`；不是 JSON 对象或没有 `model` 时 `400`。
  3. 在实例所在租户的作用域内按 `model` 读取 `model_slug` 相同、状态为 `published` 的路由组及其当前发布版本（不可变快照，不读草稿）；路由组的 `allowed_project_ids` 不含实例所在项目时与不存在相同，都返回 `404 NOT_FOUND`（其他租户的路由组也一样看不到）。成员按连接、目录条目与账户的当前状态过滤（每次请求查库）：连接启用且允许该项目、目录条目启用且支持成员协议、账户启用且有上游凭据；客户端协议与成员协议不同时必须能转换（`translate.Supported`）；连接的 `plugin_key` 必须有已注册的插件（自有内核 `opengent` 与外部 connector `cliproxyapi`、`sub2api`；`new-api` 的连接尚无 connector，不参与路由）。外部连接的凭据在连接上：成员展开为一个不带账户的候选，外部后端的账户池在后端内部调度，地址取连接的推理地址（`inference_base_url`），管理地址从不用于推理。没有可用候选时 `503 UNAVAILABLE`。自有连接未填上游地址时用官方地址（Anthropic `https://api.anthropic.com`、OpenAI `https://api.openai.com`，推理路径带 `v1/`）；上游地址以 `/v1` 结尾时（模型供应商常用的写法）不再重复 `v1/`。
  4. 路由（`modelgateway/route`，状态按租户隔离、只在本进程内存中）：成员 × 账户展开为候选，`order` 策略按 priority、同一成员内按账户创建顺序；`weighted` 策略按发布版本中的成员权重（1–100）做平滑加权轮转（成员下的每个账户都按成员权重计，权重 3 与 1 的两个成员按 3 : 1 分配），本次选中的候选排在最前，其余按 priority 作为切换顺序，冷却中的候选不参与轮转，会话粘连保持时按实际回答的候选计数；轮转状态按发布版本分开，换版本重新开始；被限流（429）过的账户沉到同一成员的末尾；失败后冷却的账户排到最后（可切换失败一分钟起指数退避，最长 10 分钟；限流按 `Retry-After`，没有时一分钟起加倍，最长 30 分钟；凭据被拒冷却 30 分钟）。会话粘连：有多个候选时按会话请求头（`x-claude-code-session-id` 等）或会话前缀（第一条用户消息）的哈希，把同一会话在 `model_gateway.affinity_ttl`（默认 1 小时）内固定到上次回答的账户（账户冷却时不保持）；只保存 SHA-256 摘要，不落盘、不进日志（D-078）。每个账户的同时请求数与每分钟请求数上限取账户的 `max_concurrency` / `max_rpm`（管理接口的 `limits`，每次请求随路由读取，修改立即生效），账户未设置的字段用 `model_gateway.account_max_concurrency` / `account_max_rpm`（默认 0，不限）；0 表示不限。满了先让位给后面马上可发的候选；同时请求数满时排队（每账户最多 64 个，最长 30 秒），每分钟请求数需要等待超过 30 秒时直接换下一个候选。
  5. 依次尝试，最多 `model_gateway.max_attempts`（默认 3）次：每次尝试前才在该租户作用域内解密账户的上游 Key（Secret Box，密钥用途必须是 `upstream_credential`，账户与连接仍须启用；外部连接解密连接的推理 Key，用途必须是 `backend_inference`，连接仍须启用），只在本次尝试的内存中使用；随后在同一租户作用域写入一条 `dispatching` 尝试记录（`llm_attempts`），写不进去就不调用上游，请求以 `503 UNAVAILABLE` 结束（调用前持久）；自有内核插件（`modelgateway/native`）只发一个认证头（Anthropic `x-api-key`，OpenAI 兼容 `Authorization: Bearer`）、改写 `model` 为成员的后端模型，必要时在内存中做协议转换（D-078）。外部 connector（`modelgateway/connector`，CLIProxyAPI 为 `connector/cliproxyapi`）复用同一数据通道：按成员协议调用外部后端的推理 API（成员协议与客户端不同时同样经 `translate` 转换），推理 Key 写入后端要求的认证头（CLIProxyAPI 为 `Authorization: Bearer`，不由管理员选择），另带不透明的关联头 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id`（请求与本次尝试的 ID，供结果未知的尝试按后端日志对账）；外部后端的错误同样只按状态码与错误对象的 `type` / `code` 分类（CLIProxyAPI：推理 Key 无效或后端账户需重新授权 401 → 凭据被拒，429 → 限流，没有可用账户 5xx → 可切换，未知模型 404 → 请求不合法）；Sub2API（`connector/sub2api`，同样只发 `Authorization: Bearer`）：推理 Key 无效 / 停用 401 与过期、余额不足、没有订阅 403 → 凭据被拒，Key 额度用完与订阅窗口超限 429 → 限流，没有可用账户 503 与上游切换耗尽 502 → 可切换，group 不允许的模型 404 → 请求不合法；Sub2API 在流式请求等待账户槽位时会先回 200 与 ping，之后的失败只能以流内错误结束，不再切换）。实例发来的占位凭据与其他请求头不转发。首字节之前、错误类别可切换（凭据被拒、限流、上游 5xx、不可达）时换下一个候选（同一 `request_id` 下的一条新尝试，上一条在新尝试开始前写为 `failed`）；已经写出字节、请求不合法、客户端中止或流中断时不再切换（不重放）。流是否完整结束按上游协议判断（同协议直通与跨协议转换相同，所有 connector 共用）：Anthropic Messages 的流在 EOF 前没有 `message_stop`、OpenAI Responses 的流没有 `response.completed` / `response.incomplete` / `response.failed` 时，即使连接正常关闭也视为流中断（`upstream_stream`，已写出则不切换）；流内错误事件同样是 `upstream_stream`。Chat Completions 只能以 `data: [DONE]` 判断，而 New API 等中继在上游中断时会自己补出 `[DONE]`，缺少 `[DONE]` 的 Chat 流仍记为成功、用量 `partial`（已知限制）；跨协议时 Chat 上游以 `finish_reason` 结束回复。全部失败时按客户端协议写 OpenGent 的固定错误（`429 RATE_LIMITED` 带 `Retry-After`、`502` / `504 UNAVAILABLE`、`400 INVALID_ARGUMENT` 等），上游错误正文只在内存中按错误类型分类，不回显。 New API（`connector/newapi`，`plugin_key=new-api`）同样只发 `Authorization: Bearer`，令牌原样发送：令牌无效 / 禁用 / 过期 / 用尽 401、令牌无权访问该模型或额度不足 403 → 鉴权；没有可用渠道（含未知模型）503 `model_not_found` → 上游错误；渠道上游的状态码透传，429 → 限流（New API 不转发 `Retry-After`）。
  6. 写一条请求事件（`protocol_path = model_gateway`）：最终尝试的连接（`provider_id` 为 `mgw_`）与账户（外部连接没有账户，事件的 `account_id` 为空、尝试记录为空字符串）、路由组与发布版本、请求的模型 slug、上游回答的模型、上游响应 ID 与 meter 提取的 Token（口径见 [spec-usage-metering.md](spec-usage-metering.md#模型请求)），`attempt_id` 指向最后一条尝试，该尝试的终态与事件同一事务提交；`404` 记 `denied`，`400` 记 `failed` / `bad_request`。日志只有实例、租户、协议、状态码、终态、路由组、版本、连接、账户、尝试次数、用量状态与耗时。

  错误按协议的错误格式写出（Anthropic：`{"type":"error","error":{"type","message","code"}}`；OpenAI：`{"error":{"message","type","code","param"}}`），文案是固定的。请求与响应正文只在本请求的内存中（用于协议转换与会话前缀哈希），不进入日志、事件、错误与审计；D-076 的元数据提取只在 `server/internal/modelgateway/meter`。Gateway 在写出终态之前崩溃时，尝试记录保持 `dispatching`，控制面的 `usage_rollup` 周期任务在 1 小时后把它标为 `unknown`（待对账，不重放），状态转换见 [spec-usage-metering.md](spec-usage-metering.md#模型请求)。
- `POST /v1/certificate`：节点型与 K8s 实例没有隧道，Runtime Agent 在证书剩余有效期不足三分之一时以当前证书提交 CSR 续期；先登记新序列号（只有当前证书可以换新、实例不在删除流程），成功后才返回新证书。Runtime Agent 访问端点的客户端在证书变化后改用新的连接池（旧连接上的旧证书会被拒绝）。
- Gateway 需要 `secrets.master_key`（与控制面相同）才能启用端点（D-059）。

### 撤销与生效时机

`/p/` 与 `/m/` 不缓存鉴权与路由结果，下表的变更在提交后的下一个请求生效（集成测试 `TestModelGatewayRevocation`、`TestCredentialSubstitution`）。已经开始的流式响应不被中途切断，持续到上游结束或客户端断开。

| 变更 | `/m/` | `/p/` |
| --- | --- | --- |
| 实例停止（`stopped`）、休眠（`hibernated`）、删除（`delete_pending` 及之后） | `403` | `403` |
| 实例排空中（`stopping`、`hibernating` 等仍占用计算资源的状态） | 仍可调用（让在途回合结束） | 同左 |
| 唤醒（`waking` / `running`） | 当前证书恢复可用 | 同左 |
| 证书取代（续期或重新兑换） | 旧证书 `403` | 同左 |
| 成员账号停用、租户成员停用、移出项目、项目归档、租户暂停 | `403`（不等实例停止完成） | 同左 |
| 路由组停用、项目移出路由组的 `allowed_project_ids` | `404`（与不存在的模型相同） | 不受影响 |
| 连接 / 目录条目 / 账户停用或移出项目 | 不再参与路由（没有候选时 `503`） | 不受影响 |
| 模型供应商或其密钥移出项目、删除 | 不受影响 | `403` |
| Gateway 代换监听不可用（断线） | 连接失败（Runtime Agent 回 `502`），不回退到其他凭据 | 同左 |

需要重启（或休眠后唤醒）才生效的是实例配置：模型列表（T3 `customModels`）、协议走网关还是模型供应商、Codex `config.toml` 中的托管供应商、绑定的密钥（见 [arch-platform.md](arch-platform.md#模型供应商与模型网关)）。

实例侧（M2 V3）：

- Runtime Agent 在回环地址（`OPENGENT_MODEL_ADDR`，默认 `127.0.0.1:7447`）提供明文 HTTP 模型端点 `/p/{供应商 ID}/…`（以及同样转发、由 Gateway 决定是否开启的 `/m/{protocol}/…`，其他路径 `404`）。占位凭据 `og-ph-…` 每次容器启动生成一次，保存在实例证书目录（Runtime Agent 重启后沿用，T3 进程环境中的值不变）。请求必须以 `Authorization: Bearer <占位值>` 或 `X-Api-Key: <占位值>` 携带占位凭据，否则 `401`；通过后去掉占位凭据，以实例证书经 mTLS 转给代换端点（节点型目标经 `OPENGENT_EGRESS_PROXY` 的 CONNECT），流式转发。
- 代换方式的供应商下发时只带 ID 与模型列表（`substitute: true`，没有 Key）；Runtime Agent 把地址改为本地端点、Key 改为占位值后交给适配器（Claude Code：`ANTHROPIC_BASE_URL` + `ANTHROPIC_AUTH_TOKEN`；Codex：`config.toml` 的 base_url + `OPENAI_API_KEY`），并把回环地址加入 `NO_PROXY`，Agent 自行设置的代理不会截走本地端点的请求。
- 模型网关条目（M6 L）：下发时只有协议与模型列表（`gateway: anthropic | responses | chat`，没有 ID 与 Key）；Runtime Agent 把地址改为本地端点的 `/m/anthropic`（Claude Code 自己接 `/v1/messages`）、`/m/responses/v1`（Codex，`wire_api=responses`）或 `/m/chat/v1`（Qwen Code 等 OpenAI 兼容的 ACP Agent），Key 改为占位值，再交给同样的适配器。调用方身份仍是实例证书，实例内不签发虚拟 Key（D-077）。`GET /v1/status` 的 `model_gateway: true` 表示 Runtime Agent 能处理这类条目（配置了代换端点）；旧版不报告，控制面不下发。何时下发与优先级见 [arch-platform.md](arch-platform.md#模型供应商与模型网关)。
- Codex 走 T3 的非 managed 分支（M6 L 阶段 4）：平台写入 `setupMode=existing`，`ACCESS_TOKEN` 与 `T3CODE_CODEX_LAUNCH_ARGS` 不进入 T3 进程环境，残留的 ChatGPT 凭据在 T3 启动前由 og-init 删除（见 arch-platform.md）；Codex 因此经 `config.toml` 的托管供应商访问本地模型端点，不使用官方 Token Sharing 地址。
- 托管的模型变量不能被覆盖（M6 L）：代换或模型网关条目写入的模型变量（Claude Code 的 `ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_API_KEY`、`ANTHROPIC_MODEL`；Codex 的 `OPENAI_API_KEY`、`OPENAI_BASE_URL`；Qwen Code 的变量带保留前缀 `OPENGENT_`）由 `runtimeagent.Expand` 保护：绑定的同名 `env` 密钥不注入（密钥文件照常写入，Runtime Agent 日志给出不含值的警告）。直接注入的供应商不托管，成员仍可用自己的 `env` 密钥覆盖（自带 Key）。绑定时的校验见 arch-platform.md。
- 控制面在下发配置前读取 Runtime Agent 的 `GET /v1/status`：`credential_proxy=ready`（已有实例证书且配置了代换端点）时不带 Key 下发、也不记录 `useModelProviderKeys`；`pending`（证书尚未兑换完成）时稍后重试，超过就绪时限按启动失败处理；字段为空（平台未配置代换端点，或旧版 Runtime 没有这项能力）时照旧直接注入。
- 下发规则（M2 V4，`domain.ModelProviderDelivery`）：供应商的 `credential_mode` 为 `substitute`（默认）或 `direct`；"允许直接注入"= 租户安全策略 `allow_direct_model_keys` 且实例所在目标能做用户隔离（`Capabilities.UserIsolation`）。直接注入方式的供应商在允许直接注入时直接注入（管理员的显式选择），否则代换；代换方式的供应商在实例能代换时代换，否则在允许直接注入时退回直接注入（旧版 Runtime、平台未配置代换端点）。两者都不满足时不下发该供应商，真实 Key 不进入实例。租户关闭"允许直接注入"前不能存在直接注入方式的供应商。
