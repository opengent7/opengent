# Magpie 上游来源

> 状态：有效
> 最后核对：2026-12-28（上游对齐至 yetone/magpie 2fb19e9dd86b：Token 上限防溢出、$ref/深层 JSON 边界、工具参数循环检测、OpenResponses/Gemini/Chat/Anthropic 翻译修复、错误分类与路由韧性、ChatGPT Codex 协议与插件/预设同步）
> 关联代码：server/internal/modelgateway/

`server/internal/modelgateway` 中迁入的代码来自 Magpie 的 fork [opengent7/magpie](https://github.com/opengent7/magpie)（上游 [yetone/magpie](https://github.com/yetone/magpie)，MIT，`Copyright (c) 2026 yetone`，许可证原文见同目录 `LICENSE.magpie`）。迁入范围与剥离清单见 `docs/archive/plan-model-gateway-plugins.md` §6.3.2、§6.3.3；元数据白名单与迭代边界见 D-076、D-078、D-122、D-145。

- 上游固定提交：`2fb19e9dd86bf32e18699211c4e764a539a80f7e`
- fork：`opengent7/magpie` 上次同步基线为 `36f6f507ae87`，本次按文件核对并合入 `36f6f507ae87..2fb19e9dd86b`（2,790 个提交中的模型网关核心安全边界、协议翻译、错误分类、路由与预设改进）；`native/auth.go` 仍只取单认证头选择，不迁入运行时按 401 正文自动写回。

## 2026-12-28 上游同步（36f6f507ae87..2fb19e9dd86b）

- **安全边界、计量与循环检测**：
  - `meter/{usage,sniff}.go` 与 `gateway/modelgateway.go`：合入 `2fb19e9dd`（`Usage.Believed()` 将单次调用各项 Token 钳位在 `0..1e12`、`CacheWrite1h <= CacheWrite`、`WebSearchRequests <= 1e6`，防止恶意或异常上游负数/超大计数导致 int64 溢出或回退额度）、`77f9a1f0b`（Anthropic `message_delta` 显式携带 `input_tokens` 且总提示 Token > 0 时覆盖 `message_start` 估算值，同时在未重报 5m/1h 拆分时保留 `CacheWrite1h`）、`db5227c77`（`response.reasoning.delta` / `response.reasoning_summary.delta` 纳入首字内容时间）。
  - `loopguard/loopguard.go`：合入 `70e117e91` 与 `659834eb5`（流式工具参数非空白重复循环检测 `argRepeatRun`，按 Anthropic/Responses 边界重置并按 Chat `tool_calls[].index` 隔离，仍严守零文本留存隐私不变量）、`2bb6bf9ca`（`unitCycle.dataDistinct` 避免逐行变化的数字表格 HTML/JSX/XML 误报）、`db5227c77`（OpenResponses reasoning delta 接入）。
  - `translate/{schema,gemini}.go` 与 `pii/{mask,restore}.go`：合入 `0642255d6`（`$ref` 按 `(ref, depth)` 记忆化与工作预算上限，防止指数级 `$ref` DAG 放大）、`b698396bf`（Gemini schema 转换使用 `UseNumber()` 保留超过 `2^53-1` 的大整数并设递归深度/节点上限）、`d3f1c39e5`（PII 请求脱敏与响应回填递归深度上限保护）。
- **协议翻译与推理强度**：
  - `translate/{anthropic,effort}.go`：合入 `56be84950`（`effortInOutputConfig` 扩展至 `glm-5.4`、`minimax-m3.1-flash`、`minimax-m4`）与 `77f9a1f0b`。
  - `translate/chat.go`：合入 `919cc2897`（`<think>` 闭合扫描识别 ```` ``` ```` 与 `~~~` 围栏代码块及行内代码）与 `34c3f162d`（先发 `id`、后块补 `name` 的流式工具调用缓存后再发出）。
  - `translate/responses.go`：合入 `7a1c5d51c`（`input_image` 兼容对象形态 `image_url: {"url": ...}`）、`db5227c77`（OpenResponses `response.reasoning.delta` / `response.reasoning_summary.delta`）、`a7654a42b`（仅在 `response.completed` 的 `output` 中给出内容/工具调用时补发事件）。
  - `translate/{gemini,ir}.go`：合入 `8054f2e98`（无 ID `functionCall` 生成确定性序号 `call_g_N` 以稳定上游提示词缓存前缀）与 `3e59e1607`（透传合法 `serviceTier`：`standard`/`flex`/`priority`）。
- **原生上游、错误分类与订阅**：
  - `native/{errors,compat,native}.go` 与 `modelgateway/errors.go`：合入 `d582d073e`（OpenRouter 规范 `error_type` 映射，`content_policy_violation`/`refusal` 不冷却直接切换、`max_tokens_exceeded` 归为 400 不误冷）、`3fac6b4f6`（403 `account_inactive` 单账户 2 小时受限冷却）、`b92dbdc17`（Google 等 400 无效 API Key 归类为 `auth` 以切换下一把密钥）、`988870fc7`（Bedrock 数据留存审查 403 单模型无冷却切换）、`df5de6ae7`（中转 503 额度耗尽归类为限流耗尽）、`c3e0cc22a`（遵循上游 `X-Should-Retry: false`）、`85fdaa97a`（Anthropic 直通 `thinking.type=enabled` 缺失 `budget_tokens` 时按 `output_config.effort` 与 `max_tokens` 自动补齐）。
  - `native/chatgpt/{codex,oauth}.go`：合入 `6c3d34064`（HTTP 请求不再发送 `OpenAI-Beta: responses=experimental`；Codex 自身请求保留 `msg_`/`fc_`/`rs_` 条目 ID 且无 `encrypted_content` 的 reasoning 仍去 ID）、`ab870eb0d`（`x-codex-*` 响应头窗口分钟数与重置时间合法范围校验）、`4442991db`/`b95977742`（刷新接口 429/5xx 或无明确撤销码的 401 不再误判永久登出）。
- **路由与韧性**：
  - `route/{strategies,affinity,weighted,routing,fallback}.go`：合入 `1663d526a`（无 credits 兜底且额度耗尽的账户在所有策略下统一排到有余量账户之后且不继续粘连）、`cafa7ffa4`（`weighted` + `auto` 粘连在新轮次超出权重冗余 `weightSlack=20` 时让位给欠配兄弟成员）、支持 `NoRest` / `NoRetry` / `Restricted`（2h）冷却语义。
- **供应商插件宿主与预设**：
  - `magpieplugin/host.mjs` & `domain/magpie_provider_plugin.go`：合入 `5429cb446`（插件选项键允许大写字母 `[A-Za-z0-9_-]{1,40}`）、`f8074d4f5`（透传模型 `maxContext` -> `max_context`）、`0c95e8e04`（隔离 `unhandledRejection`/`uncaughtException` 防单插件异常拖垮宿主）、`5eb8ea24c`（单行 stderr 日志上限 16 KiB）、`9b494598f`（流式中止返回错误而非正常完成）。
  - `domain/model_gateway_presets.go`：同步 Volcengine Ark 套餐（新增 `doubao-seed-2.2-turbo`、`coze-2.2-turbo`、`kimi-k3.2-flash`、`deepseek-v4.1-flash-1214`，移除 `kimi-k3`）、Bailian Token Plan `ResponsesBaseURL`（`#9203`）、Bedrock（`claude-opus-5-6` / `sonnet-5-6` / `haiku-5-5` / `gpt-6.3-astra` / `gpt-6.2-sol`）、Vertex（`gemini-helium` / `claude-opus-5-6` / `sonnet-5-6`）、ModelScope Global 区域（`api-inference.modelscope.ai/v1`），新增 `perplexity`（Orchestrator API）与 `packyapi` 预设。
- `native.Plugin` 版本升级至 `1.0.0-magpie.2fb19e9dd86b`，同步更新 `catalog/compatibility/opengent.json` 与 `catalog/digests_gen.go`。

## 2026-12-13 原生订阅与内核/预设对齐（588ad98b8aa4..36f6f507ae87，D-145）

- **原生订阅引擎（纯 HTTP，零本机 CLI 子进程）**：
  - `native/chatgpt/{oauth.go,codex.go}`：迁入自 `codex_device_signin.go`、`codex_request.go`、`codex_limits.go`、`codex_expired.go`、`chatgpt_api.go`、`account.go`。包含设备码登录与浏览器 PKCE 回调 URL 兜底、`context.WithoutCancel` 防丢失轮换刷新令牌、同源 OIDC 发现撤销、Codex 请求头与 `X-Codex-Routing-Hint`、完整请求体改写（含 `BoundCallID`、GPT-6.2+ `InstructionsAfterInput`、`declareSearch`、`CodexToolName`、`strict` schema 修正）、`/wham/usage` 与实时 `x-codex-*` 响应头额度解析、`/codex/models` 发现。多副本令牌刷新改用 PostgreSQL advisory lock 串行化，不写本机文件。
  - `native/copilot/{oauth.go,copilot.go}`：迁入自 `copilot_ghe.go` 与 `copilot` 相关逻辑。支持 `github.com` 与严格域名校验的 `<org>.ghe.com`（SSRF 防护）设备码登录、短期会话令牌有界缓存与 `singleflight` 去重、ToS 403 冷却、`/copilot_internal/user` 额度窗口、`X-Initiator` / `Copilot-Vision-Request` 头、Chat SSE 补填缺失 `"object":"chat.completion.chunk"`（`8229ebf`）、402 额度耗尽归类。
  - 不迁入 Magpie 的本机 `claude` 订阅（需拉起本机 `claude` CLI + MCP bridge），社区 JS 插件继续由 `magpieplugin/` + D-144 沙箱承载。
- **路由与预设对齐**：
  - `domain/model_gateway_presets.go`：对齐 Magpie 最新预设（新增 `chatgpt` / `copilot` 原生订阅分类、`fireworks`、`zenmux`、`minimax` 区域、更新 `dashscope`/`volcengine`/`siliconflow`/`openrouter`/`deepseek`/`moonshot` 等推荐模型与端点）。
  - `route/{route,group,routing,strategies}.go`：新增 `smart`、`pace`、`pace_drain`、`free_expiring` 策略与连接级 `use_first` / `no_stand_in` 调度标志，并接入 `SubscriptionQuotaSnapshot` 滚动窗口评分与 `RestUntil` 即时冷却。
- **内核修复对齐**：`wire/sse.go`（`ScanSSELine` 超长行缓冲）、`meter/{sniff,usage}.go`（Responses/Chat 用量与流终止边界）、`loopguard/loopguard.go`、`pii/restore.go`、`translate/{chat,anthropic}.go` 与 `native/errors.go`。
- `native.Plugin` 版本升级至 `1.0.0-magpie.36f6f507ae87`，`Manifest().CredentialPurposes` 新增 `upstream_oauth`，同步更新 `catalog/compatibility/opengent.json` 与 `catalog/digests_gen.go`。

## 迁入文件对照

| 本仓库文件 | 上游文件（@588ad98b8aa48abc55f40be551b080d777732a10） | 本地修改 |
| --- | --- | --- |
| `wire/protocol.go` | `internal/provider/provider.go` 的 `Protocol` 常量 | 只保留 `chat` / `responses` / `anthropic`（`gemini` 暂不开放）；新增 `ParseProtocol` 与 `Protocols` |
| `wire/sse.go` | `internal/gateway/sse.go` | 导出名称；`sseWriter` 的 `time.Now` 改为注入的 `pkg/clock`；写入错误显式忽略 |
| `wire/request_bounds.go` | `internal/gateway/request_bounds.go` | 从 `Server` 方法改为独立函数 `ReadRequestBody`，上限来自 `config.ModelGateway`；错误改为固定哨兵错误，不回显 `Content-Encoding` 取值与解码器错误 |
| `wire/request_bounds_test.go` | `internal/gateway/request_bounds_test.go` | 直接调用 `ReadRequestBody`；去掉只针对上游内存预算的两个用例（9 × 30 MiB、160 条并发流）与只适用于上游处理函数的协议列表 |
| `wire/error.go` | `internal/gateway/gateway.go` 的 `writeError` / `writeJSON` | 只写 OpenGent 的固定文案与 `errs.Code`；去掉 `tooLong` 改写、413 提示与 gemini 格式 |
| `meter/usage.go` | `internal/gateway/ir.go`（`Usage`、`add`）、`anthropic.go`（`aUsage`、`aCacheCreation`）、`chat.go`（`cUsage`）、`responses.go`（`rUsage`）、`upstream.go`（`upstreamStop`） | `Usage` 删掉 `Upstream`、`RequestID`、`ErrType`；`upstreamStop` 不读 Responses 的 `status` / `incomplete_details`；去掉各协议的编码方法（`chat()`、`responses()`、`anthropic()`） |
| `meter/sniff.go` | `internal/gateway/sniff.go` | 导出为 `Sniffer`（`Write` 满足 `io.Writer`）；删掉 `upstreamOf` 与 `provider.APIError` / `ErrorType`，错误事件只记失败标志；`error` 字段只判断是否存在；去掉 gemini 分支；超出上限的非流式正文释放已累积部分 |
| `meter/sniff_test.go` | `internal/gateway/sniff_test.go` | 改包名与协议常量；去掉 gemini 用例 |
| `translate/ir.go` | `internal/gateway/ir.go`、`format.go` | 中间表示只保留 Text / Image / File / ToolCall / ToolResult / Thinking；去掉 Gemini、网页搜索、图片输出、密封推理、safeguards、Grok、续写与客户端仿冒字段；`Usage` 只有 Token 计数（账本用量仍只来自 `meter`）；`KError` 不带上游文本与错误码；`decodeJSON` 换回 `encoding/json`；`Format` 去掉按上游错误学习 |
| `translate/anthropic.go` | `internal/gateway/anthropic.go` | 只留 `parseAnthropic` / `buildAnthropic` / 解码器 / 编码器 / `renderAnthropic` / 工具调用 ID 编码；去掉直通正文改写、`redacted_thinking`、网页搜索、safeguards、fast 模式；解析错误为哨兵错误；流内错误写固定文案 |
| `translate/chat.go` | `internal/gateway/chat.go`、`chattidy.go`（`partsText`、`noReasoning`） | 去掉 Gemini / MiniMax / Cursor / OpenRouter / Command Code 分支与 prefill；编码器时间改为注入的 `pkg/clock`；`reasoning_effort: none` 与工具 `strict` 照客户端转发；其余同上 |
| `translate/responses.go` | `internal/gateway/responses.go`、`codex_backend.go`（`openaiItemPrefix`） | 保留 Codex 的命名空间 / custom / tool_search 工具映射与 `allowed_tools`；去掉 additional_tools、encrypted_content、无 call_id 通知、网页搜索、按主机的 service_tier、DeepSeek 推理回放 |
| `translate/schema.go` | `internal/provider/grok.go`（`ObjectRoot` 等、`FlatName`）、`anthropic.go`（`objectSchema`、`newID`） | `newID` 改为 `crypto/rand`（不保留包级计数器与时钟） |
| `translate/translate.go` | 新写；驱动参考 `continuation.go` 的 `streamTranslated` 与 `gateway.go` 的非流式翻译 | 上游一律流式；`Stream` / `Collect`；只迁"流在最后一个事件之前结束"的判断（`upstreamEnds` / `errEndedShort`），不迁续写、空回复重试、循环检测与文本工具调用 |
| `translate/upstream_test.go` | `translate_stream_test.go`、`chat_tool_pairing_test.go`、`split_calls_test.go`、`anthropic_schema_test.go`、`stop_context_test.go`、`tool_strict_test.go`、`anthropic_ids_test.go`、`thinking_block_test.go`、`responses_allowed_tools_test.go` | 合并、改包名；去掉 Cursor / Devin / Code Assist 与网页搜索用例 |
| `native/native.go` | `internal/gateway/gateway.go` 的 `passthrough` / `forwardOnce` / `forward`（同协议部分） | 重写：只设认证头、透传 `anthropic-version` / `anthropic-beta`、改写 `model`、流式复制并交给 `meter`；不转发客户端其他请求头；上游错误正文只在内存中按 `error.type` / `code` 分类，不回显 |
| `native/auth.go` | `internal/provider/test.go` 的 `AuthHeaders`@`f8214ec9` | 只发一个认证头（管理员选择）；去掉 `RetryOneAuth` / `LearnAuthHeader`（按 401 正文学习并写回 `providers.json`）与 Vertex / Bedrock / Gemini / 订阅分支 |
| `route/route.go` | 新写（包级说明汇总各上游文件） | `Registry` / `State`：上游的包级 `routed` / `wrr` / `sunk` / `sticks` / `restingUntil` 与 `Server.lanes` / `rpms` 改为按租户隔离、由 Host 注入的状态 |
| `route/routing.go` | `internal/gateway/routing.go`（`restAfter` / `rateRest` / `served` / `clearRest`、Ordered 与 Weighted 分支）、`fallback.go`（`restLast` / `restOf` / `fallbackCooldown`） | 冷却只按插件错误类别与 `Retry-After`，去掉读错误正文的正则、订阅窗口与验证链接；凭据被拒冷却 30 分钟；较短的新失败不缩短已有冷却；只保留 order 与 weighted |
| `route/weighted.go` | `internal/gateway/weighted.go` | 轮转按路由组版本；权重取成员 weight |
| `route/sink.go` | `internal/gateway/sink.go` | 沉底限定在同一成员的账户之间；只在 order 中生效 |
| `route/concurrency.go` | `internal/gateway/concurrency.go`（`lanes` / `take` / `free` / `laneMate`）、`internal/provider/concurrency.go`（上限常量） | 上限由 Host 注入；去掉本机 `/concurrency` 接口、按插件读取的上限与带账户名称的文案 |
| `route/rpm.go` | `internal/gateway/rpm.go` | 时钟注入；去掉 `rpmTicket` / `rpmTransport` 与包级可调变量；错误不带账户 |
| `route/fallback.go` | `internal/gateway/fallback.go` 的首字节之前切换与 `laneMate` 让位 | 重写为 `Dispatch`：尝试上限由 Host 给出，切换只看错误类别与是否已写出字节；去掉 fallback 模型、区域 / 形状回退与改写重发 |
| `route/affinity.go` | `internal/gateway/affinity.go`（`affine`）、`gateway.go`（`sessionHeaders`） | 只在内存中、带过期时间与数量上限，键是 SHA-256 摘要；去掉 `affinity.json`、按轮次 / 缓存命中的保持模式与 `leastHeld` |
| `route/group.go` | `internal/provider/group.go` 的成员展开 | 成员来自已发布版本，账户来自 `model_gateway_accounts`；不迁 `groupmatch.go` / `grouprule.go` |
| `translate/session.go` | `internal/gateway/gateway.go` 的 `conversationID` | 只返回第一条用户消息的 SHA-256 摘要；解析失败返回空串，不对整个正文求哈希；去掉 Gemini |
| `native/compat.go` | `internal/gateway/gateway.go` 的 `withFields` | 只做 §6.3.2 列出的 `model` 改写；新写 Chat 流式补 `stream_options.include_usage` |
| `loopguard/loopguard.go` | `internal/gateway/loop_guard.go` | 重写（D-122）：默认关闭、按租户开关 `model_gateway_loop_guard` 启用；去掉 `unitCount.text` 与 `loopTrip.units`，仅保留滑动窗口内 64 位 FNV-1a 哈希与整数计数，返回布尔值，不保存、不回显任何回复文本；run-on 周期检测改为 O(n) KMP 前缀函数 |

新写（不含上游代码）：根包 `plugin.go` / `errors.go`（`og-model-gateway-plugin-v1` 契约）、`meter/request.go`（`ReadRequestMeta`）、`native/errors.go`（上游错误分类与 `WriteError`）、`wire/wire_test.go`、`meter/meter_test.go`、`translate/translate_test.go`、`native/native_test.go`、`route/route_test.go`、`translate/session_test.go`、`translate/effort.go` / `translate/effort_test.go`（按模型家族限定推理强度，`buildAnthropic` / `buildChat` / `buildResponses` 经它取值，替换上游的 `noXhigh` 与按模型转发原值）、`testdata/*.sse`（无真实凭据的夹具，白名单之外的内容带 `SECRET_` 标记）。

迁入的每个文件头都注明上游路径与提交号。同步上游时按本表逐文件比对，不整包覆盖。

## 2026-12-04 Phase 3 能力落地（D-122）

- **跨协议流中断有界续写（`model_gateway_stream_continuation`，默认关闭）**：在 `translate/continuation.go` 与 `native/native.go` 实现，仅限跨协议 `translate` 流式路径、同一上游账户、模型能力表支持前缀续写（如 Claude 3.x–4.5、DeepSeek、Qwen、Kimi/Moonshot、GLM、MiniMax，排除 `api.openai.com` 与无 prefill 模型）、未出现工具调用、输入 Token 不超过 128k 且最多续写 2 次；自动去重续接边界重复词，并将所有轮次 Token 汇总入账（`meter.Usage.Accumulate`）。
- **纯内存规则 PII 脱敏回填（`model_gateway_pii_masking`，默认关闭）**：全新实现 `server/internal/modelgateway/pii/`（不迁入上游 ONNX/外部模型与落盘缓存）：仅用确定性规则与校验和（邮箱、中国大陆手机号、ISO 7064 校验的 18 位身份证、美国 SSN、Luhn 校验银行卡、常见 API 密钥）；按 Host 注入的租户隔离有界内存随机密钥 HMAC 生成稳定占位符（保持缓存前缀），跳过历史 `thinking`/`reasoning` 块，流式 SSE 与非流式 JSON 无损回填，不记录脱敏计数；与 D-085 有状态 continuation 互斥。
- **规则意图路由与自有原生连接决策模型（`model_gateway_content_routing`，默认关闭）**：新增 `server/internal/modelgateway/contentroute/` 与路由组可选 `content_routing` 策略（迁移 `20261204160000_model_gateway_phase3.sql`，随发布版本快照不可变保存）。支持按工具/图片/消息字符长度/关键词选择成员与推理强度，以及可选决策模型（强制校验本租户项目授权的原生连接，排除外部后端；决策调用独立写入账本、超限/异常自动回退、不持久化回合判定）；与 D-085 有状态 continuation 互斥；同步补充 `docs/design/prd-opengent.md` §13.2 数据处理方说明。

## 2026-12-04 Phase 2 能力落地（D-122）

- **首字节前空回复重试**：在推理端点（`v1/messages`、`v1/chat/completions`、`v1/responses`，排除 `count_tokens` 等非推理路径）识别 HTTP 200 空非流式 JSON 回复、零字节/裸 `[DONE]`/裸 `message_stop`/首块空 `finish_reason` SSE 回复以及非流式跨协议翻译后无文本无工具调用的空回复，以 `Wrote: false` + 可切换错误 `upstream_http` 返回给 `route.Dispatch` 切换候选。
- **回复死循环检测（`loop_guard`）**：改形重写自上游 `loop_guard.go`，默认关闭（租户安全策略 `model_gateway_loop_guard`）；仅在内存中保留哈希计数，不保留任何回复片段。触发时立即取消上游请求、向客户端写固定错误事件，保留截断前已消耗 Token 的部分计量（`usage_status = partial`），请求与尝试错误分类记为 `loop_detected`（新增迁移与 Admin Web 展示/开关），并附代码/表格/日志零误报回归测试与 `FuzzLoopGuard`。
- **D-076 新白名单元数据入账**：自有内核在未声明自定义 `TraceHeader` 或缺失时自动采集上游响应头 `request-id` / `x-request-id`（经 `CleanTraceID` 清理入 `llm_attempts.backend_trace_id`）；`meter.Usage` 采集 `usage.server_tool_use.web_search_requests` 并进入 `llm_usage_events`、`llm_attempt_usage_events`、`llm_usage_hourly` 与用量查询 API。

## 2026-12-04 Phase 1 同步评估（f0b99745ed05..588ad98b8aa4）

- 上游核对基线从 `f0b99745ed05` 推进到 `588ad98b8aa48abc55f40be551b080d777732a10`（区间 4,347 个提交）；决策边界按 D-122 执行（网关不注入/不代执行工具、不落盘明文）。
- 保留既有产品决定：`22512cde`（未知失败不冷却）与 `244a21d4`（fenced JSON 去围栏）继续不合入；`rest_probe`（后台多副本独立探测）与运行时 `LearnAuthHeader` 自动写回不合入。
- 本轮新增核心能力（D-078 / D-122，全部只在单次请求内存中分类，不记录、不保存、不回显上游错误文本）：
  1. **首字节前伪 200 错误判定**（改形合入 `538026e62` / `e68327b2` / `8c733bb36`）：非流式 200 JSON 错误体与流式 200 首个 SSE 错误事件（含无 `data:` 前缀的裸 JSON 错误行）在向客户端写出任何字节之前识别为固定 `ErrorClass`（含内嵌状态码），返回 `Wrote: false` 供 `route.Dispatch` 切换候选；遇到 `:` 保活注释立即透传，避免长排队时触发客户端空闲超时。
  2. **按错误正文模式归类与单模型作用域冷却**（改形合入 `f3551387` / `25c36e862` / `4b283e4f2` / `82127a850` / `36b76f775`）：在 `native/errors.go` 内存中以固定模式归类（认证受限、限流/智谱 1308/1310、单模型过载/无可用渠道），`clear(body)` 立即擦除；`route.State` 新增 `account × model` 细粒度冷却与按租户容量上限 `Options.MaxRests`（默认 4096，先清过期再按最早截止淘汰）。
  3. **单请求自适应 thinking 兼容重试**（改形合入 `be55c4542`）：Anthropic 上游 400 拒绝 `thinking.type=enabled` 且要求 adaptive 时，在本次请求内存中改写为 `{"type":"adaptive","display":"summarized"}` 并按预算映射 `output_config.effort` 重试一次，不保留跨请求学习状态。

| 本地文件 | 上游对照文件 | 提交数 | 已核对到 | 2026-12-04 同步评估 |
| --- | --- | ---: | --- | --- |
| `translate/ir.go` | `internal/gateway/ir.go` + `format.go` | 33 / 3 | `588ad98b8aa4` | 合入 `df26923a1`（`promptCount` 避免多 chunk 重复计缓存）。未合入：Claude bridge、OpenCode/Gemini 专用分支、advisor、规则引擎与音频/视频扩展。 |
| `translate/anthropic.go` | `internal/gateway/anthropic.go` | 31 | `588ad98b8aa4` | 合入 `91e814672`（`blocksCallsLast` 修复工具调用后文字块导致 DeepSeek 400）、`fee33668d` / `7a9c40413`（PDF `document` 与 `text` source 转换）。未合入：plugin/advisor/deferred-tools/Gemini 分支。 |
| `translate/chat.go` | `internal/gateway/chat.go` + `chattidy.go` | 32 / 11 | `588ad98b8aa4` | 合入 `4164d7ba7`（官方 Moonshot/Kimi 主机工具轮次推理回放）、`91dfeb071`（后置 system 留在原轮次保持缓存前缀）、`d74754970`（工具调用间 system 后移）、`e1d4dca96`（`<thinking>` 块）、`2aea68921`（`reasoning_text`）、`7eae1c653`（重复 call id/name 跨 index 续接）、`df26923a1` / `cbc9dd7f0` / `ab60a229c`（用量）。未合入：Gemini/Devin/OpenCode 专用分支。 |
| `translate/responses.go` | `internal/gateway/responses.go` | 17 | `588ad98b8aa4` | 合入 `9698622e0`（`joinResponsesToolRuns` 把工具序列中间项后移）、`a0ff869ba`（`searchCallArgs` 归一化 `8.0 -> 8`）、`fee33668d` / `7a9c40413`（PDF `input_file` 转换）。未合入：Codex 私有指令改写、Ultrafast、视频/音频与插件分支。 |
| `translate/schema.go` | `internal/provider/grok.go` | 2 | `588ad98b8aa4` | 仅 Copilot Gemini / 惰性正则，无需合入。 |
| `meter/usage.go`、`meter/sniff.go` | `ir.go`、`chat.go`、`sniff.go`、`upstream.go` | 33 / 32 / 4 / 4 | `588ad98b8aa4` | 合入 `df26923a1`（`promptCount`）、`cbc9dd7f0`（`num_cached_tokens`）、`ab60a229c`（顶层 `reasoning_tokens`）、`8c733bb36`（流内裸 JSON 错误行）；修复 `passthrough` 在 `StreamFailed` 时误置 `Complete=true`。 |
| `wire/sse.go` | `internal/gateway/sse.go` | 2 | `588ad98b8aa4` | 合入 `8c733bb36`（`ReadSSEAlive` 识别无 `data:` 前缀的裸 JSON 错误行，支持多行且受 1 MiB 上限约束）。 |
| `wire/request_bounds.go` | `internal/gateway/request_bounds.go` + `body_text.go` | 5 | `588ad98b8aa4` | 合入 `0791c91c5`（JSON 请求体中的非法 UTF-8 与孤立 UTF-16 代理项替换为 `U+FFFD`，合法正文零拷贝）。未合入 Codex WS / RFC 9842 增量。 |
| `native/native.go`、`native/errors.go` | `internal/gateway/gateway.go`、`anthropic.go`、`upstream.go` | — | `588ad98b8aa4` | 改形合入伪 200 判定（JSON + 首事件 SSE）、错误正文模式分类与单模型标记、单请求 adaptive thinking 重试（`be55c4542`）；新增 `FuzzClassifyErrorAndPseudo200` 与 `FuzzPeekSSEFirstEvent` 模糊测试（D-105）。 |
| `route/route.go`、`routing.go`、`fallback.go`、`affinity.go`、`concurrency.go`、`weighted.go`、`sink.go`、`rpm.go` | 对应 gateway 路由文件 | 83 / 92 / 29 / 4 / 0 / 0 / 0 | `588ad98b8aa4` | 改形合入单模型作用域冷却（`tenant + account + model`）与按租户冷却上限 `MaxRests`；其余上游提交多涉及订阅窗口、本地插件、Gemini、决策路由（P2）与 `rest_probe`（否决），按 D-122 剥离。 |

## 2026-11-04 同步评估

- fork `main` 从 `19527ca8dd8a` 快进到 `f0b99745ed05`（完整 SHA 见上），保留 fork 相对固定基线的自有提交；HTTPS 推送因 OAuth 缺少 `workflow` scope 被拒，改用已配置的 GitHub SSH 身份成功推送。
- 合入 `18387b93` 的路由修复：同一账户已有较长冷却时，后续较短失败沿用原截止时间，避免凭据过早重新尝试；按租户状态保留，并加入回归测试。该改动不读取上游错误正文，符合 D-076。
- 评估后未合入：`22512cde` 的“未知失败不冷却”需要新增可配置的 rest-cap 语义，当前 OpenGent 只有固定错误类别与 Host 注入预算；产品负责人 2026-11-04 确认保持固定冷却、暂不开放（原待确认第 390 项）；`244a21d4` 的结构化输出 fenced JSON 去围栏需要在流式输出前暂存首段文本并扩大 `Format` 状态，产品负责人 2026-11-05 确认暂不纳入，三种协议保持结构化输出字段透传（原待确认第 391 项）；`e68327b2` 的 200 状态错误正文识别、`f3551387` 的 overload 文本识别、`82b45888` 的正文展示均违反“不记录 / 不保存 / 不回显上游错误文本”；`88ecae17` 的账户权重依赖上游账户配置，OpenGent 权重来自已发布成员；`62ffc401` 的跨候选让位改动超出当前 Host 的并发契约；请求体 512 MiB、SSE handover、Gemini / 专用客户端与本机配置变化不在迁入范围。

## 2026-11-04 逐文件提交核对（48e59c5b8908..f0b99745ed05）

下表的“提交数”是对上游文件运行 `git log --oneline 48e59c5b8908aac83ac9d3b52e40a6fabe272331..f0b99745ed059c3e7da5e21afcbd3d17b17aed46 -- <文件>` 的完整结果；“已核对到”表示该文件已逐提交查看到的提交，不表示把该文件整包覆盖。纯重构未逐项列出。除 `native/auth.go` 明确只核对其来源提交 `f8214ec9` 外，表中迁入源均已核对到 `f0b99745ed05`。

| 本地文件 | 上游对照文件 | 提交数 | 已核对到 | 2026-11-04 同步评估 |
| --- | --- | ---: | --- | --- |
| `translate/ir.go` | `internal/gateway/ir.go` + `format.go` | 47 | `f0b99745ed05` | 合入：`8d7439a1` 的 Responses system 折叠、`39e8ced8` 标记转换、`dd279e93` 工具参数拼接、`f6ed2c99` 推理强度映射；流式构建与 usage/stop 映射已有本地实现。未合入：`3ec45e71` 错误正文驱动的 schema 重试（违反 D-076）；`244a21d4` fenced JSON 需新增结构化输出缓冲与产品范围决定（见待确认项）。 |
| `translate/anthropic.go` | `internal/gateway/anthropic.go` | 36 | `f0b99745ed05` | 合入：`e21b1dbc` 中断/重复/孤立 tool_result 配对，本地补 `anthropic_tool_pairing_test.go`；`8eb7f556`、`0b99b8fb` 的逐消息内存构建已在本地。未合入：`320af985`、`4ed379f1` 依赖上游错误正文；`79c8667c` encrypted thinking、网页搜索与供应商专用分支按剥离清单排除。 |
| `translate/chat.go` | `internal/gateway/chat.go` | 31 | `f0b99745ed05` | 合入/已存在：`43001be8` 工具调用配对、`865df247` 按 index 拼接流式工具调用、`fc16214d`/`d4a1b9ba` thinking 标记解析、`cae785a3` 的 OpenAI 专用参数仅保留兼容部分；已有 upstream tests 覆盖。未合入：Gemini/MiniMax/Cursor/DeepSeek 专用分支及正文错误学习。 |
| `translate/chat.go`（tidy） | `internal/gateway/chattidy.go` | 13 | `f0b99745ed05` | 合入/已存在：`43001be8`、`d0c587ae`、`a69cd070` 的工具调用清理；未合入 `f2400f67` 等供应商专用 reasoning_details 与 Gemini 无 index 分支。 |
| `translate/responses.go` | `internal/gateway/responses.go` | 36 | `f0b99745ed05` | 合入：`fa427216` 按 `item_id`/`output_index` 缓存并配对批量 function call，本地补批量调用测试；`2a63414a` 保存 open tool call，避免隐藏 thinking 后丢失 call id，本地补编码器测试；已有 `f348025c` 中断结果与 stop/usage 映射。未合入：`320af985` 错误正文重试、网页搜索/加密正文/供应商专用分支。 |
| `translate/schema.go` | `internal/provider/grok.go` | 5 | `f0b99745ed05` | 仅保留通用 object schema 与安全随机 ID；`ca183561`/Grok 专用 `allowed_tools`、订阅登录与模型内置分支不迁入。 |
| `translate/upstream_test.go` | gateway translation tests | — | `f0b99745ed05` | 保留 Chat/Responses/Anthropic 的工具配对、流式事件、schema、thinking、stop 与 allowed-tools 测试；去掉 Cursor/Devin/Code Assist/网页搜索。新增批量 Responses 与隐藏 thinking 回归。 |
| `meter/usage.go` | `internal/gateway/ir.go`、`anthropic.go`、`chat.go`、`responses.go`、`upstream.go` | 45 / 36 / 31 / 36 / 3 | `f0b99745ed05` | 仅保留 D-076 的 token、response id/model、stop/finish 字段；`RequestID`、`ErrType`、上游状态正文与协议编码 helper 不迁入。 |
| `meter/sniff.go` / `sniff_test.go` | `internal/gateway/sniff.go` / tests | 4 | `f0b99745ed05` | usage 提取、stream 终止与错误标志已保留；`e68327b2` 200 错误正文、`a6f908ba` Gemini finish_reason、`30869e35` service tier、`5787d758` web search 均不合入。 |
| `wire/protocol.go` | `internal/provider/provider.go`（Protocol） | 87（源文件） | `f0b99745ed05` | 只核对并保留三种开放协议；Gemini/provider UI、订阅及本机配置提交不迁入。 |
| `wire/sse.go` | `internal/gateway/sse.go` | 1 | `f0b99745ed05` | `68ab4c06` 是 handover HTTP 生命周期，不属于模型网关 SSE 契约，未合入；本地 clock 注入保持。 |
| `wire/request_bounds.go` / tests | `internal/gateway/request_bounds.go` / tests | 6 | `f0b99745ed05` | 保留配置上限、固定错误与 zstd/读取兼容；`1a446703` 的 512 MiB 与正文提示、`0c17aac2` 的机器内存全局预算不合入，避免绕过 Host 配置及泄露错误文本。 |
| `wire/error.go` | `internal/gateway/gateway.go` writeError/writeJSON | 393（源文件） | `f0b99745ed05` | 仅固定 OpenGent 错误码/文案；上游 HTTP 错误正文、Gemini 格式、tooLong 正文不合入。 |
| `native/native.go` | `internal/gateway/gateway.go` passthrough/forward | 393（源文件） | `f0b99745ed05` | 同协议认证头、model 改写、流式 meter 与固定错误分类保持；上游错误正文仅在内存中按类型分类，不回显。 |
| `native/auth.go` | `internal/provider/test.go` AuthHeaders | 1（`f8214ec9`） | `f8214ec9` | 只保留管理员选择的单认证头；`LearnAuthHeader`、RetryOneAuth、Vertex/Bedrock/Gemini/订阅分支剥离。 |
| `native/compat.go` | `internal/gateway/gateway.go` withFields | 393（源文件） | `f0b99745ed05` | 仅保留 model 改写与 Chat stream usage 兼容；主机/账户专用头与本机配置不迁入。 |
| `route/route.go`、`routing.go`、`fallback.go`、`affinity.go` | `internal/gateway/routing.go`、`fallback.go`、`affinity.go`、`gateway.go` | 78 / 90 / 32 | `f0b99745ed05` | 保留错误类别、Retry-After、首字节切换、哈希会话粘连与较长 cooldown（`18387b93`）；正文正则、验证链接、订阅窗口、模型/区域回退不合入。 |
| `route/group.go` | `internal/provider/group.go` | 43 | `f0b99745ed05` | 成员仍来自已发布版本与 `model_gateway_accounts`；`7e3cfa34`/`61b536d7` 的上游全局缓存、`85e37162` held accounts、`4f2d5fc7` 价格排序、`9162277b` 账户消耗策略、`df937659` provider reasoning levels 等依赖本机 provider/group 配置，未合入。 |
| `route/weighted.go`、`sink.go`、`concurrency.go`、`rpm.go` | 对应 gateway weighted/sink/concurrency/rpm | 4 / 3 / 7 / 4 | `f0b99745ed05` | 路由组版本轮转、成员权重、同成员沉底、Host 注入上限及时钟已覆盖；本机 `/concurrency`、rpmTransport、账户名称文案与订阅策略不合入。 |
| 新写的 `meter/request.go`、`native/errors.go`、各包契约/集成测试 | — | — | — | 无上游文件可核对；仅按 D-076、固定错误文案、租户 Host 接口与本地测试契约维护。 |

本轮实际代码合入的上游兼容修复为 `e21b1dbc`、`fa427216`、`2a63414a`，均有本地回归测试；`18387b93` 的路由冷却修复来自上一轮并继续保留。其余上游变化按上表分类为已有实现、剥离能力、违反 D-076，或依赖 Magpie 本机 provider 配置，未作整包覆盖。
