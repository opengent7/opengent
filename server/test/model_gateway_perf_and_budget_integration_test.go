//go:build integration

package test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/secret"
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
		t.Fatalf("%s: got=(daily=%.9f monthly=%.9f tokens=%d) != raw=(daily=%.9f monthly=%.9f tokens=%d)",
			label, got.UsdDaily, got.UsdMonthly, got.TokensDaily, wantDaily, wantMonthly, wantTokens)
	}
}

func TestProjectBudgetWindowExcludesFailedFailoverAttemptsAndMatchesRawEvents(t *testing.T) {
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

	insertRaw := func(projID string, at time.Time, costAmount, currency, costStatus string, inTok, outTok, crTok, cwTok *int64) string {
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
		return reqID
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
	partialNow := curHour.Add(10 * time.Minute)
	if partialNow.After(now) {
		partialNow = now.Add(-time.Second)
	}

	reqEarly := insertRaw(w.p1, earlyMonth, "1.2500", "USD", "estimated", i64(1000), i64(500), i64(200), i64(100))
	insertRaw(w.p1, earlyMonth.Add(5*time.Minute), "9.9900", "EUR", "estimated", i64(300), i64(100), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(10*time.Minute), "5.0000", "USD", "unpriced", i64(250), i64(50), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(15*time.Minute), "", "", "subscription", i64(400), i64(100), i64(0), i64(0))
	insertRaw(w.p1, earlyMonth.Add(20*time.Minute), "", "", "", nil, nil, nil, nil)
	insertRaw(w.p1, midMonth, "2.7500", "USD", "estimated", i64(2000), i64(800), i64(50), i64(25))
	reqToday := insertRaw(w.p1, earlyToday, "0.6250", "USD", "estimated", i64(600), i64(400), i64(100), i64(50))
	insertRaw(w.p1, partialNow, "0.1500", "USD", "estimated", i64(120), i64(80), i64(0), i64(0))
	insertRaw(w.p2, earlyMonth, "99.0000", "USD", "estimated", i64(99999), i64(99999), i64(0), i64(0))

	recordFailedFailoverAttempt := func(reqID string, at time.Time, inTok, outTok int64) {
		t.Helper()
		attID := ids.New(ids.LLMAttempt)
		if err := llmSvc.StartAttempt(ctx, gateway.ModelAttempt{
			AttemptID: attID, RequestID: reqID, AttemptNo: 1,
			TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID, InstanceID: "ins_budget_diff",
			CallerKind: domain.LLMCallerInstance, TargetScope: domain.LLMTargetTenant,
			RouteGroupID: "mrg_budget", RevisionID: "mrr_budget", ProviderID: "mgw_budget", AccountID: "mga_budget",
			RequestedModel: "gpt-4o", StartedAt: at.Add(-time.Second),
		}); err != nil {
			t.Fatalf("StartAttempt: %v", err)
		}
		if err := llmSvc.FinishAttempt(ctx, gateway.ModelAttemptResult{
			TenantID: w.tenantA, RequestID: reqID, AttemptID: attID,
			Status: domain.LLMStatusFailed, ErrorClass: domain.LLMErrorUpstreamHTTP, StatusCode: 503,
			Wrote: false, LatencyMS: 80, FinishedAt: at,
			Usage: &gateway.ModelAttemptUsage{
				UsageStatus:  domain.LLMUsagePartial,
				InputTokens:  inTok,
				OutputTokens: outTok,
				Price: &gateway.ModelPriceSnapshot{
					CatalogEntryID: "mce_budget",
					Price: domain.ModelPrice{
						Currency:      "USD",
						InputPerMTok:  "10.0",
						OutputPerMTok: "30.0",
					},
				},
			},
		}); err != nil {
			t.Fatalf("FinishAttempt: %v", err)
		}
	}
	recordFailedFailoverAttempt(reqEarly, earlyMonth.Add(time.Minute), 500_000, 100_000)
	recordFailedFailoverAttempt(reqToday, earlyToday.Add(time.Minute), 250_000, 50_000)

	if err := llmSvc.RollupUsage(ctx, now); err != nil {
		t.Fatalf("RollupUsage: %v", err)
	}

	var hourlyMonthlyUSD float64
	scan(t, store.Scope{TenantID: w.tenantA, ReadOnly: true}, `
		SELECT coalesce(sum(cost_amount) FILTER (WHERE cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision
		FROM llm_usage_hourly
		WHERE tenant_id = $1 AND project_id = $2 AND period_start >= $3
	`, []any{w.tenantA, w.p1, monthStart.UTC()}, &hourlyMonthlyUSD)
	_, rawMonthlyUSD, _ := queryRawBudgetWindow(ctx, t, w.tenantA, w.p1, dayStart, monthStart, nil)
	if hourlyMonthlyUSD <= rawMonthlyUSD+1.0 {
		t.Fatalf("expected llm_usage_hourly monthly USD (%.4f) to include failed failover attempts above raw llm_usage_events (%.4f)",
			hourlyMonthlyUSD, rawMonthlyUSD)
	}

	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-with-failed-attempts-unbounded", w.tenantA, w.p1, dayStart, monthStart, nil)
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-with-failed-attempts-before-now", w.tenantA, w.p1, dayStart, monthStart, &partialNow)
	beforeEarlyToday := earlyToday.Add(2 * time.Minute)
	assertBudgetWindowMatchesRaw(ctx, t, "rolled-up-with-failed-attempts-before-early-today", w.tenantA, w.p1, dayStart, monthStart, &beforeEarlyToday)
	assertBudgetWindowMatchesRaw(ctx, t, "non-aligned-day-start", w.tenantA, w.p1, dayStart.Add(17*time.Minute), monthStart, nil)
	assertBudgetWindowMatchesRaw(ctx, t, "non-aligned-month-start", w.tenantA, w.p1, dayStart, monthStart.Add(23*time.Minute), nil)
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

func TestModelGatewayCacheCrossProcessPostgresListenNotify(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bus := pubsub.NewPostgres(db.Pool(), slog.New(slog.DiscardHandler))
	defer bus.Close()

	ch, err := bus.Subscribe(ctx, service.ModelGatewayCacheChannel)
	if err != nil {
		t.Fatalf("Subscribe(%s): %v", service.ModelGatewayCacheChannel, err)
	}
	if err := db.Notify(ctx, service.ModelGatewayCacheChannel, "tnt_pg_notify_test"); err != nil {
		t.Fatalf("db.Notify: %v", err)
	}
	select {
	case got := <-ch:
		if string(got) != "tnt_pg_notify_test" {
			t.Fatalf("received payload = %q, want tnt_pg_notify_test", string(got))
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for pg_notify on %s", service.ModelGatewayCacheChannel)
	}

	if err := bus.Publish(ctx, service.ModelGatewayCacheChannel, "*"); err != nil {
		t.Fatalf("bus.Publish: %v", err)
	}
	select {
	case got := <-ch:
		if string(got) != "*" {
			t.Fatalf("received wildcard payload = %q, want *", string(got))
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for wildcard pg_notify on %s", service.ModelGatewayCacheChannel)
	}

	// Verify rolled-back transaction suppresses pg_notify delivery.
	sentinelErr := errors.New("intentional rollback after pg_notify")
	err = db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", service.ModelGatewayCacheChannel, "tnt_rolled_back"); err != nil {
			return err
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinel rollback error, got %v", err)
	}
	select {
	case got := <-ch:
		t.Fatalf("rolled-back transaction must not emit pg_notify, got %q", string(got))
	case <-time.After(150 * time.Millisecond):
	}

	// Verify real mutating service API commits transactional pg_notify and invalidates a second replica cache via PG LISTEN/NOTIFY.
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type":                "openai",
		"name":                "pg-notify-replica-test",
		"api_key":             "sk-replica-v1-1234",
		"models":              []map[string]any{{"slug": "gpt-4o"}},
		"allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	provID := r.str("id")

	// Drain notification emitted by CreateModelProvider.
	drainDeadline := time.After(3 * time.Second)
	for {
		select {
		case got := <-ch:
			if string(got) == w.tenantA {
				goto drainedCreate
			}
		case <-drainDeadline:
			t.Fatalf("timed out waiting for transactional pg_notify after POST /model-providers for tenant %s", w.tenantA)
		}
	}
drainedCreate:

	key, err := secret.ParseMasterKey(vkMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}

	// Create a running instance bound to w.p1 so replica2 can warm its /p/ provider credential cache.
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	const certSerial = "serial-pg18-replica"
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, actual_state, instance_class,
			 cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, tunnel_cert_serial)
			VALUES ($1, $2, $3, $4, 'pg18-cache-inst', 'running', 'running', 'running', 'standard-2c4g',
			        2000, 4294967296, 21474836480, $5, $6, 'standard', $7)`,
			instID, w.tenantA, w.p1, memberID, rv, fakeDigestImage(), certSerial)
		return err
	}); err != nil {
		t.Fatalf("insert test instance: %v", err)
	}

	replica2Bus := pubsub.NewPostgres(db.Pool(), slog.New(slog.DiscardHandler))
	defer replica2Bus.Close()
	replica2 := service.NewCredentialService(db, box)
	replica2.SetCacheTTL(60 * time.Second)
	replica2.AttachPubSub(replica2Bus, slog.New(slog.DiscardHandler))
	defer func() { _ = replica2.Close() }()
	if err := replica2.WaitPubSubReady(ctx); err != nil {
		t.Fatalf("replica2.WaitPubSubReady: %v", err)
	}

	up, err := replica2.ResolveCredential(ctx, instID, certSerial, provID)
	if err != nil || up.Key != "sk-replica-v1-1234" {
		t.Fatalf("replica2 initial ResolveCredential = (%+v, %v), want key sk-replica-v1-1234", up, err)
	}

	// Simulate Replica 1 revoking w.p1 access in an isolated PostgreSQL transaction with transactional pg_notify
	// (bypassing same-process local invalidation so ONLY PostgreSQL LISTEN/NOTIFY can invalidate replica2!).
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE model_providers SET allowed_project_ids = $1 WHERE tenant_id = $2 AND id = $3`,
			[]string{w.p2}, w.tenantA, provID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", service.ModelGatewayCacheChannel, w.tenantA)
		return err
	}); err != nil {
		t.Fatalf("commit cross-replica revocation tx: %v", err)
	}

	// Wait for replica2's PG LISTEN subscriber to invalidate its 60s-TTL cache and immediately deny w.p1.
	revokedDeadline := time.Now().Add(3 * time.Second)
	for {
		_, rerr := replica2.ResolveCredential(ctx, instID, certSerial, provID)
		if errors.Is(rerr, gateway.ErrCredentialDenied) {
			break
		}
		if time.Now().After(revokedDeadline) {
			t.Fatalf("replica2 cache was not invalidated via PG LISTEN/NOTIFY after cross-replica revocation commit; last err=%v", rerr)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Also verify HTTP PATCH /model-providers/{id} emits transactional pg_notify on commit.
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h), http.StatusOK, "")
	patchDeadline := time.After(3 * time.Second)
	for {
		select {
		case got := <-ch:
			if string(got) == w.tenantA {
				return
			}
		case <-patchDeadline:
			t.Fatalf("timed out waiting for transactional pg_notify after PATCH /model-providers/%s", provID)
		}
	}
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
