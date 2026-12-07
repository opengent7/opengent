package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: "/api/usage/token/"},
	{Method: http.MethodGet, Path: SelfPath},
	{Method: http.MethodGet, Path: DataSelfPath},
	{Method: http.MethodGet, Path: LogSelfPath},
	{Method: http.MethodGet, Path: GroupsPath},
	{Method: http.MethodGet, Path: UserModelsPath},
	{Method: http.MethodGet, Path: PricingPath},
	{Method: http.MethodGet, Path: StatusPath},
	{Method: http.MethodGet, Path: ChannelsPath},
	{Method: http.MethodGet, Path: EnabledModelsPath},
	{Method: http.MethodGet, Path: AllGroupsPath},
	{Method: http.MethodGet, Path: DataAllPath},
	{Method: http.MethodGet, Path: LogAllPath},
	{Method: http.MethodGet, Path: TokenSearchPath},
	{Method: http.MethodPost, Path: TokenCreatePath},
	{Method: http.MethodPost, Path: TokenKeyPath},
	{Method: http.MethodDelete, Path: TokenDeletePath},
}

const (
	StatusPath        = "/api/status"
	ChannelsPath      = "/api/channel/"
	EnabledModelsPath = "/api/channel/models_enabled"
	AllGroupsPath     = "/api/group/"
	DataAllPath       = "/api/data/"
	LogAllPath        = "/api/log/"
)

const (
	SelfPath       = "/api/user/self"
	DataSelfPath   = "/api/data/self"
	LogSelfPath    = "/api/log/self"
	GroupsPath     = "/api/user/self/groups"
	UserModelsPath = "/api/user/models"
	PricingPath    = "/api/pricing"
)

// New API 管理员角色阈值（root=100）：role >= 10 的用户 PAT 为全局凭据。
const roleAdminUser = 10

const maxUsernameLen = 64

// PAT 调 /api/user/self 无需 New-Api-User 头；仅解码 ID/用户名/角色并探测 api_key:reveal。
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
	id := modelgateway.ScopeIdentity{
		ID: strconv.FormatInt(body.Data.ID, 10), Name: modelgateway.CleanLabel(body.Data.Username, maxUsernameLen),
		Privileged: *body.Data.Role >= roleAdminUser,
	}
	if t.Tier == modelgateway.TierDedicated {
		id.BackendAddress = serverAddress(ctx, c, t.BaseURL)
	}
	reveal, err := probeReveal(ctx, c, t)
	if err != nil {
		return modelgateway.ScopeIdentity{}, err
	}
	if reveal {
		id.Grants = []string{modelgateway.GrantTokenIssue}
	}
	return id, nil
}

func serverAddress(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: StatusPath})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			ServerAddress string `json:"server_address"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &body) != nil {
		return ""
	}
	return modelgateway.CleanLabel(body.Data.ServerAddress, 256)
}

func quotaPerUnit(ctx context.Context, c *connector.ManagementClient, base *url.URL) string {
	res, err := c.Do(ctx, base, connector.ManagementRequest{Method: http.MethodGet, Path: StatusPath})
	if err != nil {
		return ""
	}
	var body struct {
		Data struct {
			QuotaPerUnit json.Number `json:"quota_per_unit"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if dec.Decode(&body) != nil {
		return ""
	}
	v := modelgateway.Decimal(body.Data.QuotaPerUnit.String())
	if f, err := strconv.ParseFloat(v, 64); err != nil || f <= 0 {
		return ""
	}
	return v
}

const VersionHeader = "X-New-Api-Version"

// 仅停用令牌 401（过期/用尽仍可读）；丢弃令牌名与模型限制。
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
	// New API 错误也可能返回 HTTP 200 + success:false，且须校验 object=="token_usage"。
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

func selfGet(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, path string, q url.Values) (*json.Decoder, string, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: path, Query: q, Header: connector.BearerHeader(t.Credential)})
	if err != nil {
		return nil, "", err
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(res.Body, &env) != nil || !env.Success || len(env.Data) == 0 {
		return nil, "", modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	dec := json.NewDecoder(bytes.NewReader(env.Data))
	dec.UseNumber()
	return dec, res.Header.Get(VersionHeader), nil
}

func bad(err error) error {
	if err != nil {
		return modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	return nil
}

func readUserQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	dec, version, err := selfGet(ctx, c, t, SelfPath, nil)
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	var u struct {
		Quota     *json.Number `json:"quota"`
		UsedQuota json.Number  `json:"used_quota"`
	}
	if err := bad(dec.Decode(&u)); err != nil || u.Quota == nil {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
	}
	return modelgateway.BackendQuota{
		ReportMeta: c.Meta(version), Scope: modelgateway.QuotaScopeBalance, Unit: modelgateway.UnitQuotaPoints,
		Remaining: modelgateway.Decimal(u.Quota.String()), Used: modelgateway.Decimal(u.UsedQuota.String()),
	}, nil
}

func dayRange(r modelgateway.UsageRange) (int64, int64) {
	from := time.Date(r.From.Year(), r.From.Month(), r.From.Day(), 0, 0, 0, 0, time.UTC)
	to := time.Date(r.To.Year(), r.To.Month(), r.To.Day(), 0, 0, 0, 0, time.UTC).Add(24*time.Hour - time.Second)
	return from.Unix(), to.Unix()
}

type figures struct {
	requests, tokens, quota int64
}

func (f *figures) add(count, tokens, quota int64) {
	f.requests += count
	f.tokens += tokens
	f.quota += quota
}

func (f figures) usage() modelgateway.UsageFigures {
	return modelgateway.UsageFigures{
		Requests: f.requests, TotalTokens: f.tokens,
		Costs: []modelgateway.BackendCost{{Basis: modelgateway.CostBasisActual, Amount: strconv.FormatInt(f.quota, 10)}},
	}
}

func readSelfUsage(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.UsageRange) (modelgateway.BackendUsage, error) {
	start, end := dayRange(r)
	span := url.Values{"start_timestamp": {strconv.FormatInt(start, 10)}, "end_timestamp": {strconv.FormatInt(end, 10)}}
	dataPath, logPath := DataSelfPath, LogSelfPath
	if t.Tier == modelgateway.TierDedicated {
		dataPath, logPath = DataAllPath, LogAllPath
	}
	dec, version, err := selfGet(ctx, c, t, dataPath, span)
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var rows []struct {
		ModelName string `json:"model_name"`
		CreatedAt int64  `json:"created_at"`
		Count     int64  `json:"count"`
		Quota     int64  `json:"quota"`
		TokenUsed int64  `json:"token_used"`
	}
	if err := bad(dec.Decode(&rows)); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var total figures
	days, models := map[string]*figures{}, map[string]*figures{}
	for _, row := range rows {
		if row.CreatedAt < start || row.CreatedAt > end {
			continue
		}
		total.add(row.Count, row.TokenUsed, row.Quota)
		day := time.Unix(row.CreatedAt, 0).UTC().Format(time.DateOnly)
		if days[day] == nil {
			days[day] = &figures{}
		}
		days[day].add(row.Count, row.TokenUsed, row.Quota)
		if name := modelgateway.CleanLabel(row.ModelName, 256); name != "" {
			if models[name] == nil {
				models[name] = &figures{}
			}
			models[name].add(row.Count, row.TokenUsed, row.Quota)
		}
	}
	out := modelgateway.BackendUsage{
		ReportMeta: c.Meta(version), Unit: modelgateway.UnitQuotaPoints,
		From: r.From.UTC().Format(time.DateOnly), To: r.To.UTC().Format(time.DateOnly), TotalTokensOnly: true,
		Totals: []modelgateway.UsageTotal{{Period: modelgateway.UsagePeriodRange, UsageFigures: total.usage()}},
		Daily:  []modelgateway.UsageDay{}, Models: []modelgateway.UsageModel{},
	}
	for _, d := range slices.Sorted(maps.Keys(days)) {
		out.Daily = append(out.Daily, modelgateway.UsageDay{Date: d, UsageFigures: days[d].usage()})
	}
	for name, f := range models {
		out.Models = append(out.Models, modelgateway.UsageModel{Model: name, UsageFigures: f.usage()})
	}
	slices.SortFunc(out.Models, func(a, b modelgateway.UsageModel) int {
		if a.Requests != b.Requests {
			return int(b.Requests - a.Requests)
		}
		return strings.Compare(a.Model, b.Model)
	})
	q := url.Values{"p": {"1"}, "page_size": {strconv.Itoa(modelgateway.MaxUsageRequests)}, "type": {"2"}}
	for k, v := range span {
		q[k] = v
	}
	if r.RequestID != "" {
		q.Set("request_id", r.RequestID)
	}
	if r.TokenName != "" {
		q.Set("token_name", r.TokenName)
	}
	dec, _, err = selfGet(ctx, c, t, logPath, q)
	if err != nil {
		return modelgateway.BackendUsage{}, err
	}
	var page logPage
	if err := bad(dec.Decode(&page)); err != nil {
		return modelgateway.BackendUsage{}, err
	}
	out.Requests = make([]modelgateway.UsageRequest, 0, len(page.Items))
	for _, it := range page.Items {
		if len(out.Requests) == modelgateway.MaxUsageRequests {
			break
		}
		if req, ok := it.request(); ok {
			out.Requests = append(out.Requests, req)
		}
	}
	out.RequestsTruncated = page.Total > int64(len(out.Requests))
	return out, nil
}

type logPage struct {
	Total int64     `json:"total"`
	Items []logItem `json:"items"`
}

// 仅解码白名单字段（丢弃 content/ip/username/token_name/channel 等）；普通用户 id 仅为页内序号，须用 request_id。
type logItem struct {
	RequestID        string      `json:"request_id"`
	CreatedAt        int64       `json:"created_at"`
	ModelName        string      `json:"model_name"`
	Group            string      `json:"group"`
	TokenID          int64       `json:"token_id"`
	PromptTokens     int64       `json:"prompt_tokens"`
	CompletionTokens int64       `json:"completion_tokens"`
	Quota            json.Number `json:"quota"`
	UseTime          int64       `json:"use_time"`
	IsStream         bool        `json:"is_stream"`
}

func (it logItem) request() (modelgateway.UsageRequest, bool) {
	id := modelgateway.CleanTraceID(it.RequestID)
	if id == "" || it.CreatedAt <= 0 {
		return modelgateway.UsageRequest{}, false
	}
	return modelgateway.UsageRequest{
		RequestID: id, CreatedAt: time.Unix(it.CreatedAt, 0).UTC(), Model: modelgateway.CleanLabel(it.ModelName, 256),
		Group: modelgateway.CleanLabel(it.Group, 64), TokenID: max(it.TokenID, 0), PromptTokens: max(it.PromptTokens, 0),
		CompletionTokens: max(it.CompletionTokens, 0), Quota: modelgateway.Decimal(it.Quota.String()),
		UseTimeSeconds: max(it.UseTime, 0), Stream: it.IsStream,
	}, true
}

// New API GetPageQuery 上限为 100。
const logPageSize = 100

// 分页读消费日志（type=2）并按 request_id 去重，应对翻页期间新写入导致的页偏移。
func readReconciliation(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget, r modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
	logPath := LogSelfPath
	if t.Tier == modelgateway.TierDedicated {
		logPath = LogAllPath
	}
	since, until := r.Since.UTC().Unix(), r.Until.UTC().Unix()-1 // end_timestamp is inclusive
	out := modelgateway.BackendRequests{Unit: modelgateway.UnitQuotaPoints, Requests: []modelgateway.UsageRequest{}}
	token := ""
	if r.CurrentToken != nil {
		name, _, err := tokenName(ctx, c, t, *r.CurrentToken)
		if err != nil {
			return modelgateway.BackendRequests{}, err
		}
		if name == "" {
			// an unnamed token cannot be told apart from the user's other tokens by name
			return modelgateway.BackendRequests{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 0, nil)
		}
		token, out.TokenScoped = name, true
	}
	if r.QuotaPerUnit {
		out.QuotaPerUnit = quotaPerUnit(ctx, c, t.BaseURL)
	}
	seen := map[string]bool{}
	version := ""
	for page := 1; page <= modelgateway.MaxReconcileRequests/logPageSize; page++ {
		q := url.Values{
			"p": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(logPageSize)}, "type": {"2"},
			"start_timestamp": {strconv.FormatInt(since, 10)}, "end_timestamp": {strconv.FormatInt(until, 10)},
		}
		if token != "" {
			q.Set("token_name", token)
		}
		dec, v, err := selfGet(ctx, c, t, logPath, q)
		if err != nil {
			return modelgateway.BackendRequests{}, err
		}
		if page == 1 {
			version = v
		}
		var p logPage
		if err := bad(dec.Decode(&p)); err != nil {
			return modelgateway.BackendRequests{}, err
		}
		for _, it := range p.Items {
			req, ok := it.request()
			if !ok || seen[req.RequestID] || req.CreatedAt.Unix() < since || req.CreatedAt.Unix() > until {
				continue
			}
			seen[req.RequestID] = true
			out.Requests = append(out.Requests, req)
		}
		if len(p.Items) < logPageSize || int64(page*logPageSize) >= p.Total {
			out.ReportMeta = c.Meta(version)
			return out, nil
		}
	}
	out.ReportMeta, out.Truncated = c.Meta(version), true
	return out, nil
}

// 丢弃自由文本 desc；启用模型须读 /api/user/models（非全局 /api/models）。
func readRoutes(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	if t.Tier == modelgateway.TierDedicated {
		return readAllRoutes(ctx, c, t)
	}
	dec, version, err := selfGet(ctx, c, t, GroupsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var groups map[string]struct {
		Ratio json.RawMessage `json:"ratio"`
	}
	if err := bad(dec.Decode(&groups)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	out := modelgateway.BackendRoutes{ReportMeta: c.Meta(version), Groups: []modelgateway.RouteGroup{}, Models: []string{}}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		clean := modelgateway.CleanLabel(name, 64)
		if clean == "" {
			continue
		}
		g := modelgateway.RouteGroup{Name: clean}
		var auto string
		if json.Unmarshal(groups[name].Ratio, &auto) == nil {
			g.Auto = auto == "auto"
		} else {
			var n json.Number
			if json.Unmarshal(groups[name].Ratio, &n) == nil {
				g.Ratio = modelgateway.Decimal(n.String())
			}
		}
		out.Groups = append(out.Groups, g)
	}
	dec, _, err = selfGet(ctx, c, t, UserModelsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var models []string
	if err := bad(dec.Decode(&models)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	seen := map[string]bool{}
	for _, m := range models {
		name := modelgateway.CleanLabel(m, 256)
		if name == "" || seen[name] {
			continue
		}
		if len(out.Models) == modelgateway.MaxRouteModels {
			out.ModelsTruncated = true
			break
		}
		seen[name] = true
		out.Models = append(out.Models, name)
	}
	return out, nil
}

// 非 root 用户遇到 403 表示定价页被关闭，归为 unsupported 而非凭据被拒。
func readPricing(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{Method: http.MethodGet, Path: PricingPath, Header: connector.BearerHeader(t.Credential)})
	var me *modelgateway.Error
	if errors.As(err, &me) && me.StatusCode == http.StatusForbidden {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUnsupported, me.StatusCode, nil)
	}
	if err != nil {
		return modelgateway.BackendPricing{}, err
	}
	var body struct {
		Success bool `json:"success"`
		Data    []struct {
			ModelName        string       `json:"model_name"`
			QuotaType        int          `json:"quota_type"`
			ModelRatio       json.Number  `json:"model_ratio"`
			CompletionRatio  json.Number  `json:"completion_ratio"`
			ModelPrice       json.Number  `json:"model_price"`
			CacheRatio       *json.Number `json:"cache_ratio"`
			CreateCacheRatio *json.Number `json:"create_cache_ratio"`
			EnableGroups     []string     `json:"enable_groups"`
		} `json:"data"`
		GroupRatio map[string]json.Number `json:"group_ratio"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || !body.Success {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	out := modelgateway.BackendPricing{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)), BillingScope: "user", Multipliers: []modelgateway.RateMultiplier{},
		Models: []modelgateway.ModelPricing{},
	}
	for _, g := range slices.Sorted(maps.Keys(body.GroupRatio)) {
		name, v := modelgateway.CleanLabel(g, 64), modelgateway.Decimal(body.GroupRatio[g].String())
		if name != "" && v != "" {
			out.Multipliers = append(out.Multipliers, modelgateway.RateMultiplier{Kind: modelgateway.MultiplierGroup, Group: name, Value: v})
		}
	}
	opt := func(n *json.Number) string {
		if n == nil {
			return ""
		}
		return modelgateway.Decimal(n.String())
	}
	for _, m := range body.Data {
		name := modelgateway.CleanLabel(m.ModelName, 256)
		if name == "" {
			continue
		}
		if len(out.Models) == modelgateway.MaxPricedModels {
			out.ModelsTruncated = true
			break
		}
		p := modelgateway.ModelPricing{Model: name}
		switch m.QuotaType {
		case 0:
			p.BillingMode = modelgateway.BillingModeRatio
			p.ModelRatio, p.CompletionRatio = modelgateway.Decimal(m.ModelRatio.String()), modelgateway.Decimal(m.CompletionRatio.String())
			p.CacheRatio, p.CacheWriteRatio = opt(m.CacheRatio), opt(m.CreateCacheRatio)
		case 1:
			p.BillingMode = modelgateway.BillingModePerRequest
			p.ModelPrice = modelgateway.Decimal(m.ModelPrice.String())
		default:
			continue
		}
		for _, g := range m.EnableGroups {
			if name := modelgateway.CleanLabel(g, 64); name != "" && !slices.Contains(p.Groups, name) {
				p.Groups = append(p.Groups, name)
			}
		}
		out.Models = append(out.Models, p)
	}
	return out, nil
}

func readAllRoutes(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendRoutes, error) {
	dec, version, err := selfGet(ctx, c, t, AllGroupsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var names []string
	if err := bad(dec.Decode(&names)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	out := modelgateway.BackendRoutes{ReportMeta: c.Meta(version), Groups: []modelgateway.RouteGroup{}, Models: []string{}}
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		if name := modelgateway.CleanLabel(n, 64); name != "" {
			out.Groups = append(out.Groups, modelgateway.RouteGroup{Name: name})
		}
	}
	dec, _, err = selfGet(ctx, c, t, EnabledModelsPath, nil)
	if err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	var models []string
	if err := bad(dec.Decode(&models)); err != nil {
		return modelgateway.BackendRoutes{}, err
	}
	seen := map[string]bool{}
	for _, m := range models {
		name := modelgateway.CleanLabel(m, 256)
		if name == "" || seen[name] {
			continue
		}
		if len(out.Models) == modelgateway.MaxRouteModels {
			out.ModelsTruncated = true
			break
		}
		seen[name] = true
		out.Models = append(out.Models, name)
	}
	return out, nil
}

var channelTypes = map[int]string{
	1: "openai", 3: "azure", 4: "ollama", 8: "custom", 14: "anthropic", 15: "baidu", 16: "zhipu", 17: "ali", 20: "openrouter",
	23: "tencent", 24: "gemini", 25: "moonshot", 26: "zhipu_v4", 27: "perplexity", 33: "aws", 34: "cohere", 35: "minimax",
	40: "siliconflow", 41: "vertex_ai", 42: "mistral", 43: "deepseek", 45: "volcengine", 48: "xai", 57: "codex",
	58: "advanced_custom", 59: "sub2api", 60: "new_api", 62: "vllm", 63: "sglang",
}

func channelType(t int) string {
	if name, ok := channelTypes[t]; ok {
		return name
	}
	return "type_" + strconv.Itoa(t)
}

const (
	channelPageSize = 100
	maxChannelPages = modelgateway.MaxBackendAccounts / channelPageSize
)

func listAccounts(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendAccounts, error) {
	out := modelgateway.BackendAccounts{Accounts: []modelgateway.BackendAccount{}}
	version := ""
	for page := 1; page <= maxChannelPages; page++ {
		dec, v, err := selfGet(ctx, c, t, ChannelsPath, url.Values{"p": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(channelPageSize)}})
		if err != nil {
			return modelgateway.BackendAccounts{}, err
		}
		version = v
		var p struct {
			Total int64 `json:"total"`
			Items []struct {
				ID     int64  `json:"id"`
				Type   int    `json:"type"`
				Status int    `json:"status"`
				Name   string `json:"name"`
				Group  string `json:"group"`
			} `json:"items"`
		}
		if err := bad(dec.Decode(&p)); err != nil {
			return modelgateway.BackendAccounts{}, err
		}
		for _, ch := range p.Items {
			if ch.ID <= 0 {
				continue
			}
			acc := modelgateway.BackendAccount{
				ID: modelgateway.AccountRef(strconv.FormatInt(ch.ID, 10)), Label: modelgateway.MaskLabel(ch.Name), Provider: channelType(ch.Type),
				Status: modelgateway.AccountStatusOther,
			}
			switch ch.Status {
			case 1:
				acc.Status = modelgateway.AccountStatusActive
			case 2:
				acc.Status = modelgateway.AccountStatusDisabled
			case 3:
				acc.Status = modelgateway.AccountStatusError
			}
			for _, g := range strings.Split(ch.Group, ",") {
				if name := modelgateway.CleanLabel(g, 64); name != "" && !slices.Contains(acc.Groups, name) {
					acc.Groups = append(acc.Groups, name)
				}
			}
			out.Accounts = append(out.Accounts, acc)
		}
		if len(p.Items) == 0 || int64(page*channelPageSize) >= p.Total {
			out.ReportMeta = c.Meta(version)
			return out, nil
		}
	}
	out.ReportMeta, out.Truncated = c.Meta(version), true
	return out, nil
}

// 严禁进入白名单的高危路径（批量读/删/改令牌、渠道密钥、写配置等），由测试断言；单令牌 reveal 仅限托管轮换。
var neverReachable = []connector.Endpoint{
	{Method: http.MethodPost, Path: "/api/token/batch/keys"},
	{Method: http.MethodPost, Path: "/api/token/batch"},
	{Method: http.MethodPut, Path: "/api/token/"},
	{Method: http.MethodGet, Path: "/api/token/"},
	{Method: http.MethodGet, Path: "/api/token/1"},
	{Method: http.MethodPost, Path: "/api/token/x/key"},
	{Method: http.MethodPost, Path: "/api/user/access_tokens"},
	{Method: http.MethodPost, Path: "/api/channel/1/key"},
	{Method: http.MethodGet, Path: "/api/channel/1"},
	{Method: http.MethodPost, Path: ChannelsPath},
	{Method: http.MethodPut, Path: ChannelsPath},
	{Method: http.MethodPost, Path: "/api/prefill_group/"},
	{Method: http.MethodPut, Path: "/api/option/"},
	{Method: http.MethodGet, Path: "/api/option/"},
	{Method: http.MethodGet, Path: "/api/user/"},
	{Method: http.MethodGet, Path: "/api/log/export"},
}

func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }
