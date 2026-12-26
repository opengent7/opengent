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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type icqProjectRow struct{ p sqlc.Project }

func (r icqProjectRow) Scan(dest ...any) error {
	if len(dest) != 16 {
		return fmt.Errorf("project row: got %d scan dests, want 16", len(dest))
	}
	*dest[0].(*string) = r.p.ID
	*dest[1].(*string) = r.p.TenantID
	*dest[2].(*string) = r.p.Name
	*dest[3].(*string) = r.p.Slug
	*dest[4].(*string) = r.p.Description
	*dest[5].(*string) = r.p.Status
	*dest[6].(*[]byte) = append([]byte(nil), r.p.QuotaOverrides...)
	*dest[7].(*[]string) = append([]string(nil), r.p.AllowedInstanceClasses...)
	*dest[8].(*pgtype.Text) = r.p.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = r.p.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = r.p.UpdatedAt
	*dest[11].(*pgtype.Text) = r.p.DefaultCustomImageID
	*dest[12].(*bool) = r.p.MemberImageChoice
	*dest[13].(*bool) = r.p.StandardImageChoice
	*dest[14].(*string) = r.p.ModelKeyIssuers
	*dest[15].(*[]byte) = append([]byte(nil), r.p.ModelGatewayDefaults...)
	return nil
}

type icqBytesRow struct{ val []byte }

func (r icqBytesRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	return nil
}

type icqBoolRow struct{ val bool }

func (r icqBoolRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("bool row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*bool) = r.val
	return nil
}

type icqErrorRow struct{ err error }

func (r icqErrorRow) Scan(_ ...any) error { return r.err }

func icqSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

type icqFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	tenant         sqlc.Tenant
	plan           sqlc.Plan
	project        sqlc.Project
	memberQuota    []byte
	instanceUsage  sqlc.InstanceUsageRow
	snapshotUsage  sqlc.SnapshotUsageRow
	nodeDraining   bool
	poolRevoked    bool
	onLockTenant   func(db *icqFakeDB)
	stopAfterQuota error

	lockTenantErr     error
	tenantWithPlanErr error
	tenantErr         error
	planErr           error
	projectErr        error
	postLockProjErr   error
	memberQuotaErr    error
	instanceUsageErr  error
	snapshotUsageErr  error
	nodeDrainingErr   error
	poolRevokedErr    error
	desiredStateErr   error

	locked              bool
	queries             atomic.Int64
	readQueries         atomic.Int64
	ops                 []string
	projectArgs         []sqlc.GetProjectParams
	memberArgs          []sqlc.GetMembershipQuotaParams
	instUsageArgs       []sqlc.InstanceUsageParams
	snapUsageArgs       []sqlc.SnapshotUsageParams
	nodeDrainingArgs    []sqlc.IsNodeDrainingParams
	poolGrantArgs       []sqlc.InstancePoolGrantRevokedParams
	desiredStateCalls   int
	desiredStateUpdates []sqlc.SetInstanceDesiredStateParams
}

func (db *icqFakeDB) recordOp(name string) {
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	db.ops = append(db.ops, name)
	db.mu.Unlock()
}

func (db *icqFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := icqSQLName(query)
	switch name {
	case "LockTenantInstances":
		db.queries.Add(1)
		db.recordOp(name)
		db.mu.Lock()
		err := db.lockTenantErr
		cb := db.onLockTenant
		if err == nil {
			db.locked = true
		}
		db.mu.Unlock()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		if cb != nil {
			cb(db)
		}
		return pgconn.NewCommandTag("SELECT 1"), nil

	case "SetInstanceDesiredState":
		db.recordOp(name)
		db.mu.Lock()
		db.desiredStateCalls++
		if !db.skipHistory && len(args) == 3 {
			db.desiredStateUpdates = append(db.desiredStateUpdates, sqlc.SetInstanceDesiredStateParams{
				DesiredState: fmt.Sprint(args[0]),
				TenantID:     fmt.Sprint(args[1]),
				ID:           fmt.Sprint(args[2]),
			})
		}
		err := db.desiredStateErr
		if err == nil {
			err = db.stopAfterQuota
		}
		db.mu.Unlock()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *icqFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected Query %q: %s", icqSQLName(query), query)
}

func (db *icqFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := icqSQLName(query)
	db.queries.Add(1)
	db.readQueries.Add(1)
	db.recordOp(name)

	switch name {
	case "GetTenantWithPlan":
		db.mu.Lock()
		t, p, err := db.tenant, db.plan, db.tenantWithPlanErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return quotaTenantWithPlanRow{t: t, p: p}

	case "GetTenant":
		db.mu.Lock()
		t, err := db.tenant, db.tenantErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return quotaTenantRow{t: t}

	case "GetPlan":
		db.mu.Lock()
		p, err := db.plan, db.planErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return quotaPlanRow{p: p}

	case "GetProject":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 2 {
			db.projectArgs = append(db.projectArgs, sqlc.GetProjectParams{
				TenantID: fmt.Sprint(args[0]),
				ID:       fmt.Sprint(args[1]),
			})
		}
		p := db.project
		err := db.projectErr
		if db.locked && db.postLockProjErr != nil {
			err = db.postLockProjErr
		}
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return icqProjectRow{p: p}

	case "GetMembershipQuota":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 2 {
			db.memberArgs = append(db.memberArgs, sqlc.GetMembershipQuotaParams{
				TenantID: fmt.Sprint(args[0]),
				UserID:   fmt.Sprint(args[1]),
			})
		}
		raw, err := db.memberQuota, db.memberQuotaErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return icqBytesRow{val: raw}

	case "InstanceUsage":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 5 {
			counted, _ := args[0].([]string)
			running, _ := args[1].([]string)
			db.instUsageArgs = append(db.instUsageArgs, sqlc.InstanceUsageParams{
				CountedStates: append([]string(nil), counted...),
				RunningStates: append([]string(nil), running...),
				ProjectID:     fmt.Sprint(args[2]),
				OwnerID:       fmt.Sprint(args[3]),
				TenantID:      fmt.Sprint(args[4]),
			})
		}
		row, err := db.instanceUsage, db.instanceUsageErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return quotaInstanceUsageRow{row: row}

	case "SnapshotUsage":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 3 {
			db.snapUsageArgs = append(db.snapUsageArgs, sqlc.SnapshotUsageParams{
				TenantID:  fmt.Sprint(args[0]),
				ProjectID: fmt.Sprint(args[1]),
				OwnerID:   fmt.Sprint(args[2]),
			})
		}
		row, err := db.snapshotUsage, db.snapshotUsageErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return quotaSnapshotUsageRow{row: row}

	case "IsNodeDraining":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 2 {
			db.nodeDrainingArgs = append(db.nodeDrainingArgs, sqlc.IsNodeDrainingParams{
				TenantID: fmt.Sprint(args[0]),
				ID:       fmt.Sprint(args[1]),
			})
		}
		val, err := db.nodeDraining, db.nodeDrainingErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return icqBoolRow{val: val}

	case "InstancePoolGrantRevoked":
		db.mu.Lock()
		if !db.skipHistory && len(args) == 2 {
			db.poolGrantArgs = append(db.poolGrantArgs, sqlc.InstancePoolGrantRevokedParams{
				TenantID:   fmt.Sprint(args[0]),
				InstanceID: fmt.Sprint(args[1]),
			})
		}
		val, err := db.poolRevoked, db.poolRevokedErr
		db.mu.Unlock()
		if err != nil {
			return icqErrorRow{err: err}
		}
		return icqBoolRow{val: val}

	default:
		return icqErrorRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type icqHarness struct {
	db          *icqFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	rtts            atomic.Int64
	readRTTs        atomic.Int64
	sentBatches     atomic.Int64
	openBatches     atomic.Int64
	closedBatches   atomic.Int64
	batchSizes      []int
	batchQueryNames [][]string
	timeline        []string
}

func (h *icqHarness) recordTimeline(ev string) {
	if h.skipHistory {
		return
	}
	h.mu.Lock()
	h.timeline = append(h.timeline, ev)
	h.mu.Unlock()
}

func (h *icqHarness) addRTT(isRead bool) {
	h.rtts.Add(1)
	if isRead {
		h.readRTTs.Add(1)
	}
	if h.rttDelay > 0 {
		time.Sleep(h.rttDelay)
	}
}

type icqDirectDBTX struct {
	h *icqHarness
}

func (d *icqDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := icqSQLName(query)
	if name != "SetInstanceDesiredState" {
		d.h.addRTT(false)
	}
	d.h.recordTimeline("direct:" + name)
	return d.h.db.Exec(ctx, query, args...)
}

func (d *icqDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.h.addRTT(true)
	d.h.recordTimeline("direct:" + icqSQLName(query))
	return d.h.db.Query(ctx, query, args...)
}

func (d *icqDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.h.addRTT(true)
	d.h.recordTimeline("direct:" + icqSQLName(query))
	return d.h.db.QueryRow(ctx, query, args...)
}

type icqBatchTx struct {
	pgx.Tx
	h *icqHarness
}

func (t *icqBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&icqDirectDBTX{h: t.h}).Exec(ctx, query, args...)
}

func (t *icqBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&icqDirectDBTX{h: t.h}).Query(ctx, query, args...)
}

func (t *icqBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&icqDirectDBTX{h: t.h}).QueryRow(ctx, query, args...)
}

func (t *icqBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.h.sentBatches.Add(1)
	t.h.openBatches.Add(1)
	t.h.addRTT(true)
	if !t.h.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, icqSQLName(qq.SQL))
		}
		t.h.mu.Lock()
		t.h.batchSizes = append(t.h.batchSizes, b.Len())
		t.h.batchQueryNames = append(t.h.batchQueryNames, names)
		t.h.timeline = append(t.h.timeline, "batch:"+strings.Join(names, ","))
		t.h.mu.Unlock()
	}
	return &icqBatchResults{
		ctx:     ctx,
		h:       t.h,
		queries: b.QueuedQueries,
	}
}

type icqBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	h       *icqHarness
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *icqBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *icqBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.h.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *icqBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.h.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *icqBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return icqErrorRow{err: err}
	}
	return r.h.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *icqBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.h.closedBatches.Add(1)
	}
	return nil
}

func (h *icqHarness) queriesAndTx(batched bool) (*sqlc.Queries, pgx.Tx) {
	q := sqlc.New(&icqDirectDBTX{h: h})
	if batched {
		return q, &icqBatchTx{h: h}
	}
	return q, nil
}

func sampleICQFixture() *icqFakeDB {
	const gib = int64(1) << 30
	return &icqFakeDB{
		tenant: sqlc.Tenant{
			ID:                  "tnt_1",
			Slug:                "acme",
			Name:                "Acme",
			Status:              "active",
			PlanID:              "pln_1",
			QuotaOverrides:      []byte(`{"instances":20,"running_instances":10,"cpu_cores":32,"memory_gib":64,"storage_gib":500}`),
			MemberQuotaDefaults: []byte(`{"instances":8,"running_instances":5,"cpu_cores":16,"memory_gib":32,"storage_gib":200}`),
		},
		plan: sqlc.Plan{
			ID:            "pln_1",
			Key:           "pro",
			Name:          "Pro",
			DefaultQuotas: []byte(`{"instances":10,"running_instances":4,"cpu_cores":16,"memory_gib":32,"storage_gib":250,"member_instances":4,"member_running_instances":2}`),
			ImageQuotas:   []byte(`{}`),
		},
		project: sqlc.Project{
			ID:             "prj_1",
			TenantID:       "tnt_1",
			Name:           "Core",
			Slug:           "core",
			Status:         domain.ProjectActive,
			QuotaOverrides: []byte(`{"instances":15,"running_instances":8,"cpu_cores":24,"memory_gib":48,"storage_gib":300}`),
		},
		memberQuota: []byte(`{"instances":6,"running_instances":4,"cpu_cores":12,"memory_gib":24,"storage_gib":150}`),
		instanceUsage: sqlc.InstanceUsageRow{
			TenantInstances:    2,
			TenantRunning:      1,
			TenantCpuMillis:    2000,
			TenantMemoryBytes:  4 * gib,
			TenantDiskBytes:    20 * gib,
			ProjectInstances:   2,
			ProjectRunning:     1,
			ProjectCpuMillis:   2000,
			ProjectMemoryBytes: 4 * gib,
			ProjectDiskBytes:   20 * gib,
			MemberInstances:    1,
			MemberRunning:      1,
			MemberCpuMillis:    2000,
			MemberMemoryBytes:  4 * gib,
			MemberDiskBytes:    20 * gib,
		},
		snapshotUsage: sqlc.SnapshotUsageRow{
			TenantBytes:  5 * gib,
			ProjectBytes: 5 * gib,
			MemberBytes:  5 * gib,
		},
	}
}

func sampleICQInstance() sqlc.AgentInstance {
	const gib = int64(1) << 30
	return sqlc.AgentInstance{
		ID:          "ins_1",
		TenantID:    "tnt_1",
		ProjectID:   "prj_1",
		OwnerID:     "usr_1",
		State:       string(domain.StateHibernated),
		TargetID:    text("tgt_1"),
		NodeID:      text("nod_1"),
		CpuMillis:   2000,
		MemoryBytes: 4 * gib,
		DiskBytes:   20 * gib,
	}
}

func assertICQErrorParity(t *testing.T, contextLabel string, batchedErr, fallbackErr error) {
	t.Helper()
	if (batchedErr == nil) != (fallbackErr == nil) {
		t.Fatalf("%s: error presence mismatch: batched=%v, fallback=%v", contextLabel, batchedErr, fallbackErr)
	}
	if batchedErr == nil {
		return
	}
	if batchedErr.Error() != fallbackErr.Error() {
		t.Fatalf("%s: error message mismatch:\n batched:  %q\n fallback: %q", contextLabel, batchedErr.Error(), fallbackErr.Error())
	}
	var be, fe *errs.Error
	bIsApp, fIsApp := errors.As(batchedErr, &be), errors.As(fallbackErr, &fe)
	if bIsApp != fIsApp {
		t.Fatalf("%s: app error type mismatch: batched=%T fallback=%T", contextLabel, batchedErr, fallbackErr)
	}
	if bIsApp {
		if be.Code != fe.Code || !reflect.DeepEqual(be.Details, fe.Details) {
			t.Fatalf("%s: app error mismatch: batched=(code=%q details=%v) fallback=(code=%q details=%v)",
				contextLabel, be.Code, be.Details, fe.Code, fe.Details)
		}
	}
}

func TestInstanceCheckQuotaLockOrderAndBatchShape(t *testing.T) {
	const gib = int64(1) << 30
	class := domain.InstanceClass{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 20 * gib}
	project := sqlc.Project{ID: "prj_1", TenantID: "tnt_1"}
	svc := &InstanceService{}

	for _, mode := range []struct {
		name    string
		batched bool
	}{
		{name: "Batched", batched: true},
		{name: "Fallback", batched: false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleICQFixture()
			h := &icqHarness{db: db}
			q, tx := h.queriesAndTx(mode.batched)

			if err := svc.checkQuota(context.Background(), tx, q, project, "usr_1", class, true); err != nil {
				t.Fatalf("checkQuota(%s): %v", mode.name, err)
			}

			wantOps := []string{
				"LockTenantInstances",
				"GetTenantWithPlan",
				"GetProject",
				"GetMembershipQuota",
				"InstanceUsage",
				"SnapshotUsage",
			}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if len(db.projectArgs) != 1 || db.projectArgs[0] != (sqlc.GetProjectParams{TenantID: "tnt_1", ID: "prj_1"}) {
				t.Fatalf("GetProject args = %+v", db.projectArgs)
			}
			if len(db.memberArgs) != 1 || db.memberArgs[0] != (sqlc.GetMembershipQuotaParams{TenantID: "tnt_1", UserID: "usr_1"}) {
				t.Fatalf("GetMembershipQuota args = %+v", db.memberArgs)
			}
			wantInstArgs := sqlc.InstanceUsageParams{
				TenantID:      "tnt_1",
				ProjectID:     "prj_1",
				OwnerID:       "usr_1",
				CountedStates: QuotaCountedStates(),
				RunningStates: domain.RunningStates(),
			}
			if len(db.instUsageArgs) != 1 || !reflect.DeepEqual(db.instUsageArgs[0], wantInstArgs) {
				t.Fatalf("InstanceUsage args = %+v, want [%+v]", db.instUsageArgs, wantInstArgs)
			}
			wantSnapArgs := sqlc.SnapshotUsageParams{TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1"}
			if len(db.snapUsageArgs) != 1 || db.snapUsageArgs[0] != wantSnapArgs {
				t.Fatalf("SnapshotUsage args = %+v, want [%+v]", db.snapUsageArgs, wantSnapArgs)
			}

			if mode.batched {
				if h.sentBatches.Load() != 1 {
					t.Fatalf("sentBatches = %d, want 1", h.sentBatches.Load())
				}
				if h.openBatches.Load() != h.closedBatches.Load() {
					t.Fatalf("leaked batch results: open=%d closed=%d", h.openBatches.Load(), h.closedBatches.Load())
				}
				if h.rtts.Load() != 2 || h.readRTTs.Load() != 1 {
					t.Fatalf("rtts=%d readRTTs=%d, want 2 total / 1 post-lock read RTT", h.rtts.Load(), h.readRTTs.Load())
				}
				wantTimeline := []string{
					"direct:LockTenantInstances",
					"batch:GetTenantWithPlan,GetProject,GetMembershipQuota,InstanceUsage,SnapshotUsage",
				}
				if !reflect.DeepEqual(h.timeline, wantTimeline) {
					t.Fatalf("timeline = %v, want %v", h.timeline, wantTimeline)
				}
			} else {
				if h.sentBatches.Load() != 0 {
					t.Fatalf("fallback sentBatches = %d, want 0", h.sentBatches.Load())
				}
				if h.rtts.Load() != 6 || h.readRTTs.Load() != 5 {
					t.Fatalf("fallback rtts=%d readRTTs=%d, want 6 total / 5 read RTTs", h.rtts.Load(), h.readRTTs.Load())
				}
			}
		})
	}
}

func TestInstanceCheckQuotaErrorPrecedenceMatrix(t *testing.T) {
	const gib = int64(1) << 30
	class := domain.InstanceClass{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 20 * gib}
	project := sqlc.Project{ID: "prj_1", TenantID: "tnt_1"}
	svc := &InstanceService{}

	errLock := errors.New("lock failed")
	errTenant := errors.New("tenant db failed")
	errProject := errors.New("project db failed")
	errMember := errors.New("member db failed")
	errInst := errors.New("instance usage db failed")
	errSnap := errors.New("snapshot usage db failed")

	cases := []struct {
		name            string
		mutate          func(db *icqFakeDB)
		wantErrSub      string
		wantCode        errs.Code
		wantErrIs       error
		wantZeroBatches bool
	}{
		{
			name: "LockTenantInstancesFailsBeforeBatch",
			mutate: func(db *icqFakeDB) {
				db.lockTenantErr = errLock
				db.tenantWithPlanErr = errTenant
			},
			wantErrIs:       errLock,
			wantZeroBatches: true,
		},
		{
			name: "MissingTenantPrecedesDownstreamErrors",
			mutate: func(db *icqFakeDB) {
				db.tenantWithPlanErr = pgx.ErrNoRows
				db.projectErr = pgx.ErrNoRows
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "load tenant tnt_1:",
			wantErrIs:  pgx.ErrNoRows,
		},
		{
			name: "TenantQueryErrorPrecedesDownstreamErrors",
			mutate: func(db *icqFakeDB) {
				db.tenantWithPlanErr = errTenant
				db.projectErr = errProject
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "load tenant tnt_1:",
			wantErrIs:  errTenant,
		},
		{
			name: "InvalidPlanDefaultQuotasJSONPrecedesProjectAndUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.plan.DefaultQuotas = []byte(`{invalid`)
				db.projectErr = pgx.ErrNoRows
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "plan pln_1 default quotas:",
		},
		{
			name: "InvalidTenantQuotaOverridesJSONPrecedesProjectAndUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.tenant.QuotaOverrides = []byte(`{invalid`)
				db.projectErr = pgx.ErrNoRows
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "tenant tnt_1 quota overrides:",
		},
		{
			name: "MissingProjectMapsToNotFoundAndPrecedesDownstreamErrors",
			mutate: func(db *icqFakeDB) {
				db.projectErr = pgx.ErrNoRows
				db.tenant.MemberQuotaDefaults = []byte(`{invalid`)
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantCode:   errs.CodeNotFound,
			wantErrSub: "project",
		},
		{
			name: "ProjectDBErrorPrecedesDownstreamErrors",
			mutate: func(db *icqFakeDB) {
				db.projectErr = errProject
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrIs: errProject,
		},
		{
			name: "InvalidProjectQuotaJSONPrecedesMemberAndUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.project.QuotaOverrides = []byte(`{invalid`)
				db.tenant.MemberQuotaDefaults = []byte(`{invalid`)
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "project prj_1 quota:",
		},
		{
			name: "InvalidTenantMemberDefaultsJSONPrecedesMemberQueryAndUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.tenant.MemberQuotaDefaults = []byte(`{invalid`)
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "tenant tnt_1 member defaults:",
		},
		{
			name: "MemberQueryErrorPrecedesUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.memberQuotaErr = errMember
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrIs: errMember,
		},
		{
			name: "InvalidMemberQuotaJSONPrecedesUsageErrors",
			mutate: func(db *icqFakeDB) {
				db.memberQuota = []byte(`{invalid`)
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrSub: "member usr_1 quota:",
		},
		{
			name: "InstanceUsageErrorPrecedesSnapshotUsageError",
			mutate: func(db *icqFakeDB) {
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErrIs: errInst,
		},
		{
			name: "SnapshotUsageErrorReturned",
			mutate: func(db *icqFakeDB) {
				db.snapshotUsageErr = errSnap
			},
			wantErrIs: errSnap,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runMode := func(batched bool) (*icqHarness, error) {
				db := sampleICQFixture()
				tc.mutate(db)
				h := &icqHarness{db: db}
				q, tx := h.queriesAndTx(batched)
				err := svc.checkQuota(context.Background(), tx, q, project, "usr_1", class, true)
				return h, err
			}

			batchedH, batchedErr := runMode(true)
			_, fallbackErr := runMode(false)

			assertICQErrorParity(t, tc.name, batchedErr, fallbackErr)
			if batchedErr == nil {
				t.Fatalf("expected error, got nil")
			}
			if batchedH.openBatches.Load() != batchedH.closedBatches.Load() {
				t.Fatalf("leaked batch results: open=%d closed=%d", batchedH.openBatches.Load(), batchedH.closedBatches.Load())
			}
			if tc.wantZeroBatches && batchedH.sentBatches.Load() != 0 {
				t.Fatalf("sentBatches = %d, want 0", batchedH.sentBatches.Load())
			}
			if tc.wantCode != "" {
				e := errs.From(batchedErr)
				if e.Code != tc.wantCode {
					t.Fatalf("code = %q, want %q (err=%v)", e.Code, tc.wantCode, batchedErr)
				}
			}
			if tc.wantErrSub != "" && !strings.Contains(batchedErr.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", batchedErr.Error(), tc.wantErrSub)
			}
			if tc.wantErrIs != nil && !errors.Is(batchedErr, tc.wantErrIs) {
				t.Fatalf("err = %v, want errors.Is(%v)", batchedErr, tc.wantErrIs)
			}
		})
	}
}

func TestInstanceCheckQuotaEnforcementMatrix(t *testing.T) {
	const gib = int64(1) << 30
	class := domain.InstanceClass{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 20 * gib}
	project := sqlc.Project{ID: "prj_1", TenantID: "tnt_1"}
	svc := &InstanceService{}

	cases := []struct {
		name      string
		creating  bool
		mutate    func(db *icqFakeDB)
		wantErr   bool
		wantScope string
		wantQuota string
		wantLimit int64
	}{
		{
			name:     "MissingMemberQuotaRowFallsBackToTenantMemberDefaultsAndPasses",
			creating: true,
			mutate: func(db *icqFakeDB) {
				db.memberQuotaErr = pgx.ErrNoRows
			},
			wantErr: false,
		},
		{
			name:     "MissingMemberQuotaRowEnforcesTenantMemberDefaultsRunningLimit",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.memberQuotaErr = pgx.ErrNoRows
				db.instanceUsage.MemberRunning = 5
			},
			wantErr:   true,
			wantScope: "member",
			wantQuota: "running_instances",
			wantLimit: 5,
		},
		{
			name:     "MissingMemberQuotaRowAndEmptyTenantDefaultsEnforcesPlanMemberDefaults",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.memberQuotaErr = pgx.ErrNoRows
				db.tenant.MemberQuotaDefaults = nil
				db.instanceUsage.MemberRunning = 2
			},
			wantErr:   true,
			wantScope: "member",
			wantQuota: "running_instances",
			wantLimit: 2,
		},
		{
			name:     "TenantRunningInstancesExceeded",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantRunning = 10
			},
			wantErr:   true,
			wantScope: "tenant",
			wantQuota: "running_instances",
			wantLimit: 10,
		},
		{
			name:     "TenantCPUCoresExceeded",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantCpuMillis = 31000
			},
			wantErr:   true,
			wantScope: "tenant",
			wantQuota: "cpu_cores",
			wantLimit: 32,
		},
		{
			name:     "TenantMemoryGiBExceeded",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantMemoryBytes = 61 * gib
			},
			wantErr:   true,
			wantScope: "tenant",
			wantQuota: "memory_gib",
			wantLimit: 64,
		},
		{
			name:     "TenantDiskIncludingSnapshotsExceededOnCreate",
			creating: true,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantDiskBytes = 400 * gib
				db.snapshotUsage.TenantBytes = 85 * gib
			},
			wantErr:   true,
			wantScope: "tenant",
			wantQuota: "storage_gib",
			wantLimit: 500,
		},
		{
			name:     "TenantDiskAndInstancesNotCheckedWhenNotCreating",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantInstances = 20
				db.instanceUsage.TenantDiskBytes = 490 * gib
				db.snapshotUsage.TenantBytes = 50 * gib
			},
			wantErr: false,
		},
		{
			name:     "ProjectRunningInstancesExceeded",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.ProjectRunning = 8
			},
			wantErr:   true,
			wantScope: "project",
			wantQuota: "running_instances",
			wantLimit: 8,
		},
		{
			name:     "ProjectDiskIncludingSnapshotsExceededOnCreate",
			creating: true,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.ProjectDiskBytes = 250 * gib
				db.snapshotUsage.ProjectBytes = 35 * gib
			},
			wantErr:   true,
			wantScope: "project",
			wantQuota: "storage_gib",
			wantLimit: 300,
		},
		{
			name:     "MemberOwnQuotaExceeded",
			creating: true,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.MemberInstances = 6
			},
			wantErr:   true,
			wantScope: "member",
			wantQuota: "instances",
			wantLimit: 6,
		},
		{
			name:     "MemberDiskIncludingSnapshotsExceededOnCreate",
			creating: true,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.MemberDiskBytes = 100 * gib
				db.snapshotUsage.MemberBytes = 40 * gib
			},
			wantErr:   true,
			wantScope: "member",
			wantQuota: "storage_gib",
			wantLimit: 150,
		},
		{
			name:     "TenantQuotaExceededPrecedesProjectAndMember",
			creating: false,
			mutate: func(db *icqFakeDB) {
				db.instanceUsage.TenantRunning = 10
				db.instanceUsage.ProjectRunning = 8
				db.instanceUsage.MemberRunning = 4
			},
			wantErr:   true,
			wantScope: "tenant",
			wantQuota: "running_instances",
			wantLimit: 10,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runMode := func(batched bool) (*icqHarness, error) {
				db := sampleICQFixture()
				tc.mutate(db)
				h := &icqHarness{db: db}
				q, tx := h.queriesAndTx(batched)
				err := svc.checkQuota(context.Background(), tx, q, project, "usr_1", class, tc.creating)
				return h, err
			}

			batchedH, batchedErr := runMode(true)
			_, fallbackErr := runMode(false)

			assertICQErrorParity(t, tc.name, batchedErr, fallbackErr)
			if batchedH.openBatches.Load() != batchedH.closedBatches.Load() {
				t.Fatalf("leaked batch results: open=%d closed=%d", batchedH.openBatches.Load(), batchedH.closedBatches.Load())
			}
			if !tc.wantErr {
				if batchedErr != nil {
					t.Fatalf("unexpected error: %v", batchedErr)
				}
				return
			}
			e := errs.From(batchedErr)
			if e.Code != errs.CodeQuotaExceeded {
				t.Fatalf("code = %q, want %q (err=%v)", e.Code, errs.CodeQuotaExceeded, batchedErr)
			}
			if e.Details["scope"] != tc.wantScope || e.Details["quota"] != tc.wantQuota || e.Details["limit"] != tc.wantLimit {
				t.Fatalf("details = %v, want scope=%q quota=%q limit=%d", e.Details, tc.wantScope, tc.wantQuota, tc.wantLimit)
			}
		})
	}
}

func TestInstanceBeginRunningBatchShapesAndFreshPostLockProject(t *testing.T) {
	stopErr := errors.New("stop at SetInstanceDesiredState")
	svc := &InstanceService{}

	t.Run("BatchShapesByNodeAndTargetPresence", func(t *testing.T) {
		cases := []struct {
			name            string
			hasNode         bool
			hasTarget       bool
			wantTimeline    []string
			wantBatches     int64
			wantReadRTTs    int64
			wantTotalRTTs   int64
			wantNodeQueried bool
			wantPoolQueried bool
		}{
			{
				name:      "BothNodeAndTarget",
				hasNode:   true,
				hasTarget: true,
				wantTimeline: []string{
					"batch:GetProject,IsNodeDraining,InstancePoolGrantRevoked",
					"direct:LockTenantInstances",
					"batch:GetTenantWithPlan,GetProject,GetMembershipQuota,InstanceUsage,SnapshotUsage",
					"direct:SetInstanceDesiredState",
				},
				wantBatches:     2,
				wantReadRTTs:    2,
				wantTotalRTTs:   3,
				wantNodeQueried: true,
				wantPoolQueried: true,
			},
			{
				name:      "NodeOnly",
				hasNode:   true,
				hasTarget: false,
				wantTimeline: []string{
					"batch:GetProject,IsNodeDraining",
					"direct:LockTenantInstances",
					"batch:GetTenantWithPlan,GetProject,GetMembershipQuota,InstanceUsage,SnapshotUsage",
					"direct:SetInstanceDesiredState",
				},
				wantBatches:     2,
				wantReadRTTs:    2,
				wantTotalRTTs:   3,
				wantNodeQueried: true,
				wantPoolQueried: false,
			},
			{
				name:      "TargetOnly",
				hasNode:   false,
				hasTarget: true,
				wantTimeline: []string{
					"batch:GetProject,InstancePoolGrantRevoked",
					"direct:LockTenantInstances",
					"batch:GetTenantWithPlan,GetProject,GetMembershipQuota,InstanceUsage,SnapshotUsage",
					"direct:SetInstanceDesiredState",
				},
				wantBatches:     2,
				wantReadRTTs:    2,
				wantTotalRTTs:   3,
				wantNodeQueried: false,
				wantPoolQueried: true,
			},
			{
				name:      "NeitherNodeNorTargetSkipsPreCheckBatch",
				hasNode:   false,
				hasTarget: false,
				wantTimeline: []string{
					"direct:GetProject",
					"direct:LockTenantInstances",
					"batch:GetTenantWithPlan,GetProject,GetMembershipQuota,InstanceUsage,SnapshotUsage",
					"direct:SetInstanceDesiredState",
				},
				wantBatches:     1,
				wantReadRTTs:    2,
				wantTotalRTTs:   3,
				wantNodeQueried: false,
				wantPoolQueried: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				runMode := func(batched bool) (*icqFakeDB, *icqHarness, error) {
					db := sampleICQFixture()
					db.stopAfterQuota = stopErr
					h := &icqHarness{db: db}
					q, tx := h.queriesAndTx(batched)
					inst := sampleICQInstance()
					if !tc.hasNode {
						inst.NodeID = pgtype.Text{}
					}
					if !tc.hasTarget {
						inst.TargetID = pgtype.Text{}
					}
					_, _, err := svc.beginRunning(context.Background(), q, tx, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{UserID: "usr_1"}, "")
					return db, h, err
				}

				batchedDB, batchedH, batchedErr := runMode(true)
				fallbackDB, _, fallbackErr := runMode(false)

				if !errors.Is(batchedErr, stopErr) || !errors.Is(fallbackErr, stopErr) {
					t.Fatalf("errs = (%v, %v), want sentinel %v", batchedErr, fallbackErr, stopErr)
				}
				if !reflect.DeepEqual(batchedH.timeline, tc.wantTimeline) {
					t.Fatalf("timeline = %v, want %v", batchedH.timeline, tc.wantTimeline)
				}
				if batchedH.sentBatches.Load() != tc.wantBatches {
					t.Fatalf("sentBatches = %d, want %d", batchedH.sentBatches.Load(), tc.wantBatches)
				}
				if batchedH.readRTTs.Load() != tc.wantReadRTTs || batchedH.rtts.Load() != tc.wantTotalRTTs {
					t.Fatalf("readRTTs=%d totalRTTs=%d, want %d / %d",
						batchedH.readRTTs.Load(), batchedH.rtts.Load(), tc.wantReadRTTs, tc.wantTotalRTTs)
				}
				if batchedH.openBatches.Load() != batchedH.closedBatches.Load() {
					t.Fatalf("leaked batch results: open=%d closed=%d", batchedH.openBatches.Load(), batchedH.closedBatches.Load())
				}
				if (len(batchedDB.nodeDrainingArgs) > 0) != tc.wantNodeQueried || (len(fallbackDB.nodeDrainingArgs) > 0) != tc.wantNodeQueried {
					t.Fatalf("nodeDraining queried mismatch: batched=%v fallback=%v want=%v",
						batchedDB.nodeDrainingArgs, fallbackDB.nodeDrainingArgs, tc.wantNodeQueried)
				}
				if (len(batchedDB.poolGrantArgs) > 0) != tc.wantPoolQueried || (len(fallbackDB.poolGrantArgs) > 0) != tc.wantPoolQueried {
					t.Fatalf("poolGrant queried mismatch: batched=%v fallback=%v want=%v",
						batchedDB.poolGrantArgs, fallbackDB.poolGrantArgs, tc.wantPoolQueried)
				}
				wantDesiredUpdates := []sqlc.SetInstanceDesiredStateParams{{
					DesiredState: "running",
					TenantID:     "tnt_1",
					ID:           "ins_1",
				}}
				if batchedDB.desiredStateCalls != 1 || fallbackDB.desiredStateCalls != 1 {
					t.Fatalf("desiredStateCalls = (%d, %d), want (1, 1)", batchedDB.desiredStateCalls, fallbackDB.desiredStateCalls)
				}
				if !reflect.DeepEqual(batchedDB.desiredStateUpdates, wantDesiredUpdates) || !reflect.DeepEqual(fallbackDB.desiredStateUpdates, wantDesiredUpdates) {
					t.Fatalf("desiredStateUpdates = (batched=%+v fallback=%+v), want %+v",
						batchedDB.desiredStateUpdates, fallbackDB.desiredStateUpdates, wantDesiredUpdates)
				}
			})
		}
	})

	t.Run("CheckQuotaReReadsFreshProjectAfterLockTenantInstances", func(t *testing.T) {
		for _, mode := range []struct {
			name    string
			batched bool
		}{
			{name: "Batched", batched: true},
			{name: "Fallback", batched: false},
		} {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleICQFixture()
				db.stopAfterQuota = stopErr
				db.onLockTenant = func(d *icqFakeDB) {
					d.mu.Lock()
					d.project.QuotaOverrides = []byte(`{"running_instances":1}`)
					d.mu.Unlock()
				}
				h := &icqHarness{db: db}
				q, tx := h.queriesAndTx(mode.batched)
				inst := sampleICQInstance()

				_, _, err := svc.beginRunning(context.Background(), q, tx, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{UserID: "usr_1"}, "")
				e := errs.From(err)
				if e.Code != errs.CodeQuotaExceeded || e.Details["scope"] != "project" || e.Details["quota"] != "running_instances" || e.Details["limit"] != int64(1) {
					t.Fatalf("err = %v (code=%q details=%v), want project running_instances=1 quota exceeded from fresh post-lock GetProject", err, e.Code, e.Details)
				}
				if len(db.projectArgs) != 2 {
					t.Fatalf("GetProject calls = %d, want 2 (pre-lock + fresh post-lock)", len(db.projectArgs))
				}
				if db.desiredStateCalls != 0 {
					t.Fatalf("desiredStateCalls = %d, want 0", db.desiredStateCalls)
				}
			})
		}
	})
}

func TestInstanceBeginRunningErrorPrecedenceMatrix(t *testing.T) {
	stopErr := errors.New("stop at SetInstanceDesiredState")
	errProject := errors.New("project read failed")
	errNode := errors.New("node read failed")
	errPool := errors.New("pool grant read failed")
	svc := &InstanceService{}

	cases := []struct {
		name             string
		mutate           func(db *icqFakeDB)
		wantErr          error
		wantCode         errs.Code
		wantErrSub       string
		wantDetails      map[string]any
		wantReachDesired bool
		wantLockCalled   bool
	}{
		{
			name: "RawGetProjectNoRowsPrecedesDrainingAndRevoked",
			mutate: func(db *icqFakeDB) {
				db.projectErr = pgx.ErrNoRows
				db.nodeDraining = true
				db.poolRevoked = true
			},
			wantErr:        pgx.ErrNoRows,
			wantLockCalled: false,
		},
		{
			name: "RawGetProjectDBErrorPrecedesNodeAndPoolErrors",
			mutate: func(db *icqFakeDB) {
				db.projectErr = errProject
				db.nodeDrainingErr = errNode
				db.poolRevokedErr = errPool
			},
			wantErr:        errProject,
			wantLockCalled: false,
		},
		{
			name: "ArchivedProjectPrecedesDrainingNodeAndRevokedPool",
			mutate: func(db *icqFakeDB) {
				db.project.Status = domain.ProjectArchived
				db.nodeDraining = true
				db.poolRevoked = true
			},
			wantCode:       errs.CodeInvalidState,
			wantErrSub:     "the project is archived",
			wantDetails:    map[string]any{"project_status": domain.ProjectArchived},
			wantLockCalled: false,
		},
		{
			name: "NodeDrainingDBErrorPrecedesRevokedPool",
			mutate: func(db *icqFakeDB) {
				db.nodeDrainingErr = errNode
				db.poolRevoked = true
			},
			wantErr:        errNode,
			wantErrSub:     "check node nod_1:",
			wantLockCalled: false,
		},
		{
			name: "NodeDrainingTruePrecedesRevokedPool",
			mutate: func(db *icqFakeDB) {
				db.nodeDraining = true
				db.poolRevoked = true
			},
			wantCode:   errs.CodeInvalidState,
			wantErrSub: "the node holding this instance is draining",
			wantDetails: map[string]any{
				"state":       string(domain.StateHibernated),
				"node_id":     "nod_1",
				"node_status": "draining",
			},
			wantLockCalled: false,
		},
		{
			name: "MissingNodeRowAllowedAndProceedsToCheckQuota",
			mutate: func(db *icqFakeDB) {
				db.nodeDrainingErr = pgx.ErrNoRows
				db.stopAfterQuota = stopErr
			},
			wantErr:          stopErr,
			wantReachDesired: true,
			wantLockCalled:   true,
		},
		{
			name: "MissingNodeRowAllowedStillChecksRevokedPoolGrant",
			mutate: func(db *icqFakeDB) {
				db.nodeDrainingErr = pgx.ErrNoRows
				db.poolRevoked = true
			},
			wantCode:   errs.CodeInvalidState,
			wantErrSub: "no longer granted to this tenant",
			wantDetails: map[string]any{
				"state":     string(domain.StateHibernated),
				"target_id": "tgt_1",
				"reason":    lifecycle.ReasonPoolGrantRevoked,
			},
			wantLockCalled: false,
		},
		{
			name: "PoolGrantDBErrorAbortsBeforeLock",
			mutate: func(db *icqFakeDB) {
				db.poolRevokedErr = errPool
			},
			wantErr:        errPool,
			wantErrSub:     "check pool grant of ins_1:",
			wantLockCalled: false,
		},
		{
			name: "PoolGrantRevokedAbortsBeforeLock",
			mutate: func(db *icqFakeDB) {
				db.poolRevoked = true
			},
			wantCode:   errs.CodeInvalidState,
			wantErrSub: "no longer granted to this tenant",
			wantDetails: map[string]any{
				"state":     string(domain.StateHibernated),
				"target_id": "tgt_1",
				"reason":    lifecycle.ReasonPoolGrantRevoked,
			},
			wantLockCalled: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runMode := func(batched bool) (*icqFakeDB, *icqHarness, error) {
				db := sampleICQFixture()
				tc.mutate(db)
				h := &icqHarness{db: db}
				q, tx := h.queriesAndTx(batched)
				inst := sampleICQInstance()
				_, _, err := svc.beginRunning(context.Background(), q, tx, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{UserID: "usr_1"}, "")
				return db, h, err
			}

			batchedDB, batchedH, batchedErr := runMode(true)
			fallbackDB, _, fallbackErr := runMode(false)

			assertICQErrorParity(t, tc.name, batchedErr, fallbackErr)
			if batchedH.openBatches.Load() != batchedH.closedBatches.Load() {
				t.Fatalf("leaked batch results: open=%d closed=%d", batchedH.openBatches.Load(), batchedH.closedBatches.Load())
			}
			if tc.wantErr != nil && !errors.Is(batchedErr, tc.wantErr) {
				t.Fatalf("err = %v, want errors.Is(%v)", batchedErr, tc.wantErr)
			}
			if tc.wantCode != "" {
				e := errs.From(batchedErr)
				if e.Code != tc.wantCode {
					t.Fatalf("code = %q, want %q (err=%v)", e.Code, tc.wantCode, batchedErr)
				}
				if tc.wantDetails != nil && !reflect.DeepEqual(e.Details, tc.wantDetails) {
					t.Fatalf("details = %v, want %v", e.Details, tc.wantDetails)
				}
			}
			if tc.wantErrSub != "" && !strings.Contains(batchedErr.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", batchedErr.Error(), tc.wantErrSub)
			}
			if batchedDB.locked != tc.wantLockCalled || fallbackDB.locked != tc.wantLockCalled {
				t.Fatalf("locked = (batched=%v fallback=%v), want %v", batchedDB.locked, fallbackDB.locked, tc.wantLockCalled)
			}
			wantDesired := 0
			if tc.wantReachDesired {
				wantDesired = 1
			}
			if batchedDB.desiredStateCalls != wantDesired || fallbackDB.desiredStateCalls != wantDesired {
				t.Fatalf("desiredStateCalls = (batched=%d fallback=%d), want %d",
					batchedDB.desiredStateCalls, fallbackDB.desiredStateCalls, wantDesired)
			}
		})
	}
}

func checkQuotaSequentialBaseline(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string,
	class domain.InstanceClass, creating bool,
) error {
	if err := q.LockTenantInstances(ctx, project.TenantID); err != nil {
		return err
	}
	limits, err := loadLimits(ctx, q, project, ownerID)
	if err != nil {
		return err
	}
	u, err := instanceUsage(ctx, q, project.TenantID, project.ID, ownerID)
	if err != nil {
		return err
	}
	err = domain.CheckInstanceQuota(limits.tenant, limits.project, limits.member, u, class, creating)
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return errs.New(errs.CodeQuotaExceeded, qe.Error()).
			WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
	}
	return err
}

func beginRunningSequentialBaseline(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	if err != nil {
		return err
	}
	if err := projectActive(project); err != nil {
		return err
	}
	if err := nodeNotDraining(ctx, q, inst); err != nil {
		return err
	}
	if err := poolTargetGranted(ctx, q, inst); err != nil {
		return err
	}
	class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
	if err := checkQuotaSequentialBaseline(ctx, q, project, inst.OwnerID, class, false); err != nil {
		return err
	}
	return q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"})
}

func BenchmarkInstanceCheckQuota(b *testing.B) {
	const gib = int64(1) << 30
	const simRTT = time.Millisecond
	ctx := context.Background()
	project := sqlc.Project{ID: "prj_1", TenantID: "tnt_1"}
	class := domain.InstanceClass{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 20 * gib}
	svc := &InstanceService{}

	run := func(b *testing.B, batched bool) {
		db := sampleICQFixture()
		db.skipHistory = true
		h := &icqHarness{db: db, rttDelay: simRTT, skipHistory: true}
		q, tx := h.queriesAndTx(batched)

		b.ResetTimer()
		for range b.N {
			var err error
			if batched {
				err = svc.checkQuota(ctx, tx, q, project, "usr_1", class, true)
			} else {
				err = checkQuotaSequentialBaseline(ctx, q, project, "usr_1", class, true)
			}
			if err != nil {
				b.Fatalf("checkQuota: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(h.sentBatches.Load())/float64(b.N), "batches/op")
		b.ReportMetric(float64(h.readRTTs.Load())/float64(b.N), "post_lock_rtts/op")
		b.ReportMetric(float64(h.rtts.Load())/float64(b.N), "simulated_rtts/op")
	}

	b.Run("Before_Sequential_7RTTs_6PostLock_1msRTT", func(b *testing.B) { run(b, false) })
	b.Run("After_Batched_2RTTs_1PostLock_1msRTT", func(b *testing.B) { run(b, true) })
}

func BenchmarkInstanceBeginRunning(b *testing.B) {
	const simRTT = time.Millisecond
	ctx := context.Background()
	inst := sampleICQInstance()
	stopErr := errors.New("stop after checkQuota")
	svc := &InstanceService{}

	run := func(b *testing.B, batched bool) {
		db := sampleICQFixture()
		db.skipHistory = true
		db.stopAfterQuota = stopErr
		h := &icqHarness{db: db, rttDelay: simRTT, skipHistory: true}
		q, tx := h.queriesAndTx(batched)

		b.ResetTimer()
		for range b.N {
			var err error
			if batched {
				_, _, err = svc.beginRunning(ctx, q, tx, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{UserID: "usr_1"}, "")
			} else {
				err = beginRunningSequentialBaseline(ctx, q, inst)
			}
			if !errors.Is(err, stopErr) {
				b.Fatalf("beginRunning(batched=%v): got %v, want sentinel", batched, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(h.sentBatches.Load())/float64(b.N), "batches/op")
		b.ReportMetric(float64(h.readRTTs.Load())/float64(b.N), "read_rtts/op")
		b.ReportMetric(float64(h.rtts.Load())/float64(b.N), "simulated_rtts/op")
	}

	b.Run("Before_Sequential_10RTTs_9ReadRTTs_1msRTT", func(b *testing.B) { run(b, false) })
	b.Run("After_Batched_3RTTs_2ReadRTTs_1msRTT", func(b *testing.B) { run(b, true) })
}
