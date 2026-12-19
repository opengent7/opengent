# 平台与租户可配置开关与两级隐私契约（D-129 / D-134 / D-142）

> 状态：有效
> 最后核对：2026-12-19（基线提交 e2906517；修正租户开闸错误码与载荷读取角色矩阵）
> 关联代码：`server/internal/domain/`、`server/internal/service/`、`server/internal/telemetry/`、`server/internal/modelgateway/`、`server/internal/oginit/`

本规格定义 OpenGent 所有「默认保守、显式开启」治理开关的唯一事实表、生效逻辑（下限覆盖）、关闭后的存量清理语义以及对外数据边界。根 `README.md`、`SECURITY.md` 与其他 `docs/runtime/` 文档对隐私与能力边界的陈述均以本文件为准。

---

## 1. 两级边界模型

### 1.1 第一级：不可放开的绝对安全红线

以下约束**不受任何平台或租户开关影响**，在任何配置下均强制生效：

1. **凭据与密钥**：API Key、OAuth Access/Refresh Token、Session Token、Cookie、配对码、租户/实例加密密钥、成员加密环境变量**永不**以明文写入日志、审计、用量账本、OTLP 导出或回显给调用方；落库密钥统一信封加密，API 只回显 `last4`。
2. **网关鉴权隔离**：Gateway 转发到实例前剥离 `X-OpenGent-Authorization`、`og_ticket`、`og_gw`；平台 Cookie 使用 `__Host-`，`og_gw` 为 Host-only 且绑定 `instance_id`。
3. **SSRF 与云元数据防护**：云元数据地址永不放行；私有网段默认拒绝（详见 [arch-egress.md](arch-egress.md) 与 [arch-gateway-auth.md](arch-gateway-auth.md)）。
4. **实例私密性与审计不可篡改**：实例按 `owner_id` 强隔离，管理员仅能通过审计化 Break-glass 进入；`audit_logs` 仅追加、不可删改。
5. **未授权社区订阅认证插件禁通配符防误放行（D-142 / D-144）**：6 个社区订阅 OAuth 插件（`@magpie-community/opencode-{copilot,cursor,kiro,qoder,trae,factory}-auth`）不在内置默认目录推荐，且通配符白名单（`*`、`@scope/*`、`github:owner/*`）**永不**匹配它们；仅当平台管理员在 `provider_plugin_allowed_specs` 中显式逐项列出，或在平台开启 `allow_tenant_subscription_plugin_approval` 后由租户管理员在 `subscription_plugin_approvals` 中显式提交精确 `@version` + `integrity` 摘要 + `tos_ack=true` 批准时才允许安装。关闭委托或撤销批准在同一事务内禁用关联路由并物理清除 OAuth 凭据。

### 1.2 第二级：可配置治理开关（默认全关 / 保守基线）

所有扩展观察性、内容治理、第三方扩展与个人订阅登录能力均默认关闭（或默认 `warn`），且遵循 **D-129 下限覆盖语义**：

- **双层合取（`platform && tenant`）**：平台总闸门为 `false` 时，即使租户侧曾保存为 `true`，运行时仍严格按 `false` 生效（且租户尝试开启返回 `409 INVALID_STATE`）。
- **收紧即刻生效**：平台或租户管理员关闭任一采集类开关时，立即停止新增写入、立即拒绝明细读取（`404`），并在同一事务内物理清除存量敏感正文/片段（D-142）。

---

## 2. 开关唯一事实表

> 本表由 `server/internal/doccontract` 单元测试自动校验 JSON 键名、默认值与数值上下限，修改代码默认值时须同步更新本表。

<!-- doccontract:switches:start -->
| 开关 JSON 键 | 所属层与存储对象 | 默认值 | 上下限 / 允许值 | 生效合取条件 | 说明 |
|---|---|---|---|---|---|
| `allow_body_capture` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户开启模型网关请求/响应正文留存 |
| `allow_otlp_body_export` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 需同时开启 `allow_body_capture` | 是否允许租户在 OTLP Exporter 中启用 `include_bodies` 外发脱敏预览 |
| `allow_pii_audit_records` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户开启 PII 命中审计片段记录 |
| `allow_upstream_error_echo` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户透传/记录经脱敏截断的上游错误正文摘要 |
| `allow_policy_system_prompt` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户规则注入 `system_prompt` 前缀/后缀 |
| `allow_policy_regex` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户规则使用有界 RE2 正则条件 |
| `allow_provider_plugins` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户安装/启用第三方 Magpie 供应商插件（D-134） |
| `allow_subscription_providers` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 平台总闸门 | 是否允许租户登记与使用原生订阅上游供应商（ChatGPT / GitHub Copilot，设备码/OAuth 令牌信封加密；关闭时同事务停用连接并清除 OAuth 凭据） |
| `allow_tenant_subscription_plugin_approval` | 平台 (`platform_settings.model_gateway`) | `false` | `bool` | 需同时开启 `allow_provider_plugins` | 是否允许租户管理员以精确版本 + 摘要 + 条款确认自主批准 6 个社区订阅认证插件（D-144；仍禁通配符） |
| `provider_plugin_allowed_specs` | 平台 (`platform_settings.model_gateway`) | `[]` | 最多 `128` 条 npm/`github:` 规则 | 空数组严格默认拒绝（fail-closed） | 允许安装的插件白名单；通配符不匹配未授权社区订阅插件（D-142） |
| `body_capture_max_bytes` | 平台 (`platform_settings.model_gateway`) | `16384` | `1024..65536` | 正文留存单侧截断上限（字节） | 单条请求/响应正文预览最大字节数 |
| `body_capture_retention_days` | 平台 (`platform_settings.model_gateway`) | `7` | `1..30` | 正文留存 TTL（天） | `llm_request_payloads` 到期清理上限 |
| `model_gateway_body_capture` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_body_capture && model_gateway_body_capture` | 开启租户级模型网关请求/响应正文脱敏截断留存 |
| `eval_body_capture` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_body_capture && eval_body_capture && eval_suite.capture_enabled` | 开启租户级 AgentEval 试炼加密正文与 LLM-as-judge 评语留存（D-144；独立于成员交互流量的 `model_gateway_body_capture`，仅限 mTLS ephemeral 试炼、排除虚拟 Key） |
| `model_gateway_pii_audit_records` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_pii_audit_records && model_gateway_pii_audit_records` | 开启租户级 PII 命中元数据/脱敏摘要留存 |
| `model_gateway_upstream_error_echo` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_upstream_error_echo && model_gateway_upstream_error_echo` | 开启租户级上游错误摘要留存与脱敏回传 |
| `model_gateway_policy_system_prompt` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_policy_system_prompt && model_gateway_policy_system_prompt` | 开启租户级策略规则 `system_prompt` 改写 |
| `model_gateway_policy_regex` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_policy_regex && model_gateway_policy_regex` | 开启租户级策略规则 RE2 正则匹配 |
| `model_gateway_provider_plugins` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_provider_plugins && model_gateway_provider_plugins` | 开启租户级第三方 Magpie 供应商插件管理与路由 |
| `model_gateway_subscription_providers` | 租户 (`tenants.security_policy`) | `false` | `bool` | `allow_subscription_providers && model_gateway_subscription_providers` | 开启租户级原生订阅供应商（ChatGPT / GitHub Copilot）管理与路由；添加账户须确认条款风险；关闭时同事务停用连接并清除 OAuth 凭据 |
| `subscription_plugin_approvals` | 租户 (`tenants.security_policy`) | `[]` | 最多 `32` 条 `{spec@version, integrity, tos_ack}` | `allow_provider_plugins && allow_tenant_subscription_plugin_approval && model_gateway_provider_plugins` | 租户管理员精确固定版本 + SRI 摘要 + 条款确认的社区订阅认证插件批准清单（D-144）；撤销或关闸同事务禁路由并清除 OAuth 凭据 |
| `include_bodies` | 租户 Exporter (`tenant_otlp_exporters`) | `false` | `bool` | `allow_otlp_body_export && allow_body_capture && model_gateway_body_capture && include_bodies` | OTLP 追踪事件附带经脱敏截断的请求/响应预览（四重门控） |
| `allow_personal_provider_login` (平台) | 平台 (`platform_settings.provider_policy`) | `false` | `bool` | 平台总闸门 | 是否允许平台模式实例按驱动白名单放行个人订阅登录（R8 / D-131） |
| `allowed_personal_login_drivers` | 平台 (`platform_settings.provider_policy`) | `[]` | 官方支持个人登录的驱动子集（不含 `acpRegistry`） | 与租户子集取交集 | 平台允许放行个人订阅登录的驱动白名单 |
| `allow_personal_provider_login` (租户) | 租户 (`tenants.security_policy`) | `false` | `bool` | `platform.allow_personal_provider_login && tenant.allow_personal_provider_login` | 租户侧个人订阅登录开关 |
| `personal_login_drivers` | 租户 (`tenants.security_policy`) | `[]` | 须为平台 `allowed_personal_login_drivers` 子集 | 下发为 `OPENGENT_PERSONAL_LOGIN_DRIVERS` 保留环境变量 | 租户放行的个人订阅登录驱动白名单；收缩时需重启受影响实例 |
| `allow_member_provider_requests` | 租户 (`tenants.security_policy`) | `true` | `bool` | 租户单层 | 是否允许成员在客户端提交「申请开通模型/编码工具」（D-131） |
| `skill_scan_high_action` | 租户 (`tenants.security_policy`) | `warn` | `warn` \| `block` | 租户单层 | Skill 安全扫描命中 `high` 风险时的处置动作：`warn` 仅告警；`block` 同时阻断发布与实例下发 |
| `mcp_stdio_scan_high_action` | 租户 (`tenants.security_policy`) | `warn` | `warn` \| `block` | 租户单层 | `stdio` MCP Server 静态安全扫描命中 `high` 风险时的独立处置动作：`warn` 仅告警；`block` 阻断保存与实例下发 |
<!-- doccontract:switches:end -->

---

## 3. 关闭后的存量数据与读路径语义（D-142）

为防止关闭开关后在 7 天 TTL 窗口内重新开启导致历史敏感内容「复活」，三类落库载荷开关（正文留存、PII 审计摘要、上游错误正文）执行以下一致性契约：

1. **写入门控**：开关关闭后，Gateway / Server 立即停止向 `llm_request_payloads` 写入对应字段。
2. **读取门控**：访问 `GET /api/v1/usage/llm/requests/{request_id}/payload`（租户经 `X-OpenGent-Tenant` 请求头） 时，实时评估当前平台与租户双层开关；若全关返回 `404 NOT_FOUND`，单类关闭则返回空字段。
3. **关闭即物理清除（同一事务）**：
   - 租户关闭 `model_gateway_body_capture`、`model_gateway_pii_audit_records` 或 `model_gateway_upstream_error_echo` 时，在更新 `tenants.security_policy` 的**同一数据库事务**中，清空该租户 `llm_request_payloads` 对应列（`request_body` / `response_body`、`pii_records`、`upstream_error_detail`），并物理删除所有字段均已清空的行；清除行数（`cleared_payload_rows` / `purged_payload_rows`）写入审计事件。
   - 平台关闭 `allow_body_capture`、`allow_pii_audit_records` 或 `allow_upstream_error_echo` 时，在更新 `platform_settings.model_gateway` 的**同一数据库事务**中，执行跨全部租户的对应列清空与空行物理删除，并在平台审计事件中记录清除行数；关闭 `allow_body_capture` 同时在同事务物理清除全平台 `eval_trial_payloads`（含 LLM-as-judge 评语）并递增平台 epoch 阻断迟到写入。
   - 租户关闭 `eval_body_capture` 或 Eval Suite 关闭 `capture_enabled` 时，按相同 D-142 锁序递增对应 epoch 并在同一数据库事务物理清除该租户/Suite 的 `eval_trial_payloads`（含 LLM-as-judge 评语）且记录清除计数审计日志（`purged_eval_payload_rows`）；迟到异步写入经三层 epoch fencing 拦截丢弃。
4. **未落库的历史外发边界（OTLP）**：
   - OTLP Exporter 启用 `include_bodies=true` 需要四重门控全部为 `true`（`platform.allow_otlp_body_export && platform.allow_body_capture && tenant.model_gateway_body_capture && exporter.include_bodies`）。
   - 正文预览在发出前均已按 `body_capture_max_bytes` 截断并经凭据/密钥脱敏；**但数据一旦发送至租户自行配置的外部 OTLP 接收端（如 Datadog、Grafana Tempo、自建 Collector），即脱离 OpenGent 控制面生命周期管理，无法远程撤回**。开启 `include_bodies` 的租户管理员对接收端的留存期限、访问控制与合规审计承担数据控制者责任。

---

## 4. 个人订阅登录开关收紧与实例生效（R8 / D-131）

- 平台模式实例默认屏蔽所有个人订阅 OAuth 登录（`OPENGENT_PERSONAL_LOGIN_DRIVERS` 为空或未设置），且该环境变量由 `og-init` 注入并受平台保留，禁止成员密钥或 `settings.json` 覆盖。
- 当平台或租户管理员**扩大**放行驱动白名单时，新配置写入策略并在实例下次拉取配置/启动时生效。
- 当平台或租户管理员**关闭** `allow_personal_provider_login` 或**收缩**驱动白名单时，控制面标记安全收紧事件并审计；已运行实例需按策略重启/重建以清除运行中进程环境变量。

---

## 5. 谁能读与谁能改

| 角色 | 平台总闸门 | 租户开关 | 脱敏正文 / PII 审计明细 | 审计记录 |
|---|---|---|---|---|
| 平台超级管理员 (`platform_admin`) | 读 / 写 | 只读平台汇总（进入租户视图后按租户管理员权限操作并记审计） | 跨租户平台区无权直接读取；进入租户视图后受双层开关约束可读并记审计 | 全平台审计 |
| 租户管理员 (`tenant_admin`) | 只读（有效态与上限） | 读 / 写（受平台总闸门约束） | 仅在对应双层开关均开启时可读本租户明细 | 每次读写均调用 `audit.Record` |
| 租户审计员 (`tenant_auditor`) | 只读（有效态） | 只读 | 无权读取（需 `RouteGroupManage` 权限） | 只读 |
| 项目管理员 / 普通成员 | 不可改 | 仅读与自身相关的有效态（如个人登录可用驱动、自助申请开关） | 无权读取他人请求正文 | — |
