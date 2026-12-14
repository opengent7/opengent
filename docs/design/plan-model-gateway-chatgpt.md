# 模型网关原生订阅账户（ChatGPT & GitHub Copilot）：实施方案

> 状态：进行中（G1–G4 已落地，G5 待真实账户验收，D-145）
> 最后核对：2026-12-14（按 D-145 已落地实现收口正文，聚焦剩余 G5 真实账户验收项）
> 关联代码：server/internal/modelgateway/、server/internal/gateway/modelgateway.go、server/internal/service/、admin-web/src/features/model-gateway/

本方案落实 [D-145](decisions.md)（废弃 D-099，扩展 D-096 / D-129 / D-142），在自有模型网关内核 `opengent` 中提供 **ChatGPT 订阅** 与 **GitHub Copilot 订阅（含 `<org>.ghe.com` 企业版）** 两类纯 HTTP 原生订阅上游。**G1–G4 代码、迁移、SDK、Admin Web 与单测/Playwright mock E2E 已全部落地**，现行运行时架构与开关契约已沉淀至 [arch-model-gateway.md](../runtime/arch-model-gateway.md) 与 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md)；本文件保留用于追踪 **G5 真实订阅账户端到端验收**，验收完成后移入 `docs/archive/`。

## 一、已落地范围（G1–G4，D-145）

| 阶段 | 已交付内容 | 现行参考 |
| --- | --- | --- |
| **G1 数据与契约** | 迁移 `20261213220000_model_gateway_subscriptions_and_magpie_sync.sql`（`upstream_provider` 扩展 `chatgpt`/`copilot`、`secrets.purpose='upstream_oauth'`、`model_gateway_subscription_signins` 表与 `FORCE RLS`）；OpenAPI 与 Go / Python / TypeScript SDK 生成 | `server/api/openapi.yaml`、`docs/runtime/spec-opt-in-switches.md` |
| **G2 登录、刷新与双层开关** | 双层 D-129 开关（平台 `allow_subscription_providers` + 租户 `model_gateway_subscription_providers`，默认全关；关闸同事务按 D-142 停用连接、物理删除 `upstream_oauth` 凭据并取消等待会话）；设备码轮询（River 周期任务）+ ChatGPT 在 `DEVICE_SIGNIN_UNAVAILABLE` 时的浏览器 PKCE 回调 URL 粘贴兜底；每次登录强制 `tos_accepted: true` 并记审计；PG advisory lock 串行令牌刷新与撤销（永久失效返回 `409 Conflict` `UPSTREAM_ACCOUNT_REVOKED`） | [arch-model-gateway.md](../runtime/arch-model-gateway.md)「原生订阅账户」 |
| **G3 推理、额度路由与计费** | `native/chatgpt`（Codex 后端 Responses 改写、实时采集 `x-codex-*` 响应头与 `/wham/usage`）与 `native/copilot`（含 GHE 主机校验与 `/copilot_internal/user`）；对齐 `opengent7/magpie@36f6f507ae87` 引入 `smart` / `pace` / `pace_drain` / `free_expiring` 策略与 `use_first` / `no_stand_in` 开关；独立计费口径 `cost_status = 'subscription'`（跳过 USD 预算扣减，单独统计 `subscription_request_count`）；`RuntimeVerification` 按 D-144 结构性排除原生订阅账户 | [spec-usage-metering.md](../runtime/spec-usage-metering.md)、`server/internal/modelgateway/UPSTREAM.md` |
| **G4 Admin Web 与自动化测试** | 设备码 / PKCE 回调登录弹窗、条款确认、额度窗口进度展示、用量页「订阅内」分列，以及 Go 单测/集成测试与 Playwright mock E2E | `admin-web/src/features/model-gateway/` |

### 明确边界（不做）

- 不迁入依赖本机 `claude` CLI 与 MCP bridge 的本机 Claude 订阅（社区 JS 插件继续由 `magpieplugin/` + D-144 沙箱承载）。
- 不开放 ChatGPT 网页聊天、图片与文件等非推理端点（维持 `/m/` 端点白名单）。
- 不允许在未开启双层 D-129 开关或未勾选条款确认时创建/登录/路由原生订阅账户；具体上游供应商服务条款与合规责任由开启方租户承担。

## 二、待完成项：G5 真实账户端到端验收

> **阻塞前提**：需要可登录的真实 **ChatGPT 订阅账户**（Plus / Pro / Business / Enterprise）与 **GitHub Copilot 订阅账户**，并由账户持有人完成浏览器设备码/PKCE 授权。

### 验收清单

1. **双层开关与清库验证**
   - 平台与租户任一开关关闭时无法创建/登录/路由；开启后可正常创建并登录。
   - 关闭任一开关后验证同事务停用受影响连接、物理删除 `secrets.purpose='upstream_oauth'` 密文、取消等待中的登录会话并落审计。
2. **ChatGPT 订阅真实链路**
   - 设备码登录成功（若上游返回 `DEVICE_SIGNIN_UNAVAILABLE`，验收浏览器 PKCE 回调 URL 粘贴兜底）；强制 `tos_accepted: true` 写审计。
   - 经路由组由 Codex（Responses）与 Claude Code（Messages 跨协议转换）各完成真实流式回合，用量账本记为 `cost_status = 'subscription'` 且不扣减 USD 预算。
   - `/wham/usage` 与 `x-codex-*` 额度窗口正确回显并刷新；缩短刷新阈值验证提前刷新及单副本串行刷新；删除账户触发上游撤销。
3. **GitHub Copilot 订阅真实链路**
   - 设备码登录成功（如具备 GHE 测试环境，额外验证 `<org>.ghe.com` 主机校验与登录）。
   - 经路由组完成真实推理回合，额度窗口展示正常；删除账户驱逐短期会话缓存。
4. **隐私与日志核对**
   - 确认 Gateway 日志、控制面审计与数据库表（除 `secrets` 信封密文外）均不出现访问令牌、刷新令牌或用户提示词正文。
5. **归档收尾**
   - G5 全部验收通过后，在 PR 中更新本文件状态为 `已完成` 并移至 `docs/archive/plan-model-gateway-chatgpt.md`（同步更新 `docs/README.md` 索引与路径变更表）。
