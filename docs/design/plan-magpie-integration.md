# Magpie 模型网关插件接入 OpenGent：设计与实施计划

> 状态：草稿（评审中）
> 最后核对：2026-10-12（基线提交 d67b8d5）
> 关联代码：server/internal/service/model_provider.go、server/internal/runtimeagent/、server/internal/authz/、server/api/openapi.yaml、t3code/packages/provider-core/

## 1. 目标与结论

本方案把 [yetone/magpie](https://github.com/yetone/magpie) 的模型网关能力接入 OpenGent，满足四个产品目标：

1. 租户管理员在企业边界内管理 API Key、OAuth/订阅账户和其他已审核的 Provider；成员不接触上游凭据。
2. 租户管理员可以建立路由组，把多个 Provider、账户和模型作为一个可选模型，并在配额、错误或故障时切换。
3. Magpie 的 Provider/路由扩展以 OpenGent 插件形式受控启用。
4. 控制面提供租户总看板和按租户成员拆分的模型请求量、Token、成本与失败数据。

登录 T3Code 平台模式后，平台为成员和实例签发受范围约束的虚拟模型 Key。T3 Runtime 只使用 OpenGent Gateway 地址和虚拟 Key；真实 API Key、订阅刷新令牌和 Provider 插件凭据只在 Gateway 的租户隔离运行边界内出现。成员不再需要在 T3Code 中配置上游 Key，也不使用平台模式的个人订阅登录。

本方案只写设计和实施顺序，不声称任何功能已经实现。当前工作树有未提交的 Egress 等改动，本文不覆盖、不修改这些改动。

优先级说明：现有 PRD 将平台 LLM 代理和 Token 能力放在后续阶段；本需求把“Gateway 代理 + 成员维度用量/成本”明确提升为本项目的首批交付目标。评审通过后应同步更新 PRD、OpenAPI 和发布门；实例资源用量的既有 P0 不受影响。

### 1.1 推荐的最小实现

- 新增一个 OpenGent Model Gateway 服务/插件边界，负责虚拟 Key、路由、上游凭据、插件调用和 LLM 用量事件。
- 将 Magpie 的行为语义移植到 OpenGent 的 Provider Adapter/Plugin ABI；不直接 import Magpie 的 `internal/*` 包，也不把 Magpie 的单机配置文件复制到实例。
- 首个版本支持 OpenAI-compatible、Anthropic-compatible、已审核的 Magpie 订阅插件和第三方 API Key；先实现顺序路由 + 失败切换，`smart` / `usage` / `pace` 在计量稳定后启用。
- 插件只能来自平台审核并签名的目录。租户可以启用和配置插件，P0 不允许租户上传任意 npm、Git 或本地代码。

这里的“插件”分两层：第一层是可启用的 Magpie Model Gateway worker；第二层是由平台审核、签名并按 ABI 注册的 Provider/路由扩展。Provider 覆盖范围以已发布适配器目录为准；未收录的 Provider 需要新增适配器，不能把“支持所有 Provider”解释为接受任意代码或任意凭据格式。

未包含的能力：成员自带上游订阅、实例内直接访问真实 Provider、提示词/会话正文存储、任意插件代码执行、支付结算和按美元余额扣款。

## 2. Magpie 调研结论

### 2.1 已有能力

调研基于 Magpie 主分支快照 `48e59c5b8908aac83ac9d3b52e40a6fabe272331`（2026-10-12）。仓库 README 将其定义为本机统一 Gateway：可把 Claude Code、Codex、Gemini CLI 等请求送到不同 Provider，并在配额用完时切换（README.md:298-336）。代码和命令行还显示了以下可复用语义：

| 能力 | Magpie 证据 | OpenGent 采用方式 |
| --- | --- | --- |
| 多协议 Gateway | `internal/gateway/gateway.go:517-580` 注册 Chat Completions、Responses、Anthropic Messages、Gemini、Embeddings、Rerank、Images、Videos 等入口 | Gateway 对外保留 Agent 需要的协议；协议转换只在 adapter 层做 |
| Provider 与账户 | `internal/provider/provider.go`、`internal/provider/models.go` 区分 Provider、API Key、订阅账户、可用模型和账户模型范围 | 归一为 `provider`、`provider_account`、`model_catalog`；凭据由 OpenGent Secret Box 管理 |
| 路由组 | README 的 `group add ... routing=smart|order|rotate|usage|pace`；`internal/gateway/routing.go:3-12` 描述按账户/Key 选择、失败休息和恢复 | 先实现 `order`、quota/rate-limit failover；其余策略以可观测计量为前置 |
| 失败恢复 | `internal/gateway/routing.go` 对 credit、quota、rate、auth 等失败分类，并保留 reset/wait 信息 | 迁移错误分类、熔断和重试语义；流式响应已经开始后禁止透明换 Provider |
| 虚拟调用者限制 | `internal/gateway/key_limit.go:22-60` 在上游调用前按调用者 Key 预留请求量/Token/成本额度 | 用 OpenGent 虚拟 Key 的租户、项目、成员、实例和路由组 claims 做授权与限流 |
| 用量与成本 | `internal/usage/usage.go:1-38,186-240` 以 JSONL 记录请求、Provider、账户、模型、输入/输出/缓存 Token、错误、耗时；`internal/usage/ledger.go` 汇总并按价格计算成本 | 改为控制面不可篡改原始事件 + 小时汇总；增加 tenant/project/user/instance/route_group 和价格快照 |
| 插件 | `internal/plugin/store.go:1-17,45-70` 保存插件 spec、开关、options、provider 偏好；`internal/plugin/host.go` 以独立 Host、stdin/stdout 消息和有界流量运行插件 | 保留独立进程、ABI、能力声明和资源上限；禁止把插件直接放进控制面进程 |
| 订阅迁移 | Magpie `AGENTS.md` 说明部分订阅被移到社区 OpenCode 插件，迁移后由插件负责登录、模型、请求、用量和错误 | 仅接入租户管理员已同意且平台目录审核过的适配器；每个 Provider 的条款和 OAuth 范围单独记录 |

### 2.2 不直接复用的部分

Magpie 的 Provider、账户和 usage 状态主要存在本机设置目录、插件目录、认证 JSON 和 `usage.jsonl`。它的 LAN 共享 Gateway 由本地 API Key 保护，调用者通常是同一台机器或可信局域网客户端；这些假设不等于 OpenGent 的租户隔离、RLS 和成员私有规则。

Magpie 的插件 Host 支持从 npm、Git 或路径安装并由 Bun 运行。这适合桌面用户扩展，不适合让租户管理员把任意代码带入平台控制面。OpenGent 只采用它的“插件独立进程 + Provider hook + 有界流式 RPC”思想，并用平台签名、固定摘要、最小权限、出站白名单和独立沙箱重新定义安装与运行边界。

Magpie 的成本可以按模型目录价格估算，但订阅配额、免费额度和第三方聚合商的真实账单不一定是美元。OpenGent 必须保存 `priced/unpriced/quota` 状态和价格快照，不能把未知成本伪装成零成本，也不能把订阅窗口使用量当成供应商账单。

## 3. OpenGent 当前基线与缺口

### 3.1 已有可复用链路

- `server/internal/service/model_provider.go:23-301` 已有租户级 Provider CRUD、AES-GCM 信封加密、API Key 只写不读、末 4 位返回、审计和 Runtime Agent 配置生成。
- `server/internal/store/migrations/00012_model_providers.sql` 和 `server/internal/store/queries/model_providers.sql` 已有 `tenant_id`、`FORCE RLS` 和带租户条件的查询。
- `server/internal/authz/authz.go:66-104` 的 `ModelProviderManage` 目前只授予租户管理员（超级管理员按平台规则等价），可作为 Provider 管理的权限起点。
- `server/internal/runtimeagent/config.go` 与 `adapter/claudecode`、`adapter/codex` 已把 agent-neutral Provider 配置转换成各 Agent 的环境和设置文件，且测试覆盖明文 Key 不进入配置文件。
- PRD §6.5、§11.3 已定义平台模式禁止个人订阅登录、平台写入 T3 Provider 配置和 `customModels` 的方向；这是本计划的安全边界。

### 3.2 必须补齐的缺口

- 当前 Provider 只有 `anthropic` / `openai` 两类，且每个租户每类一条；没有账户池、订阅 OAuth、虚拟 Key 或模型网关。
- `InstanceConfig` 会把租户真实 API Key 解密后注入实例 Runtime。对 Magpie 路径必须改为只下发 Gateway URL 和虚拟 Key；直连 Provider 作为兼容迁移路径单独标注。
- 当前“用量”是实例 CPU、内存、磁盘和运行时长配额，不包含 LLM 请求、Token、上游账户、价格或成员维度；现有 `usage_records` 仍只是设计预留。
- 当前仓库没有 `admin-web/`，当前 T3Code 检出也没有 `packages/opengent-*`、`OPENGENT_REMOTE` 或 `opengent` capability；Admin Web 和 T3 平台接入都属于待新增范围。
- T3 的本地 Usage SPI 扫描本地 Provider home，`UsageRecord` 没有 OpenGent 租户/成员/实例身份，不能直接作为平台账本。
- Skill/MCP 的 capability 设计是另一条线。Magpie Provider 插件不能复用 Skill/MCP 表，也不能借 `allow_member_capabilities` 绕过 Provider 管理权限。

## 4. 目标架构

```mermaid
flowchart LR
  U[成员登录 OpenGent] --> T3[T3Code 平台模式]
  T3 -->|descriptor + scoped virtual key| GW[OpenGent Model Gateway]
  GW --> V[Virtual Key 校验/限流]
  V --> R[Route Group Resolver]
  R --> A[Provider Account / API Key]
  R --> S[Subscription Plugin]
  A --> P[上游 API]
  S --> P
  GW --> E[LLM Usage Event Ingest]
  E --> RAW[(raw_llm_usage_events)]
  RAW --> AGG[(llm_usage_hourly)]
  AGG --> D[租户总览/成员看板]
```

### 4.1 请求流程

1. 成员登录后，控制面根据租户、项目、成员和实例权限签发短期、可撤销的虚拟 Key；Key 只包含随机值的哈希，原文只在签发响应或 Runtime 内存中出现。
2. T3 平台模式从环境 descriptor 得到 OpenGent Provider capability 和 Gateway endpoint。Runtime Agent 为 T3 写入 `customModels`、Gateway Base URL 和虚拟 Key 引用；不写上游 Key。
3. 成员选择模型或路由组。Gateway 从虚拟 Key claims 取 tenant、project、user、instance、允许的 route groups 和模型范围，再解析路由组。
4. Resolver 按策略选择账户/Key/模型。Provider Adapter 或插件负责上游协议、OAuth refresh、模型列表和错误归类。
5. 请求结束或失败后，Gateway 只记录元数据、Token、价格和状态，不记录 prompt、completion、工具参数、文件或会话正文。
6. 租户管理员在 Admin Web 管理 Provider、订阅账户、路由组、插件和用量；项目管理员只能使用被发布到项目的路由组，成员只能使用其虚拟 Key 允许的模型。

### 4.2 两种 Provider 交付模式

| 模式 | 上游凭据位置 | T3 看到的配置 | 用途 |
| --- | --- | --- | --- |
| `gateway` | Gateway worker 的 Secret/插件账户存储 | OpenGent Gateway URL + 虚拟 Key | 新功能默认模式，满足成员免 Key |
| `direct` | 现有控制面 Secret，在实例启动配置时注入 | Provider URL + 实际 Key | 兼容现有 M1b；迁移完成前保留，Admin 明示风险 |

新建的订阅和第三方 Provider 只能使用 `gateway`。`direct` 不得加入跨成员共享的路由组，也不得把真实 Key 复制给成员可读的客户端设置。

## 5. 领域与数据设计

表名为建议名，最终以迁移 SQL 和 OpenAPI 为准。所有租户表带 `tenant_id`、时间列、索引和 FORCE RLS；所有写操作和凭据使用写入审计。

表中出现的 `mgp_`、`mgw_`、`mga_`、`mrg_`、`mvk_` 等新 ID 前缀必须先登记到 `server/internal/pkg/ids`，再同步 OpenAPI schema、SDK 生成代码和迁移；不得只在文档中发明前缀。

### 5.1 Provider、账户和模型目录

现有 `model_providers` 保持为兼容直连 Provider。Gateway 路径增加归一化的账户层：

| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_gateway_plugins` | `id (mgp_)`、`name`、`version`、`abi_version`、`package_ref`、`sha256`、`signature`、`capabilities`、`status` | 平台目录维护；`enabled` 前必须验签、扫描和记录审计 |
| `model_gateway_providers` | `id (mgw_)`、`tenant_id`、`plugin_id`、`kind`、`name`、`base_url`、`auth_mode`、`status`、`allowed_project_ids` | 一租户可有多个同类 Provider；`gateway` 是默认交付模式 |
| `model_gateway_accounts` | `id (mga_)`、`tenant_id`、`provider_id`、`account_label`、`auth_kind`、`secret_id`、`external_subject`、`status`、`last_refresh_at`、`quota_snapshot` | API Key、OAuth/订阅和插件账户统一归一；secret 只存引用，不能存明文 |
| `model_catalog_entries` | `id`、`provider_id`、`account_id`、`model_slug`、`display_name`、`protocols`、`context_tokens`、`price_snapshot`、`enabled` | 模型发现和管理员覆盖分开；价格按请求时快照 |

`auth_kind` 至少包括 `api_key`、`oauth_subscription`、`device_code`、`service_token`；具体支持由插件 manifest 声明。订阅的 `external_subject` 只存供应商用户/租户标识的脱敏值，不能用邮箱或 token 作为跨租户身份键。

### 5.2 路由组

| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_route_groups` | `id (mrg_)`、`tenant_id`、`name`、`description`、`strategy`、`status`、`published_at`、`default_model` | `draft/published/disabled`；租户管理员发布；名称在租户内唯一 |
| `model_route_members` | `id`、`tenant_id`、`route_group_id`、`provider_id`、`account_id`、`model_slug`、`priority`、`weight`、`constraints` | 只引用同租户、启用且项目可见的账户；约束包括 agent、上下文、输入类型 |
| `model_route_bindings` | `tenant_id`、`route_group_id`、`project_id`、`member_id`、`enabled` | 空项目集合表示租户范围；成员绑定不得超出项目成员关系 |

P0 策略：`order` 按 priority；Provider 返回可判定的 quota/rate/auth/transient 错误时执行受限 failover；流式响应已经写出内容后不切换。P1 再增加 `smart`、`rotate`、`usage`、`pace`，并要求有足够的请求和价格数据。每次尝试都带同一个 `route_id`，但只把一次用户请求计为一次业务调用。

### 5.3 虚拟 Key 与会话绑定

| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_virtual_keys` | `id (mvk_)`、`tenant_id`、`user_id`、`project_id`、`instance_id`、`route_group_ids`、`model_patterns`、`secret_hash`、`expires_at`、`revoked_at`、`last_used_at` | 只存哈希；默认短期、实例绑定、可轮换；成员停用、移项、实例删除时撤销 |
| `model_virtual_key_events` | `tenant_id`、`virtual_key_id`、`action`、`actor_id`、`reason`、`created_at` | 签发、轮换、撤销、拒绝和越权尝试全部审计 |

Gateway 只接受带虚拟 Key 的模型请求。Key claims 不由客户端自定义，租户/项目/成员从服务端会话和数据库解析。不能用单个租户共享 Key 代替成员 Key，否则无法做成员用量、撤销和越权审计。

### 5.4 LLM 用量与成本

| 实体 | 关键字段 | 保留与幂等 |
| --- | --- | --- |
| `llm_usage_events` | `event_id`、`tenant_id`、`project_id`、`user_id`、`instance_id`、`virtual_key_id`、`route_id`、`route_group_id`、`provider_id`、`account_id`、`requested_model`、`served_model`、`input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens`、`status`、`error_class`、`latency_ms`、`price_snapshot`、`cost_amount`、`cost_currency`、`cost_status`、`occurred_at` | append-only；`event_id` 唯一；重试/重复上报不重复计量；原始事件 30 天 |
| `llm_usage_hourly` | 维度同上但按 `period_start` 聚合，另有 `request_count`、`failed_count`、`token_sum`、`cost_sum` | 小时汇总 13 个月；租户、成员、项目、Provider、模型、路由组分别建索引 |

`cost_status` 为 `priced`、`unpriced`、`quota`、`estimated`。订阅窗口只产生 Token/请求/配额用量，除非管理员定义内部计价规则，否则不填美元成本。价格记录供应商、模型、输入/输出/缓存费率、来源和版本；看板使用事件中的快照，不追溯修改历史价格。

### 5.5 RLS 与权限

- `tenant_admin`：管理本租户所有 Provider、订阅账户、路由组、启用的插件和全租户 LLM 看板。
- `super_admin`：管理平台插件目录、跨租户聚合和租户视图；跨租户读写必须使用显式 platform scope 并审计。
- `project_admin`：为本项目选择已发布路由组、查看项目范围用量；不能添加 Provider 账户或读取租户账本外数据。
- `project_member`：只能使用已绑定路由组和自己的虚拟 Key；只能查看自己的用量（是否展示由产品页确认）。
- `auditor`：按已有审计权限读租户用量，不得管理凭据。

所有跨租户、未加入项目或未绑定路由组的资源均返回 `404`；同租户角色不足返回 `403`。Provider 账户状态、OAuth callback、Key 轮换、路由发布和用量导出都写审计。

## 6. 插件 ABI 与运行隔离

### 6.1 OpenGent 插件 manifest

```json
{
  "id": "magpie.provider.anthropic-subscription",
  "version": "1.0.0",
  "abi_version": "og-model-gateway-v1",
  "sha256": "sha256:…",
  "capabilities": ["oauth", "models", "chat", "usage", "quota"],
  "auth_methods": ["browser", "device_code"],
  "supported_protocols": ["anthropic", "responses"],
  "egress_domains": ["example-provider.com"]
}
```

实现接口最小化为 `DiscoverModels`、`StartAuth`、`CompleteAuth`、`RefreshCredential`、`Call`、`ReadUsage`、`ReadQuota`、`Health`。插件不得直接查询 OpenGent PostgreSQL、读取宿主文件、读取其他租户 Secret 或自行发起未声明出站连接。

### 6.2 Host 边界

- 每个插件运行在单独 worker，使用版本化 RPC（Unix socket 或受 mTLS 保护的 loopback）；响应和流式帧有大小、并发和超时上限。
- worker 只有本次调用的临时 Secret 引用；宿主通过 stdin/argv/日志传递凭据一律禁止。
- worker 使用只读镜像、非 root、无平台数据库访问、最小出站白名单和独立临时目录；崩溃由队列重启但不自动重复有副作用请求。
- 插件更新使用新版本灰度，旧 ABI 保留到所有租户切换后；摘要或签名不匹配时 fail closed。
- Provider 条款、OAuth scope、数据区域和是否允许订阅方式在 manifest 和 Admin Web 中可见；租户管理员必须完成确认后才可授权。

### 6.3 Magpie 适配层

适配器只迁移 Magpie 的模型/路由/错误/用量语义，不复制桌面 GUI、XDG 设置、LAN 共享和本地 JSONL 存储。Magpie 社区插件若要接入，先由平台维护者包装为 OpenGent ABI 并固定版本；不得让租户把任意 `npm`/`git` spec 直接传给平台。

## 7. T3Code 与客户端设计

当前 T3Code 的 `ProviderDriver`、`ProviderAuthController`、`ProviderInstanceRegistry` 和 `UsageService` 可作为 SPI 参考，但它们默认是本地 Provider home、CLI 认证和本地聚合，不能直接提供租户账本。

需要在 OpenGent 私有 T3Code 中新增 `packages/opengent-*`：

1. **OpenGent capability**：在 environment descriptor 增加 `opengent` 字段，包含 gateway endpoint、协议、虚拟 Key 生命周期/刷新能力、允许的 route groups 和平台模式标记；同步 contracts、server 生成器、client decoder 和测试。
2. **OpenGent virtual provider**：将 T3 的 provider instance 指向 Gateway；`customModels` 来自已发布路由组和模型目录，禁止成员在平台模式新增 Provider、改 Base URL、粘贴 Key 或使用订阅登录。
3. **登录与刷新**：OpenGent 登录成功后由控制面按实例签发虚拟 Key；Runtime Agent 在配置变更或 Key 即将过期时刷新；撤销事件经现有事件流传达，失败按安全默认拒绝请求。
4. **本地模式隔离**：本地模式维持上游 T3 行为和个人订阅；平台模式的数据目录、Provider settings 和凭据状态分区存储，平台代码只能在 `OPENGENT_REMOTE=1` 打包。
5. **UI**：模型选择器只显示 Gateway 返回的模型/路由组；Provider 设置页显示“由企业管理员管理”，成员看不到上游账户名称、密钥或 OAuth refresh token。

客户端 ↔ Runtime 现有 RPC、Gateway 实例代理和本地模式不重写。T3 模型请求走新 Gateway，实例文件、线程正文和工具参数仍留在实例边界内。

## 8. Admin Web 与 API 设计

先改 `server/api/openapi.yaml`，再运行 `make gen` 更新服务端和 SDK；不在 handler 中手写未登记路由。建议资源命名如下，最终以 API 评审为准：

| API | 用途 | 角色 |
| --- | --- | --- |
| `GET/POST /model-gateway/providers` | Provider 列表/创建（API Key、OAuth/订阅、Base URL、项目范围） | tenant_admin |
| `POST /model-gateway/providers/{id}:authorize` | 发起/完成管理员 OAuth 或设备码授权 | tenant_admin |
| `POST /model-gateway/providers/{id}:test` | 连通性、模型发现和权限测试；不返回明文凭据 | tenant_admin |
| `GET/POST /model-route-groups` | 草稿、成员、策略和项目绑定 | tenant_admin；项目管理员只读已发布项 |
| `POST /model-route-groups/{id}:publish` | 校验 Provider/账户/项目范围后发布 | tenant_admin |
| `POST /me/model-access:issue` | 为登录用户当前实例签发虚拟 Key；响应只返回必要的短期凭据 | 已登录成员 |
| `POST /me/model-access:rotate` | 轮换当前实例虚拟 Key | 已登录成员 |
| `GET /usage/llm` | 总览、按时间/项目/Provider/路由组筛选 | tenant_admin/project_admin/member（各自范围） |
| `GET /usage/llm/members` | 按成员聚合请求、Token、成本、失败 | tenant_admin/auditor |
| `GET /platform/model-gateway/plugins` | 平台插件目录、摘要、签名、兼容性 | super_admin |
| `POST /model-gateway/plugins/{id}:enable` | 为租户启用审核插件 | tenant_admin（平台允许时） |

Admin Web 页面按现有 SaaS 结构增加：Provider/订阅账户、路由组、插件、LLM 用量总览、成员明细、请求明细抽屉。请求明细只能显示请求元数据和错误摘要，不能显示 prompt、completion、headers 中的凭据或工具参数。

## 9. 实施计划

### 阶段 0：契约与 POC（先决）

1. 固定 Magpie 上游版本、许可证和每个订阅适配器的条款/授权范围；建立 `magpie-compatibility.md` 记录 Provider、协议、模型列表、配额和 usage 语义。
2. 定义 `og-model-gateway-v1` manifest、worker RPC、错误分类、价格快照和 usage event schema；用假 Provider 做重试、流式、重复事件和撤销测试。
3. 选择部署形态：单租户小规模可与控制面同机但仍独立进程；多副本/多租户必须独立 Gateway worker 池，Secret 和路由缓存按租户分区。
4. 形成一次技术决策：不 vendoring Magpie `internal/*`，不在实例运行 Magpie，不开放任意租户插件上传。评审通过后再写迁移。

**出口门**：ABI、数据驻留、插件权限和订阅合规边界评审通过；没有真实凭据进入测试夹具。

### 阶段 1：Gateway 后端基础

1. 新增插件目录、签名校验、worker 生命周期和资源限额。
2. 新增 Provider/account/model catalog/route group/virtual key 迁移、sqlc 查询、RLS 和领域校验。
3. 增加 `ModelGatewayManage`、`RouteGroupManage`、`ModelUsageRead` 等 authz 动作，并覆盖成员 403、跨租户 404、项目越权 404。
4. 实现 API Key、OAuth/设备码账户状态机：`pending → active → refresh_failed/disabled`；回调 state 一次性、短期、绑定 tenant/user/provider。
5. Gateway 实现 OpenAI Chat/Responses 和 Anthropic Messages 的最小转发、虚拟 Key 校验、限流和审计。先实现 `order` + quota/rate/transient failover。

**出口门**：真实 Key 只在 Gateway/worker 内存出现；虚拟 Key 不能访问其他租户/项目；失败切换和流式中止有测试；所有写操作有审计。

### 阶段 2：Magpie Provider 与路由组

1. 移植 Magpie 的模型发现、账户模型范围、错误归类、reset/backoff 和请求 trace 字段。
2. 接入第一个 API-key Provider 和一个经过审核的订阅插件；订阅只支持企业管理员授权。
3. 将 `group/<id>` 或 OpenGent route group id 解析为已发布路由；为模型列表输出稳定 display name、上下文窗口、协议和价格状态。
4. 增加 `smart`/`usage`/`pace` 前置指标；没有足够数据时禁用而不是猜测。
5. 对每个上游请求生成一次 route/attempt 记录，支持重试、取消、超时、429 reset 和上游 request id。

**出口门**：API Key、订阅、两种协议各至少有一条真实 Provider cell；路由组能在一个账户耗尽后切到下一个；上游返回错误时成员只看到统一错误码和 request id。

### 阶段 3：LLM 用量、成本与看板

1. Gateway 写入 append-only `llm_usage_events`；消费端按 event id 幂等聚合 `llm_usage_hourly`。
2. 记录租户、项目、成员、实例、虚拟 Key、route group、Provider、账户、requested/served model、Token、延迟、状态、错误分类和成本状态。
3. 价格来自平台模型目录或 Provider 返回值，保存价格快照和来源；未定价请求明确显示 `未计价`。
4. 实现租户总览、按成员、项目、Provider、模型和路由组的查询；导出按权限分页，默认不导出敏感账户标识。
5. 做请求量、Token 和成本对账；验证 Gateway 重启、重复上报、失败重试、跨小时边界和时钟偏移。

**出口门**：总看板与成员聚合一致；重复 event 不放大成本；不存在 prompt/response 明文；原始事件 30 天、小时汇总 13 个月的保留策略有效。

### 阶段 4：T3Code 平台模式

1. 在私有 T3Code 新增 `opengent` descriptor、OpenGent virtual provider 和 platform-mode settings lock。
2. Runtime Agent 生成 Gateway URL、虚拟 Key 引用和 route-group model catalog；更新/轮换时按空闲会话生效并通过事件流通知。
3. 隐藏平台模式下的 Add Provider、API Key、Base URL、CLI install/update、个人订阅登录和自定义模型入口；保留本地模式原行为。
4. 增加断线、唤醒、Key 过期、成员停用、项目移除和实例删除的负向流程。

**出口门**：成员登录后可以在不配置上游 Key 的情况下完成一次真实模型调用；停止/撤销后旧虚拟 Key 失败；本地模式回归不依赖 OpenGent。

### 阶段 5：Admin Web 与发布

1. 建立当前缺失的 `admin-web/` 基础架构并通过 `@opengent/sdk` 调用 API。
2. 先做 Provider/账户和路由组，再做插件目录和用量看板；每个列表实现加载/空/错误三态。
3. Playwright 覆盖租户管理员添加 API Key、完成订阅授权、发布路由组、成员调用、撤销 Key、查看成员用量。
4. 在 `docs/runtime/` 增加 Gateway 原理、管理员操作和用量语义；实现完成后把本计划移入 `docs/archive/` 或删除，并将稳定语义沉淀到 runtime 文档。

## 10. 验收矩阵与发布门

| 边界 | 必须证据 | 状态规则 |
| --- | --- | --- |
| Magpie 兼容性 | 固定 SHA、适配器回放 fixture、协议/错误/模型目录测试 | 没有 fixture 只能 `NOT RUN` |
| API Key Provider | 测试 Provider 的真实请求、Token 和价格对账 | 只跑 mock 不算真实 Provider PASS |
| 订阅 Provider | 管理员 OAuth/device-code 完成、refresh、quota/reset、条款确认 | 供应商不可用是该 cell `BLOCKED`，不改路由绕过 |
| 路由组 | 顺序、quota/rate failover、流式中止、无可用候选、并发去重 | 每个策略单独标 PASS/FAIL |
| 插件安全 | 签名/摘要校验、沙箱、出站白名单、超时、崩溃恢复、无跨租户 Secret | 任一越权为发布阻塞 |
| 虚拟 Key | 租户/项目/成员/实例 scope、轮换、撤销、旧 Key 失效 | 成员不能看到或使用上游 Key |
| 多租户 | API/RLS/缓存/usage 聚合跨租户负向测试 | 跨租户必须 404 |
| 用量与成本 | raw→hourly 幂等、成员维度、未计价状态、价格快照、30 天/13 个月保留 | 看板数值未经对账不能宣称完成 |
| T3 平台模式 | 登录、自动 Key、调用、刷新、唤醒、停用、设置锁 | 真实 Web/Electron 平台流程分别记录 |
| 本地模式 | 上游 T3 Provider 和个人订阅回归 | 平台代码不得改变本地模式 |

发布报告必须把本地单测、CI、真实 Provider、浏览器流程、部署拓扑和供应商条款接受分开列为 `PASS`、`FAIL`、`BLOCKED` 或 `NOT RUN`。

## 11. 风险与待确认事项

1. **供应商条款**：订阅 OAuth 能否由企业统一账户在远程 Gateway 使用，必须按 Provider 单独确认；不能因为 Magpie 已支持就默认合规。
2. **成本准确性**：订阅 quota 不等于账单；没有供应商账单 API 时看板必须显示未计价/估算，不能用于结算。
3. **插件供应链**：Magpie 社区插件版本、Bun/npm 依赖和行为会变；平台目录要锁摘要、做回放和 staged rollout。
4. **实时刷新**：订阅额度、路由熔断和价格目录是外部状态；缓存必须带 `observed_at`，过期状态不能装作实时。
5. **数据区域**：Provider 请求和 OAuth 回调可能跨区；租户策略需要限制允许的 Gateway worker 区域和出站域名。
6. **实例现有直连 Key**：迁移期间同一实例不能同时把真实 Key 和虚拟 Key 写入同一 Agent 配置；需要按实例选择 `gateway` 或 `direct`，切换时清理旧环境并审计。
7. **当前 T3 版本**：descriptor、platform-mode lock 和 OpenGent provider 都还没有实现，必须先在私有 T3Code 分支验证 SPI，不把上游已有 Provider/Usage 页面误认为平台能力。

### 需要产品/架构评审确认

- 订阅 Provider 的首批名单、授权地区和企业条款责任人。
- 成员是否能查看自己的模型成本，以及租户管理员是否能看到订阅账户显示名。
- 虚拟 Key 默认 TTL、是否允许成员手动复制 Key、是否允许项目管理员创建项目级机器人 Key。
- `gateway` 迁移是否在首个版本强制，还是允许 `direct` 兼容模式到某个里程碑后下线。
- 费用看板的货币、税费/折扣处理和“估算成本”是否仅供内部运营。
