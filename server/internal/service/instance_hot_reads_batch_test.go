package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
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
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func hotReadSQLOpName(sql string) string {
	const prefix = "-- name: "
	idx := strings.Index(sql, prefix)
	if idx < 0 {
		return "unknown"
	}
	rest := sql[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \t\n\r"); sp >= 0 {
		return rest[:sp]
	}
	return rest
}

type hotReadStructRow[T any] struct {
	item T
}

func (r hotReadStructRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(&r.item).Elem()
	if len(dest) != v.NumField() {
		return fmt.Errorf("hotReadStructRow[%T]: got %d dests, want %d", r.item, len(dest), v.NumField())
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer {
			return fmt.Errorf("hotReadStructRow[%T]: dest[%d] not pointer", r.item, i)
		}
		dv.Elem().Set(v.Field(i))
	}
	return nil
}

type hotReadStructRows[T any] struct {
	items   []T
	idx     int
	rowsErr error
}

func (*hotReadStructRows[T]) Close()                                       {}
func (r *hotReadStructRows[T]) Err() error                                 { return r.rowsErr }
func (*hotReadStructRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*hotReadStructRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*hotReadStructRows[T]) RawValues() [][]byte                          { return nil }
func (*hotReadStructRows[T]) Conn() *pgx.Conn                              { return nil }
func (*hotReadStructRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*hotReadStructRows[T]) Values() ([]any, error)                       { return nil, nil }

func (r *hotReadStructRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *hotReadStructRows[T]) Scan(dest ...any) error {
	return hotReadStructRow[T]{item: r.items[r.idx-1]}.Scan(dest...)
}

type hotReadAuditRecord struct {
	Action       string
	ResourceType string
	ResourceID   string
	ParamsDigest []byte
	Result       string
}

type instanceHotReadsFakeDB struct {
	mu sync.Mutex

	operation          *sqlc.Operation
	instance           *sqlc.AgentInstance
	projectRole        string
	projectRolePresent bool
	events             []sqlc.InstanceEvent
	rolloutState       sqlc.GetEnvironmentIDRolloutStateRow
	operations         []sqlc.Operation
	platformSettings   sqlc.PlatformSetting

	errByOp     map[string]error
	skipHistory bool

	queries     atomic.Int64
	executedOps []string
	auditExecs  []hotReadAuditRecord
}

func (db *instanceHotReadsFakeDB) recordOp(op string) {
	db.queries.Add(1)
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	db.executedOps = append(db.executedOps, op)
	db.mu.Unlock()
}

func (db *instanceHotReadsFakeDB) opErr(op string) error {
	if db.errByOp == nil {
		return nil
	}
	return db.errByOp[op]
}

func (db *instanceHotReadsFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	op := hotReadSQLOpName(query)
	db.recordOp(op)
	if err := db.opErr(op); err != nil {
		return pgconn.CommandTag{}, err
	}
	if op == "InsertAuditLog" {
		if !db.skipHistory && len(args) >= 12 {
			rec := hotReadAuditRecord{}
			if v, ok := args[7].(string); ok {
				rec.Action = v
			}
			if v, ok := args[8].(string); ok {
				rec.ResourceType = v
			}
			if v, ok := args[9].(string); ok {
				rec.ResourceID = v
			}
			if v, ok := args[10].([]byte); ok {
				rec.ParamsDigest = append([]byte(nil), v...)
			}
			if v, ok := args[11].(string); ok {
				rec.Result = v
			}
			db.mu.Lock()
			db.auditExecs = append(db.auditExecs, rec)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %s", op)
}

func (db *instanceHotReadsFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	op := hotReadSQLOpName(query)
	db.recordOp(op)
	if err := db.opErr(op); err != nil {
		return nil, err
	}
	switch op {
	case "ListInstanceEventsPage":
		return &hotReadStructRows[sqlc.InstanceEvent]{items: db.events}, nil
	case "ListInstanceOperationsPage":
		return &hotReadStructRows[sqlc.Operation]{items: db.operations}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %s", op)
	}
}

func (db *instanceHotReadsFakeDB) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return instanceErrorRow{err: err}
	}
	op := hotReadSQLOpName(query)
	db.recordOp(op)
	if err := db.opErr(op); err != nil {
		return instanceErrorRow{err: err}
	}
	switch op {
	case "GetOperation":
		if db.operation == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return hotReadStructRow[sqlc.Operation]{item: *db.operation}
	case "GetInstanceAnyState", "GetInstance":
		if db.instance == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return hotReadStructRow[sqlc.AgentInstance]{item: *db.instance}
	case "GetProjectMemberRole":
		if !db.projectRolePresent {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		role := db.projectRole
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}
	case "GetEnvironmentIDRolloutState":
		st := db.rolloutState
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = st.EnvironmentIDRollout
			*dest[1].(*int64) = st.EnvironmentIDResyncSeq
			return nil
		}}
	case "GetPlatformSettings":
		return hotReadStructRow[sqlc.PlatformSetting]{item: db.platformSettings}
	default:
		return instanceErrorRow{err: fmt.Errorf("unexpected QueryRow %s", op)}
	}
}

type instanceHotReadsBaseStore struct {
	db          *instanceHotReadsFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu                  sync.Mutex
	withScopeScopes     []store.Scope
	batchScopes         []store.Scope
	batchCapturedCounts []int
	batchCapturedOps    [][]string
	dispatchedOps       []string

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	readRTTs       atomic.Int64
	writeRTTs      atomic.Int64
	readOnlyTxs    atomic.Int64
	readWriteTxs   atomic.Int64
}

func (s *instanceHotReadsBaseStore) addRTT(readOnly bool, n int64) {
	if readOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *instanceHotReadsBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *instanceHotReadsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *instanceHotReadsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *instanceHotReadsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope.ReadOnly, 1)
	counting := &hotReadTrackingDBTX{
		db: s.db,
		onCall: func(sql string) {
			s.addRTT(scope.ReadOnly, 1)
			if !s.skipHistory {
				s.mu.Lock()
				s.dispatchedOps = append(s.dispatchedOps, hotReadSQLOpName(sql))
				s.mu.Unlock()
			}
		},
	}
	err := fn(sqlc.New(counting))
	if err != nil {
		return err
	}
	s.addRTT(scope.ReadOnly, 1)
	return nil
}

func (s *instanceHotReadsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type hotReadTrackingDBTX struct {
	db     sqlc.DBTX
	onCall func(sql string)
}

func (d *hotReadTrackingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if d.onCall != nil {
		d.onCall(sql)
	}
	return d.db.Exec(ctx, sql, args...)
}

func (d *hotReadTrackingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.onCall != nil {
		d.onCall(sql)
	}
	return d.db.Query(ctx, sql, args...)
}

func (d *hotReadTrackingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if d.onCall != nil {
		d.onCall(sql)
	}
	return d.db.QueryRow(ctx, sql, args...)
}

type instanceHotReadsFallbackStore struct {
	instanceHotReadsBaseStore
}

type instanceHotReadsBatchStore struct {
	instanceHotReadsBaseStore
}

func (s *instanceHotReadsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.readOnlyTxs.Add(1)
		if !s.skipHistory {
			ops := make([]string, len(captured))
			for i, q := range captured {
				ops[i] = hotReadSQLOpName(q.SQL)
			}
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchCapturedCounts = append(s.batchCapturedCounts, len(captured))
			s.batchCapturedOps = append(s.batchCapturedOps, ops)
			s.dispatchedOps = append(s.dispatchedOps, ops...)
			s.mu.Unlock()
		}
		s.addRTT(true, 1)
		return nil
	}, steps...)
}

type instanceHotReadsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *instanceHotReadsFakeDB) (Store, *instanceHotReadsBaseStore)
}

func instanceHotReadsStoreModes() []instanceHotReadsStoreMode {
	return []instanceHotReadsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *instanceHotReadsFakeDB) (Store, *instanceHotReadsBaseStore) {
				st := &instanceHotReadsBatchStore{instanceHotReadsBaseStore: instanceHotReadsBaseStore{db: db}}
				return st, &st.instanceHotReadsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *instanceHotReadsFakeDB) (Store, *instanceHotReadsBaseStore) {
				st := &instanceHotReadsFallbackStore{instanceHotReadsBaseStore: instanceHotReadsBaseStore{db: db}}
				return st, &st.instanceHotReadsBaseStore
			},
		},
	}
}

type stubRuntimeLogReader struct {
	calls atomic.Int64
	tail  runtimeagent.LogTail
	err   error
	got   struct {
		instID string
		tail   int
	}
}

func (r *stubRuntimeLogReader) RuntimeLogs(_ context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error) {
	r.calls.Add(1)
	r.got.instID = inst.ID
	r.got.tail = tail
	if r.err != nil {
		return runtimeagent.LogTail{}, r.err
	}
	return runtimeagent.LogTail{
		Lines:     append([]string(nil), r.tail.Lines...),
		Truncated: r.tail.Truncated,
	}, nil
}

func hotReadCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func sampleHotReadFixture(now time.Time) *instanceHotReadsFakeDB {
	ts := pgtype.Timestamptz{Time: now, Valid: true}
	op := sqlc.Operation{
		ID:         "op_1",
		TenantID:   "tnt_1",
		ProjectID:  "prj_1",
		InstanceID: "ins_1",
		Type:       "start",
		Status:     "succeeded",
		ActorType:  "user",
		CreatedAt:  ts,
		UpdatedAt:  ts,
	}
	inst := sqlc.AgentInstance{
		ID:        "ins_1",
		TenantID:  "tnt_1",
		ProjectID: "prj_1",
		OwnerID:   "usr_owner",
		Name:      "dev-box",
		State:     string(domain.StateRunning),
		CreatedAt: ts,
		UpdatedAt: ts,
	}
	events := []sqlc.InstanceEvent{
		{
			Seq:        20,
			TenantID:   "tnt_1",
			InstanceID: "ins_1",
			Type:       "instance.updated",
			Data:       []byte(`{"state":"running","environment_id_status":"applied","environment_id_pending":false}`),
			CreatedAt:  ts,
		},
		{
			Seq:        10,
			TenantID:   "tnt_1",
			InstanceID: "ins_1",
			Type:       "instance.updated",
			Data:       []byte(`{"state":"running","environment_id_status":"applied","environment_id_pending":false}`),
			CreatedAt:  pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
		},
	}
	ops := []sqlc.Operation{
		op,
		{
			ID:         "op_0",
			TenantID:   "tnt_1",
			ProjectID:  "prj_1",
			InstanceID: "ins_1",
			Type:       "create",
			Status:     "succeeded",
			ActorType:  "user",
			CreatedAt:  pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true},
			UpdatedAt:  pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true},
		},
	}
	return &instanceHotReadsFakeDB{
		operation:          &op,
		instance:           &inst,
		projectRole:        authz.ProjectAdmin,
		projectRolePresent: true,
		events:             events,
		rolloutState: sqlc.GetEnvironmentIDRolloutStateRow{
			EnvironmentIDRollout:   domain.EnvironmentIDRolloutComplete,
			EnvironmentIDResyncSeq: 15,
		},
		operations: ops,
		platformSettings: sqlc.PlatformSetting{
			ID:           "default",
			InstanceLogs: []byte(`{"redact_secrets":true}`),
		},
	}
}

func TestInstanceAccessValuesShortCircuitMatrix(t *testing.T) {
	t.Parallel()
	dbErr := errors.New("role lookup db down")

	cases := []struct {
		name        string
		p           authz.Principal
		ownerID     string
		projectRole string
		rolePresent bool
		roleErr     error
		wantAdmin   bool
		wantCode    errs.Code
		wantErr     error
		wantQueries int64
	}{
		{
			name:        "superadmin_empty_tenant_role_skips_db_and_wins_precedence",
			p:           authz.Principal{UserID: "usr_sa", SuperAdmin: true, TenantRole: ""},
			ownerID:     "usr_owner",
			roleErr:     dbErr,
			wantAdmin:   true,
			wantQueries: 0,
		},
		{
			name:        "superadmin_member_role_skips_db",
			p:           authz.Principal{UserID: "usr_sa", SuperAdmin: true, TenantRole: authz.Member},
			ownerID:     "usr_owner",
			roleErr:     dbErr,
			wantAdmin:   true,
			wantQueries: 0,
		},
		{
			name:        "tenant_admin_skips_db",
			p:           authz.Principal{UserID: "usr_tadmin", TenantRole: authz.TenantAdmin},
			ownerID:     "usr_owner",
			roleErr:     dbErr,
			wantAdmin:   true,
			wantQueries: 0,
		},
		{
			name:        "empty_tenant_role_owner_skips_db_and_returns_not_found",
			p:           authz.Principal{UserID: "usr_owner", TenantRole: ""},
			ownerID:     "usr_owner",
			projectRole: authz.ProjectAdmin,
			rolePresent: true,
			roleErr:     dbErr,
			wantCode:    errs.CodeNotFound,
			wantQueries: 0,
		},
		{
			name:        "member_project_admin_queries_db_and_allows_admin",
			p:           authz.Principal{UserID: "usr_pa", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			projectRole: authz.ProjectAdmin,
			rolePresent: true,
			wantAdmin:   true,
			wantQueries: 1,
		},
		{
			name:        "member_owner_project_member_queries_db_and_allows_non_admin",
			p:           authz.Principal{UserID: "usr_owner", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			projectRole: authz.ProjectMember,
			rolePresent: true,
			wantAdmin:   false,
			wantQueries: 1,
		},
		{
			name:        "member_non_owner_project_member_queries_db_and_denies",
			p:           authz.Principal{UserID: "usr_other", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			projectRole: authz.ProjectMember,
			rolePresent: true,
			wantCode:    errs.CodeNotFound,
			wantQueries: 1,
		},
		{
			name:        "member_no_project_row_returns_not_found",
			p:           authz.Principal{UserID: "usr_owner", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			rolePresent: false,
			wantCode:    errs.CodeNotFound,
			wantQueries: 1,
		},
		{
			name:        "auditor_project_admin_queries_db_and_allows_admin",
			p:           authz.Principal{UserID: "usr_aud", TenantRole: authz.Auditor},
			ownerID:     "usr_owner",
			projectRole: authz.ProjectAdmin,
			rolePresent: true,
			wantAdmin:   true,
			wantQueries: 1,
		},
		{
			name:        "auditor_without_project_role_returns_not_found",
			p:           authz.Principal{UserID: "usr_aud", TenantRole: authz.Auditor},
			ownerID:     "usr_owner",
			rolePresent: false,
			wantCode:    errs.CodeNotFound,
			wantQueries: 1,
		},
		{
			name:        "member_role_db_error_propagates",
			p:           authz.Principal{UserID: "usr_owner", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			roleErr:     dbErr,
			wantErr:     dbErr,
			wantQueries: 1,
		},
		{
			name:        "member_role_canceled_error_propagates",
			p:           authz.Principal{UserID: "usr_owner", TenantRole: authz.Member},
			ownerID:     "usr_owner",
			roleErr:     context.Canceled,
			wantErr:     context.Canceled,
			wantQueries: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := &instanceHotReadsFakeDB{
				projectRole:        tc.projectRole,
				projectRolePresent: tc.rolePresent,
			}
			if tc.roleErr != nil {
				db.errByOp = map[string]error{"GetProjectMemberRole": tc.roleErr}
			}
			admin, err := instanceAccessValues(context.Background(), sqlc.New(db), "tnt_1", "prj_1", tc.ownerID, tc.p)
			if db.queries.Load() != tc.wantQueries {
				t.Fatalf("queries = %d, want %d (ops=%v)", db.queries.Load(), tc.wantQueries, db.executedOps)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("err = %v, want code %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if admin != tc.wantAdmin {
				t.Fatalf("admin = %v, want %v", admin, tc.wantAdmin)
			}
		})
	}
}

func TestInstanceServiceGetOperation_ReadBatchAndFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("happy_paths_matrix", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			ctx             context.Context
			instState       domain.InstanceState
			projectRole     string
			wantPurged      bool
			wantBatchCounts []int
			wantOps         []string
			wantBatchRTTs   int64
		}{
			{
				name:            "tenant_admin_purged",
				ctx:             hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				instState:       domain.StatePurged,
				wantPurged:      true,
				wantBatchCounts: []int{1, 1},
				wantOps:         []string{"GetOperation", "GetInstanceAnyState"},
				wantBatchRTTs:   2,
			},
			{
				name:            "superadmin_empty_role_running",
				ctx:             hotReadCtx("tnt_1", "usr_sa", "", true),
				instState:       domain.StateRunning,
				wantPurged:      false,
				wantBatchCounts: []int{1, 1},
				wantOps:         []string{"GetOperation", "GetInstanceAnyState"},
				wantBatchRTTs:   2,
			},
			{
				name:            "member_owner_project_member",
				ctx:             hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				instState:       domain.StatePurged,
				projectRole:     authz.ProjectMember,
				wantPurged:      true,
				wantBatchCounts: []int{1, 1, 1},
				wantOps:         []string{"GetOperation", "GetInstanceAnyState", "GetProjectMemberRole"},
				wantBatchRTTs:   3,
			},
			{
				name:            "auditor_project_admin",
				ctx:             hotReadCtx("tnt_1", "usr_aud", authz.Auditor, false),
				instState:       domain.StateRunning,
				projectRole:     authz.ProjectAdmin,
				wantPurged:      false,
				wantBatchCounts: []int{1, 1, 1},
				wantOps:         []string{"GetOperation", "GetInstanceAnyState", "GetProjectMemberRole"},
				wantBatchRTTs:   3,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []OperationView
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						db.instance.State = string(tc.instState)
						if tc.projectRole != "" {
							db.projectRole = tc.projectRole
							db.projectRolePresent = true
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						got, err := svc.GetOperation(tc.ctx, "op_1")
						if err != nil {
							t.Fatalf("GetOperation: %v", err)
						}
						if got.ID != "op_1" || got.InstanceName != "dev-box" || got.InstancePurged != tc.wantPurged {
							t.Fatalf("view = %+v, want op_1/dev-box/purged=%v", got, tc.wantPurged)
						}
						if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
							t.Fatalf("expected 0 RW tx/RTT, got rwTx=%d rwRTT=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
						}
						if !reflect.DeepEqual(base.dispatchedOps, tc.wantOps) {
							t.Fatalf("dispatchedOps = %v, want %v", base.dispatchedOps, tc.wantOps)
						}
						if mode.usesBatch {
							if !reflect.DeepEqual(base.batchCapturedCounts, tc.wantBatchCounts) {
								t.Fatalf("batchCapturedCounts = %v, want %v", base.batchCapturedCounts, tc.wantBatchCounts)
							}
							if base.readRTTs.Load() != tc.wantBatchRTTs {
								t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), tc.wantBatchRTTs)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("error_and_zero_dependent_query_guards", func(t *testing.T) {
		t.Parallel()
		stage1Err := errors.New("stage1 get operation failed")
		stage2Err := errors.New("stage2 get instance failed")
		stage3Err := errors.New("stage3 get role failed")

		cases := []struct {
			name        string
			ctx         context.Context
			mutate      func(*instanceHotReadsFakeDB)
			wantCode    errs.Code
			wantErr     error
			wantNotMsg  string
			wantOps     []string
			wantBatchCt []int
		}{
			{
				name:        "missing_scope_zero_queries",
				ctx:         context.Background(),
				wantOps:     nil,
				wantBatchCt: nil,
			},
			{
				name:        "stage1_missing_operation_skips_instance_and_role",
				ctx:         hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:      func(db *instanceHotReadsFakeDB) { db.operation = nil },
				wantCode:    errs.CodeNotFound,
				wantNotMsg:  "operation",
				wantOps:     []string{"GetOperation"},
				wantBatchCt: []int{1},
			},
			{
				name:        "stage1_db_error_skips_instance_and_role",
				ctx:         hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:      func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetOperation": stage1Err} },
				wantErr:     stage1Err,
				wantOps:     []string{"GetOperation"},
				wantBatchCt: []int{1},
			},
			{
				name:        "stage2_missing_instance_masked_as_operation_and_skips_role",
				ctx:         hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:      func(db *instanceHotReadsFakeDB) { db.instance = nil },
				wantCode:    errs.CodeNotFound,
				wantNotMsg:  "operation",
				wantOps:     []string{"GetOperation", "GetInstanceAnyState"},
				wantBatchCt: []int{1, 1},
			},
			{
				name:        "stage2_db_error_skips_role",
				ctx:         hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:      func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetInstanceAnyState": stage2Err} },
				wantErr:     stage2Err,
				wantOps:     []string{"GetOperation", "GetInstanceAnyState"},
				wantBatchCt: []int{1, 1},
			},
			{
				name:        "empty_role_masked_as_operation_without_role_query",
				ctx:         hotReadCtx("tnt_1", "usr_owner", "", false),
				wantCode:    errs.CodeNotFound,
				wantNotMsg:  "operation",
				wantOps:     []string{"GetOperation", "GetInstanceAnyState"},
				wantBatchCt: []int{1, 1},
			},
			{
				name: "stage3_unauthorized_member_masked_as_operation",
				ctx:  hotReadCtx("tnt_1", "usr_other", authz.Member, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.projectRole = authz.ProjectMember
					db.projectRolePresent = true
				},
				wantCode:    errs.CodeNotFound,
				wantNotMsg:  "operation",
				wantOps:     []string{"GetOperation", "GetInstanceAnyState", "GetProjectMemberRole"},
				wantBatchCt: []int{1, 1, 1},
			},
			{
				name:        "stage3_role_db_error_propagates",
				ctx:         hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:      func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetProjectMemberRole": stage3Err} },
				wantErr:     stage3Err,
				wantOps:     []string{"GetOperation", "GetInstanceAnyState", "GetProjectMemberRole"},
				wantBatchCt: []int{1, 1, 1},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.mutate != nil {
							tc.mutate(db)
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						_, err := svc.GetOperation(tc.ctx, "op_1")
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if errors.Is(err, storetest.ErrBatchQueued) {
							t.Fatalf("sentinel leaked: %v", err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantNotMsg != "" && !strings.Contains(err.Error(), tc.wantNotMsg) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantNotMsg)
						}
						if !reflect.DeepEqual(base.dispatchedOps, tc.wantOps) {
							t.Fatalf("dispatchedOps = %v, want %v", base.dispatchedOps, tc.wantOps)
						}
						if mode.usesBatch && !reflect.DeepEqual(base.batchCapturedCounts, tc.wantBatchCt) {
							t.Fatalf("batchCapturedCounts = %v, want %v", base.batchCapturedCounts, tc.wantBatchCt)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestInstanceServiceListEvents_ReadBatchAndFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("happy_paths_pipelined_repeatable_read", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			ctx             context.Context
			projectRole     string
			wantBatchCounts []int
			wantBatchOps    [][]string
			wantBatchRTTs   int64
		}{
			{
				name:            "tenant_admin_2_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				wantBatchCounts: []int{1, 2},
				wantBatchOps: [][]string{
					{"GetInstanceAnyState"},
					{"ListInstanceEventsPage", "GetEnvironmentIDRolloutState"},
				},
				wantBatchRTTs: 2,
			},
			{
				name:            "superadmin_empty_role_2_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_sa", "", true),
				wantBatchCounts: []int{1, 2},
				wantBatchOps: [][]string{
					{"GetInstanceAnyState"},
					{"ListInstanceEventsPage", "GetEnvironmentIDRolloutState"},
				},
				wantBatchRTTs: 2,
			},
			{
				name:            "member_owner_3_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				projectRole:     authz.ProjectMember,
				wantBatchCounts: []int{1, 1, 2},
				wantBatchOps: [][]string{
					{"GetInstanceAnyState"},
					{"GetProjectMemberRole"},
					{"ListInstanceEventsPage", "GetEnvironmentIDRolloutState"},
				},
				wantBatchRTTs: 3,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []*InstanceEventPage
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.projectRole != "" {
							db.projectRole = tc.projectRole
							db.projectRolePresent = true
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						got, err := svc.ListEvents(tc.ctx, "ins_1", []string{"instance.updated"}, 10, "")
						if err != nil {
							t.Fatalf("ListEvents: %v", err)
						}
						if len(got.Items) != 2 {
							t.Fatalf("len(Items) = %d, want 2", len(got.Items))
						}
						if got.Items[0].Data["environment_id_status"] != "applied" || got.Items[0].Data["environment_id_pending"] != false {
							t.Fatalf("seq 20 should remain applied: %+v", got.Items[0].Data)
						}
						if got.Items[1].Data["environment_id_status"] != domain.EnvironmentIDConfirming || got.Items[1].Data["environment_id_pending"] != true {
							t.Fatalf("seq 10 <= resyncSeq 15 should be masked confirming: %+v", got.Items[1].Data)
						}
						if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
							t.Fatalf("expected 0 RW tx/RTT, got rwTx=%d rwRTT=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
						}
						if mode.usesBatch {
							if !reflect.DeepEqual(base.batchCapturedCounts, tc.wantBatchCounts) {
								t.Fatalf("batchCapturedCounts = %v, want %v", base.batchCapturedCounts, tc.wantBatchCounts)
							}
							if !reflect.DeepEqual(base.batchCapturedOps, tc.wantBatchOps) {
								t.Fatalf("batchCapturedOps = %v, want %v", base.batchCapturedOps, tc.wantBatchOps)
							}
							if base.readRTTs.Load() != tc.wantBatchRTTs {
								t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), tc.wantBatchRTTs)
							}
							lastScope := base.batchScopes[len(base.batchScopes)-1]
							if !lastScope.ReadOnly || !lastScope.RepeatableRead {
								t.Fatalf("Stage 3 scope = %+v, want ReadOnly+RepeatableRead", lastScope)
							}
						} else {
							lastScope := base.withScopeScopes[len(base.withScopeScopes)-1]
							if !lastScope.ReadOnly || !lastScope.RepeatableRead {
								t.Fatalf("Fallback Stage 3 scope = %+v, want ReadOnly+RepeatableRead", lastScope)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("pagination_and_pre_db_validation", func(t *testing.T) {
		t.Parallel()
		ctx := hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false)
		for _, mode := range instanceHotReadsStoreModes() {
			t.Run(mode.name+"/invalid_event_type_zero_queries", func(t *testing.T) {
				db := sampleHotReadFixture(now)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
				_, err := svc.ListEvents(ctx, "ins_1", []string{"bogus.event"}, 10, "")
				if errs.From(err).Code != errs.CodeInvalidArgument || db.queries.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("want pre-DB InvalidArgument with 0 queries, got err=%v queries=%d rtts=%d", err, db.queries.Load(), base.totalRTTs())
				}
			})
			t.Run(mode.name+"/invalid_page_token_zero_queries", func(t *testing.T) {
				db := sampleHotReadFixture(now)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
				_, err := svc.ListEvents(ctx, "ins_1", nil, 10, "not-valid-base64!")
				if errs.From(err).Code != errs.CodeInvalidArgument || db.queries.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("want pre-DB InvalidArgument with 0 queries, got err=%v queries=%d rtts=%d", err, db.queries.Load(), base.totalRTTs())
				}
			})
			t.Run(mode.name+"/non_int_cursor_zero_queries", func(t *testing.T) {
				db := sampleHotReadFixture(now)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
				tok := pagination.Encode(pagination.Cursor{ID: "abc"})
				_, err := svc.ListEvents(ctx, "ins_1", nil, 10, tok)
				if errs.From(err).Code != errs.CodeInvalidArgument || db.queries.Load() != 0 || base.totalRTTs() != 0 {
					t.Fatalf("want pre-DB InvalidArgument with 0 queries, got err=%v queries=%d rtts=%d", err, db.queries.Load(), base.totalRTTs())
				}
			})
			t.Run(mode.name+"/next_page_token", func(t *testing.T) {
				db := sampleHotReadFixture(now)
				st, _ := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
				got, err := svc.ListEvents(ctx, "ins_1", nil, 1, "")
				if err != nil {
					t.Fatalf("ListEvents pageSize=1: %v", err)
				}
				if len(got.Items) != 1 || got.NextPageToken == "" {
					t.Fatalf("got = %+v, want 1 item and non-empty NextPageToken", got)
				}
			})
		}
	})

	t.Run("zero_speculative_reads_before_auth_and_stage_errors", func(t *testing.T) {
		t.Parallel()
		stage1Err := errors.New("stage1 instance lookup failed")
		stage2Err := errors.New("stage2 role lookup failed")
		eventsErr := errors.New("stage3 events query failed")
		rolloutErr := errors.New("stage3 rollout query failed")

		cases := []struct {
			name     string
			ctx      context.Context
			mutate   func(*instanceHotReadsFakeDB)
			wantCode errs.Code
			wantErr  error
			wantSub  string
			wantOps  []string
		}{
			{
				name:     "stage1_missing_instance_0_dependent_queries",
				ctx:      hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:   func(db *instanceHotReadsFakeDB) { db.instance = nil },
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState"},
			},
			{
				name:    "stage1_db_error_0_dependent_queries",
				ctx:     hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:  func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetInstanceAnyState": stage1Err} },
				wantErr: stage1Err,
				wantOps: []string{"GetInstanceAnyState"},
			},
			{
				name:     "stage2_empty_role_0_role_and_0_events_queries",
				ctx:      hotReadCtx("tnt_1", "usr_owner", "", false),
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState"},
			},
			{
				name: "stage2_unauthorized_member_0_events_queries",
				ctx:  hotReadCtx("tnt_1", "usr_other", authz.Member, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.projectRole = authz.ProjectMember
					db.projectRolePresent = true
				},
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			},
			{
				name:    "stage2_role_db_error_0_events_queries",
				ctx:     hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:  func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetProjectMemberRole": stage2Err} },
				wantErr: stage2Err,
				wantOps: []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			},
			{
				name:    "stage3_events_error",
				ctx:     hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutate:  func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"ListInstanceEventsPage": eventsErr} },
				wantErr: eventsErr,
			},
			{
				name: "stage3_rollout_error",
				ctx:  hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.errByOp = map[string]error{"GetEnvironmentIDRolloutState": rolloutErr}
				},
				wantErr: rolloutErr,
			},
			{
				name: "malformed_event_json",
				ctx:  hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.events[0].Data = []byte(`{bad-json`)
				},
				wantSub: "decode event 20:",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.mutate != nil {
							tc.mutate(db)
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						_, err := svc.ListEvents(tc.ctx, "ins_1", nil, 10, "")
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if errors.Is(err, storetest.ErrBatchQueued) {
							t.Fatalf("sentinel leaked: %v", err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSub)
						}
						if tc.wantOps != nil && !reflect.DeepEqual(base.dispatchedOps, tc.wantOps) {
							t.Fatalf("dispatchedOps = %v, want %v", base.dispatchedOps, tc.wantOps)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestInstanceServiceListOperations_ReadBatchAndFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("happy_paths_matrix", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			ctx             context.Context
			projectRole     string
			wantBatchCounts []int
			wantOps         []string
			wantBatchRTTs   int64
		}{
			{
				name:            "tenant_admin_2_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				wantBatchCounts: []int{1, 1},
				wantOps:         []string{"GetInstanceAnyState", "ListInstanceOperationsPage"},
				wantBatchRTTs:   2,
			},
			{
				name:            "superadmin_empty_role_2_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_sa", "", true),
				wantBatchCounts: []int{1, 1},
				wantOps:         []string{"GetInstanceAnyState", "ListInstanceOperationsPage"},
				wantBatchRTTs:   2,
			},
			{
				name:            "member_owner_3_ro_rtts",
				ctx:             hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				projectRole:     authz.ProjectMember,
				wantBatchCounts: []int{1, 1, 1},
				wantOps:         []string{"GetInstanceAnyState", "GetProjectMemberRole", "ListInstanceOperationsPage"},
				wantBatchRTTs:   3,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []*OperationPage
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.projectRole != "" {
							db.projectRole = tc.projectRole
							db.projectRolePresent = true
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						got, err := svc.ListOperations(tc.ctx, "ins_1", 1, "")
						if err != nil {
							t.Fatalf("ListOperations: %v", err)
						}
						if len(got.Items) != 1 || got.Items[0].ID != "op_1" || got.NextPageToken == "" {
							t.Fatalf("got = %+v, want 1 item (op_1) with NextPageToken", got)
						}
						if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
							t.Fatalf("expected 0 RW tx/RTT, got rwTx=%d rwRTT=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
						}
						if !reflect.DeepEqual(base.dispatchedOps, tc.wantOps) {
							t.Fatalf("dispatchedOps = %v, want %v", base.dispatchedOps, tc.wantOps)
						}
						if mode.usesBatch {
							if !reflect.DeepEqual(base.batchCapturedCounts, tc.wantBatchCounts) {
								t.Fatalf("batchCapturedCounts = %v, want %v", base.batchCapturedCounts, tc.wantBatchCounts)
							}
							if base.readRTTs.Load() != tc.wantBatchRTTs {
								t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), tc.wantBatchRTTs)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("pre_db_validation_and_zero_speculative_guards", func(t *testing.T) {
		t.Parallel()
		stage1Err := errors.New("stage1 instance failed")
		stage2Err := errors.New("stage2 role failed")
		stage3Err := errors.New("stage3 ops query failed")

		cases := []struct {
			name      string
			ctx       context.Context
			pageToken string
			mutate    func(*instanceHotReadsFakeDB)
			wantCode  errs.Code
			wantErr   error
			wantOps   []string
		}{
			{
				name:      "invalid_page_token_before_db",
				ctx:       hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				pageToken: "!!!invalid!!!",
				wantCode:  errs.CodeInvalidArgument,
				wantOps:   nil,
			},
			{
				name:     "stage1_missing_instance_0_dependent_queries",
				ctx:      hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:   func(db *instanceHotReadsFakeDB) { db.instance = nil },
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState"},
			},
			{
				name:    "stage1_db_error_0_dependent_queries",
				ctx:     hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:  func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetInstanceAnyState": stage1Err} },
				wantErr: stage1Err,
				wantOps: []string{"GetInstanceAnyState"},
			},
			{
				name:     "stage2_empty_role_0_role_and_ops_queries",
				ctx:      hotReadCtx("tnt_1", "usr_owner", "", false),
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState"},
			},
			{
				name: "stage2_unauthorized_member_0_ops_queries",
				ctx:  hotReadCtx("tnt_1", "usr_other", authz.Member, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.projectRole = authz.ProjectMember
					db.projectRolePresent = true
				},
				wantCode: errs.CodeNotFound,
				wantOps:  []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			},
			{
				name:    "stage2_role_db_error_0_ops_queries",
				ctx:     hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutate:  func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetProjectMemberRole": stage2Err} },
				wantErr: stage2Err,
				wantOps: []string{"GetInstanceAnyState", "GetProjectMemberRole"},
			},
			{
				name: "stage3_ops_db_error",
				ctx:  hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutate: func(db *instanceHotReadsFakeDB) {
					db.errByOp = map[string]error{"ListInstanceOperationsPage": stage3Err}
				},
				wantErr: stage3Err,
				wantOps: []string{"GetInstanceAnyState", "ListInstanceOperationsPage"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.mutate != nil {
							tc.mutate(db)
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})

						_, err := svc.ListOperations(tc.ctx, "ins_1", 10, tc.pageToken)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if !reflect.DeepEqual(base.dispatchedOps, tc.wantOps) {
							t.Fatalf("dispatchedOps = %v, want %v", base.dispatchedOps, tc.wantOps)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestInstanceServiceLogs_ReadBatchAndAuditPreservation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("happy_paths_with_redaction_and_separate_rw_audit", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			ctx             context.Context
			redactSecrets   bool
			projectRole     string
			wantBatchCounts []int
			wantBatchOps    [][]string
			wantPreReadRTTs int64
		}{
			{
				name:            "tenant_admin_redacted",
				ctx:             hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				redactSecrets:   true,
				wantBatchCounts: []int{2},
				wantBatchOps:    [][]string{{"GetPlatformSettings", "GetInstance"}},
				wantPreReadRTTs: 1,
			},
			{
				name:            "superadmin_unredacted",
				ctx:             hotReadCtx("tnt_1", "usr_sa", "", true),
				redactSecrets:   false,
				wantBatchCounts: []int{2},
				wantBatchOps:    [][]string{{"GetPlatformSettings", "GetInstance"}},
				wantPreReadRTTs: 1,
			},
			{
				name:            "project_admin_member_redacted",
				ctx:             hotReadCtx("tnt_1", "usr_pa", authz.Member, false),
				redactSecrets:   true,
				projectRole:     authz.ProjectAdmin,
				wantBatchCounts: []int{2, 1},
				wantBatchOps:    [][]string{{"GetPlatformSettings", "GetInstance"}, {"GetProjectMemberRole"}},
				wantPreReadRTTs: 2,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []*InstanceLogs
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						db.platformSettings.InstanceLogs = fmt.Appendf(nil, `{"redact_secrets":%v}`, tc.redactSecrets)
						if tc.projectRole != "" {
							db.projectRole = tc.projectRole
							db.projectRolePresent = true
						}
						st, base := mode.make(db)
						reader := &stubRuntimeLogReader{
							tail: runtimeagent.LogTail{
								Lines:     []string{"boot ok", "token=sk-1234567890abcdefghijklmno"},
								Truncated: true,
							},
						}
						rec := audit.NewRecorder(clocktest.New(now))
						svc := NewInstanceService(st, rec, clocktest.New(now), nil, ConnectOptions{Logs: reader})

						tail := 50
						got, err := svc.Logs(tc.ctx, "ins_1", &tail)
						if err != nil {
							t.Fatalf("Logs: %v", err)
						}
						if reader.calls.Load() != 1 || reader.got.instID != "ins_1" || reader.got.tail != 50 {
							t.Fatalf("RuntimeLogs call = (%d, %q, %d), want (1, ins_1, 50)", reader.calls.Load(), reader.got.instID, reader.got.tail)
						}
						if tc.redactSecrets {
							if got.Redactions == nil || *got.Redactions < 1 {
								t.Fatalf("expected redactions >= 1, got %+v", got)
							}
							if strings.Contains(got.Lines[1], "sk-1234567890abcdefghijklmno") {
								t.Fatalf("secret not redacted in %q", got.Lines[1])
							}
						} else {
							if got.Redactions != nil {
								t.Fatalf("expected nil Redactions when disabled, got %+v", got.Redactions)
							}
							if got.Lines[1] != "token=sk-1234567890abcdefghijklmno" {
								t.Fatalf("unexpected line modification: %q", got.Lines[1])
							}
						}
						if len(db.auditExecs) != 1 {
							t.Fatalf("auditExecs = %d, want 1", len(db.auditExecs))
						}
						ae := db.auditExecs[0]
						if ae.Action != "getInstanceLogs" || ae.ResourceType != "instance" || ae.ResourceID != "ins_1" {
							t.Fatalf("audit entry = %+v", ae)
						}
						var params map[string]any
						if err := json.Unmarshal(ae.ParamsDigest, &params); err != nil {
							t.Fatalf("unmarshal audit params: %v", err)
						}
						if params["tail"] != float64(50) || params["lines"] != float64(2) {
							t.Fatalf("audit params = %+v", params)
						}
						if base.readWriteTxs.Load() != 1 {
							t.Fatalf("readWriteTxs = %d, want 1 (audit write only)", base.readWriteTxs.Load())
						}
						if mode.usesBatch {
							if !reflect.DeepEqual(base.batchCapturedCounts, tc.wantBatchCounts) {
								t.Fatalf("batchCapturedCounts = %v, want %v", base.batchCapturedCounts, tc.wantBatchCounts)
							}
							if !reflect.DeepEqual(base.batchCapturedOps, tc.wantBatchOps) {
								t.Fatalf("batchCapturedOps = %v, want %v", base.batchCapturedOps, tc.wantBatchOps)
							}
							if base.readRTTs.Load() != tc.wantPreReadRTTs {
								t.Fatalf("pre-read RO RTTs = %d, want %d", base.readRTTs.Load(), tc.wantPreReadRTTs)
							}
							if !base.batchScopes[0].ReadOnly || !base.batchScopes[0].RepeatableRead {
								t.Fatalf("Stage 1 scope = %+v, want ReadOnly+RepeatableRead", base.batchScopes[0])
							}
							if len(base.withScopeScopes) != 1 || base.withScopeScopes[0].ReadOnly {
								t.Fatalf("audit WithScope scopes = %+v, want 1 RW scope", base.withScopeScopes)
							}
						} else {
							if !base.withScopeScopes[0].ReadOnly || !base.withScopeScopes[0].RepeatableRead {
								t.Fatalf("Fallback Stage 1 scope = %+v, want ReadOnly+RepeatableRead", base.withScopeScopes[0])
							}
							last := base.withScopeScopes[len(base.withScopeScopes)-1]
							if last.ReadOnly {
								t.Fatalf("last fallback scope must be RW audit, got %+v", last)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("error_precedence_and_zero_side_effect_guards", func(t *testing.T) {
		t.Parallel()
		settingsErr := errors.New("platform settings query failed")
		instErr := errors.New("instance query failed")
		roleErr := errors.New("role query failed")
		runtimeErr := errors.New("agent unreachable")
		auditErr := errors.New("audit insert failed")

		zeroTail := 0
		hugeTail := MaxInstanceLogTail + 1

		cases := []struct {
			name             string
			ctx              context.Context
			tail             *int
			mutateDB         func(*instanceHotReadsFakeDB)
			noLogReader      bool
			runtimeErr       error
			wantCode         errs.Code
			wantErr          error
			wantSub          string
			wantRoleQueries  int
			wantRuntimeCalls int64
			wantAuditWrites  int
		}{
			{
				name:     "invalid_tail_zero_before_db",
				ctx:      hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				tail:     &zeroTail,
				wantCode: errs.CodeInvalidArgument,
			},
			{
				name:     "invalid_tail_over_max_before_db",
				ctx:      hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				tail:     &hugeTail,
				wantCode: errs.CodeInvalidArgument,
			},
			{
				name: "stage1_settings_error_beats_instance_error",
				ctx:  hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutateDB: func(db *instanceHotReadsFakeDB) {
					db.errByOp = map[string]error{
						"GetPlatformSettings": settingsErr,
						"GetInstance":         instErr,
					}
				},
				wantErr: settingsErr,
			},
			{
				name: "stage1_invalid_settings_json_beats_missing_instance",
				ctx:  hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutateDB: func(db *instanceHotReadsFakeDB) {
					db.platformSettings.InstanceLogs = []byte(`{bad`)
					db.instance = nil
				},
				wantSub: "parse instance log settings:",
			},
			{
				name:     "stage1_missing_instance_skips_role_runtime_audit",
				ctx:      hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutateDB: func(db *instanceHotReadsFakeDB) { db.instance = nil },
				wantCode: errs.CodeNotFound,
			},
			{
				name:     "stage2_empty_role_skips_role_query_runtime_audit",
				ctx:      hotReadCtx("tnt_1", "usr_owner", "", false),
				wantCode: errs.CodeNotFound,
			},
			{
				name: "stage2_owner_project_member_denied_logs",
				ctx:  hotReadCtx("tnt_1", "usr_owner", authz.Member, false),
				mutateDB: func(db *instanceHotReadsFakeDB) {
					db.projectRole = authz.ProjectMember
					db.projectRolePresent = true
				},
				wantCode:        errs.CodePermissionDenied,
				wantRoleQueries: 1,
			},
			{
				name: "stage2_non_owner_member_not_found",
				ctx:  hotReadCtx("tnt_1", "usr_other", authz.Member, false),
				mutateDB: func(db *instanceHotReadsFakeDB) {
					db.projectRole = authz.ProjectMember
					db.projectRolePresent = true
				},
				wantCode:        errs.CodeNotFound,
				wantRoleQueries: 1,
			},
			{
				name:            "stage2_role_db_error_propagates",
				ctx:             hotReadCtx("tnt_1", "usr_pa", authz.Member, false),
				mutateDB:        func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"GetProjectMemberRole": roleErr} },
				wantErr:         roleErr,
				wantRoleQueries: 1,
			},
			{
				name:     "non_running_instance_invalid_state",
				ctx:      hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutateDB: func(db *instanceHotReadsFakeDB) { db.instance.State = string(domain.StateStopped) },
				wantCode: errs.CodeInvalidState,
			},
			{
				name:        "nil_log_reader_unavailable",
				ctx:         hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				noLogReader: true,
				wantCode:    errs.CodeInstanceUnavailable,
			},
			{
				name:             "runtime_404_maps_to_invalid_state",
				ctx:              hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				runtimeErr:       &runtimeagent.StatusError{Code: http.StatusNotFound},
				wantCode:         errs.CodeInvalidState,
				wantRuntimeCalls: 1,
			},
			{
				name:             "runtime_error_maps_to_unavailable",
				ctx:              hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				runtimeErr:       runtimeErr,
				wantCode:         errs.CodeInstanceUnavailable,
				wantErr:          runtimeErr,
				wantRuntimeCalls: 1,
			},
			{
				name:             "audit_write_error_propagates",
				ctx:              hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false),
				mutateDB:         func(db *instanceHotReadsFakeDB) { db.errByOp = map[string]error{"InsertAuditLog": auditErr} },
				wantErr:          auditErr,
				wantRuntimeCalls: 1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range instanceHotReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleHotReadFixture(now)
						if tc.mutateDB != nil {
							tc.mutateDB(db)
						}
						st, base := mode.make(db)
						var conn ConnectOptions
						var reader *stubRuntimeLogReader
						if !tc.noLogReader {
							reader = &stubRuntimeLogReader{
								tail: runtimeagent.LogTail{Lines: []string{"ok"}},
								err:  tc.runtimeErr,
							}
							conn.Logs = reader
						}
						rec := audit.NewRecorder(clocktest.New(now))
						svc := NewInstanceService(st, rec, clocktest.New(now), nil, conn)

						_, err := svc.Logs(tc.ctx, "ins_1", tc.tail)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if errors.Is(err, storetest.ErrBatchQueued) {
							t.Fatalf("sentinel leaked: %v", err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSub)
						}
						roleCount := 0
						for _, op := range base.dispatchedOps {
							if op == "GetProjectMemberRole" {
								roleCount++
							}
						}
						if roleCount != tc.wantRoleQueries {
							t.Fatalf("GetProjectMemberRole count = %d, want %d (dispatched=%v)", roleCount, tc.wantRoleQueries, base.dispatchedOps)
						}
						if reader != nil && reader.calls.Load() != tc.wantRuntimeCalls {
							t.Fatalf("RuntimeLogs calls = %d, want %d", reader.calls.Load(), tc.wantRuntimeCalls)
						}
						if len(db.auditExecs) != tc.wantAuditWrites {
							t.Fatalf("audit writes = %d, want %d", len(db.auditExecs), tc.wantAuditWrites)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func runLegacyGetOperation(ctx context.Context, st Store, operationID string) (OperationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return OperationView{}, err
	}
	var (
		out  sqlc.Operation
		inst sqlc.AgentInstance
	)
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		op, qerr := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: sc.TenantID, ID: operationID})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return errs.NotFound("operation")
		}
		if qerr != nil {
			return qerr
		}
		foundInst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: op.InstanceID})
		if qerr != nil {
			return qerr
		}
		role, qerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: foundInst.TenantID, ProjectID: foundInst.ProjectID, UserID: p.UserID,
		})
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		if _, qerr := authz.CanInstance(p, role, foundInst.OwnerID == p.UserID); qerr != nil {
			return maskNotFoundAs(qerr, "operation")
		}
		out, inst = op, foundInst
		return nil
	})
	if err != nil {
		return OperationView{}, fmt.Errorf("get operation %s: %w", operationID, err)
	}
	view := newOperationView(out)
	view.InstanceName = inst.Name
	view.InstancePurged = inst.State == string(domain.StatePurged)
	return view, nil
}

func runLegacyListEvents(ctx context.Context, st Store, instanceID string, types []string, pageSize int) (*InstanceEventPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if types == nil {
		types = []string{}
	}
	size := pagination.PageSize(pageSize)
	page := &InstanceEventPage{Items: []InstanceEventView{}}
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		inst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: instanceID})
		if qerr != nil {
			return notFoundOr(qerr, "instance")
		}
		role, qerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
		})
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		if _, qerr := authz.CanInstance(p, role, inst.OwnerID == p.UserID); qerr != nil {
			return qerr
		}
		rows, qerr := q.ListInstanceEventsPage(ctx, sqlc.ListInstanceEventsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, Types: types, PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if qerr != nil {
			return qerr
		}
		rolloutState, qerr := q.GetEnvironmentIDRolloutState(ctx)
		if qerr != nil {
			return qerr
		}
		if len(rows) > size {
			rows = rows[:size]
		}
		for _, r := range rows {
			data := map[string]any{}
			if uerr := json.Unmarshal(r.Data, &data); uerr != nil {
				return uerr
			}
			if r.Type == "instance.updated" && (rolloutState.EnvironmentIDRollout != domain.EnvironmentIDRolloutComplete || r.Seq <= rolloutState.EnvironmentIDResyncSeq) {
				_, hasStatus := data["environment_id_status"]
				_, hasPending := data["environment_id_pending"]
				if hasStatus || hasPending {
					data["environment_id_status"] = domain.EnvironmentIDConfirming
					data["environment_id_pending"] = true
				}
			}
			page.Items = append(page.Items, InstanceEventView{Seq: r.Seq, Type: r.Type, Data: data, CreatedAt: r.CreatedAt.Time.UTC()})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func runLegacyListOperations(ctx context.Context, st Store, instanceID string, pageSize int) (*OperationPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs("", pageSize)
	if err != nil {
		return nil, err
	}
	page := &OperationPage{Items: []OperationView{}}
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		inst, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: instanceID})
		if qerr != nil {
			return notFoundOr(qerr, "instance")
		}
		role, qerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
		})
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		if _, qerr := authz.CanInstance(p, role, inst.OwnerID == p.UserID); qerr != nil {
			return qerr
		}
		rows, qerr := q.ListInstanceOperationsPage(ctx, sqlc.ListInstanceOperationsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if qerr != nil {
			return qerr
		}
		rows, page.NextPageToken = paginate(rows, size, func(r sqlc.Operation) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		page.Items = newOperationViews(rows)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func runLegacyLogs(ctx context.Context, st Store, rec *audit.Recorder, now time.Time, reader RuntimeLogReader, instanceID string, tail int) (*InstanceLogs, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var (
		inst     sqlc.AgentInstance
		settings domain.InstanceLogSettings
	)
	err = st.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var qerr error
		if settings, qerr = instanceLogSettings(ctx, q); qerr != nil {
			return qerr
		}
		inst, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if qerr != nil {
			return notFoundOr(qerr, "instance")
		}
		role, qerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
		})
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		admin, qerr := authz.CanInstance(p, role, inst.OwnerID == p.UserID)
		if qerr != nil {
			return qerr
		}
		if !admin {
			return errs.New(errs.CodePermissionDenied, "only project and tenant administrators can read instance logs")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	res, err := reader.RuntimeLogs(ctx, inst, tail)
	if err != nil {
		return nil, err
	}
	out := &InstanceLogs{Lines: res.Lines, Truncated: res.Truncated, CollectedAt: now}
	params := map[string]any{"tail": tail, "lines": len(out.Lines)}
	if settings.RedactSecrets {
		total := domain.RedactLines(out.Lines)
		out.Redactions = &total
		params["redactions"] = total
	}
	if err := st.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return rec.Record(ctx, q, audit.Entry{
			Action: "getInstanceLogs", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func BenchmarkInstanceHotReadsBatch(b *testing.B) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	adminCtx := hotReadCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false)
	memberCtx := hotReadCtx("tnt_1", "usr_owner", authz.Member, false)
	projectAdminCtx := hotReadCtx("tnt_1", "usr_pa", authz.Member, false)
	tail := 50

	type benchCase struct {
		name      string
		beforeTag string
		afterTag  string
		runBefore func(st Store, rec *audit.Recorder, reader RuntimeLogReader) error
		runAfter  func(svc *InstanceService) error
	}

	cases := []benchCase{
		{
			name:      "GetOperation_Admin",
			beforeTag: "Before_RW_WithScope_5RTTs",
			afterTag:  "After_RO_Batch_2RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyGetOperation(adminCtx, st, "op_1")
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.GetOperation(adminCtx, "op_1")
				return err
			},
		},
		{
			name:      "GetOperation_Member",
			beforeTag: "Before_RW_WithScope_5RTTs",
			afterTag:  "After_RO_Batch_3RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyGetOperation(memberCtx, st, "op_1")
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.GetOperation(memberCtx, "op_1")
				return err
			},
		},
		{
			name:      "ListEvents_Admin",
			beforeTag: "Before_RO_WithScope_6RTTs",
			afterTag:  "After_RO_Batch_2RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyListEvents(adminCtx, st, "ins_1", nil, 20)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.ListEvents(adminCtx, "ins_1", nil, 20, "")
				return err
			},
		},
		{
			name:      "ListEvents_Member",
			beforeTag: "Before_RO_WithScope_6RTTs",
			afterTag:  "After_RO_Batch_3RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyListEvents(memberCtx, st, "ins_1", nil, 20)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.ListEvents(memberCtx, "ins_1", nil, 20, "")
				return err
			},
		},
		{
			name:      "ListOperations_Admin",
			beforeTag: "Before_RO_WithScope_5RTTs",
			afterTag:  "After_RO_Batch_2RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyListOperations(adminCtx, st, "ins_1", 20)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.ListOperations(adminCtx, "ins_1", 20, "")
				return err
			},
		},
		{
			name:      "ListOperations_Member",
			beforeTag: "Before_RO_WithScope_5RTTs",
			afterTag:  "After_RO_Batch_3RTTs",
			runBefore: func(st Store, _ *audit.Recorder, _ RuntimeLogReader) error {
				_, err := runLegacyListOperations(memberCtx, st, "ins_1", 20)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.ListOperations(memberCtx, "ins_1", 20, "")
				return err
			},
		},
		{
			name:      "Logs_Admin",
			beforeTag: "Before_RW_WithScope_8RTTs_5PreRead",
			afterTag:  "After_RO_Batch_4RTTs_1PreRead",
			runBefore: func(st Store, rec *audit.Recorder, reader RuntimeLogReader) error {
				_, err := runLegacyLogs(adminCtx, st, rec, now, reader, "ins_1", tail)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.Logs(adminCtx, "ins_1", &tail)
				return err
			},
		},
		{
			name:      "Logs_ProjectAdmin",
			beforeTag: "Before_RW_WithScope_8RTTs_5PreRead",
			afterTag:  "After_RO_Batch_5RTTs_2PreRead",
			runBefore: func(st Store, rec *audit.Recorder, reader RuntimeLogReader) error {
				_, err := runLegacyLogs(projectAdminCtx, st, rec, now, reader, "ins_1", tail)
				return err
			},
			runAfter: func(svc *InstanceService) error {
				_, err := svc.Logs(projectAdminCtx, "ins_1", &tail)
				return err
			},
		},
	}

	for _, sc := range cases {
		b.Run(sc.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run(sc.beforeTag, func(b *testing.B) {
						db := sampleHotReadFixture(now)
						db.skipHistory = true
						st := &instanceHotReadsFallbackStore{
							instanceHotReadsBaseStore: instanceHotReadsBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						rec := audit.NewRecorder(clocktest.New(now))
						reader := &stubRuntimeLogReader{tail: runtimeagent.LogTail{Lines: []string{"line 1", "line 2"}}}
						b.ResetTimer()
						for b.Loop() {
							if err := sc.runBefore(st, rec, reader); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run(sc.afterTag, func(b *testing.B) {
						db := sampleHotReadFixture(now)
						db.skipHistory = true
						st := &instanceHotReadsBatchStore{
							instanceHotReadsBaseStore: instanceHotReadsBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						rec := audit.NewRecorder(clocktest.New(now))
						reader := &stubRuntimeLogReader{tail: runtimeagent.LogTail{Lines: []string{"line 1", "line 2"}}}
						svc := NewInstanceService(st, rec, clocktest.New(now), nil, ConnectOptions{Logs: reader})
						b.ResetTimer()
						for b.Loop() {
							if err := sc.runAfter(svc); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
