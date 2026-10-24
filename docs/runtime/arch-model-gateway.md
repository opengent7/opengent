# 模型网关

> 状态：有效
> 最后核对：2026-10-25（外部连接的对账报告（PR E.6）：`GET …/reconciliation`、内部端点的 op `usage.reconcile`、`domain.Reconcile` 的比对规则与上限，只读、从不更正账本）。此前同日（外部连接的专属后端级别（PR E.5）：平台按插件的“允许专属管理”、租户输入连接名确认、平台自带 Sub2API 的排除（`model_gateway.bundled_sub2api_urls`）与跨租户唯一性检查（主机比较键、后端报告的对外地址，只返回是否冲突），控制面随调用确认隔离（`dedicated: true`）；CLIProxyAPI 凭据列表上的账户 / 水位 / 请求数，Sub2API 分组的账户 / 分组 / 管理员用量请求明细，New API 渠道与全局用量 / 分组；`GET …/external-accounts`；CLIProxyAPI 的地址级连续失败上限；迁移 `20261025030000_model_gateway_dedicated_management.sql`；connector 版本 CLIProxyAPI / Sub2API 1.2.0、New API 1.3.0；同日New API 的 self 级别读取（PR E.4）：普通用户 PAT 的钱包额度（`user_quota`）、用量聚合与最近的消费日志（按 `request_id` / `token_name` 筛选）、价格与分组倍率、分组与可用模型（`GET …/external-routes`）；New API connector 1.2.0；同日外部连接的管理级别与级别探测（PR E.3）：连接的 `management_scope`（none / self，dedicated 暂拒绝）、保存管理凭据时经 Gateway 探测后端身份（New API `GET /api/user/self`）、`:check-management`、`ok` 时具备 self 级别、401 / 403 分别熔断凭据 / 单项操作、`llm_attempts.backend_trace_id`（New API `X-Oneapi-Request-Id`、Sub2API `X-Client-Request-ID`），迁移 `20261025020000_model_gateway_management_scope.sql`；同日外部连接的管理通道（plan §6.1.1，PR E.2：框架与 inference 级别）：管理级别与统一能力词表、`GET …/capabilities`、内部端点 `/internal/model-gateway/manage`、管理凭据只经管理端点解密、带允许列表的管理客户端、熔断与版本门、New API 令牌额度与 Sub2API 额度 / 用量 / 倍率的后端上报读取、Admin Web“额度与用量”卡片；三个 connector 版本 1.1.0）。此前 2026-10-24（模型网关的管理员开关（D-084：第 91、92、148、150、151、152、155 项，默认值保持原行为，迁移 `20261024180000_model_gateway_switches.sql`）：插件的租户默认值、`model_gateway.plugin_digest_mismatch`、模型网关平台设置、签发人范围与每人上限、推理强度取舍方向；同日已确认默认做法的管理员开关：没有路由组的协议 `model_gateway_unrouted_keys`；同日模型同步的连接级开关（确认事项 47）：`disable_on_empty_list` 与 `notify_email`，截断保护不可配置，迁移 `20261024120000_relay_and_model_sync_switches.sql`；同日协议转换按模型家族限定推理强度，不向上游发送它不接受的取值（`translate/effort.go`）；允许列表之外被拒的端点计数 `opengent_model_gateway_endpoint_blocked_total` 与节流日志，`model_gateway.metrics_listen_addr`；同日 `/m/` 端点允许列表（实例与虚拟 Key 都只开放推理端点）；虚拟 Key 入口鉴权前的按 IP 限流、未知 ID 负缓存、只读定位事务，服务账号 Key 的吊销与签发 / 吊销的行锁；同日虚拟 Key（P1）：实例外推理入口 `model_gateway.public_url`、两段鉴权、签发 / 轮换 / 吊销接口与租户策略，迁移 `20261024090000_model_virtual_keys.sql`；同日运维：升级 / 回滚实测脚本；插件目录：manifest 摘要构建期生成、启动校验，平台允许 / 禁止与租户启用，停用插件的成员被路由跳过（`plugin_disabled`），迁移 `20261024010000_model_gateway_plugins.sql`）。此前 2026-10-23（模型目录定期同步与上游下线自动停用；同日外部连接的协议转换位置（`conversion`）；同日成员自定义的 ACCESS_TOKEN 照常注入，只拦截平台下发的同名变量；同日LLM 用量费用对各可见角色返回、报表分页）。此前 2026-10-22（租户策略开启时只走模型网关、无路由组不下发模型与 `no_model_route` 警告；同日三个外部 connector 放行成员流量、Sub2API 按需部署与真实冒烟；同日模型发现 `…/upstream-models`；同日连接测试 `:test`；同日T3 模型网关能力变量与标题生成模型归一化；同日基线提交 8a6a8a8；M6 L 阶段 0–4 与阶段 5 的 Admin Web、Helm 配置项与发布检查）
> 关联代码：server/internal/modelgateway/、server/internal/gateway/modelgateway.go、server/internal/gateway/modelgateway_metrics.go、server/internal/gateway/credential.go、server/internal/app/gateway.go、server/internal/config/config.go、server/internal/service/model_route.go、server/internal/service/model_gateway.go、server/internal/service/model_route_group.go、server/internal/service/model_gateway_instance.go、server/internal/service/credential.go、server/internal/service/llm_usage.go、server/internal/service/llm_usage_report.go、server/internal/domain/model_gateway.go、server/internal/domain/llm_cost.go、server/internal/store/migrations/20261021180000_model_gateway.sql、server/internal/store/queries/model_gateway.sql、server/internal/store/queries/model_route_group.sql、server/internal/runtimeagent/model.go、server/api/openapi.yaml、admin-web/src/features/model-gateway/、admin-web/src/features/usage/、deploy/helm/opengent/、deploy/compose/docker-compose.yml、server/internal/gateway/modelgateway_probe.go、server/internal/gateway/modelgateway_probe_client.go、server/internal/store/migrations/20261023110000_model_gateway_conversion.sql、server/internal/service/model_gateway_sync.go、server/internal/domain/model_sync.go、server/test/model_gateway_sync_options_integration_test.go、server/internal/lifecycle/queue.go、server/internal/store/migrations/20261023130000_model_gateway_model_sync.sql、server/internal/modelgateway/catalog/、server/internal/tools/mgdigest/、server/internal/service/model_gateway_plugin.go、server/internal/domain/model_gateway_plugin.go、server/internal/http/handler/model_gateway_plugin.go、server/internal/store/queries/model_gateway_plugin.sql、server/internal/store/migrations/20261024010000_model_gateway_plugins.sql、admin-web/src/features/model-gateway/components/PluginsPage.tsx、admin-web/src/features/platform/components/ModelGatewayPluginsPage.tsx、server/internal/gateway/modelkey.go、server/internal/service/model_virtual_key.go、server/internal/domain/model_virtual_key.go、server/internal/domain/model_gateway_switches.go、server/internal/service/model_gateway_settings.go、server/internal/store/queries/model_gateway_switches.sql、server/internal/store/migrations/20261024180000_model_gateway_switches.sql、server/test/model_gateway_switches_integration_test.go、admin-web/src/features/platform/components/ModelGatewaySettingsCard.tsx、admin-web/src/features/platform/components/PluginSwitches.tsx、server/internal/auth/virtual_key.go、server/internal/store/queries/model_virtual_key.sql、server/internal/store/migrations/20261024090000_model_virtual_keys.sql、admin-web/src/features/model-keys/、server/internal/modelgateway/management.go、server/internal/modelgateway/connector/management.go、server/internal/modelgateway/connector/newapi/management.go、server/internal/modelgateway/connector/sub2api/management.go、server/internal/gateway/modelgateway_manage.go、server/internal/service/model_gateway_management.go、server/internal/domain/model_gateway_management.go、admin-web/src/features/model-gateway/components/ExternalUsageCard.tsx、server/internal/store/migrations/20261025020000_model_gateway_management_scope.sql、admin-web/src/features/model-gateway/components/ManagementScopeStatus.tsx、server/internal/modelgateway/connector/newapi/newapitest/fake.go

模型网关让实例内的 Agent 经租户发布的**路由组**使用模型：成员不持有任何上游 Key，Gateway 按对外模型名解析路由、在自有内核与外部后端之间失败切换，并按请求记账。实施方案与剩余工作见 [plan-model-gateway-plugins.md](../design/plan-model-gateway-plugins.md)；决策见 D-057、D-059、D-076、D-077、D-078。单连接的凭据代换（`/p/`）见 [arch-gateway-auth.md](arch-gateway-auth.md#模型凭据代换端点d-057)，账本口径见 [spec-usage-metering.md](spec-usage-metering.md#模型请求)，管理员操作见 [guide-admin-tenant.md](guide-admin-tenant.md#模型网关与模型路由组)。

## 架构

- **插件挂在代换监听上（D-077）。** 模型网关编入 `cmd/gateway`，与 `/p/` 共用代换端点的监听（`tunnel.credential_listen_addr`，Helm / Compose 端口 8446）、mTLS（只接受实例证书）、`secrets.master_key` 与按实例限流（两者合计每分钟 600 次）。不新增进程。部署开关 `model_gateway.enabled` 默认关闭：关闭时 `/m/` 下任何路径都返回与未知路径相同的 `404`，不鉴权、不记账。
- **`/p/` 与 `/m/`。** `/p/{供应商 ID}/…` 是单连接代换：按供应商 ID 写入真实 Key 后直通，不读正文、无路由与 Token。`/m/{protocol}/…` 是模型网关：`protocol` 为 `anthropic`（Anthropic Messages，`v1/messages`）、`chat`（Chat Completions，`v1/chat/completions`）或 `responses`（OpenAI Responses，`v1/responses`），其他取值 `404`。
- **端点允许列表（`wire.AllowedEndpoint`）。** `/m/` 只开放推理端点，方法必须是 `POST`、协议段之后的路径逐字相同：`anthropic` 为 `v1/messages`、`v1/messages/count_tokens`；`chat` 为 `v1/chat/completions`；`responses` 为 `v1/responses`、`v1/responses/compact`。其他方法与路径（Batches、Files、Fine-tuning、模型列表、已存 Responses 的读取 / 取消 / 删除、多余的斜杠或 `.` 段等）在鉴权与调用上游之前 `404`（按协议的错误格式，不记账）。上游凭据是租户共享的账户，这些端点会读到或改动其他成员的数据，因此实例证书与虚拟 Key 两个入口都按同一份列表限制；外部 connector 与协议转换只会收到这些端点。
- **正文边界（D-076、D-078）。** 只在 `/m/` 路径、只在本请求的内存中读取与改写正文：`modelgateway/meter` 提取白名单元数据（请求的 `model`、`stream`；响应的 `id`、`model`、`usage`、终止原因），`modelgateway/translate` 做跨协议转换，会话粘连只保存会话前缀的 SHA-256 摘要。正文与由正文派生的内容不进入日志、事件、错误、审计与账本。

- **调用方身份。** 实例流量的身份是实例证书（D-077），实例内只有占位凭据，不签发虚拟 Key；实例外调用方（本地客户端、脚本、服务账号）用虚拟 Key 经独立的推理入口调用（P1，见“虚拟 Key”）。
- **插件。** `modelgateway.Plugin` 由插件目录（`modelgateway/catalog`）按 `plugin_key` 注册：自有内核 `opengent`（`modelgateway/native`，基于 Magpie fork，来源与同步记录见 `server/internal/modelgateway/UPSTREAM.md`）与三个外部 connector `cliproxyapi`、`new-api`、`sub2api`（`modelgateway/connector/*`，进程内实现，不另起 worker）。manifest 摘要、平台允许 / 禁止与租户启用见“插件目录”；签名尚未实现。

```mermaid
flowchart LR
  A[Agent CLI] -->|回环端点 + 占位凭据| RA[Runtime Agent]
  RA -->|mTLS 实例证书 /m/{protocol}| GW[Gateway 代换监听]
  GW --> R[鉴权 → 路由组发布版本 → 候选]
  R --> N[自有内核 opengent] --> U[上游供应商]
  R --> C[外部 connector] --> X[CLIProxyAPI / New API / Sub2API]
  GW --> L[(llm_attempts / llm_usage_events)]
```

## 插件目录

插件只能是编译进 Gateway 的四个插件（D-082），不加载外部代码；目录描述它们并决定每个租户能用哪些。

- **manifest 与兼容性记录。** 每个插件的 manifest（`plugin_key`、版本、`plugin_kind`、契约 `og-model-gateway-plugin-v1`、`connection_mode`、能力与可选能力、凭据用途、协议、`backend_compatibility_ref`、锁定的后端版本）由插件代码给出；它引用的兼容性记录 `server/internal/modelgateway/catalog/compatibility/<plugin_key>.json` 记录来源与许可证（自有内核为 Magpie 上游、fork 与提交）、锁定的后端版本（tag、提交、带摘要的镜像）、已验证能力、已知情况（稳定的 `code` + 英文摘要，界面按 `code` 本地化）与验收日期。
- **摘要。** `sha256` 是 manifest（该字段置空）与兼容性记录组成的规范 JSON（对象键排序、无多余空白）的 SHA-256。构建期由 `go run ./internal/tools/mgdigest`（`make gen` 的一步）写入 `catalog/digests_gen.go` 并提交；控制面（`catalog.LoadWithPolicy`）与 Gateway（`catalog.New`）启动时重新计算并比对，任一插件不一致、缺少摘要、多出摘要、兼容性记录缺失或与 manifest 矛盾（插件不同、锁定版本与 manifest 的 `backend_versions` 不一致、验证了未声明的能力、契约版本不同）时拒绝启动（fail closed）。改动 manifest 或兼容性记录而没有 `make gen` 时，CI 的生成代码一致性检查与单元测试都会失败。
- **摘要不一致时的处理（D-084 第 92 项）。** 部署配置 `model_gateway.plugin_digest_mismatch`（控制面与 Gateway 读同一个变量，Helm `modelGateway.pluginDigestMismatch`）：`fail`（默认）即上面的拒绝启动；`disable_plugin` 时摘要不一致或缺少摘要的插件不拒绝启动，而是对**所有租户**停用——控制面目录中该插件 `integrity = digest_mismatch`（平台视图另带 `built_digest`），租户视图 `available = false`、`unavailable_reason = digest_mismatch`，不能启用、不能新建或修改它的连接（`409 MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），连接测试按停用处理；Gateway 不注册该插件，路由时把它的成员按插件不可用跳过（原因 `digest_mismatch`，都被跳过时 `403 MODEL_GATEWAY_PLUGIN_DISABLED`）。两个进程各写一条 Error 日志 `model gateway plugin disabled: manifest digest mismatch`（插件、本进程摘要、构建期摘要），Gateway 另有指标 `opengent_model_gateway_plugin_digest_mismatch{plugin_key} = 1`（`model_gateway.metrics_listen_addr`）。兼容性记录缺失或与 manifest 矛盾、多出未注册插件的摘要以外的结构性错误仍拒绝启动；状态只在进程内存中，重新构建发布后自动恢复。
- **平台登记与允许 / 禁止。** `model_gateway_plugins`（平台表，不属于租户、不启用 RLS，应用账号不能删除）为四个插件各一行，资源 ID 固定（`mgp_00000000000000000000000001` 起，依次为 `opengent`、`cliproxyapi`、`new-api`、`sub2api`），`platform_status` 默认 `allowed`。超级管理员经 `POST /platform/model-gateway/plugins/{id}:allow|:deny` 修改（`PlatformManageCatalog`，跨租户审计 `allowModelGatewayPlugin` / `denyModelGatewayPlugin`，参数带 `changed`）。
- **租户启用。** `tenant_model_gateway_plugins`（`tenant_id` + `plugin_id`，FORCE RLS）保存租户的设置；没有记录时取平台的**租户默认值** `model_gateway_plugins.tenant_default_status`（出厂与迁移回填为 `opengent` 启用、外部 connector 停用，即 `domain.GatewayPluginDefaultStatus`）。超级管理员经 `POST /platform/model-gateway/plugins/{id}:set-tenant-default`（`{"tenant_default_status": "enabled|disabled"}`，D-084 第 91 项）修改：没有为该插件写过设置的租户（平台视图 `tenants_using_default`）从下一个请求起按新默认值启用或停用，写过设置的租户不受影响，平台禁止仍优先；幂等，跨租户审计 `setModelGatewayPluginTenantDefault`（参数带 `previous`、`changed` 与受影响的租户数）。租户视图另带 `default_status`。迁移为已有某插件连接的租户写入该插件 `enabled`，升级后原有连接照常工作。租户管理员经 `POST /model-gateway/plugins/{id}:enable|:disable` 修改（同步 200，幂等，审计 `enableModelGatewayPlugin` / `disableModelGatewayPlugin`，参数带 `previous_status` 与 `changed`）；启用与平台的允许 / 禁止在同一插件行上串行（`FOR SHARE`），平台禁止时启用返回 `409 MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`，停用总是允许。
- **可用与有效能力。** 插件对租户可用 = 平台允许且租户启用（平台禁止优先作为原因）。`GET /model-gateway/plugins`（租户管理员）返回每个插件的 manifest、兼容性记录、平台状态、租户状态与来源（`default` / `tenant`）、是否可用及原因（`tenant_disabled` / `platform_denied`）、本租户该插件的连接数与有效能力：有效能力 = manifest 声明（`capabilities` ∪ `optional_capabilities`）∩ 兼容性记录的已验证能力 ∩ 租户可用，逐项给出 `supported` 或 `unsupported` 与原因（`not_verified` / `tenant_disabled` / `platform_denied`），不以空列表表示不支持（`domain.EffectiveGatewayCapabilities`）。超级管理员的 `GET /platform/model-gateway/plugins` 另带有该插件连接的租户数。
- **不可用的效果。** 不能新建或修改该插件的连接（`409 MODEL_GATEWAY_PLUGIN_DISABLED`，平台禁止时 `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），删除不受限制；连接测试、模型发现与模型同步按连接停用处理（`disabled`）；`/m/` 解析路由时跳过该插件连接的成员（每个被跳过的成员记一条 Info 日志 `model gateway route member skipped`，带连接、插件与原因），还有其他候选时照常路由，没有时请求以 `403 MODEL_GATEWAY_PLUGIN_DISABLED` 结束，账本记 `denied` / `plugin_disabled`，不调用上游、没有尝试记录。每次请求查库，启停在提交后的下一个请求生效，已开始的流不切断；连接、账户、目录、路由组、发布版本与账本都保留，重新启用即恢复。
- **Admin Web。** 租户区“配置 → 模型网关插件”（`/t/{tenant}/config/model-gateway-plugins`，`model_gateway.manage`）以卡片列出插件：一方内置 / 外部服务、启用状态（默认值另标“默认”）、版本、契约、摘要、协议、凭据用途、锁定版本与镜像、来源、能力（不支持的划线并列出原因）、已知情况；启用与停用都要二次确认，停用的确认文案说明保留的内容与受影响的连接数；平台禁止的插件不能启用。平台区“模型网关插件”（`/platform/model-gateway-plugins`）显示同样的目录、平台状态与有连接的租户数，禁止要求输入插件标识确认。外部连接对话框的锁定版本与已知情况仍来自静态表 `connectorCompat.ts`。

## 虚拟 Key（实例外调用方，P1）

实例之外的调用方（桌面端本地模式、脚本、CI、服务账号）经模型网关调用租户已发布的路由组时，以成员签发的**虚拟 Key** 鉴权（plan §5.3）。实例流量不受影响，仍用实例证书。

- **令牌与存储。** 形如 `ogvk.<Key ID>.<secret>`：Key ID 是 `model_virtual_keys.id`（`mvk_` 前缀），只用于定位、不是凭据；secret 是 256 位密码学随机数的无填充 base64url（43 个字符）。数据库只保存完整令牌的 `auth.HashToken`（SHA-256）与末 4 位；令牌原文只在签发与轮换的响应中出现一次（这两个接口不缓存、不重放幂等响应）。`model_virtual_keys`（租户、成员或服务账号、项目、可选的绑定实例、路由组与模型名模式限制、过期 / 吊销 / 轮换 / 最近使用时间）与只追加的 `model_virtual_key_events`（`issue` / `rotate` / `revoke` / `deny` 与原因，应用账号没有 UPDATE / DELETE）都 FORCE RLS。
- **签发策略。** 租户安全策略 `allow_model_virtual_keys`（默认关闭；新建租户的初值取平台设置 `new_tenant_allow_model_virtual_keys`，见下）与 `model_virtual_key_max_ttl_days`（1–365，默认 90）。有效期必填语义：不指定时为 30 天与上限中的较小者；每个成员在租户内的有效 Key 数不超过租户策略 `model_virtual_key_member_limit`（1–1000，默认 20，超出 `QUOTA_EXCEEDED`，`details.limit`）。签发要求调用者是项目成员且项目未归档；签发人范围（D-084 第 151 项）是租户策略 `model_virtual_key_issuers`（`all_members` 默认 / `project_admins`），项目 `model_key_issuers`（`inherit` 默认 / `all_members` / `project_admins`，不认识的取值按 `project_admins`）覆盖它：为 `project_admins` 时只有该项目的项目管理员与租户管理员能签发与轮换（`PERMISSION_DENIED`，`details.reason=project_admins_only`），服务账号与吊销不受限制；项目管理员可以把项目收紧为 `project_admins` 或回到 `inherit`，租户策略为 `project_admins` 时放开为 `all_members` 需要租户管理员（`details.reason=tenant_admin_required`），修改写在 `updateProject` 的审计参数中。可选绑定本人在该项目中的实例（实例删除后失效）、限制路由组（本租户的）与模型名模式（`path.Match`，例如 `claude-*`）。服务账号以自己的 API Key 调用即签发项目机器人 Key（D-066）；个人 API Token 默认不能签发、轮换或吊销（`PERMISSION_DENIED`，`details.reason=personal_token`），超级管理员开启平台设置 `personal_tokens_manage_model_keys` 后可以（第 150 项）。部署没有推理入口时签发返回 `UNAVAILABLE`。
- **平台设置（`GET` / `PATCH /platform/model-gateway-settings`，超级管理员，审计 `updateModelGatewaySettings`）。** `platform_settings.model_gateway`（JSONB，读取忽略未知键、缺省取默认值）：`new_tenant_allow_model_virtual_keys`（默认 `false`，只在创建租户与自助注册时把 `{"allow_model_virtual_keys": true}` 写入新租户的安全策略，不改变已有租户，第 148 项）、`personal_tokens_manage_model_keys`（默认 `false`，第 150 项）、`audit_virtual_key_requests`（默认 `false`，第 152 项：开启时每个经虚拟 Key 认证成功的推理请求写一条审计 `modelVirtualKeyRequest`，主体是 Key 的成员或服务账号、资源是 Key，参数只有项目与绑定实例，不含令牌、哈希、模型名、提示词与正文；写不进去的请求以 `503` 结束，不提供未审计的请求；拒绝的请求仍只写 Key 事件）、`effort_rounding`（`up` 默认 / `down`，见“推理强度的映射”）。
- **接口**（tag `model-virtual-keys`）：`GET/POST /me/model-keys`、`POST /me/model-keys/{id}:rotate`（新 secret，ID 不变，旧令牌在提交后立即失效）、`POST /me/model-keys/{id}:revoke`（幂等）；租户管理员 `GET /model-gateway/virtual-keys`（可按项目 / 成员筛选）与 `POST /model-gateway/virtual-keys/{id}:revoke`。他人或其他租户的 Key 一律 `404`。列表带签发策略与各协议的入口地址。审计 `createMyModelKey` / `rotateMyModelKey` / `revokeMyModelKey` / `revokeModelVirtualKey`，参数不含令牌与哈希。
- **入口。** `model_gateway.public_url`（例如 `https://models.example.com`，控制面与 Gateway 读取同一个变量；为空时不提供）：Gateway HTTP 监听上 Host 为该主机的请求只提供 `/m/{protocol}/…`（与实例的 `/m/` 相同的协议段：`/m/anthropic`、`/m/chat/v1`、`/m/responses/v1`），不经过平台 API、实例代理与静态资源；主机不能在实例泛域名或预览域名之下。令牌取自 `Authorization: Bearer`（优先）或 `x-api-key`。鉴权前剥离 `Authorization`、`X-Api-Key`、`Api-Key`、`Proxy-Authorization`、`Cookie`、`X-Forwarded-*` 与全部 `X-OpenGent-*` 头：租户头、平台令牌与请求正文都不参与鉴权，也不会转发给上游。
- **鉴权之前的防护。** 未认证的请求也会让鉴权查库，入口因此先按客户端 IP 限流（`model_gateway.public_ip_rate_limit`，默认每分钟 1200 次）；同一 IP 每分钟的鉴权失败超过 `model_gateway.public_auth_failure_limit`（默认 30）后，该 IP 在本分钟内的请求不再查库，一律 `429`（带 `Retry-After`）。两者对任何 Key 都相同，不透露 Key 或租户是否存在。客户端 IP 是连接的对端地址；对端在 `model_gateway.trusted_proxies`（Ingress / 负载均衡）中时取 `X-Forwarded-For` 从右往左第一个不可信的地址。格式正确但定位不到的 Key ID 在本进程内负缓存 30 秒（只缓存“不存在”，从不缓存认证成功，不影响吊销）；拒绝的 Info 日志与 `deny` 事件同一节流（同一 Key 同一原因每分钟一次）。限流与负缓存按副本各自计算。
- **两段鉴权（`ModelVirtualKeyAuthService`）。** ① 校验格式与长度（不对就不查库），在一次只读（`BEGIN READ ONLY`）的平台作用域短事务中按 Key ID 等值读 `id, tenant_id`（`LocateModelVirtualKey`，不读哈希与其他资源，没有列表或模糊查询）；事务结束即结束平台作用域。② 以定位到的租户进入新的租户作用域事务，按 `tenant_id + id` 重读 Key 及租户状态与安全策略、项目状态、成员的账号与租户成员状态、项目成员关系、绑定实例（存在、属于该成员与项目、不在删除流程），恒定时间比较哈希，再检查吊销、过期、策略与上述状态（`domain.VirtualKeyAuthState`）。定位与重读之间被吊销或删除时由重读拒绝。任何失败都返回同一个 `401 UNAUTHENTICATED`（`WWW-Authenticate: Bearer`），不区分未知 Key、secret 错误、过期、吊销或策略关闭；能归属到租户的拒绝写一条 `deny` 事件（同一 Key 同一原因每分钟最多一条），未知 Key 只记 Debug 日志。不缓存认证结果，撤销在提交后的下一个请求生效（无延迟窗口，不存在过期缓存）。
- **路由与账本。** 认证后的路由、凭据解密、尝试记录与账本与实例的 `/m/` 相同，只在 Key 所属租户的作用域内进行：按 Key 的项目解析路由组（项目范围与路由组 `allowed_project_ids` 相同规则）；Key 的模型名模式或路由组限制之外的模型与不存在的模型一样 `404`。账本事件与尝试记录 `caller_kind = virtual_key`、`virtual_key_id` 为 Key，`user_id` / `project_id` 为 Key 的成员与项目，`instance_id` 为绑定实例（没有绑定时为空字符串），`target_scope = tenant`；请求明细的应用推断不变。按 Key 限流（每分钟 600 次，与实例分开计数）；最近使用时间异步写入、每个 Key 每分钟最多一次。
- **吊销。** 成员被停用（租户成员关系）、移出项目、项目归档时，在同一事务中吊销对应的有效 Key（`revoked_reason` 为 `member_disabled` / `project_member_removed` / `project_archived`，写 `revoke` 事件；重新启用或恢复项目不会恢复）；成员关系删除时 Key 随之删除。服务账号相同：修改服务账号时停用吊销全部（`member_disabled`），失去任一 scope 吊销全部（`scope_reduced`），移出的项目中的 Key 吊销（`project_member_removed`），之后恢复都不会恢复。账号停用、租户暂停、策略关闭与过期不改写 Key，由鉴权第二段拒绝。签发与轮换在事务中以 `FOR SHARE` 锁定签发方的成员关系、账号、项目、项目成员行与服务账号行，与上述写入串行（吊销在写入之后执行），并发的签发与吊销不会留下漏网的 Key；服务账号签发时还要求自身启用且有 `write` scope。
- **Admin Web。** 成员（以及任何登录用户）从用户菜单的“模型 API Key”（`/account/model-keys`）按租户查看、创建（项目、名称、有效期、模型名模式）、轮换与吊销自己的 Key，创建与轮换后在一次性对话框中显示 Key 与三个入口地址；租户管理员在“配置 → 模型 API Key”（`/t/{tenant}/config/model-virtual-keys`）查看全租户的 Key 并吊销；安全策略卡片有开关与有效期上限。

## 协议转换

客户端协议（`/m/{protocol}/` 的协议段，即 Agent 使用的协议）与路由成员登记的协议不同时需要转换。由谁转换按连接的 `conversion` 决定（产品决策 2026-10-22）：

| `conversion` | 适用连接 | 行为 |
| --- | --- | --- |
| `opengent`（默认） | 自有内核（固定）与外部连接 | 按成员协议调用上游，`modelgateway/translate` 在本次请求的内存中转换请求与回复（D-078），转换时总是向上游请求流式 |
| `backend` | 只限外部连接（`cliproxyapi` / `new-api` / `sub2api`） | connector manifest 的 `supported_protocols` 含客户端协议时，把客户端协议的请求原样（只改写 `model` 为后端模型）发到后端对应的推理路径，由后端转换；不经 `translate`，流式与否按客户端请求 |

- 三个 connector 当前都声明 Chat Completions、Responses 与 Anthropic Messages，因此 `backend` 时三种客户端协议都直通。manifest 不含客户端协议时不跳过该候选：回退为 `opengent`（按成员协议转换），并记一条 Debug 日志（连接、插件、客户端协议与成员协议，不含正文）。
- 用量按实际上游协议读取：`meter` 以发给后端的协议（直通时即客户端协议）解析回复，只取 D-076 白名单字段；账本、尝试、失败切换与粘连规则不变。
- 自有内核不能设为 `backend`（API 返回 `400 INVALID_ARGUMENT`，数据库 CHECK 约束兜底）。修改 `conversion` 写审计，下一次请求即生效（每次请求查库），不需要重新发布路由组。
- 实例可用的模型列表仍按"成员协议与客户端协议相同或可转换"计算；三种协议两两可转换，两种设置下结果相同。

### 推理强度的映射

客户端的推理强度先归一为 `low` / `medium` / `high` / `xhigh` / `max`（`minimal` 与 `none` 归为 `low`，`none` 另记为关闭推理；Anthropic 客户端的 `thinking.budget_tokens` 按 ≤4096 / ≤12000 / ≤24000 / 更大映射为 low / medium / high / xhigh，`output_config.effort` 优先），再按**上游模型家族**（`translate/effort.go` 的数据表，按后端模型名匹配，先匹配者生效）只发送该家族接受的取值：不接受的取值换成最近的一个，距离相同时按**取舍方向**取较高（`up`，默认）或较低（`down`）的一个；从不转发家族不接受的取值。同协议直通（`native`）不改写。

取舍方向（D-084 第 155 项）：平台设置 `effort_rounding`（`up` / `down`），连接的 `effort_rounding`（`inherit` 默认 / `up` / `down`，新建与修改连接时设置，审计在 `createModelGatewayProvider` / `updateModelGatewayProvider` 中）覆盖它；每次请求随路由读取（`ResolveModelRoute` → `route.Member.EffortRoundDown` → `modelgateway.Upstream.EffortRoundDown`），修改在下一个请求生效。只有距离相同才有差别：`glm-5.2/5.3-flash` 上 `medium` → `high`（`up`）或 `low`（`down`），`xhigh` → `max` 或 `high`；下表其他家族没有等距的情形，两种方向结果相同。客户端不能经请求选择方向。

| 上游协议 | 家族（模型名） | 接受的取值 | 关闭推理时 |
| --- | --- | --- | --- |
| Anthropic `output_config.effort` | `glm-5.2-flash` / `glm-5.3-flash`（始终思考） | low、high、max（`medium` → high，`xhigh` → max） | 不能关闭：按 `low` 发送并开启 thinking |
| | 其他 `glm-5.2` / `glm-5.3` | low、medium、high、max（`xhigh` → max） | `thinking: disabled` |
| | Claude 4.6（自适应） | low、medium、high、max（`xhigh` → max） | `thinking: disabled` |
| | Claude 4.7 及以后（自适应） | 全部五个 | `thinking: disabled` |
| | 其他模型 | 不发送 `output_config.effort`，只发送 `thinking.budget_tokens` | `thinking: disabled` |
| Chat `reasoning_effort` / Responses `reasoning.effort` | `gpt-5.2` 及以后、`gpt-6+`、`gpt-5.1-codex-max` | low、medium、high、xhigh（`max` → xhigh） | Chat：`none` |
| | `gpt-5.1` | low、medium、high（`xhigh` / `max` → high） | Chat：`none` |
| | `gpt-5` | low、medium、high | Chat：`minimal` |
| | `o1` / `o3` / `o4-mini` | low、medium、high | Chat：不发送 |
| | 其他 OpenAI 兼容模型 | low、medium、high | Chat：`none`（与此前相同） |

- Anthropic 上游的 `thinking.budget_tokens` 按映射后的取值计算（low 4096、medium 10000、high 24000、xhigh / max 32000，不超过客户端 `max_tokens` 减 1024；没有 `max_tokens` 时把它提高到预算加 4096）。Responses 上游关闭推理时照旧不发送 `reasoning`。
- 来由：2026-10-24 真实模型验收中 Codex（默认 `medium`）经路由组调用 Anthropic 协议的 `glm-5.3-flash`，`output_config.effort: "medium"` 被上游以 400 拒绝（code 1210，模型始终思考，只接受 low / high / max）；重放确认 low / high / max 与不带 `output_config` 都是 200。默认把 `medium` 升为 `high`（待产品负责人确认，`用户待确认下.md`）。新增或调整家族时改数据表并补表驱动测试（`translate/effort_test.go` 断言完整的上游请求体）。

## 数据模型

表结构以迁移 `20261021180000_model_gateway.sql` 及其后续迁移为准；全部带 `tenant_id`、FORCE RLS，子表以 `(tenant_id, …)` 复合外键引用父表，写操作写审计。

| 实体 | 要点 |
| --- | --- |
| 连接 `model_gateway_providers`（`mgw_`） | 自有供应商配置（`provider_kind = native`：上游供应商 Anthropic / OpenAI / Gemini / OpenAI 兼容，上游地址为空即官方地址）或外部连接（`external_connector`：推理地址 + 推理凭据，可选管理地址 + 管理凭据，隔离范围引用）。`conversion` 为 `opengent` 或外部连接可选的 `backend`，自有内核固定 `opengent`；`plugin_key` 与上游供应商创建后不可改；被路由组草稿或当前发布版本引用时不能删除，也不能改地址与隔离范围。可限定项目。`model_sync`（`off` / `on`）、`auto_disable_missing` 与上次同步的时间、结果、上游列表见“模型发现” |
| 账户 `model_gateway_accounts`（`mga_`） | 自有连接的上游 API Key（只开放 `api_key`；OAuth / 设备码未实现），可设 `max_concurrency`（0–1000）/ `max_rpm`（0–10000），为空用 Gateway 默认、0 为不限。外部连接的账户在外部平台，这里没有可写账户 |
| 目录 `model_catalog_entries`（`mce_`） | 把后端模型（外部连接可带分组 / 通道引用）发布为目录条目：支持的协议、上下文长度、可选价格（`price`，每百万 Token，固定 USD）。`disabled_reason = upstream_missing`（与 `disabled_at`）表示被模型同步自动停用，管理员启用时清除 |
| 路由组 `model_route_groups`（`mrg_`）、成员 `model_route_members` | 对外模型名（租户内唯一）、策略 `order` / `weighted`、有序成员（连接 + 后端模型 + 协议 + 权重 1–100）、`allowed_project_ids`（空为全部项目）、状态 `draft` / `published` / `disabled`。修改与发布按 `draft_version` 校验（冲突 `409`） |
| 发布版本 `model_route_revisions`（`mrr_`） | 发布时生成的不可变策略与成员快照（含成员的 `plugin_key`），应用角色没有 UPDATE 权限；路由只读当前发布版本 |
| 凭据 | `secrets.purpose` 为 `upstream_credential`（账户）、`backend_inference` / `backend_management`（外部连接），由模型网关接口自动创建与删除；`backend_management` 只由管理端点的 `ModelManagementCredential` 解密（见“外部连接的管理通道”），推理路径拿不到；`/secrets`、模型供应商、实例绑定与 Skill / MCP / 插件都看不到也不能引用。接口只返回末 4 位 |

发布校验：成员的连接存在且启用、项目范围覆盖路由组、目录条目启用并支持所选协议，否则 `INVALID_STATE`（带 `member_index`）。管理接口（tag `model-gateway`、`model-route-groups`）只授予租户管理员（超级管理员按租户管理员），其他角色 `403`、其他租户 `404`。

## 连接测试

`POST /model-gateway/providers/{id}:test`（`testModelGatewayProvider`，租户管理员）测试一个连接。控制面没有到外部后端与上游供应商的出站路径，也不持有上游凭据，测试在 Gateway 上执行：

1. 控制面确认连接属于当前租户（否则 `404`），以控制面的平台组件证书（URI SAN `opengent://platform/control-plane`）经 mTLS 调用 Gateway 代换监听上的内部端点 `POST /internal/model-gateway/test`（请求体只有 `tenant_id` 与 `provider_id`）。控制面访问地址为 `tunnel.credential_addr`（Compose `gateway:8446`；Helm 为集群内的 `{release}-gateway-control:8446`，只在 `tunnel.credentialPublicAddr` 非空时提供）。
2. Gateway 只接受控制面证书（实例证书、Gateway 自己的平台组件证书都是 `403`）；`model_gateway.enabled` 关闭时该路径与未知路径相同为 `404`。在请求的租户作用域内用与 `/m/` 相同的查询读取连接与凭据（`ListModelRouteProviders` / `ListModelRouteAccounts`，凭据经 `ModelCredential` 按密钥用途解密，只在内存中）：自有供应商用第一个启用且有凭据的账户（Anthropic 上游以 Anthropic 协议、其他以 OpenAI 兼容协议探测），外部连接用推理凭据（管理凭据从不使用）。
3. 在 10 秒内先调用插件的 `ValidateConnection`，通过后再调用 `Health`（四个插件都是读 `GET /v1/models`）。停用的连接、未注册的插件、没有地址或没有可用账户时不发请求。
4. 结果只有 `ok`、`error_class`、`latency_ms`、`checked_at`：`error_class` 为 `auth`、`rate_limited`、`upstream_http`、`upstream_unreachable`、`timeout`、`bad_request`、`unsupported`、`unhealthy`、`disabled`、`no_credential`、`no_address`、`plugin_unavailable`、`internal`。上游正文、地址与凭据不回显，也不进入日志与审计；测试失败仍是 `200`。控制面写审计 `testModelGatewayProvider`（参数只有结果分类与耗时）。

部署未开启模型网关、没有配置 `tunnel.credential_addr` 或 Gateway 不可达时返回 `UNAVAILABLE`。测试不经路由、不写账本与尝试记录，也不改变路由状态（冷却、粘连）。

## 模型发现

`GET /model-gateway/providers/{id}/upstream-models`（`listModelGatewayProviderUpstreamModels`，租户管理员）读取一个连接的上游模型目录，供新增模型目录条目时选择后端模型。它与连接测试走同一条路径：控制面确认连接属于当前租户后，经 Gateway 代换监听的内部端点 `POST /internal/model-gateway/models`（同样只接受控制面证书，请求体只有 `tenant_id` 与 `provider_id`）执行，Gateway 以同样的查询与用途校验取得连接、账户与凭据。

- 插件：声明了 `models` 能力（manifest 中为 supported）并实现 `modelgateway.ModelsPlugin` 的插件才会被调用，否则为 `unsupported`。四个插件都已支持：自有内核读供应商的模型列表——Anthropic 上游为 Anthropic Models API（`GET /v1/models?limit=1000`，`x-api-key`），其他为 OpenAI 兼容的 `GET /v1/models`（Bearer）；CLIProxyAPI、New API、Sub2API 以推理凭据读后端的 `GET /v1/models`（返回该 Key / 令牌可用的模型），管理凭据与管理接口不使用。
- 结果：每项只有 `id`、可选的 `display_name`（上游的 `display_name` 或 `name`，与 ID 相同时省略）与 `context_tokens`（上游的 `context_length` 或 `context_window`）；上游响应的其余字段（owner、价格、描述等）丢弃。按上游顺序去重，丢弃空、含控制字符或超过 256 字节的 ID，最多 500 条（更多时 `truncated: true`）；上游正文最多读 8 MiB，不是模型列表时为 `upstream_http`。
- 失败：10 秒上限，停用、未注册插件、没有地址或账户时不发请求；读取失败仍是 `200`，`items` 为空并带 `error_class`（取值与连接测试相同）。上游正文、地址与凭据不回显，不进入日志与审计。
- 审计 `listModelGatewayProviderUpstreamModels`，参数只有数量、是否截断与分类（不含模型 ID）。结果不写入模型目录，也不缓存；每次读取都重新访问上游。

### 定期同步与上游下线自动停用

"从上游获取"始终由管理员确认（产品决策 2026-10-23）：同步**从不新增**目录条目。连接上有两个开关：`model_sync`（`off` 默认 / `on`）与 `auto_disable_missing`（默认 `false`），在创建 / 修改连接时设置。产品负责人 2026-10-24 另把两处细节改为连接级开关（确认事项 47，默认保持原行为）：`disable_on_empty_list`（默认 `false`）与 `notify_email`（默认 `false`）。两者只细化自动停用：`auto_disable_missing` 为 `false` 时显式开启返回 `INVALID_ARGUMENT`（`details.field`），关闭自动停用时一并关闭；部署没有配置邮件时开启 `notify_email` 同样返回 `INVALID_ARGUMENT`。修改写在 `updateModelGatewayProvider` 的审计参数中。

- 周期任务：控制面 River 周期任务 `model_sync_sweep` 每 10 分钟在平台作用域内挑选到期的连接——`model_sync = on`、连接启用、从未同步或上次尝试早于 `model_gateway.model_sync_interval`（默认 `6h`，最短 `1h`）——每次最多 50 个，按上次尝试时间排序，逐个在该租户作用域内同步。部署未开启模型网关或没有 `tunnel.credential_addr` 时什么也不做。到期按数据库中的 `last_synced_at` 判断，重启不会提前或漏掉。
- 手动：`POST /model-gateway/providers/{id}:sync-models`（`syncModelGatewayProviderModels`，租户管理员，不要求开启定期同步）执行同一过程并返回本次结果；`GET …/model-sync`（`getModelGatewayProviderModelSync`）返回同步状态，不调用 Gateway。
- 过程：经上面的内部端点读取上游列表（Gateway 调用在事务之外），再在一个事务中锁定连接与目录条目：记录 `last_synced_at` 与 `last_sync_result`（`ok`、连接测试的失败分类，或 Gateway 不可达时的 `gateway_unavailable`）；成功时保存上游列表（只有 ID、显示名、上下文长度，≤ 500 条）与 `last_sync_models_at`、`truncated`。**读取失败不改动任何目录条目**，也保留上一次成功的列表。
- 可添加：`addable` 为上次成功读取的上游列表中、目录里没有对应 `backend_model` 的模型（按上游顺序），在 `GET …/model-sync` 时按当前目录实时计算——管理员添加条目后不需要重新同步。Admin Web 在连接详情中列出，并可一键带入"添加模型"对话框（仍需保存确认）。
- 自动停用：`auto_disable_missing` 开启时，把仍启用、但上游列表中已没有其 `backend_model` 的条目设为停用（`disabled_reason = upstream_missing`、`disabled_at`），停用的条目立即不再参与路由（`ListModelRouteCatalogEntries` 只读启用的条目）；已发布版本不变，但该成员在请求时被跳过。每个条目写一条系统主体（`actor_id = model-sync`）的审计 `autoDisableModelCatalogEntry`（参数含连接、后端模型、对外模型名、原因），并给租户的全部管理员发站内通知 `model_gateway.catalog_auto_disabled`（中英文，最多列出 10 个模型；站内通知始终发送）。连接开启 `notify_email` 时，事务提交后另给这些管理员发同样内容的邮件（模板 `mail.model_catalog_auto_disabled`，发送失败只记日志）。上游列表被截断（> 500）时**始终**不停用（不可配置，`auto_disable_skipped=truncated`）；列表为空时默认也不停用（`auto_disable_skipped=empty`，空列表更可能是后端分组或令牌配置错误），连接开启 `disable_on_empty_list` 时才停用全部启用的条目。手工停用的条目不受影响。
- 重新出现：此前被自动停用的模型重新出现在上游时**不自动启用**，由管理员手工启用（启用时清除原因）。
- 审计：每次同步写 `syncModelGatewayProviderModels`（周期任务为系统主体、手动为管理员；参数只有结果、数量、是否截断、`trigger`，不含模型 ID）。上游正文、地址与凭据不进入响应、日志与审计。


## 外部连接的管理通道

外部 connector 的管理能力按**级别**执行（plan §6.1.1，产品决定见 `用户待确认下.md` 第 158–166 项）：`inference` 只用连接已有的推理凭据读后端的“自身”端点，`self` 用后端只授予一个用户的凭据（New API 普通用户 PAT），`dedicated` 用全局管理凭据（只用于专属后端）。三个级别都已实现：`self` 与 `dedicated` 都要经下文的级别探测确认，`dedicated` 另有平台开关、租户确认、平台自带后端的排除与跨租户唯一性检查（下文“专属后端级别”）。

- **管理级别与级别探测（PR E.3）。** 连接的 `management_scope`（`none` 默认 / `self` / `dedicated`）是管理凭据申请的级别。`self` 要求插件提供 self 级别（目前只有 New API）、管理连接与 `external_scope_ref`（凭据所属后端用户的 ID 或用户名）；`dedicated` 的条件见下文“专属后端级别”；移除管理连接时级别须同时改回 `none`。新建或修改时，级别不是 `none` 且级别、管理凭据、管理地址或 `external_scope_ref` 有变化，控制面在保存提交后同步经 Gateway 内部端点（op `scope.probe`）探测：Gateway 解密管理凭据，connector 读凭据所属的后端身份（New API `GET /api/user/self`，只取用户 ID、用户名与角色，其余字段丢弃），控制面比对后写入 `management_result`（`ok` / `identity_mismatch` / `privileged_credential` / `unavailable` / 管理读取的失败分类）、`management_identity`（用户 ID，非秘密，用户名不保存）与 `management_checked_at`，并写审计 `probeModelGatewayProviderManagement`（只有级别与结果）。管理员 / root 的 PAT 是全局凭据，不能作为 `self`。探测只在快照之后级别、引用、管理地址与凭据都没变时写入（期间的修改由那次修改自己探测），探测失败不影响保存。只有 `management_result = ok` 时连接具备该级别（`dedicated` 另需隔离条件，具备时同时具备 `self`）；Gateway 读连接时只把已确认的级别交给管理读取。`POST …:check-management`（`checkModelGatewayProviderManagement`）手动再探测一次（后端修复后），连接没有申请级别为 `INVALID_STATE`，Gateway 不可达为 `UNAVAILABLE`（结果不变）；探测成功解除该凭据的熔断。

- **专属后端级别（`dedicated`，PR E.5，产品决定 158、161、164、165）。** 全局管理凭据（CLIProxyAPI 管理密钥、Sub2API Admin API Key、New API 管理员 PAT）只有同时满足以下条件时才被使用；任一不满足时连接只有 `inference` 级别（全局凭据不降级当作 `self`），dedicated / self 级别的读取返回 `isolation_required` 且 Gateway 不解密凭据：
  - **平台开关**：超级管理员按插件打开“允许专属管理”（`model_gateway_plugins.allow_dedicated_management`，默认关；`POST /platform/model-gateway/plugins/{id}:set-dedicated-management`，`PlatformManageCatalog`，跨租户审计 `setModelGatewayPluginDedicatedManagement`，参数带 `previous`、`changed` 与申请了 dedicated 的连接数；自有内核为 `INVALID_ARGUMENT`）。关闭时不能新申请（`409 MODEL_GATEWAY_DEDICATED_NOT_ALLOWED`，`details.reason = platform_disallowed`），已保存为 dedicated 的连接保留设置但从下一个请求起失去该级别，`:check-management` 也拒绝（不解密全局凭据做探测）。平台与租户的插件视图都带 `allow_dedicated_management`，平台视图另带 `dedicated_connections`。
  - **租户确认**：申请 dedicated、或 dedicated 连接修改推理 / 管理地址时，请求必须带 `dedicated_attestation` 且等于连接名（去掉首尾空白），否则 `INVALID_ARGUMENT`（字段 `dedicated_attestation`）；确认人与时间记在 `dedicated_attested_by` / `dedicated_attested_at`（视图返回），审计参数带 `dedicated_attested`；离开 dedicated 时清空。
  - **平台自带的 Sub2API**：部署配置 `model_gateway.bundled_sub2api_urls`（`OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS`，逗号分隔；Compose 默认 `http://sub2api:8080`，Helm 在 `sub2api.enabled` 时设置 Service 的四种写法）中的主机：推理或管理地址指向它们的连接不能申请 dedicated（`409 MODEL_GATEWAY_DEDICATED_NOT_ALLOWED`，`reason = bundled_backend`），配置之后才加入的也在能力计算与探测中排除（`bundled_backend`），自带 Sub2API 的 Admin API Key 不交给租户。
  - **跨租户唯一性检查（尽力而为）**：比较键是归一后的 `主机:端口`（小写、去掉末尾的点、没有端口时按协议取 443 / 80；`domain.BackendHostKey`，与迁移中的 SQL 函数 `og_backend_host_key` 逐字相同，生成列 `inference_host_key` / `management_host_key`），加上探测时后端报告的对外地址（New API `/api/status` 的 `server_address`、Sub2API 公开设置的 `api_base_url`；回环、localhost 与未设置的默认值不计）`management_backend_key`。其他租户的任何连接（任何插件、任何级别）的推理 / 管理主机或对外地址与本连接的键相同即为冲突。检查在只读的平台作用域事务中执行，只返回布尔值（`ModelGatewayBackendSharedAcrossTenants`），不返回是哪个租户或连接：保存时冲突为 `409 MODEL_GATEWAY_BACKEND_SHARED`；探测时冲突记为 `shared_backend`；每次会用到全局凭据的读取前再检查一次，冲突时 `isolation_required`、不调用 Gateway，审计参数带 `shared_backend`（之后其他租户接入同一后端时，本租户的专属读取随即停止）。DNS 别名、IP 与域名并存、不同端口的写法可以绕过，因此只是纵深防御，不替代租户确认。
  - **级别探测**：CLIProxyAPI 读一页凭据列表（只确认管理密钥，身份为空）；Sub2API 以 Admin API Key 读连接分组 `GET /api/v1/admin/groups/{external_scope_ref}`（Sub2API 的 dedicated 必须给出分组的数字 ID，探测结果的身份是分组 ID，分组不存在为 `identity_mismatch`；合规承诺未接受为 `backend_precondition`）并读公开设置的 `api_base_url`；New API 以 PAT 读 `GET /api/user/self`，角色必须是管理员 / root（否则 `not_privileged`），身份是用户 ID，另读 `GET /api/status` 的 `server_address`。之后依次判断 `bundled_backend`、`shared_backend`，都通过为 `ok`。
  - **控制面的确认随调用传给 Gateway**：控制面在每次会用到全局凭据的调用前计算上述条件，并在内部端点的请求中带 `dedicated: true`；Gateway 只在连接已确认 dedicated（探测 `ok`、平台开关、租户确认，按库中数据计算）且请求带此标记时才解密全局凭据，否则 `isolation_required`。
  - **读取**（只有白名单字段；产品决定 161：账户只返回摘要 ID、脱敏标签、供应商、类型、状态与时间 / 次数）：
    - CLIProxyAPI（connector 1.2.0）：只调用 `GET /v8/management/credentials`（分页，最多 500 个；`Authorization: Bearer` 管理密钥），`accounts.read` 为凭据列表（ID 摘要、`label`（没有时文件名）脱敏、供应商、`oauth` / `api_key`、状态、`next_retry_after`、成功 / 失败次数）；`quota.read` 为各凭据从上游响应头观察到的水位（`scope: accounts`、`unit: signals`，只保留 `retry-after`、`anthropic-ratelimit-unified-*`、`x-codex-*`、`x-ratelimit-*` 头族且值为不含空格的短文本）；`usage.read` 只有进程启动以来的请求数与失败数（`unit: requests`、`period: since_restart`、`request_counts_only`）。邮箱、`id_token` 声明、`account`（API Key 账户为 Key 原文）、`project_id`、`path`、`status_message`、`note` 丢弃。凭据列表只含凭据文件，配置文件中的上游 Key 不在其中。版本取自 `X-CPA-VERSION`。
    - Sub2API（connector 1.2.0）：`accounts.read` 为连接分组的账户（`GET /api/v1/admin/accounts?group=…&lite=true`，分页；平台、类型、状态（限流中为 `rate_limited`，过载或临时不可调度为 `unavailable`）、可调度、限流 / 过载 / 临时不可调度结束时间；`notes`、`credentials`、`credentials_status`、`extra`、`error_message`、`temp_unschedulable_reason`、`proxy`、`parent_email` 等丢弃）；`routes.read` 为该分组（名称、平台、状态、倍率、启用时的模型白名单；描述、利润控制、`model_pricing`、模型路由丢弃）；`usage.reconcile` 随 `usage.read` 一起读取：用量仍是推理 Key 的 `/v1/usage`（inference 级别），另以 Admin API Key 读该分组最近 100 条管理员用量（`GET /api/v1/admin/usage?group_id=…`，日期按 UTC，最近的在前，可按请求 ID 筛选）作为 `requests`：请求 ID 去掉 `client:` 前缀（Sub2API 记录为 `client:<X-Client-Request-ID>`）后与 `llm_attempts.backend_trace_id` 相同，`total_cost` / `actual_cost` 分列为 `standard` / `actual`，另有缓存 Token、Key ID、服务该请求的账户（摘要，与账户列表相同）与耗时；`user_id`、`ip_address`、`user_agent`、`session_id`、上游请求 ID 与分项费用丢弃。失败时 `requests_error_class`，不影响用量。方案原为按 `api_key_id` 筛选，但连接只有推理 Key 本身（`/v1/usage` 不返回其 ID，找 ID 要列出带 Key 原文的分组 Key 列表），所以按连接分组筛选。
    - New API（connector 1.3.0）：`accounts.read` 为渠道（`GET /api/channel/`，`channel:read`；ID 摘要、名称脱敏、渠道类型名称、状态（1 启用、2 手动停用、3 自动停用为 `error`）、分组；`base_url`、`other`、`other_info`、`models`、`model_mapping`、`settings`、header / param override、`remark`、`tag`、余额与 `channel_info` 丢弃）。连接为 dedicated 时 self 级别的读取改读全局端点：`usage.read` / `usage.reconcile` 读全部用户的聚合与日志（`GET /api/data/`、`GET /api/log/`，`log:read`，投影同 self），`routes.read` 读全部分组名（`GET /api/group/`，没有倍率）与启用渠道的模型（`GET /api/channel/models_enabled`）；`pricing.read` 照常（管理员可见的定价）；钱包额度（`user_quota`）只在 self 级别读取。管理员 PAT 至少需要 `profile:read`（探测）、`channel:read`、`group:read`、`log:read`。
  - **不可达端点**：每个 connector 的允许列表之外一律拒绝；测试断言永远不可达的端点不在允许列表中（CLIProxyAPI 的凭据下载、插件、`/requests/api-call`、配置与客户端 Key、日志、按 Key 的用量与队列、凭据写入；Sub2API 的设置与 Admin API Key、prompt-audit、用户与余额、账户详情与写入、分组 Key 列表、ops 日志；New API 的令牌与渠道 Key 明文、渠道写入、prefill group 写入、选项与用户列表、日志导出）。允许列表支持 `{id}` 段（只匹配 1–19 位数字）。
  - **CLIProxyAPI 的 IP 封禁**：CLIProxyAPI 对同一客户端 IP 连续 5 次管理密钥错误（401）封禁 30 分钟，计数只在成功或封禁过期后清零。connector 按后端地址（`主机:端口`）计连续 401：前 3 次照常发送，第 4 次只允许此前没有失败过的凭据，达到 4 次后本进程不再向该地址发管理请求（`management_forbidden`，日志不含地址），直到重启 Gateway——成功会清零计数。403（远程管理关闭、已被封禁、缺少 scope）不计。只在本副本内存中；多副本共用出口 IP 时上限按副本数相乘，建议管理读取期间只有一个 Gateway 副本或先修好凭据再重试。
- **对账报告（PR E.6，`usage.reconcile`）。** `GET /model-gateway/providers/{id}/reconciliation?from&to`（`getModelGatewayProviderReconciliation`，租户管理员）：范围是 UTC 日期（含两端，默认今天，最多 7 天，最早为今天之前 29 天——尝试记录只保留 30 天，不合法为 `INVALID_ARGUMENT`）。能力不可用时不调用 Gateway（`ok: false` 与分类）；否则控制面按专属后端的规则（隔离条件与唯一性检查）经内部端点的 op `usage.reconcile`（请求带 `since` / `until`：范围起点到终点后 10 分钟，不晚于读取时刻；Gateway 上限 30 秒）读后端在这段时间内的全部请求记录（`modelgateway.ReconcilePlugin`）：New API self 读 PAT 所属用户的消费日志 `GET /api/log/self`、dedicated 读全部用户 `GET /api/log/`（`type=2`，每页 100 条）；Sub2API dedicated 读连接分组的管理员用量 `GET /api/v1/admin/usage`（UTC 日期，每页 200 条）；最近的在前、按请求 ID 去重、最多 1000 条（`backend_truncated`），只有与请求明细相同的白名单字段。控制面在租户作用域内只读地读取该连接在范围内开始的尝试（`ListLLMAttemptsForReconciliation`，最多 5000 条，`ledger_truncated`；该尝试是请求的最后一次尝试时带上请求的 Token 与目录估算费用），再查后端记录中哪些请求 ID 在本租户账本里另有尝试（`ListKnownLLMAttemptTraceIDs`），由 `domain.Reconcile` 按 `backend_trace_id` 逐条比对：
  - 尝试有后端请求 ID 且后端有记录：Token 一致（输出相同；输入相同或后端把缓存 Token 计入了输入；后端单独报告缓存时缓存也相同）且费用可比时一致（后端单位为美元时比较目录估算与后端标准费用，相差超过 1% 且超过 0.000001 为 `cost_mismatch`）为 `matched`，否则 `token_mismatch` / `cost_mismatch`；OpenGent 没有用量（失败切换中的尝试）时只确认存在。
  - 尝试有后端请求 ID、后端没有记录：成功的尝试为 `missing_on_backend`；失败 / 中止 / 未知的为 `not_billed`（后端只记录计费的请求）。尝试没有后端请求 ID：`untraced`。
  - 后端记录没有对应的尝试：请求 ID 在本租户账本里另有尝试（范围之外开始或属于其他连接）时为 `not_compared`，否则 `missing_in_opengent`。范围之后 10 分钟内的后端记录只用于匹配、不计数；读取时刻之前 2 分钟内开始的尝试、截断之外（`compared_since` 之前）的记录计入 `not_compared`。
  - 结果：计数总是完整的；差异最多 200 条（最近的在前，`differences_truncated`），只有种类、后端请求 ID、OpenGent 的请求 / 尝试 ID、时间、模型与两边的数字（Token、OpenGent 估算费用、后端标准费用与实际扣除）；没有正文、成员、项目与实例。另带 `unit`（New API `quota_points`、Sub2API `usd`）、`cost_compared`、比较窗口、读取时间、后端版本与版本警告。
  - 只读：**从不更正账本**（不写 `llm_attempts` / `llm_usage_events` / 小时汇总），不写入后端，不缓存、不轮询（产品决定 166：管理员在“对账”标签上点“生成报告”时才读取）。审计 `getModelGatewayProviderReconciliation` 只有能力、分类、天数、各项计数、是否截断、是否版本不同与是否因唯一性冲突拒绝。Admin Web：外部连接详情的“对账”标签（`ReconciliationCard`），能力不可用时说明原因、不调用后端。
- **能力词表与级别。** manifest 的 `capability_tiers` 给出每项管理能力（`quota.read`、`usage.read`、`usage.reconcile`、`pricing.read`、`accounts.read`、`routes.read`、`routes.write`、`tokens.issue`、`oauth`）在该后端上需要的级别，不在其中的该后端不提供。connector 版本：CLIProxyAPI、Sub2API 1.2.0，New API 1.3.0；`make gen` 重新生成摘要。

  | connector | inference 级别（已实现） | 其他 |
  | --- | --- | --- |
  | `cliproxyapi` | 无 | `quota.read`、`usage.read`、`accounts.read`（已实现）、`tokens.issue`、`oauth` 都是 dedicated（全局管理密钥）；价格、对账、路由不提供 |
  | `new-api` | `quota.read`：推理令牌读 `GET /api/usage/token/`（额度点数、是否无限、过期时间；令牌名称与模型限制丢弃），版本取自回复头 `X-New-Api-Version` | self（已实现，普通用户 PAT，个人 scope，handler 按 PAT 所属用户过滤）：钱包额度 `GET /api/user/self`（`quota` / `used_quota`，作为 `quota.read` 的 `user_quota`）；`usage.read`：`GET /api/data/self` 的按小时、按模型聚合折成范围合计、UTC 日与模型（只有 Token 总数，`total_tokens_only`；`username` 丢弃；后端每 5 分钟写入一次聚合）；`usage.reconcile`：`GET /api/log/self`（`type=2` 消费日志，最近 100 条，按 `request_id` / `token_name` 筛选），只保留请求 ID、时间、模型、分组、令牌 ID、输入 / 输出 Token、额度、耗时与是否流式，`content`、`other`、`ip`、`username`、`token_name`、渠道与上游请求 ID 丢弃，日志 `id` 对普通用户只是本页序号也丢弃；`pricing.read`：`GET /api/pricing`（模型的按 Token 倍率 / 补全 / 缓存倍率或按次价格、可用分组与分组倍率；描述、图标、标签、供应商、计费表达式丢弃；定价页对普通用户关闭时 403 → `unsupported`）；`routes.read`：`GET /api/user/self/groups`（分组与倍率，`auto` 没有固定倍率，描述丢弃）与 `GET /api/user/models`（这些分组中启用的模型，最多 500 个）。令牌签发为 self（未实现）；渠道读取为 dedicated（已实现，见上）；路由写入为 dedicated（暂缓） |
  | `sub2api` | `quota.read` / `usage.read`：推理 Key 读 `GET /v1/usage`（Key 额度与 5h / 1d / 7d 窗口、分组订阅限额或钱包余额；今天与全部合计、每日用量、按模型统计，`cost` 标准费用与 `actual_cost` 倍率后扣除分列，账号成本与分组名丢弃）；`pricing.read`：`GET /v1/sub2api/billing`（分组 / 用户 / 生效倍率与高峰时段）；版本取自无需认证的 `GET /api/v1/settings/public`（不带凭据） | 对账、账户、分组读取为 dedicated（已实现，见上）；路由写入为 dedicated（暂缓）；推理 Key 签发（0.2.16 不可行）与 OAuth 不提供 |

- **有效能力。** `GET /model-gateway/providers/{id}/capabilities`（`getModelGatewayProviderCapabilities`，租户管理员）逐项给出能力、级别、`supported` / `unsupported` 与原因：有效 = manifest 声明 ∩ 兼容性记录已验证 ∩ 插件对租户可用 ∩ 连接具备的级别（外部连接总有 `inference`，级别探测 `ok` 时另有申请的级别）∩ 连接启用（`domain.EffectiveConnectionCapabilities`）。原因按优先级：`not_offered`（插件不提供）、`not_verified`（未实现或未验收）、`tier_unavailable`、插件不可用的原因、`connection_disabled`。只读控制面数据，不调用 Gateway，不写审计。
- **读取接口。** `GET …/external-quota`、`…/external-usage?from&to&request_id&token_name`、`…/external-pricing`、`…/external-routes`（`getModelGatewayProviderExternalRoutes`）、`…/external-accounts`（`getModelGatewayProviderExternalAccounts`，PR E.5），都只对租户管理员：能力对连接不可用时不调用 Gateway，直接返回 `ok: false` 与分类（`unsupported`、`disabled`，级别不具备时按是否配置了管理凭据为 `management_not_configured` 或 `isolation_required`）；否则控制面经 Gateway 内部端点 `POST /internal/model-gateway/manage`（`{tenant_id, provider_id, op, from, to}`，与 `:test` 同一个监听与证书规则）读取。用量范围是 UTC 日期，默认截至今天的近 30 天，最多回溯 90 天（不合法为 `INVALID_ARGUMENT`）。结果带 `source = backend_reported`、原始单位（New API `quota_points`、Sub2API `usd`）、`observed_at` 与后端版本，金额是后端原值的十进制字符串；**不写入 OpenGent 账本、不分摊到成员、不缓存、不轮询**（D3 / D5 / D9）。读取失败也是 `200`，分类之外不回显后端正文、地址与凭据。每次完成的读取写审计 `getModelGatewayProviderExternalQuota` / `…Usage` / `…Pricing` / `…Routes` / `…Accounts`（参数只有能力、结果分类、是否版本不同、数量、是否截断、是否筛选、请求明细的失败分类与是否因唯一性冲突拒绝；请求 ID、模型名、分组名、账户标签与数字都不进入审计）。额度读取在连接确认了 self 级别、插件提供钱包读取时另用管理凭据读一次钱包（`user_quota`，失败时 `user_quota_error_class`，熔断单独按操作计算），不影响推理令牌的额度。
- **Gateway 侧。** 在请求的租户作用域内读取连接（与 `/m/` 相同的查询），插件必须注册、实现 `modelgateway.ManagementPlugin` 并在 manifest 中支持该能力；`inference` 级别用推理凭据（`ModelCredential`，`backend_inference`），`self` / `dedicated` 只有连接确认了对应级别才经 `ModelManagementResolver.ModelManagementCredential`（`backend_management`）解密管理凭据——`/m/` 的 `ModelRouteResolver` 不包含这个方法，推理路径没有途径拿到管理凭据。上限 10 秒；日志只有操作、级别、分类与警告数。
- **管理客户端（`connector.ManagementClient`）。** 每个 connector 有“方法 + 路径”允许列表（`ManagementEndpoints`），列表之外的请求在发出前拒绝；与推理共用同一个 HTTP 客户端（同样的出站、不跟随重定向），10 秒、8 MiB；后端错误只按状态码分类：401 / 403 → `management_forbidden`，404 / 405 → `unsupported`，409 / 412 / 423 / 428 → `backend_precondition`，429 → `rate_limited`，3xx / 5xx → `upstream_http`。管理 API 位于后端根路径，推理地址末尾的 `/v1` 会被去掉。
- **熔断。** 后端以 401 拒绝后，同一连接、级别与凭据（只在内存中保存凭据 SHA-256 的前缀）的全部操作不再调用、直接 `management_forbidden`；403（凭据有效但不允许该操作，如 New API PAT 缺少 scope）只熔断这一项操作。直到凭据被更新（摘要变化）、级别探测再次确认凭据或 Gateway 重启；按副本各自计算。
- **版本门（D7）。** 后端报告的版本与锁定版本不同或读不到时，读取照常返回并带 `warnings: [version_mismatch]`；写操作（之后的 PR）在这种情况下拒绝（`connector.WriteAllowed`，`backend_precondition`）。
- **后端请求 ID。** connector 声明后端在响应头报告自己请求 ID 的头（New API `X-Oneapi-Request-Id`，与其日志表的 `request_id` 相同；Sub2API `X-Client-Request-ID`），数据通道在成功与错误回复上都采集（可打印 ASCII、最长 128 个字符，否则丢弃），Host 写入 `llm_attempts.backend_trace_id`，供按请求对账（上文“对账报告”）；不进入事件与日志，对外只在对账报告中返回给租户管理员。
- **Admin Web（PR E.4）。** “额度与用量”卡片在 self 级别可用时另显示后端用户钱包、用量中的“最近的请求”（可按请求 ID 筛选，即尝试记录的 `backend_trace_id`）、按模型的计费参数与分组倍率，以及“分组与可用模型”；每一项都有加载 / 失败分类 / 空的状态。
- **Admin Web（PR E.5）。** 连接对话框的“管理级别”另有“专属后端”（插件提供 dedicated 级别且平台允许时可选，否则灰显并说明）：选中时显示警告（全局凭据能控制整个后端，只用于只服务本租户的后端，唯一性检查尽力而为）并要求输入连接名确认，Sub2API 提示填写分组 ID；dedicated 连接修改地址时要求重新确认。详情页的级别状态另显示 `not_privileged` / `shared_backend` / `bundled_backend` 与确认人、确认时间；“外部账号”卡片（`accounts.read`）只显示脱敏标签、供应商与状态；“额度与用量”卡片另显示 CLIProxyAPI 各账户的水位、只有请求数的用量与 Sub2API 管理员用量的请求明细（按口径分列的费用）。平台区“模型网关插件”的外部插件有“允许专属管理”开关（关闭需确认，说明受影响的 dedicated 连接数）。
- **Admin Web。** 连接对话框的管理连接部分有“管理级别”（只对提供 self 级别的插件可选：只用推理凭据 / 单用户凭据），详情页显示级别、探测结果、后端身份与时间与“重新核对”（`ManagementScopeStatus`）。外部连接详情页的“额度与用量（后端上报，不用于结算）”卡片（`ExternalUsageCard`）：九项管理能力的徽标（不可用的划线，提示原因与需要的级别），能力可用时打开页面即读取额度、用量与倍率（“重新读取”手动刷新，窗口聚焦不重读、失败不重试），按后端单位原样显示并标注读取时间、后端版本与版本不同的警告；连接没有可读项时说明原因、不调用后端。

## 请求流程

每个 `/m/` 请求（`gateway/modelgateway.go`）：

1. **鉴权**：与 `/p/` 的第一段相同——证书序列号是实例当前的序列号、实例占用计算资源、实例所有者仍能访问实例（账号、租户成员、项目成员、项目与租户状态），不满足 `403`。客户端不能经请求头或正文指定租户、项目或路由版本。
2. **读取请求体**：上限 `model_gateway.max_request_bytes`（默认 128 MiB，解压后计），读取空闲时限 `model_gateway.request_read_timeout`（默认 60 秒），超限 `413`；只经 `meter.ReadRequestMeta` 取 `model` 与 `stream`，不是 JSON 对象或没有 `model` 时 `400`。
3. **解析路由组**：在实例租户的作用域内按 `model` 读取 `model_slug` 相同、`published` 的路由组及其当前发布版本；`allowed_project_ids` 不含实例项目时与不存在相同，都是 `404 NOT_FOUND`（其他租户的路由组同样看不到）。成员按连接、目录条目与账户的当前状态过滤（每次请求查库）：连接启用且允许该项目、目录条目启用且支持成员协议、自有账户启用且有凭据；客户端协议与成员协议不同时必须能转换：`backend` 连接在 manifest 支持客户端协议时直通，否则与 `opengent` 一样要求 `translate.Supported`（见“协议转换”）；`plugin_key` 必须有已注册的插件。连接的插件必须对租户可用（见“插件目录”），否则跳过该成员并记日志。外部连接展开为一个不带账户的候选，地址取推理地址，管理地址从不用于推理。成员都因插件不可用被跳过时 `403 MODEL_GATEWAY_PLUGIN_DISABLED`（`denied` / `plugin_disabled`），其他原因没有候选时 `503 UNAVAILABLE`。自有连接未填上游地址时用官方地址（Anthropic `https://api.anthropic.com`、OpenAI `https://api.openai.com`，路径带 `v1/`；上游地址以 `/v1` 结尾时不重复）。
4. **排序与尝试**：见下节；每次尝试前在租户作用域内解密本次所需的凭据（账户密钥用途必须是 `upstream_credential`，外部连接的推理密钥必须是 `backend_inference`，且账户与连接仍须启用），只在本次尝试的内存中使用，不缓存（D-059）。随后写一条 `dispatching` 尝试记录，写不进去就不调用上游，请求以 `503 UNAVAILABLE` 结束（调用前持久）。
5. **调用**：自有内核只发一个认证头（Anthropic `x-api-key`，OpenAI 兼容 `Authorization: Bearer`），把 `model` 改写为成员的后端模型，必要时在内存中转换协议（D-078）。外部 connector 按连接的 `conversion` 调用后端的推理 API：`opengent` 按成员协议（与客户端不同时经 `translate` 转换），`backend` 按客户端协议直通、由后端转换（见“协议转换”）；推理凭据只以 `Authorization: Bearer` 发出，另带不透明的关联头 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id`。实例发来的占位凭据与其他请求头不转发。
6. **记账**：写一条请求终态事件（`protocol_path = model_gateway`），归属最终尝试的连接与账户、路由组与发布版本、请求的模型 slug、上游回答的模型与响应 ID、meter 提取的 Token 与估算费用；最后一条尝试的终态与事件同一事务提交。`404` 记 `denied`，插件不可用记 `denied` / `plugin_disabled`，`400` 记 `failed` / `bad_request`。日志只有实例、租户、协议、状态码、终态、路由组、版本、连接、账户、尝试次数、用量状态与耗时。

全部失败时按客户端协议写 OpenGent 的固定错误（Anthropic：`{"type":"error","error":{"type","message","code"}}`；OpenAI：`{"error":{"message","type","code","param"}}`），如 `429 RATE_LIMITED`（带 `Retry-After`）、`502` / `504 UNAVAILABLE`、`400 INVALID_ARGUMENT`；上游错误正文只在内存中按类型分类，不回显。

## 路由、失败切换与粘连

路由状态在 `modelgateway/route`，按租户隔离，只在本进程内存中（多副本各自维护）。

- **候选顺序**：成员 × 账户展开为候选。`order` 按成员顺序、同一成员内按账户创建顺序。`weighted` 按发布版本中的成员权重做平滑加权轮转（成员下每个账户都按成员权重计），本次选中的候选排最前，其余按成员顺序作为切换顺序；冷却中的候选不参与轮转；轮转状态按发布版本分开，换版本重新开始。
- **冷却**：被限流（429）过的账户沉到同一成员末尾；失败后冷却的候选排到最后——可切换失败一分钟起指数退避（最长 10 分钟），限流按 `Retry-After`（没有时一分钟起加倍，最长 30 分钟），凭据被拒冷却 30 分钟。
- **账户限额**：同时请求数与每分钟请求数取账户的 `max_concurrency` / `max_rpm`（每次请求随路由读取，修改立即生效），未设置时用 `model_gateway.account_max_concurrency` / `account_max_rpm`。满了先让位给后面马上可发的候选；同时请求数满时排队（每账户最多 64 个，最长 30 秒），每分钟请求数需要等待超过 30 秒时换下一个候选。
- **失败切换**：最多 `model_gateway.max_attempts`（默认 3）次。首字节之前、错误类别可切换（凭据被拒、限流、上游 5xx、不可达）时换下一个候选——同一 `request_id` 下的新尝试，上一条先写为 `failed`。已经写出字节、请求不合法、客户端中止或流中断时不再切换（不重放）。实例进入 `stopping` 排空状态后，`/m/` 与 `/p/` 都按 `stopped` 的方式拒绝新请求并记为 `denied`；已经开始的流继续到上游结束或客户端断开。
- **流完整性**（所有插件共用，按上游协议判断）：Anthropic 流在 EOF 前没有 `message_stop`、Responses 流没有 `response.completed` / `response.incomplete` / `response.failed` 时，即使连接正常关闭也视为流中断（`upstream_stream`）；流内错误事件同样如此。Chat 只能以 `data: [DONE]` 判断，中继（如 New API）在上游中断时会自己补出 `[DONE]`，缺少 `[DONE]` 的 Chat 流也记为成功、用量 `partial`（已知限制）；跨协议时 Chat 上游以 `finish_reason` 结束回复。
- **会话粘连**：有多个候选时按会话请求头（`x-claude-code-session-id` 等）或会话前缀（第一条用户消息）的哈希，把同一会话在 `model_gateway.affinity_ttl`（默认 1 小时）内固定到上次回答的候选（冷却时不保持）；只保存 SHA-256 摘要，不落盘、不进日志。

## 外部 connector 与发布状态

三个 connector 的数据通道只调用后端的推理 API 与 `GET /v1/models`（`ValidateConnection` / `Health`），manifest 中 `models`（经推理凭据读 `GET /v1/models`，见“模型发现”）为 supported；管理能力只经管理通道、按级别执行（见“外部连接的管理通道”）：inference 级别的读取（New API 令牌额度，Sub2API 额度、用量与倍率）与 New API 的 self 级别读取（钱包、用量与请求明细、价格、分组与模型）。外部后端自己的账户池与内部重试不受 OpenGent 控制，外层预算仍是 `max_attempts` 与请求期限。

| connector（锁定版本） | 错误分类（只看状态码与错误对象的 `type` / `code`） | 部署条件 | 状态 |
| --- | --- | --- | --- |
| `cliproxyapi`（v8.0.36） | 推理 Key 无效或后端账户需重新授权 401 → 凭据被拒；429 → 限流；没有可用账户 5xx → 可切换；未知模型 404 → 请求不合法 | `commercial-mode: true`、`request-log: false`、`logging-to-file: false`；内层重试 `routing.retry.request-retry: 0`、`max-retry-credentials: 1` | 已放行；假上游冒烟通过。已知：上游 4xx/5xx 时以 warn 级别把上游错误文本写到它自己的标准输出，无配置可关 |
| `new-api`（v1.0.0-rc.44） | 令牌无效 / 禁用 / 过期 / 用尽 401、无权访问模型或额度不足 403 → 凭据被拒；没有可用渠道（含未知模型）503 → 可切换；渠道上游状态码透传（429 → 限流，不转发 `Retry-After`）。令牌原样发送，不要保存带渠道后缀的令牌 | `DEBUG=false`、`ERROR_LOG_ENABLED=false`、`--log-dir=`、`RetryTimes=0` | 已放行；假渠道冒烟通过。已知：上游错误消息与非 JSON 错误体写到它自己的标准输出，无配置可关 |
| `sub2api`（0.2.16） | `INVALID_API_KEY` / `API_KEY_DISABLED` 401 与过期、余额不足、无订阅 403 → 凭据被拒；Key 额度用完与订阅窗口 / RPM 超限 429 → 限流；没有可用账户 503 与上游切换耗尽 502 → 可切换；group 不允许的模型 404 → 请求不合法。等待账户槽位时先回 200 与 ping，之后的失败只能以流内错误结束，不再切换 | Prompt Audit 关闭、`gateway.log_upstream_error_body: false`、`ops.enabled: false`、`log.output.to_file: false`、`gateway.max_account_switches: 1`；槽位等待短于 OpenGent 请求期限 | 运维方选择启用后放行（Compose profile `sub2api` / Helm `sub2api.enabled`，见下文）；fixture 与真实镜像冒烟（假上游，2026-10-22）通过。已知：上游错误文本写到它自己的标准输出并落入其 `ops_system_logs` 表 |

三个外部连接都已放行成员流量（产品负责人 2026-10-22）：后端在上游出错时把上游错误文本写进它自己的日志，这是已知情况，不阻塞发布。New API 与 Sub2API 的冒烟核对过提示词、系统提示与回答不出现在标准输出与后端数据库中；CLIProxyAPI 的冒烟没有产生请求日志与日志文件。"部署条件"一列是推荐配置，不满足时服务端也不拒绝路由。所有外部连接都没有真实订阅账户与真实模型调用的验收；连接测试（`:test`，见上文）只验证推理凭据与 `GET /v1/models`，不代表模型调用可用。

Sub2API 由运维方按需部署：平台的 Compose（profile `sub2api`）与 Helm（`sub2api.enabled`，默认关闭）可以一并启动锁定镜像 `weishaw/sub2api:0.2.16@sha256:799e9b4e…`，数据放在平台 PostgreSQL 实例上的独立数据库 `sub2api`（专用登录角色 `sub2api`，不是超级用户、不能建库建角色、不继承其他角色；对平台库的表没有任何权限，也不能 `SET ROLE opengent_app`），Redis 用专用的 Valkey。不放进平台库的独立 schema，是因为 Sub2API 0.2.16 的迁移写死了 `public`（`information_schema` 检查 `table_schema = 'public'`、`to_regclass('public.…')`、`CREATE FUNCTION public.…`，迁移执行器的 `tableExists` 也只查 `public`）。平台库、RLS 与 `opengent_app` 不变。部署步骤见 [ops-deploy-compose.md](ops-deploy-compose.md#sub2api可选) 与 [ops-deploy-helm.md](ops-deploy-helm.md#sub2api可选)。

2026-10-22 真实冒烟（Compose profile `sub2api`，锁定镜像，假上游、假 Key；管理员经 `POST /api/v1/admin/compliance/accept` 完成合规确认 v2026.06.10，产品负责人授权）：`TestRealSub2APISmoke` 三种协议 × 流式 / 非流式全部通过（Sub2API 把 Chat / Responses 转成上游 Messages，非流式请求以流式调用上游；用量完整，OpenGent 的推理 Key 与 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id` 没有到达上游）；上游 400 → `bad_request`、上游 429 → `rate_limited`（可切换），均在首字节之前。核对：提示词、系统提示与回答的标记没有出现在 Sub2API 标准输出、其数据库（`pg_dump`）与 Redis AOF 中；`ops_error_logs` 为 0 行（`OPS_ENABLED=false` 生效），没有日志文件；上游错误文本出现在标准输出与 `ops_system_logs`（error 级），即上表的已知情况。

## 实例接入

实例经模型网关需要三个条件同时满足（`domain.InstanceGatewayEnabled`）：租户安全策略 `instance_model_gateway`（默认关闭，Admin Web “租户设置 → 安全策略”）、部署开关 `OPENGENT_MODEL_GATEWAY__ENABLED`（控制面与 Gateway 读取同一个变量）、Runtime Agent 能代换且 `GET /v1/status` 报告 `model_gateway: true`。

- 控制面（`service/model_gateway_instance.go`）按与 Gateway 相同的规则过滤项目可用的已发布路由组，每个有可用路由组的客户端协议下发一条不带 ID 与 Key 的网关条目，模型列表为路由组的 `model_slug`（`name` 为路由组名称），写 `useModelGatewayRoutes` 审计。Claude Code 用 `anthropic`，Codex 用 `responses`，Qwen Code 等 OpenAI 兼容的 ACP Agent 用 `chat`。策略开启后只下发这些网关条目；没有可用路由组的协议不下发模型，并写 `instance.warning`（`code=no_model_route`、`reason=no_route_group`，带 Agent 与协议，不含 Key 与路由组 ID）提示管理员发布路由组。部署未开启模型网关或 Runtime 不支持时也不下发模型并写同一警告（`reason=gateway_unavailable`）；模型供应商不下发、Key 不解密、不写 `useModelProviderKeys`（产品负责人 2026-10-22 决定）。没有路由组的协议默认不算托管，成员可以绑定自带的 Key；租户把安全策略 `model_gateway_unrouted_keys` 设为 `block_all` 时全部模型变量都视为托管（待确认第 31 项，规则见 arch-platform.md）。
- **T3 能力与标题生成（M6 L）：** 有网关条目时启动配置的环境变量带 `T3CODE_OPENGENT_MODEL_GATEWAY=1`（`service.EnvModelGateway`），T3 的环境描述符据此报告 `capabilities.opengent.modelGateway=true`（t3code#42）；没有网关条目时不带该变量。og-init 合并 T3 设置后把不在下发列表中的默认 / 标题生成 / 提交信息 / 评审模型选择改为第一个下发的模型（#193）；标题生成设置缺省且下发了 Codex 模型、其中没有 T3 的内置默认 `gpt-6-luna` 时，写入第一个下发的 Codex 模型（推理强度保持 low），避免经 `/m/` 请求不存在的模型。
- 策略开启时没有网关条目的协议没有模型来源；模型供应商不会作为回退。策略关闭时保持模型供应商（代换 / 直接注入）的原有行为。
- Runtime Agent 把地址改为回环端点的 `/m/anthropic`、`/m/responses/v1` 或 `/m/chat/v1`，Key 改为占位值，经适配器写入；托管的模型变量不能被成员密钥覆盖；Codex 只拦截平台下发的 `ACCESS_TOKEN` / `T3CODE_CODEX_LAUNCH_ARGS`，成员 / 项目绑定的同名 env 密钥照常注入（2026-10-23）。按 Provider 实例展开、模型变量保护、默认模型归一化与 Codex `setupMode=existing` 见 [arch-platform.md](arch-platform.md#模型供应商与模型网关)，实例侧端点见 [arch-gateway-auth.md](arch-gateway-auth.md#模型凭据代换端点d-057)。

## 撤销与生效

Gateway 不缓存鉴权与路由结果：实例停止 / 休眠 / 删除、证书取代、成员或项目被停用 / 移出、路由组停用或项目移出、连接 / 目录条目 / 账户停用、插件被租户停用或被平台禁止，都在提交后的下一个请求生效（实例进入 `stopping` 排空后也拒绝新模型请求，已开始的流不切断），矩阵见 [arch-gateway-auth.md](arch-gateway-auth.md#撤销与生效时机)。实例配置（模型列表、协议走网关还是供应商、Codex 托管供应商）只在下一次启动类操作（start、wake、restart、rebuild、restore）的 configure 阶段更新；运行中实例的模型列表热更新尚未接入。

## 账本、尝试与费用

口径以 [spec-usage-metering.md](spec-usage-metering.md#模型请求) 为准，这里只列要点：

- 每次上游调用前写 `llm_attempts`（`dispatching` → `succeeded` / `failed` / `aborted`）；超过 1 小时仍为 `dispatching` 的由 `usage_rollup` 标为 `unknown`（待对账，不重放）。外部 connector 的尝试结束时另记后端报告的请求 ID `backend_trace_id`（见“外部连接的管理通道”）。
- 每个请求一条终态事件 `llm_usage_events`（`(tenant_id, request_id)` 去重），按小时汇总到 `llm_usage_hourly`（含路由组与费用口径维度）；原始事件与尝试 30 天、汇总 13 个月。
- 费用只是按目录价格的美元（USD）内部估算（`estimated` / `catalog_estimate`，定点 12 位小数）；没有价格、没有用量或缺少缓存价格为 `unpriced`（金额为空，不是 0）。尝试级用量、后端计价、对账更正尚未实现。
- 读取接口（tag `llm-usage`）：租户管理员与审计员看全租户，项目管理员只看所管理项目，成员只经 `/me/llm-usage` 看自己；各自可见范围内都返回费用。LLM 报表与资源报表使用游标分页，合计不随分页变化，CSV 全量导出。

## 运维

Gateway 配置（`OPENGENT_` 前缀、`__` 表示层级，启动时校验）：

| 配置 | 默认 | 说明 |
| --- | --- | --- |
| `model_gateway.enabled` | `false` | 打开 `/m/`；要求 `tunnel.credential_listen_addr` 与 `secrets.master_key`。控制面读同一个变量决定是否下发网关条目 |
| `model_gateway.max_request_bytes` | 128 MiB | 请求体上限（解压后） |
| `model_gateway.request_read_timeout` | `60s` | 读取请求体的空闲时限 |
| `model_gateway.max_attempts` | `3` | 每个请求的上游尝试上限（1–10） |
| `model_gateway.account_max_concurrency` / `account_max_rpm` | `0` / `0` | 账户未设置限额时的默认值，0 为不限（0–1000 / 0–10000） |
| `model_gateway.affinity_ttl` | `1h` | 会话粘连的保持时间 |
| `model_gateway.attempt_unknown_after` | `1h` | 控制面把仍为 `dispatching` 的尝试标为 `unknown` 的阈值，最短 `5m` |
| `model_gateway.public_url` | 空 | 实例外调用方（虚拟 Key）的推理入口；控制面与 Gateway 读取同一个变量，需要 `enabled` 与 Gateway 的 `http.addr`；必须是 https（开发模式可以 http），主机不能是平台 / 控制台主机，也不能在实例或预览域名之下，见“虚拟 Key” |
| `model_gateway.public_ip_rate_limit` / `public_auth_failure_limit` | `1200` / `30` | 推理入口每个客户端 IP 每分钟的请求上限与鉴权失败上限（0 为不限） |
| `model_gateway.trusted_proxies` | 空 | 推理入口前的可信反向代理（IP / CIDR，逗号分隔），只采信它们的 `X-Forwarded-For` |
| `model_gateway.metrics_listen_addr` | 空 | 非空（`host:port`）时在该地址提供模型网关的 `/metrics`（Prometheus，只在内部网络开放），需要 `enabled`；Helm 为 `modelGateway.metricsPort` |
| `model_gateway.plugin_digest_mismatch` | `fail` | 插件 manifest 摘要不一致时：`fail` 拒绝启动；`disable_plugin` 照常启动并对所有租户停用该插件（见“插件目录”）。控制面读同一个变量；Helm 为 `modelGateway.pluginDigestMismatch` |

控制面另读 `tunnel.credential_addr`（为空时连接测试、模型发现与模型同步返回 `UNAVAILABLE`，周期同步不执行）与 `model_gateway.model_sync_interval`（默认 `6h`，最短 `1h`，开启定期同步的连接读取上游模型列表的间隔）。

- 部署：Compose 以 `OPENGENT_MODEL_GATEWAY__ENABLED`（默认 `false`）同时打开控制面与 Gateway，真实模型验收见 [ops-deploy-compose.md](ops-deploy-compose.md)（`E2E_MODEL_GATEWAY=1`）。平台 Helm Chart 用 `modelGateway.*`（`enabled` 同时下发给控制面与 Gateway，其余只给 Gateway），打开但 `tunnel.credentialPublicAddr` 为空时渲染失败，见 [ops-deploy-helm.md](ops-deploy-helm.md)。
- 发布与回滚：镜像、配置默认值、迁移顺序（含旧版本小时汇总在滚动升级期间失败的说明）、升级 / 回滚实测（`scripts/verify-model-gateway-upgrade.sh`，2026-10-24 通过）、回滚（关闭开关即回到 `404`，若租户策略仍开启，实例下一次启动类操作不再下发模型，关闭策略后才恢复模型供应商；数据库回退用各迁移的 down）与外部 connector 兼容性的检查项见 [ops-deploy-helm.md](ops-deploy-helm.md#发布检查模型网关m6-l)。Admin Web 在外部连接的新建 / 编辑对话框与详情页显示上表的锁定版本、已知情况与不支持的管理能力（静态表 `admin-web/src/features/model-gateway/connectorCompat.ts`，升级 connector 时同步修改）。
- 自有内核随 Gateway 镜像发布，不需要部署原版 Magpie；上游同步与本地补丁记录在 `server/internal/modelgateway/UPSTREAM.md`。
- 外部后端由服务运维方独立部署与升级（New API 为 AGPL-3.0、Sub2API 为 LGPL-3.0，OpenGent 只经 HTTP 调用、不分发其镜像；平台 Compose / Helm 中可选的 Sub2API 只引用其官方仓库的锁定镜像，不转存、不修改），必须满足上表的部署条件；Gateway 到外部后端与上游供应商的出站由部署网络控制，不经实例的 `opengent-egress`。
- 多副本时路由、冷却、粘连与账户限额按副本各自计算（不共享），限额实际是“每副本”上限。
- 允许列表之外的端点（两个入口都是）在鉴权与记账之前以 `404` 结束，不进入账本与请求日志：计数 `opengent_model_gateway_endpoint_blocked_total{protocol,method,path,entry}`（`method` 只取标准方法、其余为 `other`；`path` 只取前两段且只认已知的 API 资源名，如 `v1/files`、`v1/messages`，其余为 `other`；`entry` 为 `instance` / `virtual_key`），并按“协议 + 方法 + 路径分桶 + 入口”每分钟最多写一条 Info 日志 `model gateway refused an endpoint outside the allowlist`（字段只有这四项、实例 ID 与此前省略的次数 `suppressed`，不含请求头、正文、查询串、ID 与凭据）。新版本 Agent 开始调用未开放的端点时从这里发现。
- 排障：`/m/` 全部 `404` 时先确认 `model_gateway.enabled`，个别端点 `404` 查上面的计数与日志；模型不可用 `404` 查路由组是否发布且允许实例项目；`503` 查连接 / 目录条目 / 账户是否启用、插件是否注册；`403 MODEL_GATEWAY_PLUGIN_DISABLED` 查“模型网关插件”中该插件是否对租户启用、是否被平台禁止；Gateway 或控制面启动时报 `model gateway plugin catalog … digest mismatch` 说明构建没有重新生成摘要（`make gen`）——`plugin_digest_mismatch=disable_plugin` 时改为 Error 日志 `model gateway plugin disabled: manifest digest mismatch` 与目录中的“摘要不一致”，处理方式相同；外部连接 `401` / `403` 先查推理凭据与外部平台中该令牌的分组与额度。连接测试或模型发现返回 `UNAVAILABLE` 时查控制面的 `model_gateway.enabled` 与 `tunnel.credential_addr`、Gateway 的 8446 是否可从控制面访问。
