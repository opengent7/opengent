package domain

import (
	"errors"
	"math/big"
	"regexp"
	"strings"
)

// LLM 用量的费用状态（llm_usage_events.cost_status，plan-model-gateway-plugins.md §5.4）。阶段 3 只产生 estimated 与 unpriced：
// estimated 是按模型目录条目的价格快照估算的内部成本（不是供应商账单，不用于结算）；unpriced 是没有价格、没有报告用量或缺少
// 所需的缓存价格，金额为空（不能当作 0）。priced（后端计价）与 quota（订阅配额）留给外部插件的对账。
const (
	// LLMCostEstimated 表示按模型目录价格估算的内部费用，不能作为供应商账单。
	LLMCostEstimated = "estimated"
	// LLMCostUnpriced 表示缺少价格或用量，费用未知而非零。
	LLMCostUnpriced = "unpriced"
	// LLMCostSourceCatalog 是 estimated 的来源：模型目录条目的价格快照。
	LLMCostSourceCatalog = "catalog_estimate"
	// DefaultCostCurrency 是价格没有写币种时的币种（§11 第 7 项：默认 USD）。
	DefaultCostCurrency = "USD"
	// LLMCostScale 是费用金额保留的小数位数（四舍五入，半数远离零）。价格按每百万 Token 计，最多 MaxPriceScale 位小数。
	LLMCostScale = 12
	// MaxPriceScale 是每百万 Token 价格最多的小数位数。
	MaxPriceScale = 10
)

// maxPricePerMTok 是每百万 Token 价格的上限（防止误填，例如把单价填成总价）。
var maxPricePerMTok = big.NewRat(1_000_000, 1)

var (
	priceRe    = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,10})?$`)
	perMillion = big.NewRat(1_000_000, 1)
)

// ModelPrice 是模型目录条目的价格（model_catalog_entries.price_snapshot）：每百万 Token 的十进制金额（字符串，定点数，
// 不用浮点）。输入与输出价格必填；缓存读写价格可省略，省略时有缓存 Token 的请求不计价（unpriced），不按输入价格猜测。
// 四类 Token 互不包含（meter 已把缓存 Token 从输入中扣除）。
type ModelPrice struct {
	Currency          string `json:"currency"`
	InputPerMTok      string `json:"input_per_mtok"`
	OutputPerMTok     string `json:"output_per_mtok"`
	CacheReadPerMTok  string `json:"cache_read_per_mtok,omitempty"`
	CacheWritePerMTok string `json:"cache_write_per_mtok,omitempty"`
}

// Normalize 校验价格并规整为规范形式：币种只接受 USD（忽略大小写，省略也为 USD）；金额为非负十进制，最多 7 位整数与
// MaxPriceScale 位小数、不超过每百万 Token 1,000,000，去掉多余的前导零与末尾零。
func (p ModelPrice) Normalize() (ModelPrice, error) {
	p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
	if p.Currency == "" {
		p.Currency = DefaultCostCurrency
	}
	if p.Currency != DefaultCostCurrency {
		return p, gatewayErr("price.currency", "must be USD")
	}
	var err error
	if p.InputPerMTok, err = normalizePrice("price.input_per_mtok", p.InputPerMTok, true); err != nil {
		return p, err
	}
	if p.OutputPerMTok, err = normalizePrice("price.output_per_mtok", p.OutputPerMTok, true); err != nil {
		return p, err
	}
	if p.CacheReadPerMTok, err = normalizePrice("price.cache_read_per_mtok", p.CacheReadPerMTok, false); err != nil {
		return p, err
	}
	if p.CacheWritePerMTok, err = normalizePrice("price.cache_write_per_mtok", p.CacheWritePerMTok, false); err != nil {
		return p, err
	}
	return p, nil
}

func normalizePrice(field, s string, required bool) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		if required {
			return "", gatewayErr(field, "is required")
		}
		return "", nil
	}
	if !priceRe.MatchString(s) {
		return "", gatewayErr(field, "must be a non-negative decimal with at most 10 fractional digits")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Cmp(maxPricePerMTok) > 0 {
		return "", gatewayErr(field, "must not exceed 1000000 per million tokens")
	}
	return FormatDecimal(r, MaxPriceScale), nil
}

// FormatDecimal 把有理数格式化为最多 scale 位小数的十进制字符串（四舍五入，半数远离零），去掉末尾的零。
func FormatDecimal(r *big.Rat, scale int) string {
	s := r.FloatString(scale)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

// LLMTokens 是一个请求报告的 Token（四类互不包含）。
type LLMTokens struct {
	Input, Output, CacheRead, CacheWrite int64
}

// LLMCost 是一个请求的费用：Status 为 estimated 时 Amount 是 LLMCostScale 位以内的十进制金额、Currency 与 Source 非空；
// unpriced 时三者都为空。
type LLMCost struct {
	Status, Source, Currency, Amount string
}

// ErrInvalidPrice 表示价格快照无法解析（只会出现在被绕过校验写入的数据上）。
var ErrInvalidPrice = errors.New("invalid model price")

// EstimateLLMCost 按价格快照估算一个请求的费用：price 为 nil（目录条目没有价格）、用量未报告（usage_status = unknown）、
// 或有缓存读 / 写 Token 却没有对应价格时为 unpriced；否则为四类 Token × 每百万 Token 价格 / 1,000,000 之和，保留
// LLMCostScale 位小数。partial 用量（回复中途结束）按已报告的 Token 估算。
func EstimateLLMCost(price *ModelPrice, usageStatus string, t LLMTokens) (LLMCost, error) {
	unpriced := LLMCost{Status: LLMCostUnpriced}
	if price == nil || (usageStatus != LLMUsageComplete && usageStatus != LLMUsagePartial) {
		return unpriced, nil
	}
	if t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite < 0 {
		return unpriced, ErrInvalidLLMRequest
	}
	if (t.CacheRead > 0 && price.CacheReadPerMTok == "") || (t.CacheWrite > 0 && price.CacheWritePerMTok == "") {
		return unpriced, nil
	}
	total := new(big.Rat)
	for _, part := range []struct {
		n     int64
		price string
	}{{t.Input, price.InputPerMTok}, {t.Output, price.OutputPerMTok}, {t.CacheRead, price.CacheReadPerMTok}, {t.CacheWrite, price.CacheWritePerMTok}} {
		if part.n == 0 {
			continue
		}
		r, ok := new(big.Rat).SetString(part.price)
		if !ok || r.Sign() < 0 {
			return unpriced, ErrInvalidPrice
		}
		total.Add(total, r.Mul(r, new(big.Rat).SetInt64(part.n)))
	}
	if price.Currency != DefaultCostCurrency {
		return unpriced, ErrInvalidPrice
	}
	total.Quo(total, perMillion)
	return LLMCost{
		Status: LLMCostEstimated, Source: LLMCostSourceCatalog, Currency: price.Currency,
		Amount: FormatDecimal(total, LLMCostScale),
	}, nil
}
