package service

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelPriceScaleAndValidateRate(t *testing.T) {
	if err := domain.ValidateProviderPriceRate(0); err != nil {
		t.Fatalf("rate=0 should be valid: %v", err)
	}
	if err := domain.ValidateProviderPriceRate(0.5); err != nil {
		t.Fatalf("rate=0.5 should be valid: %v", err)
	}
	if err := domain.ValidateProviderPriceRate(100); err != nil {
		t.Fatalf("rate=100 should be valid: %v", err)
	}
	for _, bad := range []float64{-0.1, 100.1, math.NaN(), math.Inf(1)} {
		if err := domain.ValidateProviderPriceRate(bad); err == nil {
			t.Fatalf("rate=%v should be rejected", bad)
		}
	}

	base := domain.ModelPrice{
		Currency:          "USD",
		InputPerMTok:      "3",
		OutputPerMTok:     "15",
		CacheReadPerMTok:  "0.3",
		CacheWritePerMTok: "3.75",
	}
	half := base.Scale(0.5, false)
	if half.InputPerMTok != "1.5" || half.OutputPerMTok != "7.5" || half.CacheReadPerMTok != "0.15" || half.CacheWritePerMTok != "1.875" {
		t.Fatalf("unexpected half-scaled price: %+v", half)
	}
	free := base.Scale(2.0, true)
	if free.InputPerMTok != "0" || free.OutputPerMTok != "0" || free.CacheReadPerMTok != "0" || free.CacheWritePerMTok != "0" {
		t.Fatalf("count_free must zero all prices: %+v", free)
	}
}

func TestEnrichCatalogFromModelsDev(t *testing.T) {
	spec := domain.CatalogEntrySpec{
		BackendModel: "claude-sonnet-4-5",
		ModelSlug:    "claude-sonnet-4-5",
		DisplayName:  "claude-sonnet-4-5",
		Protocols:    []string{domain.GatewayProtocolAnthropic},
	}
	gotSpec, gotPrice, gotRaw, src := enrichCatalogFromModelsDev(spec, "anthropic", nil, nil, false)
	if src != domain.PriceSourceCatalog {
		t.Fatalf("expected catalog price source, got %q", src)
	}
	if gotPrice == nil || len(gotRaw) == 0 {
		t.Fatal("expected models.dev price to be auto-populated")
	}
	if gotSpec.ContextTokens <= 0 {
		t.Fatalf("expected context_tokens > 0, got %d", gotSpec.ContextTokens)
	}

	// Admin-supplied price must not be overwritten.
	manual := &domain.ModelPrice{Currency: "USD", InputPerMTok: "1", OutputPerMTok: "2"}
	manualRaw, _ := json.Marshal(manual)
	_, gotPrice2, _, src2 := enrichCatalogFromModelsDev(spec, "anthropic", manual, manualRaw, false)
	if src2 != domain.PriceSourceManual || gotPrice2 == nil || gotPrice2.InputPerMTok != "1" {
		t.Fatalf("manual price should be preserved: src=%q price=%+v", src2, gotPrice2)
	}

	// Explicit clearPrice suppresses auto-fill.
	_, gotPrice3, _, src3 := enrichCatalogFromModelsDev(spec, "anthropic", nil, nil, true)
	if src3 != domain.PriceSourceManual || gotPrice3 != nil {
		t.Fatalf("clearPrice should suppress auto-fill: src=%q price=%+v", src3, gotPrice3)
	}
}

func TestEntryPriceRateAndCountFree(t *testing.T) {
	raw, _ := json.Marshal(domain.ModelPrice{Currency: "USD", InputPerMTok: "2", OutputPerMTok: "8", CacheReadPerMTok: "0.2"})
	var halfNum pgtype.Numeric
	if err := halfNum.Scan("0.5000"); err != nil {
		t.Fatal(err)
	}
	row := sqlc.ListModelRouteCatalogEntriesRow{ID: "mce_1", PriceSnapshot: raw}
	snap := entryPrice(row, halfNum, false)
	blended, cacheRead, ok := blendedPricePerMillion(snap)
	if !ok || blended != 5 || cacheRead != 0.1 {
		t.Fatalf("half rate blended=(%v, %v, %v), want (5, 0.1, true)", blended, cacheRead, ok)
	}

	// count_free yields $0 even when catalog entry has no stored price.
	unpricedRow := sqlc.ListModelRouteCatalogEntriesRow{ID: "mce_2"}
	freeSnap := entryPrice(unpricedRow, pgtype.Numeric{}, true)
	blendedFree, cacheFree, okFree := blendedPricePerMillion(freeSnap)
	if !okFree || blendedFree != 0 || cacheFree != 0 {
		t.Fatalf("count_free unpriced=(%v, %v, %v), want (0, 0, true)", blendedFree, cacheFree, okFree)
	}
}

type execScopeStore struct{ scopeStore }

func (s *execScopeStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	s.scopes = append(s.scopes, sc)
	if s.err != nil {
		return s.err
	}
	return fn(nil)
}

func TestLookupCatalogMetadataWithURLHintAndCapabilities(t *testing.T) {
	st := &execScopeStore{}
	s := NewModelGatewayService(st, nil, nil)
	got, err := s.LookupCatalogMetadata(gatewayCtx("tenant_admin"), "claude-sonnet-4-5", "https://api.anthropic.com")
	if err != nil {
		t.Fatalf("LookupCatalogMetadata: %v", err)
	}
	if !got.Found {
		t.Fatal("expected claude-sonnet-4-5 to be found via URL provider_hint")
	}
	if got.ContextTokens == nil || *got.ContextTokens <= 0 {
		t.Fatalf("expected positive context_tokens, got %v", got.ContextTokens)
	}
	if got.OutputTokens == nil || *got.OutputTokens <= 0 {
		t.Fatalf("expected positive output_tokens, got %v", got.OutputTokens)
	}
	if got.Reasoning == nil || got.ToolCall == nil || got.Vision == nil {
		t.Fatalf("expected capability flags to be populated: %+v", got)
	}
}
