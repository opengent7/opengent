package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var _ capabilitySyncBatcher = (*lifecycle.Queue)(nil)

type r26bVerifTestDB struct {
	mu           sync.Mutex
	verifs       map[string]sqlc.RuntimeVerification
	order        []string
	insts        map[string]sqlc.AgentInstance
	rv           sqlc.RuntimeVersion
	hasRV        bool
	activeTx     atomic.Int64
	maxTxHoldNS  atomic.Int64
	updateCalls  atomic.Int64
	auditCalls   atomic.Int64
	failLockByID map[string]error
	skipLockByID map[string]bool
	onPhase3Lock func(id string)
}

func (d *r26bVerifTestDB) recordHold(dur time.Duration) {
	ns := dur.Nanoseconds()
	for {
		cur := d.maxTxHoldNS.Load()
		if ns <= cur || d.maxTxHoldNS.CompareAndSwap(cur, ns) {
			return
		}
	}
}

func (d *r26bVerifTestDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "INSERT INTO audit_logs") {
		d.auditCalls.Add(1)
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *r26bVerifTestDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListUnfinishedRuntimeVerifications") {
		afterID, _ := args[0].(string)
		d.mu.Lock()
		var out []sqlc.RuntimeVerification
		for _, id := range d.order {
			if afterID != "" && id <= afterID {
				continue
			}
			out = append(out, d.verifs[id])
		}
		d.mu.Unlock()
		return &structRows[sqlc.RuntimeVerification]{rows: out, idx: -1}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (d *r26bVerifTestDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "LockRuntimeVerification"):
		id, _ := args[0].(string)
		d.mu.Lock()
		if err := d.failLockByID[id]; err != nil {
			d.mu.Unlock()
			return errRow{err: err}
		}
		if d.skipLockByID[id] {
			d.mu.Unlock()
			return errRow{err: pgx.ErrNoRows}
		}
		v, ok := d.verifs[id]
		cb := d.onPhase3Lock
		d.mu.Unlock()
		if cb != nil {
			cb(id)
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(v, dest...) }}
	case strings.Contains(query, "LockInstance"):
		id, _ := args[1].(string)
		d.mu.Lock()
		inst, ok := d.insts[id]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
	case strings.Contains(query, "GetRuntimeVersionByID"):
		d.mu.Lock()
		hasRV := d.hasRV
		rv := d.rv
		d.mu.Unlock()
		if !hasRV {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(rv, dest...) }}
	case strings.Contains(query, "LockVerificationRuntime"):
		d.mu.Lock()
		row := sqlc.LockVerificationRuntimeRow{MetadataRevision: d.rv.MetadataRevision, Status: d.rv.Status}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case strings.Contains(query, "LockPlatformDefaultRuntimeRevision"):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = 1
			return nil
		}}
	case strings.Contains(query, "GetRuntimeRegistrationSettings"):
		return periodicSweeperBytesRow{raw: []byte(`{}`)}
	case strings.Contains(query, "UpdateRuntimeVerification"):
		d.updateCalls.Add(1)
		id, _ := args[0].(string)
		status, _ := args[1].(string)
		errMsg, _ := args[4].(string)
		d.mu.Lock()
		v := d.verifs[id]
		v.Status = status
		v.Error = errMsg
		d.verifs[id] = v
		if inst, ok := d.insts[v.InstanceID.String]; ok {
			inst.State = string(domain.StatePurged)
			d.insts[v.InstanceID.String] = inst
		}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(v, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type r26bVerifTestStore struct {
	db *r26bVerifTestDB
}

func (s *r26bVerifTestStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bVerifTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	s.db.activeTx.Add(1)
	start := time.Now()
	err := fn(sqlc.New(s.db))
	s.db.recordHold(time.Since(start))
	s.db.activeTx.Add(-1)
	return err
}

func (s *r26bVerifTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.db.activeTx.Add(1)
	start := time.Now()
	err := fn(sqlc.New(s.db))
	s.db.recordHold(time.Since(start))
	s.db.activeTx.Add(-1)
	return err
}

func (s *r26bVerifTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.db.activeTx.Add(1)
	start := time.Now()
	err := fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
	s.db.recordHold(time.Since(start))
	s.db.activeTx.Add(-1)
	return err
}

type r26bFuncChecker struct {
	fn func(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error)
}

func (f r26bFuncChecker) SelfCheck(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	return f.fn(ctx, inst)
}

type r26bFuncGateB struct {
	fn func(ctx context.Context, v sqlc.RuntimeVerification, rv sqlc.RuntimeVersion, inst sqlc.AgentInstance) (GateBEvidence, string, error)
}

func (f r26bFuncGateB) RunGateB(ctx context.Context, v sqlc.RuntimeVerification, rv sqlc.RuntimeVersion, inst sqlc.AgentInstance) (GateBEvidence, string, error) {
	return f.fn(ctx, v, rv, inst)
}

func r26bPassingChecks() []runtimeagent.Check {
	return []runtimeagent.Check{
		{Name: "t3", Status: "pass"},
		{Name: "codex", Status: "pass"},
		{Name: "claude", Status: "pass"},
		{Name: "home_writable", Status: "pass"},
		{Name: "runtime_running", Status: "pass"},
	}
}

func TestRuntimeVerificationThreePhaseTxHoldAndInFlightDedupe(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reportRaw, _ := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}})
	db := &r26bVerifTestDB{
		verifs: map[string]sqlc.RuntimeVerification{
			"rv_1": {
				ID:               "rv_1",
				RuntimeVersionID: "rt_1",
				Status:           "running",
				InstanceID:       text("ins_1"),
				TenantID:         "tnt_1",
				Report:           reportRaw,
				CreatedAt:        ts(now.Add(-time.Minute)),
				MetadataRevision: 1,
			},
		},
		order: []string{"rv_1"},
		insts: map[string]sqlc.AgentInstance{
			"ins_1": {
				ID:               "ins_1",
				TenantID:         "tnt_1",
				State:            string(domain.StateRunning),
				RuntimeVersionID: "rt_1",
			},
		},
		rv:    sqlc.RuntimeVersion{ID: "rt_1", Status: domain.RuntimeTesting, MetadataRevision: 1},
		hasRV: true,
	}

	probeEntered := make(chan struct{})
	releaseProbe := make(chan struct{})
	var selfCheckCalls atomic.Int64
	var gateBCalls atomic.Int64
	var activeTxDuringSelfCheck atomic.Int64
	var activeTxDuringGateB atomic.Int64

	svc := NewRuntimeVerificationService(
		&r26bVerifTestStore{db: db},
		audit.NewRecorder(clocktest.New(now)),
		nil,
		r26bFuncChecker{fn: func(_ context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
			selfCheckCalls.Add(1)
			activeTxDuringSelfCheck.Store(db.activeTx.Load())
			close(probeEntered)
			<-releaseProbe
			time.Sleep(150 * time.Millisecond)
			return r26bPassingChecks(), nil
		}},
	)
	svc.SetGateBRunner(r26bFuncGateB{fn: func(_ context.Context, _ sqlc.RuntimeVerification, _ sqlc.RuntimeVersion, _ sqlc.AgentInstance) (GateBEvidence, string, error) {
		gateBCalls.Add(1)
		activeTxDuringGateB.Store(db.activeTx.Load())
		time.Sleep(150 * time.Millisecond)
		return GateBEvidence{ExpectedSteps: 1, ConsumedSteps: 1}, domain.GateCoveragePassed, nil
	}})

	done := make(chan error, 1)
	go func() {
		done <- svc.advance(t.Context(), "rv_1", now)
	}()

	<-probeEntered
	if err := svc.advance(t.Context(), "rv_1", now); err != nil {
		t.Fatalf("concurrent duplicate advance returned error: %v", err)
	}
	close(releaseProbe)
	if err := <-done; err != nil {
		t.Fatalf("advance: %v", err)
	}

	if got := selfCheckCalls.Load(); got != 1 {
		t.Fatalf("SelfCheck calls = %d, want 1 (inFlight guard must dedupe)", got)
	}
	if got := gateBCalls.Load(); got != 1 {
		t.Fatalf("RunGateB calls = %d, want 1", got)
	}
	if got := activeTxDuringSelfCheck.Load(); got != 0 {
		t.Fatalf("active DB tx during SelfCheck = %d, want 0", got)
	}
	if got := activeTxDuringGateB.Load(); got != 0 {
		t.Fatalf("active DB tx during RunGateB = %d, want 0", got)
	}
	if maxHold := time.Duration(db.maxTxHoldNS.Load()); maxHold >= 50*time.Millisecond {
		t.Fatalf("max DB tx hold = %v during 300ms probe, want <50ms", maxHold)
	}
	if db.verifs["rv_1"].Status != "passed" {
		t.Fatalf("verification status = %q, want passed", db.verifs["rv_1"].Status)
	}
	svc.inFlightMu.Lock()
	remaining := len(svc.inFlight)
	svc.inFlightMu.Unlock()
	if remaining != 0 {
		t.Fatalf("inFlight map not cleaned up: len=%d", remaining)
	}
}

func TestRuntimeVerificationPhase3CASBoundaryMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reportRaw, _ := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}})

	cases := []struct {
		name               string
		mutateDuringProbe  func(db *r26bVerifTestDB)
		cancelDuringProbe  bool
		wantErr            error
		wantStatusAfter    string
		wantNextSweepState string
	}{
		{
			name: "verification_already_passed",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				v := db.verifs["rv_1"]
				v.Status = "passed"
				db.verifs["rv_1"] = v
			},
			wantStatusAfter: "passed",
		},
		{
			name: "verification_already_failed",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				v := db.verifs["rv_1"]
				v.Status = "failed"
				v.Error = "external failure"
				db.verifs["rv_1"] = v
			},
			wantStatusAfter: "failed",
		},
		{
			name: "verification_instance_id_swapped",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				v := db.verifs["rv_1"]
				v.InstanceID = text("ins_other")
				db.verifs["rv_1"] = v
			},
			wantStatusAfter: "running",
		},
		{
			name: "instance_failed_during_probe",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.State = string(domain.StateFailed)
				db.insts["ins_1"] = inst
			},
			wantStatusAfter:    "running",
			wantNextSweepState: "failed",
		},
		{
			name: "instance_deleted_during_probe",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				delete(db.insts, "ins_1")
			},
			wantStatusAfter:    "running",
			wantNextSweepState: "failed",
		},
		{
			name: "instance_runtime_version_changed",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.RuntimeVersionID = "rt_other"
				db.insts["ins_1"] = inst
			},
			wantStatusAfter:    "running",
			wantNextSweepState: "failed",
		},
		{
			name: "instance_pending_runtime_changed",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.PendingRuntimeVersionID = text("rt_other")
				db.insts["ins_1"] = inst
			},
			wantStatusAfter:    "running",
			wantNextSweepState: "failed",
		},
		{
			name: "runtime_metadata_revision_bumped",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				db.rv.MetadataRevision = 2
			},
			wantStatusAfter:    "running",
			wantNextSweepState: "failed",
		},
		{
			name: "instance_restarted_state_changed_at",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.StateChangedAt = ts(now.Add(5 * time.Second))
				db.insts["ins_1"] = inst
			},
			wantStatusAfter: "running",
		},
		{
			name: "instance_restarted_runtime_run_op_id_changed",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.RuntimeRunOpID = text("op_new_run_2")
				db.insts["ins_1"] = inst
			},
			wantStatusAfter: "running",
		},
		{
			name: "instance_restarted_both_state_changed_and_run_op",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				inst := db.insts["ins_1"]
				inst.StateChangedAt = ts(now.Add(10 * time.Second))
				inst.RuntimeRunOpID = text("op_new_run_3")
				db.insts["ins_1"] = inst
			},
			wantStatusAfter: "running",
		},
		{
			name: "verification_locked_by_other_worker_in_phase3",
			mutateDuringProbe: func(db *r26bVerifTestDB) {
				db.skipLockByID["rv_1"] = true
			},
			wantStatusAfter: "running",
		},
		{
			name:              "ctx_cancelled_during_probe",
			cancelDuringProbe: true,
			wantErr:           context.Canceled,
			wantStatusAfter:   "running",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			db := &r26bVerifTestDB{
				verifs: map[string]sqlc.RuntimeVerification{
					"rv_1": {
						ID:               "rv_1",
						RuntimeVersionID: "rt_1",
						Status:           "running",
						InstanceID:       text("ins_1"),
						TenantID:         "tnt_1",
						Report:           reportRaw,
						CreatedAt:        ts(now.Add(-time.Minute)),
						MetadataRevision: 1,
					},
				},
				order: []string{"rv_1"},
				insts: map[string]sqlc.AgentInstance{
					"ins_1": {
						ID:               "ins_1",
						TenantID:         "tnt_1",
						State:            string(domain.StateRunning),
						RuntimeVersionID: "rt_1",
						StateChangedAt:   ts(now.Add(-2 * time.Minute)),
						RuntimeRunOpID:   text("op_initial_run_1"),
					},
				},
				rv:           sqlc.RuntimeVersion{ID: "rt_1", Status: domain.RuntimeTesting, MetadataRevision: 1},
				hasRV:        true,
				skipLockByID: map[string]bool{},
			}

			svc := NewRuntimeVerificationService(
				&r26bVerifTestStore{db: db},
				audit.NewRecorder(clocktest.New(now)),
				nil,
				r26bFuncChecker{fn: func(_ context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
					db.mu.Lock()
					if tc.mutateDuringProbe != nil {
						tc.mutateDuringProbe(db)
					}
					db.mu.Unlock()
					if tc.cancelDuringProbe {
						cancel()
						return nil, context.Canceled
					}
					return r26bPassingChecks(), nil
				}},
			)

			err := svc.advance(ctx, "rv_1", now)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("advance err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("advance err = %v, want nil", err)
			}
			if got := db.updateCalls.Load(); got != 0 {
				t.Fatalf("UpdateRuntimeVerification calls = %d, want 0 on CAS mismatch/cancel", got)
			}
			if got := db.verifs["rv_1"].Status; got != tc.wantStatusAfter {
				t.Fatalf("status after CAS mismatch = %q, want %q", got, tc.wantStatusAfter)
			}

			if tc.wantNextSweepState != "" {
				if err := svc.advance(t.Context(), "rv_1", now); err != nil {
					t.Fatalf("follow-up advance: %v", err)
				}
				if got := db.verifs["rv_1"].Status; got != tc.wantNextSweepState {
					t.Fatalf("status after follow-up sweep = %q, want %q", got, tc.wantNextSweepState)
				}
			}
		})
	}
}

func TestRuntimeVerificationParallelSweepBoundedConcurrencyAndErrorOrder(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reportRaw, _ := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}})
	db := &r26bVerifTestDB{
		verifs:       make(map[string]sqlc.RuntimeVerification, 24),
		order:        make([]string, 24),
		insts:        make(map[string]sqlc.AgentInstance, 24),
		rv:           sqlc.RuntimeVersion{ID: "rt_1", Status: domain.RuntimeTesting, MetadataRevision: 1},
		hasRV:        true,
		failLockByID: map[string]error{"rv_03": errors.New("boom-3"), "rv_19": errors.New("boom-19")},
	}
	for i := range 24 {
		vid := fmt.Sprintf("rv_%02d", i)
		iid := fmt.Sprintf("ins_%02d", i)
		db.order[i] = vid
		db.verifs[vid] = sqlc.RuntimeVerification{
			ID:               vid,
			RuntimeVersionID: "rt_1",
			Status:           "running",
			InstanceID:       text(iid),
			TenantID:         "tnt_1",
			Report:           reportRaw,
			CreatedAt:        ts(now.Add(-time.Minute)),
			MetadataRevision: 1,
		}
		db.insts[iid] = sqlc.AgentInstance{
			ID:               iid,
			TenantID:         "tnt_1",
			State:            string(domain.StateRunning),
			RuntimeVersionID: "rt_1",
		}
	}

	var inFlight, maxInFlight atomic.Int64
	svc := NewRuntimeVerificationService(
		&r26bVerifTestStore{db: db},
		audit.NewRecorder(clocktest.New(now)),
		nil,
		r26bFuncChecker{fn: func(_ context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
			cur := inFlight.Add(1)
			for {
				m := maxInFlight.Load()
				if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			time.Sleep(10 * time.Millisecond)
			return r26bPassingChecks(), nil
		}},
	)

	err := svc.SweepVerifications(t.Context(), now)
	if err == nil || !strings.Contains(err.Error(), "boom-3") || !strings.Contains(err.Error(), "boom-19") {
		t.Fatalf("SweepVerifications err = %v, want both boom-3 and boom-19", err)
	}
	if idx3, idx19 := strings.Index(err.Error(), "boom-3"), strings.Index(err.Error(), "boom-19"); idx3 > idx19 {
		t.Fatalf("error join order not deterministic: %v", err)
	}
	if got := maxInFlight.Load(); got < 2 || got > runtimeVerificationSweepConcurrency {
		t.Fatalf("maxInFlight = %d, want in [2, %d]", got, runtimeVerificationSweepConcurrency)
	}
	if got := db.updateCalls.Load(); got != 22 {
		t.Fatalf("completed verifications = %d, want 22", got)
	}
}

type r26bSandboxCapDB struct {
	mu           sync.Mutex
	insts        []sqlc.AgentInstance
	restarting   []sqlc.CountRestartingInstancesByTargetRow
	warnedIDs    []string
	failLockIDs  map[string]error
	staleLockIDs map[string]bool
	startIDs     map[string]bool
}

func (d *r26bSandboxCapDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "MarkInstanceSessionWarned"):
		id, _ := args[2].(string)
		d.mu.Lock()
		d.warnedIDs = append(d.warnedIDs, id)
		d.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 0"), nil
	case strings.Contains(query, "ClaimCapabilityDrainHolderForRestart"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
}

func (d *r26bSandboxCapDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListSessionCappedInstances"):
		return &structRows[sqlc.AgentInstance]{rows: append([]sqlc.AgentInstance(nil), d.insts...), idx: -1}, nil
	case strings.Contains(query, "CountRestartingInstancesByTarget"):
		return &structRows[sqlc.CountRestartingInstancesByTargetRow]{rows: append([]sqlc.CountRestartingInstancesByTargetRow(nil), d.restarting...), idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected sandbox Query: %s", query)
	}
}

func (d *r26bSandboxCapDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetPlatformSettings"):
		return sandboxSessionRow{val: sqlc.PlatformSetting{
			ID:              "default",
			SandboxInstance: []byte(`{"session_restart_warning_minutes":120}`),
		}}
	case strings.Contains(query, "LockInstance"):
		id, _ := args[1].(string)
		d.mu.Lock()
		if err := d.failLockIDs[id]; err != nil {
			d.mu.Unlock()
			return errRow{err: err}
		}
		stale := d.staleLockIDs[id]
		start := d.startIDs[id]
		var found sqlc.AgentInstance
		for _, inst := range d.insts {
			if inst.ID == id {
				found = inst
				break
			}
		}
		d.mu.Unlock()
		if start {
			found.RuntimeRunOpID = text("op_1")
			return sandboxSessionRow{val: found}
		}
		if stale {
			found.StateChangedAt = ts(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
			return sandboxSessionRow{val: found}
		}
		return errRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "GetInstanceRecovery"):
		return errRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "CreateOperation"):
		opID, _ := args[0].(string)
		instID, _ := args[3].(string)
		return sandboxSessionRow{val: sqlc.Operation{ID: opID, TenantID: "tnt_1", InstanceID: instID, Type: string(lifecycle.OpRestart), Status: string(lifecycle.OpStatusPending)}}
	case strings.Contains(query, "UpdateInstanceState"):
		return sandboxSessionRow{val: sqlc.AgentInstance{ID: "ins", State: string(domain.StateRestarting)}}
	default:
		return errRow{err: fmt.Errorf("unexpected sandbox QueryRow: %s", query)}
	}
}

type r26bSandboxCapStore struct {
	db *r26bSandboxCapDB
}

func (s *r26bSandboxCapStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bSandboxCapStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bSandboxCapStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bSandboxCapStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

type r26bTestIdleDrainer struct {
	mu           sync.Mutex
	activeOnTgt  map[string]int
	peakOnTgt    map[string]int
	attemptedIDs []string
	failIDs      map[string]error
	notDrainedID map[string]bool
	delayByID    map[string]time.Duration
}

func (d *r26bTestIdleDrainer) AcquireIdleDrain(ctx context.Context, inst sqlc.AgentInstance) (lifecycle.IdleDrainResult, error) {
	return d.AcquireIdleRestartDrain(ctx, inst, "idle")
}

func (d *r26bTestIdleDrainer) AcquireIdleRestartDrain(_ context.Context, inst sqlc.AgentInstance, _ string) (lifecycle.IdleDrainResult, error) {
	d.mu.Lock()
	d.attemptedIDs = append(d.attemptedIDs, inst.ID)
	delay := d.delayByID[inst.ID]
	d.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if err := d.failIDs[inst.ID]; err != nil {
		return lifecycle.IdleDrainResult{}, err
	}
	if d.notDrainedID[inst.ID] {
		return lifecycle.IdleDrainResult{Drained: false, Reason: "busy"}, nil
	}
	d.mu.Lock()
	tgt := inst.TargetID.String
	d.activeOnTgt[tgt]++
	if d.activeOnTgt[tgt] > d.peakOnTgt[tgt] {
		d.peakOnTgt[tgt] = d.activeOnTgt[tgt]
	}
	d.mu.Unlock()
	time.Sleep(8 * time.Millisecond)
	return lifecycle.IdleDrainResult{Drained: true, Holder: "h_" + inst.ID, RunOpID: "op_1", Activity: runtimeagent.Activity{Known: true}}, nil
}

func (d *r26bTestIdleDrainer) ReleaseIdleDrain(_ context.Context, inst sqlc.AgentInstance, _, _, _ string, _ error) error {
	d.mu.Lock()
	d.activeOnTgt[inst.TargetID.String]--
	d.mu.Unlock()
	return nil
}

func TestSandboxSessionParallelSweepMaxRestartsAndSlotRelease(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var insts []sqlc.AgentInstance
	for i := range 20 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_a_%02d", i), "tnt_1", "tgt_a", now, now.Add(time.Duration(10+i)*time.Minute)))
	}
	for i := range 10 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_b_%02d", i), "tnt_1", "tgt_b", now, now.Add(time.Duration(10+i)*time.Minute)))
	}
	for i := range 6 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_full_%02d", i), "tnt_1", "tgt_full", now, now.Add(time.Duration(10+i)*time.Minute)))
	}

	db := &r26bSandboxCapDB{
		insts: insts,
		restarting: []sqlc.CountRestartingInstancesByTargetRow{
			{TargetID: "tgt_a", Restarting: 0},
			{TargetID: "tgt_b", Restarting: 1},
			{TargetID: "tgt_full", Restarting: 3},
		},
		failLockIDs:  map[string]error{"ins_a_00": errors.New("tx fail")},
		staleLockIDs: map[string]bool{"ins_a_01": true},
	}

	var inFlight, maxInFlight atomic.Int64
	var fullTargetActivityCalls atomic.Int64
	activity := &fakeActivityReader{
		fn: func(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
			if inst.TargetID.String == "tgt_full" {
				fullTargetActivityCalls.Add(1)
			}
			cur := inFlight.Add(1)
			for {
				m := maxInFlight.Load()
				if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			time.Sleep(10 * time.Millisecond)
			return runtimeagent.Activity{Known: true}, nil
		},
	}
	drainer := &r26bTestIdleDrainer{
		activeOnTgt:  map[string]int{},
		peakOnTgt:    map[string]int{},
		failIDs:      map[string]error{"ins_a_02": errors.New("drain err")},
		notDrainedID: map[string]bool{"ins_a_03": true},
	}
	svc := newTestSandboxSessionService(&r26bSandboxCapStore{db: db}, &fakeSessionDeadlines{drivers: []string{"e2b"}}, activity, SandboxSessionOptions{
		MaxRestarts: 3,
	})
	svc.SetIdleDrainer(drainer)

	if err := svc.SweepSessions(t.Context(), now); err != nil {
		t.Fatalf("SweepSessions: %v", err)
	}
	if got := fullTargetActivityCalls.Load(); got != 0 {
		t.Fatalf("tgt_full already at MaxRestarts must skip Activity(), got %d calls", got)
	}
	if got := maxInFlight.Load(); got < 2 || got > sandboxSessionSweepConcurrency {
		t.Fatalf("Activity maxInFlight = %d, want in [2, %d]", got, sandboxSessionSweepConcurrency)
	}
	if peakA := drainer.peakOnTgt["tgt_a"]; peakA > 3 {
		t.Fatalf("tgt_a concurrent restarts = %d, exceeded MaxRestarts=3", peakA)
	}
	if peakB := drainer.peakOnTgt["tgt_b"]; peakB > 2 {
		t.Fatalf("tgt_b concurrent restarts = %d, exceeded remaining budget 2 (initial=1, MaxRestarts=3)", peakB)
	}
	if len(db.warnedIDs) != len(insts) {
		t.Fatalf("warned count = %d, want %d", len(db.warnedIDs), len(insts))
	}
}

func TestSandboxSessionEarliestDeadlinePriorityAndSlotRecovery(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("earliest_deadline_wins_despite_slower_activity_check", func(t *testing.T) {
		t.Parallel()
		instEarly := makeFreshSessionInstance("ins_early", "tnt_1", "tgt_1", now, now.Add(10*time.Minute))
		instLate := makeFreshSessionInstance("ins_late", "tnt_1", "tgt_1", now, now.Add(20*time.Minute))
		db := &r26bSandboxCapDB{
			insts:    []sqlc.AgentInstance{instLate, instEarly},
			startIDs: map[string]bool{"ins_early": true, "ins_late": true},
		}
		activity := &fakeActivityReader{
			fn: func(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
				if inst.ID == "ins_early" {
					time.Sleep(25 * time.Millisecond)
				}
				return runtimeagent.Activity{Known: true}, nil
			},
		}
		drainer := &r26bTestIdleDrainer{
			activeOnTgt: map[string]int{},
			peakOnTgt:   map[string]int{},
		}
		svc := newTestSandboxSessionService(&r26bSandboxCapStore{db: db}, &fakeSessionDeadlines{drivers: []string{"e2b"}}, activity, SandboxSessionOptions{
			MaxRestarts: 1,
		})
		svc.SetIdleDrainer(drainer)
		svc.restartHook = func(ctx context.Context, inst sqlc.AgentInstance, _ domain.SessionRestartDecision, _ bool, _ domain.SandboxInstanceSettings, _ time.Time) (bool, error) {
			res, err := drainer.AcquireIdleRestartDrain(ctx, inst, "session")
			if err != nil {
				return false, err
			}
			if !res.Drained {
				return false, nil
			}
			_ = drainer.ReleaseIdleDrain(ctx, inst, res.Holder, res.RunOpID, "", nil)
			return true, nil
		}

		if err := svc.SweepSessions(t.Context(), now); err != nil {
			t.Fatalf("SweepSessions: %v", err)
		}
		want := []string{"ins_early"}
		if !slices.Equal(drainer.attemptedIDs, want) {
			t.Fatalf("attemptedIDs = %v, want %v", drainer.attemptedIDs, want)
		}
	})

	t.Run("released_slot_continues_to_next_deadline_candidate_in_order", func(t *testing.T) {
		t.Parallel()
		inst1 := makeFreshSessionInstance("ins_1", "tnt_1", "tgt_1", now, now.Add(10*time.Minute))
		inst2 := makeFreshSessionInstance("ins_2", "tnt_1", "tgt_1", now, now.Add(20*time.Minute))
		inst3 := makeFreshSessionInstance("ins_3", "tnt_1", "tgt_1", now, now.Add(30*time.Minute))
		inst4 := makeFreshSessionInstance("ins_4", "tnt_1", "tgt_1", now, now.Add(40*time.Minute))
		db := &r26bSandboxCapDB{
			insts: []sqlc.AgentInstance{inst4, inst2, inst3, inst1},
		}
		activity := &fakeActivityReader{
			fn: func(_ context.Context, _ sqlc.AgentInstance) (runtimeagent.Activity, error) {
				return runtimeagent.Activity{Known: true}, nil
			},
		}
		drainer := &r26bTestIdleDrainer{
			activeOnTgt:  map[string]int{},
			peakOnTgt:    map[string]int{},
			notDrainedID: map[string]bool{"ins_1": true},
			failIDs:      map[string]error{"ins_2": errors.New("transient drain error")},
			delayByID:    map[string]time.Duration{"ins_1": 30 * time.Millisecond},
		}
		svc := newTestSandboxSessionService(&r26bSandboxCapStore{db: db}, &fakeSessionDeadlines{drivers: []string{"e2b"}}, activity, SandboxSessionOptions{
			MaxRestarts: 1,
		})
		svc.SetIdleDrainer(drainer)
		svc.restartHook = func(ctx context.Context, inst sqlc.AgentInstance, _ domain.SessionRestartDecision, _ bool, _ domain.SandboxInstanceSettings, _ time.Time) (bool, error) {
			res, err := drainer.AcquireIdleRestartDrain(ctx, inst, "session")
			if err != nil {
				return false, err
			}
			if !res.Drained {
				return false, nil
			}
			_ = drainer.ReleaseIdleDrain(ctx, inst, res.Holder, res.RunOpID, "", nil)
			return true, nil
		}

		if err := svc.SweepSessions(t.Context(), now); err != nil {
			t.Fatalf("SweepSessions: %v", err)
		}
		want := []string{"ins_1", "ins_2", "ins_3"}
		if !slices.Equal(drainer.attemptedIDs, want) {
			t.Fatalf("attemptedIDs = %v, want %v", drainer.attemptedIDs, want)
		}
	})
}

func TestQueueRuntimeRebuildsBatchChunkingPartialConflictAndFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	rv := sqlc.RuntimeVersion{
		ID:       "rt_pub_1",
		Status:   domain.RuntimePublished,
		ImageRef: "registry.example.com/opengent/runtime@sha256:" + strings.Repeat("b", 64),
	}

	t.Run("batch_chunks_500_and_audits_only_inserted_rows", func(t *testing.T) {
		t.Parallel()
		imgs := make([]sqlc.CustomImage, 550)
		for i := range imgs {
			imgs[i] = sqlc.CustomImage{
				ID:                fmt.Sprintf("cim_%04d", i),
				TenantID:          fmt.Sprintf("tnt_%02d", i%10),
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				AutoRebuild:       true,
			}
		}

		var insertChunks []int
		var auditBatchSizes []int
		db := &r26bRebuildConflictDB{
			imgs:      imgs,
			platforms: []string{domain.PlatformAMD64, domain.PlatformARM64},
			skipEvery: 3,
			onInsert:  func(n int) { insertChunks = append(insertChunks, n) },
			onAudit:   func(n int) { auditBatchSizes = append(auditBatchSizes, n) },
		}
		var enqueueCalls atomic.Int64
		svc := &RuntimeRolloutService{
			store:        &r26bRebuildConflictStore{db: db, withTx: true},
			audit:        audit.NewRecorder(clocktest.New(now)),
			logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			buildEnabled: true,
			enqueueBuild: func(context.Context) error { enqueueCalls.Add(1); return nil },
		}

		queued, err := svc.QueueRuntimeRebuilds(t.Context(), rv)
		if err != nil {
			t.Fatalf("QueueRuntimeRebuilds: %v", err)
		}
		wantChunks := []int{500, 500, 100}
		if !slices.Equal(insertChunks, wantChunks) {
			t.Fatalf("insert chunks = %v, want %v", insertChunks, wantChunks)
		}
		totalAudited := 0
		for _, n := range auditBatchSizes {
			totalAudited += n
		}
		if queued != totalAudited || queued == 0 || queued >= 1100 {
			t.Fatalf("queued=%d totalAudited=%d, want partial conflict parity", queued, totalAudited)
		}
		if enqueueCalls.Load() != 1 {
			t.Fatalf("enqueueBuild calls = %d, want 1", enqueueCalls.Load())
		}
	})

	t.Run("fallback_when_tx_nil", func(t *testing.T) {
		t.Parallel()
		imgs := []sqlc.CustomImage{
			{ID: "cim_1", TenantID: "tnt_1", PublishedRevision: pgtype.Int4{Int32: 1, Valid: true}, AutoRebuild: true},
		}
		var auditCount atomic.Int64
		db := &r26bRebuildConflictDB{
			imgs:      imgs,
			platforms: []string{domain.PlatformAMD64},
			onAudit:   func(n int) { auditCount.Add(int64(n)) },
		}
		svc := &RuntimeRolloutService{
			store:        &r26bRebuildConflictStore{db: db, withTx: false},
			audit:        audit.NewRecorder(clocktest.New(now)),
			logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			buildEnabled: true,
		}
		queued, err := svc.QueueRuntimeRebuilds(t.Context(), rv)
		if err != nil {
			t.Fatalf("fallback QueueRuntimeRebuilds: %v", err)
		}
		if queued != 1 || auditCount.Load() != 1 {
			t.Fatalf("fallback queued=%d audited=%d, want 1/1", queued, auditCount.Load())
		}
	})
}

type r26bRebuildConflictDB struct {
	imgs      []sqlc.CustomImage
	platforms []string
	skipEvery int
	onInsert  func(chunkLen int)
	onAudit   func(batchLen int)
}

func (d *r26bRebuildConflictDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "InsertAuditLogsBatch") {
		if idsArg, ok := args[0].([]string); ok && d.onAudit != nil {
			d.onAudit(len(idsArg))
		}
	} else if strings.Contains(query, "INSERT INTO audit_logs") && d.onAudit != nil {
		d.onAudit(1)
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *r26bRebuildConflictDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListAutoRebuildImages"):
		return &structRows[sqlc.CustomImage]{rows: d.imgs, idx: -1}, nil
	case strings.Contains(query, "ListResolvableImageBuilds"):
		return &structRows[sqlc.ListResolvableImageBuildsRow]{idx: -1}, nil
	case strings.Contains(query, "FROM custom_images") && strings.Contains(query, "CROSS JOIN unnest"):
		plats, _ := args[0].([]string)
		rows := make([]r26bRebuildCandidateRow, 0, len(d.imgs)*len(plats))
		for _, img := range d.imgs {
			for _, p := range plats {
				rows = append(rows, r26bRebuildCandidateRow{
					TenantID:      img.TenantID,
					ProjectID:     img.ProjectID,
					CustomImageID: img.ID,
					Revision:      img.PublishedRevision.Int32,
					Platform:      p,
				})
			}
		}
		return &structRows[r26bRebuildCandidateRow]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "INSERT INTO custom_image_builds") && strings.Contains(query, "FROM unnest"):
		idsArg, _ := args[0].([]string)
		tenantsArg, _ := args[1].([]string)
		imgIDsArg, _ := args[3].([]string)
		revsArg, _ := args[4].([]int32)
		platsArg, _ := args[8].([]string)
		if d.onInsert != nil {
			d.onInsert(len(idsArg))
		}
		var out []r26bRebuildInsertedRow
		for i := range idsArg {
			if d.skipEvery > 0 && i%d.skipEvery == 0 {
				continue
			}
			out = append(out, r26bRebuildInsertedRow{
				ID:            idsArg[i],
				TenantID:      tenantsArg[i],
				CustomImageID: imgIDsArg[i],
				Revision:      revsArg[i],
				Platform:      platsArg[i],
			})
		}
		return &structRows[r26bRebuildInsertedRow]{rows: out, idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected rebuild conflict Query: %s", query)
	}
}

func (d *r26bRebuildConflictDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetPlatformSettings"):
		raw, _ := json.Marshal(map[string]any{"platforms": d.platforms})
		return sandboxSessionRow{val: sqlc.PlatformSetting{ID: "default", ImageBuild: raw}}
	case strings.Contains(query, "QueueImageBuild"):
		b := sqlc.CustomImageBuild{
			ID:               args[0].(string),
			TenantID:         args[1].(string),
			ProjectID:        args[2].(pgtype.Text),
			CustomImageID:    args[3].(string),
			Revision:         args[4].(int32),
			RuntimeVersionID: args[5].(string),
			BaseImageRef:     args[6].(string),
			Platform:         args[7].(string),
			Trigger:          args[8].(string),
			Status:           domain.BuildQueued,
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(b, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected rebuild conflict QueryRow: %s", query)}
	}
}

type r26bRebuildConflictStore struct {
	db     *r26bRebuildConflictDB
	withTx bool
}

func (s *r26bRebuildConflictStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bRebuildConflictStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bRebuildConflictStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bRebuildConflictStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	var tx pgx.Tx
	if s.withTx {
		tx = &r26bFakeTx{db: s.db}
	}
	return fn(sqlc.New(s.db), tx)
}

type r26bSingleOnlySyncer struct {
	tenants []string
	err     error
}

func (s *r26bSingleOnlySyncer) EnqueueCapabilitySync(_ context.Context, _ pgx.Tx, tenantID, _ string) error {
	s.tenants = append(s.tenants, tenantID)
	return s.err
}

func TestProviderPolicyBroadcastBatcherAndFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	superCtx := t3HumanCtx("usr_super", true, "", "")
	off := false

	t.Run("uses_batcher_when_supported", func(t *testing.T) {
		t.Parallel()
		db := &r26bProviderPolicyBenchDB{
			policy:    []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex"]}`),
			tenantIDs: []string{"tnt_1", "tnt_2", "tnt_3"},
		}
		syncer := &r26bBatchSyncer{}
		svc := NewProviderPolicyService(&r26bProviderPolicyBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), true, "https://gw.example.com")
		svc.SetInstanceSyncer(syncer)
		if _, err := svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
			AllowPersonalProviderLogin: &off,
		}); err != nil {
			t.Fatalf("UpdatePlatformProviderPolicy: %v", err)
		}
		if syncer.batch.Load() != 1 || syncer.single.Load() != 0 || syncer.enqueued.Load() != 3 {
			t.Fatalf("batch=%d single=%d enqueued=%d, want 1/0/3", syncer.batch.Load(), syncer.single.Load(), syncer.enqueued.Load())
		}
	})

	t.Run("falls_back_to_single_loop_for_mock_syncer", func(t *testing.T) {
		t.Parallel()
		db := &r26bProviderPolicyBenchDB{
			policy:    []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex"]}`),
			tenantIDs: []string{"tnt_1", "tnt_2"},
		}
		syncer := &r26bSingleOnlySyncer{}
		svc := NewProviderPolicyService(&r26bProviderPolicyBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), true, "https://gw.example.com")
		svc.SetInstanceSyncer(syncer)
		if _, err := svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
			AllowPersonalProviderLogin: &off,
		}); err != nil {
			t.Fatalf("UpdatePlatformProviderPolicy: %v", err)
		}
		if !slices.Equal(syncer.tenants, []string{"tnt_1", "tnt_2"}) {
			t.Fatalf("fallback tenants = %v, want [tnt_1 tnt_2]", syncer.tenants)
		}
	})
}

func TestDeleteProviderParallelRevocationAndOutageTimeoutCap(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	adminCtx := tenant.With(
		auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_admin"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
	)

	makeFixture := func(n int, upstream string) *r26bDeleteProvBenchDB {
		accounts := make([]sqlc.ListModelGatewayAccountsRow, n)
		secrets := make(map[string]sqlc.Secret, n)
		for i := range n {
			aid := fmt.Sprintf("mga_%03d", i)
			sid := fmt.Sprintf("sec_%03d", i)
			enc, err := sealSecret(box, "tnt_1", sid, `{"refresh_token":"tok"}`)
			if err != nil {
				t.Fatal(err)
			}
			accounts[i] = sqlc.ListModelGatewayAccountsRow{
				ModelGatewayAccount: sqlc.ModelGatewayAccount{
					ID:           aid,
					TenantID:     "tnt_1",
					ProviderID:   "mgp_1",
					SecretID:     text(sid),
					TokenVersion: 1,
				},
			}
			secrets[sid] = sqlc.Secret{ID: sid, TenantID: "tnt_1", ValueEnc: enc}
		}
		return &r26bDeleteProvBenchDB{
			provider: sqlc.ModelGatewayProvider{
				ID:               "mgp_1",
				TenantID:         "tnt_1",
				PluginKey:        "opengent",
				Name:             "Sub Provider",
				UpstreamProvider: upstream,
				Status:           domain.GatewayStatusActive,
			},
			accounts: accounts,
			secrets:  secrets,
		}
	}

	t.Run("parallel_bounded_concurrency_and_copilot_eviction", func(t *testing.T) {
		db := makeFixture(48, domain.UpstreamCopilot)
		tr := &r26bCopilotRevokeTransport{delay: 10 * time.Millisecond}
		svc := NewModelGatewayService(&r26bDeleteProvBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		svc.subscriptions = tr

		if _, err := svc.DeleteProvider(adminCtx, "mgp_1", false); err != nil {
			t.Fatalf("DeleteProvider: %v", err)
		}
		if tr.revokeCalls.Load() != 48 || tr.evictCalls.Load() != 48 {
			t.Fatalf("revoke=%d evict=%d, want 48/48", tr.revokeCalls.Load(), tr.evictCalls.Load())
		}
		if got := tr.maxInFlight.Load(); got < 2 || got > externalSweepConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", got, externalSweepConcurrency)
		}
	})

	t.Run("outage_timeout_cap_bounds_latency_and_still_deletes_provider", func(t *testing.T) {
		orig := providerDeleteRevokeTimeout
		providerDeleteRevokeTimeout = 80 * time.Millisecond
		t.Cleanup(func() { providerDeleteRevokeTimeout = orig })

		db := makeFixture(64, domain.UpstreamChatGPT)
		tr := &r26bCopilotRevokeTransport{hangUntilCancel: true}
		svc := NewModelGatewayService(&r26bDeleteProvBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		svc.subscriptions = tr

		start := time.Now()
		if _, err := svc.DeleteProvider(adminCtx, "mgp_1", false); err != nil {
			t.Fatalf("DeleteProvider under upstream outage must still succeed, got: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed > 500*time.Millisecond {
			t.Fatalf("DeleteProvider under outage took %v, want bounded near %v", elapsed, providerDeleteRevokeTimeout)
		}
		if tr.inFlight.Load() != 0 {
			t.Fatalf("leaked in-flight revocations after DeleteProvider returned: %d", tr.inFlight.Load())
		}
		if tr.deadlineExceeded.Load() == 0 {
			t.Fatalf("expected in-flight revocations to receive context deadline exceeded")
		}
	})
}

type r26bCopilotRevokeTransport struct {
	periodicSweeperStubSubTransport
	delay            time.Duration
	hangUntilCancel  bool
	inFlight         atomic.Int64
	maxInFlight      atomic.Int64
	revokeCalls      atomic.Int64
	evictCalls       atomic.Int64
	deadlineExceeded atomic.Int64
}

func (t *r26bCopilotRevokeTransport) RevokeSubscriptionToken(ctx context.Context, _ gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error) {
	cur := t.inFlight.Add(1)
	for {
		m := t.maxInFlight.Load()
		if cur <= m || t.maxInFlight.CompareAndSwap(m, cur) {
			break
		}
	}
	defer t.inFlight.Add(-1)
	t.revokeCalls.Add(1)
	if t.hangUntilCancel {
		<-ctx.Done()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.deadlineExceeded.Add(1)
		}
		return gateway.SubscriptionRevokeTokenResponse{}, ctx.Err()
	}
	timer := time.NewTimer(t.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return gateway.SubscriptionRevokeTokenResponse{}, ctx.Err()
	case <-timer.C:
		return gateway.SubscriptionRevokeTokenResponse{}, nil
	}
}

func (t *r26bCopilotRevokeTransport) EvictSubscriptionSession(ctx context.Context, _ gateway.SubscriptionEvictSessionRequest) error {
	t.evictCalls.Add(1)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}
