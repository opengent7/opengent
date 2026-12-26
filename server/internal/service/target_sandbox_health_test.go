package service

import (
	"bytes"
	"context"
	"encoding/json"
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
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type healthStubDriver struct {
	mu          sync.Mutex
	checked     []string
	results     map[string]provider.SandboxCheck
	skipHistory bool
	calls       atomic.Int64
}

func (d *healthStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{UserIsolation: true}
}

func (d *healthStubDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	d.calls.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.skipHistory {
		d.checked = append(d.checked, t.ID)
	}
	if r, ok := d.results[t.ID]; ok {
		return r
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *healthStubDriver) checkedSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.checked)
	slices.Sort(out)
	return out
}

type fakeSandboxHealthDB struct {
	mu                 sync.Mutex
	driverSettings     []byte
	driverSettingsErr  error
	driverSettingsHook func(call int) ([]byte, error)
	listHealthRowsErr  error
	listTenantsErr     error
	getConfigErr       error
	onGetConfig        func(tenantID, targetID string)
	healthRows         []sqlc.ListPlatformTargetHealthRowsRow
	tenants            map[string]sqlc.Tenant
	configs            map[string]sqlc.TargetSandboxConfig
	updatedHealthy     map[string]bool
	casMismatch        map[string]bool
	skipHistory        bool

	listHealthRowsCalls    atomic.Int64
	getDriverSettingsCalls atomic.Int64
	listTenantsCalls       atomic.Int64
	getConfigCalls         atomic.Int64
	setCheckCalls          atomic.Int64
	getConfigTargets       []string
}

func (*fakeSandboxHealthDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *fakeSandboxHealthDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: ListPlatformTargetHealthRows "):
		db.listHealthRowsCalls.Add(1)
		if db.listHealthRowsErr != nil {
			return nil, db.listHealthRowsErr
		}
		rows := slices.Clone(db.healthRows)
		return &sliceStructRows[sqlc.ListPlatformTargetHealthRowsRow]{items: rows}, nil
	case strings.Contains(query, "-- name: ListTenants "):
		db.listTenantsCalls.Add(1)
		if db.listTenantsErr != nil {
			return nil, db.listTenantsErr
		}
		var out []sqlc.Tenant
		var wantIDs []string
		for _, a := range args {
			if s, ok := a.([]string); ok {
				wantIDs = s
			}
		}
		for _, id := range wantIDs {
			if tn, ok := db.tenants[id]; ok && !tn.System && tn.Status == domain.TenantActive {
				out = append(out, tn)
			}
		}
		return &sliceStructRows[sqlc.Tenant]{items: out}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (db *fakeSandboxHealthDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	switch {
	case strings.Contains(query, "-- name: GetSandboxDriverSettings "):
		call := int(db.getDriverSettingsCalls.Add(1))
		hook := db.driverSettingsHook
		settings := db.driverSettings
		serr := db.driverSettingsErr
		db.mu.Unlock()
		if hook != nil {
			raw, herr := hook(call)
			if herr != nil {
				return secretSingleRow{err: herr}
			}
			if len(raw) == 0 {
				return secretSingleRow{err: pgx.ErrNoRows}
			}
			return secretSingleRow{vals: []any{raw}}
		}
		if serr != nil {
			return secretSingleRow{err: serr}
		}
		if len(settings) == 0 {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return secretSingleRow{vals: []any{settings}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		db.getConfigCalls.Add(1)
		tenantID := args[0].(string)
		targetID := args[1].(string)
		if !db.skipHistory {
			db.getConfigTargets = append(db.getConfigTargets, tenantID+"/"+targetID)
		}
		hook := db.onGetConfig
		cerr := db.getConfigErr
		db.mu.Unlock()
		if hook != nil {
			hook(tenantID, targetID)
		}
		if cerr != nil {
			return secretSingleRow{err: cerr}
		}
		db.mu.Lock()
		cfg, ok := db.configs[tenantID+"/"+targetID]
		db.mu.Unlock()
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return structSingleRow[sqlc.TargetSandboxConfig]{val: cfg}
	case strings.Contains(query, "-- name: SetTargetSandboxCheckIfCredentialMatches "):
		defer db.mu.Unlock()
		db.setCheckCalls.Add(1)
		tenantID := args[0].(string)
		targetID := args[1].(string)
		healthy := args[4].(bool)
		if db.casMismatch[targetID] || args[13].(int64) != db.configs[tenantID+"/"+targetID].ConfigurationRevision {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		cfg := db.configs[tenantID+"/"+targetID]
		cfg.Healthy = healthy
		cfg.CheckedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		db.configs[tenantID+"/"+targetID] = cfg
		if db.updatedHealthy == nil {
			db.updatedHealthy = map[string]bool{}
		}
		db.updatedHealthy[targetID] = healthy
		return structSingleRow[sqlc.TargetSandboxConfig]{val: cfg}
	default:
		db.mu.Unlock()
		return secretSingleRow{err: pgx.ErrNoRows}
	}
}

type structSingleRow[T any] struct{ val T }

func (r structSingleRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.val)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type sliceStructRows[T any] struct {
	pgx.Rows
	items []T
	idx   int
}

func (*sliceStructRows[T]) Close()     {}
func (*sliceStructRows[T]) Err() error { return nil }
func (r *sliceStructRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *sliceStructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx-1])
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

var errSandboxHealthBatchQueued = errors.New("test: sandbox health batch query queued")

type healthCapturedQuery struct {
	sql  string
	args []any
}

type healthCaptureDBTX struct {
	queries []healthCapturedQuery
}

func (c *healthCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, healthCapturedQuery{sql: sql, args: args})
	return pgconn.CommandTag{}, errSandboxHealthBatchQueued
}

func (c *healthCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, healthCapturedQuery{sql: sql, args: args})
	return nil, errSandboxHealthBatchQueued
}

func (c *healthCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, healthCapturedQuery{sql: sql, args: args})
	return healthCaptureRow{}
}

type healthCaptureRow struct{}

func (healthCaptureRow) Scan(_ ...any) error { return errSandboxHealthBatchQueued }

type healthReplayDBTX struct {
	db       *fakeSandboxHealthDB
	captured []healthCapturedQuery
	used     int
}

func (r *healthReplayDBTX) next() (healthCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return healthCapturedQuery{}, fmt.Errorf("replay exceeded captured query count (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *healthReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *healthReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *healthReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.next()
	if err != nil {
		return secretSingleRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type healthCountingDBTX struct {
	db     *fakeSandboxHealthDB
	onCall func()
}

func (c *healthCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *healthCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *healthCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type fakeSandboxHealthStore struct {
	db          *fakeSandboxHealthDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	readRTTs       atomic.Int64
	writeRTTs      atomic.Int64
}

func (s *fakeSandboxHealthStore) addRTT(readOnly bool, n int64) {
	if readOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *fakeSandboxHealthStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *fakeSandboxHealthStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeSandboxHealthStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	s.addRTT(false, 1)
	err := fn(sqlc.New(&healthCountingDBTX{db: s.db, onCall: func() { s.addRTT(false, 1) }}))
	s.addRTT(false, 1)
	return err
}

func (s *fakeSandboxHealthStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope.ReadOnly, 1)
	err := fn(sqlc.New(&healthCountingDBTX{db: s.db, onCall: func() { s.addRTT(scope.ReadOnly, 1) }}))
	s.addRTT(scope.ReadOnly, 1)
	return err
}

func (s *fakeSandboxHealthStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.addRTT(scope.ReadOnly, 2)
	err := fn(sqlc.New(&healthCountingDBTX{db: s.db, onCall: func() { s.addRTT(scope.ReadOnly, 1) }}), nil)
	s.addRTT(scope.ReadOnly, 1)
	return err
}

type fakeSandboxHealthBatchStore struct {
	fakeSandboxHealthStore
	directBatchErr   func(scope store.Scope) error
	beforeReplayStep func(stepIdx int, scope store.Scope) error
}

func (s *fakeSandboxHealthBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope); err != nil {
			s.addRTT(true, 1)
			return err
		}
	}

	capDB := &healthCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSandboxHealthBatchQueued) {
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

	s.addRTT(true, 1)

	repDB := &healthReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		if s.beforeReplayStep != nil {
			if err := s.beforeReplayStep(i, scope); err != nil {
				return err
			}
		}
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

func newHealthTestBox(t testing.TB) (*secret.Box, func(tenantID, targetID, key string) []byte) {
	t.Helper()
	box, err := secret.New(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(tenantID, targetID, key string) []byte {
		enc, serr := box.Seal([]byte(key), sandboxCredentialPurpose(tenantID, targetID))
		if serr != nil {
			t.Fatal(serr)
		}
		return enc
	}
	return box, seal
}

func TestSandboxTargetHealthSweeperProbesActiveOfferedTargets(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, seal := newHealthTestBox(t)

	for _, mode := range []struct {
		name      string
		makeStore func(db *fakeSandboxHealthDB) (Store, *fakeSandboxHealthStore)
		wantBatch bool
	}{
		{
			name: "WithScopeReadBatch",
			makeStore: func(db *fakeSandboxHealthDB) (Store, *fakeSandboxHealthStore) {
				st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
				return st, &st.fakeSandboxHealthStore
			},
			wantBatch: true,
		},
		{
			name: "FallbackWithScope",
			makeStore: func(db *fakeSandboxHealthDB) (Store, *fakeSandboxHealthStore) {
				st := &fakeSandboxHealthStore{db: db}
				return st, st
			},
			wantBatch: false,
		},
	} {
		t.Run(mode.name, func(t *testing.T) {
			db := &fakeSandboxHealthDB{
				driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
				tenants: map[string]sqlc.Tenant{
					"tnt_1":         {ID: "tnt_1", Status: domain.TenantActive},
					"tnt_suspended": {ID: "tnt_suspended", Status: "suspended"},
					ids.PoolTenant:  {ID: ids.PoolTenant, Status: domain.TenantActive, System: true},
				},
				healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
					{ID: "tgt_degrade", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxHealthy: true, SandboxDriver: domain.SandboxDriverE2B},
					{ID: "tgt_recover", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "2222", SandboxHealthy: false, SandboxDriver: domain.SandboxDriverE2B},
					{ID: "tgt_hidden", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "3333", SandboxHealthy: true, SandboxDriver: domain.SandboxDriverVercel},
					{ID: "tgt_unreg", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "6666", SandboxHealthy: true, SandboxDriver: domain.SandboxDriverDaytona},
					{ID: "tgt_nocred", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "", SandboxHealthy: false, SandboxDriver: domain.SandboxDriverE2B},
					{ID: "tgt_susp", TenantID: "tnt_suspended", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "4444", SandboxHealthy: true, SandboxDriver: domain.SandboxDriverE2B},
					{ID: "tgt_pool", TenantID: ids.PoolTenant, Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "5555", SandboxHealthy: true, SandboxDriver: domain.SandboxDriverE2B},
				},
				configs: map[string]sqlc.TargetSandboxConfig{
					"tnt_1/tgt_degrade": {
						TargetID: "tgt_degrade", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
						Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_degrade", "sk-1111"), KeyLast4: "1111", Healthy: true,
					},
					"tnt_1/tgt_recover": {
						TargetID: "tgt_recover", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
						Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_recover", "sk-2222"), KeyLast4: "2222", Healthy: false, ConfigurationRevision: 7,
					},
					"tnt_1/tgt_hidden": {
						TargetID: "tgt_hidden", TenantID: "tnt_1", Driver: domain.SandboxDriverVercel, Hosting: domain.SandboxSaaS,
						Endpoint: "https://api.vercel.com", CredentialEnc: seal("tnt_1", "tgt_hidden", "sk-3333"), KeyLast4: "3333", Healthy: true,
					},
					"tnt_1/tgt_unreg": {
						TargetID: "tgt_unreg", TenantID: "tnt_1", Driver: domain.SandboxDriverDaytona, Hosting: domain.SandboxSaaS,
						Endpoint: "https://api.daytona.io", CredentialEnc: seal("tnt_1", "tgt_unreg", "sk-6666"), KeyLast4: "6666", Healthy: true,
					},
					"tnt_suspended/tgt_susp": {
						TargetID: "tgt_susp", TenantID: "tnt_suspended", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
						Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_suspended", "tgt_susp", "sk-4444"), KeyLast4: "4444", Healthy: true,
					},
				},
			}

			e2bDrv := &healthStubDriver{
				results: map[string]provider.SandboxCheck{
					"tgt_degrade": {Reachable: false, Authorized: false, Error: "dial timeout"},
					"tgt_recover": {Reachable: true, Authorized: true},
				},
			}
			vercelDrv := &healthStubDriver{}

			st, metrics := mode.makeStore(db)
			targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
			targets.SetK8sCredentials(box)
			targets.SetSandboxDrivers(map[string]SandboxDriver{
				domain.SandboxDriverE2B:    e2bDrv,
				domain.SandboxDriverVercel: vercelDrv,
			})

			sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := sweeper.SweepOnce(context.Background()); err != nil {
				t.Fatalf("SweepOnce() err = %v", err)
			}

			if got := e2bDrv.checkedSnapshot(); !slices.Equal(got, []string{"tgt_degrade", "tgt_recover"}) {
				t.Fatalf("e2b checked = %v, want [tgt_degrade tgt_recover]", got)
			}
			if len(vercelDrv.checkedSnapshot()) != 0 {
				t.Fatalf("hidden vercel driver must not be probed, got %v", vercelDrv.checkedSnapshot())
			}
			if db.getDriverSettingsCalls.Load() != 1 {
				t.Fatalf("GetSandboxDriverSettings calls = %d, want 1 (sweep-level only)", db.getDriverSettingsCalls.Load())
			}
			if db.getConfigCalls.Load() != 2 {
				t.Fatalf("GetTargetSandboxConfig calls = %d, want 2 (hidden/unregistered targets must be skipped before probing), read targets = %v",
					db.getConfigCalls.Load(), db.getConfigTargets)
			}
			if mode.wantBatch {
				// 1 discovery batch (2 steps: health rows + driver settings) + 1 ListTenants batch + 2 per-target config batches = 4 batch calls.
				if metrics.batchCalls.Load() != 4 {
					t.Fatalf("WithScopeReadBatch calls = %d, want 4", metrics.batchCalls.Load())
				}
				if len(metrics.batchStepCounts) < 2 || metrics.batchStepCounts[0] != 2 || metrics.batchStepCounts[1] != 1 {
					t.Fatalf("batchStepCounts = %v, want first two batches [2, 1]", metrics.batchStepCounts)
				}
				if metrics.readRTTs.Load() != 4 {
					t.Fatalf("pre-probe read RTTs = %d, want 4 (1 discovery + 1 tenants + 2*1 config)", metrics.readRTTs.Load())
				}
				// Only the 2 CAS writes should use WithScope.
				if metrics.withScopeCalls.Load() != 2 {
					t.Fatalf("WithScope calls = %d, want 2 (CAS writes only)", metrics.withScopeCalls.Load())
				}
			}
			if db.updatedHealthy["tgt_degrade"] {
				t.Fatal("tgt_degrade should be recorded unhealthy")
			}
			if !db.updatedHealthy["tgt_recover"] {
				t.Fatal("tgt_recover should be recorded healthy")
			}

			// CAS mismatch still skips write and health-change log.
			db.casMismatch = map[string]bool{"tgt_recover": true}
			delete(db.updatedHealthy, "tgt_recover")
			e2bDrv.results["tgt_recover"] = provider.SandboxCheck{Error: "stale"}
			var logs bytes.Buffer
			targets.logger = slog.New(slog.NewTextHandler(&logs, nil))
			if err := targets.ProbeSandboxHealth(context.Background(), "tnt_1", "tgt_recover"); err != nil {
				t.Fatal(err)
			}
			if _, written := db.updatedHealthy["tgt_recover"]; written || bytes.Contains(logs.Bytes(), []byte("health changed")) {
				t.Fatal("stale health result was written or reported")
			}
		})
	}
}

func TestSandboxTargetHealthSweeperDriverSettingsErrNoRowsAndInvalid(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, seal := newHealthTestBox(t)

	t.Run("ErrNoRowsUsesZeroDefaults", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			driverSettings: nil, // simulates pgx.ErrNoRows
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_1", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
				{ID: "tgt_2", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "2222", SandboxDriver: domain.SandboxDriverVercel},
			},
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_1": {
					TargetID: "tgt_1", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_1", "sk-1111"), KeyLast4: "1111",
				},
				"tnt_1/tgt_2": {
					TargetID: "tgt_2", TenantID: "tnt_1", Driver: domain.SandboxDriverVercel, Hosting: domain.SandboxSaaS,
					Endpoint: "https://api.vercel.com", Options: []byte(`{"team_id":"team_1","project_id":"prj_1"}`),
					CredentialEnc: seal("tnt_1", "tgt_2", "sk-2222"), KeyLast4: "2222",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		vercelDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{
			domain.SandboxDriverE2B:    e2bDrv,
			domain.SandboxDriverVercel: vercelDrv,
		})

		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() err = %v", err)
		}
		if got := e2bDrv.checkedSnapshot(); !slices.Equal(got, []string{"tgt_1"}) {
			t.Fatalf("e2b checked = %v, want [tgt_1]", got)
		}
		if got := vercelDrv.checkedSnapshot(); !slices.Equal(got, []string{"tgt_2"}) {
			t.Fatalf("vercel checked = %v, want [tgt_2]", got)
		}
		if db.getDriverSettingsCalls.Load() != 1 {
			t.Fatalf("GetSandboxDriverSettings calls = %d, want 1", db.getDriverSettingsCalls.Load())
		}
		if st.readRTTs.Load() != 4 {
			t.Fatalf("pre-probe read RTTs = %d, want 4", st.readRTTs.Load())
		}
	})

	t.Run("InvalidSettingsBlocksAllDriversBeforeTenantReads", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			driverSettings: []byte(`{"hidden_drivers":123}`), // triggers SandboxDriverSettings{Invalid: true}
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_1", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
			},
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_1": {
					TargetID: "tgt_1", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_1", "sk-1111"), KeyLast4: "1111",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{domain.SandboxDriverE2B: e2bDrv})

		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() err = %v", err)
		}
		if len(e2bDrv.checkedSnapshot()) != 0 {
			t.Fatalf("invalid driver settings must deny all drivers, probed %v", e2bDrv.checkedSnapshot())
		}
		if db.listTenantsCalls.Load() != 0 {
			t.Fatalf("ListTenants calls = %d, want 0 when all targets filtered out", db.listTenantsCalls.Load())
		}
		if db.getConfigCalls.Load() != 0 {
			t.Fatalf("GetTargetSandboxConfig calls = %d, want 0", db.getConfigCalls.Load())
		}
		if db.setCheckCalls.Load() != 0 {
			t.Fatalf("SetTargetSandboxCheckIfCredentialMatches calls = %d, want 0", db.setCheckCalls.Load())
		}
		if st.readRTTs.Load() != 1 {
			t.Fatalf("pre-probe read RTTs = %d, want 1 (single discovery batch only)", st.readRTTs.Load())
		}
	})
}

func TestSandboxTargetHealthSweeperDriverSettingsErrorFallsBackWithoutAbortingSweep(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, seal := newHealthTestBox(t)

	t.Run("TransientDiscoveryErrorRecoversPerTarget", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			driverSettingsHook: func(call int) ([]byte, error) {
				if call == 1 {
					return nil, errors.New("transient settings read error")
				}
				return []byte(`{"hidden_drivers":["vercel"]}`), nil
			},
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_e2b", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
				{ID: "tgt_vercel", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "2222", SandboxDriver: domain.SandboxDriverVercel},
			},
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_e2b": {
					TargetID: "tgt_e2b", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_e2b", "sk-1111"), KeyLast4: "1111",
				},
				"tnt_1/tgt_vercel": {
					TargetID: "tgt_vercel", TenantID: "tnt_1", Driver: domain.SandboxDriverVercel, Hosting: domain.SandboxSaaS,
					Endpoint: "https://api.vercel.com", CredentialEnc: seal("tnt_1", "tgt_vercel", "sk-2222"), KeyLast4: "2222",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		vercelDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{
			domain.SandboxDriverE2B:    e2bDrv,
			domain.SandboxDriverVercel: vercelDrv,
		})

		var logs bytes.Buffer
		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(&logs, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() must not fail on settings read error, got %v", err)
		}
		if got := e2bDrv.checkedSnapshot(); !slices.Equal(got, []string{"tgt_e2b"}) {
			t.Fatalf("e2b checked = %v, want [tgt_e2b]", got)
		}
		if len(vercelDrv.checkedSnapshot()) != 0 {
			t.Fatalf("hidden vercel must not be probed on fallback, got %v", vercelDrv.checkedSnapshot())
		}
		// 1 failed discovery settings read + 2 per-target fallback settings reads = 3.
		if db.getDriverSettingsCalls.Load() != 3 {
			t.Fatalf("GetSandboxDriverSettings calls = %d, want 3 (1 discovery + 2 per-target fallback)", db.getDriverSettingsCalls.Load())
		}
		if !bytes.Contains(logs.Bytes(), []byte("falling back to per-target lookup")) {
			t.Fatalf("expected fallback warning log, got %q", logs.String())
		}
	})

	t.Run("PersistentSettingsErrorStillReturnsNilSweep", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			driverSettingsErr: errors.New("persistent settings table error"),
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_1", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
			},
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_1": {
					TargetID: "tgt_1", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_1", "sk-1111"), KeyLast4: "1111",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{domain.SandboxDriverE2B: e2bDrv})

		var logs bytes.Buffer
		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(&logs, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() must return nil even when settings read persistently fails, got %v", err)
		}
		if len(e2bDrv.checkedSnapshot()) != 0 {
			t.Fatalf("must not probe when settings read fails, probed %v", e2bDrv.checkedSnapshot())
		}
		if db.getDriverSettingsCalls.Load() != 2 {
			t.Fatalf("GetSandboxDriverSettings calls = %d, want 2", db.getDriverSettingsCalls.Load())
		}
		if !bytes.Contains(logs.Bytes(), []byte("probe sandbox target health")) {
			t.Fatalf("expected per-target probe warning log, got %q", logs.String())
		}
	})

	t.Run("ListHealthRowsErrorStillFailsSweep", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			listHealthRowsErr: errors.New("health rows query failed"),
		}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.SetK8sCredentials(box)
		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := sweeper.SweepOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "health rows query failed") {
			t.Fatalf("SweepOnce() err = %v, want listHealthRowsErr", err)
		}
	})

	t.Run("BatchAbortBeforeStep1ReplayReturnsRealErrorWithoutFallback", func(t *testing.T) {
		batchAbortErr := errors.New("batch transport aborted before step 1 replay")
		db := &fakeSandboxHealthDB{
			driverSettings: []byte(`{}`),
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_1", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
			},
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_1": {
					TargetID: "tgt_1", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_1", "sk-1111"), KeyLast4: "1111",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{
			fakeSandboxHealthStore: fakeSandboxHealthStore{db: db},
			beforeReplayStep: func(stepIdx int, _ store.Scope) error {
				if stepIdx == 1 {
					return batchAbortErr
				}
				return nil
			},
		}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{domain.SandboxDriverE2B: e2bDrv})

		var logs bytes.Buffer
		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(&logs, nil)))
		err := sweeper.SweepOnce(context.Background())
		if !errors.Is(err, batchAbortErr) {
			t.Fatalf("SweepOnce() err = %v, want %v", err, batchAbortErr)
		}
		if errors.Is(err, errSandboxHealthBatchQueued) {
			t.Fatalf("SweepOnce() leaked capture sentinel: %v", err)
		}
		if bytes.Contains(logs.Bytes(), []byte("falling back")) || bytes.Contains(logs.Bytes(), []byte("queued")) {
			t.Fatalf("unexpected fallback or sentinel log: %q", logs.String())
		}
		if db.listTenantsCalls.Load() != 0 || db.getConfigCalls.Load() != 0 || db.setCheckCalls.Load() != 0 || e2bDrv.calls.Load() != 0 {
			t.Fatalf("sweep must abort without downstream work: listTenants=%d getConfig=%d setCheck=%d probes=%d",
				db.listTenantsCalls.Load(), db.getConfigCalls.Load(), db.setCheckCalls.Load(), e2bDrv.calls.Load())
		}
	})
}

func TestSandboxTargetHealthSweeperReverifiesFreshConfigAndChunkedTenants(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, seal := newHealthTestBox(t)

	t.Run("DriverChangedToUnofferedBetweenDiscoveryAndConfigRead", func(t *testing.T) {
		db := &fakeSandboxHealthDB{
			driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
			tenants: map[string]sqlc.Tenant{
				"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			},
			// Discovery sees offered e2b driver...
			healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
				{ID: "tgt_changed", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B},
				{ID: "tgt_cleared", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "2222", SandboxDriver: domain.SandboxDriverE2B},
			},
			// ...but authoritative tenant config was mutated before GetTargetSandboxConfig!
			configs: map[string]sqlc.TargetSandboxConfig{
				"tnt_1/tgt_changed": {
					TargetID: "tgt_changed", TenantID: "tnt_1", Driver: domain.SandboxDriverVercel, Hosting: domain.SandboxSaaS,
					Endpoint: "https://api.vercel.com", CredentialEnc: seal("tnt_1", "tgt_changed", "sk-1111"), KeyLast4: "1111",
				},
				"tnt_1/tgt_cleared": {
					TargetID: "tgt_cleared", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
					Endpoint: "https://e2b.example", CredentialEnc: nil, KeyLast4: "",
				},
			},
		}
		e2bDrv := &healthStubDriver{}
		vercelDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{
			domain.SandboxDriverE2B:    e2bDrv,
			domain.SandboxDriverVercel: vercelDrv,
		})

		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() err = %v", err)
		}
		if len(e2bDrv.checkedSnapshot()) != 0 || len(vercelDrv.checkedSnapshot()) != 0 {
			t.Fatalf("mutated targets must not be probed: e2b=%v vercel=%v", e2bDrv.checkedSnapshot(), vercelDrv.checkedSnapshot())
		}
		if db.setCheckCalls.Load() != 0 {
			t.Fatalf("SetTargetSandboxCheckIfCredentialMatches calls = %d, want 0", db.setCheckCalls.Load())
		}
	})

	t.Run("ChunkedTenantsPipelinedAndDeduped", func(t *testing.T) {
		const totalTenants = sandboxPublishTenantBatch + 5
		db := &fakeSandboxHealthDB{
			driverSettings: []byte(`{}`),
			tenants:        make(map[string]sqlc.Tenant, totalTenants),
			configs:        make(map[string]sqlc.TargetSandboxConfig, totalTenants),
		}
		for i := range totalTenants {
			tid := fmt.Sprintf("tnt_%03d", i)
			tgid := fmt.Sprintf("tgt_%03d", i)
			db.tenants[tid] = sqlc.Tenant{ID: tid, Status: domain.TenantActive}
			row := sqlc.ListPlatformTargetHealthRowsRow{
				ID: tgid, TenantID: tid, Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxDriver: domain.SandboxDriverE2B,
			}
			db.healthRows = append(db.healthRows, row)
			if i == 0 {
				// Duplicate row to verify dedup.
				db.healthRows = append(db.healthRows, row)
			}
			db.configs[tid+"/"+tgid] = sqlc.TargetSandboxConfig{
				TargetID: tgid, TenantID: tid, Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
				Endpoint: "https://e2b.example", CredentialEnc: seal(tid, tgid, "sk-1111"), KeyLast4: "1111",
			}
		}
		e2bDrv := &healthStubDriver{}
		st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
		targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
		targets.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		targets.SetK8sCredentials(box)
		targets.SetSandboxDrivers(map[string]SandboxDriver{domain.SandboxDriverE2B: e2bDrv})

		sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := sweeper.SweepOnce(context.Background()); err != nil {
			t.Fatalf("SweepOnce() err = %v", err)
		}
		if len(e2bDrv.checkedSnapshot()) != totalTenants {
			t.Fatalf("checked = %d, want %d (deduped)", len(e2bDrv.checkedSnapshot()), totalTenants)
		}
		if db.listTenantsCalls.Load() != 2 {
			t.Fatalf("ListTenants calls = %d, want 2 chunks", db.listTenantsCalls.Load())
		}
		// Batch 0: 2 steps (health rows + settings), Batch 1: 2 steps (2 ListTenants chunks pipelined in 1 RTT).
		if len(st.batchStepCounts) < 2 || st.batchStepCounts[0] != 2 || st.batchStepCounts[1] != 2 {
			t.Fatalf("batchStepCounts[:2] = %v, want [2 2]", st.batchStepCounts[:min(2, len(st.batchStepCounts))])
		}
		// Pre-probe RTTs: 1 (discovery+settings) + 1 (both ListTenants chunks) + totalTenants (config reads).
		if got, want := st.readRTTs.Load(), int64(2+totalTenants); got != want {
			t.Fatalf("pre-probe read RTTs = %d, want %d", got, want)
		}
	})
}

func TestProbeSandboxHealthStandaloneUsesReadBatch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, seal := newHealthTestBox(t)

	db := &fakeSandboxHealthDB{
		driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
		configs: map[string]sqlc.TargetSandboxConfig{
			"tnt_1/tgt_1": {
				TargetID: "tgt_1", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
				Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_1", "sk-1111"), KeyLast4: "1111", Healthy: false,
			},
		},
	}
	e2bDrv := &healthStubDriver{
		results: map[string]provider.SandboxCheck{
			"tgt_1": {Reachable: true, Authorized: true},
		},
	}
	st := &fakeSandboxHealthBatchStore{fakeSandboxHealthStore: fakeSandboxHealthStore{db: db}}
	targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
	targets.SetK8sCredentials(box)
	targets.SetSandboxDrivers(map[string]SandboxDriver{domain.SandboxDriverE2B: e2bDrv})

	var logs bytes.Buffer
	targets.logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := targets.ProbeSandboxHealth(context.Background(), "tnt_1", "tgt_1"); err != nil {
		t.Fatalf("ProbeSandboxHealth() err = %v", err)
	}
	if got := e2bDrv.checkedSnapshot(); !slices.Equal(got, []string{"tgt_1"}) {
		t.Fatalf("e2b checked = %v, want [tgt_1]", got)
	}
	if !db.updatedHealthy["tgt_1"] {
		t.Fatal("tgt_1 should be recorded healthy")
	}
	if !bytes.Contains(logs.Bytes(), []byte("sandbox target health changed")) {
		t.Fatalf("expected health changed log, got %q", logs.String())
	}
	// Standalone ProbeSandboxHealth: 1 platform read batch (settings) + 1 tenant read batch (config) = 2 pre-probe RTTs (down from 6).
	if st.batchCalls.Load() != 2 {
		t.Fatalf("WithScopeReadBatch calls = %d, want 2", st.batchCalls.Load())
	}
	if st.readRTTs.Load() != 2 {
		t.Fatalf("pre-probe read RTTs = %d, want 2 (1 settings + 1 config)", st.readRTTs.Load())
	}
	if st.withScopeCalls.Load() != 1 {
		t.Fatalf("WithScope calls = %d, want 1 (CAS write only)", st.withScopeCalls.Load())
	}
	if !st.batchScopes[0].Platform || !st.batchScopes[0].ReadOnly {
		t.Fatalf("first batch scope = %+v, want Platform+ReadOnly", st.batchScopes[0])
	}
	if st.batchScopes[1].TenantID != "tnt_1" || !st.batchScopes[1].ReadOnly {
		t.Fatalf("second batch scope = %+v, want TenantID=tnt_1+ReadOnly", st.batchScopes[1])
	}

	// Standalone ProbeSandboxHealth with Invalid settings must deny probing.
	db.driverSettings = []byte(`{invalid`)
	e2bDrv.checked = nil
	if err := targets.ProbeSandboxHealth(context.Background(), "tnt_1", "tgt_1"); err != nil {
		t.Fatalf("ProbeSandboxHealth() with invalid settings err = %v", err)
	}
	if len(e2bDrv.checkedSnapshot()) != 0 {
		t.Fatalf("invalid settings must block standalone ProbeSandboxHealth, got %v", e2bDrv.checkedSnapshot())
	}
}

// runLegacySandboxHealthSweep mirrors the pre-optimization SweepOnce + ProbeSandboxHealth
// execution path (WithScope discovery + per-target WithScope driver settings + WithScope config + CAS write)
// for honest Before vs After benchmarking.
func runLegacySandboxHealthSweep(ctx context.Context, st Store, targets *TargetService) error {
	var discovered []sandboxHealthTarget
	if err := st.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		activeTenants, byTenant, err := discoverActiveTenantSandboxTargets(ctx, q, "sandbox health sweep", func(row sqlc.ListPlatformTargetHealthRowsRow) bool {
			return row.SandboxKeyLast4 != ""
		})
		if err != nil {
			return err
		}
		for _, tenantID := range activeTenants {
			for _, targetID := range byTenant[tenantID] {
				discovered = append(discovered, sandboxHealthTarget{tenantID: tenantID, targetID: targetID})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(defaultSandboxHealthConcurrency)
	for _, ref := range discovered {
		g.Go(func() error {
			var (
				offering domain.SandboxDriverSettings
				cfg      sqlc.TargetSandboxConfig
				key      []byte
				origEnc  []byte
				skip     bool
			)
			if err := st.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				raw, err := q.GetSandboxDriverSettings(ctx)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if err == nil {
					offering = domain.StoredSandboxDriverSettings(raw)
				}
				return nil
			}); err != nil {
				return nil
			}
			if err := st.WithScope(ctx, store.Scope{TenantID: ref.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
				got, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
					TenantID: ref.tenantID, TargetID: ref.targetID,
				})
				if errors.Is(err, pgx.ErrNoRows) {
					skip = true
					return nil
				}
				if err != nil {
					return err
				}
				if len(got.CredentialEnc) == 0 || !offering.Offered(got.Driver) {
					skip = true
					return nil
				}
				if _, ok := targets.sandboxDriver(got.Driver); !ok {
					skip = true
					return nil
				}
				if err := targets.validateStoredSandboxOptions(got); err != nil {
					return err
				}
				decrypted, err := targets.box.Open(got.CredentialEnc, sandboxCredentialPurpose(ref.tenantID, ref.targetID))
				if err != nil {
					return err
				}
				cfg = got
				key = decrypted
				origEnc = bytes.Clone(got.CredentialEnc)
				return nil
			}); err != nil || skip {
				return nil
			}
			defer clear(key)
			raw, err := targets.runSandboxProbe(ctx, ref.tenantID, cfg, string(key))
			clear(key)
			if err != nil {
				return nil
			}
			res := targets.effectiveCheck(cfg, raw)
			checkBytes, err := json.Marshal(raw)
			if err != nil {
				return nil
			}
			_ = st.WithScope(ctx, store.Scope{TenantID: ref.tenantID}, func(q *sqlc.Queries) error {
				_, qerr := q.SetTargetSandboxCheckIfCredentialMatches(ctx, sqlc.SetTargetSandboxCheckIfCredentialMatchesParams{
					TenantID: ref.tenantID, TargetID: ref.targetID, CheckResult: checkBytes,
					CheckedAt: ts(res.CheckedAt), Healthy: res.OK(), CredentialEnc: origEnc,
					Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint,
					SandboxUrl: cfg.SandboxUrl, PlatformEntry: cfg.PlatformEntry,
					Options: cfg.Options, Settings: cfg.Settings, ConfigurationRevision: cfg.ConfigurationRevision,
				})
				return qerr
			})
			return nil
		})
	}
	_ = g.Wait()
	return nil
}

func makeSandboxHealthBenchFixture(b *testing.B, totalTargets, hiddenTargets int) (*fakeSandboxHealthDB, *secret.Box) {
	b.Helper()
	box, seal := newHealthTestBox(b)
	db := &fakeSandboxHealthDB{
		driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
		tenants:        make(map[string]sqlc.Tenant, totalTargets),
		configs:        make(map[string]sqlc.TargetSandboxConfig, totalTargets),
		skipHistory:    true,
	}
	for i := range totalTargets {
		tid := fmt.Sprintf("tnt_%03d", i)
		tgid := fmt.Sprintf("tgt_%03d", i)
		driver := domain.SandboxDriverE2B
		hosting := domain.SandboxSelfHosted
		endpoint := "https://e2b.example"
		if i < hiddenTargets {
			driver = domain.SandboxDriverVercel
			hosting = domain.SandboxSaaS
			endpoint = "https://api.vercel.com"
		}
		db.tenants[tid] = sqlc.Tenant{ID: tid, Status: domain.TenantActive}
		db.healthRows = append(db.healthRows, sqlc.ListPlatformTargetHealthRowsRow{
			ID: tgid, TenantID: tid, Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxHealthy: true, SandboxDriver: driver,
		})
		db.configs[tid+"/"+tgid] = sqlc.TargetSandboxConfig{
			TargetID: tgid, TenantID: tid, Driver: driver, Hosting: hosting,
			Endpoint: endpoint, CredentialEnc: seal(tid, tgid, "sk-1111"), KeyLast4: "1111", Healthy: true,
		}
	}
	return db, box
}

func BenchmarkSandboxHealthSweep(b *testing.B) {
	now := time.Unix(1_800_000_000, 0).UTC()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, scenario := range []struct {
		name          string
		totalTargets  int
		hiddenTargets int
	}{
		{name: "50Targets_AllOffered", totalTargets: 50, hiddenTargets: 0},
		{name: "50Targets_HalfHidden", totalTargets: 50, hiddenTargets: 25},
	} {
		b.Run(scenario.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run("Before_Legacy_6TPreProbeRTTs", func(b *testing.B) {
						db, box := makeSandboxHealthBenchFixture(b, scenario.totalTargets, scenario.hiddenTargets)
						st := &fakeSandboxHealthStore{db: db, rttDelay: rtt.delay, skipHistory: true}
						e2bDrv := &healthStubDriver{skipHistory: true}
						vercelDrv := &healthStubDriver{skipHistory: true}
						targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
						targets.SetK8sCredentials(box)
						targets.SetSandboxDrivers(map[string]SandboxDriver{
							domain.SandboxDriverE2B:    e2bDrv,
							domain.SandboxDriverVercel: vercelDrv,
						})
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := runLegacySandboxHealthSweep(ctx, st, targets); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						wantProbes := int64(b.N * (scenario.totalTargets - scenario.hiddenTargets))
						if got := e2bDrv.calls.Load(); got != wantProbes {
							b.Fatalf("legacy e2b probes = %d, want %d", got, wantProbes)
						}
						if got := vercelDrv.calls.Load(); got != 0 {
							b.Fatalf("legacy hidden vercel probes = %d, want 0", got)
						}
						if got := db.setCheckCalls.Load(); got != wantProbes {
							b.Fatalf("legacy CAS writes = %d, want %d", got, wantProbes)
						}
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "pre_probe_rtts/op")
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "total_rtts/op")
						b.ReportMetric(float64(db.getDriverSettingsCalls.Load())/float64(b.N), "driver_settings_queries/op")
						b.ReportMetric(float64(db.getConfigCalls.Load())/float64(b.N), "config_queries/op")
					})

					b.Run("After_ReadBatch_1TPreProbeRTTs", func(b *testing.B) {
						db, box := makeSandboxHealthBenchFixture(b, scenario.totalTargets, scenario.hiddenTargets)
						st := &fakeSandboxHealthBatchStore{
							fakeSandboxHealthStore: fakeSandboxHealthStore{db: db, rttDelay: rtt.delay, skipHistory: true},
						}
						e2bDrv := &healthStubDriver{skipHistory: true}
						vercelDrv := &healthStubDriver{skipHistory: true}
						targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
						targets.SetK8sCredentials(box)
						targets.SetSandboxDrivers(map[string]SandboxDriver{
							domain.SandboxDriverE2B:    e2bDrv,
							domain.SandboxDriverVercel: vercelDrv,
						})
						sweeper := NewSandboxTargetHealthSweeper(st, targets, discardLogger)
						ctx := context.Background()

						b.ResetTimer()
						for range b.N {
							if err := sweeper.SweepOnce(ctx); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						wantProbes := int64(b.N * (scenario.totalTargets - scenario.hiddenTargets))
						if got := e2bDrv.calls.Load(); got != wantProbes {
							b.Fatalf("after e2b probes = %d, want %d", got, wantProbes)
						}
						if got := vercelDrv.calls.Load(); got != 0 {
							b.Fatalf("after hidden vercel probes = %d, want 0", got)
						}
						if got := db.setCheckCalls.Load(); got != wantProbes {
							b.Fatalf("after CAS writes = %d, want %d", got, wantProbes)
						}
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "pre_probe_rtts/op")
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "total_rtts/op")
						b.ReportMetric(float64(db.getDriverSettingsCalls.Load())/float64(b.N), "driver_settings_queries/op")
						b.ReportMetric(float64(db.getConfigCalls.Load())/float64(b.N), "config_queries/op")
					})
				})
			}
		})
	}
}
