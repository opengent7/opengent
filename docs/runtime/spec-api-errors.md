# 平台 API 错误码

> 状态：有效
> 最后核对：2026-12-18（基线提交 211d970d；补充 4 个生命周期失败原因）
> 关联代码：`server/internal/pkg/errs/`、`server/internal/i18n/locales/`、`server/internal/http/`、`server/internal/gateway/`、`server/internal/service/`

## 响应格式

所有平台 API（`/api/v1/*`）与 Gateway 在实例域名上的错误使用同一格式：

```json
{ "error": { "code": "QUOTA_EXCEEDED", "message": "已超出配额", "details": { "scope": "member", "quota": "running_instances", "limit": 2 }, "request_id": "9f86d081884c7d65" } }
```

- `code` 是稳定的大写常量，永不翻译；客户端与 SDK 只按 `code` 判断。
- `message` 按请求的 `Accept-Language`（`zh-CN` 默认、`en-US`）本地化，只用于展示，不要解析。
- `details` 是可选的结构化补充，键名见下表。
- 跨租户或无权看到的资源一律 `NOT_FOUND`，不泄露资源是否存在；能看到但角色不足时 `PERMISSION_DENIED`。

## 错误码

全部错误码同时登记在 `openapi.yaml` 的 `ErrorCode` 枚举中（测试保证与 `internal/pkg/errs` 一致），SDK 的错误码常量由它生成；`error.code` 字段本身不限定为该枚举，客户端应容忍未知的新错误码。

| code | HTTP | 含义 | 常见 `details` |
| --- | --- | --- | --- |
| `INVALID_ARGUMENT` | 400 | 参数不合法（含 `page_token`、请求体字段） | `field` |
| `UNAUTHENTICATED` | 401 | 未登录、Access Token 无效或会话已吊销；Gateway 上缺少平台层凭据、票据无效或已使用 | — |
| `PERMISSION_DENIED` | 403 | 能看到资源但无权执行；管理员连接他人实例；只有 Cookie 的跨源写请求（含端口预览 `og_pv` Cookie 的跨源状态变更请求与跨源 WebSocket 握手） | `action`；模型 API Key 另带 `reason`：`model_virtual_keys_disabled`、`personal_token`（个人 API Token）、`project_admins_only`（签发人范围）、`tenant_admin_required`（放开项目的签发人范围）；为实例选择 Agent 版本而租户不允许时 `reason=member_version_choice_disabled` |
| `NOT_FOUND` | 404 | 资源不存在，或调用者看不到（跨租户、不是项目成员、不是实例所有者经 Gateway 访问） | `resource` |
| `CONFLICT` | 409 | 唯一性冲突（同名、同类型的模型供应商等） | `field` |
| `INVALID_STATE` | 409 | 当前状态不允许该操作（实例状态矩阵、项目已归档、实例所在节点正在排空时启动 / 唤醒 / 重试、未设置默认 Runtime 版本、项目内仍有实例） | `state`、`project_status`、`node_id` 与 `node_status`（`draining`）、`instances`、`instance_classes`（提高租户最低沙箱等级时低于该等级的规格）；Agent 制品另带 `reason`：`version_not_verified`（平台开关 `fetch_verified_only` 时为未验证的版本拉取或上传）、`tenant_override_not_allowed`（平台不允许时租户改 Agent CLI 来源） |
| `OPERATION_IN_PROGRESS` | 409 | 实例已有进行中的变更类操作 | `state` |
| `QUOTA_EXCEEDED` | 422 | 超出配额：租户、项目或成员级 | `scope`（`tenant` / `project` / `member`）、`quota`（`instances`、`running_instances`、`cpu_cores`、`memory_gib`、`storage_gib`）、`limit`（该配额自身的单位） |
| `RATE_LIMITED` | 429 | 请求过于频繁（登录 IP 与全局邮箱失败限流、登出 / 无效或空 Refresh Token 限流、注册与邮箱验证限流、邀请预览与接受限流、OIDC 回调 / 完成 / 验证限流、MCP OAuth 回调限流、镜像仓库令牌限流、原生令牌兑换限流、按用户修改密码限流、服务账号限流、每实例 WebSocket 上限） | `retry_after_seconds`（认证、公开回调、邀请与仓库令牌，伴随 `Retry-After` 响应头）、`limit`（WebSocket） |
| `UNAVAILABLE` | 503 | 服务暂不可用（数据库、控制面不可达、未配置密钥主密钥） | — |
| `PAYLOAD_TOO_LARGE` | 413 | 请求体超过 `http.max_body_bytes`（默认 1 MiB） | `limit_bytes` |
| `INTERNAL` | 500 | 服务器内部错误；用 `request_id` 排查 | — |
| `INVALID_CREDENTIALS` | 401 | 邮箱或密码错误 | — |
| `INVALID_CURRENT_PASSWORD` | 400 | 修改密码时当前密码错误（不用 401，避免客户端误以为令牌过期） | — |
| `ACCOUNT_LOCKED` | 403 | 已认证修改密码（`PUT /me/password`）连续失败后临时锁定（未认证登录 `POST /auth/login` 锁定期间统一返回 `401 INVALID_CREDENTIALS` 防枚举） | `retry_after_seconds` |
| `ACCOUNT_DISABLED` | 403 | 账号已停用 | — |
| `SSO_REQUIRED` | 403 | 已验证域名要求使用租户 SSO（超级管理员豁免） | `tenant_slug` |
| `PASSWORD_CHANGE_REQUIRED` | 403 | 必须先修改初始密码 | — |
| `WEAK_PASSWORD` | 400 | 新密码不符合要求 | — |
| `TENANT_SUSPENDED` | 403 | 租户已停用 | — |
| `INVITATION_INVALID` | 410 | 邀请无效、过期、已使用或已吊销 | — |
| `INSTANCE_WAKING` | 503 | 实例正在启动或唤醒，带 `Retry-After: 3`，客户端稍后重试 | `instance_id`、`state` |
| `INSTANCE_STOPPED` | 409 | 实例已停止，需要手动启动（不会自动唤醒） | `instance_id`、`state` |
| `EGRESS_APPROVAL_REQUIRED` | 403 | 项目管理员添加的出站放行规则超出租户白名单，或保存 Gateway 代理模式远程 MCP 时目标地址未获租户已批准放行规则覆盖，需租户管理员审批 | 规则创建带 `private`（是否为私有地址段）；Gateway 代理 MCP 校验带 `domain`、`port` |
| `MODEL_GATEWAY_PLUGIN_DISABLED` | 409 | 模型网关插件没有对本租户启用：不能新建或修改它的连接（连接保留，可以删除）。模型网关路径 `/m/` 上路由组的成员都因插件不可用被跳过时，按客户端协议返回 `403` 与同一错误码 | `plugin_key` |
| `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED` | 409 | 平台禁止了该模型网关插件（或部署以 `plugin_digest_mismatch=disable_plugin` 运行且该插件摘要校验失败）：租户不能启用，也不能新建或修改它的连接 | `plugin_key` |
| `MODEL_GATEWAY_DEDICATED_NOT_ALLOWED` | 409 | 连接不能启用专属后端级别的管理：平台没有允许该插件这样做，或连接指向平台自带的后端（例如自带的 Sub2API） | `reason`：`platform_disallowed`、`bundled_backend` |
| `MODEL_GATEWAY_BACKEND_SHARED` | 409 | 其他租户的连接指向同一个后端，不能使用专属后端级别的管理（只说明是否冲突，不透露是哪个租户） | — |
| `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE` | 409 | 连接当前不具备该操作需要的管理能力（例如托管轮换推理 Key 需要的 `tokens.issue`） | `capability`；`reason`：`not_offered`、`tier_unavailable`、`credential_scope_missing`、`shared_backend` 等 |
| `CONTINUATION_EXPIRED` | 400 | 只出现在模型网关 `/m/responses/` 的协议错误中：`previous_response_id` 没有本调用方可用的 continuation 绑定——未知、已过期、属于其他实例 / 虚拟 Key / 成员 / 项目 / 租户（不区分原因，不泄露是否存在），回复没有被上游保存（`store: false`）、经协议转换产生或经外部连接产生（外部后端不保证继续请求回到保存回复的上游账户，不登记绑定；租户管理员确认 New API / Sub2API 连接 `single_upstream_account` 后例外），或连接已改指向另一个后端。客户端需要新建会话，Gateway 不回退到其他连接或最新发布版本 | — |
| `CONTINUATION_REVOKED` | 403 | 只出现在 `/m/responses/`：绑定的路由组已停用或不再允许实例项目、连接 / 账户 / 目录条目停用、插件对租户不可用，或绑定的成员现在需要协议转换。撤销优先于旧发布版本，不改发到其他连接；恢复后同一 continuation 可以继续 | — |
| `CONTINUATION_UNSUPPORTED` | 400 | 只出现在 `/m/responses/`：请求带有 `conversation`（上游会话对象），模型网关不支持；或 `previous_response_id` 绑定在不提供有状态 continuation 的连接上（外部连接 2026-10-25 之前登记的绑定，或租户管理员已撤销 `single_upstream_account` 确认的 New API / Sub2API 连接上的绑定），不发往后端。改用 `previous_response_id`（自有连接）或发送完整输入 | — |
| `T3_POLICY_BLOCKED` | 403 | 平台与租户 T3 策略冲突、禁用远程客户端或实例尚未确认策略代次。核对策略预览和运行端应用回执后重试 | `reason`、`conflicts`、`remediation` |
| `POLICY_DENIED` | 403 | 请求在模型网关 `/m/` 派发上游之前命中租户级声明式策略规则的 `deny` 动作（D-127）；响应仅返回固定错误码与静态提示，不回显提示词或请求正文 | — |
| `INSTANCE_WAKE_FAILED` | 409 | 访问触发的唤醒没有成功：被拒绝（配额不足、项目已归档、节点正在排空），或唤醒操作在节点上失败 | `instance_id`、`state`、`reason`（`QUOTA_EXCEEDED`、`INVALID_STATE` 或失败原因码）、`message` |
| `INSTANCE_UNAVAILABLE` | 409 | 实例处于不可访问状态（含休眠实例被动访问与 `:connect?wake=false`，D-141；以及失败、删除中），或未能响应 | `instance_id`、`state`（被动访问休眠实例时为 `hibernated`） |
| `IMAGE_SPEC_INVALID` | 400 | 自定义镜像的结构化规范没有通过校验（D-081） | `violations`（`[{field, message}]`，`field` 如 `apt[2]`、`env.FOO`、`files[0].path`） |
| `IMAGE_IN_USE` | 409 | 自定义镜像仍被实例使用或待切换，不能删除 | `instances`（实例数） |
| `BUILD_SERVICE_UNAVAILABLE` | 503 | 部署没有开启镜像构建服务（`image_build.enabled`） | — |
| `IMAGE_NOT_READY` | 409 | 发布修订时，修订在已发布的 Runtime 版本上还没有成功的构建（扫描、验证尚未通过或构建失败） | `revision`、`build_status`（最近一次构建的状态，没有构建时为空）、`build_id` |
| `IMAGE_SCAN_BLOCKED` | 409 | 发布修订时，最近一次构建被漏洞扫描策略阻断（可由租户管理员豁免，或重新扫描） | `revision`、`build_id` |
| `IMAGE_APPROVAL_REQUIRED` | 409 | 项目自用镜像的修订还没有被租户管理员批准，不能发布；租户镜像策略关闭"审批前可构建"时也不能构建或重新扫描 | `revision`、`approval_status`、`reason`（`build_before_approval_disabled`） |
| `ADDRESS_NOT_ALLOWED` | 400 | 管理员配置的出站地址指向任何规则都不能放行的目标（详见根目录 `AGENTS.md`「Non-Enforceable Security & Isolation Red Lines」）：云元数据地址与主机名（`169.254.169.254`、`metadata.google.internal`、`fd00:ec2::254`、阿里云 `100.100.100.200` 等）、链路本地、未指定或组播地址，含十进制 / 八进制 / 十六进制等数字写法与 IPv4 映射的 IPv6。适用于模型供应商 `base_url`、模型网关连接地址、沙箱平台地址、K8s API Server、SSH 安装主机与 OIDC issuer；回环与内网地址按各接口原有规则处理 | `field` |
| `OBJECT_STORAGE_NOT_CONFIGURED` | 409 | 操作需要对象存储而部署没有配置：把平台的"Agent CLI 来源"从 `image` 改为 `package`（配置好对象存储后重试） | `field`（`cli_source`） |
| `SKILL_SCAN_BLOCKED` | 409 | Skill 静态安全扫描检出高危风险且租户高危 Skill 处置策略为「阻断发布与下发」（D-134），禁止发布或上传该版本 | `field`（`package`）、`scan_status`（`high`）、`score`、`findings_count` |
| `MCP_SCAN_BLOCKED` | 409 | `stdio` MCP Server 静态安全扫描检出高危风险且租户高危 `stdio` MCP 处置策略为「阻断保存与下发」（D-134），禁止创建或更新该配置 | `field`（`stdio`）、`scan_status`（`high`）、`score`、`findings_count` |
| `PROVIDER_PLUGIN_NOT_ALLOWED` | 403 | 尝试安装的 Magpie / OpenCode 供应商插件未在平台审批通过的白名单（`provider_plugin_allowed_specs`，D-134）中，或平台/租户未开启 D-129 插件总闸门；也适用于 `#31` 社区订阅插件未经精确摘要批准或审批已撤销/漂移（D-144） | `field`（`spec` / `integrity`）、`reason`（`allowlist` / `platform_disabled` / `tenant_disabled` / `integrity_mismatch` / `approval_revoked` / `digest_changed`） |
| `EPHEMERAL_ACTION_NOT_ALLOWED` | 409 | 临时验证或评测实例（`data_class=ephemeral`，D-144）禁止执行手动快照、周期快照、归档或所有权转移等持久化操作 | `instance_id`、`data_class` |
| `DATA_CLEANUP_REQUIRED` | 409 | 临时实例清理巡检达到有界重试上限后仍无法确认底层 Provider 已清除计算资源与卷（D-144）；保留记录与配额直至清理复核通过 | `lease_id`、`provider_handle`、`attempts` |
| `SUBSCRIPTION_PROVIDER_NOT_ALLOWED` | 403 | 平台开关 `allow_subscription_providers` 或租户开关 `model_gateway_subscription_providers` 未开启（D-129 / D-145），禁止创建或操作原生订阅连接（`chatgpt` / `copilot`） | `reason`（`platform_disabled` / `tenant_disabled`） |
| `DEVICE_SIGNIN_EXPIRED` | 410 | 原生订阅设备码或 PKCE 登录会话已过期，需重新发起登录 | — |
| `DEVICE_SIGNIN_UNAVAILABLE` | 503 | 上游未开启或暂不提供设备码登录（如 ChatGPT 工作区未启用设备码），可改用 PKCE 回调 URL 兜底登录 | — |
| `UPSTREAM_ACCOUNT_REVOKED` | 409 | 上游订阅账户的 OAuth 凭据已失效或被吊销（不使用 401，避免触发管理端会话退出），需重新登录恢复 | — |
| `SESSION_CHANGED` | 409 | `/auth/refresh` 或 `/auth/logout` 传入的 `expected_sid` 与浏览器 `__Host-og_refresh` Cookie 所属会话族不符；不吊销、不轮换、不写 Cookie，提示客户端同步当前同源账号 | — |
| `CREDENTIAL_REBIND_REQUIRED` | 409 | 跨目标修改供应商地址、切换外部插件或探测非授权目标地址时尝试复用已存只写凭据（D-150），或试图将已绑定其他目标的 `secret_id` 复用到新地址 | `fields`、`account_ids`、`reason` |
| `CLIENT_POLICY_BEHIND` | 409 | 客户端当前加载的平台或租户 T3 `ManagedPolicy` 摘要落后于最新策略基线，需刷新或重启实例加载新策略 | `desired_digest`、`applied_digest` |
| `CLIENT_UPGRADE_REQUIRED` | 409 | 客户端声明的版本号（`X-OpenGent-Client-Version`）低于目标实例 Runtime 要求的最低客户端版本（`min_client_version`），需升级客户端后再连接 | `client_version`、`min_client_version` |
| `RUNTIME_UPGRADE_REQUIRED` | 409 | 实例当前运行的 Runtime 镜像缺少受控能力或版本不满足操作前提（如回滚目标版本缺少已执行的 T3 V2 SQLite 迁移记录），需先升级或选择兼容 Runtime | `runtime_version_id`、`reason`、`unknown_migrations` |

## 实例操作失败原因

实例进入 `failed` 时，`status_reason` 与操作的 `error_code` 记录原因（不是 HTTP 错误码）：

| 原因 | 含义 |
| --- | --- |
| `NO_CAPACITY` | 项目可用的机器中没有 Ready、防火墙健康、未封锁且剩余资源足够的节点（启动 / 唤醒为原节点剩余资源不足），或 K8s / K3s 集群中实例的 Pod 不能被调度；在等待 `lifecycle.schedule_timeout`（默认 10 分钟，K8s 模式 A 为 Operator 的 `scheduleTimeout`）后仍是如此才失败，等待期间操作的 `waiting_reason` 为 `NO_CAPACITY` 或 `UNSCHEDULABLE`（`spec-instance-state-machine.md`"调度"） |
| `CANCELLED` | 等待容量的创建、重试、启动或唤醒被 `POST /operations/{operation}:cancel` 取消；只有创建与重试的实例进入 `failed`，启动、唤醒的实例回到 `stopped` / `hibernated`，操作的 `error_code` 均为 `CANCELLED` |
| `NODE_UNAVAILABLE` | 节点未连接，指令多次发送失败 |
| `NODE_OPERATION_FAILED` | 节点执行失败（拉取镜像、建卷、启动容器等），`status_message` 带节点给出的说明 |
| `NODE_TIMEOUT` | 节点未在时限内回报结果 |
| `RUNTIME_NOT_READY` | 容器已启动，但 Runtime Agent 未接受配置或 T3 未在时限内就绪 |
| `SESSION_REVOKE_FAILED` | 启动前未能在时限内吊销权限变更遗留的 Runtime 会话；保留待撤销标记，重试成功后才允许启动 T3 |
| `NODE_REMOVED` | 实例所在节点已被移除 |
| `SNAPSHOT_FAILED` | 快照未完成（打包、上传、节点或 Runtime Agent 不可达）；手动快照时实例回到原状态，重建时实例转 `failed` 且未删除数据。原因见快照记录的 `error` |
| `DATA_NOT_PROTECTED` | 重建无法保全当前数据而被拒绝（D-079）：实例原为 `failed`、无法创建重建前快照且没有可恢复快照，或原沙箱的卷会随它删除；没有删除任何数据，需管理员人工导出或修复 |
| `SNAPSHOT_FALLBACK_NOT_CONFIRMED` | 原为 `failed` 的沙箱做不出重建前快照、可以从历史快照恢复，但租户安全策略 `rebuild_snapshot_fallback=require_confirmation` 而请求没有确认；没有删除任何数据，再次发起 `:rebuild` 并带 `confirm_snapshot_fallback=true` 后从快照恢复到新卷 |
| `RESTORE_FAILED` | 重建时未能在新卷上恢复快照（快照不可用、下载或解密失败、Runtime Agent 未接受）；可以再次重建 |
| `POOL_GRANT_REVOKED` | 实例尚未放置到节点时，所在平台资源池目标已不再授权给该租户；重建实例以迁移到其他目标 |
| `REGISTRY_SECRET_FORBIDDEN` | 节点拒绝使用镜像仓库凭据拉取镜像（凭据不允许用于该节点或目标），直接失败不重试 |
| `IMAGE_PREPARE_FAILED` | 节点准备镜像失败（拉取、校验或解包），按重试策略重试后仍失败 |
| `INSTANCE_NOT_FOUND` | 仅作为操作的 `error_code`：执行期间实例已不存在，操作以失败结束 |
| `INSTANCE_CLASS_DELETED` | 实例尚未放置到节点时，其规格已被删除，无法确定可用的目标类型；需用现有规格重新创建实例。已放置的实例不受影响，重试时回到原节点 |

## 维护规则

- 新增错误码时同时：在 `errs` 登记 HTTP 状态；在 `i18n/locales/zh-CN.toml` 与 `en-US.toml` 补齐 `error.<CODE>`（测试检查每个错误码都有中英文文案）；在 `openapi.yaml` 相关接口的描述中列出；更新本表。
- 已发布的错误码不改名、不改语义。
