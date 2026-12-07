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

const CredentialsPath = "/v8/management/credentials" //nolint:gosec // G101: an endpoint path, not a credential

const VersionHeader = "X-CPA-VERSION"

var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: CredentialsPath},
	{Method: http.MethodGet, Path: APIKeysPath},
	{Method: http.MethodPut, Path: APIKeysPath},
}

const (
	pageSize = 100
	maxPages = modelgateway.MaxBackendAccounts / pageSize
)

type quotaObservation struct {
	ObservedAt *time.Time        `json:"observed_at"`
	Signals    map[string]string `json:"signals"`
}

// 仅解码脱敏与状态字段，丢弃 email、id_token、account（含 API Key 原文）等敏感字段。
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

// CLIProxyAPI 无用户/分组接口，以最小鉴权读取（1 条凭据并丢弃）确认全局管理密钥。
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

// CLIProxyAPI 仅在内存中累计进程启动以来的按凭据成功/失败次数，无 token、费用或时间范围。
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

// 严禁进入管理白名单的高危路径（凭据文件、插件、任意代理、完整配置、日志与按 Key 用量），由测试断言。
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

func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
