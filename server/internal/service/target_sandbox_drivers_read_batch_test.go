package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errSandboxDriversBatchQueued = errors.New("test: sqlc query queued into sandbox drivers read batch")

type sandboxDriversCapturedQuery struct {
	sql  string
	args []any
}

type sandboxDriversCaptureDBTX struct {
	queries []sandboxDriversCapturedQuery
}

func (c *sandboxDriversCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, sandboxDriversCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errSandboxDriversBatchQueued
}

func (c *sandboxDriversCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, sandboxDriversCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errSandboxDriversBatchQueued
}

func (c *sandboxDriversCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, sandboxDriversCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return sandboxDriversCaptureRow{}
}

type sandboxDriversCaptureRow struct{}

func (sandboxDriversCaptureRow) Scan(_ ...any) error { return errSandboxDriversBatchQueued }

type sandboxDriversBoolRow struct {
	val bool
	err error
}

func (r sandboxDriversBoolRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bool row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*bool) = r.val
	return nil
}

type sandboxDriversBytesRow struct {
	val []byte
	err error
}

func (r sandboxDriversBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	return nil
}

type sandboxDriversReplayDBTX struct {
	db       *sandboxDriversFakeDB
	captured []sandboxDriversCapturedQuery
	used     int
}

func (r *sandboxDriversReplayDBTX) nextCaptured(sql string, args []any) (sandboxDriversCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return sandboxDriversCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return sandboxDriversCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return sandboxDriversCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *sandboxDriversReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *sandboxDriversReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *sandboxDriversReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return sandboxDriversBytesRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type sandboxDriversFakeDB struct {
	mu          sync.Mutex
	queryCounts map[string]int

	allowsSaaS        bool
	allowsSaaSErr     error
	driverSettings    []byte
	driverSettingsErr error
	relaySettings     []byte
	relaySettingsErr  error
	allowsRelay       bool
	allowsRelayErr    error
}

func (db *sandboxDriversFakeDB) record(name string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.queryCounts == nil {
		db.queryCounts = map[string]int{}
	}
	db.queryCounts[name]++
}

func (db *sandboxDriversFakeDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCounts[name]
}

func (db *sandboxDriversFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *sandboxDriversFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *sandboxDriversFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "TenantAllowsSaaSSandbox"):
		db.record("TenantAllowsSaaSSandbox")
		return sandboxDriversBoolRow{val: db.allowsSaaS, err: db.allowsSaaSErr}
	case strings.Contains(query, "GetSandboxDriverSettings"):
		db.record("GetSandboxDriverSettings")
		return sandboxDriversBytesRow{val: db.driverSettings, err: db.driverSettingsErr}
	case strings.Contains(query, "GetRelaySettings"):
		db.record("GetRelaySettings")
		return sandboxDriversBytesRow{val: db.relaySettings, err: db.relaySettingsErr}
	case strings.Contains(query, "TenantAllowsRelay"):
		db.record("TenantAllowsRelay")
		return sandboxDriversBoolRow{val: db.allowsRelay, err: db.allowsRelayErr}
	default:
		return sandboxDriversBytesRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type sandboxDriversFallbackStore struct {
	db             *sandboxDriversFakeDB
	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	scopes         []store.Scope
}

func (s *sandboxDriversFallbackStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *sandboxDriversFallbackStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *sandboxDriversFallbackStore) WithScope(_ context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db))
}

func (s *sandboxDriversFallbackStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db), nil)
}

type sandboxDriversBatchStore struct {
	sandboxDriversFallbackStore
	batchCalls    atomic.Int64
	queuedQueries atomic.Int64
	batchScopes   []store.Scope
}

func (s *sandboxDriversBatchStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.batchCalls.Add(1)
	s.batchScopes = append(s.batchScopes, sc)
	capDB := &sandboxDriversCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSandboxDriversBatchQueued) {
			return err
		}
		after := len(capDB.queries)
		if after-before > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
	}
	s.queuedQueries.Add(int64(len(capDB.queries)))
	repDB := &sandboxDriversReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if repDB.used-usedBefore != capturedCounts[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, repDB.used-usedBefore, capturedCounts[i])
		}
	}
	if repDB.used != len(capDB.queries) {
		return fmt.Errorf("consumed %d queries on replay, want %d", repDB.used, len(capDB.queries))
	}
	return nil
}

func sandboxDriversCtx(tenantID, userID, role string, super bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: super})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: domain.TenantActive, Role: role, SuperAdmin: super})
}

func newSandboxDriversTestService(st Store, relayEnroll string) *TargetService {
	svc := NewTargetService(st, nil, clock.Real{}, InstallInfo{
		Relay: PlatformAddrs{Enroll: relayEnroll},
	}, nil)
	svc.SetSandboxDrivers(map[string]SandboxDriver{
		domain.SandboxDriverE2B:         targetBatchStubDriver{},
		domain.SandboxDriverOpenSandbox: targetBatchStubDriver{},
	})
	return svc
}

func TestTargetServiceListSandboxDriversWithRelayAuthBeforeDB(t *testing.T) {
	const tenantID = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	const userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"

	cases := []struct {
		name string
		ctx  context.Context
		code errs.Code
	}{
		{
			name: "missing_scope",
			ctx:  context.Background(),
			code: errs.CodeInternal,
		},
		{
			name: "member_lacks_target_manage",
			ctx:  sandboxDriversCtx(tenantID, userID, authz.Member, false),
			code: errs.CodePermissionDenied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &sandboxDriversFakeDB{
				allowsSaaS:     true,
				driverSettings: []byte(`{}`),
				relaySettings:  []byte(`{"platform_entry_chooser":"tenant_admin"}`),
			}
			bs := &sandboxDriversBatchStore{sandboxDriversFallbackStore: sandboxDriversFallbackStore{db: db}}
			svc := newSandboxDriversTestService(bs, "relay.example.com:443")

			_, err := svc.ListSandboxDriversWithRelay(tc.ctx)
			if err == nil {
				t.Fatal("expected auth error")
			}
			if strings.HasPrefix(err.Error(), "target: ") {
				t.Fatalf("auth error must not be wrapped with 'target: ', got %q", err.Error())
			}
			if errs.From(err).Code != tc.code {
				t.Fatalf("got code %v, want %v (err=%v)", errs.From(err).Code, tc.code, err)
			}
			if bs.batchCalls.Load() != 0 || bs.withScopeCalls.Load() != 0 || bs.withTxCalls.Load() != 0 {
				t.Fatalf("expected 0 DB calls on auth failure, got batch=%d scope=%d tx=%d", bs.batchCalls.Load(), bs.withScopeCalls.Load(), bs.withTxCalls.Load())
			}
		})
	}
}

func TestTargetServiceListSandboxDriversWithRelayDualModeParity(t *testing.T) {
	const tenantID = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	const userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"

	cases := []struct {
		name            string
		tenantID        string
		role            string
		super           bool
		relayEnroll     string
		allowsSaaS      bool
		driverSettings  []byte
		relaySettings   []byte
		allowsRelay     bool
		allowsRelayErr  error
		wantBatches     int64
		wantQueries     int64
		wantRelayChecks int
		wantPlatform    bool
		wantAvailable   bool
		wantSelectable  bool
	}{
		{
			name:            "tenant_admin_chooser_1rtt",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"tenant_admin"}`),
			wantBatches:     1,
			wantQueries:     3,
			wantRelayChecks: 0,
			wantAvailable:   true,
			wantSelectable:  true,
		},
		{
			name:            "super_admin_only_chooser_1rtt_non_super",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      false,
			driverSettings:  []byte(`{"hidden_drivers":["e2b"]}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"super_admin_only"}`),
			wantBatches:     1,
			wantQueries:     3,
			wantRelayChecks: 0,
			wantAvailable:   true,
			wantSelectable:  false,
		},
		{
			name:            "by_plan_superadmin_1rtt",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           true,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelay:     false,
			wantBatches:     1,
			wantQueries:     3,
			wantRelayChecks: 0,
			wantAvailable:   true,
			wantSelectable:  true,
		},
		{
			name:            "by_plan_non_superadmin_allowed_2rtt",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelay:     true,
			wantBatches:     2,
			wantQueries:     4,
			wantRelayChecks: 1,
			wantAvailable:   true,
			wantSelectable:  true,
		},
		{
			name:            "by_plan_non_superadmin_denied_2rtt",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelay:     false,
			wantBatches:     2,
			wantQueries:     4,
			wantRelayChecks: 1,
			wantAvailable:   true,
			wantSelectable:  false,
		},
		{
			name:            "by_plan_non_superadmin_missing_plan_pgx_err_no_rows",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelayErr:  pgx.ErrNoRows,
			wantBatches:     2,
			wantQueries:     4,
			wantRelayChecks: 1,
			wantAvailable:   true,
			wantSelectable:  false,
		},
		{
			name:            "relay_unavailable_forces_selectable_false",
			tenantID:        tenantID,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelay:     true,
			wantBatches:     2,
			wantQueries:     4,
			wantRelayChecks: 1,
			wantAvailable:   false,
			wantSelectable:  false,
		},
		{
			name:            "pool_tenant_sets_platform_scope_1rtt",
			tenantID:        ids.PoolTenant,
			role:            authz.TenantAdmin,
			super:           true,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			wantBatches:     1,
			wantQueries:     3,
			wantRelayChecks: 0,
			wantPlatform:    true,
			wantAvailable:   true,
			wantSelectable:  true,
		},
		{
			name:            "pool_tenant_sets_platform_scope_2rtt",
			tenantID:        ids.PoolTenant,
			role:            authz.TenantAdmin,
			super:           false,
			relayEnroll:     "relay.example.com:443",
			allowsSaaS:      true,
			driverSettings:  []byte(`{}`),
			relaySettings:   []byte(`{"platform_entry_chooser":"by_plan"}`),
			allowsRelay:     true,
			wantBatches:     2,
			wantQueries:     4,
			wantRelayChecks: 1,
			wantPlatform:    true,
			wantAvailable:   true,
			wantSelectable:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := sandboxDriversCtx(tc.tenantID, userID, tc.role, tc.super)
			newDB := func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaS:     tc.allowsSaaS,
					driverSettings: tc.driverSettings,
					relaySettings:  tc.relaySettings,
					allowsRelay:    tc.allowsRelay,
					allowsRelayErr: tc.allowsRelayErr,
				}
			}

			refStore := &sandboxDriversFallbackStore{db: newDB()}
			refSvc := newSandboxDriversTestService(refStore, tc.relayEnroll)
			wantDrivers, err := refSvc.ListSandboxDrivers(ctx)
			if err != nil {
				t.Fatalf("reference ListSandboxDrivers: %v", err)
			}
			wantSelectable, err := refSvc.RelaySelectable(ctx)
			if err != nil {
				t.Fatalf("reference RelaySelectable: %v", err)
			}
			want := SandboxDriverListView{
				Drivers:         wantDrivers,
				RelayAvailable:  refSvc.RelayAvailable(),
				RelaySelectable: wantSelectable,
			}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := newDB()
					var st Store
					var bs *sandboxDriversBatchStore
					var fs *sandboxDriversFallbackStore
					if mode == "batch" {
						bs = &sandboxDriversBatchStore{sandboxDriversFallbackStore: sandboxDriversFallbackStore{db: db}}
						st = bs
					} else {
						fs = &sandboxDriversFallbackStore{db: db}
						st = fs
					}
					svc := newSandboxDriversTestService(st, tc.relayEnroll)
					got, err := svc.ListSandboxDriversWithRelay(ctx)
					if err != nil {
						t.Fatalf("ListSandboxDriversWithRelay(%s): %v", mode, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("parity mismatch (%s):\ngot:  %#v\nwant: %#v", mode, got, want)
					}
					if got.RelayAvailable != tc.wantAvailable || got.RelaySelectable != tc.wantSelectable {
						t.Fatalf("relay flags = (%v, %v), want (%v, %v)", got.RelayAvailable, got.RelaySelectable, tc.wantAvailable, tc.wantSelectable)
					}
					if db.count("TenantAllowsRelay") != tc.wantRelayChecks {
						t.Fatalf("TenantAllowsRelay calls = %d, want %d", db.count("TenantAllowsRelay"), tc.wantRelayChecks)
					}
					wantScope := store.Scope{TenantID: tc.tenantID, UserID: userID, Platform: tc.wantPlatform, ReadOnly: true}
					if mode == "batch" {
						if bs.batchCalls.Load() != tc.wantBatches || bs.withScopeCalls.Load() != 0 || bs.withTxCalls.Load() != 0 {
							t.Fatalf("batch calls=%d (want %d), withScope=%d, withTx=%d", bs.batchCalls.Load(), tc.wantBatches, bs.withScopeCalls.Load(), bs.withTxCalls.Load())
						}
						if bs.queuedQueries.Load() != tc.wantQueries {
							t.Fatalf("queuedQueries = %d, want %d", bs.queuedQueries.Load(), tc.wantQueries)
						}
						for i, sc := range bs.batchScopes {
							if sc != wantScope {
								t.Fatalf("batch[%d] scope = %+v, want %+v", i, sc, wantScope)
							}
						}
					} else {
						if fs.withScopeCalls.Load() != tc.wantBatches || fs.withTxCalls.Load() != 0 {
							t.Fatalf("fallback withScope=%d (want %d), withTx=%d", fs.withScopeCalls.Load(), tc.wantBatches, fs.withTxCalls.Load())
						}
						for i, sc := range fs.scopes {
							if sc != wantScope {
								t.Fatalf("fallback[%d] scope = %+v, want %+v", i, sc, wantScope)
							}
						}
					}
				})
			}
		})
	}
}

func TestTargetServiceListSandboxDriversWithRelayErrorPrecedence(t *testing.T) {
	const tenantID = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	const userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
	ctx := sandboxDriversCtx(tenantID, userID, authz.TenantAdmin, false)

	errSaaS := errors.New("boom: saas query")
	errDrivers := errors.New("boom: driver settings query")
	errRelayCfg := errors.New("boom: relay settings query")
	errRelayPlan := errors.New("boom: relay plan query")

	cases := []struct {
		name            string
		db              func() *sandboxDriversFakeDB
		wantErr         error
		wantCode        errs.Code
		wantReason      string
		wantBatches     int64
		wantRelayChecks int
	}{
		{
			name: "saas_error_beats_corrupt_drivers_and_relay_error",
			db: func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaSErr:    errSaaS,
					driverSettings:   []byte(`{invalid-json`),
					relaySettingsErr: errRelayCfg,
				}
			},
			wantErr:         errSaaS,
			wantBatches:     1,
			wantRelayChecks: 0,
		},
		{
			name: "driver_settings_db_error_beats_relay_error",
			db: func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaS:        true,
					driverSettingsErr: errDrivers,
					relaySettingsErr:  errRelayCfg,
				}
			},
			wantErr:         errDrivers,
			wantBatches:     1,
			wantRelayChecks: 0,
		},
		{
			name: "corrupt_driver_settings_beats_relay_error",
			db: func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaS:       true,
					driverSettings:   []byte(`{invalid-json`),
					relaySettingsErr: errRelayCfg,
				}
			},
			wantCode:        errs.CodeInvalidState,
			wantReason:      "invalid_sandbox_driver_settings",
			wantBatches:     1,
			wantRelayChecks: 0,
		},
		{
			name: "relay_settings_db_error_skips_stage2",
			db: func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaS:       true,
					driverSettings:   []byte(`{}`),
					relaySettingsErr: errRelayCfg,
					allowsRelayErr:   errRelayPlan,
				}
			},
			wantErr:         errRelayCfg,
			wantBatches:     1,
			wantRelayChecks: 0,
		},
		{
			name: "relay_plan_db_error_propagates_with_target_wrap",
			db: func() *sandboxDriversFakeDB {
				return &sandboxDriversFakeDB{
					allowsSaaS:     true,
					driverSettings: []byte(`{}`),
					relaySettings:  []byte(`{"platform_entry_chooser":"by_plan"}`),
					allowsRelayErr: errRelayPlan,
				}
			},
			wantErr:         errRelayPlan,
			wantBatches:     2,
			wantRelayChecks: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refStore := &sandboxDriversFallbackStore{db: tc.db()}
			refSvc := newSandboxDriversTestService(refStore, "relay.example.com:443")
			var refErr error
			if _, err := refSvc.ListSandboxDrivers(ctx); err != nil {
				refErr = err
			} else if _, err := refSvc.RelaySelectable(ctx); err != nil {
				refErr = err
			}
			if refErr == nil {
				t.Fatal("expected reference error")
			}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := tc.db()
					var st Store
					var bs *sandboxDriversBatchStore
					var fs *sandboxDriversFallbackStore
					if mode == "batch" {
						bs = &sandboxDriversBatchStore{sandboxDriversFallbackStore: sandboxDriversFallbackStore{db: db}}
						st = bs
					} else {
						fs = &sandboxDriversFallbackStore{db: db}
						st = fs
					}
					svc := newSandboxDriversTestService(st, "relay.example.com:443")
					_, err := svc.ListSandboxDriversWithRelay(ctx)
					if err == nil {
						t.Fatalf("expected error in %s mode", mode)
					}
					if !strings.HasPrefix(err.Error(), "target: ") {
						t.Fatalf("expected 'target: ' prefix, got %q", err.Error())
					}
					if err.Error() != refErr.Error() {
						t.Fatalf("error parity mismatch (%s):\ngot:  %q\nwant: %q", mode, err.Error(), refErr.Error())
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("got err=%v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if tc.wantCode != "" {
						e := errs.From(err)
						if e.Code != tc.wantCode || e.Details["reason"] != tc.wantReason {
							t.Fatalf("got code=%v details=%v, want code=%v reason=%q", e.Code, e.Details, tc.wantCode, tc.wantReason)
						}
					}
					if db.count("TenantAllowsRelay") != tc.wantRelayChecks {
						t.Fatalf("TenantAllowsRelay calls = %d, want %d", db.count("TenantAllowsRelay"), tc.wantRelayChecks)
					}
					if mode == "batch" && bs.batchCalls.Load() != tc.wantBatches {
						t.Fatalf("batch calls = %d, want %d", bs.batchCalls.Load(), tc.wantBatches)
					}
					if mode == "fallback" && fs.withScopeCalls.Load() != tc.wantBatches {
						t.Fatalf("fallback withScopeCalls = %d, want %d", fs.withScopeCalls.Load(), tc.wantBatches)
					}
				})
			}
		})
	}
}
