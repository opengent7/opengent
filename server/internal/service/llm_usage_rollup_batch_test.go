package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errLLMRollupBatchQueued = errors.New("test: sqlc query queued into llm usage rollup read batch")

type llmRollupCapturedQuery struct {
	sql  string
	args []any
}

type llmRollupCaptureDBTX struct {
	queries []llmRollupCapturedQuery
}

func (c *llmRollupCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, llmRollupCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errLLMRollupBatchQueued
}

func (c *llmRollupCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, llmRollupCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errLLMRollupBatchQueued
}

func (c *llmRollupCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, llmRollupCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return llmRollupCaptureRow{}
}

type llmRollupCaptureRow struct{}

func (llmRollupCaptureRow) Scan(_ ...any) error { return errLLMRollupBatchQueued }

type llmRollupReplayDBTX struct {
	db       *llmRollupFakeDB
	captured []llmRollupCapturedQuery
	used     int
}

func (r *llmRollupReplayDBTX) nextCaptured() (llmRollupCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return llmRollupCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *llmRollupReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *llmRollupReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *llmRollupReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return llmRollupScalarRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type llmRollupCountingDBTX struct {
	db     *llmRollupFakeDB
	onCall func()
}

func (c *llmRollupCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *llmRollupCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *llmRollupCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type llmRollupScalarRow struct {
	val pgtype.Timestamptz
	err error
}

func (r llmRollupScalarRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("unexpected scalar scan dest len=%d", len(dest))
	}
	out, ok := dest[0].(*pgtype.Timestamptz)
	if !ok {
		return fmt.Errorf("unexpected scalar scan dest type %T", dest[0])
	}
	*out = r.val
	return nil
}

type llmRollupStringRows struct {
	vals []string
	idx  int
}

func (*llmRollupStringRows) Close()                                       {}
func (*llmRollupStringRows) Err() error                                   { return nil }
func (*llmRollupStringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*llmRollupStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*llmRollupStringRows) RawValues() [][]byte                          { return nil }
func (*llmRollupStringRows) Conn() *pgx.Conn                              { return nil }
func (*llmRollupStringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *llmRollupStringRows) Next() bool                                 { r.idx++; return r.idx < len(r.vals) }
func (r *llmRollupStringRows) Values() ([]any, error)                     { return nil, nil }
func (r *llmRollupStringRows) Scan(dest ...any) error {
	out, ok := dest[0].(*string)
	if !ok {
		return fmt.Errorf("unexpected string scan dest %T", dest[0])
	}
	*out = r.vals[r.idx]
	return nil
}

type llmRollupTimestamptzRows struct {
	vals []pgtype.Timestamptz
	idx  int
}

func (*llmRollupTimestamptzRows) Close()                                       {}
func (*llmRollupTimestamptzRows) Err() error                                   { return nil }
func (*llmRollupTimestamptzRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*llmRollupTimestamptzRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*llmRollupTimestamptzRows) RawValues() [][]byte                          { return nil }
func (*llmRollupTimestamptzRows) Conn() *pgx.Conn                              { return nil }
func (*llmRollupTimestamptzRows) TypeMap() *pgtype.Map                         { return nil }
func (r *llmRollupTimestamptzRows) Next() bool                                 { r.idx++; return r.idx < len(r.vals) }
func (r *llmRollupTimestamptzRows) Values() ([]any, error)                     { return nil, nil }
func (r *llmRollupTimestamptzRows) Scan(dest ...any) error {
	out, ok := dest[0].(*pgtype.Timestamptz)
	if !ok {
		return fmt.Errorf("unexpected timestamptz scan dest %T", dest[0])
	}
	*out = r.vals[r.idx]
	return nil
}

type llmRollupAttempt struct {
	tenantID  string
	status    string
	startedAt time.Time
}

type llmRollupPeriodKey struct {
	tenantID    string
	periodStart time.Time
}

type llmRollupDBOp struct {
	query       string
	tenantID    string
	periodStart time.Time
}

type llmRollupFakeDB struct {
	mu sync.Mutex

	tenants            []string
	attempts           []llmRollupAttempt
	hourly             map[string][]time.Time
	usageEvents        map[string][]time.Time
	attemptUsageEvents map[string][]time.Time
	rollupMarks        map[string][]time.Time
	periodUsageRows    map[llmRollupPeriodKey][]sqlc.ModelUsageForPeriodRow

	overrideRollupWork []sqlc.ListModelUsageRollupWorkPlatformRow

	listDispatchingErr error
	markUnknownErrs    map[string]error
	listRollupWorkErr  error
	deleteMarkErrs     map[llmRollupPeriodKey]error
	periodUsageErrs    map[llmRollupPeriodKey]error
	deleteHourErrs     map[llmRollupPeriodKey]error
	insertHourlyErrs   map[llmRollupPeriodKey]error

	skipHistory bool

	queries              atomic.Int64
	listDispatchingCalls atomic.Int64
	markUnknownCalls     atomic.Int64
	listWorkCalls        atomic.Int64
	listTenantsCalls     atomic.Int64
	latestHourCalls      atomic.Int64
	listPeriodsCalls     atomic.Int64
	listMarksCalls       atomic.Int64
	deleteMarkCalls      atomic.Int64
	usageForPeriodCalls  atomic.Int64
	deleteHourCalls      atomic.Int64
	insertHourlyCalls    atomic.Int64

	markedUnknownTenants []string
	deletedMarks         []llmRollupPeriodKey
	rolledPeriods        []llmRollupPeriodKey
	insertedBatches      []llmRollupPeriodKey
	opLog                []llmRollupDBOp
}

func (d *llmRollupFakeDB) recordOp(query, tenantID string, periodStart time.Time) {
	if d.skipHistory {
		return
	}
	d.opLog = append(d.opLog, llmRollupDBOp{
		query:       query,
		tenantID:    tenantID,
		periodStart: periodStart.UTC(),
	})
}

func (d *llmRollupFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: MarkLLMAttemptsUnknown :execrows"):
		d.markUnknownCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		before := args[1].(pgtype.Timestamptz).Time.UTC()
		d.mu.Lock()
		defer d.mu.Unlock()
		if err := d.markUnknownErrs[tenantID]; err != nil {
			return pgconn.CommandTag{}, err
		}
		if !d.skipHistory {
			d.markedUnknownTenants = append(d.markedUnknownTenants, tenantID)
		}
		var updated int64
		for i := range d.attempts {
			a := &d.attempts[i]
			if a.tenantID == tenantID && a.status == "dispatching" && a.startedAt.UTC().Before(before) {
				a.status = "unknown"
				updated++
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", updated)), nil

	case strings.Contains(sql, "name: DeleteModelUsageRollupMark :execrows"):
		d.deleteMarkCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		start := args[1].(pgtype.Timestamptz).Time.UTC()
		key := llmRollupPeriodKey{tenantID: tenantID, periodStart: start}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.recordOp("DeleteModelUsageRollupMark", tenantID, start)
		if err := d.deleteMarkErrs[key]; err != nil {
			return pgconn.CommandTag{}, err
		}
		if !d.skipHistory {
			d.deletedMarks = append(d.deletedMarks, key)
		}
		var deleted int64
		if marks := d.rollupMarks[tenantID]; len(marks) > 0 {
			kept := marks[:0]
			for _, m := range marks {
				if m.UTC().Equal(start) {
					deleted++
					continue
				}
				kept = append(kept, m)
			}
			d.rollupMarks[tenantID] = kept
		}
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", deleted)), nil

	case strings.Contains(sql, "name: DeleteModelUsageHour :execrows"):
		d.deleteHourCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		start := args[1].(pgtype.Timestamptz).Time.UTC()
		key := llmRollupPeriodKey{tenantID: tenantID, periodStart: start}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.recordOp("DeleteModelUsageHour", tenantID, start)
		if err := d.deleteHourErrs[key]; err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("DELETE 0"), nil

	case strings.Contains(sql, "name: InsertModelUsageHourlyBatch :exec"):
		d.insertHourlyCalls.Add(1)
		tenantID := fmt.Sprint(args[1])
		start := args[14].(pgtype.Timestamptz).Time.UTC()
		key := llmRollupPeriodKey{tenantID: tenantID, periodStart: start}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.recordOp("InsertModelUsageHourlyBatch", tenantID, start)
		if err := d.insertHourlyErrs[key]; err != nil {
			return pgconn.CommandTag{}, err
		}
		if !d.skipHistory {
			d.insertedBatches = append(d.insertedBatches, key)
		}
		if d.hourly == nil {
			d.hourly = make(map[string][]time.Time)
		}
		d.hourly[tenantID] = append(d.hourly[tenantID], start)
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *llmRollupFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListDispatchingLLMAttemptTenantsBefore :many"):
		d.listDispatchingCalls.Add(1)
		before := args[0].(pgtype.Timestamptz).Time.UTC()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.listDispatchingErr != nil {
			return nil, d.listDispatchingErr
		}
		seen := make(map[string]struct{})
		var out []string
		for _, a := range d.attempts {
			if a.status == "dispatching" && a.startedAt.UTC().Before(before) {
				if _, ok := seen[a.tenantID]; !ok {
					seen[a.tenantID] = struct{}{}
					out = append(out, a.tenantID)
				}
			}
		}
		slices.Sort(out)
		return &llmRollupStringRows{vals: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelUsageRollupWorkPlatform :many"):
		d.listWorkCalls.Add(1)
		until := args[0].(pgtype.Timestamptz).Time.UTC()
		floor := args[1].(pgtype.Timestamptz).Time.UTC()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.listRollupWorkErr != nil {
			return nil, d.listRollupWorkErr
		}
		if d.overrideRollupWork != nil {
			rows := append([]sqlc.ListModelUsageRollupWorkPlatformRow(nil), d.overrideRollupWork...)
			return &structRows[sqlc.ListModelUsageRollupWorkPlatformRow]{rows: rows, idx: -1}, nil
		}
		tenants := append([]string(nil), d.tenants...)
		slices.Sort(tenants)
		var out []sqlc.ListModelUsageRollupWorkPlatformRow
		for _, tenantID := range tenants {
			since := floor
			if hrs := d.hourly[tenantID]; len(hrs) > 0 {
				latest := hrs[0].UTC()
				for _, h := range hrs[1:] {
					if hu := h.UTC(); hu.After(latest) {
						latest = hu
					}
				}
				if candidate := latest.Add(-time.Hour); candidate.After(since) {
					since = candidate
				}
			}
			periodSet := make(map[time.Time]struct{})
			for _, ev := range d.usageEvents[tenantID] {
				t := ev.UTC()
				if !t.Before(since) && t.Before(until) {
					periodSet[t.Truncate(time.Hour)] = struct{}{}
				}
			}
			for _, ev := range d.attemptUsageEvents[tenantID] {
				t := ev.UTC()
				if !t.Before(since) && t.Before(until) {
					periodSet[t.Truncate(time.Hour)] = struct{}{}
				}
			}
			for _, m := range d.rollupMarks[tenantID] {
				t := m.UTC()
				if t.Before(until) {
					periodSet[t] = struct{}{}
				}
			}
			periods := make([]time.Time, 0, len(periodSet))
			for p := range periodSet {
				periods = append(periods, p)
			}
			slices.SortFunc(periods, func(a, b time.Time) int { return a.Compare(b) })
			for _, p := range periods {
				out = append(out, sqlc.ListModelUsageRollupWorkPlatformRow{
					TenantID:    tenantID,
					PeriodStart: ts(p),
				})
			}
		}
		return &structRows[sqlc.ListModelUsageRollupWorkPlatformRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ModelUsageForPeriod :many"):
		d.usageForPeriodCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		start := args[1].(pgtype.Timestamptz).Time.UTC()
		key := llmRollupPeriodKey{tenantID: tenantID, periodStart: start}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.recordOp("ModelUsageForPeriod", tenantID, start)
		if err := d.periodUsageErrs[key]; err != nil {
			return nil, err
		}
		if !d.skipHistory {
			d.rolledPeriods = append(d.rolledPeriods, key)
		}
		rows := append([]sqlc.ModelUsageForPeriodRow(nil), d.periodUsageRows[key]...)
		return &structRows[sqlc.ModelUsageForPeriodRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelUsageTenants :many"):
		d.listTenantsCalls.Add(1)
		d.mu.Lock()
		out := append([]string(nil), d.tenants...)
		d.mu.Unlock()
		slices.Sort(out)
		return &llmRollupStringRows{vals: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelUsagePeriods :many"):
		d.listPeriodsCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		since := args[1].(pgtype.Timestamptz).Time.UTC()
		until := args[2].(pgtype.Timestamptz).Time.UTC()
		d.mu.Lock()
		set := make(map[time.Time]struct{})
		for _, ev := range d.usageEvents[tenantID] {
			t := ev.UTC()
			if !t.Before(since) && t.Before(until) {
				set[t.Truncate(time.Hour)] = struct{}{}
			}
		}
		for _, ev := range d.attemptUsageEvents[tenantID] {
			t := ev.UTC()
			if !t.Before(since) && t.Before(until) {
				set[t.Truncate(time.Hour)] = struct{}{}
			}
		}
		d.mu.Unlock()
		var times []time.Time
		for p := range set {
			times = append(times, p)
		}
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		out := make([]pgtype.Timestamptz, 0, len(times))
		for _, p := range times {
			out = append(out, ts(p))
		}
		return &llmRollupTimestamptzRows{vals: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelUsageRollupMarks :many"):
		d.listMarksCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		until := args[1].(pgtype.Timestamptz).Time.UTC()
		d.mu.Lock()
		var times []time.Time
		for _, m := range d.rollupMarks[tenantID] {
			t := m.UTC()
			if t.Before(until) {
				times = append(times, t)
			}
		}
		d.mu.Unlock()
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		out := make([]pgtype.Timestamptz, 0, len(times))
		for _, p := range times {
			out = append(out, ts(p))
		}
		return &llmRollupTimestamptzRows{vals: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *llmRollupFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	if strings.Contains(sql, "name: LatestModelUsageHour :one") {
		d.latestHourCalls.Add(1)
		tenantID := fmt.Sprint(args[0])
		d.mu.Lock()
		hrs := d.hourly[tenantID]
		d.mu.Unlock()
		if len(hrs) == 0 {
			return llmRollupScalarRow{val: pgtype.Timestamptz{Valid: false}}
		}
		latest := hrs[0].UTC()
		for _, h := range hrs[1:] {
			if hu := h.UTC(); hu.After(latest) {
				latest = hu
			}
		}
		return llmRollupScalarRow{val: ts(latest)}
	}
	return llmRollupScalarRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
}

type llmRollupBaseStore struct {
	db          *llmRollupFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *llmRollupBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *llmRollupBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *llmRollupBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&llmRollupCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *llmRollupBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&llmRollupCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *llmRollupBaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&llmRollupCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type llmRollupFallbackStore struct {
	llmRollupBaseStore
}

type llmRollupBatchStore struct {
	llmRollupBaseStore
}

func (s *llmRollupBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.mu.Unlock()
	}

	capDB := &llmRollupCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errLLMRollupBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	repDB := &llmRollupReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

type llmRollupStoreMode struct {
	name  string
	batch bool
	make  func(db *llmRollupFakeDB) (Store, *llmRollupBaseStore)
}

func llmRollupStoreModes() []llmRollupStoreMode {
	return []llmRollupStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *llmRollupFakeDB) (Store, *llmRollupBaseStore) {
				st := &llmRollupBatchStore{llmRollupBaseStore: llmRollupBaseStore{db: db}}
				return st, &st.llmRollupBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *llmRollupFakeDB) (Store, *llmRollupBaseStore) {
				st := &llmRollupFallbackStore{llmRollupBaseStore: llmRollupBaseStore{db: db}}
				return st, &st.llmRollupBaseStore
			},
		},
	}
}

func makeIdleTenantIDs(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("ten_%04d", i+1)
	}
	return out
}

func sampleModelUsageRow(userID string) sqlc.ModelUsageForPeriodRow {
	return sqlc.ModelUsageForPeriodRow{
		UserID:       userID,
		ProjectID:    "prj_1",
		InstanceID:   "ins_1",
		TargetScope:  "tenant",
		RequestCount: 1,
		CostAmount:   zeroCostNumeric,
	}
}

func TestMarkUnknownAttempts_PlatformDiscoveryAndAtomicity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)

	for _, mode := range llmRollupStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			t.Run("100IdlePlus2Dispatching", func(t *testing.T) {
				t.Parallel()
				tenants := makeIdleTenantIDs(102)
				db := &llmRollupFakeDB{
					tenants: tenants,
					attempts: []llmRollupAttempt{
						{tenantID: "ten_0010", status: "dispatching", startedAt: now.Add(-2 * time.Hour)},
						{tenantID: "ten_0010", status: "dispatching", startedAt: now.Add(-90 * time.Minute)},
						{tenantID: "ten_0010", status: "dispatching", startedAt: now.Add(-10 * time.Minute)},
						{tenantID: "ten_0055", status: "dispatching", startedAt: now.Add(-3 * time.Hour)},
						{tenantID: "ten_0077", status: "succeeded", startedAt: now.Add(-3 * time.Hour)},
					},
				}
				st, base := mode.make(db)
				logs := &capturingLogHandler{}
				svc := NewLLMUsageService(st, slog.New(logs))

				n, err := svc.MarkUnknownAttempts(context.Background(), now)
				if err != nil {
					t.Fatalf("MarkUnknownAttempts: %v", err)
				}
				if n != 3 {
					t.Fatalf("marked count = %d, want 3", n)
				}
				if got := db.listDispatchingCalls.Load(); got != 1 {
					t.Fatalf("ListDispatchingLLMAttemptTenantsBefore calls = %d, want 1", got)
				}
				if got := db.listTenantsCalls.Load(); got != 0 {
					t.Fatalf("legacy ListModelUsageTenants calls = %d, want 0", got)
				}
				if got := db.markUnknownCalls.Load(); got != 2 {
					t.Fatalf("MarkLLMAttemptsUnknown calls = %d, want 2 (not 102)", got)
				}
				if !slices.Equal(db.markedUnknownTenants, []string{"ten_0010", "ten_0055"}) {
					t.Fatalf("marked tenants = %v, want [ten_0010 ten_0055]", db.markedUnknownTenants)
				}
				if mode.batch {
					if got := base.batchCalls.Load(); got != 1 {
						t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
					}
					if len(base.batchScopes) != 1 || !base.batchScopes[0].Platform || !base.batchScopes[0].ReadOnly {
						t.Fatalf("discovery batch scope = %+v, want Platform+ReadOnly", base.batchScopes)
					}
					if got := base.withScopeCalls.Load(); got != 2 {
						t.Fatalf("WithScope write calls = %d, want 2", got)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 3 {
						t.Fatalf("fallback WithScope calls = %d, want 3 (1 discovery + 2 writes)", got)
					}
					if !base.withScopeScopes[0].Platform || !base.withScopeScopes[0].ReadOnly {
						t.Fatalf("fallback discovery scope = %+v, want Platform+ReadOnly", base.withScopeScopes[0])
					}
				}
				if got := logs.countLevel(slog.LevelWarn); got != 2 {
					t.Fatalf("warn log count = %d, want 2", got)
				}
			})

			t.Run("ErrorOnTenant1DoesNotBlockTenant2", func(t *testing.T) {
				t.Parallel()
				boom := errors.New("lock timeout on tenant 1")
				db := &llmRollupFakeDB{
					tenants: makeIdleTenantIDs(20),
					attempts: []llmRollupAttempt{
						{tenantID: "ten_0001", status: "dispatching", startedAt: now.Add(-2 * time.Hour)},
						{tenantID: "ten_0002", status: "dispatching", startedAt: now.Add(-2 * time.Hour)},
					},
					markUnknownErrs: map[string]error{"ten_0001": boom},
				}
				st, _ := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				n, err := svc.MarkUnknownAttempts(context.Background(), now)
				if err == nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "ten_0001") {
					t.Fatalf("err = %v, want wrapped %v for ten_0001", err, boom)
				}
				if n != 1 {
					t.Fatalf("marked count = %d, want 1 (ten_0002 must still commit)", n)
				}
				if db.attempts[0].status != "dispatching" || db.attempts[1].status != "unknown" {
					t.Fatalf("attempt statuses = [%s %s], want [dispatching unknown]", db.attempts[0].status, db.attempts[1].status)
				}
			})

			t.Run("ZeroDispatchingTenants", func(t *testing.T) {
				t.Parallel()
				db := &llmRollupFakeDB{
					tenants: makeIdleTenantIDs(100),
					attempts: []llmRollupAttempt{
						{tenantID: "ten_0001", status: "dispatching", startedAt: now.Add(-5 * time.Minute)},
						{tenantID: "ten_0002", status: "succeeded", startedAt: now.Add(-3 * time.Hour)},
					},
				}
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				n, err := svc.MarkUnknownAttempts(context.Background(), now)
				if err != nil {
					t.Fatalf("MarkUnknownAttempts: %v", err)
				}
				if n != 0 {
					t.Fatalf("marked count = %d, want 0", n)
				}
				if got := db.markUnknownCalls.Load(); got != 0 {
					t.Fatalf("MarkLLMAttemptsUnknown calls = %d, want 0", got)
				}
				if mode.batch {
					if got := base.batchCalls.Load(); got != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batch=%d withScope=%d, want 1 and 0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				}
			})

			t.Run("DiscoveryErrorStopsBeforeTenantWrites", func(t *testing.T) {
				t.Parallel()
				boom := errors.New("platform read failed")
				db := &llmRollupFakeDB{
					tenants:            makeIdleTenantIDs(10),
					listDispatchingErr: boom,
				}
				st, base := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				n, err := svc.MarkUnknownAttempts(context.Background(), now)
				if !errors.Is(err, boom) {
					t.Fatalf("err = %v, want %v", err, boom)
				}
				if n != 0 || db.markUnknownCalls.Load() != 0 {
					t.Fatalf("n=%d markCalls=%d, want 0", n, db.markUnknownCalls.Load())
				}
				if mode.batch && base.withScopeCalls.Load() != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", base.withScopeCalls.Load())
				}
			})
		})
	}
}

func TestRollupUsage_IdleFleetZeroTenantTxs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)

	for _, mode := range llmRollupStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &llmRollupFakeDB{
				tenants: makeIdleTenantIDs(100),
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := svc.RollupUsage(context.Background(), now); err != nil {
				t.Fatalf("RollupUsage: %v", err)
			}
			if got := db.listDispatchingCalls.Load(); got != 1 {
				t.Fatalf("ListDispatchingLLMAttemptTenantsBefore calls = %d, want 1", got)
			}
			if got := db.listWorkCalls.Load(); got != 1 {
				t.Fatalf("ListModelUsageRollupWorkPlatform calls = %d, want 1", got)
			}
			if got := db.listTenantsCalls.Load(); got != 0 {
				t.Fatalf("legacy ListModelUsageTenants calls = %d, want 0", got)
			}
			if got := db.markUnknownCalls.Load(); got != 0 {
				t.Fatalf("MarkLLMAttemptsUnknown calls = %d, want 0", got)
			}
			if got := db.deleteMarkCalls.Load(); got != 0 {
				t.Fatalf("DeleteModelUsageRollupMark calls = %d, want 0", got)
			}
			if got := db.usageForPeriodCalls.Load(); got != 0 {
				t.Fatalf("ModelUsageForPeriod calls = %d, want 0", got)
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("WithScopeReadBatch calls = %d, want 2", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("WithScope calls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 2 {
					t.Fatalf("simulated RTTs = %d, want 2", got)
				}
				for i, sc := range base.batchScopes {
					if !sc.Platform || !sc.ReadOnly {
						t.Fatalf("batchScope[%d] = %+v, want Platform+ReadOnly", i, sc)
					}
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("fallback WithScope calls = %d, want 2", got)
				}
			}
		})
	}
}

func TestRollupUsage_DiscoveryAndRollupMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	until := now.UTC().Truncate(time.Hour)
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)

	hFloor := floor
	hBeforeFloor := floor.Add(-time.Hour)
	hLatest := until.Add(-2 * time.Hour)
	hRecompute := hLatest.Add(-time.Hour)
	hBeforeRecompute := hLatest.Add(-2 * time.Hour)
	hLateMark := until.Add(-6 * time.Hour)
	hExpiredMark := floor.Add(-2 * time.Hour)
	hDedup := until.Add(-1 * time.Hour)

	for _, mode := range llmRollupStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			tenants := append(makeIdleTenantIDs(100),
				"ten_new",
				"ten_existing",
				"ten_old_hourly",
				"ten_late_mark",
				"ten_expired_mark",
				"ten_dedup",
			)
			db := &llmRollupFakeDB{
				tenants: tenants,
				hourly: map[string][]time.Time{
					"ten_existing":     {hLatest},
					"ten_old_hourly":   {floor.Add(-5 * time.Hour)},
					"ten_late_mark":    {hLatest},
					"ten_expired_mark": {hLatest},
					"ten_dedup":        {hLatest},
				},
				usageEvents: map[string][]time.Time{
					"ten_new": {
						hBeforeFloor.Add(15 * time.Minute),
						hFloor.Add(10 * time.Minute),
						hDedup.Add(20 * time.Minute),
						until.Add(5 * time.Minute),
					},
					"ten_existing": {
						hBeforeRecompute.Add(5 * time.Minute),
						hRecompute.Add(5 * time.Minute),
						hDedup.Add(5 * time.Minute),
					},
					"ten_old_hourly": {
						hBeforeFloor.Add(5 * time.Minute),
						hFloor.Add(5 * time.Minute),
					},
					"ten_dedup": {
						hDedup.Add(10 * time.Minute),
						hDedup.Add(40 * time.Minute),
					},
				},
				attemptUsageEvents: map[string][]time.Time{
					"ten_dedup": {
						hDedup.Add(25 * time.Minute),
					},
				},
				rollupMarks: map[string][]time.Time{
					"ten_late_mark":    {hLateMark},
					"ten_expired_mark": {hExpiredMark},
					"ten_dedup":        {hDedup},
				},
				periodUsageRows: map[llmRollupPeriodKey][]sqlc.ModelUsageForPeriodRow{
					{tenantID: "ten_late_mark", periodStart: hLateMark}: {sampleModelUsageRow("usr_late")},
					{tenantID: "ten_dedup", periodStart: hDedup}:        {sampleModelUsageRow("usr_dedup")},
				},
			}

			st, base := mode.make(db)
			logs := &capturingLogHandler{}
			svc := NewLLMUsageService(st, slog.New(logs))

			if err := svc.RollupUsage(context.Background(), now); err != nil {
				t.Fatalf("RollupUsage: %v", err)
			}

			wantRolled := []llmRollupPeriodKey{
				{tenantID: "ten_dedup", periodStart: hDedup},
				{tenantID: "ten_existing", periodStart: hRecompute},
				{tenantID: "ten_existing", periodStart: hDedup},
				{tenantID: "ten_late_mark", periodStart: hLateMark},
				{tenantID: "ten_new", periodStart: hFloor},
				{tenantID: "ten_new", periodStart: hDedup},
				{tenantID: "ten_old_hourly", periodStart: hFloor},
			}
			if !slices.Equal(db.rolledPeriods, wantRolled) {
				t.Fatalf("rolledPeriods =\n%v\nwant\n%v", db.rolledPeriods, wantRolled)
			}

			for _, rp := range db.rolledPeriods {
				if rp.tenantID == "ten_expired_mark" {
					t.Fatalf("expired mark tenant must not call RollupPeriod, got %+v", rp)
				}
			}
			if !slices.Contains(db.deletedMarks, llmRollupPeriodKey{tenantID: "ten_expired_mark", periodStart: hExpiredMark}) {
				t.Fatalf("expired mark was not deleted: %+v", db.deletedMarks)
			}
			if got := logs.countLevel(slog.LevelWarn); got != 1 {
				t.Fatalf("warn logs = %d, want 1 (expired outside-window mark)", got)
			}

			var lateOps []string
			for _, op := range db.opLog {
				if op.tenantID == "ten_late_mark" && op.periodStart.Equal(hLateMark) {
					lateOps = append(lateOps, op.query)
				}
			}
			wantLateOps := []string{
				"DeleteModelUsageRollupMark",
				"ModelUsageForPeriod",
				"DeleteModelUsageHour",
				"InsertModelUsageHourlyBatch",
			}
			if !slices.Equal(lateOps, wantLateOps) {
				t.Fatalf("RollupPeriod op ordering = %v, want %v", lateOps, wantLateOps)
			}

			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls = %d, want 2", got)
				}
				if got := base.withScopeCalls.Load(); got != 8 {
					t.Fatalf("withScopeCalls = %d, want 8", got)
				}
				for _, sc := range base.withScopeScopes {
					if sc.Platform || sc.TenantID == "" {
						t.Fatalf("expected tenant-scoped write tx, got %+v", sc)
					}
				}
			}
		})
	}
}

func TestRollupUsage_PerTenantErrorIsolationAndUnsortedRows(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	until := now.UTC().Truncate(time.Hour)
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)
	h1 := until.Add(-3 * time.Hour)
	h2 := until.Add(-2 * time.Hour)
	hExpired := floor.Add(-time.Hour)

	for _, mode := range llmRollupStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			t.Run("TenantARollupErrorDoesNotStopTenantB", func(t *testing.T) {
				t.Parallel()
				boom := errors.New("tenant A rollup failed")
				db := &llmRollupFakeDB{
					tenants: []string{"ten_a", "ten_b"},
					usageEvents: map[string][]time.Time{
						"ten_a": {h1.Add(time.Minute), h2.Add(time.Minute)},
						"ten_b": {h1.Add(time.Minute), h2.Add(time.Minute)},
					},
					periodUsageErrs: map[llmRollupPeriodKey]error{
						{tenantID: "ten_a", periodStart: h1}: boom,
					},
				}
				st, _ := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				err := svc.RollupUsage(context.Background(), now)
				if err == nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "ten_a") {
					t.Fatalf("err = %v, want wrapped %v for ten_a", err, boom)
				}
				wantRolled := []llmRollupPeriodKey{
					{tenantID: "ten_b", periodStart: h1},
					{tenantID: "ten_b", periodStart: h2},
				}
				if !slices.Equal(db.rolledPeriods, wantRolled) {
					t.Fatalf("rolledPeriods = %+v, want %+v", db.rolledPeriods, wantRolled)
				}
			})

			t.Run("TenantADropMarkErrorDoesNotStopTenantB", func(t *testing.T) {
				t.Parallel()
				boom := errors.New("drop outside-window mark failed")
				db := &llmRollupFakeDB{
					tenants: []string{"ten_a", "ten_b"},
					rollupMarks: map[string][]time.Time{
						"ten_a": {hExpired},
					},
					usageEvents: map[string][]time.Time{
						"ten_a": {h1.Add(time.Minute)},
						"ten_b": {h1.Add(time.Minute)},
					},
					deleteMarkErrs: map[llmRollupPeriodKey]error{
						{tenantID: "ten_a", periodStart: hExpired}: boom,
					},
				}
				st, _ := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				err := svc.RollupUsage(context.Background(), now)
				if err == nil || !errors.Is(err, boom) || !strings.Contains(err.Error(), "ten_a") {
					t.Fatalf("err = %v, want wrapped %v for ten_a", err, boom)
				}
				wantRolled := []llmRollupPeriodKey{
					{tenantID: "ten_b", periodStart: h1},
				}
				if !slices.Equal(db.rolledPeriods, wantRolled) {
					t.Fatalf("rolledPeriods = %+v, want %+v", db.rolledPeriods, wantRolled)
				}
			})

			t.Run("MarkUnknownErrorDoesNotSkipRollup", func(t *testing.T) {
				t.Parallel()
				markBoom := errors.New("dispatching scan failed")
				db := &llmRollupFakeDB{
					tenants:            []string{"ten_b"},
					listDispatchingErr: markBoom,
					usageEvents: map[string][]time.Time{
						"ten_b": {h1.Add(time.Minute)},
					},
				}
				st, _ := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				err := svc.RollupUsage(context.Background(), now)
				if !errors.Is(err, markBoom) {
					t.Fatalf("err = %v, want %v", err, markBoom)
				}
				wantRolled := []llmRollupPeriodKey{{tenantID: "ten_b", periodStart: h1}}
				if !slices.Equal(db.rolledPeriods, wantRolled) {
					t.Fatalf("rolledPeriods = %+v, want %+v", db.rolledPeriods, wantRolled)
				}
			})

			t.Run("UnsortedAndDuplicateDiscoveryRowsAreNormalized", func(t *testing.T) {
				t.Parallel()
				db := &llmRollupFakeDB{
					overrideRollupWork: []sqlc.ListModelUsageRollupWorkPlatformRow{
						{TenantID: "ten_b", PeriodStart: ts(h2)},
						{TenantID: "ten_a", PeriodStart: ts(h1)},
						{TenantID: "ten_b", PeriodStart: ts(h1)},
						{TenantID: "ten_a", PeriodStart: ts(hExpired)},
						{TenantID: "ten_a", PeriodStart: ts(h1)},
					},
				}
				st, _ := mode.make(db)
				svc := NewLLMUsageService(st, slog.New(slog.NewTextHandler(io.Discard, nil)))

				if err := svc.RollupUsage(context.Background(), now); err != nil {
					t.Fatalf("RollupUsage: %v", err)
				}
				wantRolled := []llmRollupPeriodKey{
					{tenantID: "ten_a", periodStart: h1},
					{tenantID: "ten_b", periodStart: h1},
					{tenantID: "ten_b", periodStart: h2},
				}
				if !slices.Equal(db.rolledPeriods, wantRolled) {
					t.Fatalf("rolledPeriods = %+v, want %+v", db.rolledPeriods, wantRolled)
				}
				if !slices.Contains(db.deletedMarks, llmRollupPeriodKey{tenantID: "ten_a", periodStart: hExpired}) {
					t.Fatalf("expected ten_a expired mark to be dropped, got %+v", db.deletedMarks)
				}
			})
		})
	}
}

func TestLLMUsagePlatformDiscoverySQLParity(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("..", "store", "queries", "llm_usage.sql"))
	if err != nil {
		t.Fatalf("read llm_usage.sql: %v", err)
	}
	content := string(raw)

	extractQuery := func(name string) string {
		t.Helper()
		marker := "-- name: " + name + " "
		idx := strings.Index(content, marker)
		if idx < 0 {
			t.Fatalf("query %s not found in llm_usage.sql", name)
		}
		rest := content[idx:]
		if next := strings.Index(rest[len(marker):], "\n-- name: "); next >= 0 {
			return rest[:len(marker)+next]
		}
		return rest
	}

	dispatchSQL := extractQuery("ListDispatchingLLMAttemptTenantsBefore")
	for _, want := range []string{
		"-- scope: platform",
		"SELECT DISTINCT tenant_id",
		"FROM llm_attempts",
		"status = 'dispatching'",
		"started_at < sqlc.arg('before')",
		"ORDER BY tenant_id",
	} {
		if !strings.Contains(dispatchSQL, want) {
			t.Fatalf("ListDispatchingLLMAttemptTenantsBefore missing %q:\n%s", want, dispatchSQL)
		}
	}

	rollupSQL := extractQuery("ListModelUsageRollupWorkPlatform")
	for _, want := range []string{
		"-- scope: platform",
		"FROM tenants t",
		"LEFT JOIN LATERAL",
		"FROM llm_usage_hourly h",
		"WHERE h.tenant_id = t.id",
		"ORDER BY h.period_start DESC",
		"LIMIT 1",
		"GREATEST(",
		"sqlc.arg('floor')::timestamptz",
		"lh.period_start - interval '1 hour'",
		"FROM llm_usage_events e",
		"date_trunc('hour', e.occurred_at)::timestamptz",
		"e.occurred_at >= ts.since",
		"e.occurred_at < sqlc.arg('until')::timestamptz",
		"FROM llm_attempt_usage_events a",
		"date_trunc('hour', a.occurred_at)::timestamptz",
		"a.occurred_at >= ts.since",
		"a.occurred_at < sqlc.arg('until')::timestamptz",
		"FROM llm_usage_rollup_marks m",
		"m.period_start < sqlc.arg('until')::timestamptz",
		"ORDER BY ts.tenant_id ASC, w.period_start ASC",
	} {
		if !strings.Contains(rollupSQL, want) {
			t.Fatalf("ListModelUsageRollupWorkPlatform missing %q:\n%s", want, rollupSQL)
		}
	}

	marksIdx := strings.Index(rollupSQL, "FROM llm_usage_rollup_marks m")
	marksBranch := rollupSQL[marksIdx:]
	if strings.Contains(marksBranch, "ts.since") || strings.Contains(marksBranch, "floor") {
		t.Fatalf("llm_usage_rollup_marks branch must be independent of since and floor:\n%s", marksBranch)
	}

	for _, legacy := range []string{
		"ListModelUsageTenants",
		"LatestModelUsageHour",
		"ListModelUsagePeriods",
		"ListModelUsageRollupMarks",
	} {
		_ = extractQuery(legacy)
	}
}

func legacyRollupUsageBefore(ctx context.Context, st Store, now time.Time) error {
	before := ts(now.UTC().Add(-LLMAttemptUnknownAfter))
	var tenants []string
	if err := st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		tenants, err = q.ListModelUsageTenants(ctx)
		return err
	}); err != nil {
		return err
	}
	for _, tenantID := range tenants {
		if err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			_, err := q.MarkLLMAttemptsUnknown(ctx, sqlc.MarkLLMAttemptsUnknownParams{TenantID: tenantID, Before: before})
			return err
		}); err != nil {
			return err
		}
	}
	current := now.UTC().Truncate(time.Hour)
	floor := now.UTC().Add(-UsageEventRetention).Truncate(time.Hour).Add(time.Hour)
	if err := st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		tenants, err = q.ListModelUsageTenants(ctx)
		return err
	}); err != nil {
		return err
	}
	for _, tenantID := range tenants {
		if err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			latest, err := q.LatestModelUsageHour(ctx, tenantID)
			if err != nil {
				return err
			}
			since := floor
			if latest.Valid {
				if t := latest.Time.UTC().Add(-time.Hour); t.After(since) {
					since = t
				}
			}
			if _, err := q.ListModelUsagePeriods(ctx, sqlc.ListModelUsagePeriodsParams{TenantID: tenantID, Since: ts(since), Until: ts(current)}); err != nil {
				return err
			}
			_, err = q.ListModelUsageRollupMarks(ctx, sqlc.ListModelUsageRollupMarksParams{TenantID: tenantID, Until: ts(current)})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func BenchmarkLLMUsageRollupDiscovery(b *testing.B) {
	const numIdleTenants = 100
	tenants := makeIdleTenantIDs(numIdleTenants)
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_PerTenantDiscovery_6Plus8TRTTs", func(b *testing.B) {
				db := &llmRollupFakeDB{
					tenants:     tenants,
					skipHistory: true,
				}
				st := &llmRollupFallbackStore{
					llmRollupBaseStore: llmRollupBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := legacyRollupUsageBefore(ctx, st, now); err != nil {
						b.Fatalf("legacyRollupUsageBefore: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})

			b.Run("After_PlatformReadBatch_2RTTs", func(b *testing.B) {
				db := &llmRollupFakeDB{
					tenants:     tenants,
					skipHistory: true,
				}
				st := &llmRollupBatchStore{
					llmRollupBaseStore: llmRollupBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewLLMUsageService(st, discardLogger)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := svc.RollupUsage(ctx, now); err != nil {
						b.Fatalf("RollupUsage: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})
		})
	}
}
