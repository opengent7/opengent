//go:build integration

package test

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const rawBudgetWindowSQL = `
SELECT
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $1 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_daily,
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $2 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_monthly,
    coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= $1), 0)::bigint AS tokens_daily
FROM llm_usage_events
WHERE tenant_id = $3
  AND project_id = $4
  AND occurred_at >= $2
  AND ($5::timestamptz IS NULL OR occurred_at < $5::timestamptz)
`

func queryRawBudgetWindow(ctx context.Context, t *testing.T, tenantID, projectID string, dayStart, monthStart time.Time, before *time.Time) (float64, float64, int64) {
	t.Helper()
	var usdDaily, usdMonthly float64
	var tokensDaily int64
	var beforeArg pgtype.Timestamptz
	if before != nil {
		beforeArg = pgtype.Timestamptz{Time: before.UTC(), Valid: true}
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, rawBudgetWindowSQL, dayStart.UTC(), monthStart.UTC(), tenantID, projectID, beforeArg).Scan(&usdDaily, &usdMonthly, &tokensDaily)
	}); err != nil {
		t.Fatalf("queryRawBudgetWindow: %v", err)
	}
	return usdDaily, usdMonthly, tokensDaily
}

func assertBudgetWindowMatchesRaw(ctx context.Context, t *testing.T, label, tenantID, projectID string, dayStart, monthStart time.Time, before *time.Time) {
	t.Helper()
	wantDaily, wantMonthly, wantTokens := queryRawBudgetWindow(ctx, t, tenantID, projectID, dayStart, monthStart, before)
	var got sqlc.GetProjectLLMUsageBudgetWindowRow
	params := sqlc.GetProjectLLMUsageBudgetWindowParams{
		DayStart:   pgtype.Timestamptz{Time: dayStart.UTC(), Valid: true},
		MonthStart: pgtype.Timestamptz{Time: monthStart.UTC(), Valid: true},
		TenantID:   tenantID,
		ProjectID:  projectID,
	}
	if before != nil {
		params.Before = pgtype.Timestamptz{Time: before.UTC(), Valid: true}
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		got, err = q.GetProjectLLMUsageBudgetWindow(ctx, params)
		return err
	}); err != nil {
		t.Fatalf("%s: GetProjectLLMUsageBudgetWindow: %v", label, err)
	}
	if math.Abs(got.UsdDaily-wantDaily) > 1e-9 || math.Abs(got.UsdMonthly-wantMonthly) > 1e-9 || got.TokensDaily != wantTokens {
		t.Fatalf("%s: hybrid=(daily=%.9f monthly=%.9f tokens=%d) != raw=(daily=%.9f monthly=%.9f tokens=%d)",
			label, got.UsdDaily, got.UsdMonthly, got.TokensDaily, wantDaily, wantMonthly, wantTokens)
	}
}

func TestHybridBudgetWindowDifferentialEquivalence(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	llmSvc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))

	now := time.Now().UTC().Truncate(time.Minute)
	curHour := now.Truncate(time.Hour)
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if now.Day() < 5 {
		monthStart = dayStart.AddDate(0, 0, -10)
	}

	insertRaw := func(projID string, at time.Time, costAmount, currency, costStatus string, inTok, outTok, crTok, cwTok *int64) {
		t.Helper()
		reqID := ids.New(ids.ModelRequest)
		usageStatus := domain.LLMUsageComplete
		if inTok == nil && outTok == nil && crTok == nil && cwTok == nil {
			usageStatus = domain.LLMUsageUnknown
		}
		var costNum pgtype.Numeric
		if costAmount != "" {
			if err := costNum.Scan(costAmount); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			_, err := q.InsertModelRequestWithLateMark(ctx, sqlc.InsertModelRequestWithLateMarkParams{
				RequestID: reqID, TenantID: w.tenantA, ProjectID: projID, UserID: memberID,
				InstanceID: "ins_budget_diff", CallerKind: domain.LLMCallerInstance, TargetScope: domain.LLMTargetTenant,
				UsageStatus: usageStatus, Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone,
				Method: "POST", ProtocolPath: "chat_completions", StatusCode: 200, LatencyMs: 50,
				InputTokens: optInt8Ptr(inTok), OutputTokens: optInt8Ptr(outTok),
				CacheReadTokens: optInt8Ptr(crTok), CacheWriteTokens: optInt8Ptr(cwTok),
				CostAmount: costNum, CostCurrency: optTextVal(currency), CostStatus: optTextVal(costStatus),
				OccurredAt: pgtype.Timestamptz{Time: at.UTC(), Valid: true},
			})
			return err
		}); err != nil {
			t.Fatalf("insertRaw: %v", err)
		}
	}
	i64 := func(v int64) *int64 { return &v }

	earlyMonth := monthStart.Add(3*time.Hour + 17*time.Minute)
	midMonth := monthStart.Add(26*time.Hour + 42*time.Minute)
	if !midMonth.Before(curHour.Add(-4 * time.Hour)) {
		midMonth = curHour.Add(-6*time.Hour + 15*time.Minute)
	}
	earlyToday := curHour.Add(-5*time.Hour + 20*time.Minute)
	if earlyToday.Before(dayStart) {
		earlyToday = dayStart.Add(12 * time.Minute)
	}
	safetyWindow2h := curHour.Add(-2*time.Hour + 33*time.Minute)
	safetyWindow1h := curHour.Add(-1*time.Hour + 44*time.Minute)
	partialNow := curHour.Add(10 * time.Minute)
	if partialNow.After(now) {
		partialNow = now.Add(-time.Second)
	}

	insertRaw(w.p1, earlyMonth, "1.2500", "USD", "estimated", i64(1000), i64(500), i64(200), i64(100))
	insertRaw(w.p1, earlyMonth.Add(5*time.Minute), "9.9900", "EUR", "estimated", i64(300), i64(100), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(10*time.Minute), "5.0000", "USD", "unpriced", i64(250), i64(50), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(15*time.Minute), "", "", "subscription", i64(400), i64(100), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(20*time.Minute), "", "", "", nil, nil, nil, nil)
	insertRaw(w.p1, midMonth, "2.7500", "USD", "estimated", i64(2000), i64(800), i64(50), i64(25))
	insertRaw(w.p1, earlyToday, "0.6250", "USD", "estimated", i64(600), i64(400), i64(100), i64(50))
	insertRaw(w.p1, earlyToday.Add(5*time.Minute), "3.0000", "CNY", "estimated", i64(700), i64(300), i64(0), i64(0))
	insertRaw(w.p1, safetyWindow2h, "0.4000", "USD", "estimated", i64(500), i64(200), i64(10), i64(5))
	insertRaw(w.p1, safetyWindow1h, "0.3500", "USD", "estimated", i64(450), i64(150), i64(20), i64(10))
	insertRaw(w.p1, partialNow, "0.1500", "USD", "estimated", i64(120), i64(80), i64(0), i64(0))
	insertRaw(w.p2, earlyMonth, "99.0000", "USD", "estimated", i64(99999), i64(99999), i64(0), i64(0))
	insertRaw(w.p2, partialNow, "88.0000", "USD", "estimated", i64(88888), i64(88888), i64(0), i64(0))

	assertBudgetWindowMatchesRaw(ctx, t, "empty-rollup-unbounded", w.tenantA, w.p1, dayStart, monthStart, nil)
	beforeMid := partialNow.Add(-time.Minute)
	assertBudgetWindowMatchesRaw(ctx, t, "empty-rollup-before", w.tenantA, w.p1, dayStart, monthStart, &beforeMid)

	if err := llmSvc.RollupUsage(ctx, now); err != nil {
		t.Fatalf("RollupUsage: %v", err)
	}
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-unbounded", w.tenantA, w.p1, dayStart, monthStart, nil)
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-before-partial-now", w.tenantA, w.p1, dayStart, monthStart, &partialNow)
	beforeSafety := safetyWindow1h.Add(-10 * time.Minute)
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-before-safety-1h", w.tenantA, w.p1, dayStart, monthStart, &beforeSafety)
	beforeEarlyToday := earlyToday.Add(2 * time.Minute)
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-before-mid-hour-past", w.tenantA, w.p1, dayStart, monthStart, &beforeEarlyToday)

	insertRaw(w.p1, earlyMonth.Add(25*time.Minute), "4.5000", "USD", "estimated", i64(1111), i64(222), i64(33), i64(4))
	insertRaw(w.p1, earlyToday.Add(15*time.Minute), "1.1250", "USD", "estimated", i64(333), i64(111), i64(22), i64(11))

	var markCount int
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM llm_usage_rollup_marks WHERE tenant_id = $1`, []any{w.tenantA}, &markCount)
	if markCount == 0 {
		t.Fatal("expected late-arriving InsertModelRequestWithLateMark to create llm_usage_rollup_marks row")
	}
	assertBudgetWindowMatchesRaw(ctx, t, "dirty-late-marks-unbounded", w.tenantA, w.p1, dayStart, monthStart, nil)
	assertBudgetWindowMatchesRaw(ctx, t, "dirty-late-marks-before-partial", w.tenantA, w.p1, dayStart, monthStart, &partialNow)

	insertRaw(w.p1, safetyWindow1h.Add(2*time.Minute), "0.7750", "USD", "estimated", i64(210), i64(90), i64(5), i64(5))
	assertBudgetWindowMatchesRaw(ctx, t, "unmarked-within-2h-tail", w.tenantA, w.p1, dayStart, monthStart, nil)

	assertBudgetWindowMatchesRaw(ctx, t, "non-aligned-day-start", w.tenantA, w.p1, dayStart.Add(17*time.Minute), monthStart, nil)
	assertBudgetWindowMatchesRaw(ctx, t, "non-aligned-month-start", w.tenantA, w.p1, dayStart, monthStart.Add(23*time.Minute), nil)

	if err := llmSvc.RollupUsage(ctx, now); err != nil {
		t.Fatalf("second RollupUsage: %v", err)
	}
	assertBudgetWindowMatchesRaw(ctx, t, "post-rerollup-unbounded", w.tenantA, w.p1, dayStart, monthStart, nil)
}

func TestRecordModelRequestWithLateMarkIdempotencyAndDeduplication(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	llmSvc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))

	lateAt := time.Now().UTC().Add(-6 * time.Hour).Truncate(time.Hour).Add(15 * time.Minute)
	reqID := ids.New(ids.ModelRequest)
	attID := ids.New(ids.LLMAttempt)
	if err := llmSvc.StartAttempt(ctx, gateway.ModelAttempt{
		AttemptID: attID, RequestID: reqID, AttemptNo: 1,
		TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID, InstanceID: "ins_rec_1",
		CallerKind: domain.LLMCallerInstance, TargetScope: domain.LLMTargetTenant,
		RouteGroupID: "mrg_rec", RevisionID: "mrr_rec", ProviderID: "mgw_rec", AccountID: "mga_rec",
		RequestedModel: "gpt-4o", StartedAt: lateAt.Add(-time.Second),
	}); err != nil {
		t.Fatalf("StartAttempt: %v", err)
	}

	ev := gateway.ModelRequestEvent{
		RequestID: reqID, TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID,
		InstanceID: "ins_rec_1", CallerKind: domain.LLMCallerInstance, TargetScope: domain.LLMTargetTenant,
		ProviderID: "mgw_rec", RouteGroupID: "mrg_rec", RevisionID: "mrr_rec", AccountID: "mga_rec",
		RequestedModel: "gpt-4o", ServedModel: "gpt-4o",
		UsageStatus: domain.LLMUsageComplete, InputTokens: 100, OutputTokens: 50,
		Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone,
		Method: "POST", ProtocolPath: "chat_completions", StatusCode: 200, LatencyMS: 120,
		OccurredAt: lateAt,
		FinalAttempt: &gateway.ModelAttemptResult{
			TenantID: w.tenantA, RequestID: reqID, AttemptID: attID,
			Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone, StatusCode: 200,
			Wrote: true, FirstByteMS: 30, LatencyMS: 120, FinishedAt: lateAt,
		},
	}
	if err := llmSvc.RecordModelRequest(ctx, ev); err != nil {
		t.Fatalf("RecordModelRequest: %v", err)
	}
	var attStatus string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT status FROM llm_attempts WHERE tenant_id = $1 AND attempt_id = $2`, []any{w.tenantA, attID}, &attStatus)
	if attStatus != domain.LLMStatusSucceeded {
		t.Fatalf("attempt status = %q, want succeeded", attStatus)
	}
	var marks int
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM llm_usage_rollup_marks WHERE tenant_id = $1 AND period_start = $2`,
		[]any{w.tenantA, lateAt.Truncate(time.Hour)}, &marks)
	if marks != 1 {
		t.Fatalf("expected 1 late rollup mark, got %d", marks)
	}

	execSQL(t, store.Scope{TenantID: w.tenantA}, `DELETE FROM llm_usage_rollup_marks WHERE tenant_id = $1 AND period_start = $2`,
		w.tenantA, lateAt.Truncate(time.Hour))
	if err := llmSvc.RecordModelRequest(ctx, ev); err != nil {
		t.Fatalf("duplicate RecordModelRequest: %v", err)
	}
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM llm_usage_rollup_marks WHERE tenant_id = $1 AND period_start = $2`,
		[]any{w.tenantA, lateAt.Truncate(time.Hour)}, &marks)
	if marks != 0 {
		t.Fatalf("duplicate RecordModelRequest recreated late mark (count=%d)", marks)
	}
}

func TestHybridBudgetWindowExplainAnalyze80kRows(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	llmSvc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))

	now := time.Now().UTC().Truncate(time.Minute)
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := dayStart.AddDate(0, 0, -28)
	const totalRows = 80_000

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id,
				caller_kind, target_scope, provider_id, requested_model, served_model,
				input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
				usage_status, status, error_class, method, protocol_path, status_code,
				latency_ms, bytes_in, bytes_out, client_aborted,
				cost_amount, cost_currency, cost_status, occurred_at
			)
			SELECT
				'ev_bench_' || i, 'request_terminal', 'req_bench_' || i, $1, $2, $3, 'ins_bench',
				'instance', 'tenant', 'mgw_bench', 'gpt-4o', 'gpt-4o',
				500, 200, 50, 25,
				'complete', 'succeeded', 'none', 'POST', 'chat_completions', 200,
				100, 1024, 512, false,
				0.0035::numeric, 'USD', 'estimated',
				$4::timestamptz + ((($5::timestamptz - $4::timestamptz) * (i - 1)) / $6::double precision)
			FROM generate_series(1, $6) i
		`, w.tenantA, w.p1, memberID, monthStart, now.Add(-time.Second), totalRows)
		return err
	}); err != nil {
		t.Fatalf("seed 80k events: %v", err)
	}

	if err := llmSvc.RollupUsage(ctx, now); err != nil {
		t.Fatalf("RollupUsage 80k: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ANALYZE llm_usage_events`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `ANALYZE llm_usage_hourly`)
		return err
	}); err != nil {
		t.Fatalf("ANALYZE: %v", err)
	}

	assertBudgetWindowMatchesRaw(ctx, t, "80k-rows-differential", w.tenantA, w.p1, dayStart, monthStart, &now)

	type explainSummary struct {
		execMS      float64
		sharedHit   int64
		sharedRead  int64
		rawPlanJSON string
	}
	runExplain := func(query string, args ...any) explainSummary {
		t.Helper()
		var raw string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...).Scan(&raw)
		}); err != nil {
			t.Fatalf("EXPLAIN failed: %v", err)
		}
		var doc []struct {
			ExecTime float64 `json:"Execution Time"`
			Plan     struct {
				SharedHit  int64 `json:"Shared Hit Blocks"`
				SharedRead int64 `json:"Shared Read Blocks"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil || len(doc) == 0 {
			t.Fatalf("parse EXPLAIN JSON: %v", err)
		}
		return explainSummary{
			execMS:      doc[0].ExecTime,
			sharedHit:   doc[0].Plan.SharedHit,
			sharedRead:  doc[0].Plan.SharedRead,
			rawPlanJSON: raw,
		}
	}

	beforeArg := pgtype.Timestamptz{Time: now.UTC(), Valid: true}
	_ = runExplain(rawBudgetWindowSQL, dayStart, monthStart, w.tenantA, w.p1, beforeArg)
	beforePlan := runExplain(rawBudgetWindowSQL, dayStart, monthStart, w.tenantA, w.p1, beforeArg)

	hybridSQL := `
WITH wm AS MATERIALIZED (
    SELECT
        coalesce(
            CASE
                WHEN date_trunc('hour', $2::timestamptz, 'UTC') = $2::timestamptz
                 AND date_trunc('hour', $1::timestamptz, 'UTC') = $1::timestamptz
                THEN (
                    SELECT
                        CASE
                            WHEN max(h.period_start) IS NULL THEN NULL::timestamptz
                            ELSE GREATEST(
                                $2::timestamptz,
                                LEAST(
                                    max(h.period_start) - interval '1 hour',
                                    date_trunc('hour', now(), 'UTC') - interval '2 hours',
                                    coalesce(date_trunc('hour', $5::timestamptz, 'UTC'), 'infinity'::timestamptz)
                                )
                            )
                        END
                    FROM llm_usage_hourly h
                    WHERE h.tenant_id = $3
                )
                ELSE NULL::timestamptz
            END,
            $2::timestamptz
        ) AS watermark
),
dirty_hours AS MATERIALIZED (
    SELECT m.period_start
    FROM llm_usage_rollup_marks m
    WHERE m.tenant_id = $3 AND m.period_start >= $2::timestamptz AND m.period_start < (SELECT watermark FROM wm)
),
hourly_part AS (
    SELECT
        coalesce(sum(h.cost_amount) FILTER (WHERE h.period_start >= $1::timestamptz AND h.cost_status = 'estimated' AND h.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(h.cost_amount) FILTER (WHERE h.period_start >= $2::timestamptz AND h.cost_status = 'estimated' AND h.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(h.input_tokens + h.output_tokens + h.cache_read_tokens + h.cache_write_tokens) FILTER (WHERE h.period_start >= $1::timestamptz), 0)::bigint AS tokens_daily
    FROM llm_usage_hourly h
    WHERE h.tenant_id = $3 AND h.project_id = $4 AND h.period_start >= $2::timestamptz AND h.period_start < (SELECT watermark FROM wm)
      AND NOT EXISTS (SELECT 1 FROM dirty_hours d WHERE d.period_start = h.period_start)
),
dirty_raw_part AS (
    SELECT
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= $1::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= $2::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= $1::timestamptz), 0)::bigint AS tokens_daily
    FROM dirty_hours d
    JOIN llm_usage_events e
      ON e.tenant_id = $3 AND e.project_id = $4
     AND e.occurred_at >= d.period_start AND e.occurred_at < d.period_start + interval '1 hour'
     AND ($5::timestamptz IS NULL OR e.occurred_at < $5::timestamptz)
),
tail_raw_part AS (
    SELECT
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= $1::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= $2::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= $1::timestamptz), 0)::bigint AS tokens_daily
    FROM llm_usage_events e
    WHERE e.tenant_id = $3 AND e.project_id = $4 AND e.occurred_at >= (SELECT watermark FROM wm)
      AND ($5::timestamptz IS NULL OR e.occurred_at < $5::timestamptz)
)
SELECT
    (hourly_part.usd_daily + dirty_raw_part.usd_daily + tail_raw_part.usd_daily)::double precision AS usd_daily,
    (hourly_part.usd_monthly + dirty_raw_part.usd_monthly + tail_raw_part.usd_monthly)::double precision AS usd_monthly,
    (hourly_part.tokens_daily + dirty_raw_part.tokens_daily + tail_raw_part.tokens_daily)::bigint AS tokens_daily
FROM hourly_part, dirty_raw_part, tail_raw_part`

	_ = runExplain(hybridSQL, dayStart, monthStart, w.tenantA, w.p1, beforeArg)
	afterPlan := runExplain(hybridSQL, dayStart, monthStart, w.tenantA, w.p1, beforeArg)

	beforeBufs := beforePlan.sharedHit + beforePlan.sharedRead
	afterBufs := afterPlan.sharedHit + afterPlan.sharedRead
	speedup := beforePlan.execMS / math.Max(afterPlan.execMS, 0.001)
	bufReduction := float64(beforeBufs) / math.Max(float64(afterBufs), 1)

	t.Logf("PG18 80k-row GetProjectLLMUsageBudgetWindow EXPLAIN (ANALYZE, BUFFERS):")
	t.Logf("  BEFORE (raw):    %.2f ms | buffers=%d (hit=%d read=%d)", beforePlan.execMS, beforeBufs, beforePlan.sharedHit, beforePlan.sharedRead)
	t.Logf("  AFTER  (hybrid): %.2f ms | buffers=%d (hit=%d read=%d)", afterPlan.execMS, afterBufs, afterPlan.sharedHit, afterPlan.sharedRead)
	t.Logf("  IMPROVEMENT:     %.1fx faster | %.1fx fewer buffers", speedup, bufReduction)

	if hasSeqScanOn(afterPlan.rawPlanJSON, "llm_usage_events") || hasSeqScanOn(afterPlan.rawPlanJSON, "llm_usage_hourly") {
		t.Fatalf("expected zero Seq Scans on llm_usage_events/llm_usage_hourly in hybrid budget plan, got:\n%s", afterPlan.rawPlanJSON)
	}
	if afterBufs*5 >= beforeBufs {
		t.Fatalf("expected >=5x buffer reduction on 80k rows, got before=%d after=%d", beforeBufs, afterBufs)
	}
	if afterPlan.execMS*5 >= beforePlan.execMS {
		t.Fatalf("expected >=5x latency speedup on 80k rows, got before=%.2fms after=%.2fms", beforePlan.execMS, afterPlan.execMS)
	}
}

func hasSeqScanOn(planJSON, relation string) bool {
	type planNode struct {
		NodeType     string     `json:"Node Type"`
		RelationName string     `json:"Relation Name"`
		Plans        []planNode `json:"Plans"`
	}
	var doc []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(planJSON), &doc); err != nil {
		return false
	}
	var walk func(n planNode) bool
	walk = func(n planNode) bool {
		if n.NodeType == "Seq Scan" && n.RelationName == relation {
			return true
		}
		for _, child := range n.Plans {
			if walk(child) {
				return true
			}
		}
		return false
	}
	for _, d := range doc {
		if walk(d.Plan) {
			return true
		}
	}
	return false
}

func optInt8Ptr(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func optTextVal(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}
