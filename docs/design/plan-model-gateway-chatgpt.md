# 模型网关原生订阅账户（ChatGPT & GitHub Copilot）：实施方案

> 状态：进行中（G1–G4 已落地，G5 待真实账户验收，D-145）
> 最后核对：2026-12-13（D-145 解冻并扩展至 ChatGPT + GitHub Copilot 原生订阅，对齐 opengent7/magpie@36f6f507ae87）
> 关联代码：server/internal/modelgateway/、server/internal/gateway/modelgateway.go、server/internal/service/、admin-web/src/features/model-gateway/

> **落地说明（2026-12-13，D-145）**：G1–G4（数据迁移与 RLS、OpenAPI 与多语言 SDK、`native/chatgpt` & `native/copilot` 纯 HTTP 引擎、控制面/River/Gateway 热路径集成、Admin Web 设备码/PKCE 登录与额度窗口界面及单测/Playwright mock E2E）已全部实现并通过；原方案范围按 D-145 扩展为同时支持 **ChatGPT 订阅（设备码 + PKCE 回调兜底）** 与 **GitHub Copilot 订阅（含 `<org>.ghe.com` 企业版）**，受双层 D-129 开关（`allow_subscription_providers` + `model_gateway_subscription_providers`，关闭同事务按 D-142 清库）保护，并同步落地 Magpie `smart` / `pace` / `pace_drain` / `free_expiring` 策略与 `use_first` / `no_stand_in` 调度标志。表名统一为 `model_gateway_subscription_signins`，`UPSTREAM_ACCOUNT_REVOKED` 使用 `409 Conflict`。G5（使用真实 ChatGPT / Copilot 订阅账户端到端实测）待提供真实测试账户后验收。

D-095 让模型网关首版只支持 API Key 供应商，订阅 / OAuth 账户按供应商逐个开放。本文是第一个：租户管理员把 ChatGPT 订阅（Plus / Pro / Business / Enterprise）登记为自有连接下的账户，成员的 Agent 经路由组使用它，上游是 ChatGPT 的 Codex 后端（与 Codex CLI 用 ChatGPT 登录时相同）。需求口径以 PRD §6.5（模型凭据）与已归档的 `plan-model-gateway-plugins.md`（§5.1 账户与 `auth_kind`、§11 第 4 项）为准，工程约定以 `AGENTS.md` 为准。

## 一、目标与范围

**做**：

1. 自有连接（`opengent` 插件）新增上游 `chatgpt`：账户 `auth_kind = device_code`，以设备码登录 ChatGPT 取得令牌。
2. 租户管理员在 Admin Web 中为连接添加 ChatGPT 账户：平台向 `auth.openai.com` 申请设备码，管理员在任意浏览器打开 ChatGPT 的设备页输入，平台轮询直到完成（不需要回调地址，平台在内网也可以登录）。
3. 令牌只在平台：刷新令牌、访问令牌与 ID 令牌以信封加密保存（`internal/secret`，用途新增 `upstream_oauth`），只写不读；Gateway 在内存中使用访问令牌，到期前刷新，刷新失败标记账户 `error` 并通知租户管理员。
4. 推理：路由组成员指向 ChatGPT 账户时，Gateway 把 Responses 请求发到 `https://chatgpt.com/backend-api/codex/responses`（带 `chatgpt-account-id` 与 Codex 的客户端头），按 Codex 后端的要求改写请求体（`instructions`、`store=false`、流式）；Anthropic Messages 与 Chat 请求经现有协议转换（D-078）。
5. 额度：按分钟读取 `/wham/usage` 的 5 小时与每周窗口，写入账户 `quota_snapshot`；窗口用尽的账户在重置前不再被选中（路由冷却），多个账户组成的路由组按剩余额度轮转；用量页显示各窗口的剩余百分比与重置时间。
6. 撤销：删除账户时调用 OpenAI 的撤销接口并删除密文；`401 token expired / revoked` 时停用账户并通知。

**不做**：

- ChatGPT 网页聊天、图片与文件接口；只做 Codex 后端的 Responses 推理与模型列表。
- 浏览器回调式登录（`localhost:1455`）：平台没有本机浏览器，只做设备码。设备码被 OpenAI 关闭时提示改期（不做回调式登录的替代）。
- 成员用自己的 ChatGPT 账户：平台模式默认禁止个人订阅登录（PRD §6.5、R8，按 D-129 / D-131 可经平台与租户开关按 Driver 放开）；本方案针对租户管理员登记的共享账户。
- 其他订阅供应商（Claude、Gemini 等）：按 D-095 逐个开放，各自单独方案。

## 二、参考实现（Magpie fork）

| 能力 | Magpie 位置 | 迁入方式 |
| --- | --- | --- |
| 设备码登录 | `internal/provider/codex_device_signin.go`（`/api/accounts/deviceauth/usercode` → 轮询 → `/oauth/token`） | 迁入 `modelgateway/native/chatgpt`：只保留 HTTP 交互与解析，状态放在数据库（多副本、重启后可继续轮询到期前的设备码），去掉本机窗口 |
| 令牌刷新与撤销 | `account.go`（`codexTokenURL`、刷新）、`chatgpt_api.go`（`siwcRevoke`） | 刷新改为按账户加锁（PostgreSQL advisory lock），新令牌在同一事务中加密写回；不写本机文件 |
| 请求头与请求体 | `codex_request.go`（`codexClientHeaders`、`codexAccountHeaders`、`codexBody`、`codexInput`） | 迁入：`originator`、`User-Agent`、`chatgpt-account-id`、`instructions` 与 `store=false` 的改写；本机保存的 Codex 提示词文件不迁入，`instructions` 取请求自带的或平台默认 |
| 额度窗口 | `codex_limits.go`、`subscription_usage.go`、`codex_usage_words.go` | 迁入 `/wham/usage` 的解析；调度只用"窗口用尽 → 冷却到重置时间"，不迁入 Magpie 的余量预测与积分自动重置 |
| 失效检测 | `codex_expired.go` | 迁入错误分类：令牌过期 / 被撤销 → 账户 `error`，不重试 |
| 模型列表 | `siwcFetchModels`、`codex_entries.go` | 发现结果写入模型目录（与 API Key 连接的模型发现相同的入口与审核） |

迁入遵循 `server/internal/modelgateway/UPSTREAM.md` 的做法：按文件记录上游 SHA 与取舍，正文红线（D-076、D-078）不变——请求与响应正文只在内存中改写，不记录、不保存。

## 三、数据模型

- `model_gateway_providers.upstream_provider` 增加 `chatgpt`；ChatGPT 连接没有 `inference_base_url`（固定为 Codex 后端），没有 API Key。
- `model_gateway_accounts`：`auth_kind = device_code`，`secret_id` 指向 `upstream_oauth` 密钥（内容为令牌 JSON，信封加密）；`external_account_ref` 保存 ChatGPT 的账户 ID（`chatgpt_account_id`，用于请求头，非敏感）；`account_label` 默认取登录邮箱的脱敏形式；`status` 用现有的 `pending_authorization` / `active` / `error` / `disabled`；`quota_snapshot` 保存窗口（`primary` / `secondary` 的已用百分比、窗口长度、重置时间、`plan_type`）与 `observed_at`。
- 新表 `model_gateway_device_signins`（租户表，FORCE RLS）：`id`、`tenant_id`、`provider_id`、`account_id`、`user_code`、`device_auth_id`（加密）、`interval`、`expires_at`、`status`（`waiting` / `completed` / `expired` / `failed` / `cancelled`）、`error_code`、`created_by`。轮询由 River 任务执行，任一副本都能接着轮询。
- 迁移只增不改；`upstream_provider` 的 CHECK 与 `secrets.purpose` 的 CHECK 扩展值。

## 四、接口（先改 `openapi.yaml` 再 `make gen`）

| 接口 | 说明 |
| --- | --- |
| `POST /model-gateway/providers/{provider}/accounts:start-device-signin` | 租户管理员；返回 `signin_id`、`user_code`、`verification_uri`（`https://auth.openai.com/codex/device`）与 `expires_at`；审计 |
| `GET /model-gateway/device-signins/{signin}` | 轮询状态；完成后返回账户 ID；`user_code` 只在等待中返回 |
| `POST /model-gateway/device-signins/{signin}:cancel` | 取消等待 |
| `POST /model-gateway/accounts/{account}:refresh-usage` | 立即读取额度窗口（否则每分钟一次） |
| 现有账户接口 | 列表 / 详情增加 `plan_type`、额度窗口、令牌到期时间（不含令牌）；删除时撤销令牌 |

错误码沿用现有 `MODEL_GATEWAY_*` 分类，新增 `DEVICE_SIGNIN_EXPIRED`、`DEVICE_SIGNIN_UNAVAILABLE`（OpenAI 不接受设备码）、`UPSTREAM_ACCOUNT_REVOKED`，中英文案齐全。

## 五、Gateway 推理路径

1. 路由解析选中 ChatGPT 账户 → 读取访问令牌（进程内缓存，按账户 + 令牌版本；到期前 5 分钟由刷新任务换新，Gateway 读到旧版本时重新读库）。
2. 客户端协议为 Responses 时直通改写（`codexBody`），Messages / Chat 先经 D-078 转换为 Responses。
3. 响应：流式 SSE 直通；用量从 `response.completed` 的 `usage` 记账（D-076 白名单不变），费用为"订阅"——`cost_status = subscription`，不按目录价格估算（看板显示"订阅内"）。
4. 错误分类：`429` 且额度窗口用尽 → 冷却到重置时间并切换候选；`401` 过期 → 刷新一次再试；撤销 → 账户 `error`；其他按现有分类。

## 六、安全与合规

- 令牌是租户的 ChatGPT 账户凭据：只在 Gateway 与控制面的内存中解密，不出现在日志、审计参数、错误与接口响应中；实例与客户端只拿到网关占位凭据（D-057 不变）。
- **条款风险**：OpenAI 的服务条款对订阅账户的共享使用有限制（个人订阅不得多人共用；Business / Enterprise 按席位）。平台只提供"租户管理员登记、按路由组给成员使用"的能力，是否符合条款由租户负责；Admin Web 添加账户时要求勾选确认（记录确认人与时间，审计），文案说明风险。是否需要平台层面的额外限制（例如只允许 Business / Enterprise 计划、每个账户限定成员数）见第九节待确认。
- 出站：Gateway 访问 `auth.openai.com` 与 `chatgpt.com`，部署须放行；内网部署经出站代理。

## 七、Admin Web

- 模型网关 → 自有连接 → 新建时可选上游"ChatGPT 订阅"；连接详情的账户列表：添加账户（设备码对话框：显示用户码、复制、打开链接、倒计时、完成后自动刷新）、额度窗口（5 小时 / 每周的已用百分比与重置时间）、计划类型、状态与最近错误、重新登录（令牌失效后）、删除（撤销）。
- 用量页：订阅账户的请求、Token 与"订阅内"费用口径分开显示。
- 中英文案齐全，状态用 `StatusBadge`。

## 八、实施拆分与验收

| PR | 内容 | 验收 |
| --- | --- | --- |
| G1 数据与领域 | 迁移（`upstream_provider = chatgpt`、`upstream_oauth`、设备码表与 RLS）、domain 校验、sqlc；`openapi.yaml` 与 `make gen` | 迁移 up / down；RLS 跨租户读写被拒；`make gen` 无 diff |
| G2 设备码登录与令牌 | `modelgateway/native/chatgpt`：设备码、轮询（River）、令牌加密保存、刷新（advisory lock）、撤销；接口与审计、通知 | 假 `auth.openai.com`（`chatgpttest`）上的单元 / 集成测试：成功、过期、取消、OpenAI 关闭设备码、刷新竞争（两副本只刷新一次）、撤销；日志与审计中没有令牌（标记测试） |
| G3 推理与额度 | Codex 后端的请求改写与错误分类、`/wham/usage` 读取与冷却、费用口径 `subscription` | 假 Codex 后端：流式 / 非流式、三种客户端协议、窗口用尽切换到下一个账户、401 刷新、撤销；账本行与红线检查 |
| G4 Admin Web | 第七节页面、i18n、Playwright（mock API） | `vp test`、`vp lint`、Playwright |
| G5 真实验收 | 真实 ChatGPT 账户：设备码登录、Codex 与 Claude Code 经路由组的真实回合、额度窗口显示、刷新（缩短刷新阈值）、删除后撤销 | 需要产品负责人提供账户（第九节） |

估计：G1–G4 约 5–7 人日；G5 取决于账户就绪。

## 九、待确认

1. **真实验收的账户**：需要一个可以用于测试的 ChatGPT 账户（建议 Business 或 Pro；个人 Plus 也能跑通技术验收）。登录时需要账户持有人在浏览器中输入设备码并完成 ChatGPT 的登录（含二次验证）。
2. **条款风险与限制**：是否只允许 Business / Enterprise 计划登记（推荐默认：不限制计划，添加账户时要求租户管理员确认条款风险）；是否限制每个订阅账户可服务的成员数（推荐默认：不限制）。
3. **费用口径**：订阅请求在用量报表中不估算费用、显示"订阅内"（推荐默认）。
