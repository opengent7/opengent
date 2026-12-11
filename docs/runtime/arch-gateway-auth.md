# Gateway 路由与实例访问鉴权

> 状态：有效
> 最后核对：2026-12-11（普通实例 Gateway 被动入口一律 `wake=false`，休眠实例返回 `409 INSTANCE_UNAVAILABLE`（`details.state=hibernated`）防客户端后台重连误唤醒；端口预览、个人 API Token MCP 与 `:connect` 默认保持自动唤醒；Gateway 屏蔽 `/api/opengent/*` 内部管理路径）。此前 2026-12-07（R11 明确为实例内 `/mcp` 始终挂载供内部 Agent 使用，`T3CODE_MCP_ENDPOINT=1` 仅控制外部 MCP 客户端认证与断言兑换）。此前 2026-11-26（已建立的预览 WebSocket 定期重验实例所有者）。此前 2026-11-25（预览的同源校验：凭 og_pv 的状态变更请求与 WebSocket 升级须同源）。此前 2026-10-25（模型供应商测试结果的保存与定期自动测试，第 233 项）。此前同日（IDE 终端在 `proxy_only` 下也带上 Agent 制品目录，确认事项 275）。此前同日（`/p/` 的出站红线：供应商地址为云元数据 / 链路本地地址或解析到这些地址时 403，Gateway 上游 Transport 在连接时检查）。此前同日（模型供应商连通性测试的内部端点 `/internal/model-providers/test`；同日网关专用模式下运行中实例的模型列表热更新）。此前同日（预览请求不转发 `og_ticket`）。此前 2026-10-24（已确认默认做法的管理员开关：IDE 终端环境与扩展市场（`ide_terminal_env`、`ide_extension_marketplace`）、放行的 `T3CODE_CODEX_LAUNCH_ARGS`；同日`/m/` 只开放推理端点（实例与虚拟 Key 相同）；实例外调用方的模型网关推理入口：`model_gateway.public_url` 主机、虚拟 Key 两段鉴权与撤销）。此前 2026-10-23（Codex 只拦截平台下发的 `ACCESS_TOKEN` / `T3CODE_CODEX_LAUNCH_ARGS`）。此前 2026-10-22（租户策略开启时只走模型网关，旧版 Runtime 不下发模型；同日 IDE 联动：`:open-ide` 启动 code-server 并复用端口预览；同日代换监听上的控制面模型发现端点；同日控制面连接测试端点；`/m/` 的路由、切换与 connector 细节移到 arch-model-gateway.md；同日 M6 L 阶段 4：`/p/` 与 `/m/` 每次请求校验实例所有者的账号、租户成员、项目成员与项目状态，撤销与生效时机；Codex `setupMode=existing`；同日模型网关流的终止事件判定：Anthropic / Responses 缺终止事件为流中断，Chat 维持 `[DONE]` 的已知限制；同日M6 L 阶段 2：New API connector（`new-api`）；同日M6 L 阶段 2 第 3 步：`sub2api` 连接参与 `/m/` 路由、Sub2API 的错误分类与槽位等待后的流内失败）。此前同日（M6 L 阶段 2 第 1 步：`/m/` 的外部 connector 与 CLIProxyAPI 连接参与路由、外部连接的推理凭据与关联头）。此前 2026-10-21（M6 L 阶段 1：模型网关调用前持久的尝试记录与崩溃后的 unknown 状态；模型网关路径 `/m/` 的路由、账户凭据、首字节前切换与会话粘连；实例经模型网关使用路由组与模型变量保护；`weighted` 策略与账户级限额）
> 关联代码：server/internal/gateway/、server/internal/lifecycle/、server/internal/service/instance_access.go、server/internal/service/break_glass.go、server/internal/service/instance_connect.go、server/internal/service/trusted_issuer.go、server/internal/auth/assertion.go、server/internal/app/gatewayapp/gateway.go、server/internal/store/queries/gateway_tickets.sql、server/internal/store/queries/instances.sql、server/internal/store/queries/instance_tunnels.sql、server/internal/gateway/credential.go、server/internal/modelgateway/、server/internal/config/config.go、server/internal/gateway/preview.go、server/internal/service/instance_preview.go、server/internal/runtimeagent/preview.go、server/internal/service/instance_ide.go、server/internal/oginit/ide.go、server/internal/runtimeagent/ide.go、server/internal/service/credential.go、server/internal/service/model_route.go、server/internal/gateway/modelgateway.go、server/internal/service/llm_usage.go、server/internal/runtimeagent/identity.go、server/internal/runtimeagent/model.go、server/internal/runtimeagent/config.go、server/internal/service/model_gateway_instance.go、server/internal/gateway/mcp.go、server/internal/service/mcp_endpoint.go、server/internal/modelgateway/connector/、server/internal/gateway/modelkey.go、server/internal/service/model_virtual_key.go、server/internal/egress/destination.go

需求来源为 PRD §7.2、§7.3、§7.6、§7.7；实现决策见 D-019、D-021、D-023、D-038。错误码见 `spec-api-errors.md`。

## 路由

Gateway 按 `Host` 分流：

| Host | 处理 |
| --- | --- |
| 平台域名 | `/api/v1/*` 反向代理到控制面（`http.control_plane_url`）；`/install/*` 下载节点安装文件（`http.install_dir` 白名单：`node.sh`、`uninstall-node.sh`、`opengent-node-linux-{amd64,arm64}`）；`/healthz`；`/admin/` 为 Admin Web；其他路径为用户 Web（`http.web_root`，T3 改造版客户端的 `OPENGENT_REMOTE=1` 构建，单页应用回退到 `index.html`；未配置或目录中没有 `index.html` 时首页跳转到 `/admin/`）。平台域名响应带 HSTS、CSP、`X-Frame-Options: DENY`、`nosniff` |
| `{实例 ID}.{env_domain}` | 实例代理（本文其余部分）；实例域名上的 `/api/v1` 不会到达控制面 |
| `{端口}-{实例 ID}.{preview_domain}` | 端口预览（见"端口预览"一节）；`http.preview_domain` 为空时不提供 |
| `model_gateway.public_url` 的主机 | 实例外调用方的模型网关推理入口（虚拟 Key，P1）：只有 `/m/{protocol}/…`，以 `Authorization: Bearer ogvk.…` 或 `x-api-key` 鉴权，其他路径 `404`；为空时不提供。见文末"实例外调用方（虚拟 Key，P1）" |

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
| 实例休眠（普通实例 Gateway 被动入口） | 不触发唤醒，返回 `409 INSTANCE_UNAVAILABLE`（`details.state=hibernated`），防止已保存环境后台重连误唤醒 |
| 实例休眠（端口预览、外部 MCP API Token、`:connect` 默认 `wake=true`） | 通过平台层鉴权后发起唤醒，返回 `503 INSTANCE_WAKING`，`Retry-After: 3`；并发访问只唤醒一次。唤醒被拒绝（配额不足、项目已归档、节点正在排空）返回 `409 INSTANCE_WAKE_FAILED` 与 `details.reason` |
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

- **启动配置：** 策略开启、且实例的 Runtime 版本同时声明 `trusted_issuer` 与 `mcp_assertion` 时，实例启动配置带 `T3CODE_MCP_ENDPOINT=1`，T3 启用外部 MCP 客户端认证并注册断言兑换端点 `/api/opengent/mcp-client-session`（实例内 `/mcp` 本身始终挂载供内部 Agent 持每线程凭据使用；策略关闭时拒绝外部 MCP 客户端认证且不返回 OAuth 发现头）。运行中的实例重启后生效。
- **连接：** 所有者调用 `POST /instances/{id}:mcp-connection`（只接受登录会话，不接受服务账号与个人 API Token），得到 `mcp_url`、`exchange_url` 与一次性 MCP 连接断言。
  - 断言用 R9 的签名密钥签发，`typ=opengent-mcp+jwt`，`aud` 为实例，带 `access`（MCP 客户端会话的权限，默认 `approval-required`）与 `label`，2 分钟有效。
  - 审计 `createMcpConnection` 只记录断言 ID、权限与显示名。
  - 客户端带平台凭据向 `exchange_url` 提交断言，T3 消费 `jti` 后签发 `mcp-client` 会话（30 天，可在客户端吊销）。连接断言与 MCP 断言互不接受。
- **Gateway：** 路径先清理（`path.Clean`、转小写）再判断，`//mcp`、`/./mcp` 之类的写法按 `/mcp` 处理。
  - `/oauth/mcp/*` 与 `/.well-known/oauth-protected-resource/mcp`（T3 的浏览器授权与发现）一律 `404`。浏览器授权依赖平台 Cookie 之外的会话，放行会绕过 D-038。
  - `/mcp` 与兑换端点只在租户策略开启时放行，只允许所有者本人：受控访问与分享的持有人、WebSocket 升级、策略关闭都返回 `404`。关闭策略后，运行中的实例虽仍启用了外部 MCP 客户端认证，Gateway 也会立即拒绝。
  - `/mcp` 额外接受个人 API Token（`X-OpenGent-Authorization: Bearer ogt_…`，需要 `write` 范围，只读 Token 返回 `403`），因为外部 MCP 客户端只能配置静态请求头。其他路径（包括兑换端点）仍只接受登录会话的 Access Token。T3 的 `Authorization`（`mcp-client` 令牌）原样转发。

## 端口预览（M6 P）

- **入口：** 所有者调用 `POST /instances/{id}/previews {port}`（端口 1024–65535，实例须在运行中），得到 `https://{port}-{实例 ID}.{preview_domain}/_og/preview-session?og_ticket=…`。
  - 60 秒内打开后，Gateway 兑换一次性票据，建立 `og_pv` Cookie，然后跳回预览首页。`og_pv` 是 host-only、HttpOnly、SameSite=Lax 的，绑定实例、端口与登录会话，15 分钟有效，剩余不足一半时续期。
  - 签名密钥与 `og_gw` 分开派生，两种 Cookie 不能互换。
  - 也可以直接带 `X-OpenGent-Authorization` 访问。
- **授权：** 只有所有者可以打开；受控访问与只读分享的持有人一律 404。
  - 不同实例、端口的预览子域属于同一个站点，SameSite=Lax 挡不住另一个预览页发起的请求。因此凭 `og_pv` 的状态变更请求（GET / HEAD / OPTIONS 以外的方法）与 WebSocket 升级必须同源：`Sec-Fetch-Site` 为 `same-site` / `cross-site`，或 `Origin` 的主机与请求主机不同时返回 `403 PERMISSION_DENIED`；两个头都没有的非浏览器客户端放行。GET 等安全方法与平台请求头不受此限制。
  - 已建立的预览 WebSocket 与实例 WebSocket 一样，每 30 秒以原用户、登录会话和实例重新校验实例所有者；会话吊销、成员移除、所有权转移等失败时关闭连接（不吊销 Runtime 会话）。
  - 实例内服务设置的同名 Cookie 会被删除。
- **转发：**
  - Gateway 经隧道连接 Runtime Agent 的 7443 端口，以 ALPN `opengent-preview` 声明预览，在 SNI 中给出端口（`port-{n}.preview.opengent`）。
  - Runtime Agent 只对平台组件证书接受预览，拒绝 T3 与自身端口，然后把连接转到 `127.0.0.1:{n}`。
  - 旧版 Runtime Agent 不协商该 ALPN，Gateway 拒绝连接（提示升级实例），不会误连到 T3。
  - 请求的 `Host` 改为 `localhost:{n}`，避免开发服务器的主机名检查；原始主机放在 `X-Forwarded-Host` 中。
  - 平台请求头、`og_pv` 与查询串中的 `og_ticket` 不会转发（票据只在 `/_og/preview-session` 兑换，其他路径上带了也不转发）。
- **部署：** 需要泛域名 DNS 与证书 `*.{preview_domain}`。`preview_domain` 不能与 `env_domain` 互相包含（配置校验），控制面与 Gateway 都要配置。

## IDE（M6 C17）

在浏览器中打开 IDE 用的是端口预览，Gateway 没有为它增加任何路由或鉴权分支。

- **镜像：** Runtime 镜像带有固定版本的 code-server（官方发布包，构建时按架构校验 sha256，见 `runtime/Dockerfile`），不在构建时联网安装扩展。登记 Runtime 版本时声明 `ide:code-server`。
- **入口：** 所有者以登录会话调用 `POST /instances/{id}:open-ide`。服务账号与个人 API Token 返回 `403`；非所有者（包括受控访问与只读分享的持有人）返回 `403`，看不到该实例或其他租户返回 `404`。
  - Runtime 未声明 `ide:code-server` 时返回 `INVALID_STATE`（`details.reason=runtime_unsupported`）。实例状态按 `:connect` 列判断（停止为 `INSTANCE_STOPPED`）。
  - 通过后，控制面调用 Runtime Agent 的 `POST /v1/ide`（控制端口 mTLS，只接受平台组件证书；T3 还没有配置时 `409`）。Runtime Agent 经 init.sock 发 `start_ide`，og-init 以 agent 身份启动 code-server：
    - 只监听 `127.0.0.1:13337`（`OPENGENT_IDE_PORT`），打开的文件夹与工作目录是 `/workspace`；
    - 用户数据、扩展与配置在 `~/.opengent/code-server`（持久卷）；
    - 关闭遥测、更新检查与内置的端口代理（`--disable-proxy`），环境只有基础变量与代理变量，平台下发给 T3 的模型密钥等变量不进入；
    - 等待端口就绪最多 30 秒。端口已被其他进程占用、镜像中没有 code-server 或启动超时时报错，控制面返回 `INSTANCE_UNAVAILABLE`，不签发票据。
  - 已在运行时只刷新空闲计时（幂等）。og-init 每分钟读取 `/proc/net/tcp{,6}`，端口上没有已建立的连接超过 30 分钟就停止 code-server，下一次 `:open-ide` 重新启动。
  - 租户设置（产品负责人 2026-10-24，待确认第 29 项①③；安全策略 `ide_terminal_env`、`ide_extension_marketplace`、`ide_extension_gallery_url`）：每次 `:open-ide` 时控制面读取策略，不是默认值时把设置放在 `POST /v1/ide` 的请求体中（`runtimeagent.IDEOptions`），并先确认 Runtime Agent 的 `GET /v1/status` 报告 `ide_options`；旧版不报告时返回 `INVALID_STATE`（`details.reason=runtime_upgrade_required`），不以更宽的默认设置启动。`inherit_t3` 时 code-server 继承 T3 进程的环境（平台下发的模型配置、绑定的 env 密钥，`T3CODE_` 开头的 T3 自身设置除外），终端里的 `claude` / `codex` 能直接使用平台模型，代价是这些变量多一个进程可见；默认 `proxy_only` 只带代理变量与 Agent 制品目录 `OPENGENT_AGENT_HOME_<KEY>`（不是密钥；终端里的 `claude` / `codex` 与 T3 使用同一个制品版本，确认事项 275，`arch-platform.md`"Agent 制品"）。扩展市场经 code-server 的 `EXTENSIONS_GALLERY` 设置：`disabled` 时各地址为空（扩展视图不能搜索与安装，本地 VSIX 仍可安装，不是安全边界），`custom` 时按 Open VSX 的路径（`/vscode/gallery`、`/vscode/item`、`/vscode/unpkg/…`）拼出租户配置的 https 地址；该变量最后追加，继承的同名变量不能覆盖。扩展下载照常按实例的出站规则访问。og-init 发现设置（继承环境时还有环境，只带代理变量时还有制品目录）与运行中的进程不同时重启 code-server。
  - IDE 有连接时实例不会自动休眠：Runtime Agent 在活跃度中报告经预览转发到 code-server 端口的连接数（`ide_connections`，见 [spec-lifecycle-policy.md](spec-lifecycle-policy.md#空闲判定与自动休眠)）。
  - 控制面随后签发与 `POST /instances/{id}/previews` 完全相同的一次性票据（绑定实例与当前登录会话，60 秒），返回 `https://13337-{实例 ID}.{preview_domain}/_og/preview-session?og_ticket=…` 与端口。审计 `openInstanceIde`（端口、票据 ID、是否新启动，不含票据）。
- **`--auth none` 的前提：** code-server 只监听沙箱内回环，外部访问一律经 Runtime Agent 转发端口的预览 ALPN，而 Gateway 只对实例所有者放行预览（`og_pv` Cookie 或平台令牌）。code-server 的来源检查使用 Gateway 写入的 `X-Forwarded-Host`，WebSocket 不需要额外配置。
- **部署：** 依赖端口预览（`http.preview_domain` 与 `*.{preview_domain}` 证书）。未配置时 `:open-ide` 返回 `UNAVAILABLE`。

## 模型凭据代换端点（D-057）

Gateway 在独立的端口（`tunnel.credential_listen_addr`，Helm / Compose 为 8446）提供 HTTPS 端点，mTLS 只接受平台 CA 签发的客户端证书，处理方再要求是实例证书（URI SAN `opengent://instance/<实例 ID>`）；例外是控制面的模型网关内部端点 `/internal/model-gateway/test`（连接测试）与 `/internal/model-gateway/models`（模型发现），只接受控制面的平台组件证书（见 [arch-model-gateway.md](arch-model-gateway.md#连接测试)），以及模型供应商连通性测试 `/internal/model-providers/test`：控制面确认供应商属于当前租户后调用（请求体只有 `tenant_id` 与 `provider_id`），Gateway 在该租户作用域内解密 Key，以与代换路径相同的认证方式请求一次模型列表（Anthropic `{base_url}/v1/models`，OpenAI 兼容 `{base_url}/models`，10 秒超时，不跟随重定向，不读正文），只返回结果分类与耗时；地址是红线地址（与 `/p/` 相同的判定）时不发请求（`no_address`）。与模型网关开关无关，控制面配置了 `tunnel.credential_addr` 即可用。租户开启"记住测试结果并定期自动测试"（`tenants.model_provider_auto_test`，第 233 项，默认关闭）时，控制面把结果分类、耗时与时间保存在供应商上（`last_test_*` 列，修改供应商时清除），River 周期任务 `model_provider_test_sweep` 每 10 分钟在平台作用域内挑选这些租户中从未测试或上次测试早于 `model_providers.auto_test_interval`（默认 6h，最短 1h）的供应商，同样经这个端点测试；Gateway 不可达时本轮不写结果。实例经 `tunnel.credential_public_addr` 访问（控制面注入 `OPENGENT_CREDENTIAL_ENDPOINT`，并为所有实例隐式放行该地址）。

- `/p/{供应商 ID}/{路径}`：每次请求都查库校验：证书序列号必须是实例当前登记的序列号（`agent_instances.tunnel_cert_serial`，证书被取代后旧证书立即失效）、实例处于占用计算资源的状态、实例所有者仍能访问实例（与 Gateway 访问实例的条件相同：租户未暂停、项目未归档、账号与租户成员关系未停用、仍是项目成员，`GetInstanceCredentialIdentity`）、供应商属于实例所在租户且供应商与其密钥都允许实例所在项目使用；任何一项不满足返回 `403`（不区分原因）。通过后在本次请求中解密 Key（不缓存），剥离实例发来的 `Authorization`、`X-Api-Key`、`Api-Key` 与 `X-Forwarded-*`，写入真实认证头，转发到供应商地址（未填写时为官方地址）+ 路径，保留查询参数，路径中的 `.` / `..` 被拒绝。认证头按供应商决定，与直接注入时 Agent 的行为一致：Anthropic 官方地址用 `x-api-key`，Anthropic 兼容地址与 OpenAI 兼容接口用 `Authorization: Bearer`。
- 出站红线（AGENTS.md §3.6，2026-10-25）：供应商地址是云元数据地址或主机名、链路本地、未指定或组播地址（含十进制 / 八进制 / 十六进制等数字写法与 IPv4 映射的 IPv6，判定见 [arch-egress.md](arch-egress.md#平台进程自身的出站红线)）时返回 `403`（正文 `model provider address is not allowed…`，不含地址），不连接，账本记 `status=denied`。保存时已经拒绝这类地址（`ADDRESS_NOT_ALLOWED`），这一检查兜住修复前保存的记录：它们一律失败关闭，需要租户管理员改地址。Gateway 的上游 Transport（`egress.GuardTransport`）自行解析供应商域名并在连接前检查每个解析结果，域名解析到红线地址（含 DNS 重绑定）同样 `403`；转发不跟随重定向（3xx 原样交给实例，实例再经自己的出站规则访问）。回环与内网地址照常转发（私有化部署的内网供应商）。Gateway 经 `HTTPS_PROXY` 出站时连接的是代理：发给代理前仍先解析并检查目标域名，代理再次解析时的重绑定只能由代理自己的出站规则拦截。模型网关 `/m/` 的上游与外部后端使用同一客户端（`catalog.Options.Client`）。
- 转发：`httputil.ReverseProxy`，响应立即刷新（SSE 逐块到达），WebSocket 升级直通；按实例限流（每分钟 600 次，超出 `429`）。请求与响应正文不记录、不保存、不解析；日志只有实例、租户、供应商、方法、状态码、耗时与字节数。各副本无状态，独立工作。
- 请求事件（M6 L 阶段 0，口径见 [spec-usage-metering.md](spec-usage-metering.md#模型请求)）：除日志外，每个请求在响应结束后（`ReverseProxy` 返回或中途中断的 panic 被拦下之后）写一条 `llm_usage_events`，字段只有请求 ID（`lrq_`）、租户、项目、成员（实例所有者）、实例、`target_scope`、供应商（找到供应商时）、方法、协议路径类别（`messages` / `chat_completions` / `responses` / `models` / `embeddings` / `other`，不记完整路径）、写给实例的状态码、终态与错误分类、耗时、请求 / 响应字节数、是否客户端中止。不含正文、任何请求头的值与上游错误详情。被拒绝的请求（`403`）也记一条 `status=denied`，供应商不存在时 `provider_id` 为空；实例不存在、证书不是实例证书与按实例限流的 `429` 不记（还没有归属）。写入使用脱离请求取消、5 秒超时的 ctx，失败只记 `Warn`，不影响已经发出的响应。
- `/m/{protocol}/{路径}`：只开放推理端点（`POST` 且路径逐字相同：`v1/messages`、`v1/messages/count_tokens`、`v1/chat/completions`、`v1/responses`、`v1/responses/compact`），其他方法与路径（Batches、Files、Fine-tuning、已存 Responses 等）在鉴权与调用上游之前 `404`，见 [arch-model-gateway.md](arch-model-gateway.md#架构)。模型网关插件（M6 L，D-077）的路径，与 `/p/` 共用监听、mTLS 与按实例限流（两者合计每分钟 600 次），由 `model_gateway.enabled` 开关（默认关闭，关闭时 `/m/` 一律 `404`）。第一段鉴权与 `/p/` 相同（证书序列号、实例状态、所有者访问条件，不满足 `403`）；之后按请求的 `model` 解析已发布路由组、在自有内核与外部 connector 之间排序、失败切换与记账。协议取值、请求体上限、路由与冷却、账户限额、会话粘连、调用前持久的尝试记录、外部 connector 的错误分类、流完整性判断与错误格式见 [arch-model-gateway.md](arch-model-gateway.md#请求流程)。
- `POST /v1/certificate`：节点型与 K8s 实例没有隧道，Runtime Agent 在证书剩余有效期不足三分之一时以当前证书提交 CSR 续期；先登记新序列号（只有当前证书可以换新、实例不在删除流程），成功后才返回新证书。Runtime Agent 访问端点的客户端在证书变化后改用新的连接池（旧连接上的旧证书会被拒绝）。
- Gateway 需要 `secrets.master_key`（与控制面相同）才能启用端点（D-059）。

### 撤销与生效时机

`/p/` 与 `/m/` 不缓存鉴权与路由结果，下表的变更在提交后的下一个请求生效（集成测试 `TestModelGatewayRevocation`、`TestCredentialSubstitution`）。已经开始的流式响应不被中途切断，持续到上游结束或客户端断开。

| 变更 | `/m/` | `/p/` |
| --- | --- | --- |
| 实例停止（`stopped`）、休眠（`hibernated`）、删除（`delete_pending` 及之后） | `403` | `403` |
| 实例排空中（`stopping`、`hibernating` 等仍占用计算资源的状态） | 拒绝（`403`，记为 `denied`）；已开始的流不被中途切断 | 同左 |
| 唤醒（`waking` / `running`） | 当前证书恢复可用 | 同左 |
| 证书取代（续期或重新兑换） | 旧证书 `403` | 同左 |
| 成员账号停用、租户成员停用、移出项目、项目归档、租户暂停 | `403`（不等实例停止完成） | 同左 |
| 路由组停用、项目移出路由组的 `allowed_project_ids` | `404`（与不存在的模型相同） | 不受影响 |
| 连接 / 目录条目 / 账户停用或移出项目 | 不再参与路由（没有候选时 `503`） | 不受影响 |
| 模型供应商或其密钥移出项目、删除 | 不受影响 | `403` |
| Gateway 代换监听不可用（断线） | 连接失败（Runtime Agent 回 `502`），不回退到其他凭据 | 同左 |

需要重启（或休眠后唤醒）才生效的是实例配置：协议走网关还是模型供应商、Codex `config.toml` 中的托管供应商、绑定的密钥，以及模型供应商模式下的模型列表。网关专用模式下运行中实例的模型列表（T3 `customModels`）在路由组、连接、目录与账户变更后经能力同步任务热更新，协议增减仍需重启（见 [arch-platform.md](arch-platform.md#模型供应商与模型网关)）。

实例侧（M2 V3）：

- Runtime Agent 在回环地址（`OPENGENT_MODEL_ADDR`，默认 `127.0.0.1:7447`）提供明文 HTTP 模型端点 `/p/{供应商 ID}/…`（以及同样转发、由 Gateway 决定是否开启的 `/m/{protocol}/…`，其他路径 `404`）。占位凭据 `og-ph-…` 每次容器启动生成一次，保存在实例证书目录（Runtime Agent 重启后沿用，T3 进程环境中的值不变）。请求必须以 `Authorization: Bearer <占位值>` 或 `X-Api-Key: <占位值>` 携带占位凭据，否则 `401`；通过后去掉占位凭据，以实例证书经 mTLS 转给代换端点（节点型目标经 `OPENGENT_EGRESS_PROXY` 的 CONNECT），流式转发。
- 代换方式的供应商下发时只带 ID 与模型列表（`substitute: true`，没有 Key）；Runtime Agent 把地址改为本地端点、Key 改为占位值后交给适配器（Claude Code：`ANTHROPIC_BASE_URL` + `ANTHROPIC_AUTH_TOKEN`；Codex：`config.toml` 的 base_url + `OPENAI_API_KEY`），并把回环地址加入 `NO_PROXY`，Agent 自行设置的代理不会截走本地端点的请求。
- 模型网关条目（M6 L）：下发时只有协议与模型列表（`gateway: anthropic | responses | chat`，没有 ID 与 Key）；Runtime Agent 把地址改为本地端点的 `/m/anthropic`（Claude Code 自己接 `/v1/messages`）、`/m/responses/v1`（Codex，`wire_api=responses`）或 `/m/chat/v1`（Qwen Code 等 OpenAI 兼容的 ACP Agent），Key 改为占位值，再交给同样的适配器。调用方身份仍是实例证书，实例内不签发虚拟 Key（D-077）。`GET /v1/status` 的 `model_gateway: true` 表示 Runtime Agent 能处理这类条目（配置了代换端点）；旧版不报告，控制面不下发网关条目，租户策略开启时该实例也不下发模型供应商（只走模型网关）。何时下发见 [arch-platform.md](arch-platform.md#模型供应商与模型网关)。
- Codex 走 T3 的非 managed 分支（M6 L 阶段 4）：平台写入 `setupMode=existing`，平台下发的 `ACCESS_TOKEN` 与 `T3CODE_CODEX_LAUNCH_ARGS` 不进入 T3 进程环境（成员 / 项目绑定的同名 env 密钥照常注入，2026-10-23；`T3CODE_CODEX_LAUNCH_ARGS` 只有超级管理员在"密钥环境变量"中放行后才能作为密钥变量名，Runtime Agent 仍丢弃启用 ChatGPT Token Sharing / 个人订阅的参数，见 arch-platform.md），残留的 ChatGPT 凭据在 T3 启动前由 og-init 删除（见 arch-platform.md）；Codex 因此经 `config.toml` 的托管供应商访问本地模型端点，不使用官方 Token Sharing 地址。
- 托管的模型变量不能被覆盖（M6 L）：代换或模型网关条目写入的模型变量（Claude Code 的 `ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_API_KEY`、`ANTHROPIC_MODEL`；Codex 的 `OPENAI_API_KEY`、`OPENAI_BASE_URL`；Qwen Code 的变量带保留前缀 `OPENGENT_`）由 `runtimeagent.Expand` 保护：绑定的同名 `env` 密钥不注入（密钥文件照常写入，Runtime Agent 日志给出不含值的警告）。直接注入的供应商不托管，成员仍可用自己的 `env` 密钥覆盖（自带 Key）。绑定时的校验见 arch-platform.md。
- 控制面在下发配置前读取 Runtime Agent 的 `GET /v1/status`：`credential_proxy=ready`（已有实例证书且配置了代换端点）时不带 Key 下发、也不记录 `useModelProviderKeys`；`pending`（证书尚未兑换完成）时稍后重试，超过就绪时限按启动失败处理；字段为空（平台未配置代换端点，或旧版 Runtime 没有这项能力）时照旧直接注入。
- 下发规则（M2 V4，`domain.ModelProviderDelivery`）：供应商的 `credential_mode` 为 `substitute`（默认）或 `direct`；"允许直接注入"= 租户安全策略 `allow_direct_model_keys` 且实例所在目标能做用户隔离（`Capabilities.UserIsolation`）。直接注入方式的供应商在允许直接注入时直接注入（管理员的显式选择），否则代换；代换方式的供应商在实例能代换时代换，否则在允许直接注入时退回直接注入（旧版 Runtime、平台未配置代换端点）。两者都不满足时不下发该供应商，真实 Key 不进入实例。租户关闭"允许直接注入"前不能存在直接注入方式的供应商。

## 实例外调用方（虚拟 Key，P1）

`model_gateway.public_url` 主机上的 `/m/{protocol}/…` 不使用实例证书，以虚拟 Key 鉴权（plan §5.3，细节见 [arch-model-gateway.md](arch-model-gateway.md#虚拟-key实例外调用方p1)）：先剥离调用方凭据、Cookie、`X-Forwarded-*` 与全部 `X-OpenGent-*` 头（租户头与平台令牌不参与鉴权）；平台作用域只按 Key ID 定位租户（一个短事务，只读 `id`、`tenant_id`），再在该租户作用域内重读 Key 与成员 / 项目 / 策略状态并恒定时间比较哈希。任何失败都是同一个 `401`，不透露 Key 或租户是否存在。之后的路由、凭据与账本与实例的 `/m/` 相同（包括只开放推理端点），只在 Key 所属租户的作用域内进行。按 Key 限流（每分钟 600 次）；鉴权之前按客户端 IP 限流，鉴权失败过多的 IP 在一分钟内一律 `429`（`model_gateway.public_ip_rate_limit` / `public_auth_failure_limit` / `trusted_proxies`）。

| 变更 | 虚拟 Key |
| --- | --- |
| 吊销、轮换（旧令牌）、过期、租户策略 `allow_model_virtual_keys` 关闭 | `401`（提交后的下一个请求） |
| 成员账号或租户成员关系停用、移出项目、项目归档、租户暂停 | `401`；停用、移出与归档同时吊销 Key |
| 绑定的实例删除（进入 `delete_pending` 及之后）或转给他人 | `401` |
| 路由组停用、项目移出路由组、Key 的模型名 / 路由组限制之外 | `404`（与不存在的模型相同） |
