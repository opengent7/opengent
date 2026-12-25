//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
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

func TestUsageForPeriodAndBatchRollupSemantics(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	usageSvc := service.NewUsageService(db, slog.New(slog.DiscardHandler))

	emptyHour := time.Date(2026, 8, 1, 3, 0, 0, 0, time.UTC)
	if n, err := usageSvc.RollupPeriod(ctx, emptyHour); err != nil || n != 0 {
		t.Fatalf("empty rollup: n=%d err=%v", n, err)
	}

	pStart := time.Date(2026, 9, 10, 14, 0, 0, 0, time.UTC)
	pEnd := pStart.Add(time.Hour)
	insEndedBefore := ids.New(ids.Instance)
	insEndedAtBoundary := ids.New(ids.Instance)
	insCrossStart := ids.New(ids.Instance)
	insFullSpan := ids.New(ids.Instance)
	insOpen := ids.New(ids.Instance)
	insStartAtEnd := ids.New(ids.Instance)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmt := `INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
			kind, started_at, ended_at, cpu_millis, memory_bytes, value)
			VALUES ($1, $2, $3, $4, $5, 'standard-2c4g', 'container', 'running', $6, $7, 2000, 4294967296, 0)`
		rows := []struct {
			inst  string
			start time.Time
			end   *time.Time
		}{
			{insEndedBefore, pStart.Add(-2 * time.Hour), ptrTime(pStart.Add(-time.Minute))},
			{insEndedAtBoundary, pStart.Add(-time.Hour), ptrTime(pStart)},
			{insCrossStart, pStart.Add(-30 * time.Minute), ptrTime(pStart.Add(15 * time.Minute))},
			{insFullSpan, pStart.Add(-time.Hour), ptrTime(pEnd.Add(time.Hour))},
			{insOpen, pStart.Add(20 * time.Minute), nil},
			{insStartAtEnd, pEnd, ptrTime(pEnd.Add(10 * time.Minute))},
		}
		for _, r := range rows {
			if _, err := tx.Exec(ctx, stmt, w.tenantA, w.p1, memberID, r.inst, "tgt_boundary", r.start, r.end); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if n, err := usageSvc.RollupPeriod(ctx, pStart); err != nil || n == 0 {
		t.Fatalf("boundary rollup: n=%d err=%v", n, err)
	}
	checkSecs := func(inst string, want float64) {
		t.Helper()
		rec := usageRecords(t, w.tenantA, inst, pStart)
		if want == 0 {
			if len(rec) != 0 {
				t.Fatalf("instance %s expected no records, got %v", inst, rec)
			}
			return
		}
		if math.Abs(rec["instance_running_seconds"]-want) > 0.01 {
			t.Fatalf("instance %s running_seconds=%v, want %v (all=%v)", inst, rec["instance_running_seconds"], want, rec)
		}
	}
	checkSecs(insEndedBefore, 0)
	checkSecs(insEndedAtBoundary, 0)
	checkSecs(insCrossStart, 900)
	checkSecs(insFullSpan, 3600)
	checkSecs(insOpen, 2400)
	checkSecs(insStartAtEnd, 0)

	batchHour := time.Date(2026, 9, 11, 10, 0, 0, 0, time.UTC)
	const batchInstances = 420
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
				kind, started_at, ended_at, cpu_millis, memory_bytes, value)
			SELECT $1, $2, $3, 'ins_chunk_' || lpad(i::text, 4, '0'), 'tgt_chunk', 'standard-2c4g', 'container',
				'running', $4::timestamptz, $4::timestamptz + interval '10 minutes', 2000, 4294967296, 0
			FROM generate_series(1, $5) i
		`, w.tenantA, w.p1, memberID, batchHour, batchInstances)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := usageSvc.RollupPeriod(cancelCtx, batchHour); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if rec := usageRecords(t, w.tenantA, "ins_chunk_0001", batchHour); len(rec) != 0 {
		t.Fatalf("cancelled rollup left records: %v", rec)
	}

	n, err := usageSvc.RollupPeriod(ctx, batchHour)
	if err != nil {
		t.Fatalf("multi-chunk rollup: %v", err)
	}
	if n < batchInstances*3 {
		t.Fatalf("multi-chunk rollup count=%d, want >= %d", n, batchInstances*3)
	}
	firstRec := usageRecords(t, w.tenantA, "ins_chunk_0001", batchHour)
	lastRec := usageRecords(t, w.tenantA, fmt.Sprintf("ins_chunk_%04d", batchInstances), batchHour)
	if math.Abs(firstRec["instance_running_seconds"]-600) > 0.01 || math.Abs(lastRec["instance_running_seconds"]-600) > 0.01 {
		t.Fatalf("unexpected chunked records: first=%v last=%v", firstRec, lastRec)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
				kind, started_at, ended_at, cpu_millis, memory_bytes, value)
			VALUES ($1, $2, $3, 'ins_chunk_0001', 'tgt_chunk', 'standard-2c4g', 'container',
				'running', $4::timestamptz + interval '20 minutes', $4::timestamptz + interval '25 minutes', 2000, 4294967296, 0)
		`, w.tenantA, w.p1, memberID, batchHour)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := usageSvc.RollupPeriod(ctx, batchHour); err != nil {
		t.Fatalf("re-rollup: %v", err)
	}
	updatedRec := usageRecords(t, w.tenantA, "ins_chunk_0001", batchHour)
	if math.Abs(updatedRec["instance_running_seconds"]-900) > 0.01 {
		t.Fatalf("updated record=%v, want 900", updatedRec)
	}
}

func TestLLMUsageBatchRollupAndRetriedListSemantics(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	llmSvc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))

	hour := time.Date(2026, 9, 12, 8, 0, 0, 0, time.UTC)
	if n, err := llmSvc.RollupPeriod(ctx, w.tenantA, hour); err != nil || n != 0 {
		t.Fatalf("empty llm rollup: n=%d err=%v", n, err)
	}

	const llmBatchCount = 1250
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id,
				caller_kind, target_scope, provider_id, route_group_id, requested_model, served_model,
				input_tokens, output_tokens, usage_status, status, error_class, method, protocol_path,
				status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency, cost_status, occurred_at
			)
			SELECT
				'lrq_b_' || lpad(i::text, 5, '0'),
				'request_terminal',
				'req_b_' || lpad(i::text, 5, '0'),
				$1, $2, $3, 'ins_llm_b_' || lpad(i::text, 5, '0'),
				'instance', 'tenant',
				CASE WHEN i = 1 THEN NULL WHEN i = 2 THEN '' WHEN i = 3 THEN '+plus-prov' ELSE 'mgw_1' END,
				CASE WHEN i = 1 THEN NULL ELSE 'mrg_1' END,
				CASE WHEN i = 1 THEN NULL WHEN i = 2 THEN '' ELSE 'gpt-5' END,
				CASE WHEN i % 2 = 0 THEN NULL ELSE '+served-model' END,
				100, 50, 'complete', 'succeeded', 'none', 'POST', 'messages',
				200, 500, 1024, 2048, false,
				CASE WHEN i = 1 THEN NULL ELSE 0.0125 END,
				CASE WHEN i = 1 THEN NULL ELSE 'USD' END,
				CASE WHEN i = 1 THEN NULL ELSE 'estimated' END,
				$4::timestamptz + (i * interval '1 second')
			FROM generate_series(1, $5) i
		`, w.tenantA, w.p1, memberID, hour, llmBatchCount)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := llmSvc.RollupPeriod(cancelCtx, w.tenantA, hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	n, err := llmSvc.RollupPeriod(ctx, w.tenantA, hour)
	if err != nil || n != llmBatchCount {
		t.Fatalf("llm batch rollup: n=%d want=%d err=%v", n, llmBatchCount, err)
	}

	var gotNullProv, gotEmptyProv, gotPlusProv, gotPlusServed pgtype.Text
	var gotCount int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM llm_usage_hourly WHERE tenant_id = $1 AND period_start = $2`, w.tenantA, hour).Scan(&gotCount); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT provider_id FROM llm_usage_hourly WHERE tenant_id = $1 AND instance_id = 'ins_llm_b_00001'`, w.tenantA).Scan(&gotNullProv); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT provider_id FROM llm_usage_hourly WHERE tenant_id = $1 AND instance_id = 'ins_llm_b_00002'`, w.tenantA).Scan(&gotEmptyProv); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT provider_id, served_model FROM llm_usage_hourly WHERE tenant_id = $1 AND instance_id = 'ins_llm_b_00003'`, w.tenantA).Scan(&gotPlusProv, &gotPlusServed); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotCount != llmBatchCount {
		t.Fatalf("hourly row count=%d, want %d", gotCount, llmBatchCount)
	}
	if gotNullProv.Valid {
		t.Fatalf("expected NULL provider_id for row 1, got %+v", gotNullProv)
	}
	if !gotEmptyProv.Valid || gotEmptyProv.String != "" {
		t.Fatalf("expected valid empty string provider_id for row 2, got %+v", gotEmptyProv)
	}
	if !gotPlusProv.Valid || gotPlusProv.String != "+plus-prov" || !gotPlusServed.Valid || gotPlusServed.String != "+served-model" {
		t.Fatalf("expected +plus-prov / +served-model for row 3, got %+v / %+v", gotPlusProv, gotPlusServed)
	}

	if n2, err := llmSvc.RollupPeriod(ctx, w.tenantA, hour); err != nil || n2 != llmBatchCount {
		t.Fatalf("llm re-rollup: n=%d err=%v", n2, err)
	}

	winStart := time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC)
	winEnd := winStart.Add(24 * time.Hour)
	mkEvent := func(at time.Time, model, status, errClass string, statusCode int32, attempts int, att2BeforeSince bool) string {
		t.Helper()
		reqID := ids.New(ids.ModelRequest)
		ev := gateway.ModelRequestEvent{
			RequestID: reqID, TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID, InstanceID: "ins_ret",
			TargetScope: "tenant", ProviderID: "mgw_ret", RouteGroupID: "mrg_ret", RevisionID: "mrr_ret",
			AccountID: "mga_ret", RequestedModel: model, ServedModel: model + "-served",
			UsageStatus: domain.LLMUsageComplete, InputTokens: 100, OutputTokens: 50,
			Status: status, ErrorClass: errClass, Method: "POST", ProtocolPath: "model_gateway",
			ClientProtocol: domain.LLMClientAnthropic, StatusCode: statusCode, LatencyMS: 1000, OccurredAt: at,
		}
		var finalAttID string
		for no := 1; no <= attempts; no++ {
			attID := ids.New(ids.LLMAttempt)
			startedAt := at.Add(-time.Duration(attempts-no+1) * time.Second)
			if no == 2 && att2BeforeSince {
				startedAt = winStart.Add(-5 * time.Second)
			}
			if err := llmSvc.StartAttempt(ctx, gateway.ModelAttempt{
				AttemptID: attID, RequestID: reqID, AttemptNo: no, TenantID: w.tenantA, ProjectID: w.p1,
				UserID: memberID, InstanceID: "ins_ret", TargetScope: "tenant", RouteGroupID: "mrg_ret",
				RevisionID: "mrr_ret", ProviderID: "mgw_ret", AccountID: "mga_ret", RequestedModel: model,
				StartedAt: startedAt,
			}); err != nil {
				t.Fatal(err)
			}
			if no < attempts {
				if err := llmSvc.FinishAttempt(ctx, gateway.ModelAttemptResult{
					TenantID: w.tenantA, RequestID: reqID, AttemptID: attID, Status: "failed",
					ErrorClass: "upstream_http", StatusCode: 502, LatencyMS: 200, FinishedAt: startedAt.Add(200 * time.Millisecond),
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				finalAttID = attID
			}
		}
		if finalAttID != "" {
			ev.FinalAttempt = &gateway.ModelAttemptResult{
				TenantID: w.tenantA, RequestID: reqID, AttemptID: finalAttID, Status: status,
				ErrorClass: errClass, StatusCode: statusCode, Wrote: status == "succeeded",
				FirstByteMS: 120, LatencyMS: 800, FinishedAt: at,
			}
		}
		if err := llmSvc.RecordModelRequest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		return reqID
	}

	rBoundaryRetried := mkEvent(winStart.Add(2*time.Second), "claude-a", "succeeded", "none", 200, 2, true)
	rSingle := mkEvent(winStart.Add(time.Hour), "claude-a", "succeeded", "none", 200, 1, false)
	rRetried3 := mkEvent(winStart.Add(2*time.Hour), "gpt-b", "succeeded", "none", 200, 3, false)
	rRetriedFailed := mkEvent(winStart.Add(3*time.Hour), "claude-a", "failed", "upstream_http", 503, 2, false)

	queryAllPages := func(retriedOnly bool, model, status string, pageSize int32) ([]string, map[string]int64) {
		t.Helper()
		var got []string
		attCounts := map[string]int64{}
		var beforeAt pgtype.Timestamptz
		var beforeID pgtype.Text
		for page := 0; page < 10; page++ {
			var rows []sqlc.ListLLMUsageRequestsRow
			if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
					TenantID:         w.tenantA,
					Since:            pgtype.Timestamptz{Time: winStart, Valid: true},
					Until:            pgtype.Timestamptz{Time: winEnd, Valid: true},
					Model:            pgtype.Text{String: model, Valid: model != ""},
					Status:           pgtype.Text{String: status, Valid: status != ""},
					RetriedOnly:      pgtype.Bool{Bool: retriedOnly, Valid: retriedOnly},
					BeforeOccurredAt: beforeAt,
					BeforeID:         beforeID,
					PageLimit:        pageSize,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				got = append(got, r.EventID)
				attCounts[r.EventID] = r.AttemptCount
			}
			if len(rows) < int(pageSize) {
				break
			}
			last := rows[len(rows)-1]
			beforeAt = last.OccurredAt
			beforeID = pgtype.Text{String: last.EventID, Valid: true}
		}
		return got, attCounts
	}

	allIDs, allCounts := queryAllPages(false, "", "", 2)
	wantAll := []string{rRetriedFailed, rRetried3, rSingle, rBoundaryRetried}
	if !slices.Equal(allIDs, wantAll) {
		t.Fatalf("all requests=%v, want %v", allIDs, wantAll)
	}
	if allCounts[rRetried3] != 3 || allCounts[rSingle] != 1 || allCounts[rBoundaryRetried] != 2 {
		t.Fatalf("unexpected attempt counts: %v", allCounts)
	}

	retriedIDs, retCounts := queryAllPages(true, "", "", 1)
	wantRetried := []string{rRetriedFailed, rRetried3, rBoundaryRetried}
	if !slices.Equal(retriedIDs, wantRetried) {
		t.Fatalf("retried requests=%v, want %v", retriedIDs, wantRetried)
	}
	if retCounts[rRetried3] != 3 || retCounts[rBoundaryRetried] != 2 {
		t.Fatalf("unexpected retried attempt counts: %v", retCounts)
	}

	filteredIDs, _ := queryAllPages(true, "claude-a", "failed", 10)
	if !slices.Equal(filteredIDs, []string{rRetriedFailed}) {
		t.Fatalf("filtered retried requests=%v, want [%s]", filteredIDs, rRetriedFailed)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
