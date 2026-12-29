package lifecycle

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type benchScalarRow struct {
	vals []any
	err  error
}

func (r benchScalarRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return fmt.Errorf("benchScalarRow: dest len %d != vals len %d", len(dest), len(r.vals))
	}
	for i := range dest {
		if r.vals[i] == nil {
			continue
		}
		dst := reflect.ValueOf(dest[i]).Elem()
		src := reflect.ValueOf(r.vals[i])
		if src.Type().AssignableTo(dst.Type()) {
			dst.Set(src)
		} else if src.Type().ConvertibleTo(dst.Type()) {
			dst.Set(src.Convert(dst.Type()))
		} else {
			return fmt.Errorf("benchScalarRow: cannot assign %T to %T at col %d", r.vals[i], dest[i], i)
		}
	}
	return nil
}

type benchSweepFakeDB struct {
	pendingCleanups []sqlc.Snapshot
	deferredDeletes []sqlc.Snapshot
	pinnedSnapshots map[string]bool
	instancePacks   map[string][]sqlc.SnapshotPack

	stuckInstances []sqlc.AgentInstance
	stuckByKey     map[string]sqlc.AgentInstance
	activeOps      map[string]sqlc.Operation
	jobStates      map[string]OperationJobState
	failStates     map[string]sqlc.GetInstancePurgeFailureStateRow

	sqlQueries   atomic.Int64
	quiesceCalls atomic.Int64
	deleteCalls  atomic.Int64
	lockCalls    atomic.Int64
}

func (db *benchSweepFakeDB) resetCounters() {
	db.sqlQueries.Store(0)
	db.quiesceCalls.Store(0)
	db.deleteCalls.Store(0)
	db.lockCalls.Store(0)
}

func (db *benchSweepFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "MarkSnapshotObjectCleanupQuiescedBatch"):
		db.quiesceCalls.Add(1)
		ids, _ := args[1].([]string)
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", len(ids))), nil
	case strings.Contains(query, "MarkSnapshotObjectCleanupQuiesced"):
		db.quiesceCalls.Add(1)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "DeleteSnapshotsBatch"):
		db.deleteCalls.Add(1)
		ids, _ := args[1].([]string)
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", len(ids))), nil
	case strings.Contains(query, "DeleteSnapshot"):
		db.deleteCalls.Add(1)
		return pgconn.NewCommandTag("DELETE 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("benchSweepFakeDB unexpected Exec: %s", query)
	}
}

func (db *benchSweepFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "ListPendingFailedSnapshotCleanups"):
		afterID, _ := args[0].(string)
		limit := int(args[1].(int32))
		var out []sqlc.Snapshot
		for _, s := range db.pendingCleanups {
			if s.ID > afterID {
				out = append(out, s)
				if len(out) >= limit {
					break
				}
			}
		}
		return &sweepIdleStructRows[sqlc.Snapshot]{rows: out}, nil

	case strings.Contains(query, "ListUnpinnedDeferredDeleteSnapshots"):
		afterID, _ := args[0].(string)
		limit := int(args[1].(int32))
		var out []sqlc.Snapshot
		for _, s := range db.deferredDeletes {
			if s.ID > afterID && !db.pinnedSnapshots[s.ID] {
				out = append(out, s)
				if len(out) >= limit {
					break
				}
			}
		}
		return &sweepIdleStructRows[sqlc.Snapshot]{rows: out}, nil

	case strings.Contains(query, "ListDeferredDeleteSnapshots"):
		afterID, _ := args[0].(string)
		limit := int(args[1].(int32))
		var out []sqlc.Snapshot
		for _, s := range db.deferredDeletes {
			if s.ID > afterID {
				out = append(out, s)
				if len(out) >= limit {
					break
				}
			}
		}
		return &sweepIdleStructRows[sqlc.Snapshot]{rows: out}, nil

	case strings.Contains(query, "ListInstancesSnapshotPackIDs"):
		tenantID, _ := args[0].(string)
		instIDs, _ := args[1].([]string)
		var out []sqlc.ListInstancesSnapshotPackIDsRow
		for _, instID := range instIDs {
			for _, p := range db.instancePacks[tenantID+"/"+instID] {
				out = append(out, sqlc.ListInstancesSnapshotPackIDsRow{InstanceID: instID, ID: p.ID})
			}
		}
		return &sweepIdleStructRows[sqlc.ListInstancesSnapshotPackIDsRow]{rows: out}, nil

	case strings.Contains(query, "ListInstanceSnapshotPacks"):
		tenantID, _ := args[0].(string)
		instanceID, _ := args[1].(string)
		return &sweepIdleStructRows[sqlc.SnapshotPack]{rows: db.instancePacks[tenantID+"/"+instanceID]}, nil

	case strings.Contains(query, "ListTenantActiveCopyProofPinnedSnapshotIDs"):
		snapIDs, _ := args[0].([]string)
		var out []string
		for _, id := range snapIDs {
			if db.pinnedSnapshots[id] {
				out = append(out, id)
			}
		}
		rows := make([][]any, len(out))
		for i, id := range out {
			rows[i] = []any{id}
		}
		return &capFanoutFakeRows{rows: rows}, nil

	case strings.Contains(query, "LockOperationsReferencingSnapshot"):
		return &sweepIdleStructRows[sqlc.Operation]{}, nil

	case strings.Contains(query, "ListStuckDeletingInstanceCandidates"):
		afterAt, _ := args[1].(pgtype.Timestamptz)
		afterID, _ := args[2].(pgtype.Text)
		maxRows := int(args[3].(int32))
		var out []sqlc.ListStuckDeletingInstanceCandidatesRow
		for _, inst := range db.stuckInstances {
			if afterAt.Valid && afterID.Valid {
				if inst.StateChangedAt.Time.Before(afterAt.Time) {
					continue
				}
				if inst.StateChangedAt.Time.Equal(afterAt.Time) && inst.ID <= afterID.String {
					continue
				}
			}
			key := inst.TenantID + "/" + inst.ID
			row := sqlc.ListStuckDeletingInstanceCandidatesRow{
				ID:             inst.ID,
				TenantID:       inst.TenantID,
				StateChangedAt: inst.StateChangedAt,
			}
			if op, ok := db.activeOps[key]; ok {
				row.ActiveOpID = op.ID
				row.ActiveOpType = op.Type
				row.ActiveOpUpdatedAt = op.UpdatedAt
				if st, ok := db.jobStates[inst.TenantID+"/"+op.ID]; ok {
					row.JobLive = st.Live
					row.JobDeadCount = st.DeadCount
					if !st.LastFinalizedAt.IsZero() {
						row.JobLastFinalizedAt = pgtype.Timestamptz{Time: st.LastFinalizedAt, Valid: true}
					}
				}
			}
			if fs, ok := db.failStates[key]; ok {
				row.FailedCount = fs.FailedCount
				row.LastFinishedAt = fs.LastFinishedAt
			}
			out = append(out, row)
			if len(out) >= maxRows {
				break
			}
		}
		return &sweepIdleStructRows[sqlc.ListStuckDeletingInstanceCandidatesRow]{rows: out}, nil

	case strings.Contains(query, "ListStuckDeletingInstances"):
		afterAt, _ := args[0].(pgtype.Timestamptz)
		afterID, _ := args[1].(pgtype.Text)
		maxRows := int(args[2].(int32))
		var out []sqlc.AgentInstance
		for _, inst := range db.stuckInstances {
			if afterAt.Valid && afterID.Valid {
				if inst.StateChangedAt.Time.Before(afterAt.Time) {
					continue
				}
				if inst.StateChangedAt.Time.Equal(afterAt.Time) && inst.ID <= afterID.String {
					continue
				}
			}
			out = append(out, inst)
			if len(out) >= maxRows {
				break
			}
		}
		return &sweepIdleStructRows[sqlc.AgentInstance]{rows: out}, nil

	default:
		return nil, fmt.Errorf("benchSweepFakeDB unexpected Query: %s", query)
	}
}

func (db *benchSweepFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "LockInstanceAnyState"), strings.Contains(query, "LockInstance"):
		db.lockCalls.Add(1)
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		if inst, ok := db.stuckByKey[tenantID+"/"+id]; ok {
			return structScanRow{val: inst}
		}
		return structScanRow{val: sqlc.AgentInstance{ID: id, TenantID: tenantID, State: string(domain.StateDeleting)}}

	case strings.Contains(query, "HasActiveCopyProofPin"):
		snapID := args[1].(pgtype.Text).String
		return benchScalarRow{vals: []any{db.pinnedSnapshots[snapID]}}

	case strings.Contains(query, "GetActiveOperation"):
		tenantID, _ := args[0].(string)
		instanceID, _ := args[1].(string)
		op, ok := db.activeOps[tenantID+"/"+instanceID]
		if !ok {
			return benchScalarRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: op}

	case strings.Contains(query, "FROM river_job"):
		tenantID, _ := args[1].(string)
		opID, _ := args[2].(string)
		st := db.jobStates[tenantID+"/"+opID]
		var lastFin pgtype.Timestamptz
		if !st.LastFinalizedAt.IsZero() {
			lastFin = pgtype.Timestamptz{Time: st.LastFinalizedAt, Valid: true}
		}
		return benchScalarRow{vals: []any{st.Live, st.DeadCount, lastFin}}

	case strings.Contains(query, "GetInstancePurgeFailureState"):
		tenantID, _ := args[0].(string)
		instanceID, _ := args[1].(string)
		fs := db.failStates[tenantID+"/"+instanceID]
		return benchScalarRow{vals: []any{fs.FailedCount, fs.LastFinishedAt}}

	default:
		return benchScalarRow{err: fmt.Errorf("benchSweepFakeDB unexpected QueryRow: %s", query)}
	}
}

type benchSweepTx struct {
	pgx.Tx
	db     *benchSweepFakeDB
	onCall func()
}

func (t *benchSweepTx) Conn() *pgx.Conn { return nil }
func (t *benchSweepTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.onCall()
	return t.db.Exec(ctx, sql, args...)
}

func (t *benchSweepTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.onCall()
	return t.db.Query(ctx, sql, args...)
}

func (t *benchSweepTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.onCall()
	return t.db.QueryRow(ctx, sql, args...)
}

type benchSweepDBTX struct {
	db     *benchSweepFakeDB
	onCall func()
}

func (c *benchSweepDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *benchSweepDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *benchSweepDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type benchSweepReplayDBTX struct {
	db       *benchSweepFakeDB
	captured []sweepIdleCapturedQuery
	used     int
}

func (r *benchSweepReplayDBTX) next(sql string, _ []any) (sweepIdleCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return sweepIdleCapturedQuery{}, fmt.Errorf("replay exhausted at %d: %s", r.used, sql)
	}
	got := r.captured[r.used]
	r.used++
	return got, nil
}

func (r *benchSweepReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *benchSweepReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *benchSweepReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.next(sql, args)
	if err != nil {
		return benchScalarRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type benchSweepStore struct {
	db       *benchSweepFakeDB
	rttDelay time.Duration

	withScopeCalls atomic.Int64
	writeTxCalls   atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *benchSweepStore) resetCounters() {
	s.withScopeCalls.Store(0)
	s.writeTxCalls.Store(0)
	s.batchCalls.Store(0)
	s.rtts.Store(0)
	s.db.resetCounters()
}

func (s *benchSweepStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *benchSweepStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	s.addRTT(1)
	err := fn(sqlc.New(&benchSweepDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *benchSweepStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	s.addRTT(2)
	tx := &benchSweepTx{db: s.db, onCall: func() { s.addRTT(1) }}
	err := fn(sqlc.New(&benchSweepDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), tx)
	s.addRTT(1)
	return err
}

func (s *benchSweepStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	s.batchCalls.Add(1)
	capDB := &sweepIdleCaptureDBTX{}
	capQ := sqlc.New(capDB)
	for _, step := range steps {
		err := step(capQ)
		if err != nil && !strings.Contains(err.Error(), "query queued into read batch") {
			return err
		}
	}
	if len(capDB.queries) == 0 {
		return nil
	}
	s.addRTT(1)
	repDB := &benchSweepReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	return nil
}

func BenchmarkCompleteSnapshotV2PackRefs(b *testing.B) {
	const (
		tenantID   = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID  = "prj_snap_ref_bench"
		instanceID = "ins_snap_ref_bench"
		ownerID    = "usr_snap_ref_bench"
		snapshotID = "snp_ref_bench"
		indexBytes = int64(4096)
	)
	inst := sqlc.AgentInstance{ID: instanceID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID}
	snap := sqlc.Snapshot{
		ID: snapshotID, TenantID: tenantID, ProjectID: projectID, InstanceID: instanceID, OwnerID: ownerID, Status: "uploading",
	}
	ctx := context.Background()

	cases := []struct {
		name     string
		packs    int
		sqlDelay time.Duration
	}{
		{name: "N100_0ms", packs: 100, sqlDelay: 0},
		{name: "N1000_0ms", packs: 1000, sqlDelay: 0},
		{name: "N4000_0ms", packs: 4000, sqlDelay: 0},
		{name: "N100_1ms", packs: 100, sqlDelay: time.Millisecond},
		{name: "N1000_1ms", packs: 1000, sqlDelay: time.Millisecond},
		{name: "N4000_1ms", packs: 4000, sqlDelay: time.Millisecond},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			newPacks, refs, _ := makeNewPacksFixture(snapshotID, tc.packs)
			st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
			db := &completeV2FakeDB{snap: snap, sqlDelay: tc.sqlDelay}
			q := sqlc.New(db)

			var totalQueries, refQueries int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				db.resetCounters()
				if err := completeSnapshotV2(ctx, q, inst, snap, st); err != nil {
					b.Fatal(err)
				}
				totalQueries += int64(db.totalQueries)
				if db.packRefBatchCalls > 0 {
					refQueries += int64(db.packRefBatchCalls)
				} else {
					refQueries += int64(len(db.packRefCalls))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(refQueries)/float64(b.N), "ref_sql_queries/op")
			b.ReportMetric(float64(totalQueries)/float64(b.N), "total_sql_queries/op")
		})
	}
}

func BenchmarkSweepFailedSnapshotCleanups(b *testing.B) {
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	b.Cleanup(func() { timeNow = origNow })
	ctx := context.Background()

	buildPinnedDeferred := func(n int) *benchSweepFakeDB {
		deferred := make([]sqlc.Snapshot, n)
		pinned := make(map[string]bool, n)
		quiescedAt := pgtype.Timestamptz{Time: fixedNow.Add(-10 * time.Minute), Valid: true}
		for i := range n {
			id := fmt.Sprintf("snp_def_%05d", i)
			deferred[i] = sqlc.Snapshot{
				ID:                   id,
				TenantID:             "tnt_bench",
				InstanceID:           fmt.Sprintf("ins_%04d", i%50),
				Status:               "failed",
				DeleteAfterCleanup:   true,
				ObjectCleanupPending: false,
				UploadQuiescedAt:     quiescedAt,
			}
			pinned[id] = true
		}
		return &benchSweepFakeDB{deferredDeletes: deferred, pinnedSnapshots: pinned}
	}

	buildQuiescedPending := func(n int) *benchSweepFakeDB {
		pending := make([]sqlc.Snapshot, n)
		updated := pgtype.Timestamptz{Time: fixedNow.Add(-4 * time.Hour), Valid: true}
		for i := range n {
			pending[i] = sqlc.Snapshot{
				ID:                   fmt.Sprintf("snp_q_%05d", i),
				TenantID:             "tnt_bench",
				InstanceID:           fmt.Sprintf("ins_%04d", i%50),
				Status:               "failed",
				PresignState:         "never_presigned",
				ObjectCleanupPending: true,
				UpdatedAt:            updated,
			}
		}
		return &benchSweepFakeDB{pendingCleanups: pending}
	}

	cases := []struct {
		name     string
		mode     string
		n        int
		rttDelay time.Duration
	}{
		{name: "PinnedDeferred_N500_0ms", mode: "pinned", n: 500, rttDelay: 0},
		{name: "PinnedDeferred_N5000_0ms", mode: "pinned", n: 5000, rttDelay: 0},
		{name: "PinnedDeferred_N500_1ms", mode: "pinned", n: 500, rttDelay: time.Millisecond},
		{name: "QuiescedPending_N500_0ms", mode: "quiesced", n: 500, rttDelay: 0},
		{name: "QuiescedPending_N5000_0ms", mode: "quiesced", n: 5000, rttDelay: 0},
		{name: "QuiescedPending_N500_1ms", mode: "quiesced", n: 500, rttDelay: time.Millisecond},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var db *benchSweepFakeDB
			if tc.mode == "pinned" {
				db = buildPinnedDeferred(tc.n)
			} else {
				db = buildQuiescedPending(tc.n)
			}
			st := &benchSweepStore{db: db, rttDelay: tc.rttDelay}
			ctrl := NewController(Options{
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Store:  st,
			})
			var writeTxs, sqlQueries, rtts int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				st.resetCounters()
				if err := ctrl.SweepFailedSnapshotCleanups(ctx); err != nil {
					b.Fatal(err)
				}
				writeTxs += st.writeTxCalls.Load()
				sqlQueries += db.sqlQueries.Load()
				rtts += st.rtts.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(writeTxs)/float64(b.N), "write_txs/op")
			b.ReportMetric(float64(sqlQueries)/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "rtts/op")
		})
	}
}

func BenchmarkSweepStuckDeleting(b *testing.B) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	buildStuckDeleting := func(n int) *benchSweepFakeDB {
		insts := make([]sqlc.AgentInstance, n)
		stuckByKey := make(map[string]sqlc.AgentInstance, n)
		activeOps := make(map[string]sqlc.Operation, n/2)
		jobStates := make(map[string]OperationJobState, n/2)
		failStates := make(map[string]sqlc.GetInstancePurgeFailureStateRow, n/2)
		baseTime := now.Add(-2 * time.Hour)
		for i := range n {
			id := fmt.Sprintf("ins_del_%05d", i)
			tenantID := "tnt_bench"
			key := tenantID + "/" + id
			insts[i] = sqlc.AgentInstance{
				ID:             id,
				TenantID:       tenantID,
				State:          string(domain.StateDeleting),
				StateChangedAt: pgtype.Timestamptz{Time: baseTime.Add(time.Duration(i) * time.Millisecond), Valid: true},
			}
			stuckByKey[key] = insts[i]
			if i%2 == 0 {
				opID := fmt.Sprintf("op_purge_%05d", i)
				activeOps[key] = sqlc.Operation{
					ID:         opID,
					TenantID:   tenantID,
					InstanceID: id,
					Type:       OpPurge,
					Status:     OpStatusRunning,
					UpdatedAt:  pgtype.Timestamptz{Time: now.Add(-5 * time.Second), Valid: true},
				}
				jobStates[tenantID+"/"+opID] = OperationJobState{Live: true}
			} else {
				failStates[key] = sqlc.GetInstancePurgeFailureStateRow{
					FailedCount:    3,
					LastFinishedAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Second), Valid: true},
				}
			}
		}
		return &benchSweepFakeDB{
			stuckInstances: insts,
			stuckByKey:     stuckByKey,
			activeOps:      activeOps,
			jobStates:      jobStates,
			failStates:     failStates,
		}
	}

	cases := []struct {
		name     string
		n        int
		rttDelay time.Duration
	}{
		{name: "NonEligible_N500_0ms", n: 500, rttDelay: 0},
		{name: "NonEligible_N5000_0ms", n: 5000, rttDelay: 0},
		{name: "NonEligible_N500_1ms", n: 500, rttDelay: time.Millisecond},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := buildStuckDeleting(tc.n)
			st := &benchSweepStore{db: db, rttDelay: tc.rttDelay}
			ctrl := newSweepIdleTestController(b, st)
			var writeTxs, sqlQueries, rtts int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				st.resetCounters()
				ctrl.stuckAfterStateChangedAt = pgtype.Timestamptz{}
				ctrl.stuckAfterID = pgtype.Text{}
				if err := ctrl.sweepStuckDeleting(ctx, now); err != nil {
					b.Fatal(err)
				}
				writeTxs += st.writeTxCalls.Load()
				sqlQueries += db.sqlQueries.Load()
				rtts += st.rtts.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(writeTxs)/float64(b.N), "write_txs/op")
			b.ReportMetric(float64(sqlQueries)/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "rtts/op")
		})
	}
}

func BenchmarkEnqueuePendingDrainHolders(b *testing.B) {
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	b.Cleanup(func() { timeNow = origNow })
	ctx := context.Background()

	cases := []struct {
		name     string
		n        int
		rttDelay time.Duration
	}{
		{name: "N100_0ms", n: 100, rttDelay: 0},
		{name: "N1000_0ms", n: 1000, rttDelay: 0},
		{name: "N100_1ms", n: 100, rttDelay: time.Millisecond},
		{name: "N1000_1ms", n: 1000, rttDelay: time.Millisecond},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			holders := make([]sqlc.CapabilityDrainHolder, tc.n)
			for i := range tc.n {
				holders[i] = sqlc.CapabilityDrainHolder{
					TenantID:    "tnt_bench",
					InstanceID:  fmt.Sprintf("ins_%04d", i),
					RunOpID:     fmt.Sprintf("op_run_%04d", i),
					Holder:      fmt.Sprintf("idle:op_%04d", i),
					RestartOpID: fmt.Sprintf("op_rst_%04d", i),
				}
			}
			db := &sweepIdleFakeDB{
				probeHolders: holders,
				txHolders:    holders,
				skipHistory:  true,
			}
			st := &sweepIdleBatchStore{
				sweepIdleBaseStore: sweepIdleBaseStore{
					db:          db,
					rttDelay:    tc.rttDelay,
					skipHistory: true,
				},
			}
			ctrl := newSweepIdleTestController(b, st)

			var riverCalls, rtts int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				db.riverCalls.Store(0)
				st.rtts.Store(0)
				if err := ctrl.enqueuePendingDrainHolders(ctx); err != nil {
					b.Fatal(err)
				}
				riverCalls += db.riverCalls.Load()
				rtts += st.rtts.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(riverCalls)/float64(b.N), "river_enqueues/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "rtts/op")
		})
	}
}
