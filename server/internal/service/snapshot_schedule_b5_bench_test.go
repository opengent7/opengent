package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type snapStatsBenchRow struct {
	tenantID        string
	instanceID      string
	lastCompletedAt pgtype.Timestamptz
	scheduledCount  int64
}

type snapStatsRows struct {
	rows []snapStatsBenchRow
	idx  int
}

func (*snapStatsRows) Close()                                       {}
func (*snapStatsRows) Err() error                                   { return nil }
func (*snapStatsRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*snapStatsRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*snapStatsRows) RawValues() [][]byte                          { return nil }
func (*snapStatsRows) Conn() *pgx.Conn                              { return nil }
func (*snapStatsRows) TypeMap() *pgtype.Map                         { return nil }
func (r *snapStatsRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *snapStatsRows) Values() ([]any, error)                     { return nil, nil }
func (r *snapStatsRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.tenantID
	*dest[1].(*string) = row.instanceID
	*dest[2].(*pgtype.Timestamptz) = row.lastCompletedAt
	*dest[3].(*int64) = row.scheduledCount
	return nil
}

type snapBenchFakeTx struct {
	pgx.Tx
	st *snapBenchLatencyStore
}

func (t *snapBenchFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.st.Query(ctx, sql, args...)
}

func (t *snapBenchFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.st.QueryRow(ctx, sql, args...)
}

func (t *snapBenchFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.st.Exec(ctx, sql, args...)
}

type snapBenchLatencyStore struct {
	candidates    []sqlc.AgentInstance
	byID          map[string]sqlc.AgentInstance
	classesByTen  map[string][]sqlc.InstanceClass
	policiesByTen map[string][]sqlc.LifecyclePolicy
	statsByInst   map[string]snapStatsBenchRow
	snapIDsByInst map[string][]string
	rtt           time.Duration

	txCount    atomic.Int64
	queryCount atomic.Int64
}

func (s *snapBenchLatencyStore) sleepRTT(ctx context.Context) error {
	if s.rtt <= 0 {
		return nil
	}
	t := time.NewTimer(s.rtt)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (s *snapBenchLatencyStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *snapBenchLatencyStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *snapBenchLatencyStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.txCount.Add(1)
	if err := s.sleepRTT(ctx); err != nil {
		return err
	}
	return fn(sqlc.New(s))
}

func (s *snapBenchLatencyStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCount.Add(1)
	if err := s.sleepRTT(ctx); err != nil {
		return err
	}
	return fn(sqlc.New(s), &snapBenchFakeTx{st: s})
}

func (s *snapBenchLatencyStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.txCount.Add(1)
	return storetest.RunReadBatch(s, func(_ []storetest.CapturedQuery) error {
		return s.sleepRTT(ctx)
	}, steps...)
}

func (s *snapBenchLatencyStore) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	s.queryCount.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (s *snapBenchLatencyStore) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	s.queryCount.Add(1)
	switch {
	case strings.Contains(query, "ListScheduledSnapshotCandidates"):
		maxRows := int(args[2].(int32))
		afterID := ""
		if t, ok := args[1].(pgtype.Text); ok && t.Valid {
			afterID = t.String
		}
		return &structRows[sqlc.AgentInstance]{rows: sliceCandidatesAfter(s.candidates, afterID, maxRows), idx: -1}, nil
	case strings.Contains(query, "ListInstanceClasses"):
		return &structRows[sqlc.InstanceClass]{rows: s.classesByTen[args[0].(string)], idx: -1}, nil
	case strings.Contains(query, "ListLifecyclePolicies"):
		return &structRows[sqlc.LifecyclePolicy]{rows: s.policiesByTen[args[0].(string)], idx: -1}, nil
	case strings.Contains(query, "ListInstanceLifecyclePolicyLayersByInstanceID"):
		return &structRows[sqlc.LifecyclePolicy]{rows: s.policiesByTen[args[0].(string)], idx: -1}, nil
	case strings.Contains(query, "ListAvailableScheduledSnapshotIDs"):
		return &stringRows{rows: s.snapIDsByInst[args[1].(string)], idx: -1}, nil
	case strings.Contains(query, "FROM snapshots") && strings.Contains(query, "GROUP BY tenant_id, instance_id"):
		tids := args[0].([]string)
		iids := args[1].([]string)
		out := make([]snapStatsBenchRow, 0, len(iids))
		for i, iid := range iids {
			if row, ok := s.statsByInst[tids[i]+"/"+iid]; ok {
				out = append(out, row)
			}
		}
		return &snapStatsRows{rows: out, idx: -1}, nil
	default:
		return nil, fmt.Errorf("snapBenchLatencyStore unexpected Query: %s", query)
	}
}

func (s *snapBenchLatencyStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	s.queryCount.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		inst, ok := s.byID[args[1].(string)]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
	case strings.Contains(query, "GetLatestSnapshotCompletedAt"):
		row := s.statsByInst[args[0].(string)+"/"+args[1].(string)]
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*pgtype.Timestamptz) = row.lastCompletedAt
			return nil
		}}
	default:
		return errRow{err: fmt.Errorf("snapBenchLatencyStore unexpected QueryRow: %s", query)}
	}
}

func BenchmarkSweepSnapshots_B5NonDueFleet(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	created := pgtype.Timestamptz{Time: now.Add(-72 * time.Hour), Valid: true}
	lastSnap := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}
	lastActive := pgtype.Timestamptz{Time: now.Add(-1 * time.Hour), Valid: true}

	for _, n := range []int{500, 1000} {
		b.Run(fmt.Sprintf("N%d_1ms_RTT_enabled_nondue", n), func(b *testing.B) {
			candidates := make([]sqlc.AgentInstance, n)
			byID := make(map[string]sqlc.AgentInstance, n)
			statsByInst := make(map[string]snapStatsBenchRow, n)
			snapIDsByInst := make(map[string][]string, n)
			classesByTen := make(map[string][]sqlc.InstanceClass, 5)
			policiesByTen := make(map[string][]sqlc.LifecyclePolicy, 5)
			for t := range 5 {
				tid := fmt.Sprintf("tnt_%02d", t)
				classesByTen[tid] = []sqlc.InstanceClass{{ID: "cls_" + tid, TenantID: tid, Key: "standard"}}
				policiesByTen[tid] = []sqlc.LifecyclePolicy{{
					ID:       "lp_" + tid,
					TenantID: tid,
					Level:    string(domain.PolicyTenant),
					ScopeID:  tid,
					Settings: mustLifecycleJSON(b, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(24),
						SnapshotRetain:        int64Ptr(3),
					}),
				}}
			}
			for i := range n {
				tid := fmt.Sprintf("tnt_%02d", i%5)
				iid := fmt.Sprintf("ins_%04d", i)
				inst := sqlc.AgentInstance{
					ID:            iid,
					TenantID:      tid,
					ProjectID:     "prj_1",
					InstanceClass: "standard",
					DataClass:     domain.DataClassDurable,
					State:         string(domain.StateRunning),
					CreatedAt:     created,
					LastActiveAt:  lastActive,
				}
				candidates[i] = inst
				byID[iid] = inst
				statsByInst[tid+"/"+iid] = snapStatsBenchRow{
					tenantID:        tid,
					instanceID:      iid,
					lastCompletedAt: lastSnap,
					scheduledCount:  2,
				}
				snapIDsByInst[iid] = []string{"snp_1", "snp_2"}
			}

			st := &snapBenchLatencyStore{
				candidates:    candidates,
				byID:          byID,
				classesByTen:  classesByTen,
				policiesByTen: policiesByTen,
				statsByInst:   statsByInst,
				snapIDsByInst: snapIDsByInst,
				rtt:           time.Millisecond,
			}
			svc := NewSnapshotScheduleService(st, nil, &SnapshotService{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

			var totalTx, totalQueries int64
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				st.txCount.Store(0)
				st.queryCount.Store(0)
				if err := svc.SweepSnapshots(b.Context(), now); err != nil {
					b.Fatal(err)
				}
				totalTx += st.txCount.Load()
				totalQueries += st.queryCount.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalTx)/float64(b.N), "tx/op")
			b.ReportMetric(float64(totalQueries)/float64(b.N), "sql-queries/op")
		})
	}
}
