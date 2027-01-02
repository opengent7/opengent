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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/secret"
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

func TestModelGatewayRollingUpgradeMixedVersionCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(5 * time.Hour).Format(time.RFC3339)
	box := testSecretBox(t)

	writerBase := newSealedCredStore(t, box)
	writerStore := &subscriptionQuotaMockStore{mockCredStore: writerBase, planType: "plus"}
	writer := &CredentialService{store: writerStore, box: box}

	newStore := newSealedCredStore(t, box)
	clk := clocktest.New(now)
	bus := &vkTestBus{}
	newReplica := NewCredentialService(newStore, box)
	newReplica.SetClock(clk)
	newReplica.SetCacheTTL(30 * time.Second)
	newReplica.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	defer func() { _ = newReplica.Close() }()

	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := newReplica.WaitPubSubReady(waitCtx); err != nil {
		t.Fatalf("newReplica.WaitPubSubReady: %v", err)
	}

	legacyStore := newSealedCredStore(t, box)
	legacyReplica := &CredentialService{
		store:           legacyStore,
		box:             box,
		clk:             clk,
		cacheMaxEntries: defaultModelGatewayCacheMaxEntries,
	}
	legacyReplica.SetCacheTTL(30 * time.Second)
	legacyReplica.EnableSingleProcessCache()
	defer func() { _ = legacyReplica.Close() }()

	legacySubCtx, legacyCancel := context.WithCancel(context.Background())
	defer legacyCancel()
	legacyCh, err := bus.Subscribe(legacySubCtx, ModelGatewayCacheChannel)
	if err != nil {
		t.Fatalf("legacy subscribe: %v", err)
	}
	go func() {
		for payload := range legacyCh {
			msg := strings.TrimSpace(string(payload))
			if msg == "" || msg == "*" {
				legacyReplica.InvalidateAll()
			} else {
				legacyReplica.InvalidateTenant(msg)
			}
		}
	}()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	if _, err := newReplica.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyReplica.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}

	newStore.mu.Lock()
	newStore.routeRevisionID = "mrr_after_quota_change"
	newStore.mu.Unlock()
	legacyStore.mu.Lock()
	legacyStore.routeRevisionID = "mrr_after_quota_change"
	legacyStore.mu.Unlock()

	if err := writer.MergeSubscriptionObservedQuota(
		context.Background(), "tnt_1", "mgw_1", "mga_1",
		[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 95, WindowSeconds: 18000, ResetsAt: resetAt}},
		nil, now,
	); err != nil {
		t.Fatalf("MergeSubscriptionObservedQuota: %v", err)
	}
	notifies := writerStore.recordedNotifies()
	if len(notifies) != 1 || notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
		t.Fatalf("Phase 1 rolling-upgrade publish must emit plain tnt_1, got %+v", notifies)
	}
	newStore.mu.Lock()
	newStore.routeRevisionID = "mrr_before_pubsub"
	newStore.mu.Unlock()
	if _, err := newReplica.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	newStore.mu.Lock()
	newStore.routeRevisionID = "mrr_after_quota_change"
	newStore.mu.Unlock()
	legacyReplica.routeMu.RLock()
	legacyWarmBeforePub := len(legacyReplica.routeCache)
	legacyReplica.routeMu.RUnlock()
	if legacyWarmBeforePub != 1 {
		t.Fatalf("expected baseline replica cache warm before pubsub delivery, len=%d", legacyWarmBeforePub)
	}
	bus.publish(notifies[0].payload)

	waitUntil(t, 2*time.Second, "both baseline and new replicas to evict tnt_1", func() bool {
		newReplica.routeMu.RLock()
		nNew := len(newReplica.routeCache)
		newReplica.routeMu.RUnlock()
		legacyReplica.routeMu.RLock()
		nLegacy := len(legacyReplica.routeCache)
		legacyReplica.routeMu.RUnlock()
		return nNew == 0 && nLegacy == 0
	})

	rtNew, err := newReplica.ResolveModelRoute(context.Background(), caller, "gpt-4o")
	if err != nil || rtNew.RevisionID != "mrr_after_quota_change" {
		t.Fatalf("new replica route = (%+v, %v), want mrr_after_quota_change", rtNew, err)
	}
	rtLegacy, err := legacyReplica.ResolveModelRoute(context.Background(), caller, "gpt-4o")
	if err != nil || rtLegacy.RevisionID != "mrr_after_quota_change" {
		t.Fatalf("baseline replica route = (%+v, %v), want mrr_after_quota_change", rtLegacy, err)
	}
}

func TestModelGatewayRouteOnlySingleflightEpochFencing(t *testing.T) {
	t.Run("direct tenant route invalidation fences route only", func(t *testing.T) {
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
	})

	t.Run("ABA-free singleflight fencing across bounded routeEpochGen rotation", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.legacyProvAllowed = []string{"prj_1"}
		clk := clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(30 * time.Second)
		creds.routeEpochMaxTenants = 4
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.routeRevisionID = "mrr_before_rotation"
		st.beforeRouteLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		resCh := make(chan gateway.ModelRoute, 1)
		errCh := make(chan error, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			resCh <- rt
			errCh <- err
		}()
		<-entered

		st.mu.Lock()
		st.routeRevisionID = "mrr_after_rotation"
		st.mu.Unlock()

		for i := range 10 {
			creds.InvalidateTenantRoutes(fmt.Sprintf("tnt_rot_%02d", i))
		}
		cur := creds.routeEpochGen.Load()
		if cur == nil || cur.gen < 2 || cur.count.Load() > 4 {
			t.Fatalf("expected bounded rotation with gen>=2 and count<=4, got %+v", cur)
		}

		close(release)
		if err := <-errCh; err != nil {
			t.Fatalf("ResolveModelRoute err = %v", err)
		}
		if rt := <-resCh; rt.RevisionID != "mrr_after_rotation" {
			t.Fatalf("ABA violation: stale route %q returned across rotation, want mrr_after_rotation", rt.RevisionID)
		}
		creds.routeMu.RLock()
		routeLen := len(creds.routeCache)
		creds.routeMu.RUnlock()
		if routeLen != 0 {
			t.Fatalf("stale in-flight route must not poison routeCache after rotation, len=%d", routeLen)
		}

		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if st.credLoads.Load() != 1 || st.provLoads.Load() != 1 {
			t.Fatalf("routeEpochGen rotation must not evict credCache/provCredCache: cred=%d prov=%d",
				st.credLoads.Load(), st.provLoads.Load())
		}
	})

	t.Run("concurrent high-churn route invalidations stay strictly bounded under race", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(30 * time.Second)
		creds.routeEpochMaxTenants = 16
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 250 {
					tid := fmt.Sprintf("tnt_w%d_%04d", worker, i)
					creds.InvalidateTenantRoutes(tid)
					_ = creds.routeEpochs(tid)
					if cur := creds.routeEpochGen.Load(); cur != nil && cur.count.Load() > 16 {
						t.Errorf("routeEpochGen count=%d exceeded cap 16", cur.count.Load())
						return
					}
				}
			}(g)
		}
		wg.Wait()
		if cur := creds.routeEpochGen.Load(); cur == nil || cur.count.Load() > 16 {
			t.Fatalf("final routeEpochGen count exceeded cap 16: %+v", cur)
		}
		assertCacheInvariants(t, creds)
	})

	t.Run("deterministic 6-step global-reset plus InvalidateTenant interleaving is ABA-free", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		clk := clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(30 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		baseGlobal := creds.routeEpochs("tnt_1").global
		creds.InvalidateTenantRoutes("tnt_1")
		epInitial := creds.routeEpochs("tnt_1")
		if epInitial != (routeEpochSnapshot{global: baseGlobal, routeGen: 0, tenant: 0, routeTenant: 1}) {
			t.Fatalf("initial snapshot = %+v, want {%d 0 0 1}", epInitial, baseGlobal)
		}

		pausedAfterGlobalAdd := make(chan struct{})
		resumeGlobalReset := make(chan struct{})
		creds.testAfterGlobalEpochBump = func() {
			close(pausedAfterGlobalAdd)
			<-resumeGlobalReset
		}

		invAllDone := make(chan struct{})
		go func() {
			creds.InvalidateAll()
			close(invAllDone)
		}()
		<-pausedAfterGlobalAdd

		epIntermediate := creds.routeEpochs("tnt_1")
		if epIntermediate != (routeEpochSnapshot{global: baseGlobal + 1, routeGen: 0, tenant: 0, routeTenant: 1}) {
			t.Fatalf("intermediate snapshot = %+v, want {%d 0 0 1}", epIntermediate, baseGlobal+1)
		}

		loadEntered := make(chan struct{})
		releaseLoad := make(chan struct{})
		var loadOnce sync.Once
		st.mu.Lock()
		st.routeRevisionID = "mrr_stale_6step"
		st.beforeRouteLoad = func(context.Context) {
			loadOnce.Do(func() {
				close(loadEntered)
				<-releaseLoad
			})
		}
		st.mu.Unlock()

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		resCh := make(chan gateway.ModelRoute, 1)
		errCh := make(chan error, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			resCh <- rt
			errCh <- err
		}()
		<-loadEntered

		close(resumeGlobalReset)
		<-invAllDone
		creds.testAfterGlobalEpochBump = nil

		epAfterReset := creds.routeEpochs("tnt_1")
		if epAfterReset != (routeEpochSnapshot{global: baseGlobal + 1, routeGen: 1, tenant: 0, routeTenant: 0}) {
			t.Fatalf("post-reset snapshot = %+v, want {%d 1 0 0}", epAfterReset, baseGlobal+1)
		}

		creds.InvalidateTenant("tnt_1")
		epAfterTenantInv := creds.routeEpochs("tnt_1")
		if epAfterTenantInv != (routeEpochSnapshot{global: baseGlobal + 1, routeGen: 1, tenant: 1, routeTenant: 0}) {
			t.Fatalf("post-InvalidateTenant snapshot = %+v, want {%d 1 1 0}", epAfterTenantInv, baseGlobal+1)
		}
		if epAfterTenantInv == epIntermediate {
			t.Fatalf("ABA collision: intermediate %+v == final %+v", epIntermediate, epAfterTenantInv)
		}

		st.mu.Lock()
		st.routeRevisionID = "mrr_fresh_6step"
		st.mu.Unlock()
		close(releaseLoad)

		if err := <-errCh; err != nil {
			t.Fatalf("ResolveModelRoute err = %v", err)
		}
		if rt := <-resCh; rt.RevisionID != "mrr_fresh_6step" {
			t.Fatalf("stale route %q returned under 6-step interleaving, want mrr_fresh_6step", rt.RevisionID)
		}
		creds.routeMu.RLock()
		cachedLen := len(creds.routeCache)
		creds.routeMu.RUnlock()
		if cachedLen != 0 {
			t.Fatalf("stale in-flight load poisoned routeCache under 6-step interleaving, len=%d", cachedLen)
		}
	})

	t.Run("exhaustive invalidation and preemption interleaving matrix never repeats any 4-tuple", func(t *testing.T) {
		baseNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		rk := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}

		type opKind int
		const (
			opInvTenantRoutes opKind = iota
			opInvOtherTenantRoutes
			opInvTenant
			opInvAllRoutes
			opInvAll
			opCount
		)

		runSeq := func(seq []opKind) {
			svc := NewCredentialService(nil, nil)
			svc.SetClock(clocktest.New(baseNow))
			svc.SetCacheTTL(30 * time.Second)
			svc.routeEpochMaxTenants = 2
			svc.EnableSingleProcessCache()
			defer func() { _ = svc.Close() }()

			var seen []routeEpochSnapshot
			recordAndCheck := func(snap routeEpochSnapshot, step int, phase string) {
				for idx, prev := range seen {
					if snap == prev {
						t.Fatalf("ABA collision in seq=%v at step=%d (%s): repeated snapshot %+v (prior idx=%d, all=%+v)",
							seq, step, phase, snap, idx, seen)
					}
				}
				seen = append(seen, snap)
			}

			seen = append(seen, svc.routeEpochs("tnt_1"))
			otherSeq := 0
			for step, op := range seq {
				priorSnap := svc.routeEpochs("tnt_1")
				switch op {
				case opInvTenantRoutes:
					svc.InvalidateTenantRoutes("tnt_1")
					recordAndCheck(svc.routeEpochs("tnt_1"), step, "inv_tenant_routes")
				case opInvOtherTenantRoutes:
					otherSeq++
					svc.InvalidateTenantRoutes(fmt.Sprintf("tnt_other_%d", otherSeq))
					cur := svc.routeEpochs("tnt_1")
					if cur != priorSnap {
						recordAndCheck(cur, step, "inv_other_rot")
					}
				case opInvTenant:
					svc.InvalidateTenant("tnt_1")
					recordAndCheck(svc.routeEpochs("tnt_1"), step, "inv_tenant")
				case opInvAllRoutes:
					svc.InvalidateAllRoutes()
					recordAndCheck(svc.routeEpochs("tnt_1"), step, "inv_all_routes")
				case opInvAll:
					var midSnap routeEpochSnapshot
					svc.testAfterGlobalEpochBump = func() {
						midSnap = svc.routeEpochs("tnt_1")
					}
					svc.InvalidateAll()
					svc.testAfterGlobalEpochBump = nil
					recordAndCheck(midSnap, step, "inv_all_mid")
					finalSnap := svc.routeEpochs("tnt_1")
					if finalSnap != midSnap {
						recordAndCheck(finalSnap, step, "inv_all_post")
					}
				}

				curSnap := svc.routeEpochs("tnt_1")
				for _, staleSnap := range seen[:len(seen)-1] {
					if staleSnap == curSnap {
						t.Fatalf("stale snapshot %+v equals current %+v in seq=%v", staleSnap, curSnap, seq)
					}
					svc.putCachedRoute(rk, gateway.ModelRoute{RevisionID: "stale"}, baseNow.Add(10*time.Second), baseNow, staleSnap)
					if _, _, ok := svc.getCachedRoute(rk, baseNow); ok {
						t.Fatalf("stale snapshot %+v poisoned routeCache against current %+v in seq=%v", staleSnap, curSnap, seq)
					}
				}
			}
		}

		for a := range opCount {
			for b := range opCount {
				for c := range opCount {
					for d := range opCount {
						runSeq([]opKind{a, b, c, d})
					}
				}
			}
		}
	})
}

type subscriptionQuotaMockStore struct {
	*mockCredStore

	qmu             sync.Mutex
	quotaSnapshot   []byte
	observedAt      pgtype.Timestamptz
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
		m.observedAt = tx.pendingObservedAt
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

func (m *subscriptionQuotaMockStore) currentObservedAt() pgtype.Timestamptz {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	return m.observedAt
}

type subscriptionQuotaMockTx struct {
	pgx.Tx
	store             *subscriptionQuotaMockStore
	notifyErr         error
	commitErr         error
	pendingSnapshot   []byte
	pendingObservedAt pgtype.Timestamptz
	pendingPlanType   string
	wroteSnapshot     bool
	pendingNotifies   []publishedCacheEvent
	committed         bool
	rolledBack        bool
}

func (tx *subscriptionQuotaMockTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.store.Query(ctx, sql, args...)
}

func (tx *subscriptionQuotaMockTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetSubscriptionAccountQuotaForUpdate"):
		tx.store.narrowLockCalls.Add(1)
		tx.store.qmu.Lock()
		obsAt := tx.store.observedAt
		snap := append([]byte(nil), tx.store.quotaSnapshot...)
		plan := tx.store.planType
		tx.store.qmu.Unlock()
		return genericSingleRow{vals: []any{obsAt, snap, plan}}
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
		if obs, ok := args[1].(pgtype.Timestamptz); ok {
			tx.pendingObservedAt = obs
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
		initialObsAt   pgtype.Timestamptz
		initialPlan    string
		windows        []domain.SubscriptionQuotaWindow
		creditsActive  *bool
		observedAt     time.Time
		wantUpdate     bool
		wantNotify     bool
		wantErr        bool
		wantUsedPct    float64
		wantWinCount   int
		wantHasCredits bool
	}{
		{
			name:        "nil snapshot writes and notifies immediately",
			initialRaw:  nil,
			initialPlan: "plus",
			windows:     []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:  baseTime.Add(time.Second),
			wantUpdate:  true, wantNotify: true,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "unchanged snapshot within 30s skips update and notify",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1, Remaining: int64Ptr(60), Entitlement: int64Ptr(100)}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(20 * time.Second),
			wantUpdate:   false, wantNotify: false,
		},
		{
			name: "unchanged snapshot at or past 30s refreshes observed_at without notify",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(30 * time.Second),
			wantUpdate:   true, wantNotify: false,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "unchanged snapshot with NULL observed_at populates observed_at without notify",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: pgtype.Timestamptz{},
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(5 * time.Second),
			wantUpdate:   true, wantNotify: false,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "unchanged snapshot with empty incoming resets_at within 30s skips update and notify",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: ""}},
			observedAt:   baseTime.Add(15 * time.Second),
			wantUpdate:   false, wantNotify: false,
		},
		{
			name: "tiny sub-5pct delta persists and notifies immediately without debounce",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 80, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 80.5, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(time.Second),
			wantUpdate:   true, wantNotify: true,
			wantUsedPct: 80.5, wantWinCount: 1,
		},
		{
			name: "resets_at change persists and notifies immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset2}},
			observedAt:   baseTime.Add(time.Second),
			wantUpdate:   true, wantNotify: true,
			wantUsedPct: 40, wantWinCount: 1,
		},
		{
			name: "creditsActive transition false to true persists and notifies immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				HasCredits: false,
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 100, WindowSeconds: 18000, ResetsAt: reset1, HasCredits: false}},
			}),
			initialObsAt:  ts(baseTime),
			initialPlan:   "plus",
			windows:       []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 100, WindowSeconds: 18000, ResetsAt: reset1}},
			creditsActive: boolPtr(true),
			observedAt:    baseTime.Add(time.Second),
			wantUpdate:    true, wantNotify: true,
			wantUsedPct:    100,
			wantWinCount:   1,
			wantHasCredits: true,
		},
		{
			name: "new window appended persists and notifies immediately",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "7d", UsedPercent: 15, WindowSeconds: 604800, ResetsAt: reset2}},
			observedAt:   baseTime.Add(time.Second),
			wantUpdate:   true, wantNotify: true,
			wantUsedPct:  40,
			wantWinCount: 2,
		},
		{
			name: "plan_type column mismatch triggers update and notify",
			initialRaw: mustMarshal(t, domain.SubscriptionQuotaSnapshot{
				PlanType:   "pro",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			}),
			initialObsAt: ts(baseTime),
			initialPlan:  "",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(time.Second),
			wantUpdate:   true, wantNotify: true,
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
			initialObsAt: ts(baseTime),
			initialPlan:  "plus",
			windows:      []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: math.NaN(), WindowSeconds: 18000, ResetsAt: reset1}},
			observedAt:   baseTime.Add(time.Second),
			wantErr:      true,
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
				observedAt:    tc.initialObsAt,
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

			_, epochBefore := creds.epochs("tnt_1")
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

			wantUpd := int64(0)
			if tc.wantUpdate {
				wantUpd = 1
			}
			if st.narrowUpdCalls.Load() != wantUpd {
				t.Fatalf("narrowUpdCalls = %d, want %d", st.narrowUpdCalls.Load(), wantUpd)
			}

			hasRoute := func(svc *CredentialService, tid, pid string) bool {
				svc.routeMu.RLock()
				defer svc.routeMu.RUnlock()
				_, ok := svc.routeCache[modelRouteCacheKey{tenantID: tid, projectID: pid, model: "gpt-4o"}]
				return ok
			}

			if !tc.wantNotify {
				if len(st.recordedNotifies()) != 0 {
					t.Fatalf("unchanged snapshot must skip NOTIFY, got %+v", st.recordedNotifies())
				}
				if !hasRoute(creds, "tnt_1", "prj_1") || !hasRoute(siblingCreds, "tnt_1", "prj_1") {
					t.Fatal("unchanged snapshot must NOT invalidate routeCache")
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
					t.Fatalf("unchanged snapshot must preserve all caches: cred=%d->%d prov=%d->%d vk=%d->%d",
						credBefore, baseStore.credLoads.Load(), provBefore, baseStore.provLoads.Load(), vkBefore, vkStore.dbAuthReads.Load())
				}
				if tc.wantUpdate && (!st.currentObservedAt().Valid || !st.currentObservedAt().Time.UTC().Equal(tc.observedAt.UTC())) {
					t.Fatalf("observed_at not refreshed: got %+v want %v", st.currentObservedAt(), tc.observedAt.UTC())
				}
				return
			}

			notifies := st.recordedNotifies()
			if len(notifies) != 1 || notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
				t.Fatalf("Phase 1 rolling-upgrade notifies = %+v, want single plain tnt_1", notifies)
			}
			_, epochAfter := creds.epochs("tnt_1")
			if epochAfter != epochBefore+1 {
				t.Fatalf("bus-registered CredentialService must invalidate exactly once (no double invalidation): epoch %d -> %d",
					epochBefore, epochAfter)
			}
			if hasRoute(creds, "tnt_1", "prj_1") || hasRoute(siblingCreds, "tnt_1", "prj_1") {
				t.Fatal("tnt_1 routeCache must be invalidated on changed quota")
			}
			if !hasRoute(creds, "tnt_2", "prj_2") || !hasRoute(siblingCreds, "tnt_2", "prj_2") {
				t.Fatal("tnt_2 routeCache must remain intact")
			}

			persisted := domain.ParseSubscriptionQuotaSnapshot(st.quotaSnapshot)
			if persisted == nil || len(persisted.Windows) != tc.wantWinCount || persisted.Windows[0].UsedPercent != tc.wantUsedPct || persisted.HasCredits != tc.wantHasCredits {
				t.Fatalf("persisted snapshot = %+v, want windows=%d used0=%v hasCredits=%v",
					persisted, tc.wantWinCount, tc.wantUsedPct, tc.wantHasCredits)
			}
		})
	}

	t.Run("unregistered CredentialService literal still invalidates locally exactly once", func(t *testing.T) {
		box := testSecretBox(t)
		baseStore := newSealedCredStore(t, box)
		st := &subscriptionQuotaMockStore{mockCredStore: baseStore, planType: "plus"}
		unreg := &CredentialService{
			store:           st,
			box:             box,
			cacheMaxEntries: defaultModelGatewayCacheMaxEntries,
		}
		unreg.SetCacheTTL(30 * time.Second)
		unreg.EnableSingleProcessCache()
		defer func() { _ = unreg.Close() }()

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := unreg.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		_, epochBefore := unreg.epochs("tnt_1")
		if err := unreg.MergeSubscriptionObservedQuota(
			context.Background(), "tnt_1", "mgw_1", "mga_1",
			[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 60, WindowSeconds: 18000, ResetsAt: reset1}},
			nil, baseTime,
		); err != nil {
			t.Fatalf("MergeSubscriptionObservedQuota: %v", err)
		}
		_, epochAfter := unreg.epochs("tnt_1")
		if epochAfter != epochBefore+1 {
			t.Fatalf("unregistered CredentialService epoch %d -> %d, want +1", epochBefore, epochAfter)
		}
		unreg.routeMu.RLock()
		_, stillCached := unreg.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
		unreg.routeMu.RUnlock()
		if stillCached {
			t.Fatal("unregistered CredentialService routeCache must be invalidated on commit")
		}
	})

	t.Run("steady-state unchanged traffic over 65s refreshes observed_at at 30s interval with zero notifies or evictions", func(t *testing.T) {
		box := testSecretBox(t)
		baseStore := newSealedCredStore(t, box)
		baseStore.legacyProvAllowed = []string{"prj_1"}
		st := &subscriptionQuotaMockStore{mockCredStore: baseStore, planType: "plus"}
		clk := clocktest.New(baseTime)
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Minute)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		vkStore := newVKMockStore(0)
		_, tok := vkStore.addKey("tnt_1", "prj_1", "usr_1", baseTime)
		vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
		vkAuth.EnableSingleProcessCache()
		defer func() { _ = vkAuth.Close() }()

		wins := []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: reset1}}
		if err := creds.MergeSubscriptionObservedQuota(context.Background(), "tnt_1", "mgw_1", "mga_1", wins, nil, baseTime); err != nil {
			t.Fatalf("t=0s: %v", err)
		}
		if st.narrowUpdCalls.Load() != 1 || len(st.recordedNotifies()) != 1 {
			t.Fatalf("t=0s initial write: upd=%d notifies=%d", st.narrowUpdCalls.Load(), len(st.recordedNotifies()))
		}

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatal(err)
		}

		routeBase := baseStore.routeLoads.Load()
		credBase := baseStore.credLoads.Load()
		provBase := baseStore.provLoads.Load()
		vkBase := vkStore.dbAuthReads.Load()

		t20 := baseTime.Add(20 * time.Second)
		if err := creds.MergeSubscriptionObservedQuota(context.Background(), "tnt_1", "mgw_1", "mga_1", wins, nil, t20); err != nil {
			t.Fatalf("t=20s: %v", err)
		}
		if st.narrowUpdCalls.Load() != 1 || len(st.recordedNotifies()) != 1 {
			t.Fatalf("t=20s must skip UPDATE and NOTIFY: upd=%d notifies=%d", st.narrowUpdCalls.Load(), len(st.recordedNotifies()))
		}

		t40 := baseTime.Add(40 * time.Second)
		if err := creds.MergeSubscriptionObservedQuota(context.Background(), "tnt_1", "mgw_1", "mga_1", wins, nil, t40); err != nil {
			t.Fatalf("t=40s: %v", err)
		}
		if st.narrowUpdCalls.Load() != 2 || len(st.recordedNotifies()) != 1 {
			t.Fatalf("t=40s must refresh observed_at via UPDATE with 0 new NOTIFY: upd=%d notifies=%d", st.narrowUpdCalls.Load(), len(st.recordedNotifies()))
		}
		if gotObs := st.currentObservedAt(); !gotObs.Valid || !gotObs.Time.UTC().Equal(t40) {
			t.Fatalf("t=40s observed_at = %+v, want %v", gotObs, t40)
		}

		t65 := baseTime.Add(65 * time.Second)
		sweepCutoff := t65.Add(-time.Minute)
		if !st.currentObservedAt().Time.UTC().After(sweepCutoff) {
			t.Fatalf("at t=65s observed_at (%v) must stay fresher than 1m sweep cutoff (%v)", st.currentObservedAt().Time.UTC(), sweepCutoff)
		}
		if err := creds.MergeSubscriptionObservedQuota(context.Background(), "tnt_1", "mgw_1", "mga_1", wins, nil, t65); err != nil {
			t.Fatalf("t=65s: %v", err)
		}
		if st.narrowUpdCalls.Load() != 2 || len(st.recordedNotifies()) != 1 {
			t.Fatalf("t=65s (25s since t=40s) must skip UPDATE and NOTIFY: upd=%d notifies=%d", st.narrowUpdCalls.Load(), len(st.recordedNotifies()))
		}

		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", baseStore.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatal(err)
		}
		if baseStore.routeLoads.Load() != routeBase || baseStore.credLoads.Load() != credBase || baseStore.provLoads.Load() != provBase || vkStore.dbAuthReads.Load() != vkBase {
			t.Fatalf("steady-state 65s unchanged traffic must cause 0 evictions across all caches: route=%d->%d cred=%d->%d prov=%d->%d vk=%d->%d",
				routeBase, baseStore.routeLoads.Load(), credBase, baseStore.credLoads.Load(), provBase, baseStore.provLoads.Load(), vkBase, vkStore.dbAuthReads.Load())
		}
	})

	t.Run("pg_notify or commit failure skips local invalidation", func(t *testing.T) {
		for _, failKind := range []string{"notify", "commit"} {
			t.Run(failKind, func(t *testing.T) {
				box := testSecretBox(t)
				baseStore := newSealedCredStore(t, box)
				st := &subscriptionQuotaMockStore{mockCredStore: baseStore, planType: "plus"}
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

type stubUsageRefreshTransport struct {
	SubscriptionTransport
	resp gateway.SubscriptionFetchUsageResponse
}

func (t *stubUsageRefreshTransport) FetchSubscriptionUsage(context.Context, gateway.SubscriptionFetchUsageRequest) (gateway.SubscriptionFetchUsageResponse, error) {
	return t.resp, nil
}

type usageRefreshMockStore struct {
	mu            sync.Mutex
	box           *secret.Box
	now           time.Time
	secretID      string
	secretEnc     []byte
	boundDest     string
	aadVersion    int16
	planType      string
	quotaSnapshot []byte
	observedAt    pgtype.Timestamptz
	updateCalls   atomic.Int64
	auditInserts  atomic.Int64
	notifies      []publishedCacheEvent
}

func (m *usageRefreshMockStore) Queries() *sqlc.Queries { return sqlc.New(m) }
func (m *usageRefreshMockStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return m.WithScope(ctx, store.Scope{}, fn)
}

func (m *usageRefreshMockStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(m))
}

func (m *usageRefreshMockStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	tx := &usageRefreshMockTx{store: m}
	if err := fn(sqlc.New(tx), tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (m *usageRefreshMockStore) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "-- name: InsertAuditLog") {
		m.auditInserts.Add(1)
	}
	return pgconn.NewCommandTag("OK 1"), nil
}

func (m *usageRefreshMockStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &genericSliceRows{}, nil
}

func (m *usageRefreshMockStore) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case strings.Contains(sql, "-- name: GetModelGatewaySettings"):
		return genericSingleRow{vals: []any{[]byte(`{"allow_subscription_providers":true}`)}}
	case strings.Contains(sql, "-- name: GetTenantSecurityPolicy"):
		return genericSingleRow{vals: []any{[]byte(`{"model_gateway_subscription_providers":true}`)}}
	case strings.Contains(sql, "-- name: GetModelGatewayAccountCredential"):
		return genericSingleRow{vals: []any{
			m.secretID, append([]byte(nil), m.secretEnc...), m.boundDest, m.aadVersion,
			ts(m.now), ts(m.now),
			domain.AccountAuthOAuthSubscription, "ext_1", int64(1),
			ts(m.now.Add(time.Hour)),
			domain.UpstreamChatGPT,
		}}
	case strings.Contains(sql, "-- name: GetSecret"):
		return genericSingleRow{vals: []any{
			m.secretID, "tnt_1", "tenant",
			pgtype.Text{},
			pgtype.Text{},
			"sub-cred", "api_key", "", "", "", "9876",
			append([]byte(nil), m.secretEnc...), int32(1), []string(nil),
			pgtype.Text{},
			ts(m.now), ts(m.now),
			pgtype.Text{},
			domain.SecretPurposeUpstreamOAuth,
			m.boundDest, m.aadVersion,
		}}
	default:
		return genericSingleRow{err: pgx.ErrNoRows}
	}
}

type usageRefreshMockTx struct {
	pgx.Tx
	store             *usageRefreshMockStore
	pendingSnapshot   []byte
	pendingObservedAt pgtype.Timestamptz
	pendingPlanType   string
	wrote             bool
	pendingNotifies   []publishedCacheEvent
}

func (tx *usageRefreshMockTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.store.Query(ctx, sql, args...)
}

func (tx *usageRefreshMockTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetSubscriptionAccountQuotaForUpdate"):
		tx.store.mu.Lock()
		obsAt := tx.store.observedAt
		snap := append([]byte(nil), tx.store.quotaSnapshot...)
		plan := tx.store.planType
		tx.store.mu.Unlock()
		return genericSingleRow{vals: []any{obsAt, snap, plan}}
	case strings.Contains(sql, "-- name: UpdateSubscriptionAccountQuota "):
		tx.store.updateCalls.Add(1)
		snapRaw, _ := args[0].([]byte)
		obsAt, _ := args[1].(pgtype.Timestamptz)
		inPlan, _ := args[2].(string)
		tx.store.mu.Lock()
		plan := tx.store.planType
		if inPlan != "" {
			plan = inPlan
		}
		secID := tx.store.secretID
		now := tx.store.now
		tx.store.mu.Unlock()
		tx.pendingSnapshot = append([]byte(nil), snapRaw...)
		tx.pendingObservedAt = obsAt
		tx.pendingPlanType = plan
		tx.wrote = true
		return genericSingleRow{vals: []any{
			"mga_1", "tnt_1", "mgw_1",
			pgtype.Text{String: secID, Valid: true},
			"ext_1", "sub-acct", domain.AccountAuthOAuthSubscription, domain.AccountStatusActive,
			obsAt, append([]byte(nil), snapRaw...),
			pgtype.Text{},
			ts(now), ts(now),
			pgtype.Int4{},
			pgtype.Int4{},
			plan, ts(now.Add(time.Hour)), int64(1), "",
			pgtype.Text{},
			pgtype.Timestamptz{},
		}}
	default:
		return tx.store.QueryRow(ctx, sql, args...)
	}
}

func (tx *usageRefreshMockTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: InsertAuditLog"):
		tx.store.auditInserts.Add(1)
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(sql, "pg_notify"):
		ch, _ := args[0].(string)
		payload, _ := args[1].(string)
		tx.pendingNotifies = append(tx.pendingNotifies, publishedCacheEvent{channel: ch, payload: payload})
		return pgconn.NewCommandTag("SELECT 1"), nil
	default:
		return pgconn.NewCommandTag("OK 1"), nil
	}
}

func (tx *usageRefreshMockTx) Commit(_ context.Context) error {
	tx.store.mu.Lock()
	if tx.wrote {
		tx.store.quotaSnapshot = append([]byte(nil), tx.pendingSnapshot...)
		tx.store.observedAt = tx.pendingObservedAt
		tx.store.planType = tx.pendingPlanType
	}
	tx.store.notifies = append(tx.store.notifies, tx.pendingNotifies...)
	tx.store.mu.Unlock()
	return nil
}

func (tx *usageRefreshMockTx) Rollback(_ context.Context) error { return nil }

func TestSubscriptionRefreshAccountUsageInternalNotifyOnSemanticChangeOnly(t *testing.T) {
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	resetAt := baseTime.Add(5 * time.Hour).Format(time.RFC3339)

	newFixture := func(t *testing.T, initialSnap domain.SubscriptionQuotaSnapshot, initialPlan string) (*ModelGatewayService, *usageRefreshMockStore, *CredentialService, *mockCredStore, *ModelVirtualKeyAuthService, *vkMockStore, string, *clocktest.Fake) {
		t.Helper()
		box := testSecretBox(t)
		secID := "sec_sub_1"
		bound := "subscription:chatgpt"
		enc, aadVer, err := sealSecretForDestination(box, "tnt_1", secID, `{"access_token":"at_1","refresh_token":"rt_9876"}`, bound)
		if err != nil {
			t.Fatal(err)
		}
		initRaw, err := json.Marshal(initialSnap)
		if err != nil {
			t.Fatal(err)
		}
		clk := clocktest.New(baseTime.Add(2 * time.Minute))
		st := &usageRefreshMockStore{
			box:           box,
			now:           baseTime,
			secretID:      secID,
			secretEnc:     enc,
			boundDest:     bound,
			aadVersion:    aadVer,
			planType:      initialPlan,
			quotaSnapshot: initRaw,
			observedAt:    ts(baseTime),
		}

		credStore := newSealedCredStore(t, box)
		credStore.legacyProvAllowed = []string{"prj_1"}
		creds := NewCredentialService(credStore, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Minute)
		creds.EnableSingleProcessCache()
		t.Cleanup(func() { _ = creds.Close() })

		vkStore := newVKMockStore(0)
		_, tok := vkStore.addKey("tnt_1", "prj_1", "usr_1", baseTime)
		vkAuth := NewModelVirtualKeyAuthService(vkStore, clk, slog.New(slog.DiscardHandler))
		vkAuth.EnableSingleProcessCache()
		t.Cleanup(func() { _ = vkAuth.Close() })

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatal(err)
		}

		svc := NewModelGatewayService(st, audit.NewRecorder(clk), box)
		svc.clock = clk
		return svc, st, creds, credStore, vkAuth, vkStore, tok, clk
	}

	initSnap := domain.SubscriptionQuotaSnapshot{
		PlanType:   "plus",
		ObservedAt: baseTime.Format(time.RFC3339),
		Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: resetAt}},
	}

	t.Run("unchanged quota and plan persists observed_at with 0 notifies and 0 evictions", func(t *testing.T) {
		svc, st, creds, credStore, vkAuth, vkStore, tok, clk := newFixture(t, initSnap, "plus")
		svc.subscriptions = &stubUsageRefreshTransport{
			resp: gateway.SubscriptionFetchUsageResponse{
				OK:       true,
				PlanType: "plus",
				Snapshot: &domain.SubscriptionQuotaSnapshot{
					PlanType:   "plus",
					ObservedAt: clk.Now().UTC().Format(time.RFC3339),
					Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: resetAt}},
				},
			},
		}

		out, err := svc.refreshAccountUsageInternal(context.Background(), "tnt_1", "mgw_1", "mga_1", true)
		if err != nil {
			t.Fatalf("refreshAccountUsageInternal: %v", err)
		}
		if out == nil || out.ObservedAt == nil || !out.ObservedAt.Equal(clk.Now().UTC()) {
			t.Fatalf("expected refreshed observed_at %v, got %+v", clk.Now().UTC(), out)
		}
		if st.updateCalls.Load() != 1 || st.auditInserts.Load() != 1 {
			t.Fatalf("expected 1 update and 1 manual audit, got upd=%d audit=%d", st.updateCalls.Load(), st.auditInserts.Load())
		}
		if len(st.notifies) != 0 {
			t.Fatalf("unchanged refresh must emit 0 pg_notify, got %+v", st.notifies)
		}

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", credStore.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if _, err := vkAuth.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatal(err)
		}
		if credStore.routeLoads.Load() != 1 || credStore.credLoads.Load() != 1 || credStore.provLoads.Load() != 1 || vkStore.dbAuthReads.Load() != 1 {
			t.Fatalf("unchanged refresh must preserve all caches: route=%d cred=%d prov=%d vk=%d",
				credStore.routeLoads.Load(), credStore.credLoads.Load(), credStore.provLoads.Load(), vkStore.dbAuthReads.Load())
		}
	})

	t.Run("changed quota emits notify and invalidates caches", func(t *testing.T) {
		svc, st, creds, credStore, _, _, _, clk := newFixture(t, initSnap, "plus")
		svc.subscriptions = &stubUsageRefreshTransport{
			resp: gateway.SubscriptionFetchUsageResponse{
				OK:       true,
				PlanType: "plus",
				Snapshot: &domain.SubscriptionQuotaSnapshot{
					PlanType:   "plus",
					ObservedAt: clk.Now().UTC().Format(time.RFC3339),
					Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 41, WindowSeconds: 18000, ResetsAt: resetAt}},
				},
			},
		}

		if _, err := svc.refreshAccountUsageInternal(context.Background(), "tnt_1", "mgw_1", "mga_1", false); err != nil {
			t.Fatalf("refreshAccountUsageInternal: %v", err)
		}
		if len(st.notifies) != 1 || st.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("changed quota refresh notifies = %+v, want single tnt_1", st.notifies)
		}
		if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if credStore.routeLoads.Load() != 2 {
			t.Fatalf("changed quota refresh must invalidate routeCache, routeLoads=%d want 2", credStore.routeLoads.Load())
		}
	})

	t.Run("changed plan_type with identical windows emits notify and invalidates caches", func(t *testing.T) {
		svc, st, creds, credStore, _, _, _, clk := newFixture(t, initSnap, "plus")
		svc.subscriptions = &stubUsageRefreshTransport{
			resp: gateway.SubscriptionFetchUsageResponse{
				OK:       true,
				PlanType: "pro",
				Snapshot: &domain.SubscriptionQuotaSnapshot{
					PlanType:   "plus",
					ObservedAt: clk.Now().UTC().Format(time.RFC3339),
					Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 40, WindowSeconds: 18000, ResetsAt: resetAt}},
				},
			},
		}

		if _, err := svc.refreshAccountUsageInternal(context.Background(), "tnt_1", "mgw_1", "mga_1", false); err != nil {
			t.Fatalf("refreshAccountUsageInternal: %v", err)
		}
		if len(st.notifies) != 1 || st.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("changed plan_type refresh notifies = %+v, want single tnt_1", st.notifies)
		}
		if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if credStore.routeLoads.Load() != 2 {
			t.Fatalf("changed plan_type refresh must invalidate routeCache, routeLoads=%d want 2", credStore.routeLoads.Load())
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

	runSimulation := func(t *testing.T, mode string) simMetrics {
		t.Helper()
		box := testSecretBox(t)
		baseStore := newSealedCredStore(t, box)
		baseStore.legacyProvAllowed = []string{"prj_1"}
		st := &subscriptionQuotaMockStore{
			mockCredStore: baseStore,
			planType:      "plus",
		}
		if mode == "after_unchanged_50s" {
			raw, err := json.Marshal(domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
			})
			if err != nil {
				t.Fatal(err)
			}
			st.quotaSnapshot = raw
			st.observedAt = ts(baseTime)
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
			obsAt := baseTime.Add(time.Duration(i) * time.Second)
			switch mode {
			case "before_legacy":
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
			case "after_unchanged_50s":
				if err := replica.MergeSubscriptionObservedQuota(
					context.Background(), "tnt_1", "mgw_1", "mga_1",
					[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
					nil, obsAt,
				); err != nil {
					t.Fatalf("step %d MergeSubscriptionObservedQuota: %v", i, err)
				}
			case "after_changing_phase1":
				prevNotifies := len(st.recordedNotifies())
				if err := replica.MergeSubscriptionObservedQuota(
					context.Background(), "tnt_1", "mgw_1", "mga_1",
					[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: float64(i), WindowSeconds: 18000, ResetsAt: resetAt}},
					nil, obsAt,
				); err != nil {
					t.Fatalf("step %d MergeSubscriptionObservedQuota: %v", i, err)
				}
				notifies := st.recordedNotifies()
				if len(notifies) > prevNotifies {
					_, beforeTenantEpoch := replica.epochs("tnt_1")
					wantHandled := vkHandled.Load() + 1
					bus.publish(notifies[len(notifies)-1].payload)
					waitUntil(t, 2*time.Second, fmt.Sprintf("phase1 pubsub step %d", i), func() bool {
						_, curTenantEpoch := replica.epochs("tnt_1")
						return curTenantEpoch > beforeTenantEpoch && vkHandled.Load() >= wantHandled
					})
				}
			case "phase2_route_only_consumer":
				beforeRouteEpoch := replica.routeEpochs("tnt_1")
				wantHandled := vkHandled.Load() + 1
				bus.publish("route:tnt_1")
				waitUntil(t, 2*time.Second, fmt.Sprintf("phase2 route-only consumer step %d", i), func() bool {
					return replica.routeEpochs("tnt_1") != beforeRouteEpoch && vkHandled.Load() >= wantHandled
				})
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

		if mode == "before_legacy" {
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

	before := runSimulation(t, "before_legacy")
	afterUnchanged50s := runSimulation(t, "after_unchanged_50s")
	afterChangingPhase1 := runSimulation(t, "after_changing_phase1")
	phase2Consumer := runSimulation(t, "phase2_route_only_consumer")

	t.Logf("50 responses BEFORE (wide 25-col FOR UPDATE + unconditional UPDATE/NOTIFY): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d updates=%d notifies=%d",
		before.routeReloads, before.credReloads, before.provReloads, before.vkReloads, before.wideSecretForUpdates, before.quotaUpdates, before.notifyCount)
	t.Logf("50 responses AFTER unchanged 50s (narrow 3-col FOR UPDATE + 30s observed_at refresh): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d narrowQuotaForUpdates=%d updates=%d notifies=%d",
		afterUnchanged50s.routeReloads, afterUnchanged50s.credReloads, afterUnchanged50s.provReloads, afterUnchanged50s.vkReloads, afterUnchanged50s.wideSecretForUpdates, afterUnchanged50s.narrowQuotaForUpdates, afterUnchanged50s.quotaUpdates, afterUnchanged50s.notifyCount)
	t.Logf("50 responses AFTER changing Phase 1 (narrow 3-col FOR UPDATE + :exec + rolling-safe plain notify): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d wideSecretForUpdates=%d narrowQuotaForUpdates=%d updates=%d notifies=%d",
		afterChangingPhase1.routeReloads, afterChangingPhase1.credReloads, afterChangingPhase1.provReloads, afterChangingPhase1.vkReloads, afterChangingPhase1.wideSecretForUpdates, afterChangingPhase1.narrowQuotaForUpdates, afterChangingPhase1.quotaUpdates, afterChangingPhase1.notifyCount)
	t.Logf("50 responses Phase 2 route-only consumer (route:tnt_1 decoding): routeReloads=%d credEvictions=%d provEvictions=%d vkEvictions=%d",
		phase2Consumer.routeReloads, phase2Consumer.credReloads, phase2Consumer.provReloads, phase2Consumer.vkReloads)

	if before.credReloads != responses || before.provReloads != responses || before.vkReloads != responses || before.routeReloads != responses {
		t.Fatalf("unexpected BEFORE baseline: %+v", before)
	}
	if afterUnchanged50s.routeReloads != 0 || afterUnchanged50s.credReloads != 0 || afterUnchanged50s.provReloads != 0 || afterUnchanged50s.vkReloads != 0 {
		t.Fatalf("AFTER unchanged 50s must have 0 cache evictions across all caches, got %+v", afterUnchanged50s)
	}
	if afterUnchanged50s.quotaUpdates != 1 || afterUnchanged50s.notifyCount != 0 || afterUnchanged50s.wideSecretForUpdates != 0 || afterUnchanged50s.narrowQuotaForUpdates != responses {
		t.Fatalf("AFTER unchanged 50s must do 1 observed_at refresh UPDATE (at t=30s), 0 NOTIFY, 0 secret scans, got %+v", afterUnchanged50s)
	}
	if afterChangingPhase1.routeReloads != responses || afterChangingPhase1.quotaUpdates != responses || afterChangingPhase1.notifyCount != responses || afterChangingPhase1.wideSecretForUpdates != 0 || afterChangingPhase1.narrowQuotaForUpdates != responses {
		t.Fatalf("AFTER changing Phase 1 must persist and notify all %d deltas with 0 secret scans, got %+v", responses, afterChangingPhase1)
	}
	if phase2Consumer.routeReloads != responses || phase2Consumer.credReloads != 0 || phase2Consumer.provReloads != 0 || phase2Consumer.vkReloads != 0 {
		t.Fatalf("Phase 2 route-only consumer must refresh routes only with 0 cred/prov/vk evictions, got %+v", phase2Consumer)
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
		if mode == "after_unchanged_50s" {
			raw, err := json.Marshal(domain.SubscriptionQuotaSnapshot{
				PlanType:   "plus",
				ObservedAt: baseTime.Format(time.RFC3339),
				Windows:    []domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
			})
			if err != nil {
				b.Fatal(err)
			}
			st.quotaSnapshot = raw
			st.observedAt = ts(baseTime)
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
			if mode == "after_unchanged_50s" {
				st.qmu.Lock()
				st.observedAt = ts(baseTime)
				st.qmu.Unlock()
			}
			for i := 1; i <= 50; i++ {
				switch mode {
				case "before_full_invalidation":
					creds.InvalidateTenant("tnt_1")
					invalidateModelGatewayCache("tnt_1")
				case "after_unchanged_50s":
					if err := creds.MergeSubscriptionObservedQuota(
						context.Background(), "tnt_1", "mgw_1", "mga_1",
						[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: 42, WindowSeconds: 18000, ResetsAt: resetAt}},
						nil, baseTime.Add(time.Duration(i)*time.Second),
					); err != nil {
						b.Fatal(err)
					}
				case "phase2_route_only_consumer":
					creds.handlePubSubNotification([]byte("route:tnt_1"))
					vkAuth.handlePubSubNotification([]byte("route:tnt_1"))
				case "after_changing_phase1":
					pct := float64((iter*50+i)%99 + 1)
					if err := creds.MergeSubscriptionObservedQuota(
						context.Background(), "tnt_1", "mgw_1", "mga_1",
						[]domain.SubscriptionQuotaWindow{{Name: "5h", UsedPercent: pct, WindowSeconds: 18000, ResetsAt: resetAt}},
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
	b.Run("after_unchanged_50s", func(b *testing.B) { runBench(b, "after_unchanged_50s") })
	b.Run("phase2_route_only_consumer", func(b *testing.B) { runBench(b, "phase2_route_only_consumer") })
	b.Run("after_changing_phase1", func(b *testing.B) { runBench(b, "after_changing_phase1") })
}
