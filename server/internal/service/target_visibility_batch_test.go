package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type targetVisFakeDB struct {
	mu sync.Mutex

	targets        map[string]sqlc.ExecutionTarget
	validProjects  map[string]bool
	assignments    map[string][]string
	assignErr      error
	auditErr       error
	auditActions   []string
	assignBatchLen []int

	rttDelay    time.Duration
	skipHistory bool

	sqlExecs    atomic.Int64
	assignCalls atomic.Int64
}

func (db *targetVisFakeDB) recordRTT() {
	db.sqlExecs.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
}

func (db *targetVisFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: SetTargetVisibility :exec"):
		targetID := args[1].(string)
		vis := args[2].(string)
		db.mu.Lock()
		if t, ok := db.targets[targetID]; ok {
			t.Visibility = vis
			db.targets[targetID] = t
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: DeleteTargetAssignments :exec"):
		targetID := args[1].(string)
		db.mu.Lock()
		db.assignments[targetID] = nil
		db.mu.Unlock()
		return pgconn.NewCommandTag("DELETE 0"), nil

	case strings.Contains(query, "-- name: AddTargetAssignment :exec"):
		db.assignCalls.Add(1)
		if db.assignErr != nil {
			return pgconn.CommandTag{}, db.assignErr
		}
		targetID := args[0].(string)
		projectID := args[1].(string)
		db.mu.Lock()
		db.assignments[targetID] = append(db.assignments[targetID], projectID)
		if !db.skipHistory {
			db.assignBatchLen = append(db.assignBatchLen, 1)
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(query, "-- name: AddTargetAssignmentsBatch :exec"):
		db.assignCalls.Add(1)
		if db.assignErr != nil {
			return pgconn.CommandTag{}, db.assignErr
		}
		targetID := args[0].(string)
		projectIDs := args[1].([]string)
		db.mu.Lock()
		db.assignments[targetID] = append(db.assignments[targetID], projectIDs...)
		if !db.skipHistory {
			db.assignBatchLen = append(db.assignBatchLen, len(projectIDs))
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(projectIDs))), nil

	case strings.Contains(query, "-- name: InsertAuditLog :exec"):
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		if !db.skipHistory && len(args) >= 8 {
			db.mu.Lock()
			db.auditActions = append(db.auditActions, fmt.Sprint(args[7]))
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in targetVisFakeDB: %s", query)
	}
}

func (db *targetVisFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: ListTargetNodes :many"):
		return &structRows[sqlc.TargetNode]{idx: -1}, nil

	case strings.Contains(query, "-- name: ListTargetAssignments :many"):
		targetID := args[1].(string)
		db.mu.Lock()
		idsCopy := slices.Clone(db.assignments[targetID])
		db.mu.Unlock()
		slices.Sort(idsCopy)
		return &stringRows{rows: idsCopy, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in targetVisFakeDB: %s", query)
	}
}

func (db *targetVisFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return notifyPolicyRow{err: err}
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: CreateTarget :one"):
		id := args[0].(string)
		tenantID := args[1].(string)
		name := args[2].(string)
		typ := args[3].(string)
		minSandbox := args[4].(string)
		labels := args[5].([]byte)
		accessMode := args[7].(string)
		t := sqlc.ExecutionTarget{
			ID:              id,
			TenantID:        tenantID,
			Name:            name,
			Type:            typ,
			Visibility:      "tenant",
			MinSandboxLevel: minSandbox,
			Labels:          labels,
			Config:          []byte(`{}`),
			AccessMode:      accessMode,
			Role:            "instances",
			CreatedAt:       ts(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)),
			UpdatedAt:       ts(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)),
		}
		db.mu.Lock()
		db.targets[id] = t
		db.mu.Unlock()
		return notifyPolicyRow{val: t}

	case strings.Contains(query, "-- name: GetTarget :one"):
		targetID := args[1].(string)
		db.mu.Lock()
		t, ok := db.targets[targetID]
		db.mu.Unlock()
		if !ok {
			return notifyPolicyRow{err: pgx.ErrNoRows}
		}
		return notifyPolicyRow{val: t}

	case strings.Contains(query, "-- name: CountProjectsByIDs :one"):
		projectIDs := args[1].([]string)
		var count int64
		db.mu.Lock()
		for _, pid := range projectIDs {
			if db.validProjects[pid] {
				count++
			}
		}
		db.mu.Unlock()
		return targetVisInt64Row{val: count}

	default:
		return notifyPolicyRow{err: fmt.Errorf("unexpected QueryRow in targetVisFakeDB: %s", query)}
	}
}

type targetVisInt64Row struct {
	val int64
	err error
}

func (r targetVisInt64Row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*int64) = r.val
	return nil
}

type targetVisFakeStore struct {
	db         *targetVisFakeDB
	committed  atomic.Int64
	rolledBack atomic.Int64
}

func (s *targetVisFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *targetVisFakeStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *targetVisFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	var targetsSnap map[string]sqlc.ExecutionTarget
	var assignSnap map[string][]string
	if !s.db.skipHistory {
		s.db.mu.Lock()
		targetsSnap = make(map[string]sqlc.ExecutionTarget, len(s.db.targets))
		for k, v := range s.db.targets {
			targetsSnap[k] = v
		}
		assignSnap = make(map[string][]string, len(s.db.assignments))
		for k, v := range s.db.assignments {
			assignSnap[k] = slices.Clone(v)
		}
		s.db.mu.Unlock()
	}

	err := fn(sqlc.New(s.db))
	if err != nil {
		if !s.db.skipHistory {
			s.db.mu.Lock()
			s.db.targets = targetsSnap
			s.db.assignments = assignSnap
			s.db.mu.Unlock()
		}
		s.rolledBack.Add(1)
		return err
	}
	s.committed.Add(1)
	return nil
}

func (s *targetVisFakeStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func makeTargetAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "bench",
		Status:   domain.TenantActive,
		Role:     authz.TenantAdmin,
	})
}

func makeBenchmarkProjectIDs(n int) ([]string, map[string]bool) {
	idsList := make([]string, n)
	valid := make(map[string]bool, n)
	for i := range n {
		id := fmt.Sprintf("prj_%04d", i)
		idsList[i] = id
		valid[id] = true
	}
	return idsList, valid
}

func BenchmarkTargetSetVisibility(b *testing.B) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	ctx := makeTargetAdminCtx("tnt_bench", "usr_admin")

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "rtt_0ms", delay: 0},
		{name: "rtt_2ms", delay: 2 * time.Millisecond},
	} {
		for _, projectCount := range []int{5, 100, 200} {
			projectIDs, validProjects := makeBenchmarkProjectIDs(projectCount)
			b.Run(fmt.Sprintf("%s/projects_%d", rtt.name, projectCount), func(b *testing.B) {
				db := &targetVisFakeDB{
					targets: map[string]sqlc.ExecutionTarget{
						"tgt_bench": {
							ID:              "tgt_bench",
							TenantID:        "tnt_bench",
							Name:            "docker-bench",
							Type:            "docker",
							Visibility:      "tenant",
							MinSandboxLevel: "standard",
							Labels:          []byte(`{}`),
							Config:          []byte(`{}`),
							AccessMode:      AccessModeAgent,
							Role:            "instances",
							CreatedAt:       ts(now),
							UpdatedAt:       ts(now),
						},
					},
					validProjects: validProjects,
					assignments:   map[string][]string{},
					rttDelay:      rtt.delay,
					skipHistory:   true,
				}
				st := &targetVisFakeStore{db: db}
				clk := targetBatchClock{now: now}
				svc := NewTargetService(st, audit.NewRecorder(clk), clk, InstallInfo{}, nil)

				db.sqlExecs.Store(0)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					view, err := svc.SetVisibility(ctx, "tgt_bench", "projects", projectIDs)
					if err != nil {
						b.Fatal(err)
					}
					if len(view.ProjectIDs) != projectCount {
						b.Fatalf("ProjectIDs len = %d, want %d", len(view.ProjectIDs), projectCount)
					}
				}
				b.StopTimer()
				sqlPerOp := float64(db.sqlExecs.Load()) / float64(b.N)
				b.ReportMetric(sqlPerOp, "sql_execs/op")
				b.ReportMetric(sqlPerOp+3, "tx_rtts/op")
			})
		}
	}
}

func TestTargetSetVisibilityBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	ctx := makeTargetAdminCtx("tnt_1", "usr_admin")

	newSvc := func(validProjects map[string]bool) (*TargetService, *targetVisFakeDB, *targetVisFakeStore) {
		db := &targetVisFakeDB{
			targets: map[string]sqlc.ExecutionTarget{
				"tgt_1": {
					ID:              "tgt_1",
					TenantID:        "tnt_1",
					Name:            "docker-1",
					Type:            "docker",
					Visibility:      "projects",
					MinSandboxLevel: "standard",
					Labels:          []byte(`{}`),
					Config:          []byte(`{}`),
					AccessMode:      AccessModeAgent,
					Role:            "instances",
					CreatedAt:       ts(now),
					UpdatedAt:       ts(now),
				},
			},
			validProjects: validProjects,
			assignments:   map[string][]string{"tgt_1": {"prj_old"}},
		}
		st := &targetVisFakeStore{db: db}
		clk := targetBatchClock{now: now}
		return NewTargetService(st, audit.NewRecorder(clk), clk, InstallInfo{}, nil), db, st
	}

	t.Run("ProjectsModeSingleBatchAndDedupe", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			input        []string
			wantAssigned []string
		}{
			{
				name:         "SingleProject",
				input:        []string{"prj_0000"},
				wantAssigned: []string{"prj_0000"},
			},
			{
				name:         "DuplicatesAndWhitespace",
				input:        []string{" prj_0002 ", "prj_0000", "prj_0002", "", "  ", "prj_0001"},
				wantAssigned: []string{"prj_0000", "prj_0001", "prj_0002"},
			},
			{
				name: "Max200ProjectsAfterDedupe",
				input: func() []string {
					ids200, _ := makeBenchmarkProjectIDs(200)
					return append(ids200, ids200[0], ids200[1], " "+ids200[2]+" ", "")
				}(),
				wantAssigned: func() []string {
					ids200, _ := makeBenchmarkProjectIDs(200)
					return ids200
				}(),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, valid := makeBenchmarkProjectIDs(200)
				svc, db, st := newSvc(valid)
				view, err := svc.SetVisibility(ctx, "tgt_1", "projects", tc.input)
				if err != nil {
					t.Fatalf("SetVisibility: %v", err)
				}
				if got := db.assignCalls.Load(); got != 1 {
					t.Fatalf("assignCalls = %d, want 1", got)
				}
				if !slices.Equal(db.assignBatchLen, []int{len(tc.wantAssigned)}) {
					t.Fatalf("assignBatchLen = %v, want [%d]", db.assignBatchLen, len(tc.wantAssigned))
				}
				if view.Visibility != "projects" || !slices.Equal(view.ProjectIDs, tc.wantAssigned) {
					t.Fatalf("view mismatch: vis=%q len=%d", view.Visibility, len(view.ProjectIDs))
				}
				if !slices.Equal(db.auditActions, []string{"setTargetVisibility"}) {
					t.Fatalf("auditActions = %v, want [setTargetVisibility]", db.auditActions)
				}
				if got := db.sqlExecs.Load(); got != 8 {
					t.Fatalf("sqlExecs = %d, want 8", got)
				}
				if got := st.committed.Load(); got != 1 {
					t.Fatalf("committed = %d, want 1", got)
				}
			})
		}
	})

	t.Run("TenantModeClearsAssignmentsWithoutBatchInsert", func(t *testing.T) {
		t.Parallel()
		svc, db, _ := newSvc(nil)
		view, err := svc.SetVisibility(ctx, "tgt_1", "tenant", nil)
		if err != nil {
			t.Fatalf("SetVisibility(tenant): %v", err)
		}
		if view.Visibility != "tenant" || len(view.ProjectIDs) != 0 {
			t.Fatalf("view = %+v, want tenant visibility with empty ProjectIDs", view)
		}
		if got := db.assignCalls.Load(); got != 0 {
			t.Fatalf("assignCalls = %d, want 0", got)
		}
		if len(db.assignments["tgt_1"]) != 0 {
			t.Fatalf("assignments = %v, want empty", db.assignments["tgt_1"])
		}
	})

	t.Run("InvalidInputsRejectedPreDB", func(t *testing.T) {
		t.Parallel()
		ids201, valid := makeBenchmarkProjectIDs(201)
		for _, tc := range []struct {
			name string
			mode string
			ids  []string
		}{
			{name: "EmptyProjects", mode: "projects", ids: nil},
			{name: "WhitespaceOnlyProjects", mode: "projects", ids: []string{"", "   "}},
			{name: "Over200Projects", mode: "projects", ids: ids201},
			{name: "BadMode", mode: "invalid", ids: []string{"prj_0000"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				svc, db, _ := newSvc(valid)
				_, err := svc.SetVisibility(ctx, "tgt_1", tc.mode, tc.ids)
				if errs.From(err).Code != errs.CodeInvalidArgument {
					t.Fatalf("err = %v, want InvalidArgument", err)
				}
				if got := db.sqlExecs.Load(); got != 0 {
					t.Fatalf("sqlExecs = %d, want 0", got)
				}
			})
		}
	})

	t.Run("MissingProjectNotFoundAndRollback", func(t *testing.T) {
		t.Parallel()
		_, valid := makeBenchmarkProjectIDs(2)
		svc, db, st := newSvc(valid)
		_, err := svc.SetVisibility(ctx, "tgt_1", "projects", []string{"prj_0000", "prj_missing"})
		if errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("err = %v, want NotFound", err)
		}
		if got := db.assignCalls.Load(); got != 0 {
			t.Fatalf("assignCalls = %d, want 0", got)
		}
		if got := st.rolledBack.Load(); got != 1 {
			t.Fatalf("rolledBack = %d, want 1", got)
		}
		if !slices.Equal(db.assignments["tgt_1"], []string{"prj_old"}) {
			t.Fatalf("previous assignments mutated: %v", db.assignments["tgt_1"])
		}
	})

	t.Run("BatchInsertErrorRollsBackAtomically", func(t *testing.T) {
		t.Parallel()
		_, valid := makeBenchmarkProjectIDs(5)
		svc, db, st := newSvc(valid)
		boom := errors.New("batch insert failed")
		db.assignErr = boom
		_, err := svc.SetVisibility(ctx, "tgt_1", "projects", []string{"prj_0000", "prj_0001"})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.rolledBack.Load(); got != 1 || st.committed.Load() != 0 {
			t.Fatalf("committed=%d rolledBack=%d, want 0/1", st.committed.Load(), st.rolledBack.Load())
		}
		if !slices.Equal(db.assignments["tgt_1"], []string{"prj_old"}) {
			t.Fatalf("assignments after rollback = %v, want [prj_old]", db.assignments["tgt_1"])
		}
	})
}

func TestTargetCreateVisibilityBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	ctx := makeTargetAdminCtx("tnt_1", "usr_admin")

	newSvc := func(validProjects map[string]bool) (*TargetService, *targetVisFakeDB, *targetVisFakeStore) {
		db := &targetVisFakeDB{
			targets:       map[string]sqlc.ExecutionTarget{},
			validProjects: validProjects,
			assignments:   map[string][]string{},
		}
		st := &targetVisFakeStore{db: db}
		clk := targetBatchClock{now: now}
		return NewTargetService(st, audit.NewRecorder(clk), clk, InstallInfo{}, nil), db, st
	}

	t.Run("CreateWithProjectsUsesSingleBatchAndDedupe", func(t *testing.T) {
		t.Parallel()
		ids50, valid := makeBenchmarkProjectIDs(50)
		svc, db, st := newSvc(valid)
		inputProjects := append(slices.Clone(ids50), ids50[0], " "+ids50[1]+" ", "")
		view, err := svc.Create(ctx, CreateTargetInput{
			Name: "docker-batch",
			Type: "docker",
			Visibility: &TargetVisibilityInput{
				Mode:       "projects",
				ProjectIDs: inputProjects,
			},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if got := db.assignCalls.Load(); got != 1 {
			t.Fatalf("assignCalls = %d, want 1", got)
		}
		if !slices.Equal(db.assignBatchLen, []int{50}) {
			t.Fatalf("assignBatchLen = %v, want [50]", db.assignBatchLen)
		}
		if view.Visibility != "projects" || !slices.Equal(view.ProjectIDs, ids50) {
			t.Fatalf("view mismatch: vis=%q len=%d", view.Visibility, len(view.ProjectIDs))
		}
		if !slices.Equal(db.auditActions, []string{"createTarget"}) {
			t.Fatalf("auditActions = %v, want [createTarget]", db.auditActions)
		}
		if got := st.committed.Load(); got != 1 {
			t.Fatalf("committed = %d, want 1", got)
		}
	})

	t.Run("CreateDefaultAndTenantVisibilitySkipBatchInsert", func(t *testing.T) {
		t.Parallel()
		for _, vis := range []*TargetVisibilityInput{nil, {Mode: "tenant"}} {
			svc, db, _ := newSvc(nil)
			view, err := svc.Create(ctx, CreateTargetInput{
				Name:       "docker-tenant",
				Type:       "docker",
				Visibility: vis,
			})
			if err != nil {
				t.Fatalf("Create(vis=%+v): %v", vis, err)
			}
			if got := db.assignCalls.Load(); got != 0 {
				t.Fatalf("assignCalls = %d, want 0", got)
			}
			if view.Visibility != "tenant" || len(view.ProjectIDs) != 0 {
				t.Fatalf("view = %+v", view)
			}
		}
	})

	t.Run("CreateInvalidProjectsRejectedPreDB", func(t *testing.T) {
		t.Parallel()
		ids201, valid := makeBenchmarkProjectIDs(201)
		for _, proj := range [][]string{nil, {""}, ids201} {
			svc, db, _ := newSvc(valid)
			_, err := svc.Create(ctx, CreateTargetInput{
				Name:       "docker-bad",
				Type:       "docker",
				Visibility: &TargetVisibilityInput{Mode: "projects", ProjectIDs: proj},
			})
			if errs.From(err).Code != errs.CodeInvalidArgument {
				t.Fatalf("Create(len=%d) err = %v, want InvalidArgument", len(proj), err)
			}
			if got := db.sqlExecs.Load(); got != 0 {
				t.Fatalf("sqlExecs = %d, want 0", got)
			}
		}
	})

	t.Run("CreateBatchInsertErrorRollsBack", func(t *testing.T) {
		t.Parallel()
		_, valid := makeBenchmarkProjectIDs(3)
		svc, db, st := newSvc(valid)
		boom := errors.New("create batch assign failed")
		db.assignErr = boom
		_, err := svc.Create(ctx, CreateTargetInput{
			Name:       "docker-fail",
			Type:       "docker",
			Visibility: &TargetVisibilityInput{Mode: "projects", ProjectIDs: []string{"prj_0000", "prj_0001"}},
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.rolledBack.Load(); got != 1 || st.committed.Load() != 0 {
			t.Fatalf("committed=%d rolledBack=%d, want 0/1", st.committed.Load(), st.rolledBack.Load())
		}
		if len(db.targets) != 0 {
			t.Fatalf("targets after rollback = %d, want 0", len(db.targets))
		}
	})
}
