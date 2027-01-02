package service

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type rolloutListRow struct {
	val any
	err error
}

func (r rolloutListRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type runtimeRolloutListFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	rollouts          []sqlc.RuntimeRollout
	progressByID      map[string]sqlc.GetRuntimeRolloutProgressRow
	presentInGroupBy  map[string]bool
	trackedByRollout  map[string][]sqlc.RuntimeRolloutInstance
	candidates        []sqlc.AgentInstance
	cancelledPending  map[string]bool
	batchProgressErr  error
	singleProgressErr error

	readQueries         atomic.Int64
	writeQueries        atomic.Int64
	listRolloutsCalls   atomic.Int64
	getRolloutCalls     atomic.Int64
	batchProgressCalls  atomic.Int64
	singleProgressCalls atomic.Int64
	trackedCalls        atomic.Int64
	candidatesCalls     atomic.Int64
	cancelledBatchCalls atomic.Int64
	auditInserts        atomic.Int64

	queryOrder         []string
	batchProgressArgs  [][]any
	singleProgressArgs [][]any
	auditActions       []string
}

func (d *runtimeRolloutListFakeDB) resetCounters() {
	d.readQueries.Store(0)
	d.writeQueries.Store(0)
	d.listRolloutsCalls.Store(0)
	d.getRolloutCalls.Store(0)
	d.batchProgressCalls.Store(0)
	d.singleProgressCalls.Store(0)
	d.trackedCalls.Store(0)
	d.candidatesCalls.Store(0)
	d.cancelledBatchCalls.Store(0)
	d.auditInserts.Store(0)
	d.mu.Lock()
	d.queryOrder = d.queryOrder[:0]
	d.batchProgressArgs = d.batchProgressArgs[:0]
	d.singleProgressArgs = d.singleProgressArgs[:0]
	d.auditActions = d.auditActions[:0]
	d.mu.Unlock()
}

func (d *runtimeRolloutListFakeDB) totalQueries() int64 {
	return d.readQueries.Load() + d.writeQueries.Load()
}

func (d *runtimeRolloutListFakeDB) record(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *runtimeRolloutListFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.writeQueries.Add(1)
	if strings.HasPrefix(sql, "-- name: InsertAuditLog ") {
		d.auditInserts.Add(1)
		d.record("InsertAuditLog")
		if !d.skipHistory && len(args) >= 8 {
			d.mu.Lock()
			d.auditActions = append(d.auditActions, fmt.Sprint(args[7]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *runtimeRolloutListFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.readQueries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: ListRuntimeRollouts "):
		d.listRolloutsCalls.Add(1)
		d.record("ListRuntimeRollouts")
		afterID := fmt.Sprint(args[0])
		limit := int(args[1].(int32))
		matched := make([]sqlc.RuntimeRollout, 0, min(limit, len(d.rollouts)))
		for _, r := range d.rollouts {
			if r.ID > afterID {
				matched = append(matched, r)
				if len(matched) == limit {
					break
				}
			}
		}
		return &structRows[sqlc.RuntimeRollout]{rows: matched, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListRuntimeRolloutProgressByIDs "):
		d.batchProgressCalls.Add(1)
		d.record("ListRuntimeRolloutProgressByIDs")
		if !d.skipHistory {
			copied := make([]any, len(args))
			copy(copied, args)
			if idsArg, ok := args[1].([]string); ok {
				copied[1] = slices.Clone(idsArg)
			}
			d.mu.Lock()
			d.batchProgressArgs = append(d.batchProgressArgs, copied)
			d.mu.Unlock()
		}
		if d.batchProgressErr != nil {
			return nil, d.batchProgressErr
		}
		idsArg, _ := args[1].([]string)
		seen := make(map[string]bool, len(idsArg))
		out := make([]sqlc.ListRuntimeRolloutProgressByIDsRow, 0, len(idsArg))
		for _, id := range idsArg {
			if seen[id] {
				continue
			}
			seen[id] = true
			if d.presentInGroupBy != nil && !d.presentInGroupBy[id] {
				continue
			}
			p, ok := d.progressByID[id]
			if !ok && d.presentInGroupBy == nil {
				continue
			}
			out = append(out, sqlc.ListRuntimeRolloutProgressByIDsRow{
				RolloutID:    id,
				Pending:      p.Pending,
				WaitingImage: p.WaitingImage,
				Upgrading:    p.Upgrading,
				Applied:      p.Applied,
				Failed:       p.Failed,
			})
		}
		return &structRows[sqlc.ListRuntimeRolloutProgressByIDsRow]{rows: out, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListRuntimeRolloutInstancesForRollout "):
		d.trackedCalls.Add(1)
		d.record("ListRuntimeRolloutInstancesForRollout")
		rolloutID := fmt.Sprint(args[1])
		return &structRows[sqlc.RuntimeRolloutInstance]{rows: d.trackedByRollout[rolloutID], idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListRuntimeRolloutCandidates "):
		d.candidatesCalls.Add(1)
		d.record("ListRuntimeRolloutCandidates")
		targetRT := fmt.Sprint(args[1])
		afterID := fmt.Sprint(args[2])
		limit := int(args[3].(int32))
		matched := make([]sqlc.AgentInstance, 0, min(limit, len(d.candidates)))
		for _, inst := range d.candidates {
			if inst.RuntimeVersionID != targetRT && inst.ID > afterID {
				matched = append(matched, inst)
				if len(matched) == limit {
					break
				}
			}
		}
		return &structRows[sqlc.AgentInstance]{rows: matched, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListCancelledRolloutPendingInstances "):
		d.cancelledBatchCalls.Add(1)
		d.record("ListCancelledRolloutPendingInstances")
		instIDs, _ := args[1].([]string)
		out := make([]string, 0, len(instIDs))
		for _, id := range instIDs {
			if d.cancelledPending[id] {
				out = append(out, id)
			}
		}
		return &stringRows{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *runtimeRolloutListFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.readQueries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: GetRuntimeRollout "):
		d.getRolloutCalls.Add(1)
		d.record("GetRuntimeRollout")
		id := fmt.Sprint(args[0])
		for _, r := range d.rollouts {
			if r.ID == id {
				return rolloutListRow{val: r}
			}
		}
		return rolloutListRow{err: pgx.ErrNoRows}

	case strings.HasPrefix(sql, "-- name: GetRuntimeRolloutProgress "):
		d.singleProgressCalls.Add(1)
		d.record("GetRuntimeRolloutProgress")
		if !d.skipHistory {
			d.mu.Lock()
			d.singleProgressArgs = append(d.singleProgressArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}
		if d.singleProgressErr != nil {
			return rolloutListRow{err: d.singleProgressErr}
		}
		rolloutID := fmt.Sprint(args[1])
		return rolloutListRow{val: d.progressByID[rolloutID]}

	default:
		return rolloutListRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type runtimeRolloutListFakeStore struct {
	db *runtimeRolloutListFakeDB
}

func (s *runtimeRolloutListFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *runtimeRolloutListFakeStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *runtimeRolloutListFakeStore) WithScope(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db))
}

func (s *runtimeRolloutListFakeStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db), nil)
}

func newTestRolloutListService(db *runtimeRolloutListFakeDB) *RuntimeRolloutService {
	return &RuntimeRolloutService{
		store: &runtimeRolloutListFakeStore{db: db},
		audit: audit.NewRecorder(clock.Real{}),
	}
}

func superAdminListCtx(ctx context.Context) context.Context {
	return auth.WithIdentity(ctx, auth.Identity{UserID: "usr_super", IsSuperAdmin: true})
}

func legacyRuntimeRolloutList(ctx context.Context, svc *RuntimeRolloutService, pageSize int, token string) (RuntimeRolloutPage, error) {
	out := RuntimeRolloutPage{Items: []RuntimeRolloutView{}}
	err := svc.platform(ctx, func(q *sqlc.Queries, _ string) error {
		cursor, err := pagination.Decode(token)
		if err != nil {
			return invalidArgument("page_token", err)
		}
		after := ""
		if cursor != nil {
			after = cursor.ID
		}
		n := pagination.PageSize(pageSize)
		rows, err := q.ListRuntimeRollouts(ctx, sqlc.ListRuntimeRolloutsParams{AfterID: after, MaxRows: pageLimit(n)})
		if err != nil {
			return err
		}
		if len(rows) > n {
			out.NextPageToken = pagination.Encode(pagination.Cursor{ID: rows[n-1].ID})
			rows = rows[:n]
		}
		out.Items, err = mapRowsErr(rows, func(r sqlc.RuntimeRollout) (RuntimeRolloutView, error) { return svc.view(ctx, q, r) })
		if err != nil {
			return err
		}
		return svc.audit.Record(ctx, q, audit.Entry{Action: "listRuntimeRollouts", ResourceType: "runtime_rollout"})
	})
	return out, err
}

func makeCompletedRolloutsFixture(total int) *runtimeRolloutListFakeDB {
	baseTime := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	rollouts := make([]sqlc.RuntimeRollout, total)
	progressByID := make(map[string]sqlc.GetRuntimeRolloutProgressRow, total)
	present := make(map[string]bool, total)

	for i := range total {
		id := fmt.Sprintf("rro_%03d", i+1)
		status := "completed"
		pauseReason := ""
		rollbackStatus := ""
		var rollbackSummary []byte
		var rolledBackAt pgtype.Timestamptz
		var rolledBackBy pgtype.Text
		if i%3 == 1 {
			status = "cancelled"
			pauseReason = "manual"
		} else if i%5 == 4 {
			status = "cancelled"
			rollbackStatus = "rolled_back"
			rolledBackAt = pgtype.Timestamptz{Time: baseTime.Add(time.Duration(i) * time.Minute), Valid: true}
			rolledBackBy = pgtype.Text{String: "usr_super", Valid: true}
			rollbackSummary = []byte(`{"total":2,"rolled_back":1,"skipped_overridden":1}`)
		}
		ts := pgtype.Timestamptz{Time: baseTime.Add(time.Duration(i) * time.Hour), Valid: true}
		rollouts[i] = sqlc.RuntimeRollout{
			ID:                      id,
			RuntimeVersionID:        fmt.Sprintf("rtv_%03d", i+1),
			Strategy:                "when_idle",
			CanaryPercent:           100,
			FailureThresholdPercent: 20,
			Status:                  status,
			PauseReason:             pauseReason,
			CreatedBy:               "usr_super",
			CreatedAt:               ts,
			UpdatedAt:               ts,
			MetadataRevision:        1,
			RollbackStatus:          rollbackStatus,
			RolledBackAt:            rolledBackAt,
			RolledBackBy:            rolledBackBy,
			RollbackSummary:         rollbackSummary,
		}
		switch i % 4 {
		case 0:
			present[id] = false
		case 1:
			present[id] = true
			progressByID[id] = sqlc.GetRuntimeRolloutProgressRow{}
		default:
			present[id] = true
			progressByID[id] = sqlc.GetRuntimeRolloutProgressRow{
				Pending:      int64(i % 3),
				WaitingImage: int64((i + 1) % 2),
				Upgrading:    int64(i % 2),
				Applied:      int64(i + 2),
				Failed:       int64(i % 4),
			}
		}
	}

	return &runtimeRolloutListFakeDB{
		rollouts:         rollouts,
		progressByID:     progressByID,
		presentInGroupBy: present,
	}
}

func TestRuntimeRolloutListBatchProgressQueryCountAndParity(t *testing.T) {
	t.Parallel()

	ctx := superAdminListCtx(t.Context())
	legacyDB := makeCompletedRolloutsFixture(25)
	legacySvc := newTestRolloutListService(legacyDB)
	legacyPage, err := legacyRuntimeRolloutList(ctx, legacySvc, 25, "")
	if err != nil {
		t.Fatalf("legacyRuntimeRolloutList: %v", err)
	}

	db := makeCompletedRolloutsFixture(25)
	svc := newTestRolloutListService(db)
	page, err := svc.List(ctx, 25, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if !reflect.DeepEqual(page, legacyPage) {
		t.Fatalf("batched List output diverged from legacy List:\ngot:  %+v\nwant: %+v", page, legacyPage)
	}
	if len(page.Items) != 25 {
		t.Fatalf("len(page.Items) = %d, want 25", len(page.Items))
	}
	if page.Items[0].Progress != (RuntimeRolloutProgress{}) {
		t.Fatalf("zero-instance rollout progress = %+v, want zero", page.Items[0].Progress)
	}
	if page.Items[1].Progress != (RuntimeRolloutProgress{}) {
		t.Fatalf("superseded-only rollout progress = %+v, want zero", page.Items[1].Progress)
	}
	if page.Items[2].Progress != (RuntimeRolloutProgress{Pending: 2, WaitingImage: 1, Upgrading: 0, Applied: 4, Failed: 2}) {
		t.Fatalf("mixed rollout progress = %+v, want {2 1 0 4 2}", page.Items[2].Progress)
	}

	if got := legacyDB.readQueries.Load(); got != 26 {
		t.Fatalf("legacy read queries = %d, want 26 (1 + 25)", got)
	}
	if got := db.readQueries.Load(); got != 2 {
		t.Fatalf("batched read queries = %d, want 2 (ListRuntimeRollouts + ListRuntimeRolloutProgressByIDs)", got)
	}
	if got := db.totalQueries(); got != 3 {
		t.Fatalf("batched total queries = %d, want 3 (2 reads + 1 audit insert)", got)
	}
	if got := db.singleProgressCalls.Load(); got != 0 {
		t.Fatalf("GetRuntimeRolloutProgress calls = %d, want 0", got)
	}
	if got := db.batchProgressCalls.Load(); got != 1 {
		t.Fatalf("ListRuntimeRolloutProgressByIDs calls = %d, want 1", got)
	}
	if got := db.auditInserts.Load(); got != 1 {
		t.Fatalf("InsertAuditLog calls = %d, want 1", got)
	}
	wantOrder := []string{"ListRuntimeRollouts", "ListRuntimeRolloutProgressByIDs", "InsertAuditLog"}
	if !reflect.DeepEqual(db.queryOrder, wantOrder) {
		t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
	}
	if len(db.batchProgressArgs) != 1 {
		t.Fatalf("batchProgressArgs len = %d, want 1", len(db.batchProgressArgs))
	}
	if tenantArg := db.batchProgressArgs[0][0]; tenantArg != "" {
		t.Fatalf("batchProgress tenant_id = %q, want empty string", tenantArg)
	}
	idsArg, ok := db.batchProgressArgs[0][1].([]string)
	if !ok || len(idsArg) != 25 || idsArg[0] != "rro_001" || idsArg[24] != "rro_025" {
		t.Fatalf("batchProgress rollout_ids = %#v, want rro_001..rro_025", db.batchProgressArgs[0][1])
	}
}

func TestRuntimeRolloutListEmptyPageSkipsBatchProgress(t *testing.T) {
	t.Parallel()

	ctx := superAdminListCtx(t.Context())
	db := &runtimeRolloutListFakeDB{}
	svc := newTestRolloutListService(db)

	page, err := svc.List(ctx, 25, "")
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if len(page.Items) != 0 || page.NextPageToken != "" {
		t.Fatalf("empty page = %+v, want empty items and empty token", page)
	}
	if got := db.readQueries.Load(); got != 1 {
		t.Fatalf("readQueries = %d, want 1 (ListRuntimeRollouts only)", got)
	}
	if got := db.batchProgressCalls.Load(); got != 0 {
		t.Fatalf("ListRuntimeRolloutProgressByIDs calls = %d, want 0", got)
	}
	if got := db.singleProgressCalls.Load(); got != 0 {
		t.Fatalf("GetRuntimeRolloutProgress calls = %d, want 0", got)
	}
	if got := db.auditInserts.Load(); got != 1 {
		t.Fatalf("auditInserts = %d, want 1", got)
	}
}

func TestRuntimeRolloutListPaginationTrimsBeforeBatchProgress(t *testing.T) {
	t.Parallel()

	ctx := superAdminListCtx(t.Context())
	db := makeCompletedRolloutsFixture(30)
	svc := newTestRolloutListService(db)

	page, err := svc.List(ctx, 25, "")
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	if len(page.Items) != 25 {
		t.Fatalf("len(page.Items) = %d, want 25", len(page.Items))
	}
	if page.NextPageToken == "" {
		t.Fatal("expected non-empty NextPageToken")
	}
	idsArg := db.batchProgressArgs[0][1].([]string)
	if len(idsArg) != 25 || slices.Contains(idsArg, "rro_026") {
		t.Fatalf("batchProgress requested %d IDs (%v), must exclude lookahead rro_026", len(idsArg), idsArg)
	}

	page2, err := svc.List(ctx, 25, page.NextPageToken)
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	if len(page2.Items) != 5 || page2.NextPageToken != "" {
		t.Fatalf("page2 = len %d token %q, want len 5 empty token", len(page2.Items), page2.NextPageToken)
	}
	idsArg2 := db.batchProgressArgs[1][1].([]string)
	wantPage2IDs := []string{"rro_026", "rro_027", "rro_028", "rro_029", "rro_030"}
	if !slices.Equal(idsArg2, wantPage2IDs) {
		t.Fatalf("page 2 batchProgress IDs = %v, want %v", idsArg2, wantPage2IDs)
	}
}

func TestRuntimeRolloutListActiveAndPausedPreserveRemainingEligibility(t *testing.T) {
	t.Parallel()

	for _, openStatus := range []string{"active", "paused"} {
		t.Run(openStatus, func(t *testing.T) {
			t.Parallel()

			makeFixture := func() *runtimeRolloutListFakeDB {
				db := makeCompletedRolloutsFixture(25)
				db.rollouts[0].Status = openStatus
				db.rollouts[0].RuntimeVersionID = "rtv_target"
				db.presentInGroupBy["rro_001"] = true
				db.progressByID["rro_001"] = sqlc.GetRuntimeRolloutProgressRow{
					Pending:      1,
					WaitingImage: 1,
					Upgrading:    2,
					Applied:      3,
					Failed:       1,
				}
				db.trackedByRollout = map[string][]sqlc.RuntimeRolloutInstance{
					"rro_001": {
						{
							TenantID:           "tnt_1",
							RolloutID:          "rro_001",
							InstanceID:         "ins_tracked_pending",
							Status:             "pending",
							AppliedMutationSeq: 2,
						},
					},
				}
				db.candidates = []sqlc.AgentInstance{
					{
						ID:               "ins_admit_1",
						TenantID:         "tnt_1",
						DataClass:        domain.DataClassDurable,
						State:            string(domain.StateRunning),
						RuntimeVersionID: "rtv_old",
						Image:            "reg/rt:v1",
					},
					{
						ID:                        "ins_cancelled_pending",
						TenantID:                  "tnt_1",
						DataClass:                 domain.DataClassDurable,
						State:                     string(domain.StateRunning),
						RuntimeVersionID:          "rtv_old",
						Image:                     "reg/rt:v1",
						LastRuntimeRolloutID:      "rro_old_cancelled",
						RuntimeVersionMutationSeq: 4,
						PendingRuntimeVersionID:   pgtype.Text{String: "rtv_old_target", Valid: true},
					},
					{
						ID:                        "ins_tracked_pending",
						TenantID:                  "tnt_1",
						DataClass:                 domain.DataClassDurable,
						State:                     string(domain.StateRunning),
						RuntimeVersionID:          "rtv_old",
						Image:                     "reg/rt:v1",
						LastRuntimeRolloutID:      "rro_001",
						RuntimeVersionMutationSeq: 2,
						PendingRuntimeVersionID:   pgtype.Text{String: "rtv_target", Valid: true},
					},
				}
				db.cancelledPending = map[string]bool{
					"ins_cancelled_pending": true,
				}
				return db
			}

			ctx := superAdminListCtx(t.Context())
			legacyDB := makeFixture()
			legacyPage, err := legacyRuntimeRolloutList(ctx, newTestRolloutListService(legacyDB), 25, "")
			if err != nil {
				t.Fatalf("legacyRuntimeRolloutList: %v", err)
			}

			db := makeFixture()
			page, err := newTestRolloutListService(db).List(ctx, 25, "")
			if err != nil {
				t.Fatalf("List: %v", err)
			}

			if !reflect.DeepEqual(page, legacyPage) {
				t.Fatalf("active/paused List diverged from legacy:\ngot:  %+v\nwant: %+v", page, legacyPage)
			}
			if page.Items[0].RemainingEligible != 3 {
				t.Fatalf("open rollout RemainingEligible = %d, want 3", page.Items[0].RemainingEligible)
			}
			if page.Items[0].Progress != (RuntimeRolloutProgress{Pending: 1, WaitingImage: 1, Upgrading: 2, Applied: 3, Failed: 1}) {
				t.Fatalf("open rollout Progress = %+v", page.Items[0].Progress)
			}
			if got := db.singleProgressCalls.Load(); got != 0 {
				t.Fatalf("GetRuntimeRolloutProgress calls = %d, want 0", got)
			}
			if got := db.batchProgressCalls.Load(); got != 1 {
				t.Fatalf("ListRuntimeRolloutProgressByIDs calls = %d, want 1", got)
			}
			if got := db.trackedCalls.Load(); got != 1 {
				t.Fatalf("ListRuntimeRolloutInstancesForRollout calls = %d, want 1", got)
			}
			if got := db.candidatesCalls.Load(); got != 1 {
				t.Fatalf("ListRuntimeRolloutCandidates calls = %d, want 1", got)
			}
			if got := db.cancelledBatchCalls.Load(); got != 1 {
				t.Fatalf("ListCancelledRolloutPendingInstances calls = %d, want 1", got)
			}
			if got := legacyDB.readQueries.Load() - db.readQueries.Load(); got != 24 {
				t.Fatalf("read query savings = %d, want 24 (legacy=%d, batched=%d)", got, legacyDB.readQueries.Load(), db.readQueries.Load())
			}
		})
	}
}

func TestRuntimeRolloutListBatchProgressErrorPropagates(t *testing.T) {
	t.Parallel()

	ctx := superAdminListCtx(t.Context())
	boom := errors.New("batch progress failed")
	db := makeCompletedRolloutsFixture(5)
	db.batchProgressErr = boom
	svc := newTestRolloutListService(db)

	_, err := svc.List(ctx, 25, "")
	if !errors.Is(err, boom) {
		t.Fatalf("List err = %v, want errors.Is(%v)", err, boom)
	}
	if got := db.auditInserts.Load(); got != 0 {
		t.Fatalf("auditInserts = %d, want 0 on error", got)
	}
	if got := db.singleProgressCalls.Load(); got != 0 {
		t.Fatalf("singleProgressCalls = %d, want 0", got)
	}
}

func TestRuntimeRolloutSingleRolloutGetStillUsesSingleProgressQuery(t *testing.T) {
	t.Parallel()

	ctx := superAdminListCtx(t.Context())
	db := makeCompletedRolloutsFixture(5)
	svc := newTestRolloutListService(db)

	v, err := svc.Get(ctx, "rro_003")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if v.ID != "rro_003" || v.Progress != (RuntimeRolloutProgress{Pending: 2, WaitingImage: 1, Upgrading: 0, Applied: 4, Failed: 2}) {
		t.Fatalf("Get view = %+v", v)
	}
	if got := db.singleProgressCalls.Load(); got != 1 {
		t.Fatalf("GetRuntimeRolloutProgress calls = %d, want 1", got)
	}
	if got := db.batchProgressCalls.Load(); got != 0 {
		t.Fatalf("ListRuntimeRolloutProgressByIDs calls = %d, want 0", got)
	}
	if want := [][]any{{"", "rro_003"}}; !reflect.DeepEqual(db.singleProgressArgs, want) {
		t.Fatalf("singleProgressArgs = %#v, want %#v", db.singleProgressArgs, want)
	}
}

func BenchmarkRuntimeRolloutList(b *testing.B) {
	ctx := superAdminListCtx(b.Context())

	run := func(b *testing.B, fn func(*RuntimeRolloutService) (RuntimeRolloutPage, error)) {
		b.Helper()
		db := makeCompletedRolloutsFixture(25)
		db.skipHistory = true
		svc := newTestRolloutListService(db)
		db.resetCounters()
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			page, err := fn(svc)
			if err != nil {
				b.Fatal(err)
			}
			if len(page.Items) != 25 {
				b.Fatalf("len(page.Items) = %d, want 25", len(page.Items))
			}
		}
		b.StopTimer()
		if n > 0 {
			b.ReportMetric(float64(db.readQueries.Load())/float64(n), "read_queries/op")
			b.ReportMetric(float64(db.totalQueries())/float64(n), "queries/op")
			b.ReportMetric(float64(db.singleProgressCalls.Load()+db.batchProgressCalls.Load())/float64(n), "progress_queries/op")
		}
	}

	b.Run("25-rollouts/before-N+1", func(b *testing.B) {
		run(b, func(svc *RuntimeRolloutService) (RuntimeRolloutPage, error) {
			return legacyRuntimeRolloutList(ctx, svc, 25, "")
		})
	})
	b.Run("25-rollouts/after-batch", func(b *testing.B) {
		run(b, func(svc *RuntimeRolloutService) (RuntimeRolloutPage, error) {
			return svc.List(ctx, 25, "")
		})
	})
}
