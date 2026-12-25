package service

import (
	"math"
	"testing"
	"time"
)

func TestBudgetValidationAndNumericHelpers(t *testing.T) {
	negF := -0.01
	if err := validateBudgetUSDBounded("budget_usd_daily", &negF, maxBudgetUSDDaily); err == nil {
		t.Fatal("expected negative USD budget rejected")
	}
	nanF := math.NaN()
	if err := validateBudgetUSDBounded("budget_usd_daily", &nanF, maxBudgetUSDDaily); err == nil {
		t.Fatal("expected NaN USD budget rejected")
	}
	bigF := maxBudgetUSDDaily + 1
	if err := validateBudgetUSDBounded("budget_usd_daily", &bigF, maxBudgetUSDDaily); err == nil {
		t.Fatal("expected oversized daily USD budget rejected")
	}
	tinyF := 0.00001
	if err := validateBudgetUSDBounded("budget_usd_daily", &tinyF, maxBudgetUSDDaily); err == nil {
		t.Fatal("expected sub-0.0001 USD budget rejected instead of rounding to 0")
	}
	minOK := minBudgetUSD
	if err := validateBudgetUSDBounded("budget_usd_daily", &minOK, maxBudgetUSDDaily); err != nil {
		t.Fatalf("minBudgetUSD rejected: %v", err)
	}
	monthlyOK := maxBudgetUSDMonthly
	if err := validateBudgetUSDBounded("budget_usd_monthly", &monthlyOK, maxBudgetUSDMonthly); err != nil {
		t.Fatalf("maxBudgetUSDMonthly rejected: %v", err)
	}
	monthlyOver := maxBudgetUSDMonthly + 1
	if err := validateBudgetUSDBounded("budget_usd_monthly", &monthlyOver, maxBudgetUSDMonthly); err == nil {
		t.Fatal("expected oversized monthly USD budget rejected")
	}
	okF := 12.5
	if err := validateBudgetUSDBounded("budget_usd_daily", &okF, maxBudgetUSDDaily); err != nil {
		t.Fatalf("valid USD budget rejected: %v", err)
	}

	zeroF := 0.0
	nZero, err := float64OptNumeric(&zeroF)
	if err != nil || nZero.Valid {
		t.Fatalf("0 USD should produce NULL numeric, got (%+v, %v)", nZero, err)
	}
	nVal, err := float64OptNumeric(&okF)
	if err != nil || !nVal.Valid {
		t.Fatalf("12.5 USD should produce valid numeric, got (%+v, %v)", nVal, err)
	}
	got := numericOptFloat64(nVal)
	if got == nil || math.Abs(*got-12.5) > 1e-6 {
		t.Fatalf("roundtrip numeric = %v, want 12.5", got)
	}

	negTok := int64(-1)
	if err := validateBudgetTokens("budget_tokens_daily", &negTok); err == nil {
		t.Fatal("expected negative tokens rejected")
	}
	overConc := int32(maxKeyConcurrency + 1)
	if err := validateMaxConcurrency("max_concurrency", &overConc); err == nil {
		t.Fatal("expected oversized concurrency rejected")
	}

	day, month := utcBudgetWindowStarts(time.Date(2026, 12, 8, 17, 45, 0, 0, time.FixedZone("UTC+8", 8*3600)))
	if day.Time.Format(time.RFC3339) != "2026-12-08T00:00:00Z" {
		t.Fatalf("dayStart = %s, want 2026-12-08T00:00:00Z", day.Time.Format(time.RFC3339))
	}
	if month.Time.Format(time.RFC3339) != "2026-12-01T00:00:00Z" {
		t.Fatalf("monthStart = %s, want 2026-12-01T00:00:00Z", month.Time.Format(time.RFC3339))
	}
}
