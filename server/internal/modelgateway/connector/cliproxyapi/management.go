package cliproxyapi

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 管理通道（plan §6.1.1、§6.4，PR E.5）。CLIProxyAPI v8.0.36 只有一个全局管理密钥，管理能力全部是 dedicated 级别；依据固定版本
// （20c9095cac08）的源码：
//
//   - 鉴权（internal/api/handlers/management/handler.go 的 Middleware / AuthenticateManagementKey）：`Authorization: Bearer <key>`
//     或 `X-Management-Key`，与 remote-management.secret-key（bcrypt 摘要）或环境变量 MANAGEMENT_PASSWORD 比对。非本机客户端在
//     remote-management.allow-remote 关闭时 403 `remote management disabled`（不计失败）；没有设置密钥 403；缺少或错误的密钥 401
//     并计一次失败，同一客户端 IP 连续 5 次失败封禁 30 分钟（封禁期间一律 403），计数只在成功或封禁过期时清零。connector 用
//     connector.AuthFailureLimit{Limit: 4} 保证本进程不会让同一地址达到第 5 次（达到 3 次后只允许新的凭据再试一次）。每个回复都带
//     X-CPA-VERSION（版本门）。管理路由关闭（home 模式等）时 404。
//   - GET /v8/management/credentials（ListAuthFiles）：带 page / page_size 时分页，回复 `{observed_at, files, total, page,
//     page_size, has_more}`；每项有 id、name、provider、label、status、status_message、disabled、unavailable、success、failed、
//     quota{observed_at, signals}、model_quotas{模型: {observed_at, signals}}、email、project_id、account_type、account（OAuth 为邮箱，
//     API Key 账户为 Key 原文）、path、id_token（Codex 的 id_token 声明）、next_retry_after、last_refresh 等。只保留摘要后的 ID、脱敏标签
//     （label，没有时为 name）、供应商、账户类型（oauth / api_key）、归一的状态、next_retry_after、last_refresh 与成功 / 失败次数，额度
//     只保留格式固定的水位信号；邮箱、id_token、account、project_id、path、status_message、note、文件名等丢弃。
//   - quota.read：同一端点的 quota / model_quotas（上游响应头的水位，只有 claude、codex、devin 有）。usage.read：同一端点的成功 /
//     失败次数（进程启动以来，内存中）；不调用 /observability/usage/*（含按客户端 Key 的用量与队列弹出）。
//   - tokens.issue（PR E.7）：GET / PUT /config/access/api-keys（见 tokens.go）。
//   - 永远不可达（不在允许列表中）：/credentials/download、/plugins/*、/requests/api-call、/config.yaml 与 /config/* 中除客户端 Key 列表
//     之外的一切（含上游 Key 的 /config/api-keys 与管理密钥设置）、/observability/logs*、/observability/usage/*、/oauth/*。

// CredentialsPath 是凭据列表端点。
const CredentialsPath = "/v8/management/credentials" //nolint:gosec // G101: an endpoint path, not a credential

// VersionHeader 是 CLIProxyAPI 在管理回复上报告版本的响应头。
const VersionHeader = "X-CPA-VERSION"

// ManagementEndpoints 是 CLIProxyAPI 管理客户端的允许列表：凭据列表（只读）与客户端推理 Key 列表的读取与整体替换（托管轮换，
// tokens.issue，带 If-Match）。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: CredentialsPath},
	{Method: http.MethodGet, Path: APIKeysPath},
	{Method: http.MethodPut, Path: APIKeysPath},
}

// pageSize 与 maxPages：分页读取凭据列表，最多 modelgateway.MaxBackendAccounts 个。
const (
	pageSize = 100
	maxPages = modelgateway.MaxBackendAccounts / pageSize
)

type quotaObservation struct {
	ObservedAt *time.Time        `json:"observed_at"`
	Signals    map[string]string `json:"signals"`
}

// credential is the part of a /credentials entry OpenGent keeps.
type credential struct {
	ID             string                      `json:"id"`
	Name           string                      `json:"name"`
	Provider       string                      `json:"provider"`
	Label          string                      `json:"label"`
	Status         string                      `json:"status"`
	Disabled       bool                        `json:"disabled"`
	Unavailable    bool                        `json:"unavailable"`
	AccountType    string                      `json:"account_type"`
	Success        *int64                      `json:"success"`
	Failed         *int64                      `json:"failed"`
	Quota          *quotaObservation           `json:"quota"`
	ModelQuotas    map[string]quotaObservation `json:"model_quotas"`
	NextRetryAfter *time.Time                  `json:"next_retry_after"`
	LastRefresh    *time.Time                  `json:"last_refresh"`
}

// listCredentials reads the credential list page by page (at most MaxBackendAccounts entries) with the
// management key; it returns the entries, whether there were more and the version header.
func listCredentials(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, size, pages int) ([]credential, bool, string, error) {
	var out []credential
	version := ""
	for page := 1; page <= pages; page++ {
		res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
			Method: http.MethodGet, Path: CredentialsPath, Header: connector.BearerHeader(t.Credential),
			Query: url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)}},
		})
		if err != nil {
			return nil, false, "", err
		}
		version = res.Header.Get(VersionHeader)
		var body struct {
			Files   *[]credential `json:"files"`
			HasMore bool          `json:"has_more"`
		}
		if json.Unmarshal(res.Body, &body) != nil || body.Files == nil {
			return nil, false, "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
		}
		out = append(out, *body.Files...)
		if !body.HasMore || len(*body.Files) == 0 {
			return out, false, version, nil
		}
	}
	return out, true, version, nil
}

// probeScope confirms the management key with the smallest authenticated read (one credential, discarded):
// the key is the backend's global credential (privileged); CLIProxyAPI has no user or group to report.
func probeScope(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.ScopeIdentity, error) {
	if _, _, _, err := listCredentials(ctx, c, t, 1, 1); err != nil {
		return modelgateway.ScopeIdentity{}, err
	}
	return modelgateway.ScopeIdentity{Privileged: true}, nil
}

func accountStatus(cr credential) string {
	switch {
	case cr.Disabled || cr.Status == "disabled":
		return modelgateway.AccountStatusDisabled
	case cr.Status == "error":
		return modelgateway.AccountStatusError
	case cr.Unavailable:
		return modelgateway.AccountStatusUnavailable
	case cr.Status == "active":
		return modelgateway.AccountStatusActive
	case cr.Status == "pending" || cr.Status == "refreshing":
		return modelgateway.AccountStatusPending
	}
	return modelgateway.AccountStatusOther
}

func label(cr credential) string {
	if l := modelgateway.MaskLabel(cr.Label); l != "" {
		return l
	}
	return modelgateway.MaskLabel(cr.Name)
}

func accountType(v string) string {
	if v == "oauth" || v == "api_key" {
		return v
	}
	return ""
}

func utc(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

func count(n *int64) *int64 {
	if n == nil {
		return nil
	}
	v := max(*n, 0)
	return &v
}

// listAccounts reads the backend's upstream credentials (accounts.read).
func listAccounts(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	creds, more, version, err := listCredentials(ctx, c, t, pageSize, maxPages)
	if err != nil {
		return modelgateway.BackendAccounts{}, err
	}
	out := modelgateway.BackendAccounts{ReportMeta: c.Meta(version), Accounts: []modelgateway.BackendAccount{}, Truncated: more}
	for _, cr := range creds {
		id := modelgateway.AccountRef(cr.ID)
		if id == "" {
			continue
		}
		out.Accounts = append(out.Accounts, modelgateway.BackendAccount{
			ID: id, Label: label(cr), Provider: modelgateway.CleanLabel(cr.Provider, 32), Type: accountType(cr.AccountType),
			Status: accountStatus(cr), NextRetryAfter: utc(cr.NextRetryAfter), LastRefreshAt: utc(cr.LastRefresh),
			SuccessRequests: count(cr.Success), FailedRequests: count(cr.Failed),
		})
	}
	return out, nil
}

// readQuota reads the quota watermarks CLIProxyAPI observed per credential and model (quota.read).
func readQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	creds, more, version, err := listCredentials(ctx, c, t, pageSize, maxPages)
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	q := modelgateway.BackendQuota{
		ReportMeta: c.Meta(version), Scope: modelgateway.QuotaScopeAccounts, Unit: modelgateway.UnitSignals,
		Accounts: []modelgateway.AccountQuota{}, AccountsTruncated: more,
	}
	for _, cr := range creds {
		id := modelgateway.AccountRef(cr.ID)
		if id == "" {
			continue
		}
		a := modelgateway.AccountQuota{AccountID: id, Label: label(cr), Provider: modelgateway.CleanLabel(cr.Provider, 32), Signals: []modelgateway.QuotaSignal{}}
		if cr.Quota != nil {
			a.ObservedAt, a.Signals = utc(cr.Quota.ObservedAt), modelgateway.CleanQuotaSignals(cr.Quota.Signals)
		}
		for _, m := range slices.Sorted(maps.Keys(cr.ModelQuotas)) {
			name := modelgateway.CleanLabel(m, 256)
			signals := modelgateway.CleanQuotaSignals(cr.ModelQuotas[m].Signals)
			if name == "" || len(signals) == 0 || len(a.Models) == modelgateway.MaxQuotaSignals {
				continue
			}
			a.Models = append(a.Models, modelgateway.ModelQuota{Model: name, Signals: signals})
		}
		if len(a.Signals) == 0 && len(a.Models) == 0 {
			continue // no observation for this credential (only claude, codex and devin report any)
		}
		q.Accounts = append(q.Accounts, a)
	}
	return q, nil
}

// readUsage reads the request counts per credential (usage.read): CLIProxyAPI counts successes and failures in
// memory since the process started; no token or cost figures, no time range.
func readUsage(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	creds, _, version, err := listCredentials(ctx, c, t, pageSize, maxPages)
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var total modelgateway.UsageFigures
	for _, cr := range creds {
		ok, failed := count(cr.Success), count(cr.Failed)
		if ok != nil {
			total.Requests += *ok
		}
		if failed != nil {
			total.Requests += *failed
			total.FailedRequests += *failed
		}
	}
	return modelgateway.BackendUsage{
		ReportMeta: c.Meta(version), Unit: modelgateway.UnitRequests, RequestCountsOnly: true,
		From: r.From.UTC().Format(time.DateOnly), To: r.To.UTC().Format(time.DateOnly),
		Totals: []modelgateway.UsageTotal{{Period: modelgateway.UsagePeriodSinceRestart, UsageFigures: total}},
		Daily:  []modelgateway.UsageDay{}, Models: []modelgateway.UsageModel{},
	}, nil
}

// neverReachable are management paths that must never be in the allowlist (tests assert it): credential
// files, plugins, arbitrary upstream calls, the configuration (with every client key), logs and per-key usage.
var neverReachable = []connector.Endpoint{
	{Method: http.MethodGet, Path: CredentialsPath + "/download"},
	{Method: http.MethodGet, Path: "/v8/management/plugins"},
	{Method: http.MethodPost, Path: "/v8/management/plugins/store/x/install"},
	{Method: http.MethodPost, Path: "/v8/management/requests/api-call"},
	{Method: http.MethodGet, Path: "/v8/management/config.yaml"},
	{Method: http.MethodGet, Path: "/v8/management/config"},
	{Method: http.MethodPut, Path: "/v8/management/config"},
	{Method: http.MethodPut, Path: "/v8/management/config.yaml"},
	{Method: http.MethodPatch, Path: "/v8/management/config/access"},
	{Method: http.MethodPatch, Path: APIKeysPath},
	{Method: http.MethodDelete, Path: APIKeysPath},
	{Method: http.MethodGet, Path: "/v8/management/config/api-keys"},
	{Method: http.MethodGet, Path: "/v8/management/config/remote-management"},
	{Method: http.MethodGet, Path: "/v8/management/observability/logs"},
	{Method: http.MethodGet, Path: "/v8/management/observability/usage/api-keys"},
	{Method: http.MethodGet, Path: "/v8/management/observability/usage/queue"},
	{Method: http.MethodPost, Path: CredentialsPath},
	{Method: http.MethodDelete, Path: CredentialsPath},
	{Method: http.MethodPatch, Path: CredentialsPath + "/status"},
	{Method: http.MethodGet, Path: "/v0/management/auth-files"},
}

// NeverReachable 返回永远不可达的管理端点（测试断言它们不在允许列表中）。
func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
