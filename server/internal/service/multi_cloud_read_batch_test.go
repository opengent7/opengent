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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errMultiCloudReadBatchQueued = errors.New("test: sqlc query queued into multi-cloud read batch")

type multiCloudCapturedQuery struct {
	sql  string
	args []any
}

type multiCloudCaptureDBTX struct {
	queries []multiCloudCapturedQuery
}

func (c *multiCloudCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, multiCloudCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errMultiCloudReadBatchQueued
}

func (c *multiCloudCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, multiCloudCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errMultiCloudReadBatchQueued
}

func (c *multiCloudCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, multiCloudCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return multiCloudCaptureRow{}
}

type multiCloudCaptureRow struct{}

func (multiCloudCaptureRow) Scan(_ ...any) error { return errMultiCloudReadBatchQueued }

type multiCloudErrorRow struct{ err error }

func (r multiCloudErrorRow) Scan(_ ...any) error { return r.err }

func scanMultiCloudStruct(src any, dest []any) error {
	v := reflect.ValueOf(src)
	if v.Kind() != reflect.Struct {
		return fmt.Errorf("scanMultiCloudStruct: expected struct, got %T", src)
	}
	if len(dest) != v.NumField() {
		return fmt.Errorf("scanMultiCloudStruct(%T): got %d scan dests, want %d", src, len(dest), v.NumField())
	}
	for i := range v.NumField() {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("scanMultiCloudStruct(%T): dest[%d] is not a non-nil pointer", src, i)
		}
		dv.Elem().Set(v.Field(i))
	}
	return nil
}

type multiCloudStructRow struct {
	val any
	err error
}

func (r multiCloudStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanMultiCloudStruct(r.val, dest)
}

type multiCloudSliceRows[T any] struct {
	rows    []T
	idx     int
	rowsErr error
}

func (*multiCloudSliceRows[T]) Close()                                       {}
func (r *multiCloudSliceRows[T]) Err() error                                 { return r.rowsErr }
func (*multiCloudSliceRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*multiCloudSliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*multiCloudSliceRows[T]) RawValues() [][]byte                          { return nil }
func (*multiCloudSliceRows[T]) Conn() *pgx.Conn                              { return nil }
func (*multiCloudSliceRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*multiCloudSliceRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *multiCloudSliceRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *multiCloudSliceRows[T]) Scan(dest ...any) error {
	return scanMultiCloudStruct(r.rows[r.idx-1], dest)
}

type multiCloudReplayDBTX struct {
	db       *multiCloudReadFakeDB
	captured []multiCloudCapturedQuery
	used     int
}

func (r *multiCloudReplayDBTX) nextCaptured() (multiCloudCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return multiCloudCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *multiCloudReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *multiCloudReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *multiCloudReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return multiCloudErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type multiCloudCountingDBTX struct {
	db     *multiCloudReadFakeDB
	onCall func()
}

func (c *multiCloudCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *multiCloudCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *multiCloudCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type multiCloudReadFakeDB struct {
	mu sync.Mutex

	target      sqlc.GetExecutionTargetWithSandboxConfigRow
	targetErr   error
	placements  []sqlc.SandboxInstancePlacement
	placeErr    error
	orphans     []sqlc.SandboxOrphanCleanup
	orphanErr   error
	transitions []sqlc.InstancePlacementTransition
	transErr    error
	leases      []sqlc.NodeMigrationLease
	leaseErr    error

	rolloutSettings sqlc.GetMultiCloudRolloutSettingsRow
	settingsErr     error
	rolloutBlockers sqlc.CountMultiCloudRolloutBlockersRow
	blockersErr     error

	skipHistory bool
	queries     atomic.Int64
	sqlNames    []string
	targetArgs  [][2]string
	listArgs    map[string][][2]string
}

func (db *multiCloudReadFakeDB) recordQuery(name string, args []any) {
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.sqlNames = append(db.sqlNames, name)
	if len(args) == 2 {
		pair := [2]string{fmt.Sprint(args[0]), fmt.Sprint(args[1])}
		if name == "GetExecutionTargetWithSandboxConfig" {
			db.targetArgs = append(db.targetArgs, pair)
		} else {
			if db.listArgs == nil {
				db.listArgs = make(map[string][][2]string)
			}
			db.listArgs[name] = append(db.listArgs[name], pair)
		}
	}
}

func (db *multiCloudReadFakeDB) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (db *multiCloudReadFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListReclaimableSandboxPlacementsForTarget :many"):
		db.recordQuery("ListReclaimableSandboxPlacementsForTarget", args)
		if db.placeErr != nil {
			return nil, db.placeErr
		}
		return &multiCloudSliceRows[sqlc.SandboxInstancePlacement]{rows: db.placements}, nil
	case strings.Contains(query, "-- name: ListSandboxOrphanCleanupsForTarget :many"):
		db.recordQuery("ListSandboxOrphanCleanupsForTarget", args)
		if db.orphanErr != nil {
			return nil, db.orphanErr
		}
		return &multiCloudSliceRows[sqlc.SandboxOrphanCleanup]{rows: db.orphans}, nil
	case strings.Contains(query, "-- name: ListUnreconciledTransitionsForTarget :many"):
		db.recordQuery("ListUnreconciledTransitionsForTarget", args)
		if db.transErr != nil {
			return nil, db.transErr
		}
		return &multiCloudSliceRows[sqlc.InstancePlacementTransition]{rows: db.transitions}, nil
	case strings.Contains(query, "-- name: ListQuarantinedNodeLeasesForTarget :many"):
		db.recordQuery("ListQuarantinedNodeLeasesForTarget", args)
		if db.leaseErr != nil {
			return nil, db.leaseErr
		}
		return &multiCloudSliceRows[sqlc.NodeMigrationLease]{rows: db.leases}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *multiCloudReadFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return multiCloudErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetExecutionTargetWithSandboxConfig :one"):
		db.recordQuery("GetExecutionTargetWithSandboxConfig", args)
		return multiCloudStructRow{val: db.target, err: db.targetErr}
	case strings.Contains(query, "-- name: GetMultiCloudRolloutSettings :one"):
		db.recordQuery("GetMultiCloudRolloutSettings", args)
		return multiCloudStructRow{val: db.rolloutSettings, err: db.settingsErr}
	case strings.Contains(query, "-- name: CountMultiCloudRolloutBlockers :one"):
		db.recordQuery("CountMultiCloudRolloutBlockers", args)
		return multiCloudStructRow{val: db.rolloutBlockers, err: db.blockersErr}
	default:
		return multiCloudErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type multiCloudReadBaseStore struct {
	db          *multiCloudReadFakeDB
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

func (s *multiCloudReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *multiCloudReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *multiCloudReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *multiCloudReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&multiCloudCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *multiCloudReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type multiCloudReadFallbackStore struct {
	multiCloudReadBaseStore
}

type multiCloudReadBatchStore struct {
	multiCloudReadBaseStore
}

func (s *multiCloudReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &multiCloudCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errMultiCloudReadBatchQueued) {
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

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &multiCloudReplayDBTX{db: s.db, captured: capDB.queries}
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

type multiCloudReadStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *multiCloudReadFakeDB) (Store, *multiCloudReadBaseStore)
}

func multiCloudReadStoreModes() []multiCloudReadStoreMode {
	return []multiCloudReadStoreMode{
		{
			name:      "batch",
			usesBatch: true,
			make: func(db *multiCloudReadFakeDB) (Store, *multiCloudReadBaseStore) {
				st := &multiCloudReadBatchStore{multiCloudReadBaseStore: multiCloudReadBaseStore{db: db}}
				return st, &st.multiCloudReadBaseStore
			},
		},
		{
			name:      "fallback",
			usesBatch: false,
			make: func(db *multiCloudReadFakeDB) (Store, *multiCloudReadBaseStore) {
				st := &multiCloudReadFallbackStore{multiCloudReadBaseStore: multiCloudReadBaseStore{db: db}}
				return st, &st.multiCloudReadBaseStore
			},
		},
	}
}

func multiCloudTenantAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   domain.TenantActive,
		Role:     authz.TenantAdmin,
	})
}

func multiCloudPlatformAdminCtx(userID string) context.Context {
	return auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: true,
	})
}

func sampleReclaimableFixture(tenantID, targetID, sandboxDriver string) *multiCloudReadFakeDB {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	return &multiCloudReadFakeDB{
		target: sqlc.GetExecutionTargetWithSandboxConfigRow{
			ID:            targetID,
			TenantID:      tenantID,
			Name:          "target-1",
			Type:          "sandbox",
			Visibility:    "tenant",
			SandboxDriver: sandboxDriver,
		},
		placements: []sqlc.SandboxInstancePlacement{
			{
				ID:                        "plm_1",
				TenantID:                  tenantID,
				OriginalProjectID:         "prj_1",
				InstanceID:                "ins_1",
				TargetID:                  targetID,
				Role:                      "retired_byoc_pending_confirm",
				DataGeneration:            2,
				ProviderHandle:            "vm-handle-1",
				RetainedForManualRecovery: false,
				CreatedAt:                 pgtype.Timestamptz{Time: t0, Valid: true},
			},
			{
				ID:                        "plm_2",
				TenantID:                  tenantID,
				OriginalProjectID:         "prj_1",
				InstanceID:                "ins_2",
				TargetID:                  targetID,
				Role:                      "retired_awaiting_recovery_release",
				DataGeneration:            3,
				ProviderHandle:            "vm-handle-2",
				RetainedForManualRecovery: true,
				RetirementReason:          "historical_mismatch",
				CreatedAt:                 pgtype.Timestamptz{Time: t0.Add(time.Minute), Valid: true},
			},
		},
		orphans: []sqlc.SandboxOrphanCleanup{
			{
				ID:                        "oc_1",
				TenantID:                  tenantID,
				OriginalProjectID:         "prj_2",
				InstanceID:                "ins_3",
				TargetID:                  targetID,
				CleanupState:              "pending",
				DataGeneration:            4,
				ProviderHandle:            "orphan-handle-1",
				RetainedForManualRecovery: false,
				CreatedAt:                 pgtype.Timestamptz{Time: t0.Add(2 * time.Minute), Valid: true},
			},
		},
		transitions: []sqlc.InstancePlacementTransition{
			{
				ID:                       "trn_1",
				TenantID:                 tenantID,
				OriginalProjectID:        "prj_3",
				InstanceID:               "ins_4",
				TargetID:                 targetID,
				DataGeneration:           5,
				DestinationEvidenceState: "dispatch_uncertain",
				DispatchRevision:         7,
				CreatedAt:                pgtype.Timestamptz{Time: t0.Add(3 * time.Minute), Valid: true},
			},
		},
		leases: []sqlc.NodeMigrationLease{
			{
				ID:                "nml_1",
				TenantID:          tenantID,
				OriginalProjectID: "prj_4",
				InstanceID:        "ins_5",
				TargetID:          targetID,
				State:             "quarantined_post_cutover_modified",
				CreatedAt:         pgtype.Timestamptz{Time: t0.Add(4 * time.Minute), Valid: true},
			},
		},
	}
}

func sampleRolloutStatusFixture() *multiCloudReadFakeDB {
	installedAt := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
	return &multiCloudReadFakeDB{
		rolloutSettings: sqlc.GetMultiCloudRolloutSettingsRow{
			MultiCloudV1Rollout:         string(domain.MultiCloudRolloutEnabled),
			QuarantinedDrivers:          []byte(`["aws-ec2","e2b"]`),
			TransitionLedgerInstalledAt: pgtype.Timestamptz{Time: installedAt, Valid: true},
		},
		rolloutBlockers: sqlc.CountMultiCloudRolloutBlockersRow{
			OpenIntents:               1,
			OpenPlacements:            2,
			OpenOrphanCleanups:        3,
			OpenMigrations:            4,
			OpenNodeLeases:            5,
			UnreconciledTransitions:   6,
			PendingSnapshotCleanups:   7,
			OpenUnboundN1Tokens:       8,
			OpenBoundOrRevokedNTokens: 9,
		},
	}
}

func TestMultiCloudListReclaimableResources_BatchRTTAndParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mc_reclaim"
		userID   = "usr_mc_admin"
		targetID = "tgt_mc_1"
	)

	driverCases := []struct {
		name           string
		driver         string
		wantPlm1Kind   domain.ReclaimKind
		wantOrphanKind domain.ReclaimKind
	}{
		{
			name:           "byoc_aliyun_ecs",
			driver:         domain.CloudVMDriverAliyunECS,
			wantPlm1Kind:   domain.ReclaimKindBYOCVM,
			wantOrphanKind: domain.ReclaimKindBYOCVM,
		},
		{
			name:           "byoc_aws_ec2",
			driver:         domain.CloudVMDriverAWSEC2,
			wantPlm1Kind:   domain.ReclaimKindBYOCVM,
			wantOrphanKind: domain.ReclaimKindBYOCVM,
		},
		{
			name:           "byoc_gcp_gce",
			driver:         domain.CloudVMDriverGCPGCE,
			wantPlm1Kind:   domain.ReclaimKindBYOCVM,
			wantOrphanKind: domain.ReclaimKindBYOCVM,
		},
		{
			name:           "byoc_azure_vm",
			driver:         domain.CloudVMDriverAzureVM,
			wantPlm1Kind:   domain.ReclaimKindBYOCVM,
			wantOrphanKind: domain.ReclaimKindBYOCVM,
		},
		{
			name:           "non_byoc_e2b",
			driver:         domain.SandboxDriverE2B,
			wantPlm1Kind:   domain.ReclaimKindOrphanCleanup,
			wantOrphanKind: domain.ReclaimKindOrphanCleanup,
		},
		{
			name:           "non_byoc_docker",
			driver:         "docker",
			wantPlm1Kind:   domain.ReclaimKindOrphanCleanup,
			wantOrphanKind: domain.ReclaimKindOrphanCleanup,
		},
		{
			name:           "non_byoc_legacy_cloudvm_unregistered",
			driver:         "cloudvm",
			wantPlm1Kind:   domain.ReclaimKindOrphanCleanup,
			wantOrphanKind: domain.ReclaimKindOrphanCleanup,
		},
	}

	for _, dc := range driverCases {
		t.Run(dc.name, func(t *testing.T) {
			t.Parallel()

			results := make(map[string][]ReclaimableResourceItem, 2)
			for _, mode := range multiCloudReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleReclaimableFixture(tenantID, targetID, dc.driver)
					st, base := mode.make(db)
					svc := NewMultiCloudService(st, nil)

					items, err := svc.ListReclaimableResourcesFromAPI(multiCloudTenantAdminCtx(tenantID, userID), targetID)
					if err != nil {
						t.Fatalf("ListReclaimableResourcesFromAPI failed: %v", err)
					}
					results[mode.name] = items

					if len(items) != 5 {
						t.Fatalf("len(items) = %d, want 5", len(items))
					}
					wantKinds := []domain.ReclaimResourceKind{
						domain.ReclaimResourcePlacement,
						domain.ReclaimResourcePlacement,
						domain.ReclaimResourceOrphanCleanup,
						domain.ReclaimResourceTransition,
						domain.ReclaimResourceNodeMigrationLease,
					}
					wantIDs := []string{"plm_1", "plm_2", "oc_1", "trn_1", "nml_1"}
					wantReclaimKinds := []domain.ReclaimKind{
						dc.wantPlm1Kind,
						domain.ReclaimKindHistoricalMismatched,
						dc.wantOrphanKind,
						domain.ReclaimKindOrphanTransition,
						domain.ReclaimKindQuarantinedNodeLease,
					}
					for i := range items {
						if items[i].ResourceKind != wantKinds[i] || items[i].ResourceID != wantIDs[i] || items[i].ReclaimKind != wantReclaimKinds[i] {
							t.Fatalf("items[%d] = (%s, %s, %s), want (%s, %s, %s)",
								i, items[i].ResourceKind, items[i].ResourceID, items[i].ReclaimKind,
								wantKinds[i], wantIDs[i], wantReclaimKinds[i])
						}
					}
					if items[3].DispatchRevision != 7 || items[0].ProviderHandle != "vm-handle-1" {
						t.Fatalf("unexpected item fields: plm0=%+v trn=%+v", items[0], items[3])
					}

					if db.queries.Load() != 5 {
						t.Fatalf("queries = %d, want 5", db.queries.Load())
					}
					wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
					if mode.usesBatch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 1 batch call and 0 withScope calls, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if !reflect.DeepEqual(base.batchStepCounts, []int{5}) {
							t.Fatalf("batchStepCounts = %v, want [5]", base.batchStepCounts)
						}
						if base.rtts.Load() != 1 {
							t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
					} else {
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
							t.Fatalf("expected 0 batch calls and 1 withScope call, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if base.rtts.Load() != 7 {
							t.Fatalf("fallback rtts = %d, want 7 (BEGIN + 5 queries + COMMIT)", base.rtts.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}

					if !reflect.DeepEqual(db.targetArgs, [][2]string{{targetID, tenantID}}) {
						t.Fatalf("GetExecutionTargetWithSandboxConfig args = %v, want [[%s %s]]", db.targetArgs, targetID, tenantID)
					}
					for _, qname := range []string{
						"ListReclaimableSandboxPlacementsForTarget",
						"ListSandboxOrphanCleanupsForTarget",
						"ListUnreconciledTransitionsForTarget",
						"ListQuarantinedNodeLeasesForTarget",
					} {
						if !reflect.DeepEqual(db.listArgs[qname], [][2]string{{tenantID, targetID}}) {
							t.Fatalf("%s args = %v, want [[%s %s]]", qname, db.listArgs[qname], tenantID, targetID)
						}
					}
				})
			}

			if !reflect.DeepEqual(results["batch"], results["fallback"]) {
				t.Fatalf("batch vs fallback output mismatch:\nbatch:    %+v\nfallback: %+v", results["batch"], results["fallback"])
			}
		})
	}
}

func TestMultiCloudListReclaimableResources_EmptyListsReturnNil(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mc_empty"
		userID   = "usr_mc_empty"
		targetID = "tgt_mc_empty"
	)
	for _, mode := range multiCloudReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &multiCloudReadFakeDB{
				target: sqlc.GetExecutionTargetWithSandboxConfigRow{
					ID:            targetID,
					TenantID:      tenantID,
					SandboxDriver: domain.CloudVMDriverAWSEC2,
				},
			}
			st, base := mode.make(db)
			svc := NewMultiCloudService(st, nil)

			items, err := svc.ListReclaimableResourcesFromAPI(multiCloudTenantAdminCtx(tenantID, userID), targetID)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if items != nil {
				t.Fatalf("expected nil slice for empty reclaimables, got %#v", items)
			}
			if mode.usesBatch && base.rtts.Load() != 1 {
				t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
			}
		})
	}
}

func TestMultiCloudListReclaimableResources_NotFoundPrecedence(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mc_nf"
		userID   = "usr_mc_nf"
		targetID = "tgt_missing"
	)
	placeErr := errors.New("placements query failed")
	orphanErr := errors.New("orphans query failed")
	transErr := errors.New("transitions query failed")
	leaseErr := errors.New("leases query failed")

	cases := []struct {
		name      string
		configure func(db *multiCloudReadFakeDB)
	}{
		{
			name: "target_missing_with_populated_lists",
			configure: func(db *multiCloudReadFakeDB) {
				db.targetErr = pgx.ErrNoRows
			},
		},
		{
			name: "target_missing_beats_placements_error",
			configure: func(db *multiCloudReadFakeDB) {
				db.targetErr = pgx.ErrNoRows
				db.placeErr = placeErr
			},
		},
		{
			name: "target_missing_beats_all_list_errors",
			configure: func(db *multiCloudReadFakeDB) {
				db.targetErr = pgx.ErrNoRows
				db.placeErr = placeErr
				db.orphanErr = orphanErr
				db.transErr = transErr
				db.leaseErr = leaseErr
			},
		},
	}

	for _, mode := range multiCloudReadStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleReclaimableFixture(tenantID, targetID, domain.CloudVMDriverAWSEC2)
				tc.configure(db)
				st, _ := mode.make(db)
				svc := NewMultiCloudService(st, nil)

				items, err := svc.ListReclaimableResourcesFromAPI(multiCloudTenantAdminCtx(tenantID, userID), targetID)
				if err == nil {
					t.Fatalf("expected NotFound error, got items=%+v", items)
				}
				if items != nil {
					t.Fatalf("expected nil items on error, got %+v", items)
				}
				wantNotFound := errs.From(errs.NotFound("target"))
				gotErr := errs.From(err)
				if gotErr.Code != wantNotFound.Code {
					t.Fatalf("err code = %q, want %q (err=%v)", gotErr.Code, wantNotFound.Code, err)
				}
				if gotErr.Message != wantNotFound.Message {
					t.Fatalf("err message = %q, want %q (err=%v)", gotErr.Message, wantNotFound.Message, err)
				}
				for _, listErr := range []error{placeErr, orphanErr, transErr, leaseErr} {
					if errors.Is(err, listErr) {
						t.Fatalf("NotFound(target) must take precedence over list error %v, got %v", listErr, err)
					}
				}
			})
		}
	}
}

func TestMultiCloudListReclaimableResources_ErrorPropagation(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mc_err"
		userID   = "usr_mc_err"
		targetID = "tgt_mc_err"
	)
	targetErr := errors.New("target lookup timeout")
	placeErr := errors.New("placements timeout")
	orphanErr := errors.New("orphans timeout")
	transErr := errors.New("transitions timeout")
	leaseErr := errors.New("leases timeout")

	cases := []struct {
		name      string
		configure func(db *multiCloudReadFakeDB)
		wantErr   error
	}{
		{
			name: "target_db_error_precedes_list_errors",
			configure: func(db *multiCloudReadFakeDB) {
				db.targetErr = targetErr
				db.placeErr = placeErr
				db.orphanErr = orphanErr
			},
			wantErr: targetErr,
		},
		{
			name: "placements_error_precedes_later_lists",
			configure: func(db *multiCloudReadFakeDB) {
				db.placeErr = placeErr
				db.orphanErr = orphanErr
				db.transErr = transErr
			},
			wantErr: placeErr,
		},
		{
			name: "orphans_error_precedes_later_lists",
			configure: func(db *multiCloudReadFakeDB) {
				db.orphanErr = orphanErr
				db.transErr = transErr
				db.leaseErr = leaseErr
			},
			wantErr: orphanErr,
		},
		{
			name: "transitions_error_precedes_leases",
			configure: func(db *multiCloudReadFakeDB) {
				db.transErr = transErr
				db.leaseErr = leaseErr
			},
			wantErr: transErr,
		},
		{
			name: "leases_error",
			configure: func(db *multiCloudReadFakeDB) {
				db.leaseErr = leaseErr
			},
			wantErr: leaseErr,
		},
	}

	for _, mode := range multiCloudReadStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleReclaimableFixture(tenantID, targetID, domain.CloudVMDriverAWSEC2)
				tc.configure(db)
				st, _ := mode.make(db)
				svc := NewMultiCloudService(st, nil)

				items, err := svc.ListReclaimableResourcesFromAPI(multiCloudTenantAdminCtx(tenantID, userID), targetID)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if items != nil {
					t.Fatalf("expected nil items on error, got %+v", items)
				}
			})
		}
	}
}

func TestMultiCloudListReclaimableResources_AuthAndCanceledContext(t *testing.T) {
	t.Parallel()

	t.Run("forbidden_member_no_db_call", func(t *testing.T) {
		t.Parallel()
		db := sampleReclaimableFixture("tnt_1", "tgt_1", domain.CloudVMDriverAWSEC2)
		st := &multiCloudReadBatchStore{multiCloudReadBaseStore: multiCloudReadBaseStore{db: db}}
		svc := NewMultiCloudService(st, nil)

		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Status: domain.TenantActive, Role: authz.Member})
		_, err := svc.ListReclaimableResourcesFromAPI(ctx, "tgt_1")
		if got := errs.From(err).Code; got != errs.CodePermissionDenied {
			t.Fatalf("err code = %q, want %q (err=%v)", got, errs.CodePermissionDenied, err)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/store calls on forbidden, got queries=%d batch=%d withScope=%d",
				db.queries.Load(), st.batchCalls.Load(), st.withScopeCalls.Load())
		}
	})

	for _, mode := range multiCloudReadStoreModes() {
		t.Run("canceled_"+mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleReclaimableFixture("tnt_1", "tgt_1", domain.CloudVMDriverAWSEC2)
			st, base := mode.make(db)
			svc := NewMultiCloudService(st, nil)

			ctx, cancel := context.WithCancel(multiCloudTenantAdminCtx("tnt_1", "usr_1"))
			cancel()
			items, err := svc.ListReclaimableResourcesFromAPI(ctx, "tgt_1")
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if items != nil {
				t.Fatalf("expected nil items on canceled ctx, got %+v", items)
			}
			if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 DB/store calls on canceled ctx, got queries=%d batch=%d withScope=%d",
					db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestMultiCloudGetRolloutStatus_BatchRTTAndParity(t *testing.T) {
	t.Parallel()

	const userID = "usr_superadmin"
	results := make(map[string]MultiCloudRolloutStatusView, 2)

	for _, mode := range multiCloudReadStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleRolloutStatusFixture()
			st, base := mode.make(db)
			svc := NewMultiCloudService(st, nil)

			out, err := svc.GetMultiCloudRolloutStatus(multiCloudPlatformAdminCtx(userID))
			if err != nil {
				t.Fatalf("GetMultiCloudRolloutStatus failed: %v", err)
			}
			results[mode.name] = out

			if out.State.Rollout != domain.MultiCloudRolloutEnabled {
				t.Fatalf("Rollout = %q, want %q", out.State.Rollout, domain.MultiCloudRolloutEnabled)
			}
			if !reflect.DeepEqual(out.State.QuarantinedDrivers, []string{"aws-ec2", "e2b"}) {
				t.Fatalf("QuarantinedDrivers = %v, want [aws-ec2 e2b]", out.State.QuarantinedDrivers)
			}
			wantInstalled := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
			if !out.State.TransitionLedgerInstalled.Equal(wantInstalled) {
				t.Fatalf("TransitionLedgerInstalled = %v, want %v", out.State.TransitionLedgerInstalled, wantInstalled)
			}
			wantBlockers := MultiCloudRolloutBlockersView{
				OpenIntents:               1,
				OpenPlacements:            2,
				OpenOrphanCleanups:        3,
				OpenMigrations:            4,
				OpenNodeLeases:            5,
				UnreconciledTransitions:   6,
				PendingSnapshotCleanups:   7,
				OpenUnboundN1Tokens:       8,
				OpenBoundOrRevokedNTokens: 9,
			}
			if out.Blockers != wantBlockers {
				t.Fatalf("Blockers = %+v, want %+v", out.Blockers, wantBlockers)
			}

			if db.queries.Load() != 2 {
				t.Fatalf("queries = %d, want 2", db.queries.Load())
			}
			wantScope := store.Scope{Platform: true, UserID: userID, ReadOnly: true}
			if mode.usesBatch {
				if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 1 batch call and 0 withScope calls, got batch=%d withScope=%d",
						base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
					t.Fatalf("batchStepCounts = %v, want [2]", base.batchStepCounts)
				}
				if base.rtts.Load() != 1 {
					t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			} else {
				if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
					t.Fatalf("expected 0 batch calls and 1 withScope call, got batch=%d withScope=%d",
						base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if base.rtts.Load() != 4 {
					t.Fatalf("fallback rtts = %d, want 4 (BEGIN + 2 queries + COMMIT)", base.rtts.Load())
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}
		})
	}

	if !reflect.DeepEqual(results["batch"], results["fallback"]) {
		t.Fatalf("batch vs fallback rollout status mismatch:\nbatch:    %+v\nfallback: %+v", results["batch"], results["fallback"])
	}
}

func TestMultiCloudGetRolloutStatus_ErrorPropagation(t *testing.T) {
	t.Parallel()

	settingsErr := errors.New("rollout settings failed")
	blockersErr := errors.New("rollout blockers failed")

	cases := []struct {
		name        string
		settingsErr error
		blockersErr error
		wantErr     error
	}{
		{
			name:        "settings_error_precedes_blockers_error",
			settingsErr: settingsErr,
			blockersErr: blockersErr,
			wantErr:     settingsErr,
		},
		{
			name:        "blockers_error",
			blockersErr: blockersErr,
			wantErr:     blockersErr,
		},
	}

	for _, mode := range multiCloudReadStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleRolloutStatusFixture()
				db.settingsErr = tc.settingsErr
				db.blockersErr = tc.blockersErr
				st, _ := mode.make(db)
				svc := NewMultiCloudService(st, nil)

				out, err := svc.GetMultiCloudRolloutStatus(multiCloudPlatformAdminCtx("usr_sa"))
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if !reflect.DeepEqual(out, MultiCloudRolloutStatusView{}) {
					t.Fatalf("expected zero status view on error, got %+v", out)
				}
			})
		}
	}
}

func TestMultiCloudGetRolloutStatus_AuthAndCanceledContext(t *testing.T) {
	t.Parallel()

	t.Run("non_superadmin_forbidden_no_db_call", func(t *testing.T) {
		t.Parallel()
		db := sampleRolloutStatusFixture()
		st := &multiCloudReadBatchStore{multiCloudReadBaseStore: multiCloudReadBaseStore{db: db}}
		svc := NewMultiCloudService(st, nil)

		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_regular", IsSuperAdmin: false})
		_, err := svc.GetMultiCloudRolloutStatus(ctx)
		if got := errs.From(err).Code; got != errs.CodePermissionDenied {
			t.Fatalf("err code = %q, want %q (err=%v)", got, errs.CodePermissionDenied, err)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/store calls on forbidden, got queries=%d batch=%d withScope=%d",
				db.queries.Load(), st.batchCalls.Load(), st.withScopeCalls.Load())
		}
	})

	for _, mode := range multiCloudReadStoreModes() {
		t.Run("canceled_"+mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleRolloutStatusFixture()
			st, base := mode.make(db)
			svc := NewMultiCloudService(st, nil)

			ctx, cancel := context.WithCancel(multiCloudPlatformAdminCtx("usr_sa"))
			cancel()
			_, err := svc.GetMultiCloudRolloutStatus(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 DB/store calls on canceled ctx, got queries=%d batch=%d withScope=%d",
					db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func benchmarkMultiCloudReadModes(b *testing.B, beforeLabel string, dbFixture func() *multiCloudReadFakeDB, invoke func(st Store) error) {
	b.Helper()
	const rttDelay = 2 * time.Millisecond

	b.Run("2msRTT", func(b *testing.B) {
		b.Run(beforeLabel, func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &multiCloudReadFallbackStore{
				multiCloudReadBaseStore: multiCloudReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}

			b.ResetTimer()
			for range b.N {
				if err := invoke(st); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &multiCloudReadBatchStore{
				multiCloudReadBaseStore: multiCloudReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}

			b.ResetTimer()
			for range b.N {
				if err := invoke(st); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkMultiCloudListReclaimableResources(b *testing.B) {
	const (
		tenantID = "tnt_mc_bench"
		userID   = "usr_mc_bench"
		targetID = "tgt_mc_bench"
	)
	ctx := multiCloudTenantAdminCtx(tenantID, userID)

	benchmarkMultiCloudReadModes(b, "Before_WithScope_7RTTs",
		func() *multiCloudReadFakeDB {
			return sampleReclaimableFixture(tenantID, targetID, domain.CloudVMDriverAWSEC2)
		},
		func(st Store) error {
			svc := NewMultiCloudService(st, nil)
			_, err := svc.ListReclaimableResourcesFromAPI(ctx, targetID)
			return err
		},
	)
}

func BenchmarkMultiCloudGetRolloutStatus(b *testing.B) {
	ctx := multiCloudPlatformAdminCtx("usr_sa_bench")

	benchmarkMultiCloudReadModes(b, "Before_WithScope_4RTTs",
		sampleRolloutStatusFixture,
		func(st Store) error {
			svc := NewMultiCloudService(st, nil)
			_, err := svc.GetMultiCloudRolloutStatus(ctx)
			return err
		},
	)
}

func TestResolveReclaimTargetMetaBYOCClassification(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, entry := range domain.AllDriverCatalogEntries() {
		wantBYOC := entry.Family == domain.DriverFamilyCloudVM
		db := &multiCloudReadFakeDB{
			target: sqlc.GetExecutionTargetWithSandboxConfigRow{
				ID:            "tgt_1",
				TenantID:      "tnt_1",
				SandboxDriver: entry.Driver,
			},
		}
		isBYOC, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, sqlc.New(db), "tnt_1", "tgt_1")
		if err != nil {
			t.Fatalf("driver=%q unexpected err: %v", entry.Driver, err)
		}
		if isBYOC != wantBYOC || isPlatformOwned {
			t.Fatalf("driver=%q got (isBYOC=%v, isPlatformOwned=%v), want (%v, false)", entry.Driver, isBYOC, isPlatformOwned, wantBYOC)
		}
	}

	for _, drv := range []string{"docker", "", "cloudvm"} {
		db := &multiCloudReadFakeDB{
			target: sqlc.GetExecutionTargetWithSandboxConfigRow{
				ID:            "tgt_non_byoc",
				TenantID:      ids.PoolTenant,
				SandboxDriver: drv,
			},
		}
		isBYOC, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, sqlc.New(db), "tnt_1", "tgt_non_byoc")
		if err != nil {
			t.Fatalf("driver=%q unexpected err: %v", drv, err)
		}
		if isBYOC || !isPlatformOwned {
			t.Fatalf("driver=%q got (isBYOC=%v, isPlatformOwned=%v), want (false, true)", drv, isBYOC, isPlatformOwned)
		}
	}

	missingDB := &multiCloudReadFakeDB{targetErr: pgx.ErrNoRows}
	if _, _, err := resolveReclaimTargetMeta(ctx, sqlc.New(missingDB), "tnt_1", "tgt_missing"); err == nil || !strings.Contains(err.Error(), "RECLAIM_TARGET_OWNERSHIP_UNVERIFIED") {
		t.Fatalf("missing target err = %v, want RECLAIM_TARGET_OWNERSHIP_UNVERIFIED", err)
	}
}
