package domain

import (
	"errors"
	"math/big"
	"testing"
)

func TestModelPriceNormalize(t *testing.T) {
	tests := []struct {
		name    string
		in      ModelPrice
		want    ModelPrice
		wantErr string
	}{
		{
			name: "defaults currency and canonicalizes amounts",
			in:   ModelPrice{InputPerMTok: "003.000", OutputPerMTok: "15", CacheReadPerMTok: "0.30", CacheWritePerMTok: " 3.75 "},
			want: ModelPrice{Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15", CacheReadPerMTok: "0.3", CacheWritePerMTok: "3.75"},
		},
		{
			name:    "non USD currency",
			in:      ModelPrice{Currency: "cny", InputPerMTok: "0", OutputPerMTok: "0.0000000001"},
			wantErr: "price.currency",
		},
		{name: "max price", in: ModelPrice{InputPerMTok: "1000000", OutputPerMTok: "1"}, want: ModelPrice{Currency: "USD", InputPerMTok: "1000000", OutputPerMTok: "1"}},
		{name: "input required", in: ModelPrice{OutputPerMTok: "1"}, wantErr: "price.input_per_mtok"},
		{name: "output required", in: ModelPrice{InputPerMTok: "1"}, wantErr: "price.output_per_mtok"},
		{name: "negative", in: ModelPrice{InputPerMTok: "-1", OutputPerMTok: "1"}, wantErr: "price.input_per_mtok"},
		{name: "exponent", in: ModelPrice{InputPerMTok: "1e3", OutputPerMTok: "1"}, wantErr: "price.input_per_mtok"},
		{name: "too many fractional digits", in: ModelPrice{InputPerMTok: "1", OutputPerMTok: "0.00000000001"}, wantErr: "price.output_per_mtok"},
		{name: "above the cap", in: ModelPrice{InputPerMTok: "1000000.01", OutputPerMTok: "1"}, wantErr: "price.input_per_mtok"},
		{name: "bad cache read", in: ModelPrice{InputPerMTok: "1", OutputPerMTok: "1", CacheReadPerMTok: "abc"}, wantErr: "price.cache_read_per_mtok"},
		{name: "bad cache write", in: ModelPrice{InputPerMTok: "1", OutputPerMTok: "1", CacheWritePerMTok: "1."}, wantErr: "price.cache_write_per_mtok"},
		{name: "bad currency", in: ModelPrice{Currency: "US$", InputPerMTok: "1", OutputPerMTok: "1"}, wantErr: "price.currency"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.Normalize()
			if tt.wantErr != "" {
				var fe *GatewayFieldError
				if !errors.As(err, &fe) || fe.Field != tt.wantErr || !errors.Is(err, ErrInvalidModelGateway) {
					t.Fatalf("want error on %s, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestEstimateLLMCost(t *testing.T) {
	sonnet := &ModelPrice{Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15", CacheReadPerMTok: "0.3", CacheWritePerMTok: "3.75"}
	noCache := &ModelPrice{Currency: "USD", InputPerMTok: "2.5", OutputPerMTok: "10"}
	tiny := &ModelPrice{Currency: "USD", InputPerMTok: "0.0000000005", OutputPerMTok: "0.0000000015"}
	estimated := func(currency, amount string) LLMCost {
		return LLMCost{Status: LLMCostEstimated, Source: LLMCostSourceCatalog, Currency: currency, Amount: amount}
	}
	unpriced := LLMCost{Status: LLMCostUnpriced}
	tests := []struct {
		name   string
		price  *ModelPrice
		usage  string
		tokens LLMTokens
		want   LLMCost
	}{
		{name: "no price is unpriced, not zero", price: nil, usage: LLMUsageComplete, tokens: LLMTokens{Input: 1000}, want: unpriced},
		{name: "unknown usage is unpriced", price: sonnet, usage: LLMUsageUnknown, want: unpriced},
		{name: "empty usage status is unpriced", price: sonnet, usage: "", want: unpriced},
		{name: "input and output", price: sonnet, usage: LLMUsageComplete, tokens: LLMTokens{Input: 1000, Output: 500}, want: estimated("USD", "0.0105")},
		{
			name: "cache read and write", price: sonnet, usage: LLMUsageComplete,
			tokens: LLMTokens{Input: 100, Output: 200, CacheRead: 10_000, CacheWrite: 2000},
			want:   estimated("USD", "0.0138"),
		},
		{name: "partial usage is estimated from the reported tokens", price: sonnet, usage: LLMUsagePartial, tokens: LLMTokens{Output: 1}, want: estimated("USD", "0.000015")},
		{name: "cache tokens without a cache price are unpriced", price: noCache, usage: LLMUsageComplete, tokens: LLMTokens{Input: 10, CacheRead: 1}, want: unpriced},
		{name: "cache write without a price is unpriced", price: noCache, usage: LLMUsageComplete, tokens: LLMTokens{CacheWrite: 5}, want: unpriced},
		{name: "no cache tokens need no cache price", price: noCache, usage: LLMUsageComplete, tokens: LLMTokens{Input: 1_000_000, Output: 1_000_000}, want: estimated("USD", "12.5")},
		{name: "zero tokens cost zero", price: sonnet, usage: LLMUsageComplete, want: estimated("USD", "0")},
		{name: "rounds below the scale to zero", price: tiny, usage: LLMUsageComplete, tokens: LLMTokens{Input: 1, Output: 3}, want: estimated("USD", "0")},
		{name: "keeps twelve fractional digits", price: tiny, usage: LLMUsageComplete, tokens: LLMTokens{Input: 1000, Output: 1000}, want: estimated("USD", "0.000000000002")},
		{
			name: "half rounds away from zero", price: &ModelPrice{Currency: "USD", InputPerMTok: "0.0000000002", OutputPerMTok: "0"},
			usage: LLMUsageComplete, tokens: LLMTokens{Input: 2500}, want: estimated("USD", "0.000000000001"),
		},
		{
			name: "large volume stays exact", price: &ModelPrice{Currency: "USD", InputPerMTok: "1000000", OutputPerMTok: "0.0000000001"},
			usage: LLMUsageComplete, tokens: LLMTokens{Input: 9_000_000_000, Output: 10_000},
			want: estimated("USD", "9000000000.000000000001"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := EstimateLLMCost(tt.price, tt.usage, tt.tokens)
			if err != nil || got != tt.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
	if _, err := EstimateLLMCost(sonnet, LLMUsageComplete, LLMTokens{Input: -1}); !errors.Is(err, ErrInvalidLLMRequest) {
		t.Fatalf("negative tokens: %v", err)
	}
	if _, err := EstimateLLMCost(&ModelPrice{Currency: "USD", InputPerMTok: "x", OutputPerMTok: "1"}, LLMUsageComplete, LLMTokens{Input: 1}); !errors.Is(err, ErrInvalidPrice) {
		t.Fatalf("corrupt price: %v", err)
	}
	// 1h cache write pricing: splits CacheWrite into 5m (CacheWrite - CacheWrite1h) and 1h (CacheWrite1h).
	sonnet1h := &ModelPrice{Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15", CacheReadPerMTok: "0.3", CacheWritePerMTok: "3.75", CacheWrite1hPerMTok: "6"}
	got1h, err := EstimateLLMCost(sonnet1h, LLMUsageComplete, LLMTokens{CacheWrite: 1_000_000, CacheWrite1h: 250_000})
	// 750k * 3.75/1M + 250k * 6/1M = 2.8125 + 1.5 = 4.3125
	if err != nil || got1h.Amount != "4.3125" {
		t.Fatalf("1h tier split = %+v, err=%v; want 4.3125", got1h, err)
	}
	// When CacheWrite1hPerMTok is omitted, 1h tokens fall back to CacheWritePerMTok instead of flipping unpriced.
	gotFallback, err := EstimateLLMCost(sonnet, LLMUsageComplete, LLMTokens{CacheWrite: 1_000_000, CacheWrite1h: 250_000})
	if err != nil || gotFallback.Amount != "3.75" {
		t.Fatalf("1h fallback = %+v, err=%v; want 3.75", gotFallback, err)
	}
	// When an upstream/plugin reports CacheWrite1h > CacheWrite, clamp to CacheWrite so the billing row is never dropped.
	gotClamped, err := EstimateLLMCost(sonnet1h, LLMUsageComplete, LLMTokens{CacheWrite: 1_000_000, CacheWrite1h: 1_500_000})
	if err != nil || gotClamped.Amount != "6" {
		t.Fatalf("clamped 1h cost = %+v, err=%v; want 6", gotClamped, err)
	}
	scaled := sonnet1h.Scale(2, false)
	if scaled.CacheWrite1hPerMTok != "12" {
		t.Fatalf("Scale did not scale CacheWrite1hPerMTok: %+v", scaled)
	}
}

func TestFormatDecimal(t *testing.T) {
	for in, want := range map[string]string{"0": "0", "1.50": "1.5", "100": "100", "0.0000000000004": "0", "-0.0000000000004": "0"} {
		r, _ := new(big.Rat).SetString(in)
		if got := FormatDecimal(r, LLMCostScale); got != want {
			t.Errorf("FormatDecimal(%s) = %s, want %s", in, got, want)
		}
	}
}
