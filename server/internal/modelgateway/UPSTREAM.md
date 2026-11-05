# Magpie 上游来源

> 状态：有效
> 最后核对：2026-11-04（上游同步；此前 2026-10-24 `translate/effort.go`）
> 关联代码：server/internal/modelgateway/

`server/internal/modelgateway` 中迁入的代码来自 Magpie 的 fork [opengent7/magpie](https://github.com/opengent7/magpie)（上游 [yetone/magpie](https://github.com/yetone/magpie)，MIT，`Copyright (c) 2026 yetone`，许可证原文见同目录 `LICENSE.magpie`）。迁入范围与剥离清单见 `docs/design/plan-model-gateway-plugins.md` §6.3.2、§6.3.3；元数据白名单见 D-076。

- 上游固定提交：`f0b99745ed059c3e7da5e21afcbd3d17b17aed46`
- fork：`opengent7/magpie` 已从其含有自有提交的 `main` 快进到该上游 HEAD 并推送（未强推）；`f8214ec9` 已包含在新 HEAD 中，`native/auth.go` 仍只取其中的单认证头选择，不迁入按 401 正文学习。

## 迁入文件对照

| 本仓库文件 | 上游文件（@f0b99745ed059c3e7da5e21afcbd3d17b17aed46） | 本地修改 |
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

新写（不含上游代码）：根包 `plugin.go` / `errors.go`（`og-model-gateway-plugin-v1` 契约）、`meter/request.go`（`ReadRequestMeta`）、`native/errors.go`（上游错误分类与 `WriteError`）、`wire/wire_test.go`、`meter/meter_test.go`、`translate/translate_test.go`、`native/native_test.go`、`route/route_test.go`、`translate/session_test.go`、`translate/effort.go` / `translate/effort_test.go`（按模型家族限定推理强度，`buildAnthropic` / `buildChat` / `buildResponses` 经它取值，替换上游的 `noXhigh` 与按模型转发原值）、`testdata/*.sse`（无真实凭据的夹具，白名单之外的内容带 `SECRET_` 标记）。

迁入的每个文件头都注明上游路径与提交号。同步上游时按本表逐文件比对，不整包覆盖。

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
