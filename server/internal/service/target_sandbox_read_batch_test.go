package service

import (
	"bytes"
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
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type sandboxTargetKey struct {
	tenantID string
	targetID string
}

type sandboxTargetReadRow struct {
	val any
	err error
}

func (r sandboxTargetReadRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

func cloneSandboxConfigRow(cfg sqlc.TargetSandboxConfig) sqlc.TargetSandboxConfig {
	out := cfg
	if cfg.CredentialEnc != nil {
		out.CredentialEnc = slices.Clone(cfg.CredentialEnc)
	}
	if cfg.CheckResult != nil {
		out.CheckResult = slices.Clone(cfg.CheckResult)
	}
	if cfg.Options != nil {
		out.Options = slices.Clone(cfg.Options)
	}
	if cfg.Settings != nil {
		out.Settings = slices.Clone(cfg.Settings)
	}
	if cfg.ExtraOptions != nil {
		out.ExtraOptions = slices.Clone(cfg.ExtraOptions)
	}
	return out
}

type sandboxTargetReadFakeDB struct {
	mu sync.Mutex

	configs    map[sandboxTargetKey]sqlc.TargetSandboxConfig
	configErrs map[sandboxTargetKey]error
	listRows   []sqlc.ListRenewableSandboxInstancesRow
	instances  map[sandboxRenewInstanceKey]sqlc.AgentInstance

	skipHistory   bool
	requestedKeys []sandboxTargetKey

	queries          atomic.Int64
	getConfigCalls   atomic.Int64
	listCalls        atomic.Int64
	getInstanceCalls atomic.Int64
}

func (d *sandboxTargetReadFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (d *sandboxTargetReadFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	if strings.Contains(query, "-- name: ListRenewableSandboxInstances :many") {
		d.listCalls.Add(1)
		d.mu.Lock()
		rows := append([]sqlc.ListRenewableSandboxInstancesRow(nil), d.listRows...)
		d.mu.Unlock()
		return &structRows[sqlc.ListRenewableSandboxInstancesRow]{rows: rows, idx: -1}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (d *sandboxTargetReadFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetTargetSandboxConfig :one"):
		d.getConfigCalls.Add(1)
		if len(args) != 2 {
			return sandboxTargetReadRow{err: fmt.Errorf("GetTargetSandboxConfig args len=%d, want 2", len(args))}
		}
		key := sandboxTargetKey{tenantID: fmt.Sprint(args[0]), targetID: fmt.Sprint(args[1])}
		d.mu.Lock()
		if !d.skipHistory {
			d.requestedKeys = append(d.requestedKeys, key)
		}
		err := d.configErrs[key]
		cfg, ok := d.configs[key]
		d.mu.Unlock()
		if err != nil {
			return sandboxTargetReadRow{err: err}
		}
		if !ok {
			return sandboxTargetReadRow{err: pgx.ErrNoRows}
		}
		return sandboxTargetReadRow{val: cloneSandboxConfigRow(cfg)}

	case strings.Contains(query, "-- name: GetInstance :one"):
		d.getInstanceCalls.Add(1)
		if len(args) != 2 {
			return sandboxTargetReadRow{err: fmt.Errorf("GetInstance args len=%d, want 2", len(args))}
		}
		key := sandboxRenewInstanceKey{tenantID: fmt.Sprint(args[0]), id: fmt.Sprint(args[1])}
		d.mu.Lock()
		inst, ok := d.instances[key]
		d.mu.Unlock()
		if !ok {
			return sandboxTargetReadRow{err: pgx.ErrNoRows}
		}
		return sandboxTargetReadRow{val: inst}

	default:
		return sandboxTargetReadRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type sandboxTargetReadBaseStore struct {
	db          *sandboxTargetReadFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int
	observedCtxs    []context.Context

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	batchCalls     atomic.Int64
	queuedQueries  atomic.Int64
	committedTxs   atomic.Int64
	readRTTs       atomic.Int64
	writeRTTs      atomic.Int64
}

func (s *sandboxTargetReadBaseStore) addRTT(readOnly bool, n int64) {
	if readOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *sandboxTargetReadBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *sandboxTargetReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *sandboxTargetReadBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(false, 1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(false, 1) }}))
	s.addRTT(false, 1)
	if err == nil {
		s.committedTxs.Add(1)
	}
	return err
}

func (s *sandboxTargetReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.addRTT(scope.ReadOnly, 1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(scope.ReadOnly, 1) }}))
	s.addRTT(scope.ReadOnly, 1)
	if err == nil {
		s.committedTxs.Add(1)
	}
	return err
}

func (s *sandboxTargetReadBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	s.addRTT(scope.ReadOnly, 2)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(scope.ReadOnly, 1) }}), nil)
	s.addRTT(scope.ReadOnly, 1)
	if err == nil {
		s.committedTxs.Add(1)
	}
	return err
}

type sandboxTargetReadFallbackStore struct {
	sandboxTargetReadBaseStore
}

type sandboxTargetReadBatchStore struct {
	sandboxTargetReadBaseStore
	directBatchErr func(ctx context.Context, scope store.Scope) error
}

func (s *sandboxTargetReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.observedCtxs = append(s.observedCtxs, ctx)
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(ctx, scope); err != nil {
			s.addRTT(true, 1)
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.queuedQueries.Add(int64(len(captured)))
		s.addRTT(true, 1)
		return nil
	}, steps...)
	if err == nil {
		s.committedTxs.Add(1)
	}
	return err
}

type sandboxTargetReadStoreMode struct {
	name  string
	batch bool
	make  func(db *sandboxTargetReadFakeDB) (Store, *sandboxTargetReadBaseStore)
}

func sandboxTargetReadStoreModes() []sandboxTargetReadStoreMode {
	return []sandboxTargetReadStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *sandboxTargetReadFakeDB) (Store, *sandboxTargetReadBaseStore) {
				st := &sandboxTargetReadBatchStore{sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{db: db}}
				return st, &st.sandboxTargetReadBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *sandboxTargetReadFakeDB) (Store, *sandboxTargetReadBaseStore) {
				st := &sandboxTargetReadFallbackStore{sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{db: db}}
				return st, &st.sandboxTargetReadBaseStore
			},
		},
	}
}

func newSandboxTargetTestService(st Store, box *secret.Box) *TargetService {
	svc := NewTargetService(st, nil, clock.Real{}, InstallInfo{}, nil)
	svc.box = box
	d := &healthStubDriver{}
	svc.SetSandboxDrivers(map[string]SandboxDriver{
		domain.SandboxDriverE2B:         d,
		domain.SandboxDriverOpenSandbox: d,
		"acme-v2":                       sandboxExtensionProbe{d},
	})
	return svc
}

func newSandboxTargetTestBox(tb testing.TB, fill byte) *secret.Box {
	tb.Helper()
	box, err := secret.New(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		tb.Fatalf("secret.New: %v", err)
	}
	return box
}

func sealSandboxTargetKey(tb testing.TB, box *secret.Box, tenantID, targetID, apiKey string) []byte {
	tb.Helper()
	enc, err := box.Seal([]byte(apiKey), sandboxCredentialPurpose(tenantID, targetID))
	if err != nil {
		tb.Fatalf("box.Seal: %v", err)
	}
	return enc
}

func TestSandboxTargetReadBatch_HappyPathAndRTTs(t *testing.T) {
	t.Parallel()

	box := newSandboxTargetTestBox(t, 0x31)

	cases := []struct {
		name     string
		tenantID string
		targetID string
		apiKey   string
		cfg      func(enc []byte) sqlc.TargetSandboxConfig
		want     func(apiKey string) sandbox.Target
	}{
		{
			name:     "builtin_e2b_full_fields",
			tenantID: "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7",
			targetID: "tgt_01j9z3k6x8q2w5e7r9t1y3u5i7",
			apiKey:   "e2b-live-secret-9999",
			cfg: func(enc []byte) sqlc.TargetSandboxConfig {
				return sqlc.TargetSandboxConfig{
					TargetID:                   "tgt_01j9z3k6x8q2w5e7r9t1y3u5i7",
					TenantID:                   "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7",
					Driver:                     domain.SandboxDriverE2B,
					Hosting:                    domain.SandboxSelfHosted,
					Endpoint:                   "https://e2b.internal.example",
					SandboxUrl:                 "https://sbx.internal.example",
					EgressPolicy:               domain.SandboxEgressSandbox,
					EgressMode:                 "tunnel",
					CredentialEnc:              enc,
					KeyLast4:                   "9999",
					Options:                    []byte(`{"session_cap":"2h"}`),
					ExtraOptions:               []byte(`{}`),
					Settings:                   []byte(`{"strict_account_checks":true,"custom_images":true,"snapshot_retention":5,"snapshot_expiration_days":14}`),
					ConfigurationRevision:      11,
					CurrentCredentialVersionID: pgtype.Text{String: "scv_01", Valid: true},
				}
			},
			want: func(apiKey string) sandbox.Target {
				return sandbox.Target{
					ID:                    "tgt_01j9z3k6x8q2w5e7r9t1y3u5i7",
					TenantID:              "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7",
					Driver:                domain.SandboxDriverE2B,
					Hosting:               domain.SandboxSelfHosted,
					Endpoint:              "https://e2b.internal.example",
					APIKey:                apiKey,
					ConfigurationRevision: 11,
					CredentialVersionID:   "scv_01",
					Options:               map[string]string{"session_cap": "2h"},
					ExtraOptions:          map[string]string{},
					SandboxURL:            "https://sbx.internal.example",
					ClusterEgress:         false,
					EgressMode:            "tunnel",
					Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(
						[]byte(`{"strict_account_checks":true,"custom_images":true,"snapshot_retention":5,"snapshot_expiration_days":14}`),
					)),
				}
			},
		},
		{
			name:     "extension_driver_with_extra_options_and_cluster_egress",
			tenantID: "tnt_ext",
			targetID: "tgt_ext",
			apiKey:   "acme-key-4242",
			cfg: func(enc []byte) sqlc.TargetSandboxConfig {
				return sqlc.TargetSandboxConfig{
					TargetID:              "tgt_ext",
					TenantID:              "tnt_ext",
					Driver:                "acme-v2",
					Hosting:               domain.SandboxSelfHosted,
					Endpoint:              "https://acme.example",
					EgressPolicy:          domain.SandboxEgressCluster,
					EgressMode:            "direct",
					CredentialEnc:         enc,
					Options:               []byte(`{}`),
					ExtraOptions:          []byte(`{"workspace":"prod","pool":"east"}`),
					Settings:              []byte(`{}`),
					ConfigurationRevision: 4,
				}
			},
			want: func(apiKey string) sandbox.Target {
				return sandbox.Target{
					ID:                    "tgt_ext",
					TenantID:              "tnt_ext",
					Driver:                "acme-v2",
					Hosting:               domain.SandboxSelfHosted,
					Endpoint:              "https://acme.example",
					APIKey:                apiKey,
					ConfigurationRevision: 4,
					Options:               map[string]string{},
					ExtraOptions:          map[string]string{"workspace": "prod", "pool": "east"},
					ClusterEgress:         true,
					EgressMode:            "direct",
					Settings:              sandbox.SettingsFrom(domain.DefaultSandboxTargetSettings()),
				}
			},
		},
		{
			name:     "pool_tenant_stays_tenant_scoped_ro",
			tenantID: ids.PoolTenant,
			targetID: "tgt_pool_1",
			apiKey:   "pool-secret-1234",
			cfg: func(enc []byte) sqlc.TargetSandboxConfig {
				return sqlc.TargetSandboxConfig{
					TargetID:              "tgt_pool_1",
					TenantID:              ids.PoolTenant,
					Driver:                domain.SandboxDriverOpenSandbox,
					Hosting:               domain.SandboxSelfHosted,
					Endpoint:              "http://10.0.0.5:8090",
					EgressPolicy:          domain.SandboxEgressCluster,
					CredentialEnc:         enc,
					Options:               []byte(`{}`),
					ExtraOptions:          []byte(`{}`),
					Settings:              []byte(`{}`),
					ConfigurationRevision: 2,
				}
			},
			want: func(apiKey string) sandbox.Target {
				return sandbox.Target{
					ID:                    "tgt_pool_1",
					TenantID:              ids.PoolTenant,
					Driver:                domain.SandboxDriverOpenSandbox,
					Hosting:               domain.SandboxSelfHosted,
					Endpoint:              "http://10.0.0.5:8090",
					APIKey:                apiKey,
					ConfigurationRevision: 2,
					Options:               map[string]string{},
					ExtraOptions:          map[string]string{},
					ClusterEgress:         true,
					Settings:              sandbox.SettingsFrom(domain.DefaultSandboxTargetSettings()),
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			enc := sealSandboxTargetKey(t, box, tc.tenantID, tc.targetID, tc.apiKey)
			cfg := tc.cfg(enc)
			want := tc.want(tc.apiKey)
			wantScope := store.Scope{TenantID: tc.tenantID, ReadOnly: true}

			var batchResult, fallbackResult sandbox.Target
			for _, mode := range sandboxTargetReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &sandboxTargetReadFakeDB{
						configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
							{tenantID: tc.tenantID, targetID: tc.targetID}: cfg,
						},
					}
					st, base := mode.make(db)
					svc := newSandboxTargetTestService(st, box)

					got, err := svc.SandboxTarget(context.Background(), tc.tenantID, tc.targetID)
					if err != nil {
						t.Fatalf("SandboxTarget(%s): %v", mode.name, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("SandboxTarget(%s) mismatch:\ngot:  %#v\nwant: %#v", mode.name, got, want)
					}
					if db.getConfigCalls.Load() != 1 || db.queries.Load() != 1 {
						t.Fatalf("getConfigCalls=%d queries=%d, want 1/1", db.getConfigCalls.Load(), db.queries.Load())
					}
					if len(db.requestedKeys) != 1 || db.requestedKeys[0] != (sandboxTargetKey{tenantID: tc.tenantID, targetID: tc.targetID}) {
						t.Fatalf("requestedKeys = %+v, want [%s/%s]", db.requestedKeys, tc.tenantID, tc.targetID)
					}
					if base.committedTxs.Load() != 1 || base.withTxCalls.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("committedTxs=%d withTxCalls=%d writeRTTs=%d, want 1/0/0",
							base.committedTxs.Load(), base.withTxCalls.Load(), base.writeRTTs.Load())
					}
					if mode.batch {
						batchResult = got
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if base.readRTTs.Load() != 1 || base.queuedQueries.Load() != 1 {
							t.Fatalf("readRTTs=%d queuedQueries=%d, want 1/1", base.readRTTs.Load(), base.queuedQueries.Load())
						}
						if !slices.Equal(base.batchStepCounts, []int{1}) {
							t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
					} else {
						fallbackResult = got
						if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
							t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
						}
						if base.readRTTs.Load() != 3 {
							t.Fatalf("fallback readRTTs=%d, want 3", base.readRTTs.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
				})
			}
			if !reflect.DeepEqual(batchResult, fallbackResult) {
				t.Fatalf("batch vs fallback mismatch:\nbatch:    %#v\nfallback: %#v", batchResult, fallbackResult)
			}
		})
	}
}

func TestSandboxTargetReadBatch_ErrorParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_err"
		targetID = "tgt_err"
	)
	box := newSandboxTargetTestBox(t, 0x41)
	otherBox := newSandboxTargetTestBox(t, 0x42)
	validEnc := sealSandboxTargetKey(t, box, tenantID, targetID, "sk-valid-1234")
	wrongKeyEnc := sealSandboxTargetKey(t, otherBox, tenantID, targetID, "sk-wrong-key")
	wrongTenantEnc := sealSandboxTargetKey(t, box, "tnt_other", targetID, "sk-wrong-tenant")
	wrongTargetEnc := sealSandboxTargetKey(t, box, tenantID, "tgt_other", "sk-wrong-target")
	dbErr := errors.New("connection reset by peer")

	baseCfg := func() sqlc.TargetSandboxConfig {
		return sqlc.TargetSandboxConfig{
			TargetID:      targetID,
			TenantID:      tenantID,
			Driver:        domain.SandboxDriverE2B,
			Hosting:       domain.SandboxSelfHosted,
			Endpoint:      "https://e2b.example",
			CredentialEnc: slices.Clone(validEnc),
			Options:       []byte(`{}`),
			ExtraOptions:  []byte(`{}`),
			Settings:      []byte(`{}`),
		}
	}

	cases := []struct {
		name          string
		setup         func() (*sandboxTargetReadFakeDB, *secret.Box)
		ctx           func() context.Context
		wantErrIs     error
		wantCode      errs.Code
		wantSubstring string
		wantCommitted int64
	}{
		{
			name: "missing_config_err_no_rows",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				return &sandboxTargetReadFakeDB{}, box
			},
			wantErrIs:     pgx.ErrNoRows,
			wantCommitted: 0,
		},
		{
			name: "missing_config_beats_nil_box",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				return &sandboxTargetReadFakeDB{}, nil
			},
			wantErrIs:     pgx.ErrNoRows,
			wantCommitted: 0,
		},
		{
			name: "cross_tenant_lookup_err_no_rows",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.TenantID = "tnt_other"
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: "tnt_other", targetID: targetID}: cfg,
					},
				}, box
			},
			wantErrIs:     pgx.ErrNoRows,
			wantCommitted: 0,
		},
		{
			name: "db_error_propagation",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				return &sandboxTargetReadFakeDB{
					configErrs: map[sandboxTargetKey]error{
						{tenantID: tenantID, targetID: targetID}: dbErr,
					},
				}, box
			},
			wantErrIs:     dbErr,
			wantCommitted: 0,
		},
		{
			name: "canceled_context_propagation",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: baseCfg(),
					},
				}, box
			},
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantErrIs:     context.Canceled,
			wantCommitted: 0,
		},
		{
			name: "unregistered_driver",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.Driver = "unknown-driver"
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantCode:      errs.CodeInvalidArgument,
			wantCommitted: 1,
		},
		{
			name: "invalid_stored_options_json",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.Options = []byte(`{not-json`)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantCode:      errs.CodeInvalidArgument,
			wantCommitted: 1,
		},
		{
			name: "invalid_stored_options_value",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.Options = []byte(`{"unknown_key":"val"}`)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantCode:      errs.CodeInvalidArgument,
			wantCommitted: 1,
		},
		{
			name: "invalid_stored_extra_options_json",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.ExtraOptions = []byte(`null`)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantCode:      errs.CodeInvalidArgument,
			wantCommitted: 1,
		},
		{
			name: "invalid_stored_extra_options_value",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.Driver = "acme-v2"
				cfg.ExtraOptions = []byte(`{"pool":"east"}`)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantCode:      errs.CodeInvalidArgument,
			wantCommitted: 1,
		},
		{
			name: "nil_credential_enc",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = nil
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "the sandbox target has no API key",
			wantCommitted: 1,
		},
		{
			name: "nil_secret_box",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: baseCfg(),
					},
				}, nil
			},
			wantSubstring: "the sandbox target has no API key",
			wantCommitted: 1,
		},
		{
			name: "empty_non_nil_credential_enc",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = []byte{}
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "decrypt sandbox credential of " + targetID,
			wantCommitted: 1,
		},
		{
			name: "wrong_decrypt_key",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = slices.Clone(wrongKeyEnc)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "decrypt sandbox credential of " + targetID,
			wantCommitted: 1,
		},
		{
			name: "wrong_aad_tenant_purpose",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = slices.Clone(wrongTenantEnc)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "decrypt sandbox credential of " + targetID,
			wantCommitted: 1,
		},
		{
			name: "wrong_aad_target_purpose",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = slices.Clone(wrongTargetEnc)
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "decrypt sandbox credential of " + targetID,
			wantCommitted: 1,
		},
		{
			name: "corrupt_ciphertext",
			setup: func() (*sandboxTargetReadFakeDB, *secret.Box) {
				cfg := baseCfg()
				cfg.CredentialEnc = []byte("corrupt-ciphertext-payload")
				return &sandboxTargetReadFakeDB{
					configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
						{tenantID: tenantID, targetID: targetID}: cfg,
					},
				}, box
			},
			wantSubstring: "decrypt sandbox credential of " + targetID,
			wantCommitted: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantScope := store.Scope{TenantID: tenantID, ReadOnly: true}
			var errsByMode [2]error
			for idx, mode := range sandboxTargetReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db, svcBox := tc.setup()
					st, base := mode.make(db)
					svc := newSandboxTargetTestService(st, svcBox)
					ctx := context.Background()
					if tc.ctx != nil {
						ctx = tc.ctx()
					}

					got, err := svc.SandboxTarget(ctx, tenantID, targetID)
					if err == nil {
						t.Fatalf("SandboxTarget(%s) = %#v, want error", mode.name, got)
					}
					if !reflect.DeepEqual(got, sandbox.Target{}) {
						t.Fatalf("SandboxTarget(%s) returned non-zero target on error: %#v", mode.name, got)
					}
					errsByMode[idx] = err

					if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
						t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErrIs)
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("err code = %v (err=%v), want %v", errs.From(err).Code, err, tc.wantCode)
					}
					if tc.wantSubstring != "" && !strings.Contains(err.Error(), tc.wantSubstring) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstring)
					}
					if base.committedTxs.Load() != tc.wantCommitted {
						t.Fatalf("committedTxs = %d, want %d (validation/decryption must run after tx closes)",
							base.committedTxs.Load(), tc.wantCommitted)
					}
					if base.writeRTTs.Load() != 0 || base.withTxCalls.Load() != 0 {
						t.Fatalf("writeRTTs=%d withTxCalls=%d, want 0/0", base.writeRTTs.Load(), base.withTxCalls.Load())
					}
					if mode.batch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if tc.ctx == nil && base.readRTTs.Load() != 1 {
							t.Fatalf("batch readRTTs = %d, want 1", base.readRTTs.Load())
						}
					} else {
						if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
							t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
						if tc.ctx == nil && base.readRTTs.Load() != 3 {
							t.Fatalf("fallback readRTTs = %d, want 3", base.readRTTs.Load())
						}
					}
				})
			}
			if errsByMode[0].Error() != errsByMode[1].Error() {
				t.Fatalf("error parity mismatch:\nbatch:    %q\nfallback: %q", errsByMode[0].Error(), errsByMode[1].Error())
			}
		})
	}

	t.Run("direct_batch_err_no_rows", func(t *testing.T) {
		t.Parallel()
		db := &sandboxTargetReadFakeDB{}
		st := &sandboxTargetReadBatchStore{
			sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{db: db},
			directBatchErr: func(_ context.Context, _ store.Scope) error {
				return pgx.ErrNoRows
			},
		}
		svc := newSandboxTargetTestService(st, box)
		got, err := svc.SandboxTarget(context.Background(), tenantID, targetID)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want pgx.ErrNoRows", err)
		}
		if !reflect.DeepEqual(got, sandbox.Target{}) {
			t.Fatalf("got = %#v, want zero target", got)
		}
		if st.batchCalls.Load() != 1 || st.readRTTs.Load() != 1 || st.writeRTTs.Load() != 0 {
			t.Fatalf("batchCalls=%d readRTTs=%d writeRTTs=%d, want 1/1/0",
				st.batchCalls.Load(), st.readRTTs.Load(), st.writeRTTs.Load())
		}
	})
}

func makeSandboxRenewalSweepFixture(tb testing.TB, box *secret.Box, n int) (*sandboxTargetReadFakeDB, map[sandboxTargetKey]string) {
	tb.Helper()
	rows, instances := makeRunningSandboxFixture(n)
	configs := make(map[sandboxTargetKey]sqlc.TargetSandboxConfig)
	keys := make(map[sandboxTargetKey]string)
	for _, row := range rows {
		key := sandboxTargetKey{tenantID: row.TenantID, targetID: row.TargetID}
		if _, exists := configs[key]; exists {
			continue
		}
		apiKey := fmt.Sprintf("osb-key-%s-%s", row.TenantID, row.TargetID)
		keys[key] = apiKey
		configs[key] = sqlc.TargetSandboxConfig{
			TargetID:              row.TargetID,
			TenantID:              row.TenantID,
			Driver:                domain.SandboxDriverOpenSandbox,
			Hosting:               domain.SandboxSelfHosted,
			Endpoint:              fmt.Sprintf("http://10.0.0.10:8090/%s", row.TargetID),
			EgressPolicy:          domain.SandboxEgressCluster,
			CredentialEnc:         sealSandboxTargetKey(tb, box, row.TenantID, row.TargetID, apiKey),
			KeyLast4:              secret.Last4(apiKey),
			Options:               []byte(`{}`),
			ExtraOptions:          []byte(`{}`),
			Settings:              []byte(`{}`),
			ConfigurationRevision: 3,
		}
	}
	return &sandboxTargetReadFakeDB{
		listRows:  rows,
		instances: instances,
		configs:   configs,
	}, keys
}

func TestSandboxTargetReadBatch_RenewalSweep200InstancesRTTs(t *testing.T) {
	t.Parallel()

	const count = 200
	box := newSandboxTargetTestBox(t, 0x61)

	for _, mode := range sandboxTargetReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db, expectedKeys := makeSandboxRenewalSweepFixture(t, box, count)
			st, base := mode.make(db)
			svc := newSandboxTargetTestService(st, box)

			var (
				mu             sync.Mutex
				renewedTargets = make(map[string]sandbox.Target, count)
			)
			renewer := NewSandboxRenewer(st, []string{domain.SandboxDriverOpenSandbox}, func(ctx context.Context, inst provider.Instance) error {
				tgt, err := svc.SandboxTarget(ctx, inst.TenantID, inst.TargetID)
				if err != nil {
					return err
				}
				mu.Lock()
				renewedTargets[inst.ID] = tgt
				mu.Unlock()
				return nil
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := renewer.RenewOnce(context.Background()); err != nil {
				t.Fatalf("RenewOnce: %v", err)
			}

			if len(renewedTargets) != count {
				t.Fatalf("renewedTargets = %d, want %d", len(renewedTargets), count)
			}
			for _, row := range db.listRows {
				got, ok := renewedTargets[row.ID]
				if !ok {
					t.Fatalf("missing renewed target for instance %s", row.ID)
				}
				wantKey := expectedKeys[sandboxTargetKey{tenantID: row.TenantID, targetID: row.TargetID}]
				if got.ID != row.TargetID || got.TenantID != row.TenantID || got.APIKey != wantKey || got.Driver != domain.SandboxDriverOpenSandbox {
					t.Fatalf("instance %s target mismatch: got %+v, want target=%s tenant=%s key=%s",
						row.ID, got, row.TargetID, row.TenantID, wantKey)
				}
			}

			if db.listCalls.Load() != 1 || db.getInstanceCalls.Load() != count || db.getConfigCalls.Load() != count {
				t.Fatalf("list=%d getInstance=%d getConfig=%d, want 1/%d/%d",
					db.listCalls.Load(), db.getInstanceCalls.Load(), db.getConfigCalls.Load(), count, count)
			}
			if base.writeRTTs.Load() != 0 || base.withTxCalls.Load() != 0 {
				t.Fatalf("writeRTTs=%d withTxCalls=%d, want 0/0", base.writeRTTs.Load(), base.withTxCalls.Load())
			}

			if mode.batch {
				wantTotalRTTs := int64(1 + 2*count)
				if base.batchCalls.Load() != wantTotalRTTs || base.readRTTs.Load() != wantTotalRTTs || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batchCalls=%d readRTTs=%d withScopeCalls=%d, want %d/%d/0",
						base.batchCalls.Load(), base.readRTTs.Load(), base.withScopeCalls.Load(), wantTotalRTTs, wantTotalRTTs)
				}
				platformScopes := 0
				tenantScopes := 0
				for _, sc := range base.batchScopes {
					if !sc.ReadOnly {
						t.Fatalf("expected ReadOnly=true on all batch scopes, got %+v", sc)
					}
					if sc.Platform {
						platformScopes++
					} else if sc.TenantID != "" {
						tenantScopes++
					}
				}
				if platformScopes != 1 || tenantScopes != 2*count {
					t.Fatalf("batch scopes platform=%d tenant=%d, want 1/%d", platformScopes, tenantScopes, 2*count)
				}
			} else {
				wantScopeCalls := int64(1 + 2*count)
				wantRTTs := 3 * wantScopeCalls
				if base.withScopeCalls.Load() != wantScopeCalls || base.readRTTs.Load() != wantRTTs || base.batchCalls.Load() != 0 {
					t.Fatalf("withScopeCalls=%d readRTTs=%d batchCalls=%d, want %d/%d/0",
						base.withScopeCalls.Load(), base.readRTTs.Load(), base.batchCalls.Load(), wantScopeCalls, wantRTTs)
				}
			}
		})
	}
}

func TestSandboxTargetReadBatch_ConcurrentLookups(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 16
		iterations = 25
	)
	box := newSandboxTargetTestBox(t, 0x71)
	db := &sandboxTargetReadFakeDB{configs: make(map[sandboxTargetKey]sqlc.TargetSandboxConfig, goroutines)}
	wantKeys := make(map[sandboxTargetKey]string, goroutines)
	for i := range goroutines {
		tid := fmt.Sprintf("tnt_%02d", i)
		tgid := fmt.Sprintf("tgt_%02d", i)
		key := sandboxTargetKey{tenantID: tid, targetID: tgid}
		apiKey := fmt.Sprintf("sk-conc-%02d", i)
		wantKeys[key] = apiKey
		db.configs[key] = sqlc.TargetSandboxConfig{
			TargetID:              tgid,
			TenantID:              tid,
			Driver:                domain.SandboxDriverE2B,
			Hosting:               domain.SandboxSelfHosted,
			Endpoint:              "https://e2b.example",
			CredentialEnc:         sealSandboxTargetKey(t, box, tid, tgid, apiKey),
			Options:               []byte(`{}`),
			ExtraOptions:          []byte(`{}`),
			Settings:              []byte(`{}`),
			ConfigurationRevision: int64(i + 1),
		}
	}

	st := &sandboxTargetReadBatchStore{sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{db: db}}
	svc := newSandboxTargetTestService(st, box)

	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for i := range goroutines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tid := fmt.Sprintf("tnt_%02d", idx)
			tgid := fmt.Sprintf("tgt_%02d", idx)
			wantKey := wantKeys[sandboxTargetKey{tenantID: tid, targetID: tgid}]
			for range iterations {
				got, err := svc.SandboxTarget(context.Background(), tid, tgid)
				if err != nil {
					errCh <- err
					return
				}
				if got.TenantID != tid || got.ID != tgid || got.APIKey != wantKey || got.ConfigurationRevision != int64(idx+1) {
					errCh <- fmt.Errorf("unexpected target for %s/%s: %+v", tid, tgid, got)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	wantTotal := int64(goroutines * iterations)
	if st.batchCalls.Load() != wantTotal || st.readRTTs.Load() != wantTotal || st.writeRTTs.Load() != 0 {
		t.Fatalf("batchCalls=%d readRTTs=%d writeRTTs=%d, want %d/%d/0",
			st.batchCalls.Load(), st.readRTTs.Load(), st.writeRTTs.Load(), wantTotal, wantTotal)
	}
}

func legacyRWSandboxTargetLookup(ctx context.Context, svc *TargetService, st Store, tenantID, targetID string) (sandbox.Target, error) {
	var cfg sqlc.TargetSandboxConfig
	err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		cfg, err = q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
		return err
	})
	if err != nil {
		return sandbox.Target{}, err
	}
	return svc.openSandboxTarget(cfg)
}

func BenchmarkSandboxTargetReadBatch(b *testing.B) {
	box := newSandboxTargetTestBox(b, 0x81)
	ctx := context.Background()

	b.Run("SingleLookup", func(b *testing.B) {
		const (
			tenantID = "tnt_bench"
			targetID = "tgt_bench"
		)
		cfg := sqlc.TargetSandboxConfig{
			TargetID:              targetID,
			TenantID:              tenantID,
			Driver:                domain.SandboxDriverOpenSandbox,
			Hosting:               domain.SandboxSelfHosted,
			Endpoint:              "http://10.0.0.5:8090",
			EgressPolicy:          domain.SandboxEgressCluster,
			CredentialEnc:         sealSandboxTargetKey(b, box, tenantID, targetID, "osb-bench-key-1234"),
			Options:               []byte(`{}`),
			ExtraOptions:          []byte(`{}`),
			Settings:              []byte(`{}`),
			ConfigurationRevision: 5,
		}

		for _, rtt := range []struct {
			name  string
			delay time.Duration
		}{
			{name: "0msRTT", delay: 0},
			{name: "1msRTT", delay: time.Millisecond},
		} {
			b.Run(rtt.name, func(b *testing.B) {
				b.Run("Before_RW_WithScope_3RTTs", func(b *testing.B) {
					db := &sandboxTargetReadFakeDB{
						skipHistory: true,
						configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
							{tenantID: tenantID, targetID: targetID}: cfg,
						},
					}
					st := &sandboxTargetReadBatchStore{
						sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{
							db:          db,
							rttDelay:    rtt.delay,
							skipHistory: true,
						},
					}
					svc := newSandboxTargetTestService(st, box)

					b.ResetTimer()
					for range b.N {
						if _, err := legacyRWSandboxTargetLookup(ctx, svc, st, tenantID, targetID); err != nil {
							b.Fatalf("legacyRWSandboxTargetLookup: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
					b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
					b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
					b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				})

				b.Run("After_RO_WithScopeReadBatch_1RTT", func(b *testing.B) {
					db := &sandboxTargetReadFakeDB{
						skipHistory: true,
						configs: map[sandboxTargetKey]sqlc.TargetSandboxConfig{
							{tenantID: tenantID, targetID: targetID}: cfg,
						},
					}
					st := &sandboxTargetReadBatchStore{
						sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{
							db:          db,
							rttDelay:    rtt.delay,
							skipHistory: true,
						},
					}
					svc := newSandboxTargetTestService(st, box)

					b.ResetTimer()
					for range b.N {
						if _, err := svc.SandboxTarget(ctx, tenantID, targetID); err != nil {
							b.Fatalf("SandboxTarget: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
					b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
					b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
					b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				})
			})
		}
	})

	b.Run("RenewalSweep200", func(b *testing.B) {
		const count = 200
		discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

		for _, rtt := range []struct {
			name  string
			delay time.Duration
		}{
			{name: "0msRTT", delay: 0},
			{name: "1msRTT", delay: time.Millisecond},
		} {
			b.Run(rtt.name, func(b *testing.B) {
				b.Run("Before_SandboxTarget_RW_WithScope_801RTTs", func(b *testing.B) {
					db, _ := makeSandboxRenewalSweepFixture(b, box, count)
					db.skipHistory = true
					st := &sandboxTargetReadBatchStore{
						sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{
							db:          db,
							rttDelay:    rtt.delay,
							skipHistory: true,
						},
					}
					svc := newSandboxTargetTestService(st, box)
					renewer := NewSandboxRenewer(st, []string{domain.SandboxDriverOpenSandbox}, func(rctx context.Context, inst provider.Instance) error {
						_, err := legacyRWSandboxTargetLookup(rctx, svc, st, inst.TenantID, inst.TargetID)
						return err
					}, discardLogger)

					b.ResetTimer()
					for range b.N {
						if err := renewer.RenewOnce(ctx); err != nil {
							b.Fatalf("RenewOnce: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
					b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
					b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
					b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				})

				b.Run("After_SandboxTarget_RO_WithScopeReadBatch_401RTTs", func(b *testing.B) {
					db, _ := makeSandboxRenewalSweepFixture(b, box, count)
					db.skipHistory = true
					st := &sandboxTargetReadBatchStore{
						sandboxTargetReadBaseStore: sandboxTargetReadBaseStore{
							db:          db,
							rttDelay:    rtt.delay,
							skipHistory: true,
						},
					}
					svc := newSandboxTargetTestService(st, box)
					renewer := NewSandboxRenewer(st, []string{domain.SandboxDriverOpenSandbox}, func(rctx context.Context, inst provider.Instance) error {
						_, err := svc.SandboxTarget(rctx, inst.TenantID, inst.TargetID)
						return err
					}, discardLogger)

					b.ResetTimer()
					for range b.N {
						if err := renewer.RenewOnce(ctx); err != nil {
							b.Fatalf("RenewOnce: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
					b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
					b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
					b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				})
			})
		}
	})
}
