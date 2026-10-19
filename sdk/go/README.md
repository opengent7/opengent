# OpenGent Go SDK

OpenGent 平台 API 的 Go 客户端（AGENTS.md §7），模块 `github.com/opengent7/opengent/sdk/go`，Go 1.24+。

- 生成层 `gen/` 来自 `server/api/openapi.yaml`（oapi-codegen 客户端模式），不要手改。
- `resources.gen.go`、`errorcodes.gen.go` 由 `server/internal/tools/gensdk` 生成。
- 其余文件是封装层：认证与令牌刷新、租户头、重试与幂等、错误类型、分页、等待操作完成、事件流重连。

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
	if e.Type == "resync" { /* 重新拉取列表 */ }
}
```

## 约定

- **命名：** 资源命名空间取 OpenAPI 的 tag（`Instances`、`AuditLogs`…），方法名取 operationId 去掉资源名词（`createInstance` → `Instances.Create`），规则与 TypeScript SDK 相同。方法返回成功响应体，非 2xx 返回 `*APIError`。
- **参数：** 只含租户头与 `Idempotency-Key` 的参数结构不出现在方法签名中，由客户端统一注入。
- **认证：** `Options.APIKey` 或 `OPENGENT_API_KEY` 作为 Bearer 发送，不刷新。用户登录（`Login` 或 `AccessToken` + `RefreshToken`）时，401 会刷新一次后重试。
- **幂等：** 已认证的 POST / PATCH 自动带随机 `Idempotency-Key`（登录等公开接口不带，服务端不为它们保存幂等记录）（`DisableAutoIdempotency` 关闭），重试时复用同一个，服务端不会重复执行。返回一次性凭据的接口（创建 Token / Key）不重放响应，重试会重新执行。
- **重试：** 网络错误与 429 / 502 / 503 / 504 只对幂等请求重试，遵循 `Retry-After`。
- **业务规则：** SDK 不内置状态矩阵、配额等业务规则，以服务端返回为准。
- **其他接口：** `Client.Do` 可以调用任意接口，`Client.Raw` 是生成层客户端。

## 开发

```bash
make gen      # 重新生成 gen/、resources.gen.go、errorcodes.gen.go
make sdk-go   # vet、golangci-lint、单元测试
OPENGENT_BASE_URL=… OPENGENT_CONTRACT_STATE=… go test -run TestContract ./...   # 对运行中的平台执行 sdk/testdata 契约用例
```
