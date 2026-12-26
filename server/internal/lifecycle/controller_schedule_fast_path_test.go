package lifecycle

import (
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
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type scheduleScalarRow[T any] struct {
	val T
	err error
}

func (r scheduleScalarRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("scheduleScalarRow expected 1 dest, got %d", len(dest))
	}
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.val))
	return nil
}

type scheduleStructSliceRows[T any] struct {
	pgx.Rows
	items []T
	idx   int
}

func (r *scheduleStructSliceRows[T]) Close()     {}
func (r *scheduleStructSliceRows[T]) Err() error { return nil }
func (r *scheduleStructSliceRows[T]) CommandTag() pgconn.CommandTag {
	return pgconn.NewCommandTag("SELECT")
}
func (r *scheduleStructSliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *scheduleStructSliceRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *scheduleStructSliceRows[T]) Scan(dest ...any) error {
	rv := reflect.ValueOf(r.items[r.idx-1])
	for i := 0; i < len(dest) && i < rv.NumField(); i++ {
		reflect.ValueOf(dest[i]).Elem().Set(rv.Field(i))
	}
	return nil
}

func (r *scheduleStructSliceRows[T]) Values() ([]any, error) { return nil, nil }
func (r *scheduleStructSliceRows[T]) RawValues() [][]byte    { return nil }
func (r *scheduleStructSliceRows[T]) Conn() *pgx.Conn        { return nil }

type scheduleRiverRow struct {
	kind  string
	queue string
	now   time.Time
}

func (r scheduleRiverRow) Scan(dest ...any) error {
	vals := []any{
		int64(1), []byte(`{}`), int16(0), nil, nil, r.now, nil, nil,
		r.kind, int16(3), []byte(`{}`), int16(1), r.queue, "available", r.now, nil, nil, nil, false,
	}
	if len(dest) > len(vals) {
		return fmt.Errorf("scheduleRiverRow: unexpected scan dest count %d", len(dest))
	}
	for i := range dest {
		if vals[i] == nil {
			continue
		}
		dst := reflect.ValueOf(dest[i]).Elem()
		src := reflect.ValueOf(vals[i])
		if src.Type().AssignableTo(dst.Type()) {
			dst.Set(src)
		} else if src.Type().ConvertibleTo(dst.Type()) {
			dst.Set(src.Convert(dst.Type()))
		} else if dst.Kind() == reflect.Pointer && src.Type().AssignableTo(dst.Type().Elem()) {
			ptr := reflect.New(dst.Type().Elem())
			ptr.Elem().Set(src)
			dst.Set(ptr)
		} else {
			return fmt.Errorf("scheduleRiverRow: unsupported scan dest %T from %T at col %d", dest[i], vals[i], i)
		}
	}
	return nil
}

type scheduleStubEgressSyncer struct{}

func (scheduleStubEgressSyncer) SyncEgress(context.Context, time.Time) error { return nil }
func (scheduleStubEgressSyncer) NotifyEgressExpiry(context.Context, string, string, time.Time) error {
	return nil
}

type scheduleFakeDB struct {
	pgx.Tx

	mu sync.Mutex

	inst  sqlc.AgentInstance
	op    sqlc.Operation
	class sqlc.InstanceClass

	getInstErr          error
	classErr            error
	poolGrantRevoked    bool
	poolGrantRevokedErr error
	imageBuildPlatform  string
	imageBuildErr       error

	visibleTargets []sqlc.ExecutionTarget
	nodes          []sqlc.ListSchedulableNodesRow
	poolNodes      []sqlc.ListSchedulablePoolNodesRow

	placedNode    sqlc.GetPlacedNodeCapacityRow
	placedNodeErr error

	sandboxRows []sqlc.ListSchedulableSandboxTargetsRow
	sandboxErr  error

	lockInstErr        error
	lockOpErr          error
	lockPoolTargetsErr error
	onLockPoolTargets  func()

	dbRTT        time.Duration
	skipTracking bool

	queries                atomic.Int64
	dbRTTs                 atomic.Int64
	totalPoolTargetsLocked atomic.Int64
	egressSyncCalls        atomic.Int64

	calls             []string
	counts            map[string]int
	lockedPoolTargets [][]string
	sandboxTargetArgs [][]string
	setPhases         []string
	waitingReasons    []string
	finishedCode      string
	finishedStatus    string
	placedTargetID    string
	placedNodeID      string
	updatedStates     []string
}

func newScheduleFakeDB(inst sqlc.AgentInstance, op sqlc.Operation) *scheduleFakeDB {
	return &scheduleFakeDB{
		inst:   inst,
		op:     op,
		counts: map[string]int{},
	}
}

func (d *scheduleFakeDB) Conn() *pgx.Conn { return nil }

func (d *scheduleFakeDB) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(d))
}

func (d *scheduleFakeDB) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(d), d)
}

func (d *scheduleFakeDB) record(name string) {
	d.queries.Add(1)
	d.dbRTTs.Add(1)
	if d.dbRTT > 0 {
		time.Sleep(d.dbRTT)
	}
	if d.skipTracking {
		return
	}
	d.mu.Lock()
	d.calls = append(d.calls, name)
	d.counts[name]++
	d.mu.Unlock()
}

func (d *scheduleFakeDB) countOf(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.counts[name]
}

func (d *scheduleFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "name: LockTenantInstances :exec"):
		d.record("LockTenantInstances")
		return pgconn.NewCommandTag("SELECT 1"), nil

	case strings.Contains(sql, "name: LockPoolTargets :exec"):
		d.record("LockPoolTargets")
		if d.onLockPoolTargets != nil {
			d.onLockPoolTargets()
		}
		if len(args) > 0 {
			if targetIDs, ok := args[0].([]string); ok {
				d.totalPoolTargetsLocked.Add(int64(len(targetIDs)))
				if !d.skipTracking {
					d.mu.Lock()
					d.lockedPoolTargets = append(d.lockedPoolTargets, append([]string(nil), targetIDs...))
					d.mu.Unlock()
				}
			}
		}
		if d.lockPoolTargetsErr != nil {
			return pgconn.CommandTag{}, d.lockPoolTargetsErr
		}
		return pgconn.NewCommandTag("SELECT 1"), nil

	case strings.Contains(sql, "name: SetInstancePlacement :exec"):
		d.record("SetInstancePlacement")
		if !d.skipTracking && len(args) >= 2 {
			d.mu.Lock()
			if t, ok := args[0].(pgtype.Text); ok {
				d.placedTargetID = t.String
			}
			if n, ok := args[1].(pgtype.Text); ok {
				d.placedNodeID = n.String
			}
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: SetOperationWaiting :exec"):
		d.record("SetOperationWaiting")
		if !d.skipTracking && len(args) >= 1 {
			d.mu.Lock()
			d.waitingReasons = append(d.waitingReasons, fmt.Sprint(args[0]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: NotifyModelGatewayCache :exec"):
		d.record("NotifyModelGatewayCache")
		return pgconn.NewCommandTag("SELECT 1"), nil

	case strings.Contains(sql, "name: SetInstanceDesiredState :exec"):
		d.record("SetInstanceDesiredState")
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: PGNotifyMany :exec"):
		return pgconn.NewCommandTag("SELECT 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("scheduleFakeDB unexpected Exec: %s", sql)
	}
}

func (d *scheduleFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListVisibleTargets :many"):
		d.record("ListVisibleTargets")
		return &scheduleStructSliceRows[sqlc.ExecutionTarget]{items: d.visibleTargets}, nil

	case strings.Contains(sql, "name: ListSchedulableNodes :many"):
		d.record("ListSchedulableNodes")
		return &scheduleStructSliceRows[sqlc.ListSchedulableNodesRow]{items: d.nodes}, nil

	case strings.Contains(sql, "name: ListSchedulablePoolNodes :many"):
		d.record("ListSchedulablePoolNodes")
		return &scheduleStructSliceRows[sqlc.ListSchedulablePoolNodesRow]{items: d.poolNodes}, nil

	case strings.Contains(sql, "name: ListSchedulableSandboxTargets :many"):
		d.record("ListSchedulableSandboxTargets")
		if !d.skipTracking && len(args) >= 4 {
			if targetIDs, ok := args[3].([]string); ok {
				d.mu.Lock()
				d.sandboxTargetArgs = append(d.sandboxTargetArgs, append([]string(nil), targetIDs...))
				d.mu.Unlock()
			}
		}
		if d.sandboxErr != nil {
			return nil, d.sandboxErr
		}
		return &scheduleStructSliceRows[sqlc.ListSchedulableSandboxTargetsRow]{items: d.sandboxRows}, nil

	case strings.Contains(sql, "river_job"):
		d.record("EnqueueEgressSync")
		d.egressSyncCalls.Add(1)
		now := time.Now().UTC()
		rows := [][]any{{
			int64(1), []byte(`{}`), int16(0), nil, nil, now, nil, nil,
			EgressSyncArgs{}.Kind(), int16(3), []byte(`{}`), int16(1), QueuePeriodicFast, "available", now, nil, nil, nil, false,
		}}
		return &capFanoutFakeRows{rows: rows}, nil

	default:
		return nil, fmt.Errorf("scheduleFakeDB unexpected Query: %s", sql)
	}
}

func (d *scheduleFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "server_version_num") || strings.Contains(sql, "version()"):
		return capFanoutVersionRow{}

	case strings.Contains(sql, "river_job"):
		d.record("EnqueueEgressSync")
		d.egressSyncCalls.Add(1)
		return scheduleRiverRow{kind: EgressSyncArgs{}.Kind(), queue: QueuePeriodicFast, now: time.Now().UTC()}

	case strings.Contains(sql, "name: GetInstance :one"):
		d.record("GetInstance")
		if d.getInstErr != nil {
			return structScanRow{err: d.getInstErr}
		}
		return structScanRow{val: d.inst}

	case strings.Contains(sql, "name: GetImageBuildPlatform :one"):
		d.record("GetImageBuildPlatform")
		if d.imageBuildErr != nil {
			return scheduleScalarRow[string]{err: d.imageBuildErr}
		}
		return scheduleScalarRow[string]{val: d.imageBuildPlatform}

	case strings.Contains(sql, "name: InstancePoolGrantRevoked :one"):
		d.record("InstancePoolGrantRevoked")
		if d.poolGrantRevokedErr != nil {
			return scheduleScalarRow[bool]{err: d.poolGrantRevokedErr}
		}
		return scheduleScalarRow[bool]{val: d.poolGrantRevoked}

	case strings.Contains(sql, "name: GetInstanceClassByKey :one"):
		d.record("GetInstanceClassByKey")
		if d.classErr != nil {
			return structScanRow{err: d.classErr}
		}
		return structScanRow{val: d.class}

	case strings.Contains(sql, "name: GetPlacedNodeCapacity :one"):
		d.record("GetPlacedNodeCapacity")
		if d.placedNodeErr != nil {
			return structScanRow{err: d.placedNodeErr}
		}
		return structScanRow{val: d.placedNode}

	case strings.Contains(sql, "name: LockInstance :one"):
		d.record("LockInstance")
		if d.lockInstErr != nil {
			return structScanRow{err: d.lockInstErr}
		}
		return structScanRow{val: d.inst}

	case strings.Contains(sql, "name: LockOperation :one"):
		d.record("LockOperation")
		if d.lockOpErr != nil {
			return structScanRow{err: d.lockOpErr}
		}
		return structScanRow{val: d.op}

	case strings.Contains(sql, "name: SetOperationPhase :one"):
		d.record("SetOperationPhase")
		updated := d.op
		if len(args) >= 1 {
			phase := fmt.Sprint(args[0])
			updated.Phase = phase
			if !d.skipTracking {
				d.mu.Lock()
				d.setPhases = append(d.setPhases, phase)
				d.mu.Unlock()
			}
		}
		return structScanRow{val: updated}

	case strings.Contains(sql, "name: UpdateInstanceState :one"):
		d.record("UpdateInstanceState")
		updated := d.inst
		if len(args) >= 1 {
			state := fmt.Sprint(args[0])
			updated.State = state
			if !d.skipTracking {
				d.mu.Lock()
				d.updatedStates = append(d.updatedStates, state)
				d.mu.Unlock()
			}
		}
		return structScanRow{val: updated}

	case strings.Contains(sql, "name: FinishOperation :one"):
		d.record("FinishOperation")
		updated := d.op
		if len(args) >= 3 {
			status := fmt.Sprint(args[0])
			code := fmt.Sprint(args[1])
			updated.Status = status
			updated.ErrorCode = code
			if !d.skipTracking {
				d.mu.Lock()
				d.finishedStatus = status
				d.finishedCode = code
				d.mu.Unlock()
			}
		}
		return structScanRow{val: updated}

	default:
		return structScanRow{err: fmt.Errorf("scheduleFakeDB unexpected QueryRow: %s", sql)}
	}
}

func newTestScheduleController(t testing.TB, db *scheduleFakeDB, sandboxCaps func(sandbox.Target) provider.Capabilities) *Controller {
	t.Helper()
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		t.Fatalf("river.NewClient: %v", err)
	}
	ctrl := NewController(Options{
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:               db,
		ScheduleTimeout:     5 * time.Minute,
		PollInterval:        time.Second,
		SandboxCapabilities: sandboxCaps,
	})
	ctrl.queue = &Queue{client: riverClient, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctrl.SetEgressSyncer(scheduleStubEgressSyncer{})
	return ctrl
}

func jsonResources(cpuMillis, memBytes int64) []byte {
	b, _ := json.Marshal(nodeResources{CPUMillis: cpuMillis, MemoryBytes: memBytes})
	return b
}

func readyPlacedNodeRow(nodeID, targetID, arch string, capCPU, capMem, allocCPU, allocMem, extCPU, extMem int64, now time.Time) sqlc.GetPlacedNodeCapacityRow {
	return sqlc.GetPlacedNodeCapacityRow{
		ID:                   nodeID,
		TenantID:             ids.PoolTenant,
		TargetID:             targetID,
		Arch:                 arch,
		Capacity:             jsonResources(capCPU, capMem),
		External:             jsonResources(extCPU, extMem),
		LastHeartbeatAt:      pgtype.Timestamptz{Time: now, Valid: true},
		AllocatedCpuMillis:   allocCPU,
		AllocatedMemoryBytes: allocMem,
	}
}

func populateFleetFixtures(db *scheduleFakeDB, now time.Time) {
	db.class = sqlc.InstanceClass{
		ID:                 "cls_std",
		TenantID:           "tnt_1",
		Key:                "standard",
		AllowedTargetTypes: []string{"host", "kubernetes", "sandbox"},
	}
	db.visibleTargets = []sqlc.ExecutionTarget{
		{ID: "tgt_own_0", TenantID: "tnt_1", Type: "host", MinSandboxLevel: "container"},
	}
	for i := range 5 {
		db.visibleTargets = append(db.visibleTargets, sqlc.ExecutionTarget{
			ID: fmt.Sprintf("tgt_pool_%d", i), TenantID: ids.PoolTenant, Type: "host", MinSandboxLevel: "container",
		})
	}
	db.nodes = make([]sqlc.ListSchedulableNodesRow, 15)
	for i := range 15 {
		db.nodes[i] = sqlc.ListSchedulableNodesRow{
			ID:              fmt.Sprintf("node_own_%02d", i),
			TenantID:        "tnt_1",
			TargetID:        "tgt_own_0",
			Arch:            "amd64",
			Capacity:        jsonResources(16000, 32<<30),
			External:        jsonResources(0, 0),
			LastHeartbeatAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
	}
	poolRT := domain.SandboxRuntimeFor(domain.PoolSandboxLevel(""))
	db.poolNodes = make([]sqlc.ListSchedulablePoolNodesRow, 5)
	for i := range 5 {
		db.poolNodes[i] = sqlc.ListSchedulablePoolNodesRow{
			ID:              fmt.Sprintf("node_pool_%02d", i),
			TenantID:        ids.PoolTenant,
			TargetID:        fmt.Sprintf("tgt_pool_%d", i),
			Arch:            "amd64",
			SandboxRuntimes: []string{poolRT},
			Capacity:        jsonResources(16000, 32<<30),
			External:        jsonResources(0, 0),
			LastHeartbeatAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
	}
}

func assertZeroFullScanCalls(t *testing.T, db *scheduleFakeDB) {
	t.Helper()
	for _, forbidden := range []string{
		"GetInstanceClassByKey",
		"ListVisibleTargets",
		"ListSchedulableNodes",
		"ListSchedulablePoolNodes",
	} {
		if got := db.countOf(forbidden); got != 0 {
			t.Fatalf("%s called %d times, want 0 (calls=%v)", forbidden, got, db.calls)
		}
	}
}

func TestScheduleFastPath_PlacedNodeStartAndWake(t *testing.T) {
	now := time.Now().UTC()
	for _, opType := range []string{OpStart, OpWake} {
		t.Run(opType+"/with_target_id", func(t *testing.T) {
			inst := sqlc.AgentInstance{
				ID:            "ins_1",
				TenantID:      "tnt_1",
				ProjectID:     "prj_1",
				InstanceClass: "standard",
				State:         string(domain.StateHibernated),
				DesiredState:  "running",
				TargetID:      text("tgt_pool_2"),
				NodeID:        text("node_pool_02"),
				CpuMillis:     2000,
				MemoryBytes:   4 << 30,
			}
			op := sqlc.Operation{
				ID:             "op_1",
				TenantID:       "tnt_1",
				InstanceID:     "ins_1",
				Type:           opType,
				Phase:          phaseSchedule,
				PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
			}
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.placedNode = readyPlacedNodeRow("node_pool_02", "tgt_pool_2", "amd64", 16000, 32<<30, 4000, 8<<30, 1000, 1<<30, now)

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("schedule returned error: %v", err)
			}
			if res != proceed {
				t.Fatalf("next = %+v, want proceed", res)
			}
			assertZeroFullScanCalls(t, db)

			wantOrder := []string{
				"LockTenantInstances",
				"GetInstance",
				"InstancePoolGrantRevoked",
				"LockPoolTargets",
				"GetPlacedNodeCapacity",
				"LockInstance",
				"LockOperation",
				"EnqueueEgressSync",
				"SetOperationPhase",
			}
			if !slices.Equal(db.calls, wantOrder) {
				t.Fatalf("call order = %v, want %v", db.calls, wantOrder)
			}
			if len(db.lockedPoolTargets) != 1 || !slices.Equal(db.lockedPoolTargets[0], []string{"tgt_pool_2"}) {
				t.Fatalf("lockedPoolTargets = %v, want [[tgt_pool_2]]", db.lockedPoolTargets)
			}
			if got := db.egressSyncCalls.Load(); got != 1 {
				t.Fatalf("egressSyncCalls = %d, want 1", got)
			}
			if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
				t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
			}
		})

		t.Run(opType+"/without_target_id", func(t *testing.T) {
			inst := sqlc.AgentInstance{
				ID:            "ins_1",
				TenantID:      "tnt_1",
				ProjectID:     "prj_1",
				InstanceClass: "standard",
				State:         string(domain.StateStopped),
				DesiredState:  "running",
				NodeID:        text("node_own_01"),
				CpuMillis:     2000,
				MemoryBytes:   4 << 30,
			}
			op := sqlc.Operation{
				ID:             "op_2",
				TenantID:       "tnt_1",
				InstanceID:     "ins_1",
				Type:           opType,
				Phase:          phaseSchedule,
				PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
			}
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.placedNode = readyPlacedNodeRow("node_own_01", "", "amd64", 16000, 32<<30, 0, 0, 0, 0, now)

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("schedule returned error: %v", err)
			}
			if res != proceed {
				t.Fatalf("next = %+v, want proceed", res)
			}
			assertZeroFullScanCalls(t, db)
			if got := db.countOf("LockPoolTargets"); got != 0 {
				t.Fatalf("LockPoolTargets called %d times, want 0", got)
			}
			wantOrder := []string{
				"LockTenantInstances",
				"GetInstance",
				"GetPlacedNodeCapacity",
				"LockInstance",
				"LockOperation",
				"EnqueueEgressSync",
				"SetOperationPhase",
			}
			if !slices.Equal(db.calls, wantOrder) {
				t.Fatalf("call order = %v, want %v", db.calls, wantOrder)
			}
		})
	}
}

func TestScheduleFastPath_PlacedNodeFailureAndEdgeCases(t *testing.T) {
	now := time.Now().UTC()
	baseInst := func() sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID:            "ins_1",
			TenantID:      "tnt_1",
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateHibernated),
			DesiredState:  "running",
			TargetID:      text("tgt_pool_0"),
			NodeID:        text("node_pool_00"),
			CpuMillis:     2000,
			MemoryBytes:   4 << 30,
		}
	}
	baseOp := func(opType string) sqlc.Operation {
		return sqlc.Operation{
			ID:             "op_1",
			TenantID:       "tnt_1",
			InstanceID:     "ins_1",
			Type:           opType,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
	}

	t.Run("pool_grant_revoked", func(t *testing.T) {
		for _, opType := range []string{OpStart, OpWake} {
			inst := baseInst()
			op := baseOp(opType)
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.poolGrantRevoked = true

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", opType, err)
			}
			if res != finished {
				t.Fatalf("%s: next = %+v, want finished", opType, res)
			}
			assertZeroFullScanCalls(t, db)
			if db.countOf("LockPoolTargets") != 0 || db.countOf("GetPlacedNodeCapacity") != 0 {
				t.Fatalf("%s: unexpected capacity/lock calls after revocation: %v", opType, db.calls)
			}
			if db.finishedCode != ReasonPoolGrantRevoked || db.finishedStatus != OpStatusFailed {
				t.Fatalf("%s: finished = (%q, %q), want (%q, %q)", opType, db.finishedStatus, db.finishedCode, OpStatusFailed, ReasonPoolGrantRevoked)
			}
		}
	})

	t.Run("arch_mismatch_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		inst.CustomImageBuildID = text("bld_arm64")
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.imageBuildPlatform = domain.PlatformARM64
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 32<<30, 0, 0, 0, 0, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
		if db.countOf("LockInstance") != 0 || db.countOf("SetOperationPhase") != 0 {
			t.Fatalf("should not lock or advance on arch mismatch: %v", db.calls)
		}
	})

	t.Run("insufficient_cpu_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpStart)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 4000, 32<<30, 1500, 0, 1000, 0, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("insufficient_memory_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 8<<30, 0, 4<<30, 0, 1<<30, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("node_not_ready_preserves_existing_proceed_behavior", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			hb   pgtype.Timestamptz
		}{
			{name: "stale_heartbeat", hb: pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true}},
			{name: "missing_heartbeat", hb: pgtype.Timestamptz{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inst := baseInst()
				op := baseOp(OpWake)
				db := newScheduleFakeDB(inst, op)
				populateFleetFixtures(db, now)
				db.placedNode = sqlc.GetPlacedNodeCapacityRow{
					ID:              "node_pool_00",
					TargetID:        "tgt_pool_0",
					Arch:            "amd64",
					Capacity:        jsonResources(0, 0),
					LastHeartbeatAt: tc.hb,
				}

				ctrl := newTestScheduleController(t, db, nil)
				res, err := ctrl.schedule(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if res != proceed {
					t.Fatalf("next = %+v, want proceed", res)
				}
				assertZeroFullScanCalls(t, db)
				if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
					t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
				}
			})
		}
	})

	t.Run("get_placed_node_capacity_err_no_rows_preserves_proceed_behavior", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpStart)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNodeErr = pgx.ErrNoRows

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res != proceed {
			t.Fatalf("next = %+v, want proceed", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
			t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
		}
	})

	t.Run("get_placed_node_capacity_db_error_propagates", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		boom := errors.New("connection reset")
		db.placedNodeErr = boom

		ctrl := newTestScheduleController(t, db, nil)
		_, err := ctrl.schedule(context.Background(), op, inst)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want wrapped %v", err, boom)
		}
		assertZeroFullScanCalls(t, db)
		if db.countOf("LockInstance") != 0 {
			t.Fatalf("LockInstance should not be called on DB error: %v", db.calls)
		}
	})

	t.Run("purged_instance_lock_instance_err_no_rows", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpStart)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 32<<30, 0, 0, 0, 0, now)
		db.lockInstErr = pgx.ErrNoRows

		ctrl := newTestScheduleController(t, db, nil)
		_, err := ctrl.schedule(context.Background(), op, inst)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want wrapped pgx.ErrNoRows", err)
		}
		assertZeroFullScanCalls(t, db)
		if db.countOf("LockOperation") != 0 || db.countOf("SetOperationPhase") != 0 {
			t.Fatalf("should not lock op or set phase for purged instance: %v", db.calls)
		}
	})

	t.Run("canceled_operation_returns_cancelled", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		op.CancelRequestedAt = pgtype.Timestamptz{Time: now, Valid: true}
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 32<<30, 0, 0, 0, 0, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res != finished {
			t.Fatalf("next = %+v, want finished", res)
		}
		assertZeroFullScanCalls(t, db)
		if db.countOf("SetOperationPhase") != 0 {
			t.Fatalf("SetOperationPhase should not be called for cancelled op: %v", db.calls)
		}
		if db.finishedCode != ReasonCancelled || db.finishedStatus != OpStatusFailed {
			t.Fatalf("finished = (%q, %q), want (%q, %q)", db.finishedStatus, db.finishedCode, OpStatusFailed, ReasonCancelled)
		}
	})

	t.Run("clock_advances_past_offline_grace_while_waiting_on_lock_pool_targets", func(t *testing.T) {
		origTimeNow := timeNow
		t.Cleanup(func() { timeNow = origTimeNow })

		baseTime := now
		currentNow := baseTime
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, baseTime)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 0, 0, 0, 0, 0, 0, baseTime.Add(-domain.NodeOfflineGrace+time.Second))

		var sampledAfterCapacity bool
		firstSample := true
		timeNow = func() time.Time {
			if firstSample {
				firstSample = false
				sampledAfterCapacity = db.countOf("LockPoolTargets") == 1 && db.countOf("GetPlacedNodeCapacity") == 1
			}
			return currentNow
		}
		db.onLockPoolTargets = func() {
			currentNow = baseTime.Add(5 * time.Second)
		}

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res != proceed {
			t.Fatalf("next = %+v, want proceed (node became offline while waiting on LockPoolTargets)", res)
		}
		if !sampledAfterCapacity {
			t.Fatalf("first timeNow() sample did not occur after LockPoolTargets and GetPlacedNodeCapacity (calls=%v)", db.calls)
		}
		assertZeroFullScanCalls(t, db)
		if len(db.waitingReasons) != 0 {
			t.Fatalf("waitingReasons = %v, want empty", db.waitingReasons)
		}
		if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
			t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
		}
	})

	t.Run("deleted_instance_class_still_succeeds_for_placed_start_and_wake", func(t *testing.T) {
		for _, opType := range []string{OpStart, OpWake} {
			inst := baseInst()
			op := baseOp(opType)
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.classErr = pgx.ErrNoRows
			db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 32<<30, 0, 0, 0, 0, now)

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("%s: unexpected error with deleted class: %v", opType, err)
			}
			if res != proceed {
				t.Fatalf("%s: next = %+v, want proceed", opType, res)
			}
			assertZeroFullScanCalls(t, db)
			if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
				t.Fatalf("%s: setPhases = %v, want [%s]", opType, db.setPhases, phaseEnsure)
			}
		}
	})
}

func TestScheduleFastPath_PlacedSandboxStartAndWake(t *testing.T) {
	now := time.Now().UTC()
	sandboxCapsOK := func(sandbox.Target) provider.Capabilities {
		return provider.Capabilities{Access: provider.AccessInstanceTunnel}
	}
	sandboxRow := func(targetID string, maxConc int32, running int64) sqlc.ListSchedulableSandboxTargetsRow {
		return sqlc.ListSchedulableSandboxTargetsRow{
			TargetID:       targetID,
			MaxConcurrency: maxConc,
			Healthy:        true,
			Driver:         "e2b",
			Hosting:        "cloud",
			Running:        running,
		}
	}
	baseInst := func() sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID:            "ins_sbx_1",
			TenantID:      "tnt_1",
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateHibernated),
			DesiredState:  "running",
			TargetID:      text("tgt_sbx_1"),
			CpuMillis:     1000,
			MemoryBytes:   2 << 30,
		}
	}
	baseOp := func(opType string) sqlc.Operation {
		return sqlc.Operation{
			ID:             "op_sbx_1",
			TenantID:       "tnt_1",
			InstanceID:     "ins_sbx_1",
			Type:           opType,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
	}

	for _, opType := range []string{OpStart, OpWake} {
		t.Run(opType+"/capacity_ok", func(t *testing.T) {
			inst := baseInst()
			op := baseOp(opType)
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.classErr = pgx.ErrNoRows
			db.sandboxRows = []sqlc.ListSchedulableSandboxTargetsRow{sandboxRow("tgt_sbx_1", 10, 4)}

			ctrl := newTestScheduleController(t, db, sandboxCapsOK)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("schedule returned error: %v", err)
			}
			if res != proceed {
				t.Fatalf("next = %+v, want proceed", res)
			}
			assertZeroFullScanCalls(t, db)
			if db.countOf("LockPoolTargets") != 0 || db.countOf("GetPlacedNodeCapacity") != 0 {
				t.Fatalf("unexpected LockPoolTargets/GetPlacedNodeCapacity calls for sandbox: %v", db.calls)
			}
			wantOrder := []string{
				"LockTenantInstances",
				"GetInstance",
				"InstancePoolGrantRevoked",
				"ListSchedulableSandboxTargets",
				"LockInstance",
				"LockOperation",
				"EnqueueEgressSync",
				"SetOperationPhase",
			}
			if !slices.Equal(db.calls, wantOrder) {
				t.Fatalf("call order = %v, want %v", db.calls, wantOrder)
			}
			if len(db.sandboxTargetArgs) != 1 || !slices.Equal(db.sandboxTargetArgs[0], []string{"tgt_sbx_1"}) {
				t.Fatalf("sandboxTargetArgs = %v, want [[tgt_sbx_1]]", db.sandboxTargetArgs)
			}
			if got := db.egressSyncCalls.Load(); got != 1 {
				t.Fatalf("egressSyncCalls = %d, want 1", got)
			}
			if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
				t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
			}
		})
	}

	t.Run("zero_rows_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.sandboxRows = nil

		ctrl := newTestScheduleController(t, db, sandboxCapsOK)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if db.countOf("LockPoolTargets") != 0 {
			t.Fatalf("LockPoolTargets called for sandbox: %v", db.calls)
		}
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("multiple_rows_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpStart)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.sandboxRows = []sqlc.ListSchedulableSandboxTargetsRow{
			sandboxRow("tgt_sbx_1", 10, 1),
			sandboxRow("tgt_sbx_2", 10, 1),
		}

		ctrl := newTestScheduleController(t, db, sandboxCapsOK)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("max_concurrency_hit_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.sandboxRows = []sqlc.ListSchedulableSandboxTargetsRow{sandboxRow("tgt_sbx_1", 5, 5)}

		ctrl := newTestScheduleController(t, db, sandboxCapsOK)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("empty_capabilities_access_returns_no_capacity", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpStart)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.sandboxRows = []sqlc.ListSchedulableSandboxTargetsRow{sandboxRow("tgt_sbx_1", 10, 0)}

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.wait <= 0 {
			t.Fatalf("next = %+v, want wait > 0", res)
		}
		assertZeroFullScanCalls(t, db)
		if !slices.Equal(db.waitingReasons, []string{ReasonNoCapacity}) {
			t.Fatalf("waitingReasons = %v, want [%s]", db.waitingReasons, ReasonNoCapacity)
		}
	})

	t.Run("pool_grant_revoked", func(t *testing.T) {
		inst := baseInst()
		op := baseOp(OpWake)
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.poolGrantRevoked = true

		ctrl := newTestScheduleController(t, db, sandboxCapsOK)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res != finished {
			t.Fatalf("next = %+v, want finished", res)
		}
		assertZeroFullScanCalls(t, db)
		if db.countOf("ListSchedulableSandboxTargets") != 0 || db.countOf("LockPoolTargets") != 0 {
			t.Fatalf("unexpected queries after pool grant revocation: %v", db.calls)
		}
		if db.finishedCode != ReasonPoolGrantRevoked || db.finishedStatus != OpStatusFailed {
			t.Fatalf("finished = (%q, %q), want (%q, %q)", db.finishedStatus, db.finishedCode, OpStatusFailed, ReasonPoolGrantRevoked)
		}
	})
}

func TestScheduleFallback_FullPathPreservedForCreateRetryAndUnplacedStartWake(t *testing.T) {
	now := time.Now().UTC()

	assertFullPathCalls := func(t *testing.T, db *scheduleFakeDB) {
		t.Helper()
		for _, required := range []string{
			"GetInstanceClassByKey",
			"ListVisibleTargets",
			"ListSchedulableNodes",
			"LockPoolTargets",
			"ListSchedulablePoolNodes",
		} {
			if got := db.countOf(required); got != 1 {
				t.Fatalf("%s called %d times, want 1 (calls=%v)", required, got, db.calls)
			}
		}
	}

	t.Run("unplaced_op_create", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID:            "ins_create",
			TenantID:      "tnt_1",
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StatePending),
			DesiredState:  "running",
			CpuMillis:     2000,
			MemoryBytes:   4 << 30,
		}
		op := sqlc.Operation{
			ID:             "op_create",
			TenantID:       "tnt_1",
			InstanceID:     "ins_create",
			Type:           OpCreate,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("schedule returned error: %v", err)
		}
		if res != proceed {
			t.Fatalf("next = %+v, want proceed", res)
		}
		assertFullPathCalls(t, db)
		if db.countOf("SetInstancePlacement") != 1 || db.countOf("UpdateInstanceState") != 1 {
			t.Fatalf("expected placement and state update for OpCreate: %v", db.calls)
		}
		if len(db.lockedPoolTargets) != 1 || len(db.lockedPoolTargets[0]) != 5 {
			t.Fatalf("lockedPoolTargets = %v, want 1 lock call with 5 pool targets", db.lockedPoolTargets)
		}
	})

	t.Run("unplaced_op_retry", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID:            "ins_retry",
			TenantID:      "tnt_1",
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateFailed),
			DesiredState:  "running",
			CpuMillis:     2000,
			MemoryBytes:   4 << 30,
		}
		op := sqlc.Operation{
			ID:             "op_retry",
			TenantID:       "tnt_1",
			InstanceID:     "ins_retry",
			Type:           OpRetry,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("schedule returned error: %v", err)
		}
		if res != proceed {
			t.Fatalf("next = %+v, want proceed", res)
		}
		assertFullPathCalls(t, db)
		if db.countOf("SetInstancePlacement") != 1 {
			t.Fatalf("expected SetInstancePlacement for OpRetry: %v", db.calls)
		}
	})

	t.Run("placed_op_retry", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID:            "ins_retry_placed",
			TenantID:      "tnt_1",
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateFailed),
			DesiredState:  "running",
			TargetID:      text("tgt_pool_1"),
			NodeID:        text("node_pool_01"),
			CpuMillis:     2000,
			MemoryBytes:   4 << 30,
		}
		op := sqlc.Operation{
			ID:             "op_retry_placed",
			TenantID:       "tnt_1",
			InstanceID:     "ins_retry_placed",
			Type:           OpRetry,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)

		ctrl := newTestScheduleController(t, db, nil)
		res, err := ctrl.schedule(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("schedule returned error: %v", err)
		}
		if res != proceed {
			t.Fatalf("next = %+v, want proceed", res)
		}
		assertFullPathCalls(t, db)
		if db.countOf("InstancePoolGrantRevoked") != 1 || db.countOf("SetInstancePlacement") != 1 {
			t.Fatalf("expected revocation check and placement for placed OpRetry: %v", db.calls)
		}
	})

	for _, opType := range []string{OpStart, OpWake} {
		t.Run("unplaced_"+opType+"_runs_full_path_without_placement", func(t *testing.T) {
			inst := sqlc.AgentInstance{
				ID:            "ins_unplaced",
				TenantID:      "tnt_1",
				ProjectID:     "prj_1",
				InstanceClass: "standard",
				State:         string(domain.StateStopped),
				DesiredState:  "running",
				CpuMillis:     2000,
				MemoryBytes:   4 << 30,
			}
			op := sqlc.Operation{
				ID:             "op_unplaced",
				TenantID:       "tnt_1",
				InstanceID:     "ins_unplaced",
				Type:           opType,
				Phase:          phaseSchedule,
				PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
			}
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("schedule returned error: %v", err)
			}
			if res != proceed {
				t.Fatalf("next = %+v, want proceed", res)
			}
			assertFullPathCalls(t, db)
			if db.countOf("SetInstancePlacement") != 0 || db.countOf("GetPlacedNodeCapacity") != 0 {
				t.Fatalf("unplaced %s should neither place nor call GetPlacedNodeCapacity: %v", opType, db.calls)
			}
			if !slices.Equal(db.setPhases, []string{phaseEnsure}) {
				t.Fatalf("setPhases = %v, want [%s]", db.setPhases, phaseEnsure)
			}
		})

		t.Run("unplaced_"+opType+"_deleted_class_fails", func(t *testing.T) {
			inst := sqlc.AgentInstance{
				ID:            "ins_unplaced_del",
				TenantID:      "tnt_1",
				ProjectID:     "prj_1",
				InstanceClass: "deleted",
				State:         string(domain.StateStopped),
				DesiredState:  "running",
				CpuMillis:     2000,
				MemoryBytes:   4 << 30,
			}
			op := sqlc.Operation{
				ID:             "op_unplaced_del",
				TenantID:       "tnt_1",
				InstanceID:     "ins_unplaced_del",
				Type:           opType,
				Phase:          phaseSchedule,
				PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
			}
			db := newScheduleFakeDB(inst, op)
			populateFleetFixtures(db, now)
			db.classErr = pgx.ErrNoRows

			ctrl := newTestScheduleController(t, db, nil)
			res, err := ctrl.schedule(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res != finished {
				t.Fatalf("next = %+v, want finished", res)
			}
			if db.countOf("GetInstanceClassByKey") != 1 {
				t.Fatalf("expected GetInstanceClassByKey for unplaced %s: %v", opType, db.calls)
			}
			if db.finishedCode != ReasonInstanceClassDeleted {
				t.Fatalf("finishedCode = %q, want %q", db.finishedCode, ReasonInstanceClassDeleted)
			}
		})
	}
}

func legacySchedulePlacedOpWake(ctx context.Context, ctrl *Controller, op sqlc.Operation, inst sqlc.AgentInstance) error {
	return ctrl.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, inst.TenantID); err != nil {
			return err
		}
		if curInst, gerr := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); gerr == nil {
			inst = curInst
		} else if !errors.Is(gerr, pgx.ErrNoRows) {
			return gerr
		}
		effInst, imageArch, err := EffectiveEnsureInstance(ctx, q, inst)
		if err != nil {
			return err
		}
		if inst.TargetID.Valid {
			revoked, err := q.InstancePoolGrantRevoked(ctx, sqlc.InstancePoolGrantRevokedParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if err != nil {
				return err
			}
			if revoked {
				return errPoolGrantRevoked
			}
		}
		class, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{
			TenantID: inst.TenantID, Key: inst.InstanceClass,
		})
		classDeleted := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !classDeleted {
			return err
		}
		targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID: inst.TenantID, ProjectIds: []string{inst.ProjectID}, TargetID: inst.TargetID,
		})
		if err != nil {
			return err
		}
		runtimes := map[string]string{}
		var targetIDs, poolIDs []string
		for _, t := range targets {
			if !classDeleted && !inst.NodeID.Valid && !domain.TargetTypeAllowed(class.AllowedTargetTypes, t.Type) {
				continue
			}
			if effInst.CustomImageID.Valid && t.Type != "sandbox" && !domain.TargetSupportsCustomImage(t.Type) {
				continue
			}
			level := domain.StrongerSandbox(inst.SandboxLevel, t.MinSandboxLevel)
			if t.TenantID == ids.PoolTenant {
				runtimes[t.ID] = domain.SandboxRuntimeFor(domain.PoolSandboxLevel(level))
				poolIDs = append(poolIDs, t.ID)
				continue
			}
			runtimes[t.ID] = domain.SandboxRuntimeFor(level)
			if t.Type == "sandbox" {
				continue
			}
			targetIDs = append(targetIDs, t.ID)
		}
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: targetIDs,
		})
		if err != nil {
			return err
		}
		var poolNodes []sqlc.ListSchedulablePoolNodesRow
		if len(poolIDs) > 0 {
			if err := q.LockPoolTargets(ctx, poolIDs); err != nil {
				return err
			}
			if poolNodes, err = q.ListSchedulablePoolNodes(ctx, sqlc.ListSchedulablePoolNodesParams{
				RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: poolIDs,
			}); err != nil {
				return err
			}
		}
		for _, n := range poolNodes {
			nodes = append(nodes, sqlc.ListSchedulableNodesRow(n))
		}
		now := timeNow()
		for _, n := range nodes {
			var capacity, external nodeResources
			_ = json.Unmarshal(n.Capacity, &capacity)
			_ = json.Unmarshal(n.External, &external)
			_, _ = clusterScheduleFilter(n.Arch, n.Cluster, imageArch)
			_ = domain.NodeStatus(timePtr(n.LastHeartbeatAt), now)
		}
		if inst.TargetID.Valid && !slices.Contains(poolIDs, inst.TargetID.String) {
			if err := q.LockPoolTargets(ctx, []string{inst.TargetID.String}); err != nil {
				return err
			}
		}
		placed, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			RunningStates: domain.RunningStates(), TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && domain.NodeStatus(timePtr(placed.LastHeartbeatAt), now) == domain.NodeReady {
			var capacity, external nodeResources
			_ = json.Unmarshal(placed.Capacity, &capacity)
			_ = json.Unmarshal(placed.External, &external)
			members, archOK := clusterScheduleFilter(placed.Arch, placed.Cluster, imageArch)
			if !archOK {
				return domain.ErrNoCapacity
			}
			cand := domain.NodeCandidate{
				NodeID: placed.ID, TargetID: placed.TargetID, Ready: true,
				CapacityCPU: capacity.CPUMillis, CapacityMemory: capacity.MemoryBytes,
				AllocatedCPU:    placed.AllocatedCpuMillis + external.CPUMillis,
				AllocatedMemory: placed.AllocatedMemoryBytes + external.MemoryBytes,
				Members:         members,
			}
			if !cand.Fits(inst.CpuMillis, inst.MemoryBytes) {
				return domain.ErrNoCapacity
			}
		}
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if err != nil {
			return err
		}
		if curOp.CancelRequestedAt.Valid {
			return errCancelRequested
		}
		if ctrl.egress != nil && ctrl.queue != nil {
			if err := ctrl.queue.EnqueueEgressSync(ctx, tx); err != nil {
				return err
			}
		}
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
		return err
	})
}

func BenchmarkSchedulePlacedOpWake_1msRTT(b *testing.B) {
	now := time.Now().UTC()
	inst := sqlc.AgentInstance{
		ID:            "ins_bench",
		TenantID:      "tnt_1",
		ProjectID:     "prj_1",
		InstanceClass: "standard",
		State:         string(domain.StateHibernated),
		DesiredState:  "running",
		TargetID:      text("tgt_pool_0"),
		NodeID:        text("node_pool_00"),
		CpuMillis:     2000,
		MemoryBytes:   4 << 30,
	}
	op := sqlc.Operation{
		ID:             "op_bench",
		TenantID:       "tnt_1",
		InstanceID:     "ins_bench",
		Type:           OpWake,
		Phase:          phaseSchedule,
		PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}

	makeFixture := func() (*scheduleFakeDB, *Controller) {
		db := newScheduleFakeDB(inst, op)
		populateFleetFixtures(db, now)
		db.placedNode = readyPlacedNodeRow("node_pool_00", "tgt_pool_0", "amd64", 16000, 32<<30, 2000, 4<<30, 0, 0, now)
		db.dbRTT = time.Millisecond
		db.skipTracking = true
		return db, newTestScheduleController(b, db, nil)
	}

	b.Run("Before_LegacyFullScan", func(b *testing.B) {
		db, ctrl := makeFixture()
		ctx := context.Background()
		b.ResetTimer()
		for range b.N {
			if err := legacySchedulePlacedOpWake(ctx, ctrl, op, inst); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(db.dbRTTs.Load())/float64(b.N), "db_rtts/op")
		b.ReportMetric(float64(db.totalPoolTargetsLocked.Load())/float64(b.N), "pool_targets_locked/op")
	})

	b.Run("After_FastPath", func(b *testing.B) {
		db, ctrl := makeFixture()
		ctx := context.Background()
		b.ResetTimer()
		for range b.N {
			if _, err := ctrl.schedule(ctx, op, inst); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(db.dbRTTs.Load())/float64(b.N), "db_rtts/op")
		b.ReportMetric(float64(db.totalPoolTargetsLocked.Load())/float64(b.N), "pool_targets_locked/op")
	})
}
