# OpenGent Go SDK

OpenGent 平台 API 的 Go 客户端（AGENTS.md §7），模块 `github.com/opengent7/opengent/sdk/go`，Go 1.26.9+（默认工具链 1.27.2）。最低版本随依赖安全修复提高，旧版 Go 调用方需要升级工具链。

- 生成层 `gen/` 来自 `server/api/openapi.yaml`（oapi-codegen 客户端模式），不要手改。
- `resources.gen.go`、`errorcodes.gen.go` 由 `server/internal/tools/gensdk` 生成。
- 其余文件是封装层：认证与令牌刷新、租户头、重试与幂等、错误类型、分页、等待操作完成、事件流重连。

下面是用法概览；完整、可编译的示例在 [`example_test.go`](example_test.go)（pkg.go.dev 上显示为 `New`、`Client.Login`、`Client.WaitForOperation`、`Paginate`、`APIError`、`Client.StreamEvents` 的 Example），`go vet` 与 `go test` 会检查它们与 API 一致。

```go
import (
	opengent "github.com/opengent7/opengent/sdk/go"
	"github.com/opengent7/opengent/sdk/go/gen"
)

// 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY（服务账号 Key 或个人 API Token）、OPENGENT_TENANT。
c, err := opengent.New(opengent.Options{})

out, err := c.Instances.Create(ctx, gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_…", OwnerId: &ownerID})
op, err := c.WaitForOperation(ctx, out.Operation.Id, opengent.WaitOptions{})

for inst, err := range opengent.Paginate(ctx, func(ctx context.Context, token *string) ([]gen.Instance, *string, error) {
	page, err := c.Instances.List(ctx, &gen.ListInstancesParams{PageToken: token})
	if err != nil {
		return nil, nil, err
	}
	return page.Items, page.NextPageToken, nil
}) {
	// …
}

var apiErr *opengent.APIError
if errors.As(err, &apiErr) && apiErr.Code == opengent.CodeQuotaExceeded {
	// apiErr.Details["limit"]
}

for e, err := range c.StreamEvents(ctx, opengent.StreamOptions{}) {
	if e.Type == "resync" { /* 重新拉取实例列表；若展示实例告警则分页重载事件历史，遇 403/404 清空缓存告警 */ }
}
```

## 约定

- **命名：** 资源命名空间取 OpenAPI 的 tag（`Instances`、`AuditLogs`…），方法名取 operationId 去掉资源名词（`createInstance` → `Instances.Create`），规则与 TypeScript SDK 相同。方法返回成功响应体，非 2xx 返回 `*APIError`。
- **参数：** 只含租户头与 `Idempotency-Key` 的参数结构不出现在方法签名中，由客户端统一注入。已有接口首次新增查询参数或其余请求头后，生成方法会增加 `params *gen.XxxParams` 形参（传 `nil` 使用服务端默认值；例如从 `v0.1.7` 升至 `v0.1.12`+ 时，`c.Projects.ListMembers(ctx, project)` 需改为 `c.Projects.ListMembers(ctx, project, nil)`，或配合 `opengent.Paginate` 按 `NextPageToken` 分页遍历）。
- **认证：** `Options.APIKey` 或 `OPENGENT_API_KEY` 作为 Bearer 发送，不刷新。用户登录（`Login` 或 `AccessToken` + `RefreshToken`）时，401 会刷新一次后重试。并发 401 共享一次刷新，每个调用可独立取消等待；所有等待者取消后刷新也会取消。刷新不占用状态锁，`SetTenant` / `SetTokens` 可继续执行，旧刷新结果不会覆盖 `SetTokens` 设置的新令牌。共享刷新受 `HTTPClient.Timeout` 限制（未设置时为 60 秒）。
- **目标地址：** 所有请求及重定向必须与 `BaseURL` 同源（协议、主机与有效端口一致）；跨源请求在发送前返回错误，避免泄露认证头或请求体。自定义 `HTTPClient.CheckRedirect` 和 `Raw` 请求编辑器也受此限制。
- **幂等：** 仅对已知由服务端保证幂等的认证写接口自动添加随机 `Idempotency-Key`，包括 POST / PATCH / PUT / DELETE，重试复用同一个 key（可用 `DisableAutoIdempotency` 关闭）。公开写接口、创建租户、实例配对、Gateway Ticket、节点注册令牌、桌面授权码、个人 API Token 和服务账号 Key 不受此保证，SDK 不会自动重试；即使调用方显式提供 key，也会移除 `Idempotency-Key` / `X-Idempotency-Key`，避免底层 HTTP Transport 自动重放。`Do` / `Raw` 请求使用相同判定，未知写接口不自动重试。
- **重试：** 网络错误与 429 / 502 / 503 / 504 仅对 GET / HEAD 或已知支持幂等且带 key 的认证写请求重试，遵循 `Retry-After`。关闭自动 key 后，写请求需要显式 key 才能重试；显式 key 不会让不受支持的接口变为可重试。
- **事件流：** 断线（包括正常 EOF）后退避重连，间隔从 500ms 开始倍增且不超过 `MaxRetryDelay`；收到事件后恢复初始间隔。`Last-Event-ID` 用于续传，取消 context 或停止迭代会结束订阅。
- **业务规则：** SDK 不内置状态矩阵、配额等业务规则，以服务端返回为准。
- **其他接口：** `Client.Do` 可以调用任意接口，`Client.Raw` 是生成层客户端。

## 开发

```bash
make gen      # 重新生成 gen/、resources.gen.go、errorcodes.gen.go
make sdk-go   # vet、golangci-lint、单元测试
OPENGENT_BASE_URL=… OPENGENT_CONTRACT_STATE=… go test -run TestContract ./...   # 对运行中的平台执行 sdk/testdata 契约用例
```
