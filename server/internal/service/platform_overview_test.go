package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type overviewFixture struct {
	counts     sqlc.PlatformOverviewCountsRow
	states     []sqlc.PlatformCountInstancesByStateRow
	targets    []sqlc.ListPlatformTargetHealthRowsRow
	nodes      []sqlc.ListPlatformNodeHealthRowsRow
	builds     sqlc.PlatformImageBuildSummaryRow
	usage      []sqlc.PlatformDailyUsageRow
	wake       []sqlc.PlatformDailyWakeDurationRow
	topTenants []sqlc.PlatformTopTenantsRow
	failQuery  string
	failErr    error
	rtt        time.Duration
}

type overviewFakeStore struct {
	Store
	fixture       overviewFixture
	scopes        []store.Scope
	sentBatches   int
	queuedQueries int
	resultsClosed bool
}

func (s *overviewFakeStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.scopes = append(s.scopes, scope)
	tx := &overviewBatchTx{store: s}
	return fn(sqlc.New(tx), tx)
}

type overviewBatchTx struct {
	pgx.Tx
	store *overviewFakeStore
}

func (t *overviewBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if t.store.fixture.rtt > 0 {
		timer := time.NewTimer(t.store.fixture.rtt)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	t.store.sentBatches++
	t.store.queuedQueries += b.Len()
	return &overviewBatchResults{
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type overviewBatchResults struct {
	pgx.BatchResults
	store   *overviewFakeStore
	queries []*pgx.QueuedQuery
	idx     int
}

func (r *overviewBatchResults) nextSQL() string {
	sql := r.queries[r.idx].SQL
	r.idx++
	return sql
}

func (r *overviewBatchResults) QueryRow() pgx.Row {
	sql := r.nextSQL()
	f := r.store.fixture
	if f.failQuery != "" && strings.Contains(sql, f.failQuery) {
		return errRow{err: f.failErr}
	}
	switch {
	case strings.Contains(sql, "PlatformOverviewCounts"):
		return funcRow{scan: func(dest ...any) error { return scanStructFields(f.counts, dest...) }}
	case strings.Contains(sql, "PlatformImageBuildSummary"):
		return funcRow{scan: func(dest ...any) error { return scanStructFields(f.builds, dest...) }}
	default:
		return errRow{err: errors.New("unexpected QueryRow: " + sql)}
	}
}

func (r *overviewBatchResults) Query() (pgx.Rows, error) {
	sql := r.nextSQL()
	f := r.store.fixture
	if f.failQuery != "" && strings.Contains(sql, f.failQuery) {
		return nil, f.failErr
	}
	switch {
	case strings.Contains(sql, "PlatformCountInstancesByState"):
		return &structRows[sqlc.PlatformCountInstancesByStateRow]{rows: f.states, idx: -1}, nil
	case strings.Contains(sql, "ListPlatformTargetHealthRows"):
		return &structRows[sqlc.ListPlatformTargetHealthRowsRow]{rows: f.targets, idx: -1}, nil
	case strings.Contains(sql, "ListPlatformNodeHealthRows"):
		return &structRows[sqlc.ListPlatformNodeHealthRowsRow]{rows: f.nodes, idx: -1}, nil
	case strings.Contains(sql, "PlatformDailyUsage"):
		return &structRows[sqlc.PlatformDailyUsageRow]{rows: f.usage, idx: -1}, nil
	case strings.Contains(sql, "PlatformDailyWakeDuration"):
		return &structRows[sqlc.PlatformDailyWakeDurationRow]{rows: f.wake, idx: -1}, nil
	case strings.Contains(sql, "PlatformTopTenants"):
		return &structRows[sqlc.PlatformTopTenantsRow]{rows: f.topTenants, idx: -1}, nil
	default:
		return nil, errors.New("unexpected Query: " + sql)
	}
}

func (r *overviewBatchResults) Close() error {
	r.store.resultsClosed = true
	return nil
}

func TestPlatformOverviewBatchingAndAggregation(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	day1 := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	outOfRangeDay := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	created := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	st := &overviewFakeStore{
		fixture: overviewFixture{
			counts: sqlc.PlatformOverviewCountsRow{
				TenantsTotal:          12,
				TenantsActive:         9,
				TenantsSuspended:      2,
				TenantsDeleting:       1,
				SignupRequestsPending: 3,
				ProjectsTotal:         30,
				ProjectsActive:        27,
				UsersTotal:            100,
				UsersActive:           95,
			},
			states: []sqlc.PlatformCountInstancesByStateRow{
				{State: "archived", Count: 4, CpuMillis: 8000, MemoryBytes: 8 << 30},
				{State: "hibernated", Count: 5, CpuMillis: 10000, MemoryBytes: 10 << 30},
				{State: "running", Count: 6, CpuMillis: 12000, MemoryBytes: 24 << 30},
				{State: "starting", Count: 2, CpuMillis: 4000, MemoryBytes: 8 << 30},
				{State: "stopped", Count: 3, CpuMillis: 6000, MemoryBytes: 6 << 30},
			},
			targets: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_1", TenantID: "tnt_a", Type: "docker", AccessMode: "agent"},
				{ID: "tgt_pool", TenantID: ids.PoolTenant, Type: "docker", AccessMode: "agent"},
			},
			nodes: []sqlc.ListPlatformNodeHealthRowsRow{
				{ID: "nod_1", TenantID: "tnt_a", TargetID: "tgt_1", LastHeartbeatAt: pgtype.Timestamptz{Time: now.Add(-15 * time.Second), Valid: true}},
				{ID: "nod_pool", TenantID: ids.PoolTenant, TargetID: "tgt_pool", LastHeartbeatAt: pgtype.Timestamptz{Time: now.Add(-15 * time.Second), Valid: true}},
			},
			builds: sqlc.PlatformImageBuildSummaryRow{Active: 2, Failed24h: 1},
			usage: []sqlc.PlatformDailyUsageRow{
				{Day: pgtype.Date{Time: day1, Valid: true}, Metric: "instance_running_seconds", Total: 7200},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "vcpu_seconds", Total: 14400},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "memory_gib_seconds", Total: 28800},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "storage_gib_hours", Total: 50},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "wake_count", Total: 9},
				{Day: pgtype.Date{Time: outOfRangeDay, Valid: true}, Metric: "wake_count", Total: 999},
			},
			wake: []sqlc.PlatformDailyWakeDurationRow{
				{Day: pgtype.Date{Time: day2, Valid: true}, DurationMs: 4200, SampleCount: 4, FailedCount: 1},
			},
			topTenants: []sqlc.PlatformTopTenantsRow{
				{
					ID: "tnt_a", Slug: "acme", Name: "Acme", Status: "active",
					ProjectsCount: 5, InstancesTotal: 10, RunningInstances: 6,
					RunningCpuMillis: 12000, RunningMemoryBytes: 24 << 30,
					CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
				},
			},
		},
	}

	svc := NewPlatformService(st, nil, DeploymentInfo{}).SetComponentStatus(PlatformComponentConfig{
		DB:    stubDBPinger{},
		Queue: stubQueueChecker{status: ComponentStatusOK},
	})
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})

	got, err := svc.Overview(ctx, 2, "UTC", now)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if len(st.scopes) != 1 || !st.scopes[0].Platform || !st.scopes[0].ReadOnly || st.scopes[0].UserID != "usr_root" {
		t.Fatalf("unexpected scopes: %+v", st.scopes)
	}
	if st.sentBatches != 1 {
		t.Fatalf("sentBatches = %d, want 1", st.sentBatches)
	}
	if st.queuedQueries != 8 {
		t.Fatalf("queuedQueries = %d, want 8", st.queuedQueries)
	}
	if !st.resultsClosed {
		t.Fatal("expected BatchResults to be closed")
	}

	if got.Counts.TenantsTotal != 12 || got.Counts.TenantsActive != 9 || got.Counts.TenantsSuspended != 2 ||
		got.Counts.TenantsDeleting != 1 || got.Counts.SignupRequestsPending != 3 ||
		got.Counts.ProjectsTotal != 30 || got.Counts.ProjectsActive != 27 ||
		got.Counts.UsersTotal != 100 || got.Counts.UsersActive != 95 {
		t.Fatalf("unexpected counts: %+v", got.Counts)
	}
	if got.Instances.Total != 20 || got.Instances.ByState["running"] != 6 || got.Instances.ByState["hibernated"] != 5 {
		t.Fatalf("unexpected instance counts: %+v", got.Instances)
	}
	if got.Instances.RunningCPUMillis != 16000 || got.Instances.RunningMemoryBytes != 32<<30 {
		t.Fatalf("running resources = (%d, %d), want (16000, %d)",
			got.Instances.RunningCPUMillis, got.Instances.RunningMemoryBytes, int64(32<<30))
	}
	if got.Targets.TenantTargetsReady != 1 || got.Targets.PoolTargetsReady != 1 {
		t.Fatalf("unexpected targets: %+v", got.Targets)
	}
	if got.ImageBuilds.Active != 2 || got.ImageBuilds.Failed24h != 1 {
		t.Fatalf("unexpected image builds: %+v", got.ImageBuilds)
	}
	if len(got.Daily) != 2 || got.Daily[0].InstanceRunningSeconds != 7200 ||
		got.Daily[1].VCPUSeconds != 14400 || got.Daily[1].WakeCount != 9 ||
		got.Daily[1].WakeDurationMS != 4200 || got.Daily[1].WakeDurationCount != 4 || got.Daily[1].WakeFailedCount != 1 {
		t.Fatalf("unexpected daily: %+v", got.Daily)
	}
	if len(got.TopTenants) != 1 || got.TopTenants[0].ID != "tnt_a" || got.TopTenants[0].ProjectsCount != 5 || !got.TopTenants[0].CreatedAt.Equal(created) {
		t.Fatalf("unexpected top tenants: %+v", got.TopTenants)
	}
}

func TestPlatformOverviewBatchErrorPropagation(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	boom := errors.New("image build query failed")
	st := &overviewFakeStore{
		fixture: overviewFixture{
			failQuery: "PlatformImageBuildSummary",
			failErr:   boom,
		},
	}
	svc := NewPlatformService(st, nil, DeploymentInfo{})
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})

	_, err := svc.Overview(ctx, 7, "UTC", now)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if !st.resultsClosed {
		t.Fatal("expected BatchResults to be closed on error")
	}
}

func TestPlatformOverviewEmptyData(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	st := &overviewFakeStore{}
	svc := NewPlatformService(st, nil, DeploymentInfo{})
	ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})

	got, err := svc.Overview(ctx, 0, "", now)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if len(got.Daily) != 7 || got.Instances.Total != 0 || got.Instances.ByState == nil || len(got.TopTenants) != 0 {
		t.Fatalf("unexpected empty overview: %+v", got)
	}
}

type idempotencyKeyScopeStore struct {
	Store
	deletedArgs []any
	records     map[string]sqlc.HttpIdempotencyRecord
}

func (s *idempotencyKeyScopeStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *idempotencyKeyScopeStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "DeleteExpiredHTTPIdempotency"):
		s.deletedArgs = append([]any(nil), args...)
		tid, uid, key := args[0].(string), args[1].(string), args[2].(string)
		now := args[3].(pgtype.Timestamptz).Time
		k := tid + ":" + uid + ":" + key
		if rec, ok := s.records[k]; ok && !rec.ExpiresAt.Time.After(now) {
			delete(s.records, k)
		}
		return pgconn.NewCommandTag("DELETE 1"), nil
	case strings.Contains(query, "CreateHTTPIdempotency"):
		tid, uid, key := args[0].(string), args[1].(string), args[2].(string)
		k := tid + ":" + uid + ":" + key
		if _, exists := s.records[k]; exists {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		s.records[k] = sqlc.HttpIdempotencyRecord{
			TenantID:                 tid,
			UserID:                   uid,
			IdempotencyKey:           key,
			RequestFingerprint:       args[3].(string),
			AuthorizationFingerprint: args[4].(string),
			Status:                   "pending",
			ExpiresAt:                args[5].(pgtype.Timestamptz),
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
	}
}

func (s *idempotencyKeyScopeStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListMyProjectRoles") {
		return &structRows[sqlc.ListMyProjectRolesRow]{idx: -1}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func (s *idempotencyKeyScopeStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "GetHTTPIdempotency") {
		k := args[0].(string) + ":" + args[1].(string) + ":" + args[2].(string)
		if rec, ok := s.records[k]; ok {
			return funcRow{scan: func(dest ...any) error { return scanStructFields(rec, dest...) }}
		}
		return errRow{err: pgx.ErrNoRows}
	}
	return errRow{err: errors.New("unexpected queryRow: " + query)}
}

type overviewFixedClock struct{ at time.Time }

func (c overviewFixedClock) Now() time.Time { return c.at }

func TestHTTPIdempotencyReserveScopesExpiredDeleteToKey(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	masterKey, err := secret.ParseMasterKey(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	st := &idempotencyKeyScopeStore{
		records: map[string]sqlc.HttpIdempotencyRecord{
			"tnt_1:usr_1:key_expired_target": {
				TenantID: "tnt_1", UserID: "usr_1", IdempotencyKey: "key_expired_target",
				RequestFingerprint: "old_fp", AuthorizationFingerprint: "old_auth", Status: "completed",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
			},
			"tnt_1:usr_1:key_expired_other": {
				TenantID: "tnt_1", UserID: "usr_1", IdempotencyKey: "key_expired_other",
				RequestFingerprint: "other_fp", AuthorizationFingerprint: "other_auth", Status: "completed",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			},
		},
	}
	clk := overviewFixedClock{at: now}
	svc := NewHTTPIdempotencyService(st, box, clk, audit.NewRecorder(clk))

	cached, err := svc.Reserve(t.Context(), "tnt_1", "usr_1", "key_expired_target", "new_fp")
	if err != nil {
		t.Fatalf("Reserve expired key: %v", err)
	}
	if cached != nil {
		t.Fatalf("expected nil cached response on expired key reuse, got %+v", cached)
	}
	if len(st.deletedArgs) != 4 || st.deletedArgs[2] != "key_expired_target" {
		t.Fatalf("DeleteExpiredHTTPIdempotency args = %v, want scoped to key_expired_target", st.deletedArgs)
	}
	if _, stillPresent := st.records["tnt_1:usr_1:key_expired_other"]; !stillPresent {
		t.Fatal("Reserve must not delete unrelated expired keys for the same user")
	}
	if got := st.records["tnt_1:usr_1:key_expired_target"]; got.Status != "pending" || got.RequestFingerprint != "new_fp" {
		t.Fatalf("unexpected reserved record: %+v", got)
	}
}

func BenchmarkPlatformOverviewBatch(b *testing.B) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	ctx := auth.WithIdentity(b.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})

	b.Run("batched-1rtt-1ms", func(b *testing.B) {
		st := &overviewFakeStore{fixture: overviewFixture{rtt: time.Millisecond}}
		svc := NewPlatformService(st, nil, DeploymentInfo{})
		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.Overview(ctx, 7, "UTC", now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.sentBatches)/float64(b.N), "batches/op")
		b.ReportMetric(float64(st.queuedQueries)/float64(b.N), "queries/op")
	})
}
