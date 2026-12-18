package litellm

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

const (
	KeyInfoPath   = "/key/info"
	ModelInfoPath = "/model/info"
	VersionHeader = "X-LiteLLM-Version"

	maxDecimalExponent = 18
)

var (
	oneMillion          = big.NewRat(1_000_000, 1)
	maxDecimalMagnitude = big.NewRat(1_000_000_000_000, 1)
	maxPricingRatio     = big.NewRat(1_000_000_000, 1)
)

var ManagementEndpoints = []connector.Endpoint{
	{Method: http.MethodGet, Path: KeyInfoPath},
	{Method: http.MethodGet, Path: ModelInfoPath},
}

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

func NeverReachable() []connector.Endpoint { return slices.Clone(neverReachable) }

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
	spendRat, spendPresent, spendValid := parseOptionalNonNegativeRat(info.Spend)
	if !spendValid {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	if !spendPresent {
		spendRat = new(big.Rat)
	}

	q := modelgateway.BackendQuota{
		ReportMeta: c.Meta(res.Header.Get(VersionHeader)),
		Scope:      modelgateway.QuotaScopeKey,
		Unit:       modelgateway.UnitUSD,
		Used:       formatRatDecimal(spendRat, 10),
	}

	var exhausted bool
	limitRat, limitPresent, limitValid := parseOptionalNonNegativeRat(info.MaxBudget)
	if !limitValid {
		return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
	}
	if !limitPresent {
		q.Unlimited = true
	} else {
		q.Unlimited = false
		q.Limit = formatRatDecimal(limitRat, 10)
		rem := new(big.Rat).Sub(limitRat, spendRat)
		if rem.Sign() <= 0 {
			rem = new(big.Rat)
			exhausted = true
		}
		q.Remaining = formatRatDecimal(rem, 10)
	}

	if strings.TrimSpace(info.Expires) != "" {
		exp := parseTimestampUTC(info.Expires)
		if exp == nil {
			return modelgateway.BackendQuota{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
		}
		q.ExpiresAt = exp
	}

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
	byModel := make(map[string]modelgateway.ModelPricing, min(len(body.Data), modelgateway.MaxPricedModels))
	for _, entry := range body.Data {
		name := modelgateway.CleanLabel(entry.ModelName, 256)
		if name == "" || entry.ModelInfo == nil {
			continue
		}
		if _, dup := byModel[name]; dup {
			continue
		}
		inRat, hasIn, inValid := parseOptionalNonNegativeRat(entry.ModelInfo.InputCostPerToken)
		outRat, hasOut, outValid := parseOptionalNonNegativeRat(entry.ModelInfo.OutputCostPerToken)
		crRat, hasCR, crValid := parseOptionalNonNegativeRat(entry.ModelInfo.CacheReadInputTokenCost)
		cwRat, hasCW, cwValid := parseOptionalNonNegativeRat(entry.ModelInfo.CacheCreationInputTokCost)
		if !inValid || !outValid || !crValid || !cwValid {
			return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
		}
		if !hasIn {
			continue
		}
		if inRat.Sign() == 0 && ((hasOut && outRat.Sign() > 0) || (hasCR && crRat.Sign() > 0) || (hasCW && cwRat.Sign() > 0)) {
			continue
		}
		if len(byModel) == modelgateway.MaxPricedModels {
			out.ModelsTruncated = true
			break
		}
		p := modelgateway.ModelPricing{
			Model:       name,
			BillingMode: modelgateway.BillingModeRatio,
		}
		perM := new(big.Rat).Mul(inRat, oneMillion)
		if perM.Cmp(maxDecimalMagnitude) > 0 {
			return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
		}
		p.ModelRatio = formatRatDecimal(perM, 6)
		if inRat.Sign() > 0 {
			if hasOut {
				ratio, ok := boundedRatio(outRat, inRat)
				if !ok {
					return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
				}
				p.CompletionRatio = ratio
			}
			if hasCR {
				ratio, ok := boundedRatio(crRat, inRat)
				if !ok {
					return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
				}
				p.CacheRatio = ratio
			}
			if hasCW {
				ratio, ok := boundedRatio(cwRat, inRat)
				if !ok {
					return modelgateway.BackendPricing{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.Status, nil)
				}
				p.CacheWriteRatio = ratio
			}
		}
		byModel[name] = p
	}

	names := make([]string, 0, len(byModel))
	for name := range byModel {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out.Models = append(out.Models, byModel[name])
	}
	return out, nil
}

func boundedRatio(num, den *big.Rat) (string, bool) {
	if den == nil || den.Sign() <= 0 {
		return "", false
	}
	q := new(big.Rat).Quo(num, den)
	if q.Cmp(maxPricingRatio) > 0 {
		return "", false
	}
	return formatRatDecimal(q, 6), true
}

func parseOptionalNonNegativeRat(n *json.Number) (*big.Rat, bool, bool) {
	if n == nil {
		return nil, false, true
	}
	s := strings.TrimSpace(n.String())
	if s == "" {
		return nil, false, true
	}
	raw := modelgateway.Decimal(s)
	if raw == "" || strings.HasPrefix(raw, "-") {
		return nil, true, false
	}
	if idx := strings.IndexAny(raw, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(raw[idx+1:])
		if err != nil || exp < -maxDecimalExponent || exp > maxDecimalExponent {
			return nil, true, false
		}
	}
	r, ok := new(big.Rat).SetString(raw)
	if !ok || r.Sign() < 0 || r.Cmp(maxDecimalMagnitude) > 0 {
		return nil, true, false
	}
	return r, true, true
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
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05.999999999",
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
