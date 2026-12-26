package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errSandboxSessionBatchQueued = errors.New("test: sqlc query queued into sandbox session read batch")

type sandboxSessionCapturedQuery struct {
	sql  string
	args []any
}

type sandboxSessionCaptureDBTX struct {
	queries []sandboxSessionCapturedQuery
}

func (c *sandboxSessionCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, sandboxSessionCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errSandboxSessionBatchQueued
}

func (c *sandboxSessionCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, sandboxSessionCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errSandboxSessionBatchQueued
}

func (c *sandboxSessionCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, sandboxSessionCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return sandboxSessionCaptureRow{}
}

type sandboxSessionCaptureRow struct{}

func (sandboxSessionCaptureRow) Scan(_ ...any) error { return errSandboxSessionBatchQueued }

type sandboxSessionReplayDBTX struct {
	db       *sandboxSessionFakeDB
	captured []sandboxSessionCapturedQuery
	used     int
}

func (r *sandboxSessionReplayDBTX) nextCaptured() (sandboxSessionCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return sandboxSessionCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *sandboxSessionReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *sandboxSessionReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *sandboxSessionReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return sandboxSessionRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type sandboxSessionCountingDBTX struct {
	db     *sandboxSessionFakeDB
	onCall func()
}

func (c *sandboxSessionCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *sandboxSessionCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *sandboxSessionCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type sandboxSessionRow struct {
	val any
	err error
}

func (r sandboxSessionRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type sandboxSessionDeadlineRecord struct {
	deadline       pgtype.Timestamptz
	tenantID       string
	instanceID     string
	stateChangedAt pgtype.Timestamptz
}

type sandboxSessionFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	instances        []sqlc.AgentInstance
	listErr          error
	platformSettings sqlc.PlatformSetting
	settingsErr      error
	restartingRows   []sqlc.CountRestartingInstancesByTargetRow
	restartingErr    error
	recordErr        error
	warnErr          error

	lastDrivers      []string
	lastTargetIDs    []string
	recordedDeadline []sandboxSessionDeadlineRecord
	warnedIDs        []string
	events           []string

	queries         atomic.Int64
	listCalls       atomic.Int64
	settingsCalls   atomic.Int64
	restartingCalls atomic.Int64
	recordCalls     atomic.Int64
	warnCalls       atomic.Int64
}

func (d *sandboxSessionFakeDB) recordEvent(ev string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	d.mu.Unlock()
}

func (d *sandboxSessionFakeDB) eventSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

func (d *sandboxSessionFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: RecordInstanceSessionDeadline :exec"):
		d.recordCalls.Add(1)
		if len(args) != 4 {
			return pgconn.CommandTag{}, fmt.Errorf("RecordInstanceSessionDeadline args len=%d, want 4", len(args))
		}
		deadline, _ := args[0].(pgtype.Timestamptz)
		tenantID, _ := args[1].(string)
		instID, _ := args[2].(string)
		stateChangedAt, _ := args[3].(pgtype.Timestamptz)
		d.mu.Lock()
		err := d.recordErr
		if !d.skipHistory {
			d.recordedDeadline = append(d.recordedDeadline, sandboxSessionDeadlineRecord{
				deadline:       deadline,
				tenantID:       tenantID,
				instanceID:     instID,
				stateChangedAt: stateChangedAt,
			})
			d.events = append(d.events, "record_deadline:"+instID)
		}
		d.mu.Unlock()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: MarkInstanceSessionWarned :execrows"):
		d.warnCalls.Add(1)
		if len(args) != 4 {
			return pgconn.CommandTag{}, fmt.Errorf("MarkInstanceSessionWarned args len=%d, want 4", len(args))
		}
		instID, _ := args[2].(string)
		d.mu.Lock()
		err := d.warnErr
		if !d.skipHistory {
			d.warnedIDs = append(d.warnedIDs, instID)
			d.events = append(d.events, "mark_warned:"+instID)
		}
		d.mu.Unlock()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("UPDATE 0"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *sandboxSessionFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListSessionCappedInstances :many"):
		d.listCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("ListSessionCappedInstances args len=%d, want 1", len(args))
		}
		drivers, _ := args[0].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastDrivers = append([]string(nil), drivers...)
			d.events = append(d.events, "list_session_capped")
		}
		err := d.listErr
		rows := append([]sqlc.AgentInstance(nil), d.instances...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.AgentInstance]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: CountRestartingInstancesByTarget :many"):
		d.restartingCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("CountRestartingInstancesByTarget args len=%d, want 1", len(args))
		}
		targetIDs, _ := args[0].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastTargetIDs = append([]string(nil), targetIDs...)
			d.events = append(d.events, "count_restarting")
		}
		err := d.restartingErr
		rows := append([]sqlc.CountRestartingInstancesByTargetRow(nil), d.restartingRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.CountRestartingInstancesByTargetRow]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *sandboxSessionFakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetPlatformSettings :one"):
		d.settingsCalls.Add(1)
		d.mu.Lock()
		if !d.skipHistory {
			d.events = append(d.events, "get_platform_settings")
		}
		err := d.settingsErr
		ps := d.platformSettings
		d.mu.Unlock()
		if err != nil {
			return sandboxSessionRow{err: err}
		}
		return sandboxSessionRow{val: ps}

	default:
		return sandboxSessionRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type sandboxSessionBaseStore struct {
	db          *sandboxSessionFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *sandboxSessionBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *sandboxSessionBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *sandboxSessionBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&sandboxSessionCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *sandboxSessionBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&sandboxSessionCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *sandboxSessionBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type sandboxSessionFallbackStore struct {
	sandboxSessionBaseStore
}

type sandboxSessionBatchStore struct {
	sandboxSessionBaseStore
	directBatchErr func(scope store.Scope, call int64) error
}

func (s *sandboxSessionBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	call := s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope, call); err != nil {
			s.addRTT(1)
			return err
		}
	}

	capDB := &sandboxSessionCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSandboxSessionBatchQueued) {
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

	repDB := &sandboxSessionReplayDBTX{db: s.db, captured: capDB.queries}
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
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type sandboxSessionStoreMode struct {
	name  string
	batch bool
	make  func(db *sandboxSessionFakeDB) (Store, *sandboxSessionBaseStore)
}

func sandboxSessionStoreModes() []sandboxSessionStoreMode {
	return []sandboxSessionStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *sandboxSessionFakeDB) (Store, *sandboxSessionBaseStore) {
				st := &sandboxSessionBatchStore{sandboxSessionBaseStore: sandboxSessionBaseStore{db: db}}
				return st, &st.sandboxSessionBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *sandboxSessionFakeDB) (Store, *sandboxSessionBaseStore) {
				st := &sandboxSessionFallbackStore{sandboxSessionBaseStore: sandboxSessionBaseStore{db: db}}
				return st, &st.sandboxSessionBaseStore
			},
		},
	}
}

type fakeSessionDeadlines struct {
	drivers    []string
	deadlineFn func(ctx context.Context, inst provider.Instance) (time.Time, bool, error)
	calls      atomic.Int64
}

func (f *fakeSessionDeadlines) SessionDrivers() []string { return f.drivers }

func (f *fakeSessionDeadlines) SessionDeadline(ctx context.Context, inst provider.Instance) (time.Time, bool, error) {
	f.calls.Add(1)
	if f.deadlineFn != nil {
		return f.deadlineFn(ctx, inst)
	}
	return time.Time{}, false, nil
}

type fakeActivityReader struct {
	calls atomic.Int64
	fn    func(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error)
}

func (f *fakeActivityReader) Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(ctx, inst)
	}
	return runtimeagent.Activity{}, nil
}

func newTestSandboxSessionService(st Store, sessions SessionDeadlines, activity ActivityReader, opts SandboxSessionOptions) *SandboxSessionService {
	if opts.Policy == (domain.SessionRestartPolicy{}) {
		opts.Policy = domain.DefaultSessionRestartPolicy()
		opts.Policy.Jitter = 0
	}
	return NewSandboxSessionService(
		st,
		nil,
		sessions,
		activity,
		nil,
		nil,
		opts,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
}

func makeFreshSessionInstance(id, tenantID, targetID string, now, deadline time.Time) sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:               id,
		TenantID:         tenantID,
		ProjectID:        "prj_1",
		OwnerID:          "usr_1",
		Name:             "inst-" + id,
		State:            string(domain.StateRunning),
		DesiredState:     "running",
		TargetID:         pgtype.Text{String: targetID, Valid: true},
		StateChangedAt:   ts(now.Add(-2 * time.Hour)),
		LastActiveAt:     ts(now.Add(-30 * time.Minute)),
		SessionDeadline:  ts(deadline),
		SessionCheckedAt: ts(now.Add(-time.Minute)),
	}
}

func TestSandboxSessionSweepIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	drivers := []string{"e2b", "vercel"}

	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &sandboxSessionFakeDB{
				platformSettings: sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{}`)},
			}
			st, base := mode.make(db)
			deadlines := &fakeSessionDeadlines{drivers: drivers}
			svc := newTestSandboxSessionService(st, deadlines, &fakeActivityReader{}, SandboxSessionOptions{})

			if err := svc.SweepSessions(t.Context(), now); err != nil {
				t.Fatalf("SweepSessions idle: %v", err)
			}

			if got := db.listCalls.Load(); got != 1 {
				t.Fatalf("ListSessionCappedInstances calls = %d, want 1", got)
			}
			if got := db.settingsCalls.Load(); got != 0 {
				t.Fatalf("GetPlatformSettings calls = %d, want 0 (must short-circuit on empty list)", got)
			}
			if got := db.restartingCalls.Load(); got != 0 {
				t.Fatalf("CountRestartingInstancesByTarget calls = %d, want 0", got)
			}
			if got := deadlines.calls.Load(); got != 0 {
				t.Fatalf("SessionDeadline calls = %d, want 0", got)
			}
			if got := db.recordCalls.Load(); got != 0 {
				t.Fatalf("RecordInstanceSessionDeadline calls = %d, want 0", got)
			}
			if !reflect.DeepEqual(db.lastDrivers, drivers) {
				t.Fatalf("drivers passed = %v, want %v", db.lastDrivers, drivers)
			}

			wantScope := []store.Scope{{Platform: true, ReadOnly: true}}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("simulated RTTs = %d, want 1", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScope) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScope)
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
					t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 3 {
					t.Fatalf("simulated RTTs = %d, want 3", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScope) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScope)
				}
			}
		})
	}
}

func TestSandboxSessionSweepNoDrivers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &sandboxSessionFakeDB{}
			st, base := mode.make(db)
			svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{}, &fakeActivityReader{}, SandboxSessionOptions{})

			if err := svc.SweepSessions(t.Context(), now); err != nil {
				t.Fatalf("SweepSessions no drivers: %v", err)
			}
			if got := db.queries.Load(); got != 0 {
				t.Fatalf("queries = %d, want 0", got)
			}
			if got := base.batchCalls.Load() + base.withScopeCalls.Load(); got != 0 {
				t.Fatalf("store calls = %d, want 0", got)
			}
		})
	}
}

func TestSandboxSessionSweepActiveFreshReadBudget(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	inst := makeFreshSessionInstance("ins_fresh", "tnt_1", "tgt_1", now, now.Add(6*time.Hour))

	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &sandboxSessionFakeDB{
				instances:        []sqlc.AgentInstance{inst},
				platformSettings: sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{"session_restart_warning_minutes":15}`)},
			}
			st, base := mode.make(db)
			deadlines := &fakeSessionDeadlines{drivers: []string{"e2b"}}
			svc := newTestSandboxSessionService(st, deadlines, &fakeActivityReader{}, SandboxSessionOptions{})

			if err := svc.SweepSessions(t.Context(), now); err != nil {
				t.Fatalf("SweepSessions active fresh: %v", err)
			}

			wantEvents := []string{"list_session_capped", "get_platform_settings"}
			if got := db.eventSnapshot(); !reflect.DeepEqual(got, wantEvents) {
				t.Fatalf("events = %v, want %v", got, wantEvents)
			}
			if got := deadlines.calls.Load(); got != 0 {
				t.Fatalf("SessionDeadline calls = %d, want 0", got)
			}
			if got := db.recordCalls.Load(); got != 0 {
				t.Fatalf("RecordInstanceSessionDeadline calls = %d, want 0", got)
			}
			if got := db.restartingCalls.Load(); got != 0 {
				t.Fatalf("CountRestartingInstancesByTarget calls = %d, want 0", got)
			}

			wantScopes := []store.Scope{
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls = %d, want 2", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 2 {
					t.Fatalf("simulated RTTs = %d, want 2", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2", got)
				}
				if got := base.rtts.Load(); got != 6 {
					t.Fatalf("simulated RTTs = %d, want 6", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}
		})
	}
}

func TestSandboxSessionSweepOrderAndSettingsErrorPreservesRefreshDeadlines(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	refreshedDeadline := now.Add(5 * time.Hour)
	staleInst := sqlc.AgentInstance{
		ID:               "ins_stale",
		TenantID:         "tnt_alpha",
		ProjectID:        "prj_1",
		OwnerID:          "usr_1",
		Name:             "stale",
		State:            string(domain.StateRunning),
		DesiredState:     "running",
		TargetID:         pgtype.Text{String: "tgt_1", Valid: true},
		StateChangedAt:   ts(now.Add(-2 * time.Hour)),
		LastActiveAt:     ts(now.Add(-30 * time.Minute)),
		SessionCheckedAt: pgtype.Timestamptz{},
	}

	settingsBoom := errors.New("platform_settings read failed")

	for _, tc := range []struct {
		name        string
		settingsErr error
		wantErr     error
		wantErrSub  string
	}{
		{
			name:        "HappyPath",
			settingsErr: nil,
		},
		{
			name:        "SettingsErrorAfterRefreshDeadlines",
			settingsErr: settingsBoom,
			wantErr:     settingsBoom,
			wantErrSub:  "load sandbox instance settings:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, mode := range sandboxSessionStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					t.Parallel()

					db := &sandboxSessionFakeDB{
						instances:        []sqlc.AgentInstance{staleInst},
						platformSettings: sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{}`)},
						settingsErr:      tc.settingsErr,
					}
					st, base := mode.make(db)
					deadlines := &fakeSessionDeadlines{
						drivers: []string{"e2b"},
						deadlineFn: func(_ context.Context, inst provider.Instance) (time.Time, bool, error) {
							db.recordEvent("session_deadline:" + inst.ID)
							return refreshedDeadline, true, nil
						},
					}
					svc := newTestSandboxSessionService(st, deadlines, &fakeActivityReader{}, SandboxSessionOptions{})

					err := svc.SweepSessions(t.Context(), now)
					if tc.wantErr != nil {
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("SweepSessions err = %v, want errors.Is(%v)", err, tc.wantErr)
						}
						if !strings.Contains(err.Error(), tc.wantErrSub) {
							t.Fatalf("SweepSessions err = %q, want substring %q", err.Error(), tc.wantErrSub)
						}
					} else if err != nil {
						t.Fatalf("SweepSessions err = %v, want nil", err)
					}

					wantEvents := []string{
						"list_session_capped",
						"session_deadline:ins_stale",
						"record_deadline:ins_stale",
						"get_platform_settings",
					}
					if got := db.eventSnapshot(); !reflect.DeepEqual(got, wantEvents) {
						t.Fatalf("execution order = %v, want %v", got, wantEvents)
					}

					if got := db.recordCalls.Load(); got != 1 {
						t.Fatalf("RecordInstanceSessionDeadline calls = %d, want 1", got)
					}
					db.mu.Lock()
					recs := append([]sandboxSessionDeadlineRecord(nil), db.recordedDeadline...)
					db.mu.Unlock()
					if len(recs) != 1 || recs[0].tenantID != "tnt_alpha" || recs[0].instanceID != "ins_stale" || !recs[0].deadline.Time.Equal(refreshedDeadline) {
						t.Fatalf("recorded deadlines = %+v", recs)
					}

					if mode.batch {
						wantBatchScopes := []store.Scope{
							{Platform: true, ReadOnly: true},
							{Platform: true, ReadOnly: true},
						}
						wantWriteScopes := []store.Scope{
							{TenantID: "tnt_alpha"},
						}
						if !reflect.DeepEqual(base.batchScopes, wantBatchScopes) {
							t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantBatchScopes)
						}
						if !reflect.DeepEqual(base.withScopeScopes, wantWriteScopes) {
							t.Fatalf("withScopeScopes (tenant deadline write) = %+v, want %+v", base.withScopeScopes, wantWriteScopes)
						}
					} else {
						wantScopes := []store.Scope{
							{Platform: true, ReadOnly: true},
							{TenantID: "tnt_alpha"},
							{Platform: true, ReadOnly: true},
						}
						if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
							t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
						}
					}
				})
			}
		})
	}
}

func TestSandboxSessionSweepListErrorShortCircuits(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	listBoom := errors.New("list query failed")

	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &sandboxSessionFakeDB{listErr: listBoom}
			st, base := mode.make(db)
			deadlines := &fakeSessionDeadlines{drivers: []string{"e2b"}}
			svc := newTestSandboxSessionService(st, deadlines, &fakeActivityReader{}, SandboxSessionOptions{})

			err := svc.SweepSessions(t.Context(), now)
			if !errors.Is(err, listBoom) {
				t.Fatalf("SweepSessions err = %v, want errors.Is(%v)", err, listBoom)
			}
			if !strings.Contains(err.Error(), "list session-capped instances:") {
				t.Fatalf("SweepSessions err = %q, want prefix", err.Error())
			}
			if got := db.settingsCalls.Load(); got != 0 {
				t.Fatalf("GetPlatformSettings calls = %d, want 0", got)
			}
			if got := deadlines.calls.Load(); got != 0 {
				t.Fatalf("SessionDeadline calls = %d, want 0", got)
			}
			if mode.batch && base.batchCalls.Load() != 1 {
				t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
			}
		})
	}

	t.Run("WithScopeReadBatchDirectError", func(t *testing.T) {
		t.Parallel()

		directErr := errors.New("begin tx: connection refused")
		db := &sandboxSessionFakeDB{}
		st := &sandboxSessionBatchStore{
			sandboxSessionBaseStore: sandboxSessionBaseStore{db: db},
			directBatchErr: func(store.Scope, int64) error {
				return directErr
			},
		}
		svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: []string{"e2b"}}, &fakeActivityReader{}, SandboxSessionOptions{})

		err := svc.SweepSessions(t.Context(), now)
		if !errors.Is(err, directErr) {
			t.Fatalf("SweepSessions err = %v, want errors.Is(%v)", err, directErr)
		}
		if !strings.Contains(err.Error(), "list session-capped instances:") {
			t.Fatalf("SweepSessions err = %q, want prefix", err.Error())
		}
		if got := db.queries.Load(); got != 0 {
			t.Fatalf("queries = %d, want 0", got)
		}
	})
}

func TestSandboxSessionSettingsParsingAndErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		row         sqlc.PlatformSetting
		settingsErr error
		want        domain.SandboxInstanceSettings
		wantErrIs   error
		wantErrSub  string
	}{
		{
			name: "ValidJSON",
			row: sqlc.PlatformSetting{
				ID:              "default",
				SandboxInstance: []byte(`{"session_restart_notify_tenant_admins":true,"session_restart_warning_minutes":15,"egress_reapply_on_startup":true}`),
			},
			want: domain.SandboxInstanceSettings{
				SessionRestartNotifyTenantAdmins: true,
				SessionRestartWarningMinutes:     15,
				EgressReapplyOnStartup:           true,
			},
		},
		{
			name: "EmptyJSONReturnsDefaults",
			row:  sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{}`)},
			want: domain.SandboxInstanceSettings{},
		},
		{
			name: "NilBytesReturnsDefaults",
			row:  sqlc.PlatformSetting{ID: "default", SandboxInstance: nil},
			want: domain.SandboxInstanceSettings{},
		},
		{
			name: "OutOfRangeWarningMinutesClampedToZero",
			row:  sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{"session_restart_warning_minutes":9999}`)},
			want: domain.SandboxInstanceSettings{SessionRestartWarningMinutes: 0},
		},
		{
			name:       "InvalidJSONPropagatesError",
			row:        sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{bad-json`)},
			wantErrSub: "parse sandbox instance settings:",
		},
		{
			name:        "ErrNoRowsParityWithScope",
			settingsErr: pgx.ErrNoRows,
			wantErrIs:   pgx.ErrNoRows,
			wantErrSub:  "load sandbox instance settings:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			type result struct {
				settings domain.SandboxInstanceSettings
				errMsg   string
				hasErr   bool
			}
			var results []result

			for _, mode := range sandboxSessionStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &sandboxSessionFakeDB{
						platformSettings: tc.row,
						settingsErr:      tc.settingsErr,
					}
					st, base := mode.make(db)
					svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: []string{"e2b"}}, &fakeActivityReader{}, SandboxSessionOptions{})

					got, err := svc.settings(t.Context())
					if tc.wantErrIs != nil || tc.wantErrSub != "" {
						if err == nil {
							t.Fatalf("settings() err = nil, want error")
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("settings() err = %v, want errors.Is(%v)", err, tc.wantErrIs)
						}
						if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
							t.Fatalf("settings() err = %q, want substring %q", err.Error(), tc.wantErrSub)
						}
						if !strings.Contains(err.Error(), "load sandbox instance settings:") {
							t.Fatalf("settings() err = %q, want wrap prefix", err.Error())
						}
						if errors.Is(err, errSandboxSessionBatchQueued) {
							t.Fatalf("settings() leaked internal capture sentinel: %v", err)
						}
					} else {
						if err != nil {
							t.Fatalf("settings() err = %v, want nil", err)
						}
						if got != tc.want {
							t.Fatalf("settings() = %+v, want %+v", got, tc.want)
						}
					}

					wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
					if mode.batch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 1 {
							t.Fatalf("batchCalls=%d withScopeCalls=%d rtts=%d, want 1/0/1",
								base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
						}
						if !reflect.DeepEqual(base.batchScopes, wantScopes) {
							t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
						}
					} else {
						if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 || base.rtts.Load() != 3 {
							t.Fatalf("withScopeCalls=%d batchCalls=%d rtts=%d, want 1/0/3",
								base.withScopeCalls.Load(), base.batchCalls.Load(), base.rtts.Load())
						}
						if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
							t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
						}
					}

					res := result{settings: got, hasErr: err != nil}
					if err != nil {
						res.errMsg = err.Error()
					}
					results = append(results, res)
				})
			}

			if len(results) == 2 && results[0] != results[1] {
				t.Fatalf("WithScopeReadBatch vs FallbackWithScope parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestSandboxSessionSweepWarningAndRestartingByTargetOrder(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	inst := makeFreshSessionInstance("ins_candidate", "tnt_warn", "tgt_busy", now, now.Add(15*time.Minute))

	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &sandboxSessionFakeDB{
				instances: []sqlc.AgentInstance{inst},
				platformSettings: sqlc.PlatformSetting{
					ID:              "default",
					SandboxInstance: []byte(`{"session_restart_warning_minutes":15}`),
				},
				restartingRows: []sqlc.CountRestartingInstancesByTargetRow{
					{TargetID: "tgt_busy", Restarting: 5},
				},
			}
			st, base := mode.make(db)
			activity := &fakeActivityReader{}
			svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: []string{"e2b"}}, activity, SandboxSessionOptions{
				MaxRestarts: 5,
			})

			if err := svc.SweepSessions(t.Context(), now); err != nil {
				t.Fatalf("SweepSessions candidate: %v", err)
			}

			wantEvents := []string{
				"list_session_capped",
				"get_platform_settings",
				"mark_warned:ins_candidate",
				"count_restarting",
			}
			if got := db.eventSnapshot(); !reflect.DeepEqual(got, wantEvents) {
				t.Fatalf("execution order = %v, want %v", got, wantEvents)
			}
			if got := activity.calls.Load(); got != 0 {
				t.Fatalf("activity calls = %d, want 0 (deferred because target already at MaxRestarts)", got)
			}
			if !reflect.DeepEqual(db.lastTargetIDs, []string{"tgt_busy"}) {
				t.Fatalf("CountRestartingInstancesByTarget targetIDs = %v, want [tgt_busy]", db.lastTargetIDs)
			}

			wantReadScopes := []store.Scope{
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 3 {
					t.Fatalf("batchCalls = %d, want 3", got)
				}
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls (warnBeforeForce tenant tx) = %d, want 1", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantReadScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantReadScopes)
				}
				wantWriteScopes := []store.Scope{{TenantID: "tnt_warn"}}
				if !reflect.DeepEqual(base.withScopeScopes, wantWriteScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantWriteScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 4 {
					t.Fatalf("withScopeCalls = %d, want 4", got)
				}
			}
		})
	}
}

func TestSandboxSessionRestartingByTargetErrorsAndEmpty(t *testing.T) {
	t.Parallel()

	countBoom := errors.New("count restarting failed")

	for _, mode := range sandboxSessionStoreModes() {
		t.Run(mode.name+"/Empty", func(t *testing.T) {
			t.Parallel()
			db := &sandboxSessionFakeDB{}
			st, base := mode.make(db)
			svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: []string{"e2b"}}, &fakeActivityReader{}, SandboxSessionOptions{})

			got, err := svc.restartingByTarget(t.Context(), map[string]bool{"tgt_a": true, "tgt_b": true})
			if err != nil {
				t.Fatalf("restartingByTarget empty: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("restartingByTarget empty = %#v, want non-nil empty map", got)
			}
			slices.Sort(db.lastTargetIDs)
			if !reflect.DeepEqual(db.lastTargetIDs, []string{"tgt_a", "tgt_b"}) {
				t.Fatalf("targetIDs = %v, want [tgt_a tgt_b]", db.lastTargetIDs)
			}
			if mode.batch {
				if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
			} else {
				if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 3 {
					t.Fatalf("withScopeCalls=%d rtts=%d, want 1/3", base.withScopeCalls.Load(), base.rtts.Load())
				}
			}
		})

		t.Run(mode.name+"/Error", func(t *testing.T) {
			t.Parallel()
			db := &sandboxSessionFakeDB{restartingErr: countBoom}
			st, _ := mode.make(db)
			svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: []string{"e2b"}}, &fakeActivityReader{}, SandboxSessionOptions{})

			got, err := svc.restartingByTarget(t.Context(), map[string]bool{"tgt_a": true})
			if !errors.Is(err, countBoom) {
				t.Fatalf("restartingByTarget err = %v, want errors.Is(%v)", err, countBoom)
			}
			if !strings.Contains(err.Error(), "count restarting instances:") {
				t.Fatalf("restartingByTarget err = %q, want prefix", err.Error())
			}
			if got != nil {
				t.Fatalf("restartingByTarget map on err = %#v, want nil", got)
			}
		})
	}
}

func BenchmarkSandboxSessionSweep(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	drivers := []string{"e2b", "vercel"}
	activeInsts := []sqlc.AgentInstance{
		makeFreshSessionInstance("ins_1", "tnt_1", "tgt_1", now, now.Add(8*time.Hour)),
		makeFreshSessionInstance("ins_2", "tnt_2", "tgt_1", now, now.Add(10*time.Hour)),
		makeFreshSessionInstance("ins_3", "tnt_3", "tgt_2", now, now.Add(12*time.Hour)),
	}
	candidateInsts := []sqlc.AgentInstance{
		makeFreshSessionInstance("ins_cand_1", "tnt_1", "tgt_1", now, now.Add(15*time.Minute)),
		makeFreshSessionInstance("ins_cand_2", "tnt_2", "tgt_2", now, now.Add(18*time.Minute)),
	}
	candidateRestarting := []sqlc.CountRestartingInstancesByTargetRow{
		{TargetID: "tgt_1", Restarting: 5},
		{TargetID: "tgt_2", Restarting: 5},
	}

	type benchScenario struct {
		name           string
		beforeLabel    string
		afterLabel     string
		instances      []sqlc.AgentInstance
		restartingRows []sqlc.CountRestartingInstancesByTargetRow
	}

	scenarios := []benchScenario{
		{
			name:        "IdleSweep",
			beforeLabel: "Before_WithScope_3RTTs",
			afterLabel:  "After_WithScopeReadBatch_1RTT",
		},
		{
			name:        "ActiveSweep",
			beforeLabel: "Before_WithScope_6RTTs",
			afterLabel:  "After_WithScopeReadBatch_2RTTs",
			instances:   activeInsts,
		},
		{
			name:           "ActiveSweepWithCandidates",
			beforeLabel:    "Before_WithScope_9RTTs",
			afterLabel:     "After_WithScopeReadBatch_3RTTs",
			instances:      candidateInsts,
			restartingRows: candidateRestarting,
		},
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, sc := range scenarios {
				b.Run(sc.name, func(b *testing.B) {
					b.Run(sc.beforeLabel, func(b *testing.B) {
						db := &sandboxSessionFakeDB{
							skipHistory:      true,
							instances:        sc.instances,
							platformSettings: sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{}`)},
							restartingRows:   sc.restartingRows,
						}
						st := &sandboxSessionFallbackStore{
							sandboxSessionBaseStore: sandboxSessionBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: drivers}, &fakeActivityReader{}, SandboxSessionOptions{MaxRestarts: 5})
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := svc.SweepSessions(ctx, now); err != nil {
								b.Fatalf("SweepSessions: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run(sc.afterLabel, func(b *testing.B) {
						db := &sandboxSessionFakeDB{
							skipHistory:      true,
							instances:        sc.instances,
							platformSettings: sqlc.PlatformSetting{ID: "default", SandboxInstance: []byte(`{}`)},
							restartingRows:   sc.restartingRows,
						}
						st := &sandboxSessionBatchStore{
							sandboxSessionBaseStore: sandboxSessionBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := newTestSandboxSessionService(st, &fakeSessionDeadlines{drivers: drivers}, &fakeActivityReader{}, SandboxSessionOptions{MaxRestarts: 5})
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := svc.SweepSessions(ctx, now); err != nil {
								b.Fatalf("SweepSessions: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
