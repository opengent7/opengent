package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type t3PolicyReadFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	platformPolicy    []byte
	platformPolicyErr error
	tenantPolicies    map[string][]byte
	tenantPolicyErr   error

	ops     []string
	queries atomic.Int64
}

func newT3PolicyReadFakeDB() *t3PolicyReadFakeDB {
	return &t3PolicyReadFakeDB{
		tenantPolicies: map[string][]byte{},
	}
}

func (d *t3PolicyReadFakeDB) recordOp(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.ops = append(d.ops, name)
	d.mu.Unlock()
}

func (d *t3PolicyReadFakeDB) snapshotOps() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.ops...)
}

func (d *t3PolicyReadFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in T3 policy read path: %s", sql)
}

func (d *t3PolicyReadFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query in T3 policy read path: %s", sql)
}

func (d *t3PolicyReadFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: GetPlatformT3Policy :one"):
		d.recordOp("GetPlatformT3Policy")
		if d.platformPolicyErr != nil {
			return secretSingleRow{err: d.platformPolicyErr}
		}
		return t3BytesRow{b: d.platformPolicy}
	case strings.Contains(sql, "-- name: GetTenantT3Policy :one"):
		d.recordOp("GetTenantT3Policy")
		if d.tenantPolicyErr != nil {
			return secretSingleRow{err: d.tenantPolicyErr}
		}
		tid, _ := args[0].(string)
		raw, ok := d.tenantPolicies[tid]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return t3BytesRow{b: raw}
	default:
		return secretSingleRow{err: fmt.Errorf("unexpected QueryRow in T3 policy read path: %s", sql)}
	}
}

type t3PolicyReadBaseStore struct {
	db          *t3PolicyReadFakeDB
	rttDelay    time.Duration
	skipHistory bool
	commitErr   error

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchCaptured   [][]string

	withScopeCalls    atomic.Int64
	writeTxCalls      atomic.Int64
	batchCalls        atomic.Int64
	dispatchedQueries atomic.Int64
	readRTTs          atomic.Int64
	writeRTTs         atomic.Int64
}

func (s *t3PolicyReadBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *t3PolicyReadBaseStore) addRTT(readOnly bool) {
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	if readOnly {
		s.readRTTs.Add(1)
	} else {
		s.writeRTTs.Add(1)
	}
}

func (s *t3PolicyReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *t3PolicyReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *t3PolicyReadBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}

	s.addRTT(scope.ReadOnly)
	err := fn(sqlc.New(&storetest.CountingDBTX{
		DB: s.db,
		OnCall: func() {
			s.addRTT(scope.ReadOnly)
		},
	}))
	s.addRTT(scope.ReadOnly)
	if err != nil {
		return err
	}
	return s.commitErr
}

func (s *t3PolicyReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type t3PolicyReadFallbackStore struct {
	t3PolicyReadBaseStore
}

type t3PolicyReadBatchStore struct {
	t3PolicyReadBaseStore
}

func (s *t3PolicyReadBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	err := storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.batchCalls.Add(1)
		s.dispatchedQueries.Add(int64(len(captured)))
		s.addRTT(true)
		if !s.skipHistory {
			names := make([]string, len(captured))
			for i, q := range captured {
				names[i] = sqlNameFromQuery(q.SQL)
			}
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchCaptured = append(s.batchCaptured, names)
			s.mu.Unlock()
		}
		return nil
	}, steps...)
	if err != nil {
		return err
	}
	return s.commitErr
}

type t3PolicyReadStoreMode struct {
	name  string
	batch bool
	make  func(db *t3PolicyReadFakeDB) (Store, *t3PolicyReadBaseStore)
}

func t3PolicyReadStoreModes() []t3PolicyReadStoreMode {
	return []t3PolicyReadStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *t3PolicyReadFakeDB) (Store, *t3PolicyReadBaseStore) {
				st := &t3PolicyReadBatchStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db}}
				return st, &st.t3PolicyReadBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *t3PolicyReadFakeDB) (Store, *t3PolicyReadBaseStore) {
				st := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db}}
				return st, &st.t3PolicyReadBaseStore
			},
		},
	}
}

func legacyGetPlatformPolicy(ctx context.Context, st Store) (PlatformT3PolicyView, error) {
	if err := authorizePlatformT3Policy(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	var out PlatformT3PolicyView
	err := st.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		raw, err := q.GetPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		plat, legacyURL, err := domain.ParseStoredPlatformT3Policy(raw)
		if err != nil {
			return err
		}
		out = platformT3PolicyView(plat)
		if legacyURL != "" {
			out.SupportURL = legacyURL
		}
		return nil
	})
	if err != nil {
		return PlatformT3PolicyView{}, fmt.Errorf("get platform T3 policy: %w", err)
	}
	return out, nil
}

func legacyGetTenantPolicy(ctx context.Context, st Store) (TenantT3PolicyView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return TenantT3PolicyView{}, err
	}
	var out TenantT3PolicyView
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		ten, err := loadTenantT3Policy(ctx, q, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		out = tenantT3PolicyView(plat, ten)
		return nil
	})
	if err != nil {
		return TenantT3PolicyView{}, fmt.Errorf("get tenant T3 policy: %w", err)
	}
	return out, nil
}

func legacyEffectivePolicyForTenant(ctx context.Context, st Store, tenantID string) (domain.EffectiveT3Policy, error) {
	var out domain.EffectiveT3Policy
	err := st.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		var err error
		out, err = effectivePolicyForTenant(ctx, q, tenantID)
		return err
	})
	if err != nil {
		return domain.EffectiveT3Policy{}, fmt.Errorf("resolve effective T3 policy for %s: %w", tenantID, err)
	}
	if !out.Runnable {
		return domain.EffectiveT3Policy{}, t3PolicyBlocked("policy_not_runnable", out.Conflicts)
	}
	return out, nil
}

func sampleConfiguredT3Policies(tb testing.TB) ([]byte, []byte) {
	tb.Helper()
	plat := domain.DefaultPlatformT3Policy()
	plat.Organization = "Acme Corp"
	plat.SupportURL = "https://support.acme.example/help"
	plat.MaxRuntimeModeCeiling = domain.T3RuntimeModeAuto
	plat.AllowedClients = []string{domain.T3PolicyClientLocalBrowser, domain.T3PolicyClientRemote}
	plat.AllowWebhookTasks = true
	plat.AllowPreviewTunnel = false
	plat.AllowWorktreeLayoutCommands = true
	plat.AllowLinkedEnvironments = false
	plat.ManagedSettings = map[string]domain.T3ManagedSettingRule{
		"workflowsEnabled": {Value: false, Locked: true},
	}
	platRaw, err := plat.JSON()
	if err != nil {
		tb.Fatalf("encode platform policy: %v", err)
	}

	ten := domain.DefaultTenantT3Policy()
	ten.Organization = "Acme Engineering"
	ten.SupportURL = "https://eng.acme.example/support"
	ten.MaxRuntimeMode = domain.T3RuntimeModeAutoAcceptEdits
	ten.AllowedClients = []string{domain.T3PolicyClientLocalBrowser, domain.T3PolicyClientRemote}
	ten.AllowWebhookTasks = domain.T3PolicyToggleDisabled
	ten.AllowPreviewTunnel = domain.T3PolicyToggleInherit
	ten.AllowWorktreeLayoutCommands = domain.T3PolicyToggleEnabled
	ten.AllowLinkedEnvironments = domain.T3PolicyToggleInherit
	ten.ManagedSettings = map[string]domain.T3ManagedSettingRule{
		"defaultRuntimeMode": {Value: domain.T3RuntimeModeAutoAcceptEdits, Locked: true},
	}
	tenRaw, err := ten.JSON()
	if err != nil {
		tb.Fatalf("encode tenant policy: %v", err)
	}
	return platRaw, tenRaw
}

func TestT3PolicyServiceReadBatchGetPlatformPolicy(t *testing.T) {
	configuredPlat, _ := sampleConfiguredT3Policies(t)
	superCtx := t3HumanCtx("usr_super", true, "", "")
	superTokenCtx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       "usr_super",
		IsSuperAdmin: true,
		TokenID:      "tok_super_1",
	})

	for _, mode := range t3PolicyReadStoreModes() {
		t.Run(mode.name+"/SuccessParityAnd1RORtt", func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				ctx     context.Context
				raw     []byte
				wantURL string
				wantOrg string
			}{
				{
					name:    "DefaultNil",
					ctx:     superCtx,
					raw:     nil,
					wantOrg: domain.DefaultManagedPolicyOrganization,
				},
				{
					name:    "DefaultEmptyObject",
					ctx:     superCtx,
					raw:     []byte(`{}`),
					wantOrg: domain.DefaultManagedPolicyOrganization,
				},
				{
					name:    "DefaultNullJSON",
					ctx:     superCtx,
					raw:     []byte(`null`),
					wantOrg: domain.DefaultManagedPolicyOrganization,
				},
				{
					name:    "ConfiguredHumanSuperAdmin",
					ctx:     superCtx,
					raw:     configuredPlat,
					wantURL: "https://support.acme.example/help",
					wantOrg: "Acme Corp",
				},
				{
					name:    "ConfiguredSuperAdminToken",
					ctx:     superTokenCtx,
					raw:     configuredPlat,
					wantURL: "https://support.acme.example/help",
					wantOrg: "Acme Corp",
				},
				{
					name:    "LegacySupportURLPreserved",
					ctx:     superCtx,
					raw:     []byte(`{"organization":"Legacy Org","support_url":"https://example.com:65536/help"}`),
					wantURL: "https://example.com:65536/help",
					wantOrg: "Legacy Org",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					legacyDB := newT3PolicyReadFakeDB()
					legacyDB.platformPolicy = tc.raw
					legacyStore := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: legacyDB}}
					want, err := legacyGetPlatformPolicy(tc.ctx, legacyStore)
					if err != nil {
						t.Fatalf("legacyGetPlatformPolicy: %v", err)
					}
					if legacyStore.totalRTTs() != 3 {
						t.Fatalf("legacy RTTs = %d, want 3", legacyStore.totalRTTs())
					}

					db := newT3PolicyReadFakeDB()
					db.platformPolicy = tc.raw
					st, base := mode.make(db)
					svc := NewT3PolicyService(st, nil)

					got, err := svc.GetPlatformPolicy(tc.ctx)
					if err != nil {
						t.Fatalf("GetPlatformPolicy: %v", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("view mismatch:\ngot  = %+v\nwant = %+v", got, want)
					}
					if got.Organization != tc.wantOrg || got.SupportURL != tc.wantURL {
						t.Fatalf("unexpected org=%q support_url=%q, want %q / %q", got.Organization, got.SupportURL, tc.wantOrg, tc.wantURL)
					}
					if base.writeTxCalls.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("expected 0 write tx/rtts, got writeTx=%d writeRTTs=%d", base.writeTxCalls.Load(), base.writeRTTs.Load())
					}
					if db.queries.Load() != 1 {
						t.Fatalf("queries = %d, want 1", db.queries.Load())
					}
					wantOps := []string{"GetPlatformT3Policy"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					wantScope := store.Scope{Platform: true, ReadOnly: true}
					if mode.batch {
						if base.totalRTTs() != 1 || base.readRTTs.Load() != 1 || base.batchCalls.Load() != 1 || base.dispatchedQueries.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: totalRTTs=%d readRTTs=%d batch=%d dispatched=%d withScope=%d, want 1/1/1/1/0",
								base.totalRTTs(), base.readRTTs.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load(), base.withScopeCalls.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if len(base.batchCaptured) != 1 || !reflect.DeepEqual(base.batchCaptured[0], wantOps) {
							t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantOps)
						}
					} else {
						if base.totalRTTs() != 3 || base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 || base.dispatchedQueries.Load() != 0 {
							t.Fatalf("fallback metrics: totalRTTs=%d withScope=%d batch=%d dispatched=%d, want 3/1/0/0",
								base.totalRTTs(), base.withScopeCalls.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
				})
			}
		})

		t.Run(mode.name+"/UnauthorizedMakesZeroDBCalls", func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				ctx      context.Context
				wantCode errs.Code
			}{
				{
					name:     "Unauthenticated",
					ctx:      context.Background(),
					wantCode: errs.CodeUnauthenticated,
				},
				{
					name:     "NonSuperAdminHuman",
					ctx:      t3HumanCtx("usr_member", false, "", ""),
					wantCode: errs.CodePermissionDenied,
				},
				{
					name:     "TenantAdminWithoutSuperAdmin",
					ctx:      t3HumanCtx("usr_tadmin", false, "tnt_1", authz.TenantAdmin),
					wantCode: errs.CodePermissionDenied,
				},
				{
					name: "NonSuperAdminAPIToken",
					ctx: auth.WithIdentity(context.Background(), auth.Identity{
						UserID:       "usr_member",
						IsSuperAdmin: false,
						TokenID:      "tok_1",
					}),
					wantCode: errs.CodePermissionDenied,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newT3PolicyReadFakeDB()
					db.platformPolicyErr = errors.New("db must not be called")
					st, base := mode.make(db)
					svc := NewT3PolicyService(st, nil)

					_, err := svc.GetPlatformPolicy(tc.ctx)
					if errs.From(err).Code != tc.wantCode {
						t.Fatalf("err = %v (code %s), want %s", err, errs.From(err).Code, tc.wantCode)
					}
					if db.queries.Load() != 0 || base.dispatchedQueries.Load() != 0 || base.totalRTTs() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("unauthorized call hit DB: queries=%d dispatched=%d rtts=%d batch=%d withScope=%d",
							db.queries.Load(), base.dispatchedQueries.Load(), base.totalRTTs(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/ErrorPropagationAndPrecedence", func(t *testing.T) {
			dbBoom := errors.New("platform db boom")
			commitBoom := errors.New("commit boom")
			for _, tc := range []struct {
				name       string
				raw        []byte
				platErr    error
				commitErr  error
				wantIs     error
				wantSubstr string
			}{
				{
					name:       "DBError",
					platErr:    dbBoom,
					wantIs:     dbBoom,
					wantSubstr: "get platform T3 policy:",
				},
				{
					name:       "ErrNoRowsNotMappedToNotFound",
					platErr:    pgx.ErrNoRows,
					wantIs:     pgx.ErrNoRows,
					wantSubstr: "get platform T3 policy:",
				},
				{
					name:       "InvalidJSON",
					raw:        []byte(`{invalid-json`),
					wantIs:     domain.ErrInvalidT3Policy,
					wantSubstr: "get platform T3 policy:",
				},
				{
					name:       "InvalidJSONBeatsCommitError",
					raw:        []byte(`{invalid-json`),
					commitErr:  commitBoom,
					wantIs:     domain.ErrInvalidT3Policy,
					wantSubstr: "get platform T3 policy:",
				},
				{
					name:       "InvalidPolicyField",
					raw:        []byte(`{"support_url":"http://insecure.example"}`),
					wantIs:     domain.ErrInvalidT3PolicySupportURL,
					wantSubstr: "get platform T3 policy:",
				},
				{
					name:       "CommitErrorPropagates",
					raw:        configuredPlat,
					commitErr:  commitBoom,
					wantIs:     commitBoom,
					wantSubstr: "get platform T3 policy:",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					legacyDB := newT3PolicyReadFakeDB()
					legacyDB.platformPolicy = tc.raw
					legacyDB.platformPolicyErr = tc.platErr
					legacyStore := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: legacyDB, commitErr: tc.commitErr}}
					legacyErr := func() error {
						_, err := legacyGetPlatformPolicy(superCtx, legacyStore)
						return err
					}()

					db := newT3PolicyReadFakeDB()
					db.platformPolicy = tc.raw
					db.platformPolicyErr = tc.platErr
					st, base := mode.make(db)
					base.commitErr = tc.commitErr
					svc := NewT3PolicyService(st, nil)

					_, err := svc.GetPlatformPolicy(superCtx)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tc.wantIs) {
						t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantIs)
					}
					if !strings.Contains(err.Error(), tc.wantSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
					}
					if legacyErr == nil || err.Error() != legacyErr.Error() {
						t.Fatalf("error mismatch vs legacy:\ngot  = %v\nwant = %v", err, legacyErr)
					}
					if errs.From(err).Code == errs.CodeNotFound {
						t.Fatalf("platform policy error must not map to NotFound: %v", err)
					}
					if mode.batch {
						if base.dispatchedQueries.Load() != 1 || db.queries.Load() != 1 || base.totalRTTs() != 1 || base.batchCalls.Load() != 1 {
							t.Fatalf("batch error metrics: dispatched=%d replayed=%d rtts=%d batch=%d, want 1/1/1/1",
								base.dispatchedQueries.Load(), db.queries.Load(), base.totalRTTs(), base.batchCalls.Load())
						}
					} else if db.queries.Load() != 1 || base.dispatchedQueries.Load() != 0 || base.withScopeCalls.Load() != 1 {
						t.Fatalf("fallback error metrics: queries=%d dispatched=%d withScope=%d, want 1/0/1",
							db.queries.Load(), base.dispatchedQueries.Load(), base.withScopeCalls.Load())
					}
				})
			}
		})
	}
}

func TestT3PolicyServiceReadBatchGetTenantPolicy(t *testing.T) {
	configuredPlat, configuredTen := sampleConfiguredT3Policies(t)
	adminCtx := t3HumanCtx("usr_admin", false, "tnt_1", authz.TenantAdmin)
	memberCtx := t3HumanCtx("usr_member", false, "tnt_1", authz.Member)
	auditorCtx := t3HumanCtx("usr_auditor", false, "tnt_1", authz.Auditor)
	superTenantCtx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_super", SessionID: "ses_usr_super", IsSuperAdmin: true}),
		tenant.Scope{TenantID: "tnt_1", SuperAdmin: true},
	)

	for _, mode := range t3PolicyReadStoreModes() {
		t.Run(mode.name+"/SuccessParityAnd1RORepeatableReadRTT", func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				ctx     context.Context
				platRaw []byte
				tenRaw  []byte
			}{
				{
					name:    "DefaultNilAndEmpty",
					ctx:     adminCtx,
					platRaw: nil,
					tenRaw:  []byte(`{}`),
				},
				{
					name:    "DefaultNullJSON",
					ctx:     memberCtx,
					platRaw: []byte(`null`),
					tenRaw:  []byte(`null`),
				},
				{
					name:    "ConfiguredMergedTenantAdmin",
					ctx:     adminCtx,
					platRaw: configuredPlat,
					tenRaw:  configuredTen,
				},
				{
					name:    "ConfiguredMergedAuditor",
					ctx:     auditorCtx,
					platRaw: configuredPlat,
					tenRaw:  configuredTen,
				},
				{
					name:    "ConfiguredMergedSuperAdmin",
					ctx:     superTenantCtx,
					platRaw: configuredPlat,
					tenRaw:  configuredTen,
				},
				{
					name:    "LegacyPlatformSupportURLClearedInEffectiveView",
					ctx:     adminCtx,
					platRaw: []byte(`{"organization":"Legacy Plat","support_url":"https://example.com:65536/help"}`),
					tenRaw:  []byte(`{}`),
				},
				{
					name:    "UnrunnableConflictViewReturnsWithoutError",
					ctx:     adminCtx,
					platRaw: []byte(`{"allowed_clients":["local-browser"]}`),
					tenRaw:  []byte(`{"allowed_clients":["remote"]}`),
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					legacyDB := newT3PolicyReadFakeDB()
					legacyDB.platformPolicy = tc.platRaw
					legacyDB.tenantPolicies["tnt_1"] = tc.tenRaw
					legacyStore := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: legacyDB}}
					want, err := legacyGetTenantPolicy(tc.ctx, legacyStore)
					if err != nil {
						t.Fatalf("legacyGetTenantPolicy: %v", err)
					}
					if legacyStore.totalRTTs() != 4 {
						t.Fatalf("legacy RTTs = %d, want 4", legacyStore.totalRTTs())
					}

					db := newT3PolicyReadFakeDB()
					db.platformPolicy = tc.platRaw
					db.tenantPolicies["tnt_1"] = tc.tenRaw
					st, base := mode.make(db)
					svc := NewT3PolicyService(st, nil)

					got, err := svc.GetTenantPolicy(tc.ctx)
					if err != nil {
						t.Fatalf("GetTenantPolicy: %v", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("view mismatch:\ngot  = %+v\nwant = %+v", got, want)
					}
					if base.writeTxCalls.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("expected 0 write tx/rtts, got writeTx=%d writeRTTs=%d", base.writeTxCalls.Load(), base.writeRTTs.Load())
					}
					if db.queries.Load() != 2 {
						t.Fatalf("queries = %d, want 2", db.queries.Load())
					}
					wantOps := []string{"GetPlatformT3Policy", "GetTenantT3Policy"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true, RepeatableRead: true}
					if mode.batch {
						if base.totalRTTs() != 1 || base.readRTTs.Load() != 1 || base.batchCalls.Load() != 1 || base.dispatchedQueries.Load() != 2 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: totalRTTs=%d readRTTs=%d batch=%d dispatched=%d withScope=%d, want 1/1/1/2/0",
								base.totalRTTs(), base.readRTTs.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load(), base.withScopeCalls.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if len(base.batchCaptured) != 1 || !reflect.DeepEqual(base.batchCaptured[0], wantOps) {
							t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantOps)
						}
					} else {
						if base.totalRTTs() != 4 || base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 || base.dispatchedQueries.Load() != 0 {
							t.Fatalf("fallback metrics: totalRTTs=%d withScope=%d batch=%d dispatched=%d, want 4/1/0/0",
								base.totalRTTs(), base.withScopeCalls.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
				})
			}
		})

		t.Run(mode.name+"/UnauthorizedMakesZeroDBCalls", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				ctx        context.Context
				wantCode   errs.Code
				wantSubstr string
			}{
				{
					name:       "MissingScopeAndIdentity",
					ctx:        context.Background(),
					wantSubstr: "tenant scope missing from context",
				},
				{
					name:       "AuthenticatedWithoutTenantScope",
					ctx:        t3HumanCtx("usr_admin", false, "", ""),
					wantSubstr: "tenant scope missing from context",
				},
				{
					name:     "NoTenantRoleNonSuperAdmin",
					ctx:      t3HumanCtx("usr_norole", false, "tnt_1", ""),
					wantCode: errs.CodeNotFound,
				},
				{
					name:     "UnknownRoleDenied",
					ctx:      tenant.With(auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_x"}), tenant.Scope{TenantID: "tnt_1", Role: "viewer"}),
					wantCode: errs.CodePermissionDenied,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newT3PolicyReadFakeDB()
					db.platformPolicyErr = errors.New("db must not be called")
					db.tenantPolicyErr = errors.New("db must not be called")
					st, base := mode.make(db)
					svc := NewT3PolicyService(st, nil)

					_, err := svc.GetTenantPolicy(tc.ctx)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("err = %v (code %s), want %s", err, errs.From(err).Code, tc.wantCode)
					}
					if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
					}
					if db.queries.Load() != 0 || base.dispatchedQueries.Load() != 0 || base.totalRTTs() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("unauthorized call hit DB: queries=%d dispatched=%d rtts=%d batch=%d withScope=%d",
							db.queries.Load(), base.dispatchedQueries.Load(), base.totalRTTs(), base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/ErrorPrecedenceMatrix", func(t *testing.T) {
			runTenantPolicyErrorPrecedenceMatrix(t, mode, "get tenant T3 policy:",
				func(st Store) error {
					_, err := legacyGetTenantPolicy(adminCtx, st)
					return err
				},
				func(svc *T3PolicyService) error {
					_, err := svc.GetTenantPolicy(adminCtx)
					return err
				},
			)
		})
	}
}

func TestT3PolicyServiceReadBatchEffectivePolicyForTenant(t *testing.T) {
	configuredPlat, configuredTen := sampleConfiguredT3Policies(t)

	for _, mode := range t3PolicyReadStoreModes() {
		t.Run(mode.name+"/SuccessMergeParityAnd1RORepeatableReadRTT", func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				platRaw []byte
				tenRaw  []byte
			}{
				{
					name:    "DefaultNilAndEmpty",
					platRaw: nil,
					tenRaw:  []byte(`{}`),
				},
				{
					name:    "DefaultNullJSON",
					platRaw: []byte(`null`),
					tenRaw:  []byte(`null`),
				},
				{
					name:    "ConfiguredMerge",
					platRaw: configuredPlat,
					tenRaw:  configuredTen,
				},
				{
					name:    "LegacyPlatformSupportURLCleared",
					platRaw: []byte(`{"organization":"Legacy Plat","support_url":"https://example.com:65536/help"}`),
					tenRaw:  []byte(`{}`),
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					legacyDB := newT3PolicyReadFakeDB()
					legacyDB.platformPolicy = tc.platRaw
					legacyDB.tenantPolicies["tnt_1"] = tc.tenRaw
					legacyStore := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: legacyDB}}
					want, err := legacyEffectivePolicyForTenant(context.Background(), legacyStore, "tnt_1")
					if err != nil {
						t.Fatalf("legacyEffectivePolicyForTenant: %v", err)
					}
					if legacyStore.totalRTTs() != 4 {
						t.Fatalf("legacy RTTs = %d, want 4", legacyStore.totalRTTs())
					}

					db := newT3PolicyReadFakeDB()
					db.platformPolicy = tc.platRaw
					db.tenantPolicies["tnt_1"] = tc.tenRaw
					st, base := mode.make(db)
					svc := NewT3PolicyService(st, nil)

					got, err := svc.EffectivePolicyForTenant(context.Background(), "tnt_1")
					if err != nil {
						t.Fatalf("EffectivePolicyForTenant: %v", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("effective policy mismatch:\ngot  = %+v\nwant = %+v", got, want)
					}
					if base.writeTxCalls.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("expected 0 write tx/rtts, got writeTx=%d writeRTTs=%d", base.writeTxCalls.Load(), base.writeRTTs.Load())
					}
					if db.queries.Load() != 2 {
						t.Fatalf("queries = %d, want 2", db.queries.Load())
					}
					wantOps := []string{"GetPlatformT3Policy", "GetTenantT3Policy"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true, RepeatableRead: true}
					if mode.batch {
						if base.totalRTTs() != 1 || base.readRTTs.Load() != 1 || base.batchCalls.Load() != 1 || base.dispatchedQueries.Load() != 2 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: totalRTTs=%d readRTTs=%d batch=%d dispatched=%d withScope=%d, want 1/1/1/2/0",
								base.totalRTTs(), base.readRTTs.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load(), base.withScopeCalls.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if len(base.batchCaptured) != 1 || !reflect.DeepEqual(base.batchCaptured[0], wantOps) {
							t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantOps)
						}
					} else {
						if base.totalRTTs() != 4 || base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 || base.dispatchedQueries.Load() != 0 {
							t.Fatalf("fallback metrics: totalRTTs=%d withScope=%d batch=%d dispatched=%d, want 4/1/0/0",
								base.totalRTTs(), base.withScopeCalls.Load(), base.batchCalls.Load(), base.dispatchedQueries.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}

					rawJSON, err := svc.EffectivePolicyJSON(context.Background(), "tnt_1")
					if err != nil {
						t.Fatalf("EffectivePolicyJSON: %v", err)
					}
					wantJSON, err := json.Marshal(want)
					if err != nil {
						t.Fatalf("marshal want: %v", err)
					}
					if string(rawJSON) != string(wantJSON) {
						t.Fatalf("EffectivePolicyJSON mismatch:\ngot  = %s\nwant = %s", rawJSON, wantJSON)
					}
					if mode.batch && (base.totalRTTs() != 2 || base.dispatchedQueries.Load() != 4) {
						t.Fatalf("after EffectivePolicyForTenant + EffectivePolicyJSON, totalRTTs=%d dispatched=%d, want 2/4",
							base.totalRTTs(), base.dispatchedQueries.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/NotRunnableBlockedParity", func(t *testing.T) {
			platRaw := []byte(`{"allowed_clients":["local-browser"]}`)
			tenRaw := []byte(`{"allowed_clients":["remote"]}`)

			legacyDB := newT3PolicyReadFakeDB()
			legacyDB.platformPolicy = platRaw
			legacyDB.tenantPolicies["tnt_1"] = tenRaw
			legacyStore := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: legacyDB}}
			_, legacyErr := legacyEffectivePolicyForTenant(context.Background(), legacyStore, "tnt_1")

			db := newT3PolicyReadFakeDB()
			db.platformPolicy = platRaw
			db.tenantPolicies["tnt_1"] = tenRaw
			st, base := mode.make(db)
			svc := NewT3PolicyService(st, nil)

			_, err := svc.EffectivePolicyForTenant(context.Background(), "tnt_1")
			if errs.From(err).Code != errs.CodeT3PolicyBlocked {
				t.Fatalf("err = %v (code %s), want CodeT3PolicyBlocked", err, errs.From(err).Code)
			}
			if legacyErr == nil || err.Error() != legacyErr.Error() {
				t.Fatalf("blocked err mismatch vs legacy:\ngot  = %v\nwant = %v", err, legacyErr)
			}
			if !reflect.DeepEqual(errs.From(err).Details, errs.From(legacyErr).Details) {
				t.Fatalf("blocked details mismatch:\ngot  = %#v\nwant = %#v", errs.From(err).Details, errs.From(legacyErr).Details)
			}
			if mode.batch && base.totalRTTs() != 1 {
				t.Fatalf("batch RTTs = %d, want 1", base.totalRTTs())
			}
		})

		t.Run(mode.name+"/ErrorPrecedenceMatrix", func(t *testing.T) {
			runTenantPolicyErrorPrecedenceMatrix(t, mode, "resolve effective T3 policy for tnt_1:",
				func(st Store) error {
					_, err := legacyEffectivePolicyForTenant(context.Background(), st, "tnt_1")
					return err
				},
				func(svc *T3PolicyService) error {
					_, err := svc.EffectivePolicyForTenant(context.Background(), "tnt_1")
					return err
				},
			)
		})
	}
}

func runTenantPolicyErrorPrecedenceMatrix(
	t *testing.T,
	mode t3PolicyReadStoreMode,
	wrapPrefix string,
	runLegacy func(st Store) error,
	runCurrent func(svc *T3PolicyService) error,
) {
	t.Helper()
	configuredPlat, configuredTen := sampleConfiguredT3Policies(t)
	platBoom := errors.New("platform read boom")
	tenBoom := errors.New("tenant read boom")
	commitBoom := errors.New("commit boom")

	for _, tc := range []struct {
		name                string
		platRaw             []byte
		platErr             error
		tenantPresent       bool
		tenRaw              []byte
		tenErr              error
		commitErr           error
		wantIs              error
		wantCode            errs.Code
		wantNotCode         errs.Code
		wantBatchDispatched int64
		wantFallbackQueries int64
	}{
		{
			name:                "PlatformDBErrorBeatsTenantErrNoRows",
			platErr:             platBoom,
			tenantPresent:       false,
			wantIs:              platBoom,
			wantNotCode:         errs.CodeNotFound,
			wantBatchDispatched: 2,
			wantFallbackQueries: 1,
		},
		{
			name:                "PlatformDBErrorBeatsTenantDBError",
			platErr:             platBoom,
			tenantPresent:       true,
			tenErr:              tenBoom,
			wantIs:              platBoom,
			wantBatchDispatched: 2,
			wantFallbackQueries: 1,
		},
		{
			name:                "PlatformErrNoRowsDoesNotMapToTenantNotFound",
			platErr:             pgx.ErrNoRows,
			tenantPresent:       false,
			wantIs:              pgx.ErrNoRows,
			wantNotCode:         errs.CodeNotFound,
			wantBatchDispatched: 2,
			wantFallbackQueries: 1,
		},
		{
			name:                "InvalidPlatformJSONBeatsTenantErrNoRows",
			platRaw:             []byte(`{bad-platform`),
			tenantPresent:       false,
			wantIs:              domain.ErrInvalidT3Policy,
			wantNotCode:         errs.CodeNotFound,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "InvalidPlatformJSONBeatsTenantDBError",
			platRaw:             []byte(`{bad-platform`),
			tenantPresent:       true,
			tenErr:              tenBoom,
			wantIs:              domain.ErrInvalidT3Policy,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "InvalidPlatformJSONBeatsTenantInvalidJSONAndCommitError",
			platRaw:             []byte(`{bad-platform`),
			tenantPresent:       true,
			tenRaw:              []byte(`{bad-tenant`),
			commitErr:           commitBoom,
			wantIs:              domain.ErrInvalidT3Policy,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "TenantErrNoRowsMapsToNotFound",
			platRaw:             configuredPlat,
			tenantPresent:       false,
			wantCode:            errs.CodeNotFound,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "TenantDBErrorPropagates",
			platRaw:             configuredPlat,
			tenantPresent:       true,
			tenErr:              tenBoom,
			wantIs:              tenBoom,
			wantNotCode:         errs.CodeNotFound,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "InvalidTenantJSONPropagatesAndBeatsCommitError",
			platRaw:             configuredPlat,
			tenantPresent:       true,
			tenRaw:              []byte(`{bad-tenant`),
			commitErr:           commitBoom,
			wantIs:              domain.ErrInvalidT3Policy,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
		{
			name:                "CommitErrorPropagates",
			platRaw:             configuredPlat,
			tenantPresent:       true,
			tenRaw:              configuredTen,
			commitErr:           commitBoom,
			wantIs:              commitBoom,
			wantBatchDispatched: 2,
			wantFallbackQueries: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupDB := func() *t3PolicyReadFakeDB {
				db := newT3PolicyReadFakeDB()
				db.platformPolicy = tc.platRaw
				db.platformPolicyErr = tc.platErr
				db.tenantPolicyErr = tc.tenErr
				if tc.tenantPresent {
					db.tenantPolicies["tnt_1"] = tc.tenRaw
				}
				return db
			}

			legacyStore := &t3PolicyReadFallbackStore{
				t3PolicyReadBaseStore: t3PolicyReadBaseStore{
					db:        setupDB(),
					commitErr: tc.commitErr,
				},
			}
			legacyErr := runLegacy(legacyStore)

			db := setupDB()
			st, base := mode.make(db)
			base.commitErr = tc.commitErr
			svc := NewT3PolicyService(st, nil)
			err := runCurrent(svc)

			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), wrapPrefix) {
				t.Fatalf("err = %q, want prefix %q", err.Error(), wrapPrefix)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantIs)
			}
			if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
				t.Fatalf("err = %v (code %s), want code %s", err, errs.From(err).Code, tc.wantCode)
			}
			if tc.wantNotCode != "" && errs.From(err).Code == tc.wantNotCode {
				t.Fatalf("err = %v unexpectedly had code %s", err, tc.wantNotCode)
			}
			if legacyErr == nil || err.Error() != legacyErr.Error() {
				t.Fatalf("error mismatch vs legacy:\ngot  = %v\nwant = %v", err, legacyErr)
			}
			if errs.From(err).Code != errs.From(legacyErr).Code {
				t.Fatalf("error code mismatch vs legacy: got %s, want %s", errs.From(err).Code, errs.From(legacyErr).Code)
			}
			wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true, RepeatableRead: true}
			wantBatchOps := []string{"GetPlatformT3Policy", "GetTenantT3Policy"}
			if mode.batch {
				if base.dispatchedQueries.Load() != tc.wantBatchDispatched {
					t.Fatalf("batch dispatchedQueries = %d, want %d", base.dispatchedQueries.Load(), tc.wantBatchDispatched)
				}
				if db.queries.Load() != tc.wantFallbackQueries {
					t.Fatalf("batch replayed queries = %d, want %d", db.queries.Load(), tc.wantFallbackQueries)
				}
				if base.totalRTTs() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch metrics: totalRTTs=%d batch=%d withScope=%d, want 1/1/0",
						base.totalRTTs(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
				if len(base.batchCaptured) != 1 || !reflect.DeepEqual(base.batchCaptured[0], wantBatchOps) {
					t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantBatchOps)
				}
			} else {
				if db.queries.Load() != tc.wantFallbackQueries {
					t.Fatalf("fallback queries = %d, want %d", db.queries.Load(), tc.wantFallbackQueries)
				}
				if base.dispatchedQueries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
					t.Fatalf("fallback metrics: dispatched=%d batch=%d withScope=%d, want 0/0/1",
						base.dispatchedQueries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}
		})
	}
}

func BenchmarkT3PolicyServiceReadBatch(b *testing.B) {
	platRaw, tenRaw := sampleConfiguredT3Policies(b)
	superCtx := t3HumanCtx("usr_super", true, "", "")
	adminCtx := t3HumanCtx("usr_admin", false, "tnt_1", authz.TenantAdmin)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run("GetPlatformPolicy/"+rtt.name+"/Before_WithScope_3RTTs", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw}
			st := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			b.ResetTimer()
			for b.Loop() {
				if _, err := legacyGetPlatformPolicy(superCtx, st); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("GetPlatformPolicy/"+rtt.name+"/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw}
			st := &t3PolicyReadBatchStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			svc := NewT3PolicyService(st, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.GetPlatformPolicy(superCtx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
		})

		b.Run("GetTenantPolicy/"+rtt.name+"/Before_WithScope_4RTTs", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw, tenantPolicies: map[string][]byte{"tnt_1": tenRaw}}
			st := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			b.ResetTimer()
			for b.Loop() {
				if _, err := legacyGetTenantPolicy(adminCtx, st); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("GetTenantPolicy/"+rtt.name+"/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw, tenantPolicies: map[string][]byte{"tnt_1": tenRaw}}
			st := &t3PolicyReadBatchStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			svc := NewT3PolicyService(st, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.GetTenantPolicy(adminCtx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
		})

		b.Run("EffectivePolicyForTenant/"+rtt.name+"/Before_WithScope_4RTTs", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw, tenantPolicies: map[string][]byte{"tnt_1": tenRaw}}
			st := &t3PolicyReadFallbackStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			b.ResetTimer()
			for b.Loop() {
				if _, err := legacyEffectivePolicyForTenant(context.Background(), st, "tnt_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("EffectivePolicyForTenant/"+rtt.name+"/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &t3PolicyReadFakeDB{skipHistory: true, platformPolicy: platRaw, tenantPolicies: map[string][]byte{"tnt_1": tenRaw}}
			st := &t3PolicyReadBatchStore{t3PolicyReadBaseStore: t3PolicyReadBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
			svc := NewT3PolicyService(st, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.EffectivePolicyForTenant(context.Background(), "tnt_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
			b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
			b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
		})
	}
}
