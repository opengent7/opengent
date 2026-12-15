# 模型网关原生订阅账户（ChatGPT & GitHub Copilot）：实施方案

> 状态：已完成（G1–G5 全部落地并通过真实账户验收，D-145）
> 最后核对：2026-12-15（完成 G5 真实 ChatGPT Team + GitHub Copilot 订阅全链路实测与缺陷闭环，已归档）
> 关联代码：server/internal/modelgateway/、server/internal/gateway/modelgateway.go、server/internal/service/、admin-web/src/features/model-gateway/

本方案落实 [D-145](../design/decisions.md)（废弃 D-099，扩展 D-096 / D-129 / D-142），在自有模型网关内核 `opengent` 中提供 **ChatGPT 订阅** 与 **GitHub Copilot 订阅（含 `<org>.ghe.com` 企业版）** 两类纯 HTTP 原生订阅上游。G1–G5 已全部交付并通过真实订阅账户端到端验收，现行运行时架构与开关契约已沉淀至 [arch-model-gateway.md](../runtime/arch-model-gateway.md) 与 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md)。

## 一、已落地范围（G1–G4，D-145）

| 阶段 | 已交付内容 | 现行参考 |
| --- | --- | --- |
| **G1 数据与契约** | 迁移 `20261213220000_model_gateway_subscriptions_and_magpie_sync.sql`（`upstream_provider` 扩展 `chatgpt`/`copilot`、`secrets.purpose='upstream_oauth'`、`model_gateway_subscription_signins` 表与 `FORCE RLS`）与 `20261215180000_fix_subscription_signins_account_fk.sql`（`ON DELETE SET NULL (account_id)` 修复复合外键删账户 `23502`）；OpenAPI 与 Go / Python / TypeScript SDK 生成 | `server/api/openapi.yaml`、`docs/runtime/spec-opt-in-switches.md` |
| **G2 登录、刷新与双层开关** | 双层 D-129 开关（平台 `allow_subscription_providers` + 租户 `model_gateway_subscription_providers`，默认全关；关闸同事务按 D-142 停用连接、物理删除 `upstream_oauth` 凭据并取消等待会话）；ChatGPT 默认浏览器 PKCE 回调 URL（对齐 Magpie，保留设备码切换与 `DEVICE_SIGNIN_UNAVAILABLE` 自动回退）+ Copilot 设备码轮询（River 周期任务）；每次登录强制 `tos_accepted: true` 并记审计；PG advisory lock 串行令牌刷新与撤销（永久失效返回 `409 Conflict` `UPSTREAM_ACCOUNT_REVOKED`） | [arch-model-gateway.md](../runtime/arch-model-gateway.md)「原生订阅账户」 |
| **G3 推理、额度路由与计费** | `native/chatgpt`（Codex 后端 Responses 改写、实时采集 `x-codex-*` 响应头与 `/wham/usage`）、`wire.SniffEventStream`（兼容真实 ChatGPT Codex 省略 `Content-Type` 的 SSE 流）与 `native/copilot`（含 GHE 主机校验与 `/copilot_internal/user`）；对齐 `opengent7/magpie@36f6f507ae87` 引入 `smart` / `pace` / `pace_drain` / `free_expiring` 策略与 `use_first` / `no_stand_in` 开关；独立计费口径 `cost_status = 'subscription'`（跳过 USD 预算扣减，单独统计 `subscription_request_count`）；`RuntimeVerification` 按 D-144 结构性排除原生订阅账户 | [spec-usage-metering.md](../runtime/spec-usage-metering.md)、`server/internal/modelgateway/UPSTREAM.md` |
| **G4 Admin Web 与自动化测试** | ChatGPT 默认浏览器 PKCE 回调 / Copilot 设备码登录弹窗、条款确认、额度窗口进度展示、用量页「订阅内」分列，以及 Go 单测/集成测试与 Playwright mock E2E | `admin-web/src/features/model-gateway/` |

### 明确边界（不做）

- 不迁入依赖本机 `claude` CLI 与 MCP bridge 的本机 Claude 订阅（社区 JS 插件继续由 `magpieplugin/` + D-144 沙箱承载）。
- 不开放 ChatGPT 网页聊天、图片与文件等非推理端点（维持 `/m/` 端点白名单）。
- 不允许在未开启双层 D-129 开关或未勾选条款确认时创建/登录/路由原生订阅账户；具体上游供应商服务条款与合规责任由开启方租户承担。

## 二、G5 真实账户端到端验收记录（2026-12-15，PASS）

在本地隔离栈（PostgreSQL 18 + `server` + `gateway` + 真实外网直连官方 OpenAI / GitHub Copilot 端点）使用真实 **ChatGPT Team 订阅账户**与 **GitHub Copilot 账户**完成全量实测：

| 验收项 | 结论 | 实测证据 |
| --- | --- | --- |
| **1. 双层开关与同事务清库** | **PASS** | 平台/租户双关及仅平台开时创建 `chatgpt`/`copilot` 连接均被拒 `403`；`tos_accepted=false` 被拒 `400`；双开后正常创建并登录。保留活跃 Copilot 账户 + 等待中 ChatGPT 会话时关闭租户开关 `model_gateway_subscription_providers=false`，同事务立即停用 2 个连接、`secrets(purpose='upstream_oauth')` 物理清零（`0`）、等待会话转为 `cancelled`、`/m/chat/v1/chat/completions` 返回 `503 UNAVAILABLE`、`setTenantSecurityPolicy` 审计记录清理计数；再关闭平台总闸 `allow_subscription_providers=false`，新建连接返回 `403 SUBSCRIPTION_PROVIDER_NOT_ALLOWED`。 |
| **2. ChatGPT 订阅真实链路** | **PASS** | 通过浏览器 `oauth_pkce` 回调完成真实 Team 账户授权（审计写入 `tos_accepted=true` 与 `tos_accepted_by`），`/wham/usage` 回显 `5h`/`7d` 两个额度窗口，`:refresh-usage` 与 `/codex/models`（9 个实时模型）均 `200`。经 `g5-chatgpt` / `g5-chatgpt-live` 路由组完成真实 **Codex Responses 流式回合**（`200 text/event-stream`，`68/10` tokens，`usage_status=complete`）与 **Anthropic Messages 跨协议 → Codex Responses 流式回合**（`200 text/event-stream`，`70/12` tokens，`message_stop` 完整闭合），账本均记 `cost_status='subscription'`、`cost_amount IS NULL`，响应实时刷新 `x-codex-*` `observed_at`。将 `token_expires_at` 缩短至 `now()+2m` 后并发发起 2 路流式请求，PG advisory lock 串行触发单次主动刷新（`token_version: 1 → 2`，有效期续至 `+10d`，审计写入 `refreshModelAccountCredential` 且无 `refresh_token_reused` 冲突）。删除账户返回 `204` 并执行上游撤销。 |
| **3. GitHub Copilot 订阅真实链路** | **PASS** | 完成真实 GitHub 设备码授权（River 周期轮询落库，`2` 个额度窗口，`:refresh-usage` 正常，`/upstream-models` 返回 24 个模型）；经 `g5-copilot` 完成真实 Chat Completions 流式与 Anthropic Messages 跨协议流式回合，账本记 `cost_status='subscription'`、`usage_status='complete'`；删除账户返回 `204` 并触发短期会话缓存驱逐。（GHE `<org>.ghe.com` 主机校验由单测与前端校验覆盖。） |
| **4. 隐私与日志核对** | **PASS** | 扫描 `gateway` / `server` 全部日志与 `audit_logs`、`model_gateway_subscription_signins`、`model_gateway_accounts`、`llm_usage_events`、`llm_attempts`，全部提示词探针标记（`OG_G5_PRIVACY_MARKER_*`）与明文 OAuth 令牌命中数均为 `0`，`llm_request_payloads = 0`。 |

### G5 实测暴露并当场修复的 3 项问题（均已补齐回归测试与静态防线）

1. **真实 ChatGPT Codex 后端省略 `Content-Type` 导致跨协议 502 与直通计量缺失**：对齐 Magpie `eventStream`，新增 `wire.HasEventStreamPrefix` / `wire.SniffEventStream`（`server/internal/modelgateway/wire/sse.go`）并在 `native.Plugin` 三条流式路径接入；补齐 `TestSniffEventStream` 与 `TestNativePluginChatGPTSubscriptionOmittedContentType`，重测真实 Responses 直通与 Anthropic Messages 跨协议均一次通过。
2. **复合外键 `FOREIGN KEY (tenant_id, account_id) ON DELETE SET NULL` 导致删除已绑定登录会话的订阅账户报 500（`SQLSTATE 23502`）**：新增前向迁移 `20261215180000_fix_subscription_signins_account_fk.sql` 改为 PostgreSQL 15+ `ON DELETE SET NULL (account_id)`，并在 `server/internal/store/migrations_lint_test.go` 固化静态门禁拦截未来任何无列清单的复合 `ON DELETE SET NULL`；实测删除 ChatGPT 与 Copilot 账户均返回 `204` 且正确置空 `account_id`。
3. **Admin Web ChatGPT 默认登录方式对齐 Magpie**：因 OpenAI 默认在 ChatGPT 安全设置中关闭设备码登录且发起接口仍返回 `200`，将 `SubscriptionSignInDialog` 的 ChatGPT 默认流程改为 `oauth_pkce`（保留设备码切换与 `DEVICE_SIGNIN_UNAVAILABLE` 自动回退），并同步更新中英文 i18n、Vitest 单测与 Playwright E2E。
