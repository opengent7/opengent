package litellm

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 只读 inference 级别端点（使用推理 Key 自身身份，不传递 master key，不读取其他 Key 或请求正文）。
const (
	// KeyInfoPath 读取当前推理 Key 的预算、已用金额、过期时间与封禁状态。
	KeyInfoPath = "/key/info"
	// ModelInfoPath 读取当前推理 Key 可见模型的 Token 单价（不解码 litellm_params）。
	ModelInfoPath = "/model/info"
	// VersionHeader 是 LiteLLM Proxy 可选上报后端版本的响应头。
	VersionHeader = "X-LiteLLM-Version"
)

// ManagementEndpoints 是 LiteLLM Proxy 管理客户端的严格方法+路径白名单。
var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: KeyInfoPath},
	{Method: http.MethodGet, Path: ModelInfoPath},
}

// neverReachable 是永远不得进入白名单的 LiteLLM 管理/写操作/日志/凭据端点（测试断言它们全部被拒绝）。
var neverReachable = []connector.Endpoint{
	{Method: http.MethodPost, Path: "/key/generate"},
	{Method: http.MethodPost, Path: "/key/delete"},
	{Method: http.MethodPost, Path: "/key/update"},
	{Method: http.MethodGet, Path: "/spend/logs"},
	{Method: http.MethodGet, Path: "/global/spend/logs"},
	{Method: http.MethodGet, Path: "/user/info"},
	{Method: http.MethodPost, Path: "/user/new"},
	{Method: http.MethodPost, Path: "/model/new"},
	{Method: http.MethodPost, Path: "/model/delete"},
	{Method: http.MethodPost, Path: "/config/update"},
	{Method: http.MethodGet, Path: "/credentials"},
}

// NeverReachable 返回永远不可达的管理端点（供单元测试断言白名单边界）。
func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }

// readQuota 读取当前推理 Key 的预算、已用金额与重置窗口（GET /key/info）。
// 严格只解码白名单数值与状态字段；key、user_id、team_id、metadata、aliases 等一律丢弃。
func readQuota(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendQuota, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet,
		Path:   KeyInfoPath,
		Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return modelgateway.BackendQuota{}, err
	}
	var body struct {
		Info *struct {
			Spend          *json.Number `json:"spend"`
			MaxBudget      *json.Number `json:"max_budget"`
			BudgetDuration string       `json:"budget_duration"`
			BudgetResetAt  string       `json:"budget_reset_at"`
			Expires        string       `json:"expires"`
			Blocked        bool         `json:"blocked"`
		} `json:"info"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body.Info == nil {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	info := body.Info
	spendRat, spendOK := parseNonNegativeRat(info.Spend)
	if info.Spend != nil && !spendOK {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	if !spendOK {
		spendRat = new(big.Rat)
	}

	q := modelgateway.BackendQuota{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)),
		Scope:      modelgateway.QuotaScopeKey,
		Unit:       modelgateway.UnitUSD,
		Used:       formatRatDecimal(spendRat, 10),
	}

	var exhausted bool
	if info.MaxBudget == nil {
		q.Unlimited = true
	} else {
		limitRat, ok := parseNonNegativeRat(info.MaxBudget)
		if !ok {
			return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
		}
		q.Unlimited = false
		q.Limit = formatRatDecimal(limitRat, 10)
		rem := new(big.Rat).Sub(limitRat, spendRat)
		if rem.Sign() <= 0 {
			rem = new(big.Rat)
			exhausted = true
		}
		q.Remaining = formatRatDecimal(rem, 10)
	}

	q.ExpiresAt = parseTimestampUTC(info.Expires)
	switch {
	case info.Blocked:
		q.KeyStatus = modelgateway.KeyStatusDisabled
	case q.ExpiresAt != nil && !q.ExpiresAt.After(c.Now()):
		q.KeyStatus = modelgateway.KeyStatusExpired
	case exhausted:
		q.KeyStatus = modelgateway.KeyStatusExhausted
	default:
		q.KeyStatus = modelgateway.KeyStatusActive
	}

	if win := modelgateway.CleanLabel(info.BudgetDuration, 16); win != "" {
		q.Windows = append(q.Windows, modelgateway.QuotaWindow{
			Window:    win,
			Limit:     q.Limit,
			Used:      q.Used,
			Remaining: q.Remaining,
			ResetAt:   parseTimestampUTC(info.BudgetResetAt),
		})
	}
	return q, nil
}

var oneMillion = big.NewRat(1_000_000, 1)

// readPricing 读取当前推理 Key 可见模型的 Token 单价（GET /model/info）。
// 仅解码 model_name 与 model_info 中的 4 个 Token 费率字段；绝不解码 litellm_params（可能含上游地址或凭据引用）。
// 输出按百万 Token 美元口径投影到 ModelPricing（BillingScope = "usd_per_million_tokens"）。
func readPricing(ctx context.Context, c *connector.ManagementClient, t modelgateway.ManagementTarget) (modelgateway.BackendPricing, error) {
	res, err := c.Do(ctx, t.BaseURL, connector.ManagementRequest{
		Method: http.MethodGet,
		Path:   ModelInfoPath,
		Header: connector.BearerHeader(t.Credential),
	})
	if err != nil {
		return modelgateway.BackendPricing{}, err
	}
	var body struct {
		Data []struct {
			ModelName string `json:"model_name"`
			ModelInfo *struct {
				InputCostPerToken         *json.Number `json:"input_cost_per_token"`
				OutputCostPerToken        *json.Number `json:"output_cost_per_token"`
				CacheReadInputTokenCost   *json.Number `json:"cache_read_input_token_cost"`
				CacheCreationInputTokCost *json.Number `json:"cache_creation_input_token_cost"`
			} `json:"model_info"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body.Data == nil {
		return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}

	out := modelgateway.BackendPricing{
		ReportMeta:   c.Meta(res.Header.Get(VersionHeader)),
		BillingScope: "usd_per_million_tokens",
		Multipliers:  []modelgateway.RateMultiplier{},
		Models:       []modelgateway.ModelPricing{},
	}
	byModel := make(map[string]modelgateway.ModelPricing, len(body.Data))
	for _, entry := range body.Data {
		name := modelgateway.CleanLabel(entry.ModelName, 256)
		if name == "" || entry.ModelInfo == nil {
			continue
		}
		if _, dup := byModel[name]; dup {
			continue
		}
		inRat, hasIn := parseNonNegativeRat(entry.ModelInfo.InputCostPerToken)
		outRat, hasOut := parseNonNegativeRat(entry.ModelInfo.OutputCostPerToken)
		if !hasIn && !hasOut {
			continue
		}
		p := modelgateway.ModelPricing{
			Model:       name,
			BillingMode: modelgateway.BillingModeRatio,
		}
		if hasIn {
			perM := new(big.Rat).Mul(inRat, oneMillion)
			p.ModelRatio = formatRatDecimal(perM, 6)
			if inRat.Sign() > 0 {
				if hasOut {
					p.CompletionRatio = formatRatDecimal(new(big.Rat).Quo(outRat, inRat), 6)
				}
				if cr, ok := parseNonNegativeRat(entry.ModelInfo.CacheReadInputTokenCost); ok {
					p.CacheRatio = formatRatDecimal(new(big.Rat).Quo(cr, inRat), 6)
				}
				if cw, ok := parseNonNegativeRat(entry.ModelInfo.CacheCreationInputTokCost); ok {
					p.CacheWriteRatio = formatRatDecimal(new(big.Rat).Quo(cw, inRat), 6)
				}
			}
		} else {
			p.ModelRatio = "0"
		}
		byModel[name] = p
	}

	names := make([]string, 0, len(byModel))
	for name := range byModel {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) > modelgateway.MaxPricedModels {
		names = names[:modelgateway.MaxPricedModels]
		out.ModelsTruncated = true
	}
	for _, name := range names {
		out.Models = append(out.Models, byModel[name])
	}
	return out, nil
}

func parseNonNegativeRat(n *json.Number) (*big.Rat, bool) {
	if n == nil {
		return nil, false
	}
	raw := modelgateway.Decimal(n.String())
	if raw == "" {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(raw)
	if !ok || r.Sign() < 0 {
		return nil, false
	}
	return r, true
}

func formatRatDecimal(r *big.Rat, precision int) string {
	if r == nil {
		return ""
	}
	s := r.FloatString(precision)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func parseTimestampUTC(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}
