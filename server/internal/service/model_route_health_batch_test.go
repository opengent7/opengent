package service

import (
	"context"
	"encoding/json"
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errRouteHealthBatchQueued = errors.New("test: sqlc query queued into model route health read batch")

type routeHealthCapturedQuery struct {
	sql  string
	args []any
}

type routeHealthCaptureDBTX struct {
	queries []routeHealthCapturedQuery
}

func (c *routeHealthCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, routeHealthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errRouteHealthBatchQueued
}

func (c *routeHealthCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, routeHealthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errRouteHealthBatchQueued
}

func (c *routeHealthCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, routeHealthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return routeHealthCaptureRow{}
}

type routeHealthCaptureRow struct{}

func (routeHealthCaptureRow) Scan(_ ...any) error { return errRouteHealthBatchQueued }

type routeHealthReplayDBTX struct {
	db       *routeHealthBatchFakeDB
	captured []routeHealthCapturedQuery
	used     int
}

func (r *routeHealthReplayDBTX) nextCaptured() (routeHealthCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return routeHealthCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *routeHealthReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *routeHealthReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *routeHealthReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type routeHealthCountingDBTX struct {
	db     *routeHealthBatchFakeDB
	onCall func()
}

func (c *routeHealthCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *routeHealthCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *routeHealthCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type routeHealthStructRow[T any] struct {
	val T
}

func (r routeHealthStructRow[T]) Scan(dest ...any) error {
	return scanFlattenedStructFields(r.val, dest...)
}

func scanFlattenedStructFields(v any, dest ...any) error {
	vals := flattenStructValues(reflect.ValueOf(v))
	if len(dest) != len(vals) {
		return fmt.Errorf("scan dest len %d != flattened struct %T field count %d", len(dest), v, len(vals))
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer {
			return fmt.Errorf("dest[%d] is not pointer", i)
		}
		dv.Elem().Set(vals[i])
	}
	return nil
}

func flattenStructValues(rv reflect.Value) []reflect.Value {
	var out []reflect.Value
	rt := rv.Type()
	for i := range rv.NumField() {
		f := rv.Field(i)
		sf := rt.Field(i)
		if sf.Type == reflect.TypeFor[sqlc.ModelRouteGroup]() {
			out = append(out, flattenStructValues(f)...)
			continue
		}
		out = append(out, f)
	}
	return out
}

type routeHealthBatchFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	groups    []sqlc.ModelRouteGroup
	revisions []sqlc.ModelRouteRevision
	providers []sqlc.ListModelRouteProvidersRow
	accounts  []sqlc.ListModelRouteAccountsForHealthRow
	catalog   []sqlc.ListModelRouteCatalogEntriesRow
	plugins   []sqlc.ListTenantModelGatewayPluginStatesRow

	getGroupWithRevErr error
	getGroupErr        error
	getRevErr          error
	listGroupsErr      error
	listRevsErr        error
	listProvidersErr   error
	listAccountsErr    error
	listCatalogErr     error
	listPluginsErr     error

	capturedSQLs    map[string]string
	queryOrder      []string
	lastProviderIDs map[string][]string

	queries       atomic.Int64
	pluginQueries atomic.Int64
}

func (d *routeHealthBatchFakeDB) recordQuery(name, sql string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queryOrder = append(d.queryOrder, name)
	if d.capturedSQLs == nil {
		d.capturedSQLs = make(map[string]string)
	}
	d.capturedSQLs[name] = sql
}

func (d *routeHealthBatchFakeDB) recordProviderIDs(name string, ids []string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastProviderIDs == nil {
		d.lastProviderIDs = make(map[string][]string)
	}
	d.lastProviderIDs[name] = slices.Clone(ids)
}

func (d *routeHealthBatchFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *routeHealthBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetModelRouteGroupWithPublishedRevision :one"):
		d.recordQuery("GetModelRouteGroupWithPublishedRevision", sql)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetModelRouteGroupWithPublishedRevision args=%d want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.getGroupWithRevErr
		groups := slices.Clone(d.groups)
		revs := slices.Clone(d.revisions)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, g := range groups {
			if g.TenantID != tenantID || g.ID != id {
				continue
			}
			row := sqlc.GetModelRouteGroupWithPublishedRevisionRow{
				ModelRouteGroup: g,
			}
			if g.PublishedRevisionID.Valid {
				for _, r := range revs {
					if r.TenantID == g.TenantID && r.RouteGroupID == g.ID && r.ID == g.PublishedRevisionID.String {
						row.RevisionID = pgtype.Text{String: r.ID, Valid: true}
						row.RevisionNo = pgtype.Int4{Int32: r.RevisionNo, Valid: true}
						row.RevisionStrategySnapshot = r.StrategySnapshot
						row.RevisionMembersSnapshot = r.MembersSnapshot
						break
					}
				}
			}
			return routeHealthStructRow[sqlc.GetModelRouteGroupWithPublishedRevisionRow]{val: row}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelRouteGroup :one"):
		d.recordQuery("GetModelRouteGroup", sql)
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.getGroupErr
		groups := slices.Clone(d.groups)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, g := range groups {
			if g.TenantID == tenantID && g.ID == id {
				return routeHealthStructRow[sqlc.ModelRouteGroup]{val: g}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelRouteRevision :one"):
		d.recordQuery("GetModelRouteRevision", sql)
		tenantID, _ := args[0].(string)
		groupID, _ := args[1].(string)
		revID, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.getRevErr
		revs := slices.Clone(d.revisions)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, r := range revs {
			if r.TenantID == tenantID && r.RouteGroupID == groupID && r.ID == revID {
				return routeHealthStructRow[sqlc.ModelRouteRevision]{val: r}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (d *routeHealthBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListAllModelRouteGroups :many"):
		d.recordQuery("ListAllModelRouteGroups", sql)
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.listGroupsErr
		groups := slices.Clone(d.groups)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelRouteGroup
		for _, g := range groups {
			if g.TenantID == tenantID {
				out = append(out, g)
			}
		}
		return &structRows[sqlc.ModelRouteGroup]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListPublishedModelRouteRevisions :many"):
		d.recordQuery("ListPublishedModelRouteRevisions", sql)
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.listRevsErr
		groups := slices.Clone(d.groups)
		revs := slices.Clone(d.revisions)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		pubRevIDs := map[string]struct{}{}
		for _, g := range groups {
			if g.TenantID == tenantID && g.Status == domain.RouteGroupPublished && g.PublishedRevisionID.Valid {
				pubRevIDs[g.PublishedRevisionID.String] = struct{}{}
			}
		}
		var out []sqlc.ModelRouteRevision
		for _, r := range revs {
			if r.TenantID == tenantID {
				if _, ok := pubRevIDs[r.ID]; ok {
					out = append(out, r)
				}
			}
		}
		return &structRows[sqlc.ModelRouteRevision]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelRouteProviders :many"):
		d.recordQuery("ListModelRouteProviders", sql)
		pids, _ := args[1].([]string)
		d.recordProviderIDs("ListModelRouteProviders", pids)
		d.mu.Lock()
		qErr := d.listProvidersErr
		providers := slices.Clone(d.providers)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelRouteProvidersRow
		for _, p := range providers {
			if slices.Contains(pids, p.ID) {
				out = append(out, p)
			}
		}
		return &structRows[sqlc.ListModelRouteProvidersRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelRouteAccountsForHealth :many"):
		d.recordQuery("ListModelRouteAccountsForHealth", sql)
		pids, _ := args[1].([]string)
		d.recordProviderIDs("ListModelRouteAccountsForHealth", pids)
		d.mu.Lock()
		qErr := d.listAccountsErr
		accounts := slices.Clone(d.accounts)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelRouteAccountsForHealthRow
		for _, a := range accounts {
			if slices.Contains(pids, a.ProviderID) {
				out = append(out, a)
			}
		}
		return &structRows[sqlc.ListModelRouteAccountsForHealthRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelRouteCatalogEntries :many"):
		d.recordQuery("ListModelRouteCatalogEntries", sql)
		pids, _ := args[1].([]string)
		d.recordProviderIDs("ListModelRouteCatalogEntries", pids)
		d.mu.Lock()
		qErr := d.listCatalogErr
		entries := slices.Clone(d.catalog)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelRouteCatalogEntriesRow
		for _, e := range entries {
			if slices.Contains(pids, e.ProviderID) {
				out = append(out, e)
			}
		}
		return &structRows[sqlc.ListModelRouteCatalogEntriesRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantModelGatewayPluginStates :many"):
		d.recordQuery("ListTenantModelGatewayPluginStates", sql)
		d.pluginQueries.Add(1)
		d.mu.Lock()
		qErr := d.listPluginsErr
		plugins := slices.Clone(d.plugins)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &structRows[sqlc.ListTenantModelGatewayPluginStatesRow]{rows: plugins, idx: -1}, nil

	default:
		d.queries.Add(1)
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

type routeHealthBatchBaseStore struct {
	db          *routeHealthBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	txs            atomic.Int64
	rtts           atomic.Int64
}

func (s *routeHealthBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *routeHealthBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *routeHealthBatchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&routeHealthCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *routeHealthBatchBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&routeHealthCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *routeHealthBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type routeHealthBatchFallbackStore struct {
	routeHealthBatchBaseStore
}

type routeHealthBatchStore struct {
	routeHealthBatchBaseStore
}

func (s *routeHealthBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &routeHealthCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errRouteHealthBatchQueued) {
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

	s.txs.Add(1)
	s.addRTT(1)

	repDB := &routeHealthReplayDBTX{db: s.db, captured: capDB.queries}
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

type routeHealthStoreMode struct {
	name  string
	batch bool
	make  func(db *routeHealthBatchFakeDB) (Store, *routeHealthBatchBaseStore)
}

func routeHealthStoreModes() []routeHealthStoreMode {
	return []routeHealthStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *routeHealthBatchFakeDB) (Store, *routeHealthBatchBaseStore) {
				st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db}}
				return st, &st.routeHealthBatchBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *routeHealthBatchFakeDB) (Store, *routeHealthBatchBaseStore) {
				st := &routeHealthBatchFallbackStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db}}
				return st, &st.routeHealthBatchBaseStore
			},
		},
	}
}

type stubRouteHealthGatewayClient struct {
	mu    sync.Mutex
	calls []gateway.RouteHealthRequest
	now   time.Time
}

func (c *stubRouteHealthGatewayClient) RouteGroupHealth(_ context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	c.mu.Lock()
	c.calls = append(c.calls, req)
	c.mu.Unlock()
	cands := make([]gateway.RouteHealthCandidateResult, len(req.Candidates))
	for i := range cands {
		cands[i] = gateway.RouteHealthCandidateResult{
			MaxConcurrency: 10,
			MaxRPM:         60,
		}
	}
	return gateway.RouteHealthResponse{
		GatewayInstanceID: "gw_pod_1",
		Candidates:        cands,
		CheckedAt:         c.now,
	}, nil
}

func (c *stubRouteHealthGatewayClient) ResetRouteGroupCooldown(_ context.Context, _ gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	return gateway.RouteResetCooldownResponse{}, nil
}

func routeHealthAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   domain.TenantActive,
		Role:     authz.TenantAdmin,
	})
}

func routeHealthMemberCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   domain.TenantActive,
		Role:     authz.Member,
	})
}

func mustRouteHealthJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return b
}

func makeRouteHealthFixture(t testing.TB) *routeHealthBatchFakeDB {
	t.Helper()
	enabled := true
	stratOrder := mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
	membersGroup1 := mustRouteHealthJSON(t, []domain.RouteMember{
		{ID: "m_1", ProviderID: "mgw_native", BackendModel: "gpt-5", Protocol: "chat", Priority: 0, Weight: 1, Enabled: &enabled},
		{ID: "m_2", ProviderID: "mgw_native", BackendModel: "gpt-5-mini", Protocol: "chat", Priority: 1, Weight: 1, Enabled: &enabled},
		{ID: "m_3", ProviderID: "mgw_ext", BackendModel: "claude-sonnet", Protocol: "anthropic", Priority: 2, Weight: 1, Enabled: &enabled},
	})
	membersGroup2 := mustRouteHealthJSON(t, []domain.RouteMember{
		{ID: "m_4", ProviderID: "mgw_native", BackendModel: "gpt-5", Protocol: "chat", Priority: 0, Weight: 1, Enabled: &enabled},
	})

	return &routeHealthBatchFakeDB{
		groups: []sqlc.ModelRouteGroup{
			{
				ID:                  "mrg_1",
				TenantID:            "tnt_1",
				Name:                "Primary",
				ModelSlug:           "primary",
				Strategy:            domain.RouteStrategyOrder,
				Status:              domain.RouteGroupPublished,
				PublishedRevisionID: pgtype.Text{String: "mrr_1", Valid: true},
				ManagedMode:         domain.RouteGroupManagedManual,
			},
			{
				ID:                  "mrg_2",
				TenantID:            "tnt_1",
				Name:                "Secondary",
				ModelSlug:           "secondary",
				Strategy:            domain.RouteStrategyOrder,
				Status:              domain.RouteGroupPublished,
				PublishedRevisionID: pgtype.Text{String: "mrr_2", Valid: true},
				ManagedMode:         domain.RouteGroupManagedManual,
			},
			{
				ID:       "mrg_draft",
				TenantID: "tnt_1",
				Name:     "Draft",
				Strategy: domain.RouteStrategyOrder,
				Status:   domain.RouteGroupDraft,
			},
		},
		revisions: []sqlc.ModelRouteRevision{
			{
				ID:               "mrr_1",
				TenantID:         "tnt_1",
				RouteGroupID:     "mrg_1",
				RevisionNo:       3,
				StrategySnapshot: stratOrder,
				MembersSnapshot:  membersGroup1,
			},
			{
				ID:               "mrr_2",
				TenantID:         "tnt_1",
				RouteGroupID:     "mrg_2",
				RevisionNo:       1,
				StrategySnapshot: stratOrder,
				MembersSnapshot:  membersGroup2,
			},
		},
		providers: []sqlc.ListModelRouteProvidersRow{
			{
				ID:           "mgw_native",
				Name:         "OpenAI Native",
				PluginKey:    domain.GatewayPluginOpenGent,
				ProviderKind: domain.GatewayKindNative,
				Status:       domain.GatewayStatusActive,
			},
			{
				ID:           "mgw_ext",
				Name:         "CLIProxy External",
				PluginKey:    domain.GatewayPluginCLIProxyAPI,
				ProviderKind: domain.GatewayKindExternal,
				Status:       domain.GatewayStatusActive,
			},
		},
		accounts: []sqlc.ListModelRouteAccountsForHealthRow{
			{
				ID:             "mga_1",
				ProviderID:     "mgw_native",
				AccountLabel:   "Primary Key",
				Status:         domain.AccountStatusActive,
				HasCredential:  true,
				MaxConcurrency: pgtype.Int4{Int32: 10, Valid: true},
				MaxRpm:         pgtype.Int4{Int32: 60, Valid: true},
			},
			{
				ID:            "mga_2",
				ProviderID:    "mgw_native",
				AccountLabel:  "Missing Key",
				Status:        domain.AccountStatusActive,
				HasCredential: false,
			},
		},
		catalog: []sqlc.ListModelRouteCatalogEntriesRow{
			{ID: "mce_1", ProviderID: "mgw_native", BackendModel: "gpt-5", Protocols: []string{"chat"}},
			{ID: "mce_2", ProviderID: "mgw_native", BackendModel: "gpt-5-mini", Protocols: []string{"chat"}},
			{ID: "mce_3", ProviderID: "mgw_ext", BackendModel: "claude-sonnet", Protocols: []string{"anthropic"}},
		},
		plugins: []sqlc.ListTenantModelGatewayPluginStatesRow{
			{
				PluginKey:           domain.GatewayPluginOpenGent,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
			{
				PluginKey:           domain.GatewayPluginCLIProxyAPI,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
		},
	}
}

func assertRouteHealthTenantScope(t *testing.T, base *routeHealthBatchBaseStore, batchMode bool, wantCount int) {
	t.Helper()
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_1", ReadOnly: true}
	if batchMode {
		if len(base.batchScopes) != wantCount {
			t.Fatalf("batchScopes len=%d (%+v), want %d", len(base.batchScopes), base.batchScopes, wantCount)
		}
		for i, sc := range base.batchScopes {
			if sc != wantScope {
				t.Fatalf("batchScopes[%d]=%+v, want %+v", i, sc, wantScope)
			}
		}
		if base.withScopeCalls.Load() != 0 {
			t.Fatalf("withScopeCalls=%d, want 0 in batch mode", base.withScopeCalls.Load())
		}
	} else {
		if len(base.withScopeScopes) != wantCount {
			t.Fatalf("withScopeScopes len=%d (%+v), want %d", len(base.withScopeScopes), base.withScopeScopes, wantCount)
		}
		for i, sc := range base.withScopeScopes {
			if sc != wantScope {
				t.Fatalf("withScopeScopes[%d]=%+v, want %+v", i, sc, wantScope)
			}
		}
		if base.batchCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d, want 0 in fallback mode", base.batchCalls.Load())
		}
	}
}

func TestModelRouteHealthListGlobalBatchAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	results := make(map[string]*GlobalRouteHealthView, 2)
	for _, mode := range routeHealthStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			st, base := mode.make(db)
			gw := &stubRouteHealthGatewayClient{now: now}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now)).
				WithHealthClient(gw).
				WithPluginIntegrityFailures([]string{domain.GatewayPluginCLIProxyAPI})

			got, err := svc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("ListGlobalHealth: %v", err)
			}

			if !got.GatewayReachable || got.GatewayInstanceID != "gw_pod_1" {
				t.Fatalf("unexpected gateway status: %+v", got)
			}
			if len(got.Items) != 2 {
				t.Fatalf("items len=%d, want 2", len(got.Items))
			}

			mrg1 := got.Items[0].Health
			if mrg1 == nil || len(mrg1.Members) != 3 {
				t.Fatalf("unexpected mrg_1 health: %+v", mrg1)
			}
			if mrg1.Members[0].Status != "healthy" || mrg1.Members[0].DisabledReason != "" {
				t.Fatalf("member 0 want healthy, got %+v", mrg1.Members[0])
			}
			if len(mrg1.Members[0].Accounts) != 2 || mrg1.Members[0].Accounts[1].AccountStatus != "no_credential" {
				t.Fatalf("has_credential=false projection broken: %+v", mrg1.Members[0].Accounts)
			}
			if mrg1.Members[2].DisabledReason != "plugin_disabled" || mrg1.Members[2].Status != "disabled" {
				t.Fatalf("failedPlugins member 2 want plugin_disabled/disabled, got %+v", mrg1.Members[2])
			}

			wantOrder := []string{
				"ListAllModelRouteGroups",
				"ListPublishedModelRouteRevisions",
				"ListModelRouteProviders",
				"ListModelRouteAccountsForHealth",
				"ListModelRouteCatalogEntries",
				"ListTenantModelGatewayPluginStates",
			}
			if !reflect.DeepEqual(db.queryOrder, wantOrder) {
				t.Fatalf("queryOrder=%v, want %v", db.queryOrder, wantOrder)
			}
			wantPIDs := []string{"mgw_native", "mgw_ext"}
			for _, qName := range []string{"ListModelRouteProviders", "ListModelRouteAccountsForHealth", "ListModelRouteCatalogEntries"} {
				if gotPIDs := db.lastProviderIDs[qName]; !reflect.DeepEqual(gotPIDs, wantPIDs) {
					t.Fatalf("%s provider_ids=%v, want deduplicated %v", qName, gotPIDs, wantPIDs)
				}
			}

			assertRouteHealthTenantScope(t, base, mode.batch, 2)
			if db.queries.Load() != 6 {
				t.Fatalf("queries=%d, want 6", db.queries.Load())
			}
			if mode.batch {
				if base.batchCalls.Load() != 2 || base.txs.Load() != 2 || base.rtts.Load() != 2 {
					t.Fatalf("batchCalls=%d txs=%d rtts=%d, want 2/2/2", base.batchCalls.Load(), base.txs.Load(), base.rtts.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{2, 4}) {
					t.Fatalf("batchStepCounts=%v, want [2 4]", base.batchStepCounts)
				}
			} else {
				if base.withScopeCalls.Load() != 2 || base.txs.Load() != 2 || base.rtts.Load() != 10 {
					t.Fatalf("withScopeCalls=%d txs=%d rtts=%d, want 2/2/10", base.withScopeCalls.Load(), base.txs.Load(), base.rtts.Load())
				}
			}
			results[mode.name] = got
		})
	}

	if batchRes, okBatch := results["WithScopeReadBatch"]; okBatch {
		if fallbackRes, okFallback := results["FallbackWithScope"]; okFallback && !reflect.DeepEqual(batchRes, fallbackRes) {
			t.Fatalf("WithScopeReadBatch vs FallbackWithScope parity mismatch:\n batch=%+v\nfallback=%+v", batchRes, fallbackRes)
		}
	}
}

func TestModelRouteHealthListGlobalEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")
	errPluginBoom := errors.New("plugin table exploded")

	for _, mode := range routeHealthStoreModes() {
		t.Run(mode.name+"/EmptyGroupsSkipsStage2", func(t *testing.T) {
			db := &routeHealthBatchFakeDB{listPluginsErr: errPluginBoom}
			st, base := mode.make(db)
			gw := &stubRouteHealthGatewayClient{now: now}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now)).WithHealthClient(gw)

			got, err := svc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("ListGlobalHealth empty: %v", err)
			}
			if len(got.Items) != 0 || !got.GatewayReachable || got.GatewayInstanceID != "gw_pod_1" {
				t.Fatalf("unexpected empty global health: %+v", got)
			}
			if db.pluginQueries.Load() != 0 {
				t.Fatalf("pluginQueries=%d, want 0", db.pluginQueries.Load())
			}
			if db.queries.Load() != 2 {
				t.Fatalf("queries=%d, want 2", db.queries.Load())
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 1)
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts=%d, want 1", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/ZeroProviderIDsSkipsStage2", func(t *testing.T) {
			db := &routeHealthBatchFakeDB{
				groups: []sqlc.ModelRouteGroup{
					{
						ID:                  "mrg_empty_members",
						TenantID:            "tnt_1",
						Name:                "EmptyMembers",
						ModelSlug:           "empty",
						Strategy:            domain.RouteStrategyOrder,
						Status:              domain.RouteGroupPublished,
						PublishedRevisionID: pgtype.Text{String: "mrr_empty", Valid: true},
					},
				},
				revisions: []sqlc.ModelRouteRevision{
					{
						ID:               "mrr_empty",
						TenantID:         "tnt_1",
						RouteGroupID:     "mrg_empty_members",
						RevisionNo:       1,
						StrategySnapshot: mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder}),
						MembersSnapshot:  []byte(`[]`),
					},
				},
				listPluginsErr: errPluginBoom,
			}
			st, base := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			got, err := svc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("ListGlobalHealth 0 pids: %v", err)
			}
			if len(got.Items) != 1 || len(got.Items[0].Health.Members) != 0 {
				t.Fatalf("unexpected 0-pid global health: %+v", got)
			}
			if db.pluginQueries.Load() != 0 {
				t.Fatalf("pluginQueries=%d, want 0", db.pluginQueries.Load())
			}
			if db.queries.Load() != 2 {
				t.Fatalf("queries=%d, want 2", db.queries.Load())
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 1)
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts=%d, want 1", base.rtts.Load())
			}
		})

		for _, tc := range []struct {
			name         string
			strategyJSON []byte
			membersJSON  []byte
			wantSubstr   string
		}{
			{
				name:         "CorruptStrategyJSONSkipsStage2",
				strategyJSON: []byte(`{not-json`),
				membersJSON:  []byte(`[]`),
				wantSubstr:   "decode strategy of mrr_bad",
			},
			{
				name:         "CorruptMembersJSONSkipsStage2",
				strategyJSON: mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder}),
				membersJSON:  []byte(`[not-json`),
				wantSubstr:   "decode members of mrr_bad",
			},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				db := &routeHealthBatchFakeDB{
					groups: []sqlc.ModelRouteGroup{
						{
							ID:                  "mrg_bad",
							TenantID:            "tnt_1",
							Strategy:            domain.RouteStrategyOrder,
							Status:              domain.RouteGroupPublished,
							PublishedRevisionID: pgtype.Text{String: "mrr_bad", Valid: true},
						},
					},
					revisions: []sqlc.ModelRouteRevision{
						{
							ID:               "mrr_bad",
							TenantID:         "tnt_1",
							RouteGroupID:     "mrg_bad",
							RevisionNo:       1,
							StrategySnapshot: tc.strategyJSON,
							MembersSnapshot:  tc.membersJSON,
						},
					},
					listPluginsErr: errPluginBoom,
				}
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.ListGlobalHealth(ctx)
				if err == nil {
					t.Fatal("expected decode error, got nil")
				}
				if errors.Is(err, errPluginBoom) {
					t.Fatalf("plugin DB error masked corrupt JSON: %v", err)
				}
				if !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("err=%q, want substring %q", err.Error(), tc.wantSubstr)
				}
				if db.pluginQueries.Load() != 0 {
					t.Fatalf("pluginQueries=%d, want 0", db.pluginQueries.Load())
				}
				if db.queries.Load() != 2 {
					t.Fatalf("queries=%d, want 2", db.queries.Load())
				}
				assertRouteHealthTenantScope(t, base, mode.batch, 1)
				if mode.batch && base.rtts.Load() != 1 {
					t.Fatalf("rtts=%d, want 1", base.rtts.Load())
				}
			})
		}
	}
}

func TestModelRouteHealthGetBatchAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	results := make(map[string]*RouteGroupHealthView, 2)
	for _, mode := range routeHealthStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			st, base := mode.make(db)
			gw := &stubRouteHealthGatewayClient{now: now}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now)).
				WithHealthClient(gw).
				WithPluginIntegrityFailures([]string{domain.GatewayPluginCLIProxyAPI})

			got, err := svc.GetHealth(ctx, "mrg_1")
			if err != nil {
				t.Fatalf("GetHealth: %v", err)
			}

			if !got.Published || got.RevisionID != "mrr_1" || got.RevisionNo == nil || *got.RevisionNo != 3 {
				t.Fatalf("unexpected revision metadata: %+v", got)
			}
			if !got.GatewayReachable || got.GatewayInstanceID != "gw_pod_1" {
				t.Fatalf("unexpected gateway metadata: %+v", got)
			}
			if len(got.Members) != 3 {
				t.Fatalf("members len=%d, want 3", len(got.Members))
			}
			if got.Members[0].Status != "healthy" {
				t.Fatalf("member 0 want healthy, got %+v", got.Members[0])
			}
			if got.Members[2].DisabledReason != "plugin_disabled" || got.Members[2].Status != "disabled" {
				t.Fatalf("failedPlugins member 2 want plugin_disabled/disabled, got %+v", got.Members[2])
			}

			wantOrder := []string{
				"GetModelRouteGroupWithPublishedRevision",
				"ListModelRouteProviders",
				"ListModelRouteAccountsForHealth",
				"ListModelRouteCatalogEntries",
				"ListTenantModelGatewayPluginStates",
			}
			if !reflect.DeepEqual(db.queryOrder, wantOrder) {
				t.Fatalf("queryOrder=%v, want %v", db.queryOrder, wantOrder)
			}
			wantPIDs := []string{"mgw_native", "mgw_ext"}
			for _, qName := range []string{"ListModelRouteProviders", "ListModelRouteAccountsForHealth", "ListModelRouteCatalogEntries"} {
				if gotPIDs := db.lastProviderIDs[qName]; !reflect.DeepEqual(gotPIDs, wantPIDs) {
					t.Fatalf("%s provider_ids=%v, want deduplicated %v", qName, gotPIDs, wantPIDs)
				}
			}

			assertRouteHealthTenantScope(t, base, mode.batch, 2)
			if db.queries.Load() != 5 {
				t.Fatalf("queries=%d, want 5", db.queries.Load())
			}
			if mode.batch {
				if base.batchCalls.Load() != 2 || base.txs.Load() != 2 || base.rtts.Load() != 2 {
					t.Fatalf("batchCalls=%d txs=%d rtts=%d, want 2/2/2", base.batchCalls.Load(), base.txs.Load(), base.rtts.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1, 4}) {
					t.Fatalf("batchStepCounts=%v, want [1 4]", base.batchStepCounts)
				}
			} else {
				if base.withScopeCalls.Load() != 2 || base.txs.Load() != 2 || base.rtts.Load() != 9 {
					t.Fatalf("withScopeCalls=%d txs=%d rtts=%d, want 2/2/9", base.withScopeCalls.Load(), base.txs.Load(), base.rtts.Load())
				}
			}
			results[mode.name] = got
		})
	}

	if batchRes, okBatch := results["WithScopeReadBatch"]; okBatch {
		if fallbackRes, okFallback := results["FallbackWithScope"]; okFallback && !reflect.DeepEqual(batchRes, fallbackRes) {
			t.Fatalf("WithScopeReadBatch vs FallbackWithScope parity mismatch:\n batch=%+v\nfallback=%+v", batchRes, fallbackRes)
		}
	}
}

func TestModelRouteHealthGetEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")
	errPluginBoom := errors.New("plugin query should not run")

	for _, mode := range routeHealthStoreModes() {
		t.Run(mode.name+"/MissingGroupNotFound", func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			db.listPluginsErr = errPluginBoom
			st, base := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			_, err := svc.GetHealth(ctx, "mrg_nonexistent")
			if errCode(err) != errs.CodeNotFound {
				t.Fatalf("err=%v, want CodeNotFound", err)
			}
			if db.pluginQueries.Load() != 0 || db.queries.Load() != 1 {
				t.Fatalf("pluginQueries=%d queries=%d, want 0/1", db.pluginQueries.Load(), db.queries.Load())
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 1)
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts=%d, want 1", base.rtts.Load())
			}
		})

		for _, pgCode := range []string{"55P03", "40P01"} {
			t.Run(mode.name+"/LockConflictUnavailable_"+pgCode, func(t *testing.T) {
				db := makeRouteHealthFixture(t)
				db.getGroupWithRevErr = &pgconn.PgError{Code: pgCode, Message: "could not obtain lock"}
				db.listPluginsErr = errPluginBoom
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.GetHealth(ctx, "mrg_1")
				if errCode(err) != errs.CodeUnavailable {
					t.Fatalf("pgCode=%s err=%v, want CodeUnavailable", pgCode, err)
				}
				if !strings.Contains(err.Error(), "route group is busy; retry shortly") {
					t.Fatalf("pgCode=%s err=%q, want busy message", pgCode, err.Error())
				}
				if db.pluginQueries.Load() != 0 || db.queries.Load() != 1 {
					t.Fatalf("pluginQueries=%d queries=%d, want 0/1", db.pluginQueries.Load(), db.queries.Load())
				}
				assertRouteHealthTenantScope(t, base, mode.batch, 1)
				if mode.batch && base.rtts.Load() != 1 {
					t.Fatalf("rtts=%d, want 1", base.rtts.Load())
				}
			})
		}

		for _, tc := range []struct {
			name  string
			group sqlc.ModelRouteGroup
			revs  []sqlc.ModelRouteRevision
		}{
			{
				name: "NullPublishedRevisionID",
				group: sqlc.ModelRouteGroup{
					ID: "mrg_null", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupDraft,
					PublishedRevisionID: pgtype.Text{Valid: false},
				},
			},
			{
				name: "EmptyPublishedRevisionID",
				group: sqlc.ModelRouteGroup{
					ID: "mrg_empty_id", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupDraft,
					PublishedRevisionID: pgtype.Text{String: "", Valid: true},
				},
			},
			{
				name: "MissingRevisionRow",
				group: sqlc.ModelRouteGroup{
					ID: "mrg_missing_rev", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
					PublishedRevisionID: pgtype.Text{String: "mrr_deleted", Valid: true},
				},
			},
			{
				name: "RevisionBelongsToDifferentRouteGroup",
				group: sqlc.ModelRouteGroup{
					ID: "mrg_wrong_join", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
					PublishedRevisionID: pgtype.Text{String: "mrr_other_group", Valid: true},
				},
				revs: []sqlc.ModelRouteRevision{
					{
						ID: "mrr_other_group", TenantID: "tnt_1", RouteGroupID: "mrg_someone_else", RevisionNo: 1,
						StrategySnapshot: []byte(`{"strategy":"order"}`), MembersSnapshot: []byte(`[]`),
					},
				},
			},
		} {
			t.Run(mode.name+"/Unpublished_"+tc.name, func(t *testing.T) {
				db := &routeHealthBatchFakeDB{
					groups:         []sqlc.ModelRouteGroup{tc.group},
					revisions:      tc.revs,
					listPluginsErr: errPluginBoom,
				}
				st, base := mode.make(db)
				gw := &stubRouteHealthGatewayClient{now: now}
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now)).WithHealthClient(gw)

				got, err := svc.GetHealth(ctx, tc.group.ID)
				if err != nil {
					t.Fatalf("GetHealth(%s): %v", tc.name, err)
				}
				if got.Published || got.RevisionID != "" || got.RevisionNo != nil || len(got.Members) != 0 {
					t.Fatalf("expected hasRev=false unpublished view, got %+v", got)
				}
				if !got.GatewayReachable || got.GatewayInstanceID != "gw_pod_1" {
					t.Fatalf("expected existing gateway fallback on unpublished group, got %+v", got)
				}
				if len(gw.calls) != 1 || gw.calls[0].RevisionID != tc.group.ID || gw.calls[0].Candidates != nil {
					t.Fatalf("unexpected gateway fallback call: %+v", gw.calls)
				}
				if db.pluginQueries.Load() != 0 || db.queries.Load() != 1 {
					t.Fatalf("pluginQueries=%d queries=%d, want 0/1", db.pluginQueries.Load(), db.queries.Load())
				}
				assertRouteHealthTenantScope(t, base, mode.batch, 1)
				if mode.batch && base.rtts.Load() != 1 {
					t.Fatalf("rtts=%d, want 1", base.rtts.Load())
				}
			})
		}

		t.Run(mode.name+"/NonPublishedGroupStatusWithPublishedRevisionStillReturned", func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			db.groups[0].Status = domain.RouteGroupDisabled
			st, base := mode.make(db)
			gw := &stubRouteHealthGatewayClient{now: now}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now)).WithHealthClient(gw)

			got, err := svc.GetHealth(ctx, "mrg_1")
			if err != nil {
				t.Fatalf("GetHealth disabled group: %v", err)
			}
			if !got.Published || got.RevisionID != "mrr_1" || got.RouteGroupStatus != domain.RouteGroupDisabled {
				t.Fatalf("disabled group with published_revision_id must still load revision, got %+v", got)
			}
			if len(got.Members) != 3 || got.Members[0].DisabledReason != "route_group_disabled" {
				t.Fatalf("expected route_group_disabled on disabled group member, got %+v", got.Members)
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 2)
			if mode.batch && base.rtts.Load() != 2 {
				t.Fatalf("rtts=%d, want 2", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/PublishedRevisionZeroMembersSkipsStage2", func(t *testing.T) {
			db := &routeHealthBatchFakeDB{
				groups: []sqlc.ModelRouteGroup{
					{
						ID: "mrg_zero", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
						PublishedRevisionID: pgtype.Text{String: "mrr_zero", Valid: true},
					},
				},
				revisions: []sqlc.ModelRouteRevision{
					{
						ID: "mrr_zero", TenantID: "tnt_1", RouteGroupID: "mrg_zero", RevisionNo: 2,
						StrategySnapshot: mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder}),
						MembersSnapshot:  []byte(`[]`),
					},
				},
				listPluginsErr: errPluginBoom,
			}
			st, base := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			got, err := svc.GetHealth(ctx, "mrg_zero")
			if err != nil {
				t.Fatalf("GetHealth 0 members: %v", err)
			}
			if !got.Published || got.RevisionID != "mrr_zero" || len(got.Members) != 0 {
				t.Fatalf("unexpected 0-member view: %+v", got)
			}
			if db.pluginQueries.Load() != 0 || db.queries.Load() != 1 {
				t.Fatalf("pluginQueries=%d queries=%d, want 0/1", db.pluginQueries.Load(), db.queries.Load())
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 1)
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts=%d, want 1", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/CorruptJSONSkipsStage2", func(t *testing.T) {
			db := &routeHealthBatchFakeDB{
				groups: []sqlc.ModelRouteGroup{
					{
						ID: "mrg_corrupt", TenantID: "tnt_1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished,
						PublishedRevisionID: pgtype.Text{String: "mrr_corrupt", Valid: true},
					},
				},
				revisions: []sqlc.ModelRouteRevision{
					{
						ID: "mrr_corrupt", TenantID: "tnt_1", RouteGroupID: "mrg_corrupt", RevisionNo: 1,
						StrategySnapshot: []byte(`{corrupt`),
						MembersSnapshot:  []byte(`[]`),
					},
				},
				listPluginsErr: errPluginBoom,
			}
			st, base := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			_, err := svc.GetHealth(ctx, "mrg_corrupt")
			if err == nil || errors.Is(err, errPluginBoom) || !strings.Contains(err.Error(), "decode strategy of mrr_corrupt") {
				t.Fatalf("expected decode strategy error without plugin DB masking, got %v", err)
			}
			if db.pluginQueries.Load() != 0 || db.queries.Load() != 1 {
				t.Fatalf("pluginQueries=%d queries=%d, want 0/1", db.pluginQueries.Load(), db.queries.Load())
			}
			assertRouteHealthTenantScope(t, base, mode.batch, 1)
			if mode.batch && base.rtts.Load() != 1 {
				t.Fatalf("rtts=%d, want 1", base.rtts.Load())
			}
		})
	}
}

func TestModelRouteHealthAuthBeforeDB(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range routeHealthStoreModes() {
		for _, tc := range []struct {
			name       string
			ctx        context.Context
			wantCode   errs.Code
			wantSubstr string
		}{
			{name: "MissingScope", ctx: context.Background(), wantSubstr: "tenant scope missing from context"},
			{name: "TenantMemberForbidden", ctx: routeHealthMemberCtx("tnt_1", "usr_member"), wantCode: errs.CodePermissionDenied},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				db := makeRouteHealthFixture(t)
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.GetHealth(tc.ctx, "mrg_1")
				if err == nil || (tc.wantCode != "" && errCode(err) != tc.wantCode) || (tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr)) {
					t.Fatalf("GetHealth err=%v, want code=%q substr=%q", err, tc.wantCode, tc.wantSubstr)
				}
				_, err = svc.ListGlobalHealth(tc.ctx)
				if err == nil || (tc.wantCode != "" && errCode(err) != tc.wantCode) || (tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr)) {
					t.Fatalf("ListGlobalHealth err=%v, want code=%q substr=%q", err, tc.wantCode, tc.wantSubstr)
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
					t.Fatalf("unauthorized caller hit DB: queries=%d batchCalls=%d withScopeCalls=%d rtts=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
				}
			})
		}
	}
}

func TestModelRouteHealthJoinedQueryContract(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := makeRouteHealthFixture(t)
	st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db}}
	svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

	if _, err := svc.GetHealth(routeHealthAdminCtx("tnt_1", "usr_1"), "mrg_1"); err != nil {
		t.Fatalf("GetHealth: %v", err)
	}
	sql := db.capturedSQLs["GetModelRouteGroupWithPublishedRevision"]
	if sql == "" {
		t.Fatal("GetModelRouteGroupWithPublishedRevision SQL was not captured")
	}
	norm := strings.Join(strings.Fields(strings.ToLower(sql)), " ")
	for _, want := range []string{
		"left join model_route_revisions r",
		"r.tenant_id = g.tenant_id",
		"r.route_group_id = g.id",
		"r.id = g.published_revision_id",
	} {
		if !strings.Contains(norm, want) {
			t.Fatalf("GetModelRouteGroupWithPublishedRevision SQL missing %q:\n%s", want, sql)
		}
	}
	if strings.Contains(norm, "status = 'published'") {
		t.Fatalf("GetModelRouteGroupWithPublishedRevision SQL must NOT filter status='published':\n%s", sql)
	}
}

func TestModelRouteHealthStageErrorPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")
	errGroups := errors.New("groups boom")
	errRevs := errors.New("revs boom")
	errProviders := errors.New("providers boom")
	errPlugins := errors.New("plugins boom")

	for _, mode := range routeHealthStoreModes() {
		t.Run(mode.name+"/ListGlobalHealthStage1Precedence", func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			db.listGroupsErr = errGroups
			db.listRevsErr = errRevs
			st, _ := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			_, err := svc.ListGlobalHealth(ctx)
			if !errors.Is(err, errGroups) {
				t.Fatalf("err=%v, want %v", err, errGroups)
			}
		})

		t.Run(mode.name+"/Stage2ProvidersBeforePlugins", func(t *testing.T) {
			db := makeRouteHealthFixture(t)
			db.listProvidersErr = errProviders
			db.listPluginsErr = errPlugins
			st, _ := mode.make(db)
			svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

			if _, err := svc.GetHealth(ctx, "mrg_1"); !errors.Is(err, errProviders) {
				t.Fatalf("GetHealth err=%v, want %v", err, errProviders)
			}
			if _, err := svc.ListGlobalHealth(ctx); !errors.Is(err, errProviders) {
				t.Fatalf("ListGlobalHealth err=%v, want %v", err, errProviders)
			}
		})
	}
}

func legacySequentialGetHealth(ctx context.Context, s *ModelRouteGroupService, id string) (*RouteGroupHealthView, error) {
	sc, _, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, err
	}
	var (
		group           sqlc.ModelRouteGroup
		rev             sqlc.ModelRouteRevision
		strategy        domain.RouteStrategySnapshot
		members         []domain.RouteMember
		providerByID    map[string]sqlc.ListModelRouteProvidersRow
		acctsByProvider map[string][]sqlc.ListModelRouteAccountsForHealthRow
		entries         []sqlc.ListModelRouteCatalogEntriesRow
		plugins         map[string]string
	)
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var loadErr error
		group, loadErr = loadRouteGroup(ctx, q, sc.TenantID, id, false)
		if loadErr != nil {
			return loadErr
		}
		rev, loadErr = q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
			TenantID: sc.TenantID, RouteGroupID: group.ID, ID: group.PublishedRevisionID.String,
		})
		if loadErr != nil {
			return loadErr
		}
		if err := json.Unmarshal(rev.StrategySnapshot, &strategy); err != nil {
			return err
		}
		if err := json.Unmarshal(rev.MembersSnapshot, &members); err != nil {
			return err
		}
		var pids []string
		pids, providerByID, acctsByProvider, loadErr = loadRouteProvidersAndAccounts(ctx, q, sc.TenantID, members)
		if loadErr != nil || len(pids) == 0 {
			return loadErr
		}
		entries, loadErr = q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: sc.TenantID, ProviderIds: pids})
		if loadErr != nil {
			return loadErr
		}
		plugins, loadErr = gatewayPluginStates(ctx, q, sc.TenantID, s.failedPlugins)
		return loadErr
	}); err != nil {
		return nil, err
	}
	return s.buildPublishedGroupHealthView(ctx, sc.TenantID, group, rev, strategy, members, providerByID, acctsByProvider, newCatalogIndex(entries), plugins, s.clock.Now().UTC()), nil
}

func legacySequentialListGlobalHealth(ctx context.Context, s *ModelRouteGroupService) (*GlobalRouteHealthView, error) {
	sc, _, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, err
	}
	type groupData struct {
		group    sqlc.ModelRouteGroup
		rev      sqlc.ModelRouteRevision
		strategy domain.RouteStrategySnapshot
		members  []domain.RouteMember
	}
	var (
		items           []groupData
		providerByID    map[string]sqlc.ListModelRouteProvidersRow
		acctsByProvider map[string][]sqlc.ListModelRouteAccountsForHealthRow
		entries         []sqlc.ListModelRouteCatalogEntriesRow
		plugins         map[string]string
	)
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		groups, err := q.ListAllModelRouteGroups(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		revs, err := q.ListPublishedModelRouteRevisions(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		revByID := make(map[string]sqlc.ModelRouteRevision, len(revs))
		for _, r := range revs {
			revByID[r.ID] = r
		}
		var allMembers []domain.RouteMember
		for _, g := range groups {
			if g.Status != domain.RouteGroupPublished || !g.PublishedRevisionID.Valid || g.PublishedRevisionID.String == "" {
				continue
			}
			rev, ok := revByID[g.PublishedRevisionID.String]
			if !ok {
				continue
			}
			var strategySnap domain.RouteStrategySnapshot
			if err := json.Unmarshal(rev.StrategySnapshot, &strategySnap); err != nil {
				return err
			}
			var mems []domain.RouteMember
			if err := json.Unmarshal(rev.MembersSnapshot, &mems); err != nil {
				return err
			}
			allMembers = append(allMembers, mems...)
			items = append(items, groupData{group: g, rev: rev, strategy: strategySnap, members: mems})
		}
		var pids []string
		pids, providerByID, acctsByProvider, err = loadRouteProvidersAndAccounts(ctx, q, sc.TenantID, allMembers)
		if err != nil || len(pids) == 0 {
			return err
		}
		entries, err = q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: sc.TenantID, ProviderIds: pids})
		if err != nil {
			return err
		}
		plugins, err = gatewayPluginStates(ctx, q, sc.TenantID, s.failedPlugins)
		return err
	}); err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC()
	out := &GlobalRouteHealthView{
		CheckedAt: now,
		Items:     make([]GlobalRouteHealthItem, len(items)),
	}
	if len(items) == 0 {
		if s.healthClient != nil {
			if gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
				TenantID: sc.TenantID, RevisionID: "global", Strategy: domain.RouteStrategyOrder,
			}); gwErr == nil {
				out.GatewayReachable = true
				out.GatewayInstanceID = gwResp.GatewayInstanceID
				if !gwResp.CheckedAt.IsZero() {
					out.CheckedAt = gwResp.CheckedAt.UTC()
				}
			}
		}
		return out, nil
	}

	catalog := newCatalogIndex(entries)
	sem := make(chan struct{}, globalHealthConcurrencyLimit)
	var wg sync.WaitGroup
	for idx, gd := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, d groupData) {
			defer wg.Done()
			defer func() { <-sem }()
			hv := s.buildPublishedGroupHealthView(ctx, sc.TenantID, d.group, d.rev, d.strategy, d.members, providerByID, acctsByProvider, catalog, plugins, now)
			out.Items[i] = GlobalRouteHealthItem{
				RouteGroupID: d.group.ID,
				Name:         d.group.Name,
				ModelSlug:    d.group.ModelSlug,
				Strategy:     hv.Strategy,
				Status:       d.group.Status,
				ManagedMode:  d.group.ManagedMode,
				Health:       hv,
			}
		}(idx, gd)
	}
	wg.Wait()

	for _, it := range out.Items {
		if it.Health != nil && it.Health.GatewayReachable {
			out.GatewayReachable = true
			if out.GatewayInstanceID == "" && it.Health.GatewayInstanceID != "" {
				out.GatewayInstanceID = it.Health.GatewayInstanceID
			}
			if it.Health.CheckedAt.After(out.CheckedAt) {
				out.CheckedAt = it.Health.CheckedAt
			}
		}
	}
	return out, nil
}

func BenchmarkModelRouteHealth(b *testing.B) {
	const rttDelay = time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	newBenchDB := func() *routeHealthBatchFakeDB {
		db := makeRouteHealthFixture(b)
		db.skipHistory = true
		return db
	}

	b.Run("GetHealth/Before_WithScope_8RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &routeHealthBatchFallbackStore{
			routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := legacySequentialGetHealth(ctx, svc, "mrg_1"); err != nil {
				b.Fatalf("legacySequentialGetHealth: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("GetHealth/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &routeHealthBatchStore{
			routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.GetHealth(ctx, "mrg_1"); err != nil {
				b.Fatalf("GetHealth: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("ListGlobalHealth/Before_WithScope_8RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &routeHealthBatchFallbackStore{
			routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := legacySequentialListGlobalHealth(ctx, svc); err != nil {
				b.Fatalf("legacySequentialListGlobalHealth: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("ListGlobalHealth/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &routeHealthBatchStore{
			routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.ListGlobalHealth(ctx); err != nil {
				b.Fatalf("ListGlobalHealth: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})
}
