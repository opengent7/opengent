# Magpie 上游来源

> 状态：有效
> 最后核对：2026-10-21（阶段 1 首个 PR：契约、wire、meter）
> 关联代码：server/internal/modelgateway/

`server/internal/modelgateway` 中迁入的代码来自 [yetone/magpie](https://github.com/yetone/magpie)（MIT，`Copyright (c) 2026 yetone`，许可证原文见同目录 `LICENSE.magpie`）。迁入范围与剥离清单见 `docs/design/plan-model-gateway-plugins.md` §6.3.2、§6.3.3；元数据白名单见 D-076。

- 上游固定提交：`48e59c5b8908aac83ac9d3b52e40a6fabe272331`
- fork：`opengent7/magpie` 尚未建立（需要组织管理员）；建立后在此补记 fork SHA。

## 迁入文件对照

| 本仓库文件 | 上游文件（@48e59c5b8908） | 本地修改 |
| --- | --- | --- |
| `wire/protocol.go` | `internal/provider/provider.go` 的 `Protocol` 常量 | 只保留 `chat` / `responses` / `anthropic`（`gemini` 暂不开放）；新增 `ParseProtocol` 与 `Protocols` |
| `wire/sse.go` | `internal/gateway/sse.go` | 导出名称；`sseWriter` 的 `time.Now` 改为注入的 `pkg/clock`；写入错误显式忽略 |
| `wire/request_bounds.go` | `internal/gateway/request_bounds.go` | 从 `Server` 方法改为独立函数 `ReadRequestBody`，上限来自 `config.ModelGateway`；错误改为固定哨兵错误，不回显 `Content-Encoding` 取值与解码器错误 |
| `wire/request_bounds_test.go` | `internal/gateway/request_bounds_test.go` | 直接调用 `ReadRequestBody`；去掉只针对上游内存预算的两个用例（9 × 30 MiB、160 条并发流）与只适用于上游处理函数的协议列表 |
| `wire/error.go` | `internal/gateway/gateway.go` 的 `writeError` / `writeJSON` | 只写 OpenGent 的固定文案与 `errs.Code`；去掉 `tooLong` 改写、413 提示与 gemini 格式 |
| `meter/usage.go` | `internal/gateway/ir.go`（`Usage`、`add`）、`anthropic.go`（`aUsage`、`aCacheCreation`）、`chat.go`（`cUsage`）、`responses.go`（`rUsage`）、`upstream.go`（`upstreamStop`） | `Usage` 删掉 `Upstream`、`RequestID`、`ErrType`；`upstreamStop` 不读 Responses 的 `status` / `incomplete_details`；去掉各协议的编码方法（`chat()`、`responses()`、`anthropic()`） |
| `meter/sniff.go` | `internal/gateway/sniff.go` | 导出为 `Sniffer`（`Write` 满足 `io.Writer`）；删掉 `upstreamOf` 与 `provider.APIError` / `ErrorType`，错误事件只记失败标志；`error` 字段只判断是否存在；去掉 gemini 分支；超出上限的非流式正文释放已累积部分 |
| `meter/sniff_test.go` | `internal/gateway/sniff_test.go` | 改包名与协议常量；去掉 gemini 用例 |

新写（不含上游代码）：根包 `plugin.go` / `errors.go`（`og-model-gateway-plugin-v1` 契约）、`meter/request.go`（`ReadRequestMeta`）、`wire/wire_test.go`、`meter/meter_test.go`、`testdata/*.sse`（无真实凭据的夹具，白名单之外的内容带 `SECRET_` 标记）。

迁入的每个文件头都注明上游路径与提交号。同步上游时按本表逐文件比对，不整包覆盖。
