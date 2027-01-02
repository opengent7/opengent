package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type structRows[T any] struct {
	rows []T
	idx  int
}

func (*structRows[T]) Close()                                       {}
func (*structRows[T]) Err() error                                   { return nil }
func (*structRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*structRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*structRows[T]) RawValues() [][]byte                          { return nil }
func (*structRows[T]) Conn() *pgx.Conn                              { return nil }
func (*structRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (r *structRows[T]) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *structRows[T]) Values() ([]any, error)                     { return nil, nil }
func (r *structRows[T]) Scan(dest ...any) error {
	return scanStructFields(r.rows[r.idx], dest...)
}

func scanStructFields(v any, dest ...any) error {
	rv := reflect.ValueOf(v)
	if len(dest) != rv.NumField() {
		return fmt.Errorf("scan dest len %d != struct %T field count %d", len(dest), v, rv.NumField())
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer {
			return fmt.Errorf("dest[%d] is not pointer", i)
		}
		dv.Elem().Set(rv.Field(i))
	}
	return nil
}

type stringRows struct {
	rows []string
	idx  int
}

func (*stringRows) Close()                                       {}
func (*stringRows) Err() error                                   { return nil }
func (*stringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*stringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*stringRows) RawValues() [][]byte                          { return nil }
func (*stringRows) Conn() *pgx.Conn                              { return nil }
func (*stringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *stringRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *stringRows) Values() ([]any, error)                     { return nil, nil }
func (r *stringRows) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("stringRows: scan dest len %d != 1", len(dest))
	}
	ptr, ok := dest[0].(*string)
	if !ok {
		return fmt.Errorf("stringRows: dest[0] is %T, want *string", dest[0])
	}
	*ptr = r.rows[r.idx]
	return nil
}

type sweeperFleetStore struct {
	Store
	candidates         []sqlc.AgentInstance
	classesByTen       map[string][]sqlc.InstanceClass
	policiesByTen      map[string][]sqlc.LifecyclePolicy
	dbLatency          time.Duration
	sqlQueries         atomic.Int64
	getInstanceN       atomic.Int64
	lockInstanceN      atomic.Int64
	txCalls            atomic.Int64
	touchCalls         atomic.Int64
	excessCalls        atomic.Int64
	schedSnapListCalls atomic.Int64
	latestSnapCall     atomic.Int64
	removeSystemCalls  atomic.Int64

	mu                 sync.Mutex
	touched            map[string]int
	snapshotsByInst    map[string][]sqlc.Snapshot
	excessKeepByInst   map[string]int32
	livePoliciesByInst map[string][]sqlc.LifecyclePolicy
	onListSnapBatch    func(afterID string)
}

func (s *sweeperFleetStore) sleepDB(ctx context.Context) error {
	if s.dbLatency <= 0 {
		return nil
	}
	t := time.NewTimer(s.dbLatency)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (s *sweeperFleetStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *sweeperFleetStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *sweeperFleetStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if !scope.ReadOnly {
		s.txCalls.Add(1)
	}
	return fn(sqlc.New(s), nil)
}

func (s *sweeperFleetStore) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := s.sleepDB(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	s.sqlQueries.Add(1)
	if strings.Contains(query, "TouchInstanceActivity") {
		s.touchCalls.Add(1)
		if len(args) >= 3 {
			if id, ok := args[2].(string); ok {
				s.mu.Lock()
				if s.touched == nil {
					s.touched = map[string]int{}
				}
				s.touched[id]++
				s.mu.Unlock()
			}
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (s *sweeperFleetStore) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := s.sleepDB(ctx); err != nil {
		return nil, err
	}
	s.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "ListIdleCandidates"):
		maxRows := int(args[3].(int32))
		afterID := args[2].(string)
		return &structRows[sqlc.AgentInstance]{rows: sliceCandidatesAfter(s.candidates, afterID, maxRows), idx: -1}, nil
	case strings.Contains(query, "ListScheduledSnapshotCandidates"),
		strings.Contains(query, "ListReclaimCandidates"):
		maxRows := int(args[2].(int32))
		afterID := ""
		if t, ok := args[1].(pgtype.Text); ok && t.Valid {
			afterID = t.String
		}
		if strings.Contains(query, "ListScheduledSnapshotCandidates") && s.onListSnapBatch != nil {
			s.onListSnapBatch(afterID)
		}
		return &structRows[sqlc.AgentInstance]{rows: sliceCandidatesAfter(s.candidates, afterID, maxRows), idx: -1}, nil
	case strings.Contains(query, "ListExpiredArchives"):
		return &structRows[sqlc.AgentInstance]{idx: -1}, nil
	case strings.Contains(query, "ListInstanceClasses"):
		tid := args[0].(string)
		s.mu.Lock()
		rows := append([]sqlc.InstanceClass(nil), s.classesByTen[tid]...)
		s.mu.Unlock()
		return &structRows[sqlc.InstanceClass]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListLifecyclePolicies"):
		tid := args[0].(string)
		s.mu.Lock()
		rows := append([]sqlc.LifecyclePolicy(nil), s.policiesByTen[tid]...)
		s.mu.Unlock()
		return &structRows[sqlc.LifecyclePolicy]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListInstanceLifecyclePolicyLayersByInstanceID"):
		tid, instID := args[0].(string), args[1].(string)
		var (
			inst  sqlc.AgentInstance
			found bool
		)
		for _, cand := range s.candidates {
			if cand.TenantID == tid && cand.ID == instID {
				inst = cand
				found = true
				break
			}
		}
		if !found {
			return &structRows[sqlc.LifecyclePolicy]{idx: -1}, nil
		}
		s.mu.Lock()
		classes := append([]sqlc.InstanceClass(nil), s.classesByTen[tid]...)
		policies := append([]sqlc.LifecyclePolicy(nil), s.policiesByTen[tid]...)
		s.mu.Unlock()
		classID := ""
		for _, cls := range classes {
			if cls.Key == inst.InstanceClass {
				classID = cls.ID
				break
			}
		}
		var matched []sqlc.LifecyclePolicy
		for _, p := range policies {
			switch domain.PolicyLevel(p.Level) {
			case domain.PolicyTenant:
				if p.ScopeID == tid {
					matched = append(matched, p)
				}
			case domain.PolicyProject:
				if p.ScopeID == inst.ProjectID {
					matched = append(matched, p)
				}
			case domain.PolicyTarget:
				if inst.TargetID.Valid && p.ScopeID == inst.TargetID.String {
					matched = append(matched, p)
				}
			case domain.PolicyInstanceClass:
				if classID != "" && p.ScopeID == classID {
					matched = append(matched, p)
				}
			case domain.PolicyInstance:
				if p.ScopeID == inst.ID {
					matched = append(matched, p)
				}
			}
		}
		s.mu.Lock()
		if s.livePoliciesByInst == nil {
			s.livePoliciesByInst = map[string][]sqlc.LifecyclePolicy{}
		}
		s.livePoliciesByInst[instID] = append([]sqlc.LifecyclePolicy(nil), matched...)
		s.mu.Unlock()
		return &structRows[sqlc.LifecyclePolicy]{rows: matched, idx: -1}, nil
	case strings.Contains(query, "ListLifecyclePolicyLayers"):
		tid := args[0].(string)
		pid, targetID, classID, instID := args[1].(string), args[2].(string), args[3].(string), args[4].(string)
		s.mu.Lock()
		policies := append([]sqlc.LifecyclePolicy(nil), s.policiesByTen[tid]...)
		s.mu.Unlock()
		var matched []sqlc.LifecyclePolicy
		for _, p := range policies {
			switch domain.PolicyLevel(p.Level) {
			case domain.PolicyTenant:
				if p.ScopeID == tid {
					matched = append(matched, p)
				}
			case domain.PolicyProject:
				if p.ScopeID == pid {
					matched = append(matched, p)
				}
			case domain.PolicyTarget:
				if p.ScopeID == targetID {
					matched = append(matched, p)
				}
			case domain.PolicyInstanceClass:
				if p.ScopeID == classID {
					matched = append(matched, p)
				}
			case domain.PolicyInstance:
				if p.ScopeID == instID {
					matched = append(matched, p)
				}
			}
		}
		return &structRows[sqlc.LifecyclePolicy]{rows: matched, idx: -1}, nil
	case strings.Contains(query, "ListAvailableScheduledSnapshotIDs"):
		s.schedSnapListCalls.Add(1)
		instID := args[1].(string)
		s.mu.Lock()
		snaps := s.snapshotsByInst[instID]
		ids := make([]string, len(snaps))
		for i, snap := range snaps {
			ids[i] = snap.ID
		}
		s.mu.Unlock()
		return &stringRows{rows: ids, idx: -1}, nil
	case strings.Contains(query, "ListExcessScheduledSnapshots"):
		s.excessCalls.Add(1)
		instID := args[1].(string)
		keep := args[2].(int32)
		s.mu.Lock()
		if s.excessKeepByInst == nil {
			s.excessKeepByInst = map[string]int32{}
		}
		s.excessKeepByInst[instID] = keep
		snaps := s.snapshotsByInst[instID]
		var excess []sqlc.Snapshot
		if int(keep) < len(snaps) {
			excess = append([]sqlc.Snapshot(nil), snaps[keep:]...)
		}
		s.mu.Unlock()
		return &structRows[sqlc.Snapshot]{rows: excess, idx: -1}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

func (s *sweeperFleetStore) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := s.sleepDB(ctx); err != nil {
		return errRow{err: err}
	}
	s.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "GetInstanceClassByKey"):
		tid, key := args[0].(string), args[1].(string)
		for _, cls := range s.classesByTen[tid] {
			if cls.Key == key {
				return funcRow{scan: func(dest ...any) error { return scanStructFields(cls, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: GetInstance "):
		s.getInstanceN.Add(1)
		tid, id := args[0].(string), args[1].(string)
		for _, inst := range s.candidates {
			if inst.TenantID == tid && inst.ID == id {
				return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: LockInstance "):
		s.lockInstanceN.Add(1)
		tid, id := args[0].(string), args[1].(string)
		for _, inst := range s.candidates {
			if inst.TenantID == tid && inst.ID == id {
				return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "GetLatestSnapshotCompletedAt"):
		s.latestSnapCall.Add(1)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*pgtype.Timestamptz) = pgtype.Timestamptz{}
			return nil
		}}
	case strings.Contains(query, "GetSnapshotByID"):
		s.removeSystemCalls.Add(1)
		return errRow{err: pgx.ErrNoRows}
	default:
		return errRow{err: errors.New("unexpected query row: " + query)}
	}
}

func sliceCandidatesAfter(all []sqlc.AgentInstance, afterID string, limit int) []sqlc.AgentInstance {
	start := 0
	if afterID != "" {
		start = len(all)
		for i, inst := range all {
			if inst.ID > afterID {
				start = i
				break
			}
		}
	}
	if start >= len(all) {
		return nil
	}
	end := min(start+limit, len(all))
	return all[start:end]
}

type fleetActivityReader struct {
	latency     time.Duration
	stalledID   string
	stallDelay  time.Duration
	act         runtimeagent.Activity
	calls       atomic.Int64
	healthyDone atomic.Int64
}

func (f *fleetActivityReader) Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	delay := f.latency
	if f.stalledID != "" && inst.ID == f.stalledID {
		delay = f.stallDelay
	}
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return runtimeagent.Activity{}, ctx.Err()
		case <-t.C:
		}
	}
	f.calls.Add(1)
	if inst.ID != f.stalledID {
		f.healthyDone.Add(1)
	}
	return f.act, nil
}

func mustLifecycleJSON(t testing.TB, st domain.LifecycleSettings) []byte {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func int64Ptr(v int64) *int64 { return &v }

func TestSweepLifecycleCacheParityAndTenantIsolation(t *testing.T) {
	st := &sweeperFleetStore{
		classesByTen: map[string][]sqlc.InstanceClass{
			"tnt_a": {{ID: "cls_a_std", TenantID: "tnt_a", Key: "standard"}},
			"tnt_b": {{ID: "cls_b_std", TenantID: "tnt_b", Key: "standard"}},
		},
		policiesByTen: map[string][]sqlc.LifecyclePolicy{
			"tnt_a": {
				{
					ID: "lp_a_t", TenantID: "tnt_a", Level: string(domain.PolicyTenant), ScopeID: "tnt_a",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(90), SnapshotIntervalHours: int64Ptr(12)}),
				},
				{
					ID: "lp_a_p", TenantID: "tnt_a", Level: string(domain.PolicyProject), ScopeID: "prj_shared", Bounded: true,
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(45)}),
				},
				{
					ID: "lp_a_c", TenantID: "tnt_a", Level: string(domain.PolicyInstanceClass), ScopeID: "cls_a_std",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{ReclaimAfterDays: int64Ptr(14)}),
				},
			},
			"tnt_b": {
				{
					ID: "lp_b_t", TenantID: "tnt_b", Level: string(domain.PolicyTenant), ScopeID: "tnt_b",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(300), SnapshotIntervalHours: int64Ptr(0)}),
				},
				{
					ID: "lp_b_i", TenantID: "tnt_b", Level: string(domain.PolicyInstance), ScopeID: "ins_b_1",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(180)}),
				},
			},
		},
	}

	cache := newSweepLifecycleCache(st)
	insts := []sqlc.AgentInstance{
		{ID: "ins_a_1", TenantID: "tnt_a", ProjectID: "prj_shared", InstanceClass: "standard"},
		{ID: "ins_a_2", TenantID: "tnt_a", ProjectID: "prj_other", InstanceClass: "standard"},
		{ID: "ins_b_1", TenantID: "tnt_b", ProjectID: "prj_shared", InstanceClass: "standard"},
		{ID: "ins_b_2", TenantID: "tnt_b", ProjectID: "prj_shared", InstanceClass: "standard"},
	}

	q := st.Queries()
	for _, inst := range insts {
		got, err := cache.forInstance(t.Context(), inst)
		if err != nil {
			t.Fatalf("cache.forInstance(%s): %v", inst.ID, err)
		}
		want, err := instanceLifecycle(t.Context(), q, inst)
		if err != nil {
			t.Fatalf("instanceLifecycle(%s): %v", inst.ID, err)
		}
		if got.IdleTimeoutMinutes != want.IdleTimeoutMinutes ||
			got.SnapshotIntervalHours != want.SnapshotIntervalHours ||
			got.ReclaimAfterDays != want.ReclaimAfterDays {
			t.Fatalf("%s mismatch: cache=%+v want=%+v", inst.ID, got, want)
		}
	}

	polA, _ := cache.forInstance(t.Context(), insts[0])
	polB, _ := cache.forInstance(t.Context(), insts[3])
	if polA.IdleTimeoutMinutes != 45 || polA.SnapshotIntervalHours != 12 || polA.ReclaimAfterDays != 14 {
		t.Fatalf("unexpected tenant A policy: %+v", polA)
	}
	if polB.IdleTimeoutMinutes != 300 || polB.SnapshotIntervalHours != 0 || polB.ReclaimAfterDays != 30 {
		t.Fatalf("tenant B policy contaminated by tenant A: %+v", polB)
	}
}

func TestSweepIdleConcurrencyStalledInstanceAndCancel(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	old := pgtype.Timestamptz{Time: now.Add(-3 * time.Hour), Valid: true}

	buildCandidates := func(n int) []sqlc.AgentInstance {
		out := make([]sqlc.AgentInstance, n)
		for i := range n {
			out[i] = sqlc.AgentInstance{
				ID:             fmt.Sprintf("ins_%03d", i),
				TenantID:       fmt.Sprintf("tnt_%02d", i%5),
				ProjectID:      "prj_1",
				InstanceClass:  "standard",
				DataClass:      domain.DataClassDurable,
				State:          string(domain.StateRunning),
				DesiredState:   "running",
				StateChangedAt: old,
			}
		}
		return out
	}

	t.Run("1 stalled 2s instance does not stall 99 healthy instances", func(t *testing.T) {
		st := &sweeperFleetStore{candidates: buildCandidates(100)}
		act := &fleetActivityReader{
			latency:    15 * time.Millisecond,
			stalledID:  "ins_000",
			stallDelay: 2 * time.Second,
			act:        runtimeagent.Activity{Known: true, ActiveRuns: 1},
		}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.checkTimeout = 150 * time.Millisecond

		start := time.Now()
		if err := svc.SweepIdle(t.Context(), now); err != nil {
			t.Fatalf("SweepIdle: %v", err)
		}
		elapsed := time.Since(start)

		if got := act.healthyDone.Load(); got != 99 {
			t.Fatalf("expected all 99 healthy instances checked, got %d", got)
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("stalled instance slowed sweep to %v (want <600ms)", elapsed)
		}
		if q := st.sqlQueries.Load(); q > 120 {
			t.Fatalf("expected <=120 SQL queries (cached policies), got %d", q)
		}
	})

	t.Run("context cancellation exits cleanly with zero goroutine leaks", func(t *testing.T) {
		before := runtime.NumGoroutine()
		st := &sweeperFleetStore{candidates: buildCandidates(60)}
		act := &fleetActivityReader{
			latency: 5 * time.Second,
			act:     runtimeagent.Activity{Known: true, ActiveRuns: 1},
		}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		err := svc.SweepIdle(ctx, now)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context deadline exceeded, got %v", err)
		}
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if runtime.NumGoroutine() <= before+4 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after SweepIdle cancel: before=%d after=%d", before, runtime.NumGoroutine())
	})
}

func TestSweepSnapshotsPreFiltersDisabledTenants(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	created := pgtype.Timestamptz{Time: now.Add(-48 * time.Hour), Valid: true}
	candidates := make([]sqlc.AgentInstance, 500)
	for i := range candidates {
		candidates[i] = sqlc.AgentInstance{
			ID:            fmt.Sprintf("ins_%04d", i),
			TenantID:      fmt.Sprintf("tnt_%02d", i%5),
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			DataClass:     domain.DataClassDurable,
			State:         string(domain.StateHibernated),
			CreatedAt:     created,
		}
	}

	t.Run("0% snapshot schedule enabled skips GetInstance/Excess/Latest completely", func(t *testing.T) {
		st := &sweeperFleetStore{candidates: candidates}
		svc := NewSnapshotScheduleService(st, nil, &SnapshotService{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

		if err := svc.SweepSnapshots(t.Context(), now); err != nil {
			t.Fatalf("SweepSnapshots: %v", err)
		}
		if st.getInstanceN.Load() != 0 || st.schedSnapListCalls.Load() != 0 || st.excessCalls.Load() != 0 || st.latestSnapCall.Load() != 0 {
			t.Fatalf("disabled tenants must skip per-instance queries: get=%d schedList=%d excess=%d latest=%d",
				st.getInstanceN.Load(), st.schedSnapListCalls.Load(), st.excessCalls.Load(), st.latestSnapCall.Load())
		}
		if q := st.sqlQueries.Load(); q > 20 {
			t.Fatalf("expected <=20 SQL queries for 500 disabled instances, got %d", q)
		}
	})

	t.Run("enabled tenant still runs per-instance snapshot check", func(t *testing.T) {
		st := &sweeperFleetStore{
			candidates: candidates[:20],
			policiesByTen: map[string][]sqlc.LifecyclePolicy{
				"tnt_00": {{
					ID: "lp_snap", TenantID: "tnt_00", Level: string(domain.PolicyTenant), ScopeID: "tnt_00",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{SnapshotIntervalHours: int64Ptr(24)}),
				}},
			},
		}
		for i := range st.candidates {
			st.candidates[i].State = string(domain.StateFailed)
		}
		svc := NewSnapshotScheduleService(st, nil, &SnapshotService{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		if err := svc.SweepSnapshots(t.Context(), now); err != nil {
			t.Fatalf("SweepSnapshots: %v", err)
		}
		if got := st.getInstanceN.Load(); got != 4 {
			t.Fatalf("expected GetInstance only for the 4 enabled tnt_00 instances, got %d", got)
		}
		if got := st.schedSnapListCalls.Load(); got != 4 {
			t.Fatalf("expected ListAvailableScheduledSnapshotIDs for the 4 enabled instances, got %d", got)
		}
		if st.txCalls.Load() != 0 || st.lockInstanceN.Load() != 0 {
			t.Fatalf("non-due instances must skip write tx/LockInstance: tx=%d lock=%d",
				st.txCalls.Load(), st.lockInstanceN.Load())
		}
	})

	t.Run("mid-sweep SnapshotRetain raise re-reads live policy and deletes zero retained snapshots", func(t *testing.T) {
		batchCandidates := make([]sqlc.AgentInstance, scheduledSnapshotBatch+1)
		for i := range batchCandidates {
			batchCandidates[i] = sqlc.AgentInstance{
				ID:            fmt.Sprintf("ins_%04d", i),
				TenantID:      "tnt_00",
				ProjectID:     "prj_1",
				InstanceClass: "standard",
				DataClass:     domain.DataClassDurable,
				State:         string(domain.StateFailed),
				CreatedAt:     created,
			}
		}
		targetInst := batchCandidates[scheduledSnapshotBatch]
		snaps := make([]sqlc.Snapshot, 5)
		for i := range snaps {
			snaps[i] = sqlc.Snapshot{
				ID:         fmt.Sprintf("snp_%02d", i),
				TenantID:   "tnt_00",
				InstanceID: targetInst.ID,
			}
		}
		st := &sweeperFleetStore{
			candidates: batchCandidates,
			policiesByTen: map[string][]sqlc.LifecyclePolicy{
				"tnt_00": {{
					ID: "lp_snap", TenantID: "tnt_00", Level: string(domain.PolicyTenant), ScopeID: "tnt_00",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(24),
						SnapshotRetain:        int64Ptr(1),
					}),
				}},
			},
			snapshotsByInst: map[string][]sqlc.Snapshot{
				targetInst.ID: snaps,
			},
		}
		raised := false
		st.onListSnapBatch = func(afterID string) {
			if afterID != "" && !raised {
				raised = true
				st.mu.Lock()
				st.policiesByTen["tnt_00"] = []sqlc.LifecyclePolicy{{
					ID: "lp_snap", TenantID: "tnt_00", Level: string(domain.PolicyTenant), ScopeID: "tnt_00",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(24),
						SnapshotRetain:        int64Ptr(10),
					}),
				}}
				st.mu.Unlock()
			}
		}
		snapSvc := &SnapshotService{store: st}
		svc := NewSnapshotScheduleService(st, nil, snapSvc, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		if err := svc.SweepSnapshots(t.Context(), now); err != nil {
			t.Fatalf("SweepSnapshots: %v", err)
		}
		if !raised {
			t.Fatalf("expected second batch to trigger mid-sweep policy raise")
		}
		st.mu.Lock()
		liveRows := append([]sqlc.LifecyclePolicy(nil), st.livePoliciesByInst[targetInst.ID]...)
		st.mu.Unlock()
		livePol, err := mergeLifecyclePolicyRows(liveRows)
		if err != nil {
			t.Fatalf("merge live policy rows: %v", err)
		}
		if livePol.SnapshotRetain != 10 {
			t.Fatalf("expected live SnapshotRetain=10 for %s after mid-sweep raise, got %d", targetInst.ID, livePol.SnapshotRetain)
		}
		if got := st.removeSystemCalls.Load(); got != 0 {
			t.Fatalf("expected zero snapshots deleted after mid-sweep SnapshotRetain raise 1->10, got %d RemoveSystem calls", got)
		}
		if st.txCalls.Load() != 0 || st.lockInstanceN.Load() != 0 {
			t.Fatalf("non-due instance %s must skip write tx/LockInstance: tx=%d lock=%d",
				targetInst.ID, st.txCalls.Load(), st.lockInstanceN.Load())
		}
	})

	t.Run("mid-sweep schedule disable re-reads live policy and deletes zero snapshots", func(t *testing.T) {
		batchCandidates := make([]sqlc.AgentInstance, scheduledSnapshotBatch+1)
		for i := range batchCandidates {
			batchCandidates[i] = sqlc.AgentInstance{
				ID:            fmt.Sprintf("ins_%04d", i),
				TenantID:      "tnt_00",
				ProjectID:     "prj_1",
				InstanceClass: "standard",
				DataClass:     domain.DataClassDurable,
				State:         string(domain.StateFailed),
				CreatedAt:     created,
			}
		}
		targetInst := batchCandidates[scheduledSnapshotBatch]
		st := &sweeperFleetStore{
			candidates: batchCandidates,
			policiesByTen: map[string][]sqlc.LifecyclePolicy{
				"tnt_00": {{
					ID: "lp_snap", TenantID: "tnt_00", Level: string(domain.PolicyTenant), ScopeID: "tnt_00",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(24),
						SnapshotRetain:        int64Ptr(1),
					}),
				}},
			},
			snapshotsByInst: map[string][]sqlc.Snapshot{
				targetInst.ID: {
					{ID: "snp_00", TenantID: "tnt_00", InstanceID: targetInst.ID},
					{ID: "snp_01", TenantID: "tnt_00", InstanceID: targetInst.ID},
				},
			},
		}
		st.onListSnapBatch = func(afterID string) {
			if afterID != "" {
				st.mu.Lock()
				st.policiesByTen["tnt_00"] = []sqlc.LifecyclePolicy{{
					ID: "lp_snap", TenantID: "tnt_00", Level: string(domain.PolicyTenant), ScopeID: "tnt_00",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(0),
						SnapshotRetain:        int64Ptr(1),
					}),
				}}
				st.mu.Unlock()
			}
		}
		snapSvc := &SnapshotService{store: st}
		svc := NewSnapshotScheduleService(st, nil, snapSvc, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		if err := svc.SweepSnapshots(t.Context(), now); err != nil {
			t.Fatalf("SweepSnapshots: %v", err)
		}
		if got := st.removeSystemCalls.Load(); got != 0 {
			t.Fatalf("expected zero snapshots deleted after mid-sweep schedule disable, got %d RemoveSystem calls", got)
		}
		st.mu.Lock()
		liveRows := append([]sqlc.LifecyclePolicy(nil), st.livePoliciesByInst[targetInst.ID]...)
		_, queriedExcess := st.excessKeepByInst[targetInst.ID]
		st.mu.Unlock()
		livePol, err := mergeLifecyclePolicyRows(liveRows)
		if err != nil {
			t.Fatalf("merge live policy rows: %v", err)
		}
		if livePol.SnapshotIntervalHours != 0 {
			t.Fatalf("expected live SnapshotIntervalHours=0 for %s after mid-sweep disable, got %d", targetInst.ID, livePol.SnapshotIntervalHours)
		}
		if queriedExcess {
			t.Fatalf("disabled instance %s must not query ListExcessScheduledSnapshots", targetInst.ID)
		}
		if st.txCalls.Load() != 0 || st.lockInstanceN.Load() != 0 {
			t.Fatalf("disabled instance %s must skip write tx/LockInstance: tx=%d lock=%d",
				targetInst.ID, st.txCalls.Load(), st.lockInstanceN.Load())
		}
	})
}

func TestSweepReclaimSkipsNotDueWriteTransactions(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	recent := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}
	candidates := make([]sqlc.AgentInstance, 200)
	for i := range candidates {
		candidates[i] = sqlc.AgentInstance{
			ID:            fmt.Sprintf("ins_%04d", i),
			TenantID:      fmt.Sprintf("tnt_%02d", i%5),
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateHibernated),
			LastActiveAt:  recent,
			CreatedAt:     recent,
		}
	}
	st := &sweeperFleetStore{candidates: candidates}
	svc := NewReclaimService(st, nil, nil, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
	if err := svc.SweepReclaim(t.Context(), now); err != nil {
		t.Fatalf("SweepReclaim: %v", err)
	}
	if st.txCalls.Load() != 0 || st.lockInstanceN.Load() != 0 {
		t.Fatalf("not-due instances must skip LockInstance write transactions: tx=%d lock=%d",
			st.txCalls.Load(), st.lockInstanceN.Load())
	}
	if q := st.sqlQueries.Load(); q > 20 {
		t.Fatalf("expected <=20 SQL queries for 200 not-due reclaim candidates, got %d", q)
	}
}

func BenchmarkSweepIdle(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	old := pgtype.Timestamptz{Time: now.Add(-3 * time.Hour), Valid: true}
	makeCandidates := func(n int) []sqlc.AgentInstance {
		out := make([]sqlc.AgentInstance, n)
		for i := range n {
			out[i] = sqlc.AgentInstance{
				ID:             fmt.Sprintf("ins_%03d", i),
				TenantID:       fmt.Sprintf("tnt_%02d", i%5),
				ProjectID:      "prj_1",
				InstanceClass:  "standard",
				DataClass:      domain.DataClassDurable,
				State:          string(domain.StateRunning),
				DesiredState:   "running",
				StateChangedAt: old,
			}
		}
		return out
	}

	b.Run("N100-10ms-rpc/before-serial-uncached", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: makeCandidates(100), dbLatency: 200 * time.Microsecond}
		act := &fleetActivityReader{latency: 10 * time.Millisecond, act: runtimeagent.Activity{Known: true, ActiveRuns: 1}}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			for _, inst := range st.candidates {
				if err := svc.check(b.Context(), inst, now); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})

	b.Run("N100-10ms-rpc/after-concurrent-cached", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: makeCandidates(100), dbLatency: 200 * time.Microsecond}
		act := &fleetActivityReader{latency: 10 * time.Millisecond, act: runtimeagent.Activity{Known: true, ActiveRuns: 1}}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			if err := svc.SweepIdle(b.Context(), now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})
}

func BenchmarkSweepSnapshots(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	created := pgtype.Timestamptz{Time: now.Add(-48 * time.Hour), Valid: true}
	candidates := make([]sqlc.AgentInstance, 500)
	for i := range candidates {
		candidates[i] = sqlc.AgentInstance{
			ID:            fmt.Sprintf("ins_%04d", i),
			TenantID:      fmt.Sprintf("tnt_%02d", i%5),
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			DataClass:     domain.DataClassDurable,
			State:         string(domain.StateHibernated),
			CreatedAt:     created,
		}
	}

	b.Run("N500-disabled/before-serial-uncached", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: candidates, dbLatency: 200 * time.Microsecond}
		svc := NewSnapshotScheduleService(st, nil, &SnapshotService{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			for _, inst := range st.candidates {
				if err := svc.check(b.Context(), inst, now); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})

	b.Run("N500-disabled/after-cached-prefiltered", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: candidates, dbLatency: 200 * time.Microsecond}
		svc := NewSnapshotScheduleService(st, nil, &SnapshotService{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			if err := svc.SweepSnapshots(b.Context(), now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})
}

func BenchmarkSweepReclaim(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	recent := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}
	candidates := make([]sqlc.AgentInstance, 200)
	for i := range candidates {
		candidates[i] = sqlc.AgentInstance{
			ID:            fmt.Sprintf("ins_%04d", i),
			TenantID:      fmt.Sprintf("tnt_%02d", i%5),
			ProjectID:     "prj_1",
			InstanceClass: "standard",
			State:         string(domain.StateHibernated),
			LastActiveAt:  recent,
			CreatedAt:     recent,
		}
	}

	b.Run("N200-not-due/before-serial-uncached", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: candidates, dbLatency: 200 * time.Microsecond}
		svc := NewReclaimService(st, nil, nil, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			for _, inst := range st.candidates {
				if err := svc.check(b.Context(), inst, now); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})

	b.Run("N200-not-due/after-cached-prefiltered", func(b *testing.B) {
		st := &sweeperFleetStore{candidates: candidates, dbLatency: 200 * time.Microsecond}
		svc := NewReclaimService(st, nil, nil, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for b.Loop() {
			st.sqlQueries.Store(0)
			if err := svc.SweepReclaim(b.Context(), now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.sqlQueries.Load()), "sql-queries/op")
	})
}
