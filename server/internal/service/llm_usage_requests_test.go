package service

import (
	"math/big"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLLMUsageRequestRow(t *testing.T) {
	at := time.Date(2026, 10, 23, 2, 15, 4, 0, time.UTC)
	cost := pgtype.Numeric{Int: big.NewInt(276000), Exp: -7, Valid: true}
	base := sqlc.ListLLMUsageRequestsRow{
		EventID: "lrq_1", OccurredAt: pgtype.Timestamptz{Time: at, Valid: true}, ProjectID: "prj_1", UserID: "usr_1",
		RequestedModel: text("claude-slug"), ServedModel: text("claude-sonnet-4-5"),
		InputTokens: pgtype.Int8{Int64: 1200, Valid: true}, OutputTokens: pgtype.Int8{Int64: 640, Valid: true},
		CacheReadTokens: pgtype.Int8{Int64: 48000, Valid: true}, UsageStatus: "complete", Status: "succeeded",
		ErrorClass: "none", StatusCode: 200, ProtocolPath: "model_gateway", ClientProtocol: text("anthropic"),
		LatencyMs: 9820, FirstByteMs: pgtype.Int8{Int64: 820, Valid: true}, CostAmount: cost, CostCurrency: text("USD"),
		CostStatus: text("estimated"),
	}
	got, err := llmUsageRequest(base)
	if err != nil {
		t.Fatal(err)
	}
	if got.App != "claude_code" || got.ClientProtocol != "anthropic" || got.CostUSD != "0.0276" || got.CostStatus != "estimated" || got.TokensPerSecond == nil ||
		*got.TokensPerSecond != 640*1000.0/9000 || got.FirstByteMS == nil || *got.FirstByteMS != 820 || *got.InputTokens != 1200 ||
		*got.CacheReadTokens != 48000 || !got.OccurredAt.Equal(at) {
		t.Fatalf("row %+v", got)
	}

	subst := base
	subst.ProtocolPath, subst.ClientProtocol, subst.ProviderType = "models", pgtype.Text{}, text("anthropic")
	subst.InputTokens, subst.OutputTokens, subst.CacheReadTokens, subst.UsageStatus = pgtype.Int8{}, pgtype.Int8{}, pgtype.Int8{}, "unknown"
	subst.CostAmount, subst.CostCurrency, subst.CostStatus, subst.FirstByteMs = pgtype.Numeric{}, pgtype.Text{}, pgtype.Text{}, pgtype.Int8{}
	got, err = llmUsageRequest(subst)
	if err != nil {
		t.Fatal(err)
	}
	if got.App != "claude_code" || got.ClientProtocol != "" || got.CostUSD != "" || got.CostStatus != "" || got.TokensPerSecond != nil || got.FirstByteMS != nil ||
		got.InputTokens != nil || got.OutputTokens != nil {
		t.Fatalf("substitution row %+v", got)
	}
	subst.ProviderType = text("openai")
	if got, _ := llmUsageRequest(subst); got.App != "" {
		t.Fatalf("an openai provider cannot tell Codex from Qwen Code: %+v", got)
	}

	unpriced := base
	unpriced.CostStatus, unpriced.CostAmount, unpriced.CostCurrency = text("unpriced"), pgtype.Numeric{}, pgtype.Text{}
	if got, _ := llmUsageRequest(unpriced); got.CostUSD != "" || got.CostStatus != "unpriced" {
		t.Fatalf("unpriced row %+v", got)
	}
	subCost := base
	subCost.CostStatus, subCost.CostAmount, subCost.CostCurrency = text("subscription"), pgtype.Numeric{}, pgtype.Text{}
	if got, _ := llmUsageRequest(subCost); got.CostUSD != "" || got.CostStatus != "subscription" {
		t.Fatalf("subscription row %+v", got)
	}
	if r, err := numericRat(pgtype.Numeric{Int: big.NewInt(3), Exp: 2, Valid: true}); err != nil || r.Cmp(big.NewRat(300, 1)) != 0 {
		t.Fatalf("numericRat: %v %v", r, err)
	}

	// D-133 expanded metadata fields.
	rich := base
	rich.CacheWriteTokens = pgtype.Int8{Int64: 3200, Valid: true}
	rich.CacheWrite1hTokens = pgtype.Int8{Int64: 1600, Valid: true}
	rich.ReasoningTokens = pgtype.Int8{Int64: 450, Valid: true}
	rich.StopReason = text("end_turn")
	rich.Stream = pgtype.Bool{Bool: true, Valid: true}
	rich.ProviderID = text("mgw_1")
	rich.RouteGroupID = text("mrg_1")
	rich.VirtualKeyID = text("mvk_1")
	rich.BytesIn = 2048
	rich.BytesOut = 4096
	gotRich, err := llmUsageRequest(rich)
	if err != nil {
		t.Fatalf("rich row: %v", err)
	}
	if gotRich.CacheWriteTokens == nil || *gotRich.CacheWriteTokens != 3200 ||
		gotRich.CacheWrite1hTokens == nil || *gotRich.CacheWrite1hTokens != 1600 ||
		gotRich.ReasoningTokens == nil || *gotRich.ReasoningTokens != 450 ||
		gotRich.StopReason != "end_turn" || gotRich.Stream == nil || !*gotRich.Stream ||
		gotRich.ProviderID != "mgw_1" || gotRich.RouteGroupID != "mrg_1" ||
		gotRich.VirtualKeyID != "mvk_1" || gotRich.BytesIn != 2048 || gotRich.BytesOut != 4096 {
		t.Fatalf("unexpected D-133 fields on rich row: %+v", gotRich)
	}
}
