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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errUIReadsBatchQueued = errors.New("test: sqlc query queued into ui reads batch")

type uiReadsCapturedQuery struct {
	sql  string
	args []any
}

type uiReadsCaptureDBTX struct {
	queries []uiReadsCapturedQuery
}

func (c *uiReadsCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, uiReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errUIReadsBatchQueued
}

func (c *uiReadsCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, uiReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errUIReadsBatchQueued
}

func (c *uiReadsCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, uiReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return uiReadsCaptureRow{}
}

type uiReadsCaptureRow struct{}

func (uiReadsCaptureRow) Scan(_ ...any) error { return errUIReadsBatchQueued }

type uiReadsErrorRow struct{ err error }

func (r uiReadsErrorRow) Scan(_ ...any) error { return r.err }

type uiReadsStructRow[T any] struct {
	item T
	err  error
}

func (r uiReadsStructRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.item)
	if v.NumField() != len(dest) {
		return fmt.Errorf("struct row %T: got %d scan dests, want %d", r.item, len(dest), v.NumField())
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type uiReadsScalarRow[T any] struct {
	val T
	err error
}

func (r uiReadsScalarRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("scalar row %T: got %d scan dests, want 1", r.val, len(dest))
	}
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.val))
	return nil
}

type uiReadsStructRows[T any] struct {
	items   []T
	idx     int
	rowsErr error
}

func (*uiReadsStructRows[T]) Close()                                       {}
func (r *uiReadsStructRows[T]) Err() error                                 { return r.rowsErr }
func (*uiReadsStructRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*uiReadsStructRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*uiReadsStructRows[T]) RawValues() [][]byte                          { return nil }
func (*uiReadsStructRows[T]) Conn() *pgx.Conn                              { return nil }
func (*uiReadsStructRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*uiReadsStructRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *uiReadsStructRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *uiReadsStructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx-1])
	if v.NumField() != len(dest) {
		return fmt.Errorf("struct rows %T: got %d scan dests, want %d", r.items[r.idx-1], len(dest), v.NumField())
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type uiReadsScalarRows[T any] struct {
	items   []T
	idx     int
	rowsErr error
}

func (*uiReadsScalarRows[T]) Close()                                       {}
func (r *uiReadsScalarRows[T]) Err() error                                 { return r.rowsErr }
func (*uiReadsScalarRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*uiReadsScalarRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*uiReadsScalarRows[T]) RawValues() [][]byte                          { return nil }
func (*uiReadsScalarRows[T]) Conn() *pgx.Conn                              { return nil }
func (*uiReadsScalarRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*uiReadsScalarRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *uiReadsScalarRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *uiReadsScalarRows[T]) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("scalar rows %T: got %d scan dests, want 1", r.items[r.idx-1], len(dest))
	}
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.items[r.idx-1]))
	return nil
}

type uiReadsReplayDBTX struct {
	db       *uiReadsFakeDB
	captured []uiReadsCapturedQuery
	used     int
}

func (r *uiReadsReplayDBTX) nextCaptured() (uiReadsCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return uiReadsCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *uiReadsReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *uiReadsReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *uiReadsReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return uiReadsErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type uiReadsCountingDBTX struct {
	db     *uiReadsFakeDB
	onCall func()
}

func (c *uiReadsCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *uiReadsCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *uiReadsCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type uiReadsFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	// ProjectService.GetLLMBudget fixtures
	projects      map[string]sqlc.Project
	memberRoles   map[string]string // key: tenantID + ":" + projectID + ":" + userID
	budgets       map[string]sqlc.ProjectLlmBudget
	usageByKey    map[string]sqlc.GetProjectLLMUsageBudgetWindowRow
	budgetQueries []sqlc.GetProjectLLMBudgetParams
	usageQueries  []sqlc.GetProjectLLMUsageBudgetWindowParams

	// InstanceService.PreviewDelete fixtures
	instances     []sqlc.AgentInstance
	userRoles     []sqlc.ListProjectRolesOfUserRow
	classes       []sqlc.InstanceClass
	policies      []sqlc.LifecyclePolicy
	recoveries    map[string]bool
	activeOps     map[string]bool
	layersQueries []sqlc.ListLifecyclePolicyLayersParams

	// ProviderPolicyService.ListProviderRequests fixtures
	providerRequests     []sqlc.ProviderEnableRequest
	providerRequestCount int64
	listProviderReqArgs  []sqlc.ListProviderEnableRequestsParams
	countProviderReqArgs []sqlc.CountProviderEnableRequestsParams

	// EgressService.ListBlocks fixtures
	egressBlocks         []sqlc.EgressBlock
	listEgressBlocksArgs []sqlc.ListEgressBlocksParams

	// Error injection keyed by sqlc query name (e.g. "GetProject").
	errByQuery map[string]error

	queries    atomic.Int64
	queryNames []string
}

func uiReadsQueryName(sql string) string {
	if first, _, ok := strings.Cut(sql, "\n"); ok {
		name := strings.TrimSpace(strings.TrimPrefix(first, "-- name:"))
		if n, _, ok := strings.Cut(name, " "); ok {
			return n
		}
	}
	return sql
}

func (db *uiReadsFakeDB) record(sql string) string {
	db.queries.Add(1)
	name := uiReadsQueryName(sql)
	if !db.skipHistory {
		db.mu.Lock()
		db.queryNames = append(db.queryNames, name)
		db.mu.Unlock()
	}
	return name
}

func (db *uiReadsFakeDB) queryCount(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	n := 0
	for _, q := range db.queryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (db *uiReadsFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in UI read batch test")
}

func (db *uiReadsFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return uiReadsErrorRow{err: err}
	}
	name := db.record(query)
	if err := db.errByQuery[name]; err != nil {
		return uiReadsErrorRow{err: err}
	}
	switch name {
	case "GetProject":
		tenantID, projectID := args[0].(string), args[1].(string)
		p, ok := db.projects[tenantID+":"+projectID]
		if !ok {
			return uiReadsErrorRow{err: pgx.ErrNoRows}
		}
		return uiReadsStructRow[sqlc.Project]{item: p}
	case "GetProjectMemberRole":
		tenantID, projectID, userID := args[0].(string), args[1].(string), args[2].(string)
		role, ok := db.memberRoles[tenantID+":"+projectID+":"+userID]
		if !ok {
			return uiReadsErrorRow{err: pgx.ErrNoRows}
		}
		return uiReadsScalarRow[string]{val: role}
	case "GetProjectLLMBudget":
		p := sqlc.GetProjectLLMBudgetParams{TenantID: args[0].(string), ProjectID: args[1].(string)}
		if !db.skipHistory {
			db.mu.Lock()
			db.budgetQueries = append(db.budgetQueries, p)
			db.mu.Unlock()
		}
		b, ok := db.budgets[p.TenantID+":"+p.ProjectID]
		if !ok {
			return uiReadsErrorRow{err: pgx.ErrNoRows}
		}
		return uiReadsStructRow[sqlc.ProjectLlmBudget]{item: b}
	case "GetProjectLLMUsageBudgetWindow":
		p := sqlc.GetProjectLLMUsageBudgetWindowParams{
			DayStart:   args[0].(pgtype.Timestamptz),
			MonthStart: args[1].(pgtype.Timestamptz),
			TenantID:   args[2].(string),
			ProjectID:  args[3].(string),
			Before:     args[4].(pgtype.Timestamptz),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.usageQueries = append(db.usageQueries, p)
			db.mu.Unlock()
		}
		u := db.usageByKey[p.TenantID+":"+p.ProjectID]
		return uiReadsStructRow[sqlc.GetProjectLLMUsageBudgetWindowRow]{item: u}
	case "GetInstanceClassByKey":
		tenantID, key := args[0].(string), args[1].(string)
		for _, c := range db.classes {
			if c.TenantID == tenantID && c.Key == key {
				return uiReadsStructRow[sqlc.InstanceClass]{item: c}
			}
		}
		return uiReadsErrorRow{err: pgx.ErrNoRows}
	case "CountProviderEnableRequests":
		p := sqlc.CountProviderEnableRequestsParams{
			TenantID:    args[0].(string),
			ProjectID:   args[1].(pgtype.Text),
			RequestedBy: args[2].(pgtype.Text),
			Status:      args[3].(pgtype.Text),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.countProviderReqArgs = append(db.countProviderReqArgs, p)
			db.mu.Unlock()
		}
		return uiReadsScalarRow[int64]{val: db.providerRequestCount}
	default:
		return uiReadsErrorRow{err: fmt.Errorf("unexpected QueryRow %q", name)}
	}
}

func (db *uiReadsFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := db.record(query)
	if err := db.errByQuery[name]; err != nil {
		return nil, err
	}
	switch name {
	case "ListInstancesByIDs":
		tenantID := args[0].(string)
		ids := args[1].([]string)
		want := make(map[string]bool, len(ids))
		for _, id := range ids {
			want[id] = true
		}
		var out []sqlc.AgentInstance
		for _, inst := range db.instances {
			if inst.TenantID == tenantID && want[inst.ID] && inst.State != string(domain.StatePurged) {
				out = append(out, inst)
			}
		}
		return &uiReadsStructRows[sqlc.AgentInstance]{items: out}, nil
	case "ListProjectRolesOfUser":
		return &uiReadsStructRows[sqlc.ListProjectRolesOfUserRow]{items: append([]sqlc.ListProjectRolesOfUserRow(nil), db.userRoles...)}, nil
	case "ListInstanceClasses":
		tenantID := args[0].(string)
		var out []sqlc.InstanceClass
		for _, c := range db.classes {
			if c.TenantID == tenantID {
				out = append(out, c)
			}
		}
		return &uiReadsStructRows[sqlc.InstanceClass]{items: out}, nil
	case "ListLifecyclePolicies":
		tenantID := args[0].(string)
		var out []sqlc.LifecyclePolicy
		for _, pol := range db.policies {
			if pol.TenantID == tenantID {
				out = append(out, pol)
			}
		}
		return &uiReadsStructRows[sqlc.LifecyclePolicy]{items: out}, nil
	case "ListLifecyclePolicyLayers":
		p := sqlc.ListLifecyclePolicyLayersParams{
			TenantID:   args[0].(string),
			ProjectID:  args[1].(string),
			TargetID:   args[2].(string),
			ClassID:    args[3].(string),
			InstanceID: args[4].(string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.layersQueries = append(db.layersQueries, p)
			db.mu.Unlock()
		}
		var out []sqlc.LifecyclePolicy
		for _, pol := range db.policies {
			if pol.TenantID != p.TenantID {
				continue
			}
			switch pol.Level {
			case string(domain.PolicyTenant):
				if pol.ScopeID == p.TenantID {
					out = append(out, pol)
				}
			case string(domain.PolicyProject):
				if pol.ScopeID == p.ProjectID {
					out = append(out, pol)
				}
			case string(domain.PolicyTarget):
				if pol.ScopeID == p.TargetID {
					out = append(out, pol)
				}
			case string(domain.PolicyInstanceClass):
				if p.ClassID != "" && pol.ScopeID == p.ClassID {
					out = append(out, pol)
				}
			case string(domain.PolicyInstance):
				if pol.ScopeID == p.InstanceID {
					out = append(out, pol)
				}
			}
		}
		return &uiReadsStructRows[sqlc.LifecyclePolicy]{items: out}, nil
	case "ListInstanceRecoveriesByIDs":
		ids := args[1].([]string)
		var out []string
		for _, id := range ids {
			if db.recoveries[id] {
				out = append(out, id)
			}
		}
		return &uiReadsScalarRows[string]{items: out}, nil
	case "ListActiveOperationsByIDs":
		ids := args[1].([]string)
		var out []string
		for _, id := range ids {
			if db.activeOps[id] {
				out = append(out, id)
			}
		}
		return &uiReadsScalarRows[string]{items: out}, nil
	case "ListProviderEnableRequests":
		p := sqlc.ListProviderEnableRequestsParams{
			TenantID:        args[0].(string),
			ProjectID:       args[1].(pgtype.Text),
			RequestedBy:     args[2].(pgtype.Text),
			Status:          args[3].(pgtype.Text),
			BeforeCreatedAt: args[4].(pgtype.Timestamptz),
			BeforeID:        args[5].(pgtype.Text),
			PageLimit:       args[6].(int32),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listProviderReqArgs = append(db.listProviderReqArgs, p)
			db.mu.Unlock()
		}
		return &uiReadsStructRows[sqlc.ProviderEnableRequest]{items: append([]sqlc.ProviderEnableRequest(nil), db.providerRequests...)}, nil
	case "ListEgressBlocks":
		var visProjects []string
		if raw := args[6].([]string); raw != nil {
			visProjects = append([]string{}, raw...)
		}
		p := sqlc.ListEgressBlocksParams{
			TenantID:        args[0].(string),
			InstanceID:      args[1].(pgtype.Text),
			Host:            args[2].(pgtype.Text),
			Since:           args[3].(pgtype.Timestamptz),
			Until:           args[4].(pgtype.Timestamptz),
			VisibleOwner:    args[5].(pgtype.Text),
			VisibleProjects: visProjects,
			BeforeSeenAt:    args[7].(pgtype.Timestamptz),
			BeforeID:        args[8].(pgtype.Text),
			PageLimit:       args[9].(int32),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listEgressBlocksArgs = append(db.listEgressBlocksArgs, p)
			db.mu.Unlock()
		}
		return &uiReadsStructRows[sqlc.EgressBlock]{items: append([]sqlc.EgressBlock(nil), db.egressBlocks...)}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q", name)
	}
}

type uiReadsBaseStore struct {
	db          *uiReadsFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *uiReadsBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *uiReadsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *uiReadsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *uiReadsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// 1 RTT for pipelined BEGIN + set_config, 1 RTT per sequential query, 1 RTT for COMMIT.
	s.addRTT(1)
	err := fn(sqlc.New(&uiReadsCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *uiReadsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// store.WithScopeTx executes BEGIN (1 RTT) + set_config (1 RTT) + N queries + COMMIT (1 RTT).
	s.addRTT(2)
	err := fn(sqlc.New(&uiReadsCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

type uiReadsFallbackStore struct {
	uiReadsBaseStore
}

type uiReadsBatchStore struct {
	uiReadsBaseStore
}

func (s *uiReadsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &uiReadsCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errUIReadsBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &uiReadsReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type uiReadsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *uiReadsFakeDB) (Store, *uiReadsBaseStore)
}

func uiReadsStoreModes() []uiReadsStoreMode {
	return []uiReadsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *uiReadsFakeDB) (Store, *uiReadsBaseStore) {
				st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db}}
				return st, &st.uiReadsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *uiReadsFakeDB) (Store, *uiReadsBaseStore) {
				st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db}}
				return st, &st.uiReadsBaseStore
			},
		},
	}
}

func uiReadsCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func uiReadsMustNumeric(t testing.TB, raw string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(raw); err != nil {
		t.Fatalf("scan numeric %q: %v", raw, err)
	}
	return n
}

func uiReadsInt64Ptr(v int64) *int64 { return &v }

func TestUIReadsBatch_GetLLMBudget_ParityAndShortCircuits(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_budget"
		projectID = "prj_budget"
		userID    = "usr_member"
	)
	updatedAt := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)

	makeDB := func(withBudget bool, withRole bool) *uiReadsFakeDB {
		db := &uiReadsFakeDB{
			projects: map[string]sqlc.Project{
				tenantID + ":" + projectID: {ID: projectID, TenantID: tenantID, Name: "Core"},
			},
			memberRoles: map[string]string{},
			budgets:     map[string]sqlc.ProjectLlmBudget{},
			usageByKey: map[string]sqlc.GetProjectLLMUsageBudgetWindowRow{
				tenantID + ":" + projectID: {
					UsdDaily:    12.34,
					UsdMonthly:  123.45,
					TokensDaily: 98765,
				},
			},
		}
		if withRole {
			db.memberRoles[tenantID+":"+projectID+":"+userID] = authz.ProjectMember
		}
		if withBudget {
			db.budgets[tenantID+":"+projectID] = sqlc.ProjectLlmBudget{
				ProjectID:         projectID,
				TenantID:          tenantID,
				BudgetUsdDaily:    uiReadsMustNumeric(t, "50.0000"),
				BudgetUsdMonthly:  uiReadsMustNumeric(t, "500.0000"),
				BudgetTokensDaily: pgtype.Int8{Int64: 1_000_000, Valid: true},
				UpdatedAt:         ts(updatedAt),
			}
		}
		return db
	}

	t.Run("budget_set_parity_2RTTs", func(t *testing.T) {
		t.Parallel()
		var results []ProjectLLMBudgetView
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(true, true)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				got, err := svc.GetLLMBudget(uiReadsCtx(tenantID, userID, authz.Member, false), projectID)
				if err != nil {
					t.Fatalf("GetLLMBudget: %v", err)
				}
				if got.ProjectID != projectID {
					t.Fatalf("ProjectID = %q, want %q", got.ProjectID, projectID)
				}
				if got.BudgetUSDDaily == nil || *got.BudgetUSDDaily != 50 || got.BudgetUSDMonthly == nil || *got.BudgetUSDMonthly != 500 {
					t.Fatalf("unexpected USD budgets: %+v", got)
				}
				if got.BudgetTokensDaily == nil || *got.BudgetTokensDaily != 1_000_000 {
					t.Fatalf("unexpected token budget: %+v", got)
				}
				if got.UpdatedAt == nil || !got.UpdatedAt.Equal(updatedAt) {
					t.Fatalf("UpdatedAt = %v, want %v", got.UpdatedAt, updatedAt)
				}
				if got.UsageUSDDaily != 12.34 || got.UsageUSDMonthly != 123.45 || got.UsageTokensDaily != 98765 {
					t.Fatalf("unexpected usage: %+v", got)
				}
				if len(db.budgetQueries) != 1 || db.budgetQueries[0].TenantID != tenantID || db.budgetQueries[0].ProjectID != projectID {
					t.Fatalf("unexpected budget query params: %+v", db.budgetQueries)
				}
				if len(db.usageQueries) != 1 || db.usageQueries[0].TenantID != tenantID || db.usageQueries[0].ProjectID != projectID {
					t.Fatalf("unexpected usage query params: %+v", db.usageQueries)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 {
						t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{2, 2}) {
						t.Fatalf("batchStepCounts = %v, want [2 2]", base.batchStepCounts)
					}
					wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
					for i, sc := range base.batchScopes {
						if sc != wantScope {
							t.Fatalf("batchScopes[%d] = %+v, want %+v", i, sc, wantScope)
						}
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("budget_unset_err_no_rows_returns_usage", func(t *testing.T) {
		t.Parallel()
		var results []ProjectLLMBudgetView
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(false, true)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				got, err := svc.GetLLMBudget(uiReadsCtx(tenantID, userID, authz.Member, false), projectID)
				if err != nil {
					t.Fatalf("GetLLMBudget unset budget: %v", err)
				}
				if got.ProjectID != projectID {
					t.Fatalf("ProjectID = %q, want %q", got.ProjectID, projectID)
				}
				if got.BudgetUSDDaily != nil || got.BudgetUSDMonthly != nil || got.BudgetTokensDaily != nil || got.UpdatedAt != nil {
					t.Fatalf("expected nil budget fields when unset, got %+v", got)
				}
				if got.UsageUSDDaily != 12.34 || got.UsageUSDMonthly != 123.45 || got.UsageTokensDaily != 98765 {
					t.Fatalf("expected usage populated when budget unset, got %+v", got)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("missing_project_short_circuits_before_stage2", func(t *testing.T) {
		t.Parallel()
		var errMsgs []string
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(true, true)
				delete(db.projects, tenantID+":"+projectID)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				got, err := svc.GetLLMBudget(uiReadsCtx(tenantID, userID, authz.Member, false), projectID)
				if err == nil {
					t.Fatalf("expected NotFound error, got %+v", got)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if !strings.HasPrefix(err.Error(), "project "+projectID+": ") {
					t.Fatalf("error %q missing project prefix", err.Error())
				}
				if db.queryCount("GetProjectLLMBudget") != 0 || db.queryCount("GetProjectLLMUsageBudgetWindow") != 0 {
					t.Fatalf("expected 0 stage-2 queries on missing project, got %v", db.queryNames)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("unauthorized_member_short_circuits_before_stage2", func(t *testing.T) {
		t.Parallel()
		var errMsgs []string
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(true, false)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				_, err := svc.GetLLMBudget(uiReadsCtx(tenantID, userID, authz.Member, false), projectID)
				if err == nil {
					t.Fatal("expected authz error for non-member")
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if db.queryCount("GetProjectLLMBudget") != 0 || db.queryCount("GetProjectLLMUsageBudgetWindow") != 0 {
					t.Fatalf("expected 0 stage-2 queries on unauthorized member, got %v", db.queryNames)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("tenant_admin_without_project_role_allowed", func(t *testing.T) {
		t.Parallel()
		var results []ProjectLLMBudgetView
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(true, false)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				got, err := svc.GetLLMBudget(uiReadsCtx(tenantID, "usr_admin", authz.TenantAdmin, false), projectID)
				if err != nil {
					t.Fatalf("GetLLMBudget tenant_admin: %v", err)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("non_err_no_rows_errors_propagate_and_short_circuit", func(t *testing.T) {
		t.Parallel()
		roleErr := errors.New("role lookup timeout")
		budgetErr := errors.New("budget lookup failed")
		usageErr := errors.New("usage query failed")

		cases := []struct {
			name             string
			failQuery        string
			wantErr          error
			wantStage2Counts int
		}{
			{name: "role_db_error", failQuery: "GetProjectMemberRole", wantErr: roleErr, wantStage2Counts: 0},
			{name: "budget_db_error", failQuery: "GetProjectLLMBudget", wantErr: budgetErr, wantStage2Counts: 1},
			{name: "usage_db_error", failQuery: "GetProjectLLMUsageBudgetWindow", wantErr: usageErr, wantStage2Counts: 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range uiReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeDB(true, true)
						db.errByQuery = map[string]error{tc.failQuery: tc.wantErr}
						st, _ := mode.make(db)
						svc := NewProjectService(st, nil, nil, nil)

						_, err := svc.GetLLMBudget(uiReadsCtx(tenantID, userID, authz.Member, false), projectID)
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if errors.Is(err, errUIReadsBatchQueued) {
							t.Fatalf("capture sentinel leaked: %v", err)
						}
						if tc.wantStage2Counts == 0 && (db.queryCount("GetProjectLLMBudget") != 0 || db.queryCount("GetProjectLLMUsageBudgetWindow") != 0) {
							t.Fatalf("stage 2 should not run on stage 1 error, got %v", db.queryNames)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})

	t.Run("missing_scope_zero_queries", func(t *testing.T) {
		t.Parallel()
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeDB(true, true)
				st, base := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				_, err := svc.GetLLMBudget(context.Background(), projectID)
				if err == nil {
					t.Fatal("expected missing scope error")
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 DB/store calls, got queries=%d batch=%d withScope=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
			})
		}
	})
}

func makeUIReadsPreviewDeleteDB(tenantID, userID string) *uiReadsFakeDB {
	return &uiReadsFakeDB{
		instances: []sqlc.AgentInstance{
			{
				ID: "ins_1", TenantID: tenantID, ProjectID: "prj_1", OwnerID: userID,
				Name: "alpha", State: string(domain.StateRunning), InstanceClass: "cls-a", TargetID: text("tgt_1"),
			},
			{
				ID: "ins_2", TenantID: tenantID, ProjectID: "prj_1", OwnerID: userID,
				Name: "beta", State: string(domain.StateStopped), InstanceClass: "cls-b", TargetID: text("tgt_zero"),
			},
			{
				ID: "ins_3", TenantID: tenantID, ProjectID: "prj_2", OwnerID: userID,
				Name: "gamma", State: string(domain.StateDeletePending), InstanceClass: "cls-a", TargetID: text("tgt_1"),
			},
			{
				ID: "ins_4", TenantID: tenantID, ProjectID: "prj_1", OwnerID: userID,
				Name: "delta", State: string(domain.StateArchived), InstanceClass: "cls-a", TargetID: text("tgt_1"),
			},
			{
				ID: "ins_other", TenantID: tenantID, ProjectID: "prj_1", OwnerID: "usr_other",
				Name: "foreign", State: string(domain.StateRunning), InstanceClass: "cls-a", TargetID: text("tgt_1"),
			},
		},
		userRoles: []sqlc.ListProjectRolesOfUserRow{
			{ProjectID: "prj_1", Role: authz.ProjectMember},
			{ProjectID: "prj_2", Role: authz.ProjectAdmin},
		},
		classes: []sqlc.InstanceClass{
			{ID: "ic_a", TenantID: tenantID, Key: "cls-a", Name: "Class A"},
			{ID: "ic_b", TenantID: tenantID, Key: "cls-b", Name: "Class B"},
		},
		policies: []sqlc.LifecyclePolicy{
			{
				ID: "lp_tnt", TenantID: tenantID, Level: string(domain.PolicyTenant), ScopeID: tenantID,
				Settings: domain.LifecycleSettings{DeletionGraceHours: uiReadsInt64Ptr(48)}.JSON(),
			},
			{
				ID: "lp_cls_a", TenantID: tenantID, Level: string(domain.PolicyInstanceClass), ScopeID: "ic_a",
				Settings: domain.LifecycleSettings{DeletionGraceHours: uiReadsInt64Ptr(12)}.JSON(),
			},
			{
				ID: "lp_tgt_zero", TenantID: tenantID, Level: string(domain.PolicyTarget), ScopeID: "tgt_zero",
				Settings: domain.LifecycleSettings{DeletionGraceHours: uiReadsInt64Ptr(0)}.JSON(),
			},
		},
		recoveries: map[string]bool{"ins_2": true, "ins_3": true},
		activeOps:  map[string]bool{"ins_1": true},
	}
}

func TestUIReadsBatch_PreviewDelete_ParityAndShortCircuits(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_preview"
		userID   = "usr_preview"
	)

	t.Run("zero_instances_short_circuits_at_stage1", func(t *testing.T) {
		t.Parallel()
		var results []*InstanceDeletePreview
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsPreviewDeleteDB(tenantID, userID)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

				got, err := svc.PreviewDelete(uiReadsCtx(tenantID, userID, authz.Member, false), []string{"ins_missing"}, false)
				if err != nil {
					t.Fatalf("PreviewDelete: %v", err)
				}
				if got == nil || len(got.Items) != 0 {
					t.Fatalf("expected empty items, got %+v", got)
				}
				if db.queries.Load() != 1 || db.queryCount("ListInstancesByIDs") != 1 {
					t.Fatalf("expected only ListInstancesByIDs, got %v", db.queryNames)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("zero_authorized_short_circuits_at_stage2", func(t *testing.T) {
		t.Parallel()
		var results []*InstanceDeletePreview
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsPreviewDeleteDB(tenantID, userID)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

				got, err := svc.PreviewDelete(uiReadsCtx(tenantID, userID, authz.Member, false), []string{"ins_other"}, false)
				if err != nil {
					t.Fatalf("PreviewDelete: %v", err)
				}
				if got == nil || len(got.Items) != 0 {
					t.Fatalf("expected empty items for unauthorized instance, got %+v", got)
				}
				if db.queries.Load() != 2 || db.queryCount("ListInstancesByIDs") != 1 || db.queryCount("ListProjectRolesOfUser") != 1 {
					t.Fatalf("expected only instances + roles queries, got %v", db.queryNames)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("batchCalls=%d rtts=%d, want 2/2", base.batchCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("force_true_skips_lifecycle_3RTTs", func(t *testing.T) {
		t.Parallel()
		var results []*InstanceDeletePreview
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsPreviewDeleteDB(tenantID, userID)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

				got, err := svc.PreviewDelete(
					uiReadsCtx(tenantID, userID, authz.TenantAdmin, false),
					[]string{"ins_3", "ins_2", "ins_1", "ins_4"},
					true,
				)
				if err != nil {
					t.Fatalf("PreviewDelete force=true: %v", err)
				}
				if db.queryCount("ListInstanceClasses") != 0 || db.queryCount("ListLifecyclePolicies") != 0 ||
					db.queryCount("GetInstanceClassByKey") != 0 || db.queryCount("ListLifecyclePolicyLayers") != 0 {
					t.Fatalf("force=true must skip all lifecycle queries, got %v", db.queryNames)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 3 || base.rtts.Load() != 3 {
						t.Fatalf("batchCalls=%d rtts=%d, want 3/3", base.batchCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 1, 2}) {
						t.Fatalf("batchStepCounts = %v, want [1 1 2]", base.batchStepCounts)
					}
				} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 6 {
					t.Fatalf("fallback withScopeCalls=%d rtts=%d, want 1/6", base.withScopeCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("single_policy_instance_class_found_and_missing", func(t *testing.T) {
		t.Parallel()
		for _, missingClass := range []bool{false, true} {
			name := "class_found"
			if missingClass {
				name = "class_missing_err_no_rows"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var results []*InstanceDeletePreview
				for _, mode := range uiReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeUIReadsPreviewDeleteDB(tenantID, userID)
						if missingClass {
							db.classes = nil
						}
						st, base := mode.make(db)
						svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

						// ins_4 is archived (no policy needed), ins_1 is running (needPolicyCount == 1).
						got, err := svc.PreviewDelete(
							uiReadsCtx(tenantID, userID, authz.Member, false),
							[]string{"ins_4", "ins_1"},
							false,
						)
						if err != nil {
							t.Fatalf("PreviewDelete single policy: %v", err)
						}
						if db.queryCount("GetInstanceClassByKey") != 1 || db.queryCount("ListLifecyclePolicyLayers") != 1 {
							t.Fatalf("expected single-instance class->layers path, got %v", db.queryNames)
						}
						if db.queryCount("ListInstanceClasses") != 0 || db.queryCount("ListLifecyclePolicies") != 0 {
							t.Fatalf("single policy must not call tenant-wide loaders, got %v", db.queryNames)
						}
						if len(db.layersQueries) != 1 {
							t.Fatalf("expected 1 layers query, got %d", len(db.layersQueries))
						}
						if missingClass && db.layersQueries[0].ClassID != "" {
							t.Fatalf("expected empty ClassID when class missing, got %q", db.layersQueries[0].ClassID)
						}
						if !missingClass && db.layersQueries[0].ClassID != "ic_a" {
							t.Fatalf("expected ClassID ic_a, got %q", db.layersQueries[0].ClassID)
						}
						if mode.usesBatch {
							if base.batchCalls.Load() != 5 || base.rtts.Load() != 5 {
								t.Fatalf("batchCalls=%d rtts=%d, want 5/5", base.batchCalls.Load(), base.rtts.Load())
							}
							if !reflect.DeepEqual(base.batchStepCounts, []int{1, 1, 1, 1, 2}) {
								t.Fatalf("batchStepCounts = %v, want [1 1 1 1 2]", base.batchStepCounts)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("multi_policy_instances_4RTTs_parity", func(t *testing.T) {
		t.Parallel()
		var results []*InstanceDeletePreview
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsPreviewDeleteDB(tenantID, userID)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

				got, err := svc.PreviewDelete(
					uiReadsCtx(tenantID, userID, authz.Member, false),
					[]string{"ins_missing", "ins_4", "ins_3", "ins_2", "ins_1", "ins_other", "ins_2"},
					false,
				)
				if err != nil {
					t.Fatalf("PreviewDelete multi: %v", err)
				}
				if len(got.Items) != 4 {
					t.Fatalf("len(Items) = %d, want 4: %+v", len(got.Items), got.Items)
				}
				// Exact deduplicated input order: ins_4, ins_3, ins_2, ins_1 (ins_missing & ins_other omitted).
				wantOrder := []string{"ins_4", "ins_3", "ins_2", "ins_1"}
				for i, id := range wantOrder {
					if got.Items[i].InstanceID != id {
						t.Fatalf("Items[%d].InstanceID = %q, want %q", i, got.Items[i].InstanceID, id)
					}
				}
				if got.ImmediatePurgeCount != 1 || got.RecoveryProtectedCount != 1 || got.IneligibleCount != 2 {
					t.Fatalf("unexpected counts: %+v", got)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 4 || base.rtts.Load() != 4 {
						t.Fatalf("batchCalls=%d rtts=%d, want 4/4", base.batchCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{1, 1, 2, 2}) {
						t.Fatalf("batchStepCounts = %v, want [1 1 2 2]", base.batchStepCounts)
					}
				} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 8 {
					t.Fatalf("fallback withScopeCalls=%d rtts=%d, want 1/8", base.withScopeCalls.Load(), base.rtts.Load())
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("validation_before_db", func(t *testing.T) {
		t.Parallel()
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsPreviewDeleteDB(tenantID, userID)
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

				if _, err := svc.PreviewDelete(uiReadsCtx(tenantID, userID, authz.Member, false), nil, false); err == nil {
					t.Fatal("expected error for empty instance_ids")
				}
				if _, err := svc.PreviewDelete(uiReadsCtx(tenantID, userID, authz.Member, false), []string{"  "}, false); err == nil {
					t.Fatal("expected error for blank instance_id")
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 DB calls on validation failure, got queries=%d", db.queries.Load())
				}
			})
		}
	})
}

func makeUIReadsProviderRequestsDB(tenantID, projectID, userID string, now time.Time) *uiReadsFakeDB {
	return &uiReadsFakeDB{
		projects: map[string]sqlc.Project{
			tenantID + ":" + projectID: {ID: projectID, TenantID: tenantID, Name: "Core"},
		},
		memberRoles: map[string]string{
			tenantID + ":" + projectID + ":" + userID: authz.ProjectMember,
		},
		providerRequests: []sqlc.ProviderEnableRequest{
			{
				ID:            "preq_2",
				TenantID:      tenantID,
				ProjectID:     projectID,
				RequestedBy:   userID,
				Driver:        domain.ProviderDriverClaudeAgent,
				RequestedMode: domain.ProviderRequestModeGateway,
				Reason:        "Need Claude",
				Status:        domain.ProviderRequestStatusPending,
				CreatedAt:     ts(now),
				UpdatedAt:     ts(now),
			},
			{
				ID:            "preq_1",
				TenantID:      tenantID,
				ProjectID:     projectID,
				RequestedBy:   userID,
				Driver:        domain.ProviderDriverCodex,
				RequestedMode: domain.ProviderRequestModeGateway,
				Reason:        "Need Codex",
				Status:        domain.ProviderRequestStatusPending,
				CreatedAt:     ts(now.Add(-time.Minute)),
				UpdatedAt:     ts(now.Add(-time.Minute)),
			},
		},
		providerRequestCount: 7,
	}
}

func TestUIReadsBatch_ListProviderRequests_ParityAndShortCircuits(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_preq"
		projectID = "prj_preq"
		memberID  = "usr_member"
		adminID   = "usr_admin"
	)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	validToken := pagination.Encode(pagination.Cursor{CreatedAt: now.Add(time.Hour).UTC().Format(time.RFC3339Nano), ID: "preq_99"})

	t.Run("pre_db_validation_order", func(t *testing.T) {
		t.Parallel()
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsProviderRequestsDB(tenantID, projectID, memberID, now)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://example.com")

				// 1. status validated before pageToken and TenantRead (missing ctx).
				_, err := svc.ListProviderRequests(context.Background(), ProviderRequestListInput{
					Status:    "invalid_status",
					PageToken: "not-a-valid-token",
				})
				if err == nil || errs.From(err).Code != errs.CodeInvalidArgument || errs.From(err).Details["field"] != "status" {
					t.Fatalf("expected invalid status first, got %v", err)
				}

				// 2. pageToken validated before TenantRead (missing ctx).
				_, err = svc.ListProviderRequests(context.Background(), ProviderRequestListInput{
					Status:    domain.ProviderRequestStatusPending,
					PageToken: "not-a-valid-token",
				})
				if err == nil || errs.From(err).Code != errs.CodeInvalidArgument || !strings.Contains(err.Error(), "page_token") {
					t.Fatalf("expected invalid page_token second, got %v", err)
				}

				// 3. TenantRead validated before DB.
				_, err = svc.ListProviderRequests(uiReadsCtx(tenantID, memberID, "", false), ProviderRequestListInput{
					Status: domain.ProviderRequestStatusPending,
				})
				if err == nil || errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("expected TenantRead failure third, got %v", err)
				}

				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 DB/store calls on pre-DB validation failure, got queries=%d", db.queries.Load())
				}
			})
		}
	})

	t.Run("admin_no_project_without_total_1RTT", func(t *testing.T) {
		t.Parallel()
		var results []*ProviderRequestPage
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsProviderRequestsDB(tenantID, projectID, memberID, now)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://example.com")

				got, err := svc.ListProviderRequests(uiReadsCtx(tenantID, adminID, authz.TenantAdmin, false), ProviderRequestListInput{
					Status:       domain.ProviderRequestStatusPending,
					PageSize:     1,
					PageToken:    validToken,
					IncludeTotal: false,
				})
				if err != nil {
					t.Fatalf("ListProviderRequests: %v", err)
				}
				if got.Total != nil {
					t.Fatalf("expected nil Total when IncludeTotal=false, got %v", *got.Total)
				}
				if len(got.Items) != 1 || got.NextPageToken == "" {
					t.Fatalf("expected paginated 1 item with NextPageToken, got %+v", got)
				}
				if db.queryCount("CountProviderEnableRequests") != 0 || db.queryCount("GetProject") != 0 {
					t.Fatalf("unexpected queries: %v", db.queryNames)
				}
				if len(db.listProviderReqArgs) != 1 || db.listProviderReqArgs[0].RequestedBy.Valid {
					t.Fatalf("admin should not filter RequestedBy: %+v", db.listProviderReqArgs)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchCalls=%d rtts=%d steps=%v, want 1/1/[1]", base.batchCalls.Load(), base.rtts.Load(), base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("admin_no_project_with_total_1RTT", func(t *testing.T) {
		t.Parallel()
		var results []*ProviderRequestPage
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsProviderRequestsDB(tenantID, projectID, memberID, now)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://example.com")

				got, err := svc.ListProviderRequests(uiReadsCtx(tenantID, adminID, authz.TenantAdmin, false), ProviderRequestListInput{
					Status:       domain.ProviderRequestStatusPending,
					PageSize:     1,
					PageToken:    validToken,
					IncludeTotal: true,
				})
				if err != nil {
					t.Fatalf("ListProviderRequests: %v", err)
				}
				if got.Total == nil || *got.Total != 7 {
					t.Fatalf("Total = %v, want 7", got.Total)
				}
				if len(db.listProviderReqArgs) != 1 || !db.listProviderReqArgs[0].BeforeCreatedAt.Valid || db.listProviderReqArgs[0].RequestedBy.Valid {
					t.Fatalf("unexpected list args: %+v", db.listProviderReqArgs)
				}
				if len(db.countProviderReqArgs) != 1 || db.countProviderReqArgs[0].RequestedBy.Valid || db.countProviderReqArgs[0].ProjectID.Valid {
					t.Fatalf("unexpected count args: %+v", db.countProviderReqArgs)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
						t.Fatalf("batchCalls=%d rtts=%d steps=%v, want 1/1/[2]", base.batchCalls.Load(), base.rtts.Load(), base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("member_with_project_and_total_2RTTs_requested_by_scoped", func(t *testing.T) {
		t.Parallel()
		var results []*ProviderRequestPage
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsProviderRequestsDB(tenantID, projectID, memberID, now)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://example.com")

				got, err := svc.ListProviderRequests(uiReadsCtx(tenantID, memberID, authz.Member, false), ProviderRequestListInput{
					ProjectID:    projectID,
					Status:       domain.ProviderRequestStatusPending,
					PageSize:     10,
					IncludeTotal: true,
				})
				if err != nil {
					t.Fatalf("ListProviderRequests member: %v", err)
				}
				if got.Total == nil || *got.Total != 7 || len(got.Items) != 2 {
					t.Fatalf("unexpected page: %+v", got)
				}
				if len(db.listProviderReqArgs) != 1 || db.listProviderReqArgs[0].RequestedBy != text(memberID) || db.listProviderReqArgs[0].ProjectID != text(projectID) {
					t.Fatalf("member list args must scope RequestedBy & ProjectID: %+v", db.listProviderReqArgs)
				}
				if len(db.countProviderReqArgs) != 1 || db.countProviderReqArgs[0].RequestedBy != text(memberID) || db.countProviderReqArgs[0].ProjectID != text(projectID) {
					t.Fatalf("member count args must scope RequestedBy & ProjectID: %+v", db.countProviderReqArgs)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 || !reflect.DeepEqual(base.batchStepCounts, []int{2, 2}) {
						t.Fatalf("batchCalls=%d rtts=%d steps=%v, want 2/2/[2 2]", base.batchCalls.Load(), base.rtts.Load(), base.batchStepCounts)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("project_missing_or_unauthorized_short_circuits_before_data", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			dropProject bool
			dropRole    bool
			roleErr     error
		}{
			{name: "missing_project", dropProject: true},
			{name: "unauthorized_member", dropRole: true},
			{name: "role_query_error", roleErr: errors.New("role lookup failed")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range uiReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeUIReadsProviderRequestsDB(tenantID, projectID, memberID, now)
						if tc.dropProject {
							delete(db.projects, tenantID+":"+projectID)
						}
						if tc.dropRole {
							delete(db.memberRoles, tenantID+":"+projectID+":"+memberID)
						}
						if tc.roleErr != nil {
							db.errByQuery = map[string]error{"GetProjectMemberRole": tc.roleErr}
						}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://example.com")

						_, err := svc.ListProviderRequests(uiReadsCtx(tenantID, memberID, authz.Member, false), ProviderRequestListInput{
							ProjectID:    projectID,
							IncludeTotal: true,
						})
						if err == nil {
							t.Fatal("expected error")
						}
						if tc.roleErr != nil && !errors.Is(err, tc.roleErr) {
							t.Fatalf("err = %v, want %v", err, tc.roleErr)
						}
						if tc.roleErr == nil && errs.From(err).Code != errs.CodeNotFound {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
						}
						if db.queryCount("ListProviderEnableRequests") != 0 || db.queryCount("CountProviderEnableRequests") != 0 {
							t.Fatalf("expected 0 data queries on project visibility failure, got %v", db.queryNames)
						}
						if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
							t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func makeUIReadsEgressBlocksDB(tenantID, userID string, now time.Time) *uiReadsFakeDB {
	return &uiReadsFakeDB{
		userRoles: []sqlc.ListProjectRolesOfUserRow{
			{ProjectID: "prj_admin_1", Role: authz.ProjectAdmin},
			{ProjectID: "prj_member_1", Role: authz.ProjectMember},
			{ProjectID: "prj_admin_2", Role: authz.ProjectAdmin},
		},
		egressBlocks: []sqlc.EgressBlock{
			{
				ID:          "eb_2",
				TenantID:    tenantID,
				ProjectID:   "prj_admin_1",
				InstanceID:  "ins_1",
				OwnerID:     userID,
				Host:        "blocked.example.com",
				Addr:        "203.0.113.10",
				Port:        443,
				Reason:      "denied_by_policy",
				Count:       3,
				FirstSeenAt: ts(now.Add(-time.Hour)),
				LastSeenAt:  ts(now),
				CreatedAt:   ts(now.Add(-time.Hour)),
				UpdatedAt:   ts(now),
			},
			{
				ID:          "eb_1",
				TenantID:    tenantID,
				ProjectID:   "prj_member_1",
				InstanceID:  "ins_2",
				OwnerID:     userID,
				Host:        "other.example.com",
				Addr:        "203.0.113.11",
				Port:        80,
				Reason:      "denied_by_policy",
				Count:       1,
				FirstSeenAt: ts(now.Add(-2 * time.Hour)),
				LastSeenAt:  ts(now.Add(-time.Minute)),
				CreatedAt:   ts(now.Add(-2 * time.Hour)),
				UpdatedAt:   ts(now.Add(-time.Minute)),
			},
		},
	}
}

func TestUIReadsBatch_ListBlocks_ParityAndShortCircuits(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_egress"
		adminID  = "usr_admin"
		memberID = "usr_member"
	)
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	t.Run("admin_1RTT_skips_roles", func(t *testing.T) {
		t.Parallel()
		var results []*EgressBlockPage
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsEgressBlocksDB(tenantID, adminID, now)
				st, base := mode.make(db)
				svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)

				got, err := svc.ListBlocks(uiReadsCtx(tenantID, adminID, authz.TenantAdmin, false), EgressBlockFilter{Host: "blocked.example.com"}, 1, "")
				if err != nil {
					t.Fatalf("ListBlocks admin: %v", err)
				}
				if len(got.Items) != 1 || got.NextPageToken == "" {
					t.Fatalf("unexpected page: %+v", got)
				}
				if db.queryCount("ListProjectRolesOfUser") != 0 || db.queryCount("ListEgressBlocks") != 1 {
					t.Fatalf("unexpected queries: %v", db.queryNames)
				}
				if len(db.listEgressBlocksArgs) != 1 {
					t.Fatalf("expected 1 ListEgressBlocks call, got %d", len(db.listEgressBlocksArgs))
				}
				arg := db.listEgressBlocksArgs[0]
				if arg.VisibleOwner.Valid {
					t.Fatalf("admin VisibleOwner should be NULL, got %+v", arg.VisibleOwner)
				}
				if arg.VisibleProjects == nil || len(arg.VisibleProjects) != 0 {
					t.Fatalf("admin VisibleProjects should be non-nil empty slice, got %#v", arg.VisibleProjects)
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchCalls=%d rtts=%d steps=%v, want 1/1/[1]", base.batchCalls.Load(), base.rtts.Load(), base.batchStepCounts)
					}
					if gotScope := base.batchScopes[0]; gotScope != (store.Scope{TenantID: tenantID, UserID: adminID, ReadOnly: true}) {
						t.Fatalf("scope = %+v", gotScope)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("non_admin_2RTTs_filters_project_admin_and_sets_visible_owner", func(t *testing.T) {
		t.Parallel()
		for _, noAdminProjects := range []bool{false, true} {
			name := "with_admin_projects"
			if noAdminProjects {
				name = "without_admin_projects_non_nil_slice"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var results []*EgressBlockPage
				for _, mode := range uiReadsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeUIReadsEgressBlocksDB(tenantID, memberID, now)
						if noAdminProjects {
							db.userRoles = []sqlc.ListProjectRolesOfUserRow{
								{ProjectID: "prj_member_only", Role: authz.ProjectMember},
							}
						}
						st, base := mode.make(db)
						svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)

						got, err := svc.ListBlocks(uiReadsCtx(tenantID, memberID, authz.Member, false), EgressBlockFilter{}, 10, "")
						if err != nil {
							t.Fatalf("ListBlocks member: %v", err)
						}
						if db.queryCount("ListProjectRolesOfUser") != 1 || db.queryCount("ListEgressBlocks") != 1 {
							t.Fatalf("unexpected queries: %v", db.queryNames)
						}
						arg := db.listEgressBlocksArgs[0]
						if !arg.VisibleOwner.Valid || arg.VisibleOwner.String != memberID {
							t.Fatalf("VisibleOwner = %+v, want valid %q", arg.VisibleOwner, memberID)
						}
						if arg.VisibleProjects == nil {
							t.Fatal("VisibleProjects MUST be non-nil []string{}")
						}
						wantProjects := []string{"prj_admin_1", "prj_admin_2"}
						if noAdminProjects {
							wantProjects = []string{}
						}
						if !reflect.DeepEqual(arg.VisibleProjects, wantProjects) {
							t.Fatalf("VisibleProjects = %#v, want %#v", arg.VisibleProjects, wantProjects)
						}
						if mode.usesBatch {
							if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 || !reflect.DeepEqual(base.batchStepCounts, []int{1, 1}) {
								t.Fatalf("batchCalls=%d rtts=%d steps=%v, want 2/2/[1 1]", base.batchCalls.Load(), base.rtts.Load(), base.batchStepCounts)
							}
						}
						results = append(results, got)
					})
				}
				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("non_admin_stage1_error_skips_blocks_query", func(t *testing.T) {
		t.Parallel()
		rolesErr := errors.New("roles db error")
		var errMsgs []string
		for _, mode := range uiReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeUIReadsEgressBlocksDB(tenantID, memberID, now)
				db.errByQuery = map[string]error{"ListProjectRolesOfUser": rolesErr}
				st, base := mode.make(db)
				svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)

				_, err := svc.ListBlocks(uiReadsCtx(tenantID, memberID, authz.Member, false), EgressBlockFilter{}, 10, "")
				if !errors.Is(err, rolesErr) {
					t.Fatalf("err = %v, want %v", err, rolesErr)
				}
				if db.queryCount("ListEgressBlocks") != 0 {
					t.Fatalf("ListEgressBlocks must not run on stage 1 error, got %v", db.queryNames)
				}
				if mode.usesBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})
}

// Legacy pre-batch reference implementations used strictly to benchmark Before vs After
// with identical pre/post-processing under 5ms simulated RTT.
func legacyGetLLMBudget(ctx context.Context, s *ProjectService, projectID string) (ProjectLLMBudgetView, error) {
	var out ProjectLLMBudgetView
	now := time.Now().UTC()
	dayStart, monthStart := utcBudgetWindowStarts(now)
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		out.ProjectID = p.ID
		b, err := q.GetProjectLLMBudget(ctx, sqlc.GetProjectLLMBudgetParams{TenantID: p.TenantID, ProjectID: p.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			out.BudgetUSDDaily = numericOptFloat64(b.BudgetUsdDaily)
			out.BudgetUSDMonthly = numericOptFloat64(b.BudgetUsdMonthly)
			out.BudgetTokensDaily = int8OptPtr(b.BudgetTokensDaily)
			out.UpdatedAt = utcTimePtr(b.UpdatedAt)
		}
		usage, err := q.GetProjectLLMUsageBudgetWindow(ctx, sqlc.GetProjectLLMUsageBudgetWindowParams{
			DayStart:   dayStart,
			MonthStart: monthStart,
			TenantID:   p.TenantID,
			ProjectID:  p.ID,
		})
		if err != nil {
			return err
		}
		out.UsageUSDDaily = usage.UsdDaily
		out.UsageUSDMonthly = usage.UsdMonthly
		out.UsageTokensDaily = usage.TokensDaily
		return nil
	})
	return out, err
}

func legacyListProviderRequests(ctx context.Context, s *ProviderPolicyService, in ProviderRequestListInput) (*ProviderRequestPage, error) {
	status, err := domain.ValidateProviderRequestStatus(in.Status)
	if err != nil {
		return nil, invalidArgument("status", err)
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(in.ProjectID)
	requestedByFilter := ""
	if authz.CanTenant(p, authz.AgentManage) != nil {
		requestedByFilter = p.UserID
	}
	var rows []sqlc.ProviderEnableRequest
	page := &ProviderRequestPage{Items: []ProviderEnableRequestView{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
		}
		rows, err = q.ListProviderEnableRequests(ctx, sqlc.ListProviderEnableRequestsParams{
			TenantID:        sc.TenantID,
			ProjectID:       optText(projectID),
			RequestedBy:     optText(requestedByFilter),
			Status:          optText(status),
			BeforeCreatedAt: beforeAt,
			BeforeID:        beforeID,
			PageLimit:       pageLimit(size),
		})
		if err != nil {
			return err
		}
		rows, page.NextPageToken = paginate(rows, size, func(r sqlc.ProviderEnableRequest) (time.Time, string) {
			return r.CreatedAt.Time, r.ID
		})
		if in.IncludeTotal {
			total, err := q.CountProviderEnableRequests(ctx, sqlc.CountProviderEnableRequestsParams{
				TenantID:    sc.TenantID,
				ProjectID:   optText(projectID),
				RequestedBy: optText(requestedByFilter),
				Status:      optText(status),
			})
			if err != nil {
				return err
			}
			page.Total = &total
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list provider requests: %w", err)
	}
	page.Items = make([]ProviderEnableRequestView, len(rows))
	for i, r := range rows {
		page.Items[i] = newProviderEnableRequestView(r)
	}
	return page, nil
}

func legacyListBlocks(ctx context.Context, s *EgressService, f EgressBlockFilter, pageSize int, pageToken string) (*EgressBlockPage, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.EgressBlock
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		arg := sqlc.ListEgressBlocksParams{
			TenantID: sc.TenantID, InstanceID: optText(f.InstanceID), Host: optText(f.Host),
			Since: optTime(f.Since), Until: optTime(f.Until), VisibleProjects: []string{},
			BeforeSeenAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		}
		if authz.CanTenant(p, authz.InstanceListAll) != nil {
			arg.VisibleOwner = text(p.UserID)
			roles, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
			if err != nil {
				return err
			}
			for _, r := range roles {
				if r.Role == authz.ProjectAdmin {
					arg.VisibleProjects = append(arg.VisibleProjects, r.ProjectID)
				}
			}
		}
		rows, err = q.ListEgressBlocks(ctx, arg)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list egress blocks: %w", err)
	}
	rows, next := paginate(rows, size, func(r sqlc.EgressBlock) (time.Time, string) { return r.LastSeenAt.Time, r.ID })
	return &EgressBlockPage{Items: newEgressBlockViews(rows), NextPageToken: next}, nil
}

func BenchmarkUIReadsBatch(b *testing.B) {
	const (
		rttDelay  = 5 * time.Millisecond
		tenantID  = "tnt_bench"
		projectID = "prj_bench"
		userID    = "usr_bench"
	)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	reportMetrics := func(b *testing.B, db *uiReadsFakeDB, base *uiReadsBaseStore) {
		b.Helper()
		b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(base.withScopeCalls.Load()+base.batchCalls.Load())/float64(b.N), "txs/op")
	}

	// 1. ProjectService.GetLLMBudget (7 -> 2 RTTs)
	b.Run("GetLLMBudget/5msRTT", func(b *testing.B) {
		newDB := func() *uiReadsFakeDB {
			return &uiReadsFakeDB{
				skipHistory: true,
				projects:    map[string]sqlc.Project{tenantID + ":" + projectID: {ID: projectID, TenantID: tenantID, Name: "Bench"}},
				memberRoles: map[string]string{tenantID + ":" + projectID + ":" + userID: authz.ProjectMember},
				budgets: map[string]sqlc.ProjectLlmBudget{
					tenantID + ":" + projectID: {
						ProjectID:         projectID,
						TenantID:          tenantID,
						BudgetUsdDaily:    uiReadsMustNumeric(b, "50.0000"),
						BudgetUsdMonthly:  uiReadsMustNumeric(b, "500.0000"),
						BudgetTokensDaily: pgtype.Int8{Int64: 1_000_000, Valid: true},
						UpdatedAt:         ts(now),
					},
				},
				usageByKey: map[string]sqlc.GetProjectLLMUsageBudgetWindowRow{
					tenantID + ":" + projectID: {UsdDaily: 10.5, UsdMonthly: 120.25, TokensDaily: 42000},
				},
			}
		}
		ctx := uiReadsCtx(tenantID, userID, authz.Member, false)

		b.Run("Before_WithScopeTx_7RTTs", func(b *testing.B) {
			db := newDB()
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := legacyGetLLMBudget(ctx, svc, projectID); err != nil {
					b.Fatalf("legacyGetLLMBudget: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
			db := newDB()
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := svc.GetLLMBudget(ctx, projectID); err != nil {
					b.Fatalf("GetLLMBudget: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	// 2. InstanceService.PreviewDelete (multi: 8 -> 4 RTTs, force: 6 -> 3 RTTs)
	b.Run("PreviewDelete_Multi/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.Member, false)
		ids := []string{"ins_4", "ins_3", "ins_2", "ins_1"}

		b.Run("Before_WithScope_8RTTs", func(b *testing.B) {
			db := makeUIReadsPreviewDeleteDB(tenantID, userID)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
			b.ResetTimer()
			for range b.N {
				if _, err := svc.PreviewDelete(ctx, ids, false); err != nil {
					b.Fatalf("PreviewDelete fallback: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_4RTTs", func(b *testing.B) {
			db := makeUIReadsPreviewDeleteDB(tenantID, userID)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
			b.ResetTimer()
			for range b.N {
				if _, err := svc.PreviewDelete(ctx, ids, false); err != nil {
					b.Fatalf("PreviewDelete batch: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	b.Run("PreviewDelete_Force/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.TenantAdmin, false)
		ids := []string{"ins_4", "ins_3", "ins_2", "ins_1"}

		b.Run("Before_WithScope_6RTTs", func(b *testing.B) {
			db := makeUIReadsPreviewDeleteDB(tenantID, userID)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
			b.ResetTimer()
			for range b.N {
				if _, err := svc.PreviewDelete(ctx, ids, true); err != nil {
					b.Fatalf("PreviewDelete force fallback: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_3RTTs", func(b *testing.B) {
			db := makeUIReadsPreviewDeleteDB(tenantID, userID)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{})
			b.ResetTimer()
			for range b.N {
				if _, err := svc.PreviewDelete(ctx, ids, true); err != nil {
					b.Fatalf("PreviewDelete force batch: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	// 3. ProviderPolicyService.ListProviderRequests (with project+total: 6 -> 2 RTTs, no project+total: 4 -> 1 RTT)
	b.Run("ListProviderRequests_WithProjectTotal/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.Member, false)
		in := ProviderRequestListInput{
			ProjectID:    projectID,
			Status:       domain.ProviderRequestStatusPending,
			PageSize:     20,
			IncludeTotal: true,
		}

		b.Run("Before_WithScope_6RTTs", func(b *testing.B) {
			db := makeUIReadsProviderRequestsDB(tenantID, projectID, userID, now)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProviderPolicyService(st, nil, true, "https://example.com")
			b.ResetTimer()
			for range b.N {
				if _, err := legacyListProviderRequests(ctx, svc, in); err != nil {
					b.Fatalf("legacyListProviderRequests: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
			db := makeUIReadsProviderRequestsDB(tenantID, projectID, userID, now)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProviderPolicyService(st, nil, true, "https://example.com")
			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListProviderRequests(ctx, in); err != nil {
					b.Fatalf("ListProviderRequests: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	b.Run("ListProviderRequests_NoProjectTotal/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.TenantAdmin, false)
		in := ProviderRequestListInput{
			Status:       domain.ProviderRequestStatusPending,
			PageSize:     20,
			IncludeTotal: true,
		}

		b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
			db := makeUIReadsProviderRequestsDB(tenantID, projectID, userID, now)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProviderPolicyService(st, nil, true, "https://example.com")
			b.ResetTimer()
			for range b.N {
				if _, err := legacyListProviderRequests(ctx, svc, in); err != nil {
					b.Fatalf("legacyListProviderRequests: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeUIReadsProviderRequestsDB(tenantID, projectID, userID, now)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewProviderPolicyService(st, nil, true, "https://example.com")
			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListProviderRequests(ctx, in); err != nil {
					b.Fatalf("ListProviderRequests: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	// 4. EgressService.ListBlocks (admin: 3 -> 1 RTT, non-admin: 4 -> 2 RTTs)
	b.Run("ListBlocks_Admin/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.TenantAdmin, false)

		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := makeUIReadsEgressBlocksDB(tenantID, userID, now)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := legacyListBlocks(ctx, svc, EgressBlockFilter{}, 20, ""); err != nil {
					b.Fatalf("legacyListBlocks admin: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeUIReadsEgressBlocksDB(tenantID, userID, now)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListBlocks(ctx, EgressBlockFilter{}, 20, ""); err != nil {
					b.Fatalf("ListBlocks admin: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})

	b.Run("ListBlocks_NonAdmin/5msRTT", func(b *testing.B) {
		ctx := uiReadsCtx(tenantID, userID, authz.Member, false)

		b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
			db := makeUIReadsEgressBlocksDB(tenantID, userID, now)
			db.skipHistory = true
			st := &uiReadsFallbackStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := legacyListBlocks(ctx, svc, EgressBlockFilter{}, 20, ""); err != nil {
					b.Fatalf("legacyListBlocks member: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})

		b.Run("After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
			db := makeUIReadsEgressBlocksDB(tenantID, userID, now)
			db.skipHistory = true
			st := &uiReadsBatchStore{uiReadsBaseStore: uiReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewEgressService(st, nil, clocktest.New(now), nil, nil, nil, nil)
			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListBlocks(ctx, EgressBlockFilter{}, 20, ""); err != nil {
					b.Fatalf("ListBlocks member: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, db, &st.uiReadsBaseStore)
		})
	})
}
