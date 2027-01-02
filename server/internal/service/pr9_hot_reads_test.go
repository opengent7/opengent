package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type pr9StructRows[T any] struct {
	fakeEmptyRows
	items []T
	idx   int
}

func newPR9StructRows[T any](items []T) *pr9StructRows[T] {
	return &pr9StructRows[T]{items: items, idx: -1}
}

func (r *pr9StructRows[T]) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *pr9StructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx])
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type pr9ScalarRows[T any] struct {
	fakeEmptyRows
	items []T
	idx   int
}

func newPR9ScalarRows[T any](items []T) *pr9ScalarRows[T] {
	return &pr9ScalarRows[T]{items: items, idx: -1}
}

func (r *pr9ScalarRows[T]) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *pr9ScalarRows[T]) Scan(dest ...any) error {
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.items[r.idx]))
	return nil
}

type pr9StructRow[T any] struct {
	item T
	err  error
}

func (r pr9StructRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.item)
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type pr9CountingStore struct {
	db       sqlc.DBTX
	mu       sync.Mutex
	scopes   []store.Scope
	txCount  atomic.Int64
	activeTx atomic.Int64
	queries  atomic.Int64
	byName   map[string]int64
}

func newPR9CountingStore(db sqlc.DBTX) *pr9CountingStore {
	return &pr9CountingStore{db: db, byName: map[string]int64{}}
}

func (s *pr9CountingStore) recordQuery(sql string) {
	s.queries.Add(1)
	name := sql
	if first, _, ok := strings.Cut(sql, "\n"); ok {
		name = strings.TrimSpace(strings.TrimPrefix(first, "-- name:"))
		if n, _, ok := strings.Cut(name, " "); ok {
			name = n
		}
	}
	s.mu.Lock()
	s.byName[name]++
	s.mu.Unlock()
}

func (s *pr9CountingStore) queryCount(name string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byName[name]
}

func (s *pr9CountingStore) reset() {
	s.mu.Lock()
	s.scopes = nil
	s.byName = map[string]int64{}
	s.mu.Unlock()
	s.txCount.Store(0)
	s.queries.Store(0)
}

type pr9CountingDBTX struct {
	parent *pr9CountingStore
	db     sqlc.DBTX
}

func (c *pr9CountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.parent.recordQuery(sql)
	return c.db.Exec(ctx, sql, args...)
}

func (c *pr9CountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.parent.recordQuery(sql)
	return c.db.Query(ctx, sql, args...)
}

func (c *pr9CountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.parent.recordQuery(sql)
	return c.db.QueryRow(ctx, sql, args...)
}

func (s *pr9CountingStore) Queries() *sqlc.Queries {
	return sqlc.New(&pr9CountingDBTX{parent: s, db: s.db})
}

func (s *pr9CountingStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *pr9CountingStore) WithTenant(ctx context.Context, tenantID, userID string, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, fn)
}

func (s *pr9CountingStore) WithPlatformScope(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{Platform: true}, fn)
}

func (s *pr9CountingStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *pr9CountingStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCount.Add(1)
	s.activeTx.Add(1)
	defer s.activeTx.Add(-1)
	s.mu.Lock()
	s.scopes = append(s.scopes, scope)
	s.mu.Unlock()
	return fn(s.Queries(), nil)
}

func pr9AdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: "active", Role: "tenant_admin"})
}

func pr9MemberCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: "active", Role: "member"})
}

type pr9LifecycleDB struct {
	instances  []sqlc.AgentInstance
	classes    []sqlc.InstanceClass
	policies   []sqlc.LifecyclePolicy
	rollout    string
	resyncSeq  int64
	projectMap map[string]string
}

func (d *pr9LifecycleDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *pr9LifecycleDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstancesPage "):
		return newPR9StructRows(d.instances), nil
	case strings.Contains(query, "-- name: ListInstanceViewsPage "):
		out := make([]sqlc.ListInstanceViewsPageRow, len(d.instances))
		for i, inst := range d.instances {
			out[i] = sqlc.ListInstanceViewsPageRow(instanceViewRowFromAgentInstance(inst))
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListInstanceClasses "):
		return newPR9StructRows(d.classes), nil
	case strings.Contains(query, "-- name: ListLifecyclePolicies "):
		return newPR9StructRows(d.policies), nil
	case strings.Contains(query, "-- name: ListLifecyclePolicyLayers "):
		tenantID := args[0].(string)
		projectID := args[1].(string)
		targetID := args[2].(string)
		classID := args[3].(string)
		instID := args[4].(string)
		var out []sqlc.LifecyclePolicy
		for _, p := range d.policies {
			if p.TenantID != tenantID {
				continue
			}
			switch domain.PolicyLevel(p.Level) {
			case domain.PolicyTenant:
				if p.ScopeID == tenantID {
					out = append(out, p)
				}
			case domain.PolicyProject:
				if p.ScopeID == projectID {
					out = append(out, p)
				}
			case domain.PolicyTarget:
				if p.ScopeID == targetID {
					out = append(out, p)
				}
			case domain.PolicyInstanceClass:
				if p.ScopeID == classID {
					out = append(out, p)
				}
			case domain.PolicyInstance:
				if p.ScopeID == instID {
					out = append(out, p)
				}
			}
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListWakeSamples "):
		return fakeEmptyRows{}, nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *pr9LifecycleDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		id := args[1].(string)
		for _, inst := range d.instances {
			if inst.ID == id {
				return pr9StructRow[sqlc.AgentInstance]{item: inst}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetInstanceView "):
		id := args[1].(string)
		for _, inst := range d.instances {
			if inst.ID == id {
				return pr9StructRow[sqlc.GetInstanceViewRow]{item: instanceViewRowFromAgentInstance(inst)}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetEnvironmentIDRolloutState "):
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = d.rollout
			*dest[1].(*int64) = d.resyncSeq
			return nil
		}}
	case strings.Contains(query, "-- name: GetInstanceClassByKey "):
		key := args[1].(string)
		for _, c := range d.classes {
			if c.Key == key {
				return pr9StructRow[sqlc.InstanceClass]{item: c}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		pid := args[1].(string)
		if role, ok := d.projectMap[pid]; ok {
			return fakeSingleRow{scanFn: func(dest ...any) error {
				*dest[0].(*string) = role
				return nil
			}}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetTenantSettings "), strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{}`)
			return nil
		}}
	default:
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	}
}

func buildBadConditionLifecycleFixture(n int) *pr9LifecycleDB {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &pr9LifecycleDB{
		rollout:    domain.EnvironmentIDRolloutComplete,
		resyncSeq:  42,
		projectMap: map[string]string{},
	}
	for c := 0; c < 5; c++ {
		db.classes = append(db.classes, sqlc.InstanceClass{
			ID: fmt.Sprintf("cls_%d", c), TenantID: "ten_1", Key: fmt.Sprintf("class-%d", c),
		})
	}
	int64Ptr := func(v int64) *int64 { return &v }
	boolPtr := func(v bool) *bool { return &v }
	db.policies = append(db.policies, sqlc.LifecyclePolicy{
		ID: "lp_ten", TenantID: "ten_1", Level: string(domain.PolicyTenant), ScopeID: "ten_1",
		Settings: domain.LifecycleSettings{
			IdleTimeoutMinutes: int64Ptr(120),
			ReclaimAfterDays:   int64Ptr(14),
			DeletionGraceHours: int64Ptr(48),
			MemberAdjustable:   boolPtr(true),
		}.JSON(),
	})
	for p := 0; p < 20; p++ {
		pid := fmt.Sprintf("prj_%02d", p)
		db.projectMap[pid] = "project_member"
		db.policies = append(db.policies, sqlc.LifecyclePolicy{
			ID: fmt.Sprintf("lp_prj_%02d", p), TenantID: "ten_1", Level: string(domain.PolicyProject), ScopeID: pid,
			Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(int64(60 + p)), DeletionGraceHours: int64Ptr(int64(24 + p%12))}.JSON(),
			Bounded:  p%2 == 0,
		})
	}
	for tg := 0; tg < 10; tg++ {
		db.policies = append(db.policies, sqlc.LifecyclePolicy{
			ID: fmt.Sprintf("lp_tgt_%02d", tg), TenantID: "ten_1", Level: string(domain.PolicyTarget), ScopeID: fmt.Sprintf("tgt_%02d", tg),
			Settings: domain.LifecycleSettings{ReclaimAfterDays: int64Ptr(int64(7 + tg))}.JSON(),
		})
	}
	for c := 0; c < 5; c++ {
		db.policies = append(db.policies, sqlc.LifecyclePolicy{
			ID: fmt.Sprintf("lp_cls_%d", c), TenantID: "ten_1", Level: string(domain.PolicyInstanceClass), ScopeID: fmt.Sprintf("cls_%d", c),
			Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(int64(30 + c*10))}.JSON(),
		})
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("ins_%03d", i)
		clsKey := fmt.Sprintf("class-%d", i%5)
		if i == n-1 {
			clsKey = "missing-class"
		}
		state := string(domain.StateRunning)
		switch i % 4 {
		case 1:
			state = string(domain.StateHibernated)
		case 2:
			state = string(domain.StateStopped)
		}
		tgt := pgtype.Text{String: fmt.Sprintf("tgt_%02d", i%10), Valid: true}
		if i == n-2 {
			tgt = pgtype.Text{}
		}
		db.instances = append(db.instances, sqlc.AgentInstance{
			ID: id, TenantID: "ten_1", ProjectID: fmt.Sprintf("prj_%02d", i%20), OwnerID: "usr_1",
			Name: id, State: state, DesiredState: state, InstanceClass: clsKey, TargetID: tgt,
			LastActiveAt:        pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true},
			StateChangedAt:      pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			CreatedAt:           pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			EnvironmentIDStatus: "applied",
		})
		db.policies = append(db.policies, sqlc.LifecyclePolicy{
			ID: fmt.Sprintf("lp_ins_%03d", i), TenantID: "ten_1", Level: string(domain.PolicyInstance), ScopeID: id,
			Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(int64(15 + (i % 45)))}.JSON(),
		})
	}
	return db
}

func TestTenantLifecycleResolverParityAndBatching(t *testing.T) {
	t.Parallel()
	db := buildBadConditionLifecycleFixture(100)
	db.instances = append(db.instances, sqlc.AgentInstance{
		ID: "ins_purged", TenantID: "ten_1", ProjectID: "prj_00", OwnerID: "usr_1",
		State: string(domain.StatePurged), InstanceClass: "missing-class",
	})
	st := newPR9CountingStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	var batchCapsCalls int
	svc.SetSandboxCapabilities(func(context.Context, *sqlc.Queries, string, string) (provider.Capabilities, bool, error) {
		t.Fatal("single sandboxCaps should not be called when sandboxCapsBatch is set and >1 target")
		return provider.Capabilities{}, false, nil
	})
	svc.SetSandboxCapabilitiesBatch(func(_ context.Context, _ *sqlc.Queries, _ string, targetIDs []string) (map[string]provider.Capabilities, error) {
		batchCapsCalls++
		out := make(map[string]provider.Capabilities, len(targetIDs))
		for _, tid := range targetIDs {
			out[tid] = provider.Capabilities{Hibernate: provider.HibernatePause}
		}
		return out, nil
	})

	views := newInstanceViews(db.instances)
	times, err := svc.LifecycleTimes(pr9AdminCtx("ten_1", "usr_1"), views)
	require.NoError(t, err)
	require.Equal(t, int64(1), st.txCount.Load())
	require.True(t, st.scopes[0].ReadOnly, "LifecycleTimes must use ReadOnly tx")
	require.Equal(t, int64(0), st.queryCount("ListLifecyclePolicyLayers"), "must not N+1 query ListLifecyclePolicyLayers")
	require.Equal(t, int64(1), st.queryCount("ListInstanceClasses"))
	require.Equal(t, int64(1), st.queryCount("ListLifecyclePolicies"))
	require.Equal(t, 1, batchCapsCalls, "sandboxCaps must be batched once across 10 distinct targets")

	q := sqlc.New(db)
	for _, inst := range db.instances {
		if !lifecycleRelevant(instanceViewRowFromAgentInstance(inst)) {
			continue
		}
		refPol, err := instanceLifecycle(context.Background(), q, inst)
		require.NoError(t, err)
		wantHib, wantRec := HibernateAt(inst, refPol), ReclaimAt(inst, refPol)
		got := times[inst.ID]
		require.Equal(t, wantHib, got.Hibernate, "hibernate mismatch for %s", inst.ID)
		require.Equal(t, wantRec, got.Reclaim, "reclaim mismatch for %s", inst.ID)
	}
	emptyDB := &pr9LifecycleDB{instances: db.instances[:3], rollout: domain.EnvironmentIDRolloutPending}
	emptyStore := newPR9CountingStore(emptyDB)
	emptySvc := NewInstanceService(emptyStore, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	emptyTimes, err := emptySvc.LifecycleTimes(pr9AdminCtx("ten_1", "usr_1"), newInstanceViews(emptyDB.instances))
	require.NoError(t, err)
	require.NotEmpty(t, emptyTimes)
}

func TestTenantLifecycleResolverLazyDecodeMalformedUnrelatedPolicy(t *testing.T) {
	t.Parallel()
	db := buildBadConditionLifecycleFixture(4)
	db.policies = append(db.policies,
		sqlc.LifecyclePolicy{
			ID: "lp_broken_prj", TenantID: "ten_1", Level: string(domain.PolicyProject), ScopeID: "prj_broken",
			Settings: []byte(`{not-valid-json`),
		},
		sqlc.LifecyclePolicy{
			ID: "lp_broken_ins", TenantID: "ten_1", Level: string(domain.PolicyInstance), ScopeID: "ins_broken",
			Settings: []byte(`{not-valid-json`),
		},
	)

	st := newPR9CountingStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	times, err := svc.LifecycleTimes(pr9AdminCtx("ten_1", "usr_1"), newInstanceViews(db.instances))
	require.NoError(t, err, "malformed policy on unrelated project/instance must not fail healthy instances")
	require.Len(t, times, 4)

	badInsts := append(slices.Clone(db.instances[:1]), sqlc.AgentInstance{
		ID: "ins_hit_broken_prj", TenantID: "ten_1", ProjectID: "prj_broken", OwnerID: "usr_1",
		State: string(domain.StateRunning), InstanceClass: "class-0",
	})
	_, err = svc.LifecycleTimes(pr9AdminCtx("ten_1", "usr_1"), newInstanceViews(badInsts))
	require.Error(t, err)
	require.Contains(t, err.Error(), "policy lp_broken_prj")

	pDB := &pr9PreviewDeleteDB{
		pr9LifecycleDB: db,
		roles: []sqlc.ListProjectRolesOfUserRow{
			{ProjectID: "prj_00", Role: "project_member"},
			{ProjectID: "prj_01", Role: "project_member"},
			{ProjectID: "prj_broken", Role: "project_member"},
		},
		recoveries: map[string]bool{},
		activeOps:  map[string]bool{},
	}
	pSvc := NewInstanceService(newPR9CountingStore(pDB), nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	prev, err := pSvc.PreviewDelete(pr9MemberCtx("ten_1", "usr_1"), []string{db.instances[0].ID, db.instances[1].ID}, false)
	require.NoError(t, err)
	require.Len(t, prev.Items, 2)

	db.instances = append(db.instances, badInsts[1])
	_, err = pSvc.PreviewDelete(pr9MemberCtx("ten_1", "usr_1"), []string{db.instances[0].ID, badInsts[1].ID}, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "policy lp_broken_prj")
}

func TestListAndGetSnapshotSingleRepeatableReadROTX(t *testing.T) {
	t.Parallel()
	db := buildBadConditionLifecycleFixture(100)
	st := newPR9CountingStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})

	snap, err := svc.ListSnapshot(pr9AdminCtx("ten_1", "usr_1"), InstanceFilter{Scope: "tenant"}, 100, "")
	require.NoError(t, err)
	require.Len(t, snap.Page.Items, 100)
	require.Equal(t, int64(1), st.txCount.Load(), "ListSnapshot must run in 1 TX")
	require.True(t, st.scopes[0].ReadOnly && st.scopes[0].RepeatableRead, "ListSnapshot must use ReadOnly + RepeatableRead")
	require.Equal(t, int64(1), st.queryCount("GetEnvironmentIDRolloutState"))
	require.Equal(t, int64(1), st.queryCount("ListInstanceViewsPage"))
	require.Equal(t, int64(0), st.queryCount("ListInstancesPage"))
	require.Equal(t, int64(1), st.queryCount("ListInstanceClasses"))
	require.Equal(t, int64(1), st.queryCount("ListLifecyclePolicies"))
	require.Equal(t, int64(0), st.queryCount("ListLifecyclePolicyLayers"))
	require.True(t, snap.Gate.Complete())

	st.reset()
	getSnap, err := svc.GetSnapshot(pr9AdminCtx("ten_1", "usr_1"), "ins_000")
	require.NoError(t, err)
	require.Equal(t, "ins_000", getSnap.Instance.ID)
	require.Equal(t, int64(1), st.txCount.Load(), "GetSnapshot must run in 1 TX")
	require.True(t, st.scopes[0].ReadOnly && st.scopes[0].RepeatableRead, "GetSnapshot must use ReadOnly + RepeatableRead")
	require.Equal(t, int64(1), st.queryCount("GetInstanceView"))
	require.Equal(t, int64(0), st.queryCount("GetInstance"))
	require.Equal(t, int64(1), st.queryCount("GetEnvironmentIDRolloutState"))

	emptyDB := &pr9LifecycleDB{rollout: domain.EnvironmentIDRolloutComplete}
	emptyStore := newPR9CountingStore(emptyDB)
	emptySvc := NewInstanceService(emptyStore, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	emptySnap, err := emptySvc.ListSnapshot(pr9AdminCtx("ten_1", "usr_1"), InstanceFilter{Scope: "tenant"}, 50, "")
	require.NoError(t, err)
	require.Empty(t, emptySnap.Page.Items)
	require.Equal(t, int64(1), emptyStore.txCount.Load())
	require.Equal(t, int64(0), emptyStore.queryCount("GetEnvironmentIDRolloutState"))
}

type pr9PreviewDeleteDB struct {
	*pr9LifecycleDB
	roles      []sqlc.ListProjectRolesOfUserRow
	recoveries map[string]bool
	activeOps  map[string]bool
}

func (d *pr9PreviewDeleteDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstancesByIDs "):
		reqIDs := args[1].([]string)
		want := map[string]bool{}
		for _, id := range reqIDs {
			want[id] = true
		}
		var out []sqlc.AgentInstance
		for _, inst := range d.instances {
			if want[inst.ID] && inst.State != string(domain.StatePurged) {
				out = append(out, inst)
			}
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListProjectRolesOfUser "):
		return newPR9StructRows(d.roles), nil
	case strings.Contains(query, "-- name: ListInstanceRecoveriesByIDs "):
		reqIDs := args[1].([]string)
		var out []string
		for _, id := range reqIDs {
			if d.recoveries[id] {
				out = append(out, id)
			}
		}
		return newPR9ScalarRows(out), nil
	case strings.Contains(query, "-- name: ListActiveOperationsByIDs "):
		reqIDs := args[1].([]string)
		var out []string
		for _, id := range reqIDs {
			if d.activeOps[id] {
				out = append(out, id)
			}
		}
		return newPR9ScalarRows(out), nil
	default:
		return d.pr9LifecycleDB.Query(ctx, query, args...)
	}
}

func TestPreviewDeleteBatchingOrderPrivacyAndCounts(t *testing.T) {
	t.Parallel()
	base := buildBadConditionLifecycleFixture(100)
	int64Ptr := func(v int64) *int64 { return &v }
	base.instances[0].State = string(domain.StateArchived)
	base.instances[1].State = string(domain.StateDeletePending)
	base.instances[2].State = string(domain.StateStopped)
	base.instances[2].TargetID = text("tgt_zero")
	base.policies = append(base.policies, sqlc.LifecyclePolicy{
		ID: "lp_zero_2", TenantID: "ten_1", Level: string(domain.PolicyTarget), ScopeID: "tgt_zero",
		Settings: domain.LifecycleSettings{DeletionGraceHours: int64Ptr(0)}.JSON(),
	})
	base.instances[3].State = string(domain.StateRunning)
	base.instances[4].OwnerID = "usr_other"

	db := &pr9PreviewDeleteDB{
		pr9LifecycleDB: base,
		roles:          []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_00", Role: "project_member"}, {ProjectID: "prj_01", Role: "project_admin"}, {ProjectID: "prj_02", Role: "project_member"}, {ProjectID: "prj_03", Role: "project_member"}, {ProjectID: "prj_04", Role: "project_member"}},
		recoveries:     map[string]bool{base.instances[1].ID: true, base.instances[2].ID: true},
		activeOps:      map[string]bool{base.instances[3].ID: true},
	}
	for p := 5; p < 20; p++ {
		db.roles = append(db.roles, sqlc.ListProjectRolesOfUserRow{ProjectID: fmt.Sprintf("prj_%02d", p), Role: "project_member"})
	}

	reqIDs := make([]string, 0, 100)
	reqIDs = append(reqIDs, "ins_missing")
	for i := 97; i >= 0; i-- {
		reqIDs = append(reqIDs, base.instances[i].ID)
	}
	reqIDs = append(reqIDs, base.instances[0].ID)

	st := newPR9CountingStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	res, err := svc.PreviewDelete(pr9MemberCtx("ten_1", "usr_1"), reqIDs, false)
	require.NoError(t, err)
	require.Equal(t, int64(1), st.txCount.Load())
	require.True(t, st.scopes[0].ReadOnly)
	require.LessOrEqual(t, st.queries.Load(), int64(6), "100-instance PreviewDelete must run in <=6 SQL queries (was 600)")
	require.Len(t, res.Items, 97)
	require.Equal(t, "ins_097", res.Items[0].InstanceID)
	require.Equal(t, "ins_000", res.Items[len(res.Items)-1].InstanceID)
	for _, it := range res.Items {
		require.NotEqual(t, base.instances[4].ID, it.InstanceID, "other member's instance must be silently omitted")
	}
	require.Equal(t, 1, res.ImmediatePurgeCount)
	require.Equal(t, 0, res.RecoveryBlockedCount)
	require.Equal(t, 1, res.RecoveryProtectedCount)
	require.Equal(t, 2, res.IneligibleCount)
	require.Equal(t, 93, res.GracePeriodCount)

	st.reset()
	forceRes, err := svc.PreviewDelete(pr9AdminCtx("ten_1", "usr_1"), reqIDs, true)
	require.NoError(t, err)
	require.LessOrEqual(t, st.queries.Load(), int64(4), "force=true PreviewDelete must skip lifecycle queries (<=4 SQL)")
	require.Equal(t, int64(0), st.queryCount("ListLifecyclePolicies"))
	require.Equal(t, 1, forceRes.RecoveryBlockedCount)
	require.Equal(t, 1, forceRes.RecoveryProtectedCount)
	require.Equal(t, 1, forceRes.IneligibleCount)
	require.Equal(t, 95, forceRes.ImmediatePurgeCount)
}

type pr9FakeEgress struct {
	calls   atomic.Int64
	allowed map[string]bool
	lastReq []domain.EgressTarget
	err     error
}

func (e *pr9FakeEgress) CapabilityEgress(_ context.Context, _ string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	e.calls.Add(1)
	e.lastReq = slices.Clone(targets)
	if e.err != nil {
		return nil, e.err
	}
	out := make([]CapabilityEgress, 0, len(targets))
	for _, t := range targets {
		st := domain.EgressMissing
		if e.allowed[t.Domain] {
			st = domain.EgressAllowed
		}
		out = append(out, CapabilityEgress{EgressTarget: t, Status: st})
	}
	return out, nil
}

func (e *pr9FakeEgress) AllowCapabilityEgress(context.Context, AllowEgressInput) ([]CapabilityEgress, error) {
	return nil, nil
}

func (e *pr9FakeEgress) AllowCapabilityEgressTx(context.Context, *sqlc.Queries, pgx.Tx, string, string, AllowEgressInput) error {
	return nil
}

type pr9PluginVersionsDB struct {
	plugin   sqlc.AgentPlugin
	versions []sqlc.ListAgentPluginVersionsRow
}

func (d *pr9PluginVersionsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *pr9PluginVersionsDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "-- name: ListAgentPluginVersions ") {
		return newPR9StructRows(d.versions), nil
	}
	return fakeEmptyRows{}, nil
}

func (d *pr9PluginVersionsDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "-- name: GetAgentPluginForUpdate ") {
		return pr9StructRow[sqlc.AgentPlugin]{item: d.plugin}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func TestListAgentPluginVersionsSingleCapabilityEgress(t *testing.T) {
	t.Parallel()
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	versions := make([]sqlc.ListAgentPluginVersionsRow, 0, 100)
	for i := 0; i < 100; i++ {
		var domains []string
		switch i % 4 {
		case 0:
			domains = []string{"blocked-b.example", "allowed.example", "blocked-a.example", "blocked-b.example"}
		case 1:
			domains = []string{"allowed.example"}
		case 2:
			domains = nil
		case 3:
			domains = []string{fmt.Sprintf("v-%02d.example", i%10), "blocked-a.example"}
		}
		mJSON, err := json.Marshal(capability.Manifest{Name: "p", Version: "1.0.0", Domains: domains})
		require.NoError(t, err)
		versions = append(versions, sqlc.ListAgentPluginVersionsRow{
			ID: fmt.Sprintf("apv_%03d", i), TenantID: "ten_1", PluginID: "ap_1", Version: int32(i + 1),
			Source: []byte(`{"type":"upload"}`), Manifest: mJSON, CreatedAt: now,
		})
	}
	db := &pr9PluginVersionsDB{
		plugin:   sqlc.AgentPlugin{ID: "ap_1", TenantID: "ten_1", Name: "demo", Agent: "claude-code", Status: domain.CapabilityActive, SecretRefs: []byte("[]")},
		versions: versions,
	}
	egress := &pr9FakeEgress{allowed: map[string]bool{"allowed.example": true}}
	svc := NewCapabilityService(newPR9CountingStore(db), nil, nil, nil, nil)
	svc.SetEgress(egress)

	out, err := svc.ListAgentPluginVersions(pluginAdminCtx(), "ap_1")
	require.NoError(t, err)
	require.Len(t, out, 100)
	require.Equal(t, int64(1), egress.calls.Load(), "100 versions must trigger exactly 1 CapabilityEgress call")
	require.Equal(t, []string{"blocked-b.example", "blocked-a.example"}, out[0].UncoveredDomains)
	require.Empty(t, out[1].UncoveredDomains)
	require.NotNil(t, out[1].UncoveredDomains)
	require.Empty(t, out[2].UncoveredDomains)
	require.Equal(t, []string{"v-03.example", "blocked-a.example"}, out[3].UncoveredDomains)

	egress.calls.Store(0)
	db.versions = []sqlc.ListAgentPluginVersionsRow{versions[2]}
	outEmpty, err := svc.ListAgentPluginVersions(pluginAdminCtx(), "ap_1")
	require.NoError(t, err)
	require.Len(t, outEmpty, 1)
	require.Equal(t, int64(0), egress.calls.Load())
}

type pr9CatalogDB struct {
	runtimes      []sqlc.RuntimeVersion
	verifications []sqlc.RuntimeVerification
}

func (d *pr9CatalogDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *pr9CatalogDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListRuntimeVersions "):
		return newPR9StructRows(d.runtimes), nil
	case strings.Contains(query, "-- name: ListLatestRuntimeVerificationsByIDs "):
		return newPR9StructRows(d.verifications), nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *pr9CatalogDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func TestListRuntimesBatchedVerifications(t *testing.T) {
	t.Parallel()
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	runtimes := make([]sqlc.RuntimeVersion, 50)
	var vers []sqlc.RuntimeVerification
	for i := range runtimes {
		id := fmt.Sprintf("rt_%03d", i)
		runtimes[i] = sqlc.RuntimeVersion{
			ID: id, Version: fmt.Sprintf("1.0.%d", i), ImageRef: "example.org/rt@sha256:" + strings.Repeat("a", 64),
			T3Version: "1.0.0", AgentConstraints: []byte(`{}`), InstalledClis: []byte(`{}`), MetadataSources: []byte(`{}`),
			Status: domain.RuntimePublished, MetadataRevision: 2, CreatedAt: now, UpdatedAt: now,
		}
		switch i % 3 {
		case 0:
			vers = append(vers, sqlc.RuntimeVerification{
				ID: fmt.Sprintf("rv_%03d", i), RuntimeVersionID: id, Status: "passed", Report: []byte(`{}`),
				MetadataRevision: 2, CreatedAt: now, UpdatedAt: now,
			})
		case 1:
			vers = append(vers, sqlc.RuntimeVerification{
				ID: fmt.Sprintf("rv_stale_%03d", i), RuntimeVersionID: id, Status: "passed", Report: []byte(`{}`),
				MetadataRevision: 1, CreatedAt: now, UpdatedAt: now,
			})
		}
	}
	st := newPR9CountingStore(&pr9CatalogDB{runtimes: runtimes, verifications: vers})
	svc := NewCatalogService(st, nil, clocktest.New(now.Time))

	out, err := svc.ListRuntimes(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 50)
	require.Equal(t, int64(2), st.queries.Load(), "ListRuntimes must execute exactly 2 SQL queries for 50 runtimes")
	require.NotNil(t, out[0].LatestVerification)
	require.Equal(t, "rv_000", out[0].LatestVerification.ID)
	require.Nil(t, out[1].LatestVerification, "stale metadata_revision verification must be filtered out")
	require.Nil(t, out[2].LatestVerification, "runtime with no verification must have nil LatestVerification")
}

type pr9ModelProviderDB struct {
	rows    []sqlc.ListModelProvidersWithLast4Row
	lastSQL string
}

func (d *pr9ModelProviderDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *pr9ModelProviderDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.lastSQL = query
	if strings.Contains(query, "-- name: ListModelProvidersWithLast4 ") {
		return newPR9StructRows(d.rows), nil
	}
	return fakeEmptyRows{}, nil
}

func (d *pr9ModelProviderDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func TestModelProviderListSingleJoinLast4Only(t *testing.T) {
	t.Parallel()
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	rows := make([]sqlc.ListModelProvidersWithLast4Row, 50)
	for i := range rows {
		rows[i] = sqlc.ListModelProvidersWithLast4Row{
			ID: fmt.Sprintf("mp_%03d", i), TenantID: "ten_1", Type: fmt.Sprintf("type_%03d", i),
			Name: fmt.Sprintf("Provider %d", i), Models: []byte(`[]`), ApiKeyLast4: "0000",
			CredentialMode: domain.CredentialSubstitute, CreatedAt: now, UpdatedAt: now,
		}
		if i%2 == 0 {
			rows[i].SecretID = text(fmt.Sprintf("sec_%03d", i))
			rows[i].SecretLast4 = text(fmt.Sprintf("%04d", 1000+i))
		}
	}
	db := &pr9ModelProviderDB{rows: rows}
	st := newPR9CountingStore(db)
	svc := NewModelProviderService(st, nil, nil)

	out, err := svc.List(pr9AdminCtx("ten_1", "usr_1"))
	require.NoError(t, err)
	require.Len(t, out, 50)
	require.Equal(t, int64(1), st.queries.Load(), "ModelProviderService.List must run in 1 SQL query")
	require.True(t, st.scopes[0].ReadOnly)
	require.NotContains(t, db.lastSQL, "value_enc", "ListModelProvidersWithLast4 must never select value_enc")
	require.NotContains(t, db.lastSQL, "api_key_enc", "ListModelProvidersWithLast4 must never select api_key_enc")
	require.Equal(t, "1000", out[0].KeyLast4)
	require.Equal(t, "0000", out[1].KeyLast4)

	db.rows = []sqlc.ListModelProvidersWithLast4Row{{
		ID: "mp_bad", TenantID: "ten_1", Type: "openai", Models: []byte(`[]`), SecretID: text("sec_missing"),
	}}
	_, err = svc.List(pr9AdminCtx("ten_1", "usr_1"))
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

type pr9SecretsDB struct {
	secrets       []sqlc.Secret
	ownerRole     string
	lockedIDsArg  []string
	addedIDsArg   []string
	roleCalls     atomic.Int64
	bulkAddCalls  atomic.Int64
	singleAddCall atomic.Int64
}

func (d *pr9SecretsDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "-- name: AddInstanceSecretBindings "):
		d.bulkAddCalls.Add(1)
		d.addedIDsArg = slices.Clone(args[2].([]string))
	case strings.Contains(query, "-- name: AddInstanceSecretBinding "):
		d.singleAddCall.Add(1)
	}
	return pgconn.CommandTag{}, nil
}

func (d *pr9SecretsDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstanceSecretBindingViews "):
		out := make([]sqlc.ListInstanceSecretBindingViewsRow, 0, len(d.secrets))
		for _, s := range d.secrets {
			out = append(out, projectSecretBindingViewRow(s))
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListInstanceSecretBindings "):
		return newPR9StructRows(d.secrets), nil
	case strings.Contains(query, "-- name: GetSecretsForUpdateByIDs "):
		reqIDs := args[1].([]string)
		d.lockedIDsArg = slices.Clone(reqIDs)
		want := map[string]bool{}
		for _, id := range reqIDs {
			want[id] = true
		}
		var out []sqlc.Secret
		for _, s := range d.secrets {
			if want[s.ID] {
				out = append(out, s)
			}
		}
		slices.SortFunc(out, func(a, b sqlc.Secret) int { return strings.Compare(a.ID, b.ID) })
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListMcpServers "):
		return fakeEmptyRows{}, nil
	case strings.Contains(query, "-- name: ListTenantModelProviderTypes "):
		return fakeEmptyRows{}, nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *pr9SecretsDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		d.roleCalls.Add(1)
		if d.ownerRole == "" {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = d.ownerRole
			return nil
		}}
	case strings.Contains(query, "-- name: GetPlatformSettings "):
		return pr9StructRow[sqlc.PlatformSetting]{item: sqlc.PlatformSetting{}}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{}`)
			return nil
		}}
	default:
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	}
}

func TestSecretServiceBatchingHoistedRoleAndSortedLock(t *testing.T) {
	t.Parallel()
	box, err := secret.New(bytes.Repeat([]byte{0x11}, 32))
	require.NoError(t, err)
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "ten_1", ProjectID: "prj_1", OwnerID: "usr_1"}
	secrets := make([]sqlc.Secret, 50)
	unsortedIDs := make([]string, 0, 55)
	for i := range secrets {
		id := fmt.Sprintf("sec_%02d", i)
		enc, err := box.Seal([]byte("val-"+id), secretPurpose("ten_1", id))
		require.NoError(t, err)
		secrets[i] = sqlc.Secret{
			ID: id, TenantID: "ten_1", Scope: domain.SecretScopeTenant,
			Name: "s-" + id, Type: domain.SecretTypeEnv, EnvName: fmt.Sprintf("APP_VAR_%02d", i),
			FileName: fmt.Sprintf("app_var_%02d", i), ValueEnc: enc, Last4: "1234",
			Purpose: domain.SecretPurposeGeneral,
		}
	}
	for i := 49; i >= 0; i-- {
		unsortedIDs = append(unsortedIDs, secrets[i].ID)
	}
	unsortedIDs = append(unsortedIDs, secrets[0].ID, secrets[49].ID)

	db := &pr9SecretsDB{secrets: secrets, ownerRole: "project_member"}
	st := newPR9CountingStore(db)
	q := st.Queries()

	bindings, err := instanceBindings(context.Background(), q, inst)
	require.NoError(t, err)
	require.Len(t, bindings, 50)
	require.Equal(t, int64(1), db.roleCalls.Load(), "instanceBindings must hoist projectRole once")
	for _, b := range bindings {
		require.True(t, b.Usable)
	}

	db.roleCalls.Store(0)
	require.NoError(t, bindInstanceSecrets(context.Background(), q, inst, unsortedIDs, true))
	require.Equal(t, int64(1), db.roleCalls.Load(), "bindInstanceSecrets must hoist projectRole once")
	require.Equal(t, int64(1), db.bulkAddCalls.Load(), "bindInstanceSecrets must bulk insert via AddInstanceSecretBindings")
	require.Equal(t, int64(0), db.singleAddCall.Load())
	require.True(t, slices.IsSorted(db.lockedIDsArg), "locked secret IDs must be sorted")
	require.Len(t, db.lockedIDsArg, 50)
	require.Equal(t, db.lockedIDsArg, db.addedIDsArg)

	err = bindInstanceSecrets(context.Background(), q, inst, []string{"sec_99_missing", "sec_00", "sec_98_missing"}, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "sec_98_missing")

	db.roleCalls.Store(0)
	out, used, skipped, err := instanceSecrets(context.Background(), q, box, inst, domain.SecretDeliveryReadiness{
		UserIsolation: true, SecretInjectionReady: true,
	})
	require.NoError(t, err)
	require.Len(t, out, 50)
	require.Len(t, used, 50)
	require.Empty(t, skipped)
	require.Equal(t, int64(1), db.roleCalls.Load(), "instanceSecrets must hoist projectRole once")
}

type pr9AuditDB struct {
	lastSQL string
}

func (d *pr9AuditDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	d.lastSQL = query
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *pr9AuditDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return fakeEmptyRows{}, nil
}

func (d *pr9AuditDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func TestAuditServiceRecordFailureDirect1RTT(t *testing.T) {
	t.Parallel()
	db := &pr9AuditDB{}
	st := newPR9CountingStore(db)
	svc := NewAuditService(st, audit.NewRecorder(clocktest.New(time.Now().UTC())))

	require.NoError(t, svc.RecordFailure(context.Background(), audit.Entry{Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_1"}))
	require.Equal(t, int64(0), st.txCount.Load(), "non-idempotent RecordFailure must skip WithTx")
	require.Equal(t, int64(1), st.queryCount("InsertAuditLog"))

	st.reset()
	require.NoError(t, svc.RecordFailure(pr9AdminCtx("ten_1", "usr_1"), audit.Entry{ID: "aud_fixed_ten", Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_1"}))
	require.Equal(t, int64(1), st.txCount.Load(), "idempotent RecordFailure must run in WithScope")
	require.Equal(t, int64(1), st.queryCount("InsertAuditLogIdempotent"))
	require.Equal(t, "ten_1", st.scopes[0].TenantID)
	require.False(t, st.scopes[0].Platform)

	st.reset()
	require.NoError(t, svc.RecordFailure(context.Background(), audit.Entry{ID: "aud_fixed_plat", Action: "login", ResourceType: "session", ResourceID: "ses_1"}))
	require.Equal(t, int64(1), st.txCount.Load())
	require.Equal(t, int64(1), st.queryCount("InsertAuditLogIdempotent"))
	require.True(t, st.scopes[0].Platform, "platform idempotent RecordFailure must set Platform scope for ON CONFLICT SELECT RLS")
}

type pr9ExportAuditRecord struct {
	result string
	phase  string
}

type pr9ExportDB struct {
	tenant        sqlc.Tenant
	totalAudits   int
	auditInserted atomic.Int64
	failAuditOn   int64
	auditErr      error
	audits        []pr9ExportAuditRecord
	mu            sync.Mutex
	payload       []byte
}

func (d *pr9ExportDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		n := d.auditInserted.Add(1)
		if d.failAuditOn > 0 && n == d.failAuditOn {
			return pgconn.CommandTag{}, d.auditErr
		}
		rec := pr9ExportAuditRecord{}
		if len(args) >= 12 {
			if r, ok := args[11].(string); ok {
				rec.result = r
			}
		}
		if len(args) >= 11 {
			if raw, ok := args[10].([]byte); ok {
				var p map[string]any
				if json.Unmarshal(raw, &p) == nil {
					if ph, ok := p["phase"].(string); ok {
						rec.phase = ph
					}
				}
			}
		}
		d.mu.Lock()
		d.audits = append(d.audits, rec)
		d.mu.Unlock()
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *pr9ExportDB) auditSnapshot() []pr9ExportAuditRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.audits)
}

func (d *pr9ExportDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	switch {
	case strings.Contains(query, "-- name: ListMembersPage "):
		if args[3].(pgtype.Timestamptz).Valid {
			return fakeEmptyRows{}, nil
		}
		return newPR9StructRows([]sqlc.ListMembersPageRow{{
			UserID: "usr_1", Email: "a@example.com", Name: "Alice", Role: "tenant_admin", Status: "active", CreatedAt: now,
		}}), nil
	case strings.Contains(query, "-- name: ListProjects "):
		return newPR9StructRows([]sqlc.Project{{
			ID: "prj_1", TenantID: d.tenant.ID, Slug: "default", Name: "Default", Status: "active", CreatedAt: now,
		}}), nil
	case strings.Contains(query, "-- name: ListInstancesPage "):
		if args[8].(pgtype.Timestamptz).Valid {
			return fakeEmptyRows{}, nil
		}
		return newPR9StructRows([]sqlc.AgentInstance{{
			ID: "ins_1", TenantID: d.tenant.ID, ProjectID: "prj_1", OwnerID: "usr_1", Name: "dev", State: "running",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			SandboxLevel: "standard", RuntimeVersionID: "rt_1", CreatedAt: now,
		}}), nil
	case strings.Contains(query, "-- name: ListAuditLogsPage "):
		beforeID := args[9].(pgtype.Text)
		limit := int(args[10].(int32))
		start := 0
		if beforeID.Valid {
			_, _ = fmt.Sscanf(beforeID.String, "aud_%07d", &start)
			start++
		}
		if start >= d.totalAudits {
			return fakeEmptyRows{}, nil
		}
		end := min(start+limit, d.totalAudits)
		out := make([]sqlc.AuditLog, 0, end-start)
		payload := d.payload
		if len(payload) == 0 {
			payload = []byte(`{"k":"v"}`)
		}
		for i := start; i < end; i++ {
			out = append(out, sqlc.AuditLog{
				ID: fmt.Sprintf("aud_%07d", i), TenantID: text(d.tenant.ID), ActorType: "user", ActorID: "usr_1",
				ActorRole: "tenant_admin", Action: "updateInstance", ResourceType: "instance", ResourceID: "ins_1",
				ParamsDigest: payload, Result: "success", CreatedAt: now,
			})
		}
		return newPR9StructRows(out), nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *pr9ExportDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "-- name: GetTenant ") {
		return pr9StructRow[sqlc.Tenant]{item: d.tenant}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

type pr9NoActiveTxWriter struct {
	st                  *pr9CountingStore
	db                  *pr9ExportDB
	dst                 io.Writer
	firstWriteQ         int64
	firstWriteAudits    []pr9ExportAuditRecord
	writes              int
	maxActiveTx         int64
	failAfter           int
	failOnCentralDirEOF bool
}

func (w *pr9NoActiveTxWriter) Write(p []byte) (int, error) {
	if active := w.st.activeTx.Load(); active > w.maxActiveTx {
		w.maxActiveTx = active
	}
	w.writes++
	if w.writes == 1 {
		w.firstWriteQ = w.st.queryCount("ListAuditLogsPage")
		if w.db != nil {
			w.firstWriteAudits = w.db.auditSnapshot()
		}
	}
	if w.failOnCentralDirEOF && bytes.Contains(p, []byte("PK\x05\x06")) {
		return 0, io.ErrClosedPipe
	}
	if w.failAfter > 0 && w.writes >= w.failAfter {
		return 0, io.ErrClosedPipe
	}
	return w.dst.Write(p)
}

func TestTenantExportStreamingNeverHoldsDBTxAcrossWritesAndAudits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &pr9ExportDB{
		tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
		totalAudits: 2500,
	}
	st := newPR9CountingStore(db)
	svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))

	var buf bytes.Buffer
	cw := &pr9NoActiveTxWriter{st: st, db: db, dst: &buf}
	prep, err := svc.PrepareExport(pr9AdminCtx("ten_1", "usr_1"), TenantExportInput{})
	require.NoError(t, err)
	require.Equal(t, []pr9ExportAuditRecord{{result: audit.ResultSuccess, phase: "started"}}, db.auditSnapshot(),
		"PrepareExport must commit durable pre-disclosure audit before streaming begins")

	m, err := svc.StreamExport(pr9AdminCtx("ten_1", "usr_1"), prep, cw)
	require.NoError(t, err)
	require.Equal(t, int64(0), cw.maxActiveTx, "DB transaction MUST NOT be held open while writing to client stream")
	require.Equal(t, int64(0), cw.firstWriteQ, "first stream bytes must flush before audit_logs pagination completes (fast TTFB)")
	require.Equal(t, []pr9ExportAuditRecord{{result: audit.ResultSuccess, phase: "started"}}, cw.firstWriteAudits,
		"completed audit must not be recorded before final archive flush")
	require.Equal(t, 2500, m.Counts.AuditLogs)
	require.False(t, m.AuditTruncated)
	require.Equal(t, []pr9ExportAuditRecord{
		{result: audit.ResultSuccess, phase: "started"},
		{result: audit.ResultSuccess, phase: "completed"},
	}, db.auditSnapshot())

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if f.Name == "audit_logs.csv" {
			rc, err := f.Open()
			require.NoError(t, err)
			recs, err := csv.NewReader(rc).ReadAll()
			require.NoError(t, err)
			require.NoError(t, rc.Close())
			require.Len(t, recs, 2501)
		}
	}
	for _, want := range []string{"members.csv", "projects.csv", "instances.csv", "audit_logs.csv", "manifest.json"} {
		require.True(t, names[want], "missing %s", want)
	}

	db.mu.Lock()
	db.audits = nil
	db.mu.Unlock()
	cwFail := &pr9NoActiveTxWriter{st: st, dst: io.Discard, failAfter: 2}
	_, err = svc.StreamExport(pr9AdminCtx("ten_1", "usr_1"), prep, cwFail)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Equal(t, int64(0), cwFail.maxActiveTx)
	require.Equal(t, []pr9ExportAuditRecord{{result: audit.ResultFailure, phase: "failed"}}, db.auditSnapshot(),
		"aborted export must record terminal failure audit")
}

func TestTenantExportAuditFailureAndFinalFlushFailureMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("pre_disclosure_audit_failure_prevents_disclosure", func(t *testing.T) {
		db := &pr9ExportDB{
			tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
			totalAudits: 100,
			failAuditOn: 1,
			auditErr:    io.ErrUnexpectedEOF,
		}
		st := newPR9CountingStore(db)
		svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
		var buf bytes.Buffer
		_, err := svc.Export(pr9AdminCtx("ten_1", "usr_1"), TenantExportInput{}, &buf)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Zero(t, buf.Len(), "no sensitive bytes may be disclosed when pre-disclosure audit fails")
		require.Zero(t, st.queryCount("ListMembersPage"))
		require.Zero(t, st.queryCount("ListAuditLogsPage"))
	})

	t.Run("final_central_directory_flush_failure_records_failure_never_success", func(t *testing.T) {
		db := &pr9ExportDB{
			tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
			totalAudits: 50,
		}
		st := newPR9CountingStore(db)
		svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
		prep, err := svc.PrepareExport(pr9AdminCtx("ten_1", "usr_1"), TenantExportInput{})
		require.NoError(t, err)

		cw := &pr9NoActiveTxWriter{st: st, dst: io.Discard, failOnCentralDirEOF: true}
		_, err = svc.StreamExport(pr9AdminCtx("ten_1", "usr_1"), prep, cw)
		require.ErrorIs(t, err, io.ErrClosedPipe)
		require.Equal(t, []pr9ExportAuditRecord{
			{result: audit.ResultSuccess, phase: "started"},
			{result: audit.ResultFailure, phase: "failed"},
		}, db.auditSnapshot(), "failure during final zw.Close()/bw.Flush() must persist failure, never completed success")
	})

	t.Run("terminal_audit_failure_after_partial_delivery_is_surfaced", func(t *testing.T) {
		auditDown := fmt.Errorf("audit store unavailable")
		db := &pr9ExportDB{
			tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
			totalAudits: 100,
			failAuditOn: 2,
			auditErr:    auditDown,
		}
		st := newPR9CountingStore(db)
		svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
		prep, err := svc.PrepareExport(pr9AdminCtx("ten_1", "usr_1"), TenantExportInput{})
		require.NoError(t, err)

		cw := &pr9NoActiveTxWriter{st: st, dst: io.Discard, failAfter: 1}
		_, err = svc.StreamExport(pr9AdminCtx("ten_1", "usr_1"), prep, cw)
		require.ErrorIs(t, err, io.ErrClosedPipe)
		require.ErrorIs(t, err, auditDown, "audit persistence failure after partial delivery must be surfaced")
	})
}

func TestTenantExportStreaming500kBoundedHeapAndTruncation(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &pr9ExportDB{
		tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
		totalAudits: maxExportAuditRows + 5,
		payload:     bytes.Repeat([]byte("a"), 256),
	}
	st := newPR9CountingStore(db)
	svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))

	prep, err := svc.PrepareExport(pr9AdminCtx("ten_1", "usr_1"), TenantExportInput{})
	require.NoError(t, err)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	cw := &pr9NoActiveTxWriter{st: st, dst: io.Discard}
	m, err := svc.StreamExport(pr9AdminCtx("ten_1", "usr_1"), prep, cw)
	require.NoError(t, err)
	runtime.GC()
	runtime.ReadMemStats(&after)

	require.Equal(t, maxExportAuditRows, m.Counts.AuditLogs)
	require.True(t, m.AuditTruncated)
	require.Equal(t, int64(0), cw.maxActiveTx)
	require.Less(t, after.HeapAlloc, before.HeapAlloc+(20<<20), "500k streaming export must keep retained heap bounded")
}

func BenchmarkPR9_Win1_LifecycleTimes_100(b *testing.B) {
	db := buildBadConditionLifecycleFixture(100)
	views := newInstanceViews(db.instances)
	ctx := pr9AdminCtx("ten_1", "usr_1")

	b.Run("Before_NPlus1", func(b *testing.B) {
		st := newPR9CountingStore(db)
		q := st.Queries()
		b.ResetTimer()
		for b.Loop() {
			for _, inst := range db.instances {
				if _, err := instanceLifecycle(ctx, q, inst); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	})

	b.Run("After_Batched", func(b *testing.B) {
		st := newPR9CountingStore(db)
		svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.LifecycleTimes(ctx, views); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
		b.ReportMetric(float64(st.txCount.Load())/float64(b.N), "tx/op")
	})
}

func BenchmarkPR9_Win2_PreviewDelete_100(b *testing.B) {
	base := buildBadConditionLifecycleFixture(100)
	db := &pr9PreviewDeleteDB{pr9LifecycleDB: base, recoveries: map[string]bool{}, activeOps: map[string]bool{}}
	ids := make([]string, len(base.instances))
	for i, inst := range base.instances {
		ids[i] = inst.ID
	}
	for p := 0; p < 20; p++ {
		db.roles = append(db.roles, sqlc.ListProjectRolesOfUserRow{ProjectID: fmt.Sprintf("prj_%02d", p), Role: "project_member"})
	}
	ctx := pr9MemberCtx("ten_1", "usr_1")
	st := newPR9CountingStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(time.Now().UTC()), nil, ConnectOptions{})
	b.ResetTimer()
	for b.Loop() {
		if _, err := svc.PreviewDelete(ctx, ids, false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	b.ReportMetric(float64(st.txCount.Load())/float64(b.N), "tx/op")
}

func BenchmarkPR9_Win3_ListAgentPluginVersions_100(b *testing.B) {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	versions := make([]sqlc.ListAgentPluginVersionsRow, 100)
	for i := range versions {
		mJSON, _ := json.Marshal(capability.Manifest{Name: "p", Version: "1.0.0", Domains: []string{"api.example.com", fmt.Sprintf("d%d.example.com", i%10)}})
		versions[i] = sqlc.ListAgentPluginVersionsRow{
			ID: fmt.Sprintf("apv_%03d", i), TenantID: "ten_1", PluginID: "ap_1", Version: int32(i + 1),
			Source: []byte(`{"type":"upload"}`), Manifest: mJSON, CreatedAt: now,
		}
	}
	db := &pr9PluginVersionsDB{
		plugin:   sqlc.AgentPlugin{ID: "ap_1", TenantID: "ten_1", Name: "demo", Agent: "claude-code", Status: domain.CapabilityActive, SecretRefs: []byte("[]")},
		versions: versions,
	}
	egress := &pr9FakeEgress{allowed: map[string]bool{"api.example.com": true}}
	svc := NewCapabilityService(newPR9CountingStore(db), nil, nil, nil, nil)
	svc.SetEgress(egress)
	ctx := pluginAdminCtx()
	b.ResetTimer()
	for b.Loop() {
		if _, err := svc.ListAgentPluginVersions(ctx, "ap_1"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(egress.calls.Load())/float64(b.N), "egress_calls/op")
}

func BenchmarkPR9_Win4_CatalogAndModelProviders_100(b *testing.B) {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Valid: true}
	runtimes := make([]sqlc.RuntimeVersion, 100)
	vers := make([]sqlc.RuntimeVerification, 100)
	for i := range runtimes {
		id := fmt.Sprintf("rt_%03d", i)
		runtimes[i] = sqlc.RuntimeVersion{
			ID: id, Version: fmt.Sprintf("1.0.%d", i), ImageRef: "example.org/rt@sha256:" + strings.Repeat("a", 64),
			T3Version: "1.0.0", AgentConstraints: []byte(`{}`), InstalledClis: []byte(`{}`), MetadataSources: []byte(`{}`),
			Status: domain.RuntimePublished, MetadataRevision: 1, CreatedAt: now, UpdatedAt: now,
		}
		vers[i] = sqlc.RuntimeVerification{
			ID: fmt.Sprintf("rv_%03d", i), RuntimeVersionID: id, Status: "passed", Report: []byte(`{}`),
			MetadataRevision: 1, CreatedAt: now, UpdatedAt: now,
		}
	}
	b.Run("ListRuntimes_100", func(b *testing.B) {
		st := newPR9CountingStore(&pr9CatalogDB{runtimes: runtimes, verifications: vers})
		svc := NewCatalogService(st, nil, clocktest.New(now.Time))
		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.ListRuntimes(context.Background()); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	})

	mpRows := make([]sqlc.ListModelProvidersWithLast4Row, 100)
	for i := range mpRows {
		mpRows[i] = sqlc.ListModelProvidersWithLast4Row{
			ID: fmt.Sprintf("mp_%03d", i), TenantID: "ten_1", Type: fmt.Sprintf("t_%03d", i),
			Name: "P", Models: []byte(`[]`), SecretID: text(fmt.Sprintf("sec_%03d", i)), SecretLast4: text("1234"),
			CredentialMode: domain.CredentialSubstitute, CreatedAt: now, UpdatedAt: now,
		}
	}
	b.Run("ModelProviderList_100", func(b *testing.B) {
		st := newPR9CountingStore(&pr9ModelProviderDB{rows: mpRows})
		svc := NewModelProviderService(st, nil, nil)
		ctx := pr9AdminCtx("ten_1", "usr_1")
		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.List(ctx); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	})
}

func BenchmarkPR9_Win5_Secrets_50(b *testing.B) {
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "ten_1", ProjectID: "prj_1", OwnerID: "usr_1"}
	secrets := make([]sqlc.Secret, 50)
	ids := make([]string, 50)
	for i := range secrets {
		id := fmt.Sprintf("sec_%02d", i)
		ids[i] = id
		secrets[i] = sqlc.Secret{
			ID: id, TenantID: "ten_1", Scope: domain.SecretScopeTenant, Name: id, Type: domain.SecretTypeEnv,
			EnvName: fmt.Sprintf("V_%02d", i), FileName: fmt.Sprintf("v_%02d", i), Purpose: domain.SecretPurposeGeneral,
		}
	}
	b.Run("instanceBindings_50", func(b *testing.B) {
		db := &pr9SecretsDB{secrets: secrets, ownerRole: "project_member"}
		st := newPR9CountingStore(db)
		q := st.Queries()
		b.ResetTimer()
		for b.Loop() {
			if _, err := instanceBindings(context.Background(), q, inst); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	})
	b.Run("bindInstanceSecrets_50", func(b *testing.B) {
		db := &pr9SecretsDB{secrets: secrets, ownerRole: "project_member"}
		st := newPR9CountingStore(db)
		q := st.Queries()
		b.ResetTimer()
		for b.Loop() {
			if err := bindInstanceSecrets(context.Background(), q, inst, ids, true); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
	})
}

func BenchmarkPR9_Win6_AuditRecordFailure(b *testing.B) {
	db := &pr9AuditDB{}
	st := newPR9CountingStore(db)
	svc := NewAuditService(st, audit.NewRecorder(clocktest.New(time.Now().UTC())))
	entry := audit.Entry{Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_1"}
	b.ResetTimer()
	for b.Loop() {
		if err := svc.RecordFailure(context.Background(), entry); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(st.txCount.Load())/float64(b.N), "tx/op")
	b.ReportMetric(float64(st.queries.Load())/float64(b.N), "sql/op")
}

func BenchmarkPR9_Win7_TenantExport_50kAudits(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &pr9ExportDB{
		tenant:      sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"},
		totalAudits: 50_000,
		payload:     bytes.Repeat([]byte("x"), 256),
	}
	st := newPR9CountingStore(db)
	svc := NewTenantExportService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
	ctx := pr9AdminCtx("ten_1", "usr_1")

	b.Run("Buffered_bytesBuffer", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var buf bytes.Buffer
			if _, err := svc.Export(ctx, TenantExportInput{}, &buf); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Streaming_ioDiscard", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			prep, err := svc.PrepareExport(ctx, TenantExportInput{})
			if err != nil {
				b.Fatal(err)
			}
			if _, err := svc.StreamExport(ctx, prep, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
}
