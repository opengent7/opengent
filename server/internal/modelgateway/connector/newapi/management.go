package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 管理通道（plan §6.1.1、§6.4）。依据 v1.0.0-rc.44（633b4c5b190d）的源码：
//
//   - GET /api/usage/token/（router/api-router.go 的 usageRoute，中间件 TokenAuthReadOnly，controller/token.go 的
//     GetTokenUsage）：推理令牌（Authorization: Bearer，去掉 sk- 后按 - 截取第一段）读自己的额度；只有被明确停用的令牌 401，
//     过期 / 用尽的令牌照样可读。回复 `{"code":true,"message":"ok","data":{"object":"token_usage","name","total_granted",
//     "total_used","total_available","unlimited_quota","model_limits","model_limits_enabled","expires_at"}}`；令牌不存在 401
//     `{"success":false,"message"}`，读取失败为 200 `{"success":false,"message"}`。金额是额度点数（受 QuotaPerUnit 与倍率
//     影响），`expires_at` 是 Unix 秒（0 为永不过期）。只取额度数字、是否无限与过期时间；令牌名称与模型限制（模型名）丢弃。
//   - 每个回复都带 X-New-Api-Version（main.go 全局的 middleware.Version），版本门从这里读取，不另调 /api/status。

// ManagementEndpoints 是 New API 管理客户端的允许列表：本版本只有推理令牌的额度读取。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/api/usage/token/"},
}

// VersionHeader 是 New API 在每个回复上报告版本的响应头。
const VersionHeader = "X-New-Api-Version"

// readQuota reads the inference token's own quota (GET /api/usage/token/).
func readQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet, Path: "/api/usage/token/", Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	var body struct {
		Success *bool `json:"success"`
		Data    *struct {
			Object         string      `json:"object"`
			TotalGranted   json.Number `json:"total_granted"`
			TotalUsed      json.Number `json:"total_used"`
			TotalAvailable json.Number `json:"total_available"`
			UnlimitedQuota bool        `json:"unlimited_quota"`
			ExpiresAt      int64       `json:"expires_at"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	// a 200 with success:false is a failed read (GetTokenUsage's ApiErrorI18n); anything but token_usage is not this API
	if err := dec.Decode(&body); err != nil || body.Data == nil || body.Data.Object != "token_usage" ||
		(body.Success != nil && !*body.Success) {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	d := body.Data
	q := modelgateway.BackendQuota{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)),
		Scope:      modelgateway.QuotaScopeToken, Unit: modelgateway.UnitQuotaPoints, Unlimited: d.UnlimitedQuota,
		Used: modelgateway.Decimal(d.TotalUsed.String()),
	}
	if !d.UnlimitedQuota {
		q.Limit = modelgateway.Decimal(d.TotalGranted.String())
		q.Remaining = modelgateway.Decimal(d.TotalAvailable.String())
	}
	if d.ExpiresAt > 0 {
		at := time.Unix(d.ExpiresAt, 0).UTC()
		q.ExpiresAt = &at
	}
	return q, nil
}
