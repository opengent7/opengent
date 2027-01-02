package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayCachePayloadParsingMatrix(t *testing.T) {
	cases := []struct {
		name      string
		payload   []byte
		wantScope modelGatewayCacheInvalidationScope
		wantTID   string
	}{
		{name: "nil payload", payload: nil, wantScope: modelGatewayCacheScopeAll, wantTID: ""},
		{name: "empty payload", payload: []byte(""), wantScope: modelGatewayCacheScopeAll, wantTID: ""},
		{name: "whitespace payload", payload: []byte(" \t\n "), wantScope: modelGatewayCacheScopeAll, wantTID: ""},
		{name: "wildcard", payload: []byte("*"), wantScope: modelGatewayCacheScopeAll, wantTID: ""},
		{name: "padded wildcard", payload: []byte(" * "), wantScope: modelGatewayCacheScopeAll, wantTID: ""},
		{name: "plain tenant", payload: []byte("tnt_1"), wantScope: modelGatewayCacheScopeAll, wantTID: "tnt_1"},
		{name: "padded plain tenant", payload: []byte("  tnt_1\n"), wantScope: modelGatewayCacheScopeAll, wantTID: "tnt_1"},
		{name: "route tenant", payload: []byte("route:tnt_1"), wantScope: modelGatewayCacheScopeRoute, wantTID: "tnt_1"},
		{name: "padded route tenant", payload: []byte(" route: tnt_1 "), wantScope: modelGatewayCacheScopeRoute, wantTID: "tnt_1"},
		{name: "route empty tenant", payload: []byte("route:"), wantScope: modelGatewayCacheScopeRoute, wantTID: ""},
		{name: "route whitespace tenant", payload: []byte("route:   "), wantScope: modelGatewayCacheScopeRoute, wantTID: ""},
		{name: "route wildcard", payload: []byte("route:*"), wantScope: modelGatewayCacheScopeRoute, wantTID: ""},
		{name: "route padded wildcard", payload: []byte("route: * "), wantScope: modelGatewayCacheScopeRoute, wantTID: ""},
		{name: "uppercase prefix fails safe to full scope", payload: []byte("ROUTE:tnt_1"), wantScope: modelGatewayCacheScopeAll, wantTID: "ROUTE:tnt_1"},
		{name: "missing colon fails safe to full scope", payload: []byte("route"), wantScope: modelGatewayCacheScopeAll, wantTID: "route"},
		{name: "unknown prefix fails safe to full scope", payload: []byte("cred:tnt_1"), wantScope: modelGatewayCacheScopeAll, wantTID: "cred:tnt_1"},
		{name: "double route prefix strips once", payload: []byte("route:route:tnt_1"), wantScope: modelGatewayCacheScopeRoute, wantTID: "route:tnt_1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotScope, gotTID := parseModelGatewayCachePayload(tc.payload)
			if gotScope != tc.wantScope || gotTID != tc.wantTID {
				t.Fatalf("parseModelGatewayCachePayload(%q) = (%d, %q), want (%d, %q)",
					string(tc.payload), gotScope, gotTID, tc.wantScope, tc.wantTID)
			}
		})
	}

	if got := modelGatewayCacheRoutePayload("tnt_1"); got != "route:tnt_1" {
		t.Fatalf("modelGatewayCacheRoutePayload(tnt_1) = %q, want route:tnt_1", got)
	}
	if got := modelGatewayCacheRoutePayload(""); got != "route:*" {
		t.Fatalf("modelGatewayCacheRoutePayload('') = %q, want route:*", got)
	}
}

func TestModelGatewayRouteOnlyPubSubInvalidationPreservesCredAndVirtualKeyCaches(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	box := testSecretBox(t)
	credStore := newSealedCredStore(t, box)
	credStore.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(now)

	bus := &vkTestBus{}
	creds := NewCredentialService(credStore, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(30 * time.Second)
	creds.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	defer func() { _ = creds.Close() }()

	vkStore := newVKMockStore(0)
	keyA, tokA := vkStore.addKey("tnt_1", "prj_1", "usr_1", now)
	keyB, tokB := vkStore.addKey("tnt_2", "prj_2", "usr_2", now)
	vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
	defer func() { _ = vkAuth.Close() }()
	var vkHandled atomic.Int64
	vkAuth.testBeforeHandlePubSub = func() {
		vkHandled.Add(1)
	}
	vkAuth.AttachPubSub(bus, slog.New(slog.DiscardHandler))

	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := creds.WaitPubSubReady(waitCtx); err != nil {
		t.Fatalf("creds.WaitPubSubReady: %v", err)
	}
	if err := vkAuth.WaitPubSubReady(waitCtx); err != nil {
		t.Fatalf("vkAuth.WaitPubSubReady: %v", err)
	}

	callerA := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	callerB := gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}

	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokB); err != nil {
		t.Fatal(err)
	}
	if credStore.routeLoads.Load() != 2 || credStore.credLoads.Load() != 1 || credStore.provLoads.Load() != 1 || vkStore.dbAuthReads.Load() != 2 {
		t.Fatalf("unexpected initial loads: route=%d cred=%d prov=%d vk=%d",
			credStore.routeLoads.Load(), credStore.credLoads.Load(), credStore.provLoads.Load(), vkStore.dbAuthReads.Load())
	}

	credStore.mu.Lock()
	credStore.routeRevisionID = "mrr_route_v2"
	credStore.mu.Unlock()
	bus.publish("route:tnt_1")

	waitUntil(t, 2*time.Second, "route:tnt_1 to evict tnt_1 routeCache and reach vkAuth", func() bool {
		creds.routeMu.RLock()
		_, hasRouteA := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
		creds.routeMu.RUnlock()
		return !hasRouteA && vkHandled.Load() >= 1
	})

	rtA, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rtA.RevisionID != "mrr_route_v2" {
		t.Fatalf("tnt_1 route after route:tnt_1 = (%+v, %v), want mrr_route_v2", rtA, err)
	}
	rtB, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o")
	if err != nil || rtB.RevisionID != "mrr_v1" {
		t.Fatalf("tnt_2 route must stay cached on mrr_v1, got (%+v, %v)", rtB, err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokB); err != nil {
		t.Fatal(err)
	}
	if credStore.routeLoads.Load() != 3 || credStore.credLoads.Load() != 1 || credStore.provLoads.Load() != 1 || vkStore.dbAuthReads.Load() != 2 {
		t.Fatalf("route:tnt_1 must only reload tnt_1 routeCache: route=%d cred=%d prov=%d vk=%d",
			credStore.routeLoads.Load(), credStore.credLoads.Load(), credStore.provLoads.Load(), vkStore.dbAuthReads.Load())
	}

	credStore.mu.Lock()
	credStore.routeRevisionID = "mrr_route_v3"
	credStore.mu.Unlock()
	bus.publish("route:*")

	waitUntil(t, 2*time.Second, "route:* to evict all routeCache entries", func() bool {
		creds.routeMu.RLock()
		n := len(creds.routeCache)
		creds.routeMu.RUnlock()
		return n == 0 && vkHandled.Load() >= 2
	})
	rtA, err = creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rtA.RevisionID != "mrr_route_v3" {
		t.Fatalf("tnt_1 route after route:* = (%+v, %v)", rtA, err)
	}
	rtB, err = creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o")
	if err != nil || rtB.RevisionID != "mrr_route_v3" {
		t.Fatalf("tnt_2 route after route:* = (%+v, %v)", rtB, err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatal(err)
	}
	if credStore.credLoads.Load() != 1 || credStore.provLoads.Load() != 1 || vkStore.dbAuthReads.Load() != 2 {
		t.Fatalf("route:* must preserve credCache, provCredCache, and vkCache: cred=%d prov=%d vk=%d",
			credStore.credLoads.Load(), credStore.provLoads.Load(), vkStore.dbAuthReads.Load())
	}

	bus.publish("tnt_1")
	waitUntil(t, 2*time.Second, "plain tnt_1 to evict all tnt_1 caches", func() bool {
		creds.routeMu.RLock()
		_, hasRouteA := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
		creds.routeMu.RUnlock()
		creds.credMu.RLock()
		nCred := len(creds.credCache)
		creds.credMu.RUnlock()
		creds.provCredMu.RLock()
		nProv := len(creds.provCredCache)
		creds.provCredMu.RUnlock()
		vkAuth.cacheMu.Lock()
		_, hasVKA := vkAuth.cache[keyA]
		vkAuth.cacheMu.Unlock()
		return !hasRouteA && nCred == 0 && nProv == 0 && !hasVKA
	})
	vkAuth.cacheMu.Lock()
	_, hasVKB := vkAuth.cache[keyB]
	vkAuth.cacheMu.Unlock()
	if !hasVKB {
		t.Fatal("plain tnt_1 must not evict tnt_2 vkCache")
	}

	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatal(err)
	}
	if credStore.credLoads.Load() != 2 || credStore.provLoads.Load() != 2 || vkStore.dbAuthReads.Load() != 3 {
		t.Fatalf("plain tnt_1 must force reloads across all caches: cred=%d prov=%d vk=%d",
			credStore.credLoads.Load(), credStore.provLoads.Load(), vkStore.dbAuthReads.Load())
	}

	bus.publish("*")
	waitUntil(t, 2*time.Second, "wildcard * to evict all caches", func() bool {
		creds.routeMu.RLock()
		nRoute := len(creds.routeCache)
		creds.routeMu.RUnlock()
		creds.credMu.RLock()
		nCred := len(creds.credCache)
		creds.credMu.RUnlock()
		creds.provCredMu.RLock()
		nProv := len(creds.provCredCache)
		creds.provCredMu.RUnlock()
		vkAuth.cacheMu.Lock()
		nVK := len(vkAuth.cache)
		vkAuth.cacheMu.Unlock()
		return nRoute == 0 && nCred == 0 && nProv == 0 && nVK == 0
	})
}

func TestModelGatewayRouteOnlySingleflightEpochFencing(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(30 * time.Second)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	routeEntered := make(chan struct{})
	routeRelease := make(chan struct{})
	credEntered := make(chan struct{})
	credRelease := make(chan struct{})
	var routeOnce, credOnce sync.Once
	st.mu.Lock()
	st.routeRevisionID = "mrr_stale"
	st.beforeRouteLoad = func(context.Context) {
		routeOnce.Do(func() {
			close(routeEntered)
			<-routeRelease
		})
	}
	st.beforeCredLoad = func(context.Context) {
		credOnce.Do(func() {
			close(credEntered)
			<-credRelease
		})
	}
	st.mu.Unlock()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	routeCh := make(chan gateway.ModelRoute, 1)
	routeErrCh := make(chan error, 1)
	go func() {
		rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
		routeCh <- rt
		routeErrCh <- err
	}()
	credErrCh := make(chan error, 1)
	go func() {
		_, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
		credErrCh <- err
	}()

	<-routeEntered
	<-credEntered

	st.mu.Lock()
	st.routeRevisionID = "mrr_fresh"
	st.mu.Unlock()
	creds.InvalidateTenantRoutes("tnt_1")

	close(routeRelease)
	close(credRelease)

	if err := <-routeErrCh; err != nil {
		t.Fatalf("ResolveModelRoute err = %v", err)
	}
	if err := <-credErrCh; err != nil {
		t.Fatalf("ModelCredentialAtVersion err = %v", err)
	}
	if rt := <-routeCh; rt.RevisionID != "mrr_fresh" {
		t.Fatalf("in-flight ResolveModelRoute returned stale %q, want mrr_fresh", rt.RevisionID)
	}
	creds.routeMu.RLock()
	routeLen := len(creds.routeCache)
	creds.routeMu.RUnlock()
	if routeLen != 0 {
		t.Fatalf("stale in-flight route must not poison routeCache, len=%d", routeLen)
	}
	creds.credMu.RLock()
	credLen := len(creds.credCache)
	creds.credMu.RUnlock()
	if credLen != 1 {
		t.Fatalf("InvalidateTenantRoutes must not fence in-flight credCache population, len=%d want 1", credLen)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatalf("cached cred hit err = %v", err)
	}
	if got := st.credLoads.Load(); got != 1 {
		t.Fatalf("expected credCache hit after route-only invalidation, credLoads=%d want 1", got)
	}
}

type subscriptionQuotaMockStore struct {
	*mockCredStore

	qmu             sync.Mutex
	quotaSnapshot   []byte
	planType        string
	notifyErr       error
	commitErr       error
	skipNotifySlice bool

	narrowLockCalls atomic.Int64
	wideLockCalls   atomic.Int64
	narrowUpdCalls  atomic.Int64
	wideUpdCalls    atomic.Int64
	notifyCount     atomic.Int64
	notifies        []publishedCacheEvent
}

func (m *subscriptionQuotaMockStore) WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if sc.ReadOnly {
		return m.mockCredStore.WithScopeTx(ctx, sc, fn)
	}
	m.qmu.Lock()
	tx := &subscriptionQuotaMockTx{
		store:     m,
		notifyErr: m.notifyErr,
		commitErr: m.commitErr,
	}
	m.qmu.Unlock()
	if err := fn(sqlc.New(tx), tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	m.qmu.Lock()
	if tx.wroteSnapshot {
		m.quotaSnapshot = append([]byte(nil), tx.pendingSnapshot...)
		if tx.pendingPlanType != "" {
			m.planType = tx.pendingPlanType
		}
	}
	if len(tx.pendingNotifies) > 0 {
		m.notifyCount.Add(int64(len(tx.pendingNotifies)))
		if !m.skipNotifySlice {
			m.notifies = append(m.notifies, tx.pendingNotifies...)
		}
	}
	m.qmu.Unlock()
	return nil
}

func (m *subscriptionQuotaMockStore) recordedNotifies() []publishedCacheEvent {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	return append([]publishedCacheEvent(nil), m.notifies...)
}

type subscriptionQuotaMockTx struct {
	pgx.Tx
	store           *subscriptionQuotaMockStore
	notifyErr       error
	commitErr       error
	pendingSnapshot []byte
	pendingPlanType string
	wroteSnapshot   bool
	pendingNotifies []publishedCacheEvent
	committed       bool
	rolledBack      bool
}

func (tx *subscriptionQuotaMockTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.store.Query(ctx, sql, args...)
}

func (tx *subscriptionQuotaMockTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetSubscriptionAccountQuotaForUpdate"):
		tx.store.narrowLockCalls.Add(1)
		tx.store.qmu.Lock()
		snap := append([]byte(nil), tx.store.quotaSnapshot...)
		plan := tx.store.planType
		tx.store.qmu.Unlock()
		return genericSingleRow{vals: []any{snap, plan}}
	case strings.Contains(sql, "-- name: GetSubscriptionAccountForUpdate"):
		tx.store.wideLockCalls.Add(1)
		return genericSingleRow{err: errors.New("unexpected wide GetSubscriptionAccountForUpdate call")}
	case strings.Contains(sql, "-- name: UpdateSubscriptionAccountQuota "):
		tx.store.wideUpdCalls.Add(1)
		return genericSingleRow{err: errors.New("unexpected wide UpdateSubscriptionAccountQuota RETURNING * call")}
	default:
		return tx.store.QueryRow(ctx, sql, args...)
	}
}

func (tx *subscriptionQuotaMockTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: UpdateSubscriptionAccountQuotaExec"):
		tx.store.narrowUpdCalls.Add(1)
		if raw, ok := args[0].([]byte); ok {
			tx.pendingSnapshot = append([]byte(nil), raw...)
		}
		if plan, ok := args[2].(string); ok {
			tx.pendingPlanType = plan
		}
		tx.wroteSnapshot = true
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(sql, "pg_notify"):
		if tx.notifyErr != nil {
			return pgconn.CommandTag{}, tx.notifyErr
		}
		ch, _ := args[0].(string)
		payload, _ := args[1].(string)
		tx.pendingNotifies = append(tx.pendingNotifies, publishedCacheEvent{channel: ch, payload: payload})
		return pgconn.NewCommandTag("SELECT 1"), nil
	default:
		return pgconn.NewCommandTag("OK"), nil
	}
}

func (tx *subscriptionQuotaMockTx) Commit(_ context.Context) error {
	if tx.commitErr != nil {
		return tx.commitErr
	}
	tx.committed = true
	return nil
}

func (tx *subscriptionQuotaMockTx) Rollback(_ context.Context) error {
	tx.rolledBack = true
	return nil
}

func TestSubscriptionQuotaMergeNarrowTxUnchangedFastPathAndDeltaMatrix(t *testing.T) {
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	reset1 := baseTime.Add(5 * time.Hour).Format(time.RFC3339)
	reset2 := baseTime.Add(6 * time.Hour).Format(time.RFC3339)
	boolPtr := func(v bool) *bool { return &v }
	int64Ptr := func(v int64) *int64 { return &v }

	mustMarshal := func(t *testing.T, s domain.SubscriptionQuotaSnapshot) []byte {
		t.Helper()
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	cases := []struct {
		name           string
		initialRaw     []byte
		initialPlan    string
		windows        []domain.SubscriptionQuotaWindow
		creditsActive  *bool
		observedAt     time.Time
		wantWrite      bool
		wantErr        bool
		wantUsedPct    float64
		wantWinCount   int
		wantHasCredits bool
	}{
		{
			name:        "nil snapshot writes immediately",
			initialRaw:  nil,
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:  baseTime.Add(time.Second),
			wantWrite:   true,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "unchanged snapshot skips update and notify even with newer observedAt",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1, Remaining: int64Ptr(60), Entitlement: int64Ptr(100)}},
			}),
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:  baseTime.Add(30 * time.Second),
			wantWrite:   false,
		},
		{
			name: "unchanged snapshot with empty incoming resets_at skips update",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: ""}},
			observedAt:  baseTime.Add(15 * time.Second),
			wantWrite:   false,
		},
		{
			name: "tiny sub-5pct delta persists immediately without debounce",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 80, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 80.5, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:  baseTime.Add(time.Second),
			wantWrite:   true,
			wantUsedPct: 80.5, wantWinCount: 1,
		},
		{
			name: "resets_at change persists immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset2}},
			observedAt:  baseTime.Add(time.Second),
			wantWrite:   true,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "creditsActive transition false to true persists immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				HasCredits: false,
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 100, WindowSeconds: 18000, ResetsAt: reset1, HasCredits: false}},
			}),
			initialPlan:    "plus",
			windows:        []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 100, WindowSeconds: 18000, ResetsAt: reset1}},
			creditsActive:  boolPtr(true),
			observedAt:     baseTime.Add(time.Second),
			wantWrite:      true,
			wantUsedPct:    100,
			wantWinCount:   1,
			wantHasCredits: true,
		},
		{
			name: "new window appended persists immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "7d", UsedPercent: 15, WindowSeconds: 604800, ResetsAt: reset2}},
			observedAt:   baseTime.Add(time.Second),
			wantWrite:    true,
			wantUsedPct:  40,
			wantWinCount: 2,
		},
		{
			name: "plan_type column mismatch triggers update to sync column",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "pro",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan:  "",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(time.Second),
			wantWrite:    true,
			wantUsedPct:  40,
			wantWinCount: 1,
		},
		{
			name: "NaN used_percent is not silently skipped",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: math.NaN(), WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:  baseTime.Add(time.Second),
			wantErr:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			box := testSecretBox(t)
			baseStore := newSealedCredStore(t, box)
			baseStore.legacyProvAllowed = []string{"prj_1"}
			st := &subscriptionQuotaMockStore{
				mockCredStore: baseStore,
				quotaSnapshot: append([]byte(nil), tc.initialRaw...),
				planType:      tc.initialPlan,
			}
			clk := clocktest.New(baseTime)
			creds := NewCredentialService(st, box)
			creds.SetClock(clk)
			creds.SetCacheTTL(30 * time.Second)
			creds.EnableSingleProcessCache()
			defer func() { _ = creds.Close() }()

			siblingCreds := NewCredentialService(st, box)
			siblingCreds.SetClock(clk)
			siblingCreds.SetCacheTTL(30 * time.Second)
			siblingCreds.EnableSingleProcessCache()
			defer func() { _ = siblingCreds.Close() }()

			vkStore := newVKMockStore(0)
			_, tokA := vkStore.addKey("tnt_1", "prj_1", "usr_1", baseTime)
			vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
			vkAuth.EnableSingleProcessCache()
			defer func() { _ = vkAuth.Close() }()

			callerA := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
			callerB := gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}

			for _, svc := range []*CredentialService{creds, siblingCreds} {
				if _, err := svc.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.ResolveModelRoute(context.Background(), callerB, "gpt-4o"); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
				t.Fatal(err)
			}

			err := creds.MergeSubscriptionObservedQuota(context.Background(), "tnt_1", "mgw_1", "mga_1", tc.windows, tc.creditsActive, tc.observedAt)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("MergeSubscriptionObservedQuota: %v", err)
			}

			if st.narrowLockCalls.Load() != 1 || st.wideLockCalls.Load() != 0 || st.wideUpdCalls.Load() != 0 {
				t.Fatalf("lock/update calls: narrowLock=%d wideLock=%d wideUpd=%d",
					st.narrowLockCalls.Load(), st.wideLockCalls.Load(), st.wideUpdCalls.Load())
			}

			hasRoute := func(svc *CredentialService, tid, pid string) bool {
				svc.routeMu.RLock()
				defer svc.routeMu.RUnlock()
				_, ok := svc.routeCache[modelRouteCacheKey{tenantID: tid, projectID: pid, model: "gpt-4o"}]
				return ok
			}

			if !tc.wantWrite {
				if st.narrowUpdCalls.Load() != 0 || len(st.recordedNotifies()) != 0 {
					t.Fatalf("unchanged snapshot must skip UPDATE and NOTIFY: upd=%d notifies=%+v",
						st.narrowUpdCalls.Load(), st.recordedNotifies())
				}
				if !hasRoute(creds, "tnt_1", "prj_1") || !hasRoute(siblingCreds, "tnt_1", "prj_1") {
					t.Fatal("unchanged snapshot must NOT invalidate routeCache")
				}
				return
			}

			if st.narrowUpdCalls.Load() != 1 {
				t.Fatalf("narrowUpdCalls = %d, want 1", st.narrowUpdCalls.Load())
			}
			notifies := st.recordedNotifies()
			if len(notifies) != 1 || notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "route:tnt_1"}) {
				t.Fatalf("notifies = %+v, want single route:tnt_1", notifies)
			}
			if hasRoute(creds, "tnt_1", "prj_1") || hasRoute(siblingCreds, "tnt_1", "prj_1") {
				t.Fatal("tnt_1 routeCache must be invalidated on changed quota")
			}
			if !hasRoute(creds, "tnt_2", "prj_2") || !hasRoute(siblingCreds, "tnt_2", "prj_2") {
				t.Fatal("tnt_2 routeCache must remain intact")
			}

			credBefore := baseStore.credLoads.Load()
			provBefore := baseStore.provLoads.Load()
			vkBefore := vkStore.dbAuthReads.Load()
			for _, svc := range []*CredentialService{creds, siblingCreds} {
				if _, err := svc.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
				t.Fatal(err)
			}
			if baseStore.credLoads.Load() != credBefore || baseStore.provLoads.Load() != provBefore || vkStore.dbAuthReads.Load() != vkBefore {
				t.Fatalf("changed quota must preserve credCache, provCredCache, and vkCache: cred=%d->%d prov=%d->%d vk=%d->%d",
					credBefore, baseStore.credLoads.Load(), provBefore, baseStore.provLoads.Load(), vkBefore, vkStore.dbAuthReads.Load())
			}

			persisted := domain.ParseSubscriptionQuotaSnapshot(st.quotaSnapshot)
			if persisted == nil || len(persisted.Windows) != tc.wantWinCount || persisted.Windows[0].UsedPercent != tc.wantUsedPct || persisted.HasCredits != tc.wantHasCredits {
				t.Fatalf("persisted snapshot = %+v, want windows=%d used0=%v hasCredits=%v",
					persisted, tc.wantWinCount, tc.wantUsedPct, tc.wantHasCredits)
			}
		})
	}

	t.Run("pg_notify or commit failure skips local route invalidation", func(t *testing.T) {
		for _, failKind := range []string{"notify", "commit"} {
			t.Run(failKind, func(t *testing.T) {
				box := testSecretBox(t)
				baseStore := newSealedCredStore(t, box)
				st := &subscriptionQuotaMockStore{mockCredStore: baseStore, planType: "plus", skipNotifySlice: true}
				if failKind == "notify" {
					st.notifyErr = errors.New("pg_notify boom")
				} else {
					st.commitErr = errors.New("commit boom")
				}
				creds := NewCredentialService(st, box)
				creds.SetCacheTTL(30 * time.Second)
				creds.EnableSingleProcessCache()
				defer func() { _ = creds.Close() }()

				caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
				if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
					t.Fatal(err)
				}
				err := creds.MergeSubscriptionObservedQuota(
					context.Background(), "tnt_1", "mgw_1", "mga_1",
					[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 55, WindowSeconds: 18000, ResetsAt: reset1}},
					nil, baseTime,
				)
				if err == nil {
					t.Fatalf("expected %s error, got nil", failKind)
				}
				creds.routeMu.RLock()
				_, stillCached := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
				creds.routeMu.RUnlock()
				if !stillCached {
					t.Fatalf("rolled-back/failed %s tx must not invalidate local routeCache", failKind)
				}
			})
		}
	})
}

func TestSubscriptionQuotaMerge50ResponsesBeforeAfterMetrics(t *testing.T) {
	const responses = 50
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	resetAt := baseTime.Add(5 * time.Hour).Format(time.RFC3339)

	type simMetrics struct {
		routeReloads          int64
		credReloads           int64
		provReloads           int64
		vkReloads             int64
		wideSecretForUpdates  int64
		narrowQuotaForUpdates int64
		quotaUpdates          int64
		notifyCount           int64
	}

	runSimulation := func(t *testing.T, legacyFullInvalidation bool, unchanging bool) simMetrics {
		t.Helper()
		box := testSecretBox(t)
		baseStore := newSealedCredStore(t, box)
		baseStore.legacyProvAllowed = []string{"prj_1"}
		st := &subscriptionQuotaMockStore{
			mockCredStore: baseStore,
			planType:      "plus",
		}
		if unchanging {
			raw, err := json.Marshal(domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
			})
			if err != nil {
				t.Fatal(err)
			}
			st.quotaSnapshot = raw
		}

		clk := clocktest.New(baseTime)
		bus := &vkTestBus{}
		replica := NewCredentialService(st, box)
		replica.SetClock(clk)
		replica.SetCacheTTL(5 * time.Minute)
		replica.AttachPubSub(bus, slog.New(slog.DiscardHandler))
		defer func() { _ = replica.Close() }()

		vkStore := newVKMockStore(0)
		_, tok := vkStore.addKey("tnt_1", "prj_1", "usr_1", baseTime)
		vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
		defer func() { _ = vkAuth.Close() }()
		var vkHandled atomic.Int64
		vkAuth.testBeforeHandlePubSub = func() {
			vkHandled.Add(1)
		}
		vkAuth.AttachPubSub(bus, slog.New(slog.DiscardHandler))

		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := replica.WaitPubSubReady(waitCtx); err != nil {
			t.Fatalf("replica.WaitPubSubReady: %v", err)
		}
		if err := vkAuth.WaitPubSubReady(waitCtx); err != nil {
			t.Fatalf("vkAuth.WaitPubSubReady: %v", err)
		}

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := replica.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := replica.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := replica.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatal(err)
		}

		routeBase := baseStore.routeLoads.Load()
		credBase := baseStore.credLoads.Load()
		provBase := baseStore.provLoads.Load()
		vkBase := vkStore.dbAuthReads.Load()

		var legacyWideScans, legacyUpdates, legacyNotifies int64
		for i := 1; i <= responses; i++ {
			pct := float64(i)
			if unchanging {
				pct = 42
			}
			obsAt := baseTime.Add(time.Duration(i) * time.Second)
			if legacyFullInvalidation {
				legacyWideScans++
				legacyUpdates++
				legacyNotifies++
				wantHandled := vkHandled.Load() + 1
				bus.publish("tnt_1")
				waitUntil(t, 2*time.Second, fmt.Sprintf("legacy pubsub step %d", i), func() bool {
					replica.routeMu.RLock()
					nRoute := len(replica.routeCache)
					replica.routeMu.RUnlock()
					replica.credMu.RLock()
					nCred := len(replica.credCache)
					replica.credMu.RUnlock()
					replica.provCredMu.RLock()
					nProv := len(replica.provCredCache)
					replica.provCredMu.RUnlock()
					vkAuth.cacheMu.Lock()
					nVK := len(vkAuth.cache)
					vkAuth.cacheMu.Unlock()
					return nRoute == 0 && nCred == 0 && nProv == 0 && nVK == 0 && vkHandled.Load() >= wantHandled
				})
			} else {
				prevNotifies := len(st.recordedNotifies())
				if err := replica.MergeSubscriptionObservedQuota(
					context.Background(), "tnt_1", "mgw_1", "mga_1",
					[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: pct, WindowSeconds: 18000, ResetsAt: resetAt}},
					nil, obsAt,
				); err != nil {
					t.Fatalf("step %d MergeSubscriptionObservedQuota: %v", i, err)
				}
				notifies := st.recordedNotifies()
				if len(notifies) > prevNotifies {
					_, beforeRouteEpoch := replica.routeEpochs("tnt_1")
					wantHandled := vkHandled.Load() + 1
					bus.publish(notifies[len(notifies)-1].payload)
					waitUntil(t, 2*time.Second, fmt.Sprintf("route-only pubsub step %d", i), func() bool {
						_, curRouteEpoch := replica.routeEpochs("tnt_1")
						return curRouteEpoch > beforeRouteEpoch && vkHandled.Load() >= wantHandled
					})
				}
			}

			if _, err := replica.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
				t.Fatalf("step %d ResolveModelRoute: %v", i, err)
			}
			if _, err := replica.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
				t.Fatalf("step %d ModelCredentialAtVersion: %v", i, err)
			}
			if _, err := replica.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
				t.Fatalf("step %d ResolveCredential: %v", i, err)
			}
			if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
				t.Fatalf("step %d AuthenticateVirtualKey: %v", i, err)
			}
		}

		if legacyFullInvalidation {
			return simMetrics{
				routeReloads:         baseStore.routeLoads.Load() - routeBase,
				credReloads:          baseStore.credLoads.Load() - credBase,
				provReloads:          baseStore.provLoads.Load() - provBase,
				vkReloads:            vkStore.dbAuthReads.Load() - vkBase,
				wideSecretForUpdates: legacyWideScans,
				quotaUpdates:         legacyUpdates,
				notifyCount:          legacyNotifies,
			}
		}
		return simMetrics{
			routeReloads:          baseStore.routeLoads.Load() - routeBase,
			credReloads:           baseStore.credLoads.Load() - credBase,
			provReloads:           baseStore.provLoads.Load() - provBase,
			vkReloads:             vkStore.dbAuthReads.Load() - vkBase,
			wideSecretForUpdates:  st.wideLockCalls.Load(),
			narrowQuotaForUpdates: st.narrowLockCalls.Load(),
			quotaUpdates:          st.narrowUpdCalls.Load(),
			notifyCount:           int64(len(st.recordedNotifies())),
		}
	}

	before := runSimulation(t, true, false)
	afterChanging := runSimulation(t, false, false)
	afterUnchanged := runSimulation(t, false, true)

	t.Logf("50 responses BEFORE (plain tenant invalidation + wide FOR UPDATE): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d updates=%d notifies=%d",
		before.routeReloads, before.credReloads, before.provReloads, before.vkReloads, before.wideSecretForUpdates, before.quotaUpdates, before.notifyCount)
	t.Logf("50 responses AFTER (changing quota, route-only + narrow FOR UPDATE): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d narrowQuotaForUpdates=%d updates=%d notifies=%d",
		afterChanging.routeReloads, afterChanging.credReloads, afterChanging.provReloads, afterChanging.vkReloads, afterChanging.wideSecretForUpdates, afterChanging.narrowQuotaForUpdates, afterChanging.quotaUpdates, afterChanging.notifyCount)
	t.Logf("50 responses AFTER (unchanged quota no-op fast path): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d narrowQuotaForUpdates=%d updates=%d notifies=%d",
		afterUnchanged.routeReloads, afterUnchanged.credReloads, afterUnchanged.provReloads, afterUnchanged.vkReloads, afterUnchanged.wideSecretForUpdates, afterUnchanged.narrowQuotaForUpdates, afterUnchanged.quotaUpdates, afterUnchanged.notifyCount)

	if before.credReloads != responses || before.provReloads != responses || before.vkReloads != responses || before.routeReloads != responses {
		t.Fatalf("unexpected BEFORE baseline: %+v", before)
	}
	if afterChanging.credReloads != 0 || afterChanging.provReloads != 0 || afterChanging.vkReloads != 0 {
		t.Fatalf("AFTER changing quota must have 0 cred/prov/vk evictions, got %+v", afterChanging)
	}
	if afterChanging.routeReloads != responses || afterChanging.quotaUpdates != responses || afterChanging.notifyCount != responses {
		t.Fatalf("AFTER changing quota must immediately persist & refresh routes on all %d deltas (no debounce), got %+v", responses, afterChanging)
	}
	if afterChanging.wideSecretForUpdates != 0 || afterChanging.narrowQuotaForUpdates != responses {
		t.Fatalf("AFTER changing quota must use narrow FOR UPDATE with 0 secret-row scans, got %+v", afterChanging)
	}
	if afterUnchanged.routeReloads != 0 || afterUnchanged.credReloads != 0 || afterUnchanged.provReloads != 0 || afterUnchanged.vkReloads != 0 {
		t.Fatalf("AFTER unchanged quota must have 0 cache evictions across all caches, got %+v", afterUnchanged)
	}
	if afterUnchanged.quotaUpdates != 0 || afterUnchanged.notifyCount != 0 || afterUnchanged.wideSecretForUpdates != 0 || afterUnchanged.narrowQuotaForUpdates != responses {
		t.Fatalf("AFTER unchanged quota must execute 0 UPDATE and 0 NOTIFY, got %+v", afterUnchanged)
	}
}

func BenchmarkSubscriptionQuota50ResponsesRouteOnlyVsFullInvalidation(b *testing.B) {
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	resetAt := baseTime.Add(5 * time.Hour).Format(time.RFC3339)

	runBench := func(b *testing.B, mode string) {
		box := testSecretBox(b)
		baseStore := newSealedCredStore(b, box)
		baseStore.legacyProvAllowed = []string{"prj_1"}
		st := &subscriptionQuotaMockStore{mockCredStore: baseStore, planType: "plus", skipNotifySlice: true}
		if mode == "after_unchanged" {
			raw, err := json.Marshal(domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
			})
			if err != nil {
				b.Fatal(err)
			}
			st.quotaSnapshot = raw
		}

		clk := clocktest.New(baseTime)
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(10 * time.Minute)
		creds.EnableSingleProcessCache()
		b.Cleanup(func() { _ = creds.Close() })

		vkStore := newVKMockStore(0)
		_, tok := vkStore.addKey("tnt_1", "prj_1", "usr_1", baseTime)
		vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
		vkAuth.EnableSingleProcessCache()
		b.Cleanup(func() { _ = vkAuth.Close() })

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			b.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
			b.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			b.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			b.Fatal(err)
		}

		routeStart := baseStore.routeLoads.Load()
		credStart := baseStore.credLoads.Load()
		provStart := baseStore.provLoads.Load()
		vkStart := vkStore.dbAuthReads.Load()
		updStart := st.narrowUpdCalls.Load()

		b.ReportAllocs()
		b.ResetTimer()
		for iter := range b.N {
			for i := 1; i <= 50; i++ {
				switch mode {
				case "before_full_invalidation":
					creds.InvalidateTenant("tnt_1")
					invalidateModelGatewayCache("tnt_1")
				case "after_changing":
					pct := float64((iter*50+i)%99 + 1)
					if err := creds.MergeSubscriptionObservedQuota(
						context.Background(), "tnt_1", "mgw_1", "mga_1",
						[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: pct, WindowSeconds: 18000, ResetsAt: resetAt}},
						nil, baseTime.Add(time.Duration(i)*time.Second),
					); err != nil {
						b.Fatal(err)
					}
				case "after_unchanged":
					if err := creds.MergeSubscriptionObservedQuota(
						context.Background(), "tnt_1", "mgw_1", "mga_1",
						[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
						nil, baseTime.Add(time.Duration(i)*time.Second),
					); err != nil {
						b.Fatal(err)
					}
				}
				if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
					b.Fatal(err)
				}
				if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
					b.Fatal(err)
				}
				if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
					b.Fatal(err)
				}
				if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.StopTimer()
		n := float64(b.N)
		b.ReportMetric(float64(baseStore.routeLoads.Load()-routeStart)/n, "route_reloads/50req")
		b.ReportMetric(float64(baseStore.credLoads.Load()-credStart)/n, "cred_evictions/50req")
		b.ReportMetric(float64(baseStore.provLoads.Load()-provStart)/n, "prov_evictions/50req")
		b.ReportMetric(float64(vkStore.dbAuthReads.Load()-vkStart)/n, "vk_evictions/50req")
		b.ReportMetric(float64(st.narrowUpdCalls.Load()-updStart)/n, "db_updates/50req")
	}

	b.Run("before_full_invalidation", func(b *testing.B) { runBench(b, "before_full_invalidation") })
	b.Run("after_changing", func(b *testing.B) { runBench(b, "after_changing") })
	b.Run("after_unchanged", func(b *testing.B) { runBench(b, "after_unchanged") })
}
