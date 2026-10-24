package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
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
//   - GET /api/user/self（self 级别的级别探测，router/api-router.go 的 selfRoute：UserAuth + controller/user.go 的 GetSelf，PAT 需要
//     profile:read）：管理 PAT 以 Authorization: Bearer nap_… 发出（PAT 不需要 New-Api-User 头，middleware/auth.go 的
//     classifyDashboardCredential），回复 `{"success":true,"data":{"id","username","display_name","role","status","email",
//     "group","quota","used_quota","request_count","aff_code",…}}`。探测只取 id、username 与 role（role ≥ 10 为管理员 / root，
//     common.RoleAdminUser）；其余字段（邮箱、第三方账号 ID、邀请码、设置等）丢弃。PAT 无效 / 过期 / 用户停用 401，缺少 scope 403
//     `ACCESS_TOKEN_SCOPE_DENIED`。

// ManagementEndpoints 是 New API 管理客户端的允许列表：推理令牌的额度读取与 self 级别的级别探测。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/api/usage/token/"},
	{Method: http.MethodGet, Path: SelfPath},
}

// SelfPath 是 PAT 所属用户的资料端点（级别探测与 self 级别的钱包额度）。
const SelfPath = "/api/user/self"

// roleAdminUser 是 New API 管理员的角色值（common.RoleAdminUser；root 为 100）：达到它的用户的 PAT 是全局凭据。
const roleAdminUser = 10

// maxUsernameLen 是 New API 用户名的长度上限（model.User 的 Username 为 max=20，这里放宽）。
const maxUsernameLen = 64

// probeScope reads the identity behind the management PAT (GET /api/user/self): the user ID, name and whether
// the user is an administrator; nothing else from the reply leaves the connector.
func probeScope(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: SelfPath, Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		return modelgateway.ScopeIdentity{}, err
	}
	var body struct {
		Success bool `json:"success"`
		Data    *struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
			Role     *int   `json:"role"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil || !body.Success || body.Data == nil || body.Data.ID <= 0 || body.Data.Role == nil {
		return modelgateway.ScopeIdentity{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	return modelgateway.ScopeIdentity{
		ID: strconv.FormatInt(body.Data.ID, 10), Name: modelgateway.CleanLabel(body.Data.Username, maxUsernameLen),
		Privileged: *body.Data.Role >= roleAdminUser,
	}, nil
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
