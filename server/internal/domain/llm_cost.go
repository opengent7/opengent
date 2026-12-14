package domain

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// unpriced 金额必须为空（落库 NULL），严禁当作 0。
const (
	LLMCostEstimated         = "estimated"
	LLMCostUnpriced          = "unpriced"
	LLMCostSubscription      = "subscription"
	LLMCostSourceCatalog     = "catalog_estimate"
	DefaultCostCurrency      = "USD"
	LLMCostScale             = 12
	MaxPriceScale            = 10
	PriceSourceManual        = "manual"
	PriceSourceCatalog       = "catalog"
	DefaultProviderPriceRate = 1.0
	MaxProviderPriceRate     = 100.0
)

var maxPricePerMTok = big.NewRat(1_000_000, 1)

var (
	priceRe    = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,10})?$`)
	perMillion = big.NewRat(1_000_000, 1)
)

// 每百万 Token 定点价；缺缓存价时含缓存请求记 unpriced 不猜价；四类 Token 互不包含（缓存已从输入扣除）。
type ModelPrice struct {
	Currency            string `json:"currency"`
	InputPerMTok        string `json:"input_per_mtok"`
	OutputPerMTok       string `json:"output_per_mtok"`
	CacheReadPerMTok    string `json:"cache_read_per_mtok,omitempty"`
	CacheWritePerMTok   string `json:"cache_write_per_mtok,omitempty"`
	CacheWrite1hPerMTok string `json:"cache_write_1h_per_mtok,omitempty"`
}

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
	if p.CacheWrite1hPerMTok, err = normalizePrice("price.cache_write_1h_per_mtok", p.CacheWrite1hPerMTok, false); err != nil {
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

// 按半数远离零四舍五入到最多 scale 位小数并去尾零。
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

type LLMTokens struct {
	Input, Output, CacheRead, CacheWrite int64
	// CacheWrite1h is a subset of CacheWrite billed at the 1h tier when configured.
	CacheWrite1h int64
}

// unpriced 时 Source / Currency / Amount 必须全为空。
type LLMCost struct {
	Status, Source, Currency, Amount string
}

var ErrInvalidPrice = errors.New("invalid model price")

func EstimateLLMCost(price *ModelPrice, usageStatus string, t LLMTokens) (LLMCost, error) {
	unpriced := LLMCost{Status: LLMCostUnpriced}
	if price == nil || (usageStatus != LLMUsageComplete && usageStatus != LLMUsagePartial) {
		return unpriced, nil
	}
	if t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite < 0 || t.CacheWrite1h < 0 {
		return unpriced, ErrInvalidLLMRequest
	}
	cacheWrite1h := min(t.CacheWrite1h, t.CacheWrite)
	cacheWrite5m := t.CacheWrite - cacheWrite1h
	effWrite1h := price.CacheWrite1hPerMTok
	if effWrite1h == "" {
		effWrite1h = price.CacheWritePerMTok
	}
	if (t.CacheRead > 0 && price.CacheReadPerMTok == "") ||
		(cacheWrite5m > 0 && price.CacheWritePerMTok == "") ||
		(cacheWrite1h > 0 && effWrite1h == "") {
		return unpriced, nil
	}
	total := new(big.Rat)
	for _, part := range []struct {
		n     int64
		price string
	}{
		{t.Input, price.InputPerMTok},
		{t.Output, price.OutputPerMTok},
		{t.CacheRead, price.CacheReadPerMTok},
		{cacheWrite5m, price.CacheWritePerMTok},
		{cacheWrite1h, effWrite1h},
	} {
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

func ValidateProviderPriceRate(rate float64) error {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > MaxProviderPriceRate {
		return gatewayErr("price_rate", fmt.Sprintf("must be between 0 and %g", MaxProviderPriceRate))
	}
	return nil
}

func ZeroModelPrice() ModelPrice {
	return ModelPrice{
		Currency:            DefaultCostCurrency,
		InputPerMTok:        "0",
		OutputPerMTok:       "0",
		CacheReadPerMTok:    "0",
		CacheWritePerMTok:   "0",
		CacheWrite1hPerMTok: "0",
	}
}

// Scale applies a provider's price_rate multiplier and count_free override to a normalized ModelPrice.
func (p ModelPrice) Scale(rate float64, countFree bool) ModelPrice {
	if countFree {
		out := p
		if out.Currency == "" {
			out.Currency = DefaultCostCurrency
		}
		out.InputPerMTok = "0"
		out.OutputPerMTok = "0"
		out.CacheReadPerMTok = "0"
		out.CacheWritePerMTok = "0"
		out.CacheWrite1hPerMTok = "0"
		return out
	}
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate == 1 {
		return p
	}
	factor, ok := new(big.Rat).SetString(strconv.FormatFloat(rate, 'f', 4, 64))
	if !ok {
		return p
	}
	scaleField := func(s string) string {
		if s == "" {
			return ""
		}
		r, ok := new(big.Rat).SetString(s)
		if !ok {
			return s
		}
		r.Mul(r, factor)
		if r.Cmp(maxPricePerMTok) > 0 {
			r.Set(maxPricePerMTok)
		}
		return FormatDecimal(r, MaxPriceScale)
	}
	return ModelPrice{
		Currency:            p.Currency,
		InputPerMTok:        scaleField(p.InputPerMTok),
		OutputPerMTok:       scaleField(p.OutputPerMTok),
		CacheReadPerMTok:    scaleField(p.CacheReadPerMTok),
		CacheWritePerMTok:   scaleField(p.CacheWritePerMTok),
		CacheWrite1hPerMTok: scaleField(p.CacheWrite1hPerMTok),
	}
}
