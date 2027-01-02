package lifecycle

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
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
