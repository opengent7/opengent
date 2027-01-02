package service

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func assertCacheInvariants(t *testing.T, s *CredentialService) {
	t.Helper()

	s.routeMu.Lock()
	if len(s.routeCache) != len(s.routeHeap) {
		s.routeMu.Unlock()
		t.Fatalf("routeCache len=%d != routeHeap len=%d", len(s.routeCache), len(s.routeHeap))
	}
	for i, node := range s.routeHeap {
		if node.entry == nil {
			s.routeMu.Unlock()
			t.Fatalf("routeHeap[%d].entry is nil", i)
		}
		if node.entry.heapIdx != i {
			s.routeMu.Unlock()
			t.Fatalf("routeHeap[%d].entry.heapIdx = %d, want %d", i, node.entry.heapIdx, i)
		}
		if got, ok := s.routeCache[node.entry.key]; !ok || got != node.entry {
			s.routeMu.Unlock()
			t.Fatalf("routeHeap[%d] key %+v missing or mismatched in routeCache", i, node.entry.key)
		}
		if i > 0 {
			p := (i - 1) >> 1
			if routeHeapBefore(node, s.routeHeap[p]) {
				s.routeMu.Unlock()
				t.Fatalf("routeHeap invariant violated: child[%d]=%+v < parent[%d]=%+v", i, node, p, s.routeHeap[p])
			}
		}
	}
	routeTenantNodes := 0
	for tid, head := range s.routeByTenant {
		if head == nil {
			s.routeMu.Unlock()
			t.Fatalf("routeByTenant[%q] has nil head", tid)
		}
		if head.tenantPrev != nil {
			s.routeMu.Unlock()
			t.Fatalf("routeByTenant[%q] head has non-nil tenantPrev", tid)
		}
		var prev *routeCacheEntry
		for e := head; e != nil; e = e.tenantNext {
			if e.tenantPrev != prev {
				s.routeMu.Unlock()
				t.Fatalf("routeByTenant[%q] broken prev link", tid)
			}
			if e.key.tenantID != tid {
				s.routeMu.Unlock()
				t.Fatalf("routeByTenant[%q] contains entry with tenant %q", tid, e.key.tenantID)
			}
			if got, ok := s.routeCache[e.key]; !ok || got != e {
				s.routeMu.Unlock()
				t.Fatalf("routeByTenant[%q] entry %+v missing from routeCache", tid, e.key)
			}
			prev = e
			routeTenantNodes++
			if routeTenantNodes > len(s.routeCache) {
				s.routeMu.Unlock()
				t.Fatalf("routeByTenant cycle or extra nodes (> %d)", len(s.routeCache))
			}
		}
	}
	if routeTenantNodes != len(s.routeCache) {
		s.routeMu.Unlock()
		t.Fatalf("routeByTenant total=%d != routeCache len=%d", routeTenantNodes, len(s.routeCache))
	}
	s.routeMu.Unlock()

	s.credMu.Lock()
	if len(s.credCache) != len(s.credHeap) {
		s.credMu.Unlock()
		t.Fatalf("credCache len=%d != credHeap len=%d", len(s.credCache), len(s.credHeap))
	}
	for i, node := range s.credHeap {
		if node.entry == nil {
			s.credMu.Unlock()
			t.Fatalf("credHeap[%d].entry is nil", i)
		}
		if node.entry.heapIdx != i {
			s.credMu.Unlock()
			t.Fatalf("credHeap[%d].entry.heapIdx = %d, want %d", i, node.entry.heapIdx, i)
		}
		if got, ok := s.credCache[node.entry.key]; !ok || got != node.entry {
			s.credMu.Unlock()
			t.Fatalf("credHeap[%d] key %+v missing or mismatched in credCache", i, node.entry.key)
		}
		if i > 0 {
			p := (i - 1) >> 1
			if credHeapBefore(node, s.credHeap[p]) {
				s.credMu.Unlock()
				t.Fatalf("credHeap invariant violated: child[%d] < parent[%d]", i, p)
			}
		}
	}
	credTenantNodes := 0
	for tid, head := range s.credByTenant {
		if head == nil || head.tenantPrev != nil {
			s.credMu.Unlock()
			t.Fatalf("credByTenant[%q] invalid head", tid)
		}
		var prev *credCacheEntry
		for e := head; e != nil; e = e.tenantNext {
			if e.tenantPrev != prev || e.key.tenantID != tid || s.credCache[e.key] != e {
				s.credMu.Unlock()
				t.Fatalf("credByTenant[%q] broken link or mismatched entry", tid)
			}
			prev = e
			credTenantNodes++
			if credTenantNodes > len(s.credCache) {
				s.credMu.Unlock()
				t.Fatalf("credByTenant cycle or extra nodes")
			}
		}
	}
	if credTenantNodes != len(s.credCache) {
		s.credMu.Unlock()
		t.Fatalf("credByTenant total=%d != credCache len=%d", credTenantNodes, len(s.credCache))
	}
	credProvNodes := 0
	for pk, head := range s.credByProvider {
		if head == nil || head.provPrev != nil {
			s.credMu.Unlock()
			t.Fatalf("credByProvider[%+v] invalid head", pk)
		}
		var prev *credCacheEntry
		for e := head; e != nil; e = e.provNext {
			if e.provPrev != prev || e.key.tenantID != pk.tenantID || e.key.providerID != pk.providerID || s.credCache[e.key] != e {
				s.credMu.Unlock()
				t.Fatalf("credByProvider[%+v] broken link or mismatched entry", pk)
			}
			prev = e
			credProvNodes++
			if credProvNodes > len(s.credCache) {
				s.credMu.Unlock()
				t.Fatalf("credByProvider cycle or extra nodes")
			}
		}
	}
	if credProvNodes != len(s.credCache) {
		s.credMu.Unlock()
		t.Fatalf("credByProvider total=%d != credCache len=%d", credProvNodes, len(s.credCache))
	}
	credAcctNodes := 0
	for ak, head := range s.credByAccount {
		if head == nil || head.acctPrev != nil {
			s.credMu.Unlock()
			t.Fatalf("credByAccount[%+v] invalid head", ak)
		}
		var prev *credCacheEntry
		for e := head; e != nil; e = e.acctNext {
			if e.acctPrev != prev || e.key.tenantID != ak.tenantID || e.key.providerID != ak.providerID || e.key.accountID != ak.accountID || s.credCache[e.key] != e {
				s.credMu.Unlock()
				t.Fatalf("credByAccount[%+v] broken link or mismatched entry", ak)
			}
			prev = e
			credAcctNodes++
			if credAcctNodes > len(s.credCache) {
				s.credMu.Unlock()
				t.Fatalf("credByAccount cycle or extra nodes")
			}
		}
	}
	if credAcctNodes != len(s.credCache) {
		s.credMu.Unlock()
		t.Fatalf("credByAccount total=%d != credCache len=%d", credAcctNodes, len(s.credCache))
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	if len(s.provCredCache) != len(s.provCredHeap) {
		s.provCredMu.Unlock()
		t.Fatalf("provCredCache len=%d != provCredHeap len=%d", len(s.provCredCache), len(s.provCredHeap))
	}
	for i, node := range s.provCredHeap {
		if node.entry == nil {
			s.provCredMu.Unlock()
			t.Fatalf("provCredHeap[%d].entry is nil", i)
		}
		if node.entry.heapIdx != i {
			s.provCredMu.Unlock()
			t.Fatalf("provCredHeap[%d].entry.heapIdx = %d, want %d", i, node.entry.heapIdx, i)
		}
		if got, ok := s.provCredCache[node.entry.key]; !ok || got != node.entry {
			s.provCredMu.Unlock()
			t.Fatalf("provCredHeap[%d] key %+v missing or mismatched in provCredCache", i, node.entry.key)
		}
		if i > 0 {
			p := (i - 1) >> 1
			if provCredHeapBefore(node, s.provCredHeap[p]) {
				s.provCredMu.Unlock()
				t.Fatalf("provCredHeap invariant violated: child[%d] < parent[%d]", i, p)
			}
		}
	}
	provTenantNodes := 0
	for tid, head := range s.provCredByTenant {
		if head == nil || head.tenantPrev != nil {
			s.provCredMu.Unlock()
			t.Fatalf("provCredByTenant[%q] invalid head", tid)
		}
		var prev *providerCredCacheEntry
		for e := head; e != nil; e = e.tenantNext {
			if e.tenantPrev != prev || e.key.tenantID != tid || s.provCredCache[e.key] != e {
				s.provCredMu.Unlock()
				t.Fatalf("provCredByTenant[%q] broken link or mismatched entry", tid)
			}
			prev = e
			provTenantNodes++
			if provTenantNodes > len(s.provCredCache) {
				s.provCredMu.Unlock()
				t.Fatalf("provCredByTenant cycle or extra nodes")
			}
		}
	}
	if provTenantNodes != len(s.provCredCache) {
		s.provCredMu.Unlock()
		t.Fatalf("provCredByTenant total=%d != provCredCache len=%d", provTenantNodes, len(s.provCredCache))
	}
	s.provCredMu.Unlock()
}

func newTestCacheService(t *testing.T, now time.Time, maxEntries int) *CredentialService {
	t.Helper()
	clk := clocktest.New(now)
	svc := NewCredentialService(nil, nil)
	svc.SetClock(clk)
	svc.SetCacheTTL(10 * time.Second)
	svc.SetCacheSweepInterval(time.Hour)
	svc.cacheMaxEntries = maxEntries
	svc.EnableSingleProcessCache()
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func TestCredentialCacheEvictionAndOverwriteBoundaryMatrix(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	t.Run("maxEntries=1 overwrite and evict across all three caches", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 1)
		rk1 := modelRouteCacheKey{tenantID: "tnt_a", projectID: "prj_1", model: "m1"}
		rk2 := modelRouteCacheKey{tenantID: "tnt_b", projectID: "prj_2", model: "m2"}
		ck1 := modelCredCacheKey{tenantID: "tnt_a", providerID: "mgw_1", accountID: "mga_1"}
		ck2 := modelCredCacheKey{tenantID: "tnt_b", providerID: "mgw_2", accountID: "mga_2"}
		pk1 := providerCredCacheKey{tenantID: "tnt_a", providerID: "mdp_1"}
		pk2 := providerCredCacheKey{tenantID: "tnt_b", providerID: "mdp_2"}

		repA := svc.routeEpochs("tnt_a")
		gA, tA := svc.epochs("tnt_a")
		svc.putCachedRoute(rk1, gateway.ModelRoute{RevisionID: "r1"}, baseNow.Add(5*time.Second), baseNow, repA)
		svc.putCachedCred(ck1, []byte("sk-cred-v1"), "https://a", "sec1", baseNow, baseNow, baseNow.Add(5*time.Second), baseNow, gA, tA)
		svc.putCachedProviderCred(pk1, []string{"prj_1"}, nil, baseURL, true, []byte("sk-prov-v1"), baseNow.Add(5*time.Second), baseNow, gA, tA)
		assertCacheInvariants(t, svc)

		svc.credMu.RLock()
		oldCredSlice := svc.credCache[ck1].secretBytes
		svc.credMu.RUnlock()
		svc.provCredMu.RLock()
		oldProvSlice := svc.provCredCache[pk1].keyBytes
		svc.provCredMu.RUnlock()

		svc.putCachedRoute(rk1, gateway.ModelRoute{RevisionID: "r1-v2"}, baseNow.Add(8*time.Second), baseNow, repA)
		svc.putCachedCred(ck1, []byte("sk-cred-v2"), "https://a", "sec1", baseNow, baseNow, baseNow.Add(8*time.Second), baseNow, gA, tA)
		svc.putCachedProviderCred(pk1, []string{"prj_1"}, nil, baseURL, true, []byte("sk-prov-v2"), baseNow.Add(8*time.Second), baseNow, gA, tA)
		assertAllBytesZero(t, "overwrite cred oldSlice", oldCredSlice)
		assertAllBytesZero(t, "overwrite prov oldSlice", oldProvSlice)
		assertCacheInvariants(t, svc)

		svc.credMu.RLock()
		v2CredSlice := svc.credCache[ck1].secretBytes
		svc.credMu.RUnlock()
		svc.provCredMu.RLock()
		v2ProvSlice := svc.provCredCache[pk1].keyBytes
		svc.provCredMu.RUnlock()

		repB := svc.routeEpochs("tnt_b")
		gB, tB := svc.epochs("tnt_b")
		svc.putCachedRoute(rk2, gateway.ModelRoute{RevisionID: "r2"}, baseNow.Add(6*time.Second), baseNow, repB)
		svc.putCachedCred(ck2, []byte("sk-cred-b"), "https://b", "sec2", baseNow, baseNow, baseNow.Add(6*time.Second), baseNow, gB, tB)
		svc.putCachedProviderCred(pk2, []string{"prj_2"}, nil, baseURL, true, []byte("sk-prov-b"), baseNow.Add(6*time.Second), baseNow, gB, tB)
		assertAllBytesZero(t, "evict cred v2Slice", v2CredSlice)
		assertAllBytesZero(t, "evict prov v2Slice", v2ProvSlice)
		assertCacheInvariants(t, svc)

		if _, _, ok := svc.getCachedRoute(rk1, baseNow); ok {
			t.Fatal("rk1 should be evicted")
		}
		if rt, _, ok := svc.getCachedRoute(rk2, baseNow); !ok || rt.RevisionID != "r2" {
			t.Fatalf("rk2 got (%+v, %v)", rt, ok)
		}
		svc.routeMu.RLock()
		_, hasTntA := svc.routeByTenant["tnt_a"]
		svc.routeMu.RUnlock()
		if hasTntA {
			t.Fatal("evicted tenant tnt_a still present in routeByTenant")
		}
	})

	t.Run("overwrite existing key when full does not evict sibling entries", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 3)
		rep := svc.routeEpochs("tnt_1")
		kA := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "A"}
		kB := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "B"}
		kC := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "C"}

		svc.putCachedRoute(kA, gateway.ModelRoute{RevisionID: "A1"}, baseNow.Add(2*time.Second), baseNow, rep)
		svc.putCachedRoute(kB, gateway.ModelRoute{RevisionID: "B1"}, baseNow.Add(4*time.Second), baseNow, rep)
		svc.putCachedRoute(kC, gateway.ModelRoute{RevisionID: "C1"}, baseNow.Add(6*time.Second), baseNow, rep)
		assertCacheInvariants(t, svc)

		svc.putCachedRoute(kA, gateway.ModelRoute{RevisionID: "A2"}, baseNow.Add(10*time.Second), baseNow, rep)
		assertCacheInvariants(t, svc)
		for _, tc := range []struct {
			k    modelRouteCacheKey
			want string
		}{{kA, "A2"}, {kB, "B1"}, {kC, "C1"}} {
			rt, _, ok := svc.getCachedRoute(tc.k, baseNow)
			if !ok || rt.RevisionID != tc.want {
				t.Fatalf("key %+v = (%q, %v), want %q", tc.k, rt.RevisionID, ok, tc.want)
			}
		}

		kD := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "D"}
		svc.putCachedRoute(kD, gateway.ModelRoute{RevisionID: "D1"}, baseNow.Add(8*time.Second), baseNow, rep)
		assertCacheInvariants(t, svc)
		if _, _, ok := svc.getCachedRoute(kB, baseNow); ok {
			t.Fatal("kB (+4s) should have been evicted")
		}
		if _, _, ok := svc.getCachedRoute(kA, baseNow); !ok {
			t.Fatal("kA (+10s) should remain cached")
		}
	})

	t.Run("mixed per-entry TTLs evict earliest expiresAt and prune expired secrets first", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 3)
		g, te := svc.epochs("tnt_1")

		k10 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a10"}
		k2 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a2"}
		k6 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a6"}
		k8 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a8"}
		k12 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a12"}

		svc.putCachedCred(k10, []byte("secret-10s"), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
		svc.putCachedCred(k2, []byte("secret-02s"), "d", "s", baseNow, baseNow, baseNow.Add(2*time.Second), baseNow, g, te)
		svc.putCachedCred(k6, []byte("secret-06s"), "d", "s", baseNow, baseNow, baseNow.Add(6*time.Second), baseNow, g, te)
		assertCacheInvariants(t, svc)

		svc.credMu.RLock()
		s2 := svc.credCache[k2].secretBytes
		s6 := svc.credCache[k6].secretBytes
		svc.credMu.RUnlock()

		t3 := baseNow.Add(3 * time.Second)
		svc.putCachedCred(k8, []byte("secret-08s"), "d", "s", baseNow, baseNow, baseNow.Add(8*time.Second), t3, g, te)
		assertAllBytesZero(t, "expired k2 zeroized on put", s2)
		assertCacheInvariants(t, svc)
		if _, _, _, _, _, _, ok := svc.getCachedCred(k6, t3); !ok {
			t.Fatal("k6 should remain live")
		}
		if _, _, _, _, _, _, ok := svc.getCachedCred(k10, t3); !ok {
			t.Fatal("k10 should remain live")
		}

		svc.putCachedCred(k12, []byte("secret-12s"), "d", "s", baseNow, baseNow, baseNow.Add(12*time.Second), t3, g, te)
		assertAllBytesZero(t, "earliest-expiry k6 zeroized on eviction", s6)
		assertCacheInvariants(t, svc)
		if _, _, _, _, _, _, ok := svc.getCachedCred(k6, t3); ok {
			t.Fatal("k6 should be evicted")
		}
		if _, _, _, _, _, _, ok := svc.getCachedCred(k8, t3); !ok {
			t.Fatal("k8 should remain")
		}
		if _, _, _, _, _, _, ok := svc.getCachedCred(k10, t3); !ok {
			t.Fatal("k10 should remain")
		}
	})

	t.Run("equal expiresAt breaks ties strictly FIFO and extreme >292y timestamps order accurately", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 2)
		g, te := svc.epochs("tnt_1")
		sameExp := baseNow.Add(5 * time.Second)

		pk1 := providerCredCacheKey{tenantID: "tnt_1", providerID: "p1"}
		pk2 := providerCredCacheKey{tenantID: "tnt_1", providerID: "p2"}
		pk3 := providerCredCacheKey{tenantID: "tnt_1", providerID: "p3"}
		svc.putCachedProviderCred(pk1, nil, nil, baseURL, true, []byte("k1"), sameExp, baseNow, g, te)
		svc.putCachedProviderCred(pk2, nil, nil, baseURL, true, []byte("k2"), sameExp, baseNow, g, te)
		svc.putCachedProviderCred(pk3, nil, nil, baseURL, true, []byte("k3"), sameExp, baseNow, g, te)
		assertCacheInvariants(t, svc)

		if _, _, _, _, _, _, ok := svc.getCachedProviderCred(pk1, baseNow); ok {
			t.Fatal("pk1 (inserted first on equal expiresAt) should be evicted first")
		}
		if _, _, _, _, _, _, ok := svc.getCachedProviderCred(pk2, baseNow); !ok {
			t.Fatal("pk2 should remain")
		}

		svc2 := newTestCacheService(t, baseNow, 2)
		rep2 := svc2.routeEpochs("tnt_1")
		rkFar1 := modelRouteCacheKey{tenantID: "tnt_1", projectID: "p", model: "y2500"}
		rkFar2 := modelRouteCacheKey{tenantID: "tnt_1", projectID: "p", model: "y2400"}
		rkFar3 := modelRouteCacheKey{tenantID: "tnt_1", projectID: "p", model: "y2600"}
		svc2.putCachedRoute(rkFar1, gateway.ModelRoute{RevisionID: "2500"}, time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), baseNow, rep2)
		svc2.putCachedRoute(rkFar2, gateway.ModelRoute{RevisionID: "2400"}, time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC), baseNow, rep2)
		svc2.putCachedRoute(rkFar3, gateway.ModelRoute{RevisionID: "2600"}, time.Date(2600, 1, 1, 0, 0, 0, 0, time.UTC), baseNow, rep2)
		assertCacheInvariants(t, svc2)
		if _, _, ok := svc2.getCachedRoute(rkFar2, baseNow); ok {
			t.Fatal("y2400 should be evicted before y2500 even when >292y from base")
		}
		if _, _, ok := svc2.getCachedRoute(rkFar1, baseNow); !ok {
			t.Fatal("y2500 should remain cached")
		}
	})

	t.Run("bounded expired pruning on put and dynamic capacity shrink", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 20)
		g, te := svc.epochs("tnt_1")
		var expSlices [][]byte
		for i := range 15 {
			k := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: fmt.Sprintf("exp_%d", i)}
			svc.putCachedCred(k, []byte(fmt.Sprintf("exp-secret-%02d", i)), "d", "s", baseNow, baseNow, baseNow.Add(time.Duration(i+1)*time.Second), baseNow, g, te)
			svc.credMu.RLock()
			expSlices = append(expSlices, svc.credCache[k].secretBytes)
			svc.credMu.RUnlock()
		}
		for i := range 5 {
			k := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: fmt.Sprintf("live_%d", i)}
			svc.putCachedCred(k, []byte(fmt.Sprintf("live-secret-%02d", i)), "d", "s", baseNow, baseNow, baseNow.Add(100*time.Second), baseNow, g, te)
		}
		assertCacheInvariants(t, svc)

		t20 := baseNow.Add(20 * time.Second)
		svc.putCachedCred(modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "new_1"}, []byte("new-secret"), "d", "s", baseNow, baseNow, baseNow.Add(100*time.Second), t20, g, te)
		assertCacheInvariants(t, svc)
		svc.credMu.RLock()
		gotLen := len(svc.credCache)
		svc.credMu.RUnlock()
		if gotLen != 20-maxExpiredPrunePerPut+1 {
			t.Fatalf("len after bounded prune = %d, want %d", gotLen, 20-maxExpiredPrunePerPut+1)
		}
		for i := range maxExpiredPrunePerPut {
			assertAllBytesZero(t, fmt.Sprintf("pruned expired[%d]", i), expSlices[i])
		}

		svc.cacheMaxEntries = 3
		svc.putCachedCred(modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "new_2"}, []byte("new-secret-2"), "d", "s", baseNow, baseNow, baseNow.Add(120*time.Second), t20, g, te)
		assertCacheInvariants(t, svc)
		svc.credMu.RLock()
		gotLen = len(svc.credCache)
		svc.credMu.RUnlock()
		if gotLen != 3 {
			t.Fatalf("len after dynamic shrink = %d, want 3", gotLen)
		}
		for i, sl := range expSlices {
			assertAllBytesZero(t, fmt.Sprintf("all expired[%d] after shrink", i), sl)
		}
	})
}

func TestCredentialCacheInvalidationGranularityAndZeroization(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	t.Run("InvalidateTenant isolates tenants and leaves zero leaked index entries", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 64)
		var tntASlices [][]byte
		var tntBSlices [][]byte

		for _, tid := range []string{"tnt_a", "tnt_b"} {
			rep := svc.routeEpochs(tid)
			g, te := svc.epochs(tid)
			for i := range 5 {
				rk := modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}
				svc.putCachedRoute(rk, gateway.ModelRoute{RevisionID: tid}, baseNow.Add(10*time.Second), baseNow, rep)

				ck := modelCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mgw_%d", i%2), accountID: fmt.Sprintf("mga_%d", i), hasExpectedTime: i%2 == 0, expectedUnixNS: int64(i)}
				svc.putCachedCred(ck, []byte("secret-"+tid), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
				svc.credMu.RLock()
				sl := svc.credCache[ck].secretBytes
				svc.credMu.RUnlock()
				if tid == "tnt_a" {
					tntASlices = append(tntASlices, sl)
				} else {
					tntBSlices = append(tntBSlices, sl)
				}

				pk := providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i)}
				svc.putCachedProviderCred(pk, []string{"prj_1"}, nil, baseURL, true, []byte("prov-"+tid), baseNow.Add(10*time.Second), baseNow, g, te)
				svc.provCredMu.RLock()
				psl := svc.provCredCache[pk].keyBytes
				svc.provCredMu.RUnlock()
				if tid == "tnt_a" {
					tntASlices = append(tntASlices, psl)
				} else {
					tntBSlices = append(tntBSlices, psl)
				}
			}
		}
		assertCacheInvariants(t, svc)

		svc.InvalidateTenant("tnt_missing")
		assertCacheInvariants(t, svc)

		svc.InvalidateTenant("tnt_a")
		assertCacheInvariants(t, svc)
		for i, sl := range tntASlices {
			assertAllBytesZero(t, fmt.Sprintf("tnt_a slice[%d]", i), sl)
		}
		for i, sl := range tntBSlices {
			if string(sl) != "secret-tnt_b" && string(sl) != "prov-tnt_b" {
				t.Fatalf("tnt_b slice[%d] was unexpectedly modified: %q", i, string(sl))
			}
		}

		svc.routeMu.RLock()
		if len(svc.routeCache) != 5 || svc.routeByTenant["tnt_a"] != nil {
			svc.routeMu.RUnlock()
			t.Fatalf("unexpected routeCache state after InvalidateTenant(tnt_a): len=%d", len(svc.routeCache))
		}
		svc.routeMu.RUnlock()

		svc.InvalidateTenant("")
		assertCacheInvariants(t, svc)
		for i, sl := range tntBSlices {
			assertAllBytesZero(t, fmt.Sprintf("tnt_b slice[%d] after InvalidateTenant('')", i), sl)
		}
	})

	t.Run("InvalidateCredential account-scoped vs provider-scoped", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 64)
		g, te := svc.epochs("tnt_1")

		kA1v0 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: false}
		kA1v1 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: true, expectedUnixNS: 100}
		kA1v2 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: true, expectedUnixNS: 200}
		kA2 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_2"}
		kConn := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: ""}
		kOtherProv := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_2", accountID: "mga_1"}
		pk1 := providerCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1"}
		pk2 := providerCredCacheKey{tenantID: "tnt_1", providerID: "mgw_2"}

		for _, k := range []modelCredCacheKey{kA1v0, kA1v1, kA1v2, kA2, kConn, kOtherProv} {
			svc.putCachedCred(k, []byte("sec-"+k.providerID+"-"+k.accountID), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
		}
		svc.putCachedProviderCred(pk1, []string{"prj_1"}, nil, baseURL, true, []byte("prov-mgw_1"), baseNow.Add(10*time.Second), baseNow, g, te)
		svc.putCachedProviderCred(pk2, []string{"prj_1"}, nil, baseURL, true, []byte("prov-mgw_2"), baseNow.Add(10*time.Second), baseNow, g, te)
		assertCacheInvariants(t, svc)

		svc.credMu.RLock()
		sA1v0 := svc.credCache[kA1v0].secretBytes
		sA1v1 := svc.credCache[kA1v1].secretBytes
		sA1v2 := svc.credCache[kA1v2].secretBytes
		sA2 := svc.credCache[kA2].secretBytes
		sConn := svc.credCache[kConn].secretBytes
		sOtherProv := svc.credCache[kOtherProv].secretBytes
		svc.credMu.RUnlock()
		svc.provCredMu.RLock()
		sProv1 := svc.provCredCache[pk1].keyBytes
		sProv2 := svc.provCredCache[pk2].keyBytes
		svc.provCredMu.RUnlock()

		svc.InvalidateCredential("tnt_1", "mgw_1", "mga_1")
		assertCacheInvariants(t, svc)
		assertAllBytesZero(t, "kA1v0", sA1v0)
		assertAllBytesZero(t, "kA1v1", sA1v1)
		assertAllBytesZero(t, "kA1v2", sA1v2)

		svc.credMu.RLock()
		if _, ok := svc.credCache[kA2]; !ok {
			svc.credMu.RUnlock()
			t.Fatal("kA2 should remain in credCache map after account-scoped mga_1 invalidation")
		}
		if _, ok := svc.credCache[kConn]; !ok {
			svc.credMu.RUnlock()
			t.Fatal("kConn should remain in credCache map after account-scoped mga_1 invalidation")
		}
		if _, ok := svc.credCache[kOtherProv]; !ok {
			svc.credMu.RUnlock()
			t.Fatal("kOtherProv should remain in credCache map")
		}
		svc.credMu.RUnlock()
		svc.provCredMu.RLock()
		if _, ok := svc.provCredCache[pk1]; !ok {
			svc.provCredMu.RUnlock()
			t.Fatal("pk1 should remain in provCredCache after account-scoped invalidation")
		}
		svc.provCredMu.RUnlock()

		svc.InvalidateCredential("tnt_1", "mgw_1", "")
		assertCacheInvariants(t, svc)
		assertAllBytesZero(t, "kA2", sA2)
		assertAllBytesZero(t, "kConn", sConn)
		assertAllBytesZero(t, "pk1", sProv1)

		svc.credMu.RLock()
		if len(svc.credCache) != 1 || svc.credCache[kOtherProv] == nil {
			svc.credMu.RUnlock()
			t.Fatalf("expected only kOtherProv remaining, len=%d", len(svc.credCache))
		}
		svc.credMu.RUnlock()
		if string(sOtherProv) != "sec-mgw_2-mga_1" {
			t.Fatalf("sOtherProv unexpectedly modified: %q", string(sOtherProv))
		}
		if string(sProv2) != "prov-mgw_2" {
			t.Fatalf("sProv2 unexpectedly modified: %q", string(sProv2))
		}

		if _, _, _, _, _, _, ok := svc.getCachedCred(kOtherProv, baseNow); ok {
			t.Fatal("kOtherProv should miss on bumped tenant epoch")
		}
		assertAllBytesZero(t, "lazy stale epoch removal of kOtherProv", sOtherProv)
		assertCacheInvariants(t, svc)
	})

	t.Run("InvalidateTenantRoutes isolates routeCache and preserves credCache and provCredCache", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 64)
		var tntASlices [][]byte

		for _, tid := range []string{"tnt_a", "tnt_b"} {
			rep := svc.routeEpochs(tid)
			g, te := svc.epochs(tid)
			for i := range 3 {
				rk := modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}
				svc.putCachedRoute(rk, gateway.ModelRoute{RevisionID: tid}, baseNow.Add(10*time.Second), baseNow, rep)

				ck := modelCredCacheKey{tenantID: tid, providerID: "mgw_1", accountID: fmt.Sprintf("mga_%d", i)}
				svc.putCachedCred(ck, []byte("secret-"+tid), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
				if tid == "tnt_a" {
					svc.credMu.RLock()
					tntASlices = append(tntASlices, svc.credCache[ck].secretBytes)
					svc.credMu.RUnlock()
				}

				pk := providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i)}
				svc.putCachedProviderCred(pk, []string{"prj_1"}, nil, baseURL, true, []byte("prov-"+tid), baseNow.Add(10*time.Second), baseNow, g, te)
				if tid == "tnt_a" {
					svc.provCredMu.RLock()
					tntASlices = append(tntASlices, svc.provCredCache[pk].keyBytes)
					svc.provCredMu.RUnlock()
				}
			}
		}
		assertCacheInvariants(t, svc)

		svc.InvalidateTenantRoutes("tnt_missing")
		assertCacheInvariants(t, svc)

		svc.InvalidateTenantRoutes("tnt_a")
		assertCacheInvariants(t, svc)

		for i := range 3 {
			if _, _, ok := svc.getCachedRoute(modelRouteCacheKey{tenantID: "tnt_a", projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}, baseNow); ok {
				t.Fatalf("tnt_a route %d should be evicted", i)
			}
			if rt, _, ok := svc.getCachedRoute(modelRouteCacheKey{tenantID: "tnt_b", projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}, baseNow); !ok || rt.RevisionID != "tnt_b" {
				t.Fatalf("tnt_b route %d should remain cached, got (%+v, %v)", i, rt, ok)
			}
			if val, _, _, _, _, _, ok := svc.getCachedCred(modelCredCacheKey{tenantID: "tnt_a", providerID: "mgw_1", accountID: fmt.Sprintf("mga_%d", i)}, baseNow); !ok || val != "secret-tnt_a" {
				t.Fatalf("tnt_a cred %d should remain cached, got (%q, %v)", i, val, ok)
			}
			if _, _, _, _, val, _, ok := svc.getCachedProviderCred(providerCredCacheKey{tenantID: "tnt_a", providerID: fmt.Sprintf("mdp_%d", i)}, baseNow); !ok || val != "prov-tnt_a" {
				t.Fatalf("tnt_a provCred %d should remain cached, got (%q, %v)", i, val, ok)
			}
		}
		for i, sl := range tntASlices {
			if string(sl) != "secret-tnt_a" && string(sl) != "prov-tnt_a" {
				t.Fatalf("tnt_a secret slice[%d] unexpectedly modified: %q", i, string(sl))
			}
		}

		svc.InvalidateTenantRoutes("")
		assertCacheInvariants(t, svc)
		if _, _, ok := svc.getCachedRoute(modelRouteCacheKey{tenantID: "tnt_b", projectID: "prj_0", model: "gpt-4o"}, baseNow); ok {
			t.Fatal("tnt_b route should be evicted after InvalidateTenantRoutes('')")
		}
		if val, _, _, _, _, _, ok := svc.getCachedCred(modelCredCacheKey{tenantID: "tnt_a", providerID: "mgw_1", accountID: "mga_0"}, baseNow); !ok || val != "secret-tnt_a" {
			t.Fatalf("tnt_a cred should still survive InvalidateTenantRoutes(''), got (%q, %v)", val, ok)
		}
		if _, _, _, _, val, _, ok := svc.getCachedProviderCred(providerCredCacheKey{tenantID: "tnt_a", providerID: "mdp_0"}, baseNow); !ok || val != "prov-tnt_a" {
			t.Fatalf("tnt_a provCred should still survive InvalidateTenantRoutes(''), got (%q, %v)", val, ok)
		}
	})

	t.Run("InvalidateTenantRoutes bounds routeEpochGen memory and clears on InvalidateAll", func(t *testing.T) {
		svc := newTestCacheService(t, baseNow, 64)
		svc.routeEpochMaxTenants = 8

		g, te := svc.epochs("tnt_keep")
		svc.putCachedCred(modelCredCacheKey{tenantID: "tnt_keep", providerID: "mgw_1", accountID: "mga_1"}, []byte("keep-cred"), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
		svc.putCachedProviderCred(providerCredCacheKey{tenantID: "tnt_keep", providerID: "mdp_1"}, []string{"prj_1"}, nil, baseURL, true, []byte("keep-prov"), baseNow.Add(10*time.Second), baseNow, g, te)

		for i := range 50 {
			tid := fmt.Sprintf("tnt_churn_%03d", i)
			svc.putCachedRoute(modelRouteCacheKey{tenantID: tid, projectID: "prj_1", model: "gpt-4o"}, gateway.ModelRoute{RevisionID: tid}, baseNow.Add(10*time.Second), baseNow, svc.routeEpochs(tid))
			svc.InvalidateTenantRoutes(tid)
			cur := svc.routeEpochGen.Load()
			if cur == nil || cur.count.Load() > 8 {
				t.Fatalf("step %d: routeEpochGen count exceeded cap 8: %+v", i, cur)
			}
		}
		assertCacheInvariants(t, svc)

		if val, _, _, _, _, _, ok := svc.getCachedCred(modelCredCacheKey{tenantID: "tnt_keep", providerID: "mgw_1", accountID: "mga_1"}, baseNow); !ok || val != "keep-cred" {
			t.Fatalf("credCache must survive route epoch rotation, got (%q, %v)", val, ok)
		}
		if _, _, _, _, val, _, ok := svc.getCachedProviderCred(providerCredCacheKey{tenantID: "tnt_keep", providerID: "mdp_1"}, baseNow); !ok || val != "keep-prov" {
			t.Fatalf("provCredCache must survive route epoch rotation, got (%q, %v)", val, ok)
		}

		svc.InvalidateAll()
		if cur := svc.routeEpochGen.Load(); cur != nil && cur.count.Load() != 0 {
			t.Fatalf("InvalidateAll must clear routeEpochGen tenants, count=%d", cur.count.Load())
		}
		assertCacheInvariants(t, svc)
	})

	t.Run("nil receiver and zero-value CredentialService safety", func(t *testing.T) {
		var nilSvc *CredentialService
		nilSvc.InvalidateAll()
		nilSvc.InvalidateAllRoutes()
		nilSvc.InvalidateTenant("tnt_1")
		nilSvc.InvalidateTenantRoutes("tnt_1")
		nilSvc.InvalidateCredential("tnt_1", "mgw_1", "mga_1")
		nilSvc.sweepExpired(baseNow)
		if err := nilSvc.Close(); err != nil {
			t.Fatalf("nil Close() err = %v", err)
		}

		zeroSvc := &CredentialService{}
		zeroSvc.EnableSingleProcessCache()
		zeroSvc.SetCacheSweepInterval(time.Hour)
		defer func() { _ = zeroSvc.Close() }()

		rk := modelRouteCacheKey{tenantID: "tnt_z", projectID: "prj_z", model: "m"}
		ck := modelCredCacheKey{tenantID: "tnt_z", providerID: "mgw_z", accountID: "mga_z"}
		pk := providerCredCacheKey{tenantID: "tnt_z", providerID: "mdp_z"}

		if _, _, ok := zeroSvc.getCachedRoute(rk, baseNow); ok {
			t.Fatal("expected miss")
		}
		zeroSvc.sweepExpired(baseNow)
		zeroSvc.InvalidateTenant("tnt_z")
		zeroSvc.InvalidateTenantRoutes("tnt_z")
		zeroSvc.InvalidateAllRoutes()
		zeroSvc.InvalidateCredential("tnt_z", "mgw_z", "mga_z")

		rep := zeroSvc.routeEpochs("tnt_z")
		g, te := zeroSvc.epochs("tnt_z")
		zeroSvc.putCachedRoute(rk, gateway.ModelRoute{RevisionID: "z"}, baseNow.Add(5*time.Second), baseNow, rep)
		zeroSvc.putCachedCred(ck, []byte("z-secret"), "d", "s", baseNow, baseNow, baseNow.Add(5*time.Second), baseNow, g, te)
		zeroSvc.putCachedProviderCred(pk, []string{"p"}, nil, baseURL, true, []byte("z-prov"), baseNow.Add(5*time.Second), baseNow, g, te)
		assertCacheInvariants(t, zeroSvc)
	})
}

func TestCredentialCacheExpiredReadAndPartialSweep(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	svc := newTestCacheService(t, baseNow, 32)
	rep := svc.routeEpochs("tnt_1")
	g, te := svc.epochs("tnt_1")

	rk1 := modelRouteCacheKey{tenantID: "tnt_1", projectID: "p1", model: "m1"}
	rk2 := modelRouteCacheKey{tenantID: "tnt_1", projectID: "p2", model: "m2"}
	ck1 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a1"}
	ck2 := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "a2"}
	pk1 := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}
	pk2 := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_2"}

	svc.putCachedRoute(rk1, gateway.ModelRoute{RevisionID: "r1"}, baseNow.Add(2*time.Second), baseNow, rep)
	svc.putCachedRoute(rk2, gateway.ModelRoute{RevisionID: "r2"}, baseNow.Add(10*time.Second), baseNow, rep)
	svc.putCachedCred(ck1, []byte("short-cred"), "d", "s", baseNow, baseNow, baseNow.Add(2*time.Second), baseNow, g, te)
	svc.putCachedCred(ck2, []byte("long-cred"), "d", "s", baseNow, baseNow, baseNow.Add(10*time.Second), baseNow, g, te)
	svc.putCachedProviderCred(pk1, []string{"p1"}, nil, baseURL, true, []byte("short-prov"), baseNow.Add(2*time.Second), baseNow, g, te)
	svc.putCachedProviderCred(pk2, []string{"p2"}, nil, baseURL, true, []byte("long-prov"), baseNow.Add(10*time.Second), baseNow, g, te)
	assertCacheInvariants(t, svc)

	svc.credMu.RLock()
	shortCred := svc.credCache[ck1].secretBytes
	longCred := svc.credCache[ck2].secretBytes
	svc.credMu.RUnlock()
	svc.provCredMu.RLock()
	shortProv := svc.provCredCache[pk1].keyBytes
	longProv := svc.provCredCache[pk2].keyBytes
	svc.provCredMu.RUnlock()

	svc.sweepExpired(baseNow.Add(time.Second))
	assertCacheInvariants(t, svc)

	t3 := baseNow.Add(3 * time.Second)
	if _, _, ok := svc.getCachedRoute(rk1, t3); ok {
		t.Fatal("rk1 should be expired")
	}
	if _, _, _, _, _, _, ok := svc.getCachedCred(ck1, t3); ok {
		t.Fatal("ck1 should be expired")
	}
	if _, _, _, _, _, _, ok := svc.getCachedProviderCred(pk1, t3); ok {
		t.Fatal("pk1 should be expired")
	}
	assertAllBytesZero(t, "expired read shortCred", shortCred)
	assertAllBytesZero(t, "expired read shortProv", shortProv)
	assertCacheInvariants(t, svc)

	if rt, _, ok := svc.getCachedRoute(rk2, t3); !ok || rt.RevisionID != "r2" {
		t.Fatalf("rk2 at t3 = (%+v, %v)", rt, ok)
	}
	if val, _, _, _, _, _, ok := svc.getCachedCred(ck2, t3); !ok || val != "long-cred" {
		t.Fatalf("ck2 at t3 = (%q, %v)", val, ok)
	}
	if _, _, _, _, val, _, ok := svc.getCachedProviderCred(pk2, t3); !ok || val != "long-prov" {
		t.Fatalf("pk2 at t3 = (%q, %v)", val, ok)
	}

	svc.sweepExpired(baseNow.Add(10 * time.Second))
	assertAllBytesZero(t, "sweep longCred", longCred)
	assertAllBytesZero(t, "sweep longProv", longProv)
	assertCacheInvariants(t, svc)
}

func TestCredentialCacheConcurrentReadWriteEvictInvalidateRaceStorm(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	svc := newTestCacheService(t, baseNow, 64)
	heavyRoute := makeHeavyBenchRoute(8)
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	const numTenants = 16
	const keysPerTenant = 12
	tenants := make([]string, numTenants)
	for i := range numTenants {
		tenants[i] = fmt.Sprintf("tnt_%02d", i)
	}

	var failed atomic.Bool
	var wg sync.WaitGroup
	stop := make(chan struct{})

	for w := range uint64(8) {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			state := (id+1)*0x9e3779b97f4a7c15 + 1
			for {
				select {
				case <-stop:
					return
				default:
				}
				state ^= state << 13
				state ^= state >> 7
				state ^= state << 17
				ti := int(state % numTenants)
				ki := int((state >> 8) % keysPerTenant)
				tid := tenants[ti]

				rk := modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", ki), model: "gpt-4o"}
				if rt, _, ok := svc.getCachedRoute(rk, baseNow); ok {
					if len(rt.Members) != 8 || rt.Members[0].ProviderID != "mgw_00" || rt.BaseURLs["mgw_00"].Host != "provider-00.example.com" {
						failed.Store(true)
						t.Errorf("corrupted cached route: members=%d", len(rt.Members))
						return
					}
					rt.Members[0].ProviderID = "TAMPERED"
					rt.Members[0].Accounts[0] = "TAMPERED"
					rt.BaseURLs["mgw_00"].Host = "evil.invalid"
				}

				ck := modelCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mgw_%d", ki%3), accountID: fmt.Sprintf("mga_%d", ki)}
				if val, _, _, _, _, _, ok := svc.getCachedCred(ck, baseNow); ok {
					wantPrefix := "sk-cred-" + tid + "-"
					if !strings.HasPrefix(val, wantPrefix) || strings.ContainsRune(val, '\x00') {
						failed.Store(true)
						t.Errorf("corrupted or zeroized cred returned: %q (want prefix %q)", val, wantPrefix)
						return
					}
				}

				pk := providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", ki)}
				if allowed, keyAllowed, u, _, val, _, ok := svc.getCachedProviderCred(pk, baseNow); ok {
					wantPrefix := "sk-prov-" + tid + "-"
					if !strings.HasPrefix(val, wantPrefix) || strings.ContainsRune(val, '\x00') || len(allowed) != 1 || allowed[0] != "prj_ok" || u.Host != "api.openai.com" {
						failed.Store(true)
						t.Errorf("corrupted or zeroized provider cred returned: val=%q allowed=%v host=%q", val, allowed, u.Host)
						return
					}
					allowed[0] = "TAMPERED"
					if len(keyAllowed) > 0 {
						keyAllowed[0] = "TAMPERED"
					}
					u.Host = "evil.invalid"
				}
			}
		}(w)
	}

	for w := range uint64(4) {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			state := (id+100)*0x9e3779b97f4a7c15 + 1
			for {
				select {
				case <-stop:
					return
				default:
				}
				state ^= state << 13
				state ^= state >> 7
				state ^= state << 17
				ti := int(state % numTenants)
				ki := int((state >> 8) % keysPerTenant)
				tid := tenants[ti]
				rep := svc.routeEpochs(tid)
				g, te := svc.epochs(tid)
				ttl := time.Duration(1+int64(state%20)) * time.Second
				exp := baseNow.Add(ttl)

				rk := modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", ki), model: "gpt-4o"}
				svc.putCachedRoute(rk, heavyRoute, exp, baseNow, rep)

				ck := modelCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mgw_%d", ki%3), accountID: fmt.Sprintf("mga_%d", ki)}
				svc.putCachedCred(ck, []byte(fmt.Sprintf("sk-cred-%s-%d", tid, ki)), "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)

				pk := providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", ki)}
				svc.putCachedProviderCred(pk, []string{"prj_ok"}, []string{"prj_ok"}, baseURL, true, []byte(fmt.Sprintf("sk-prov-%s-%d", tid, ki)), exp, baseNow, g, te)
			}
		}(w)
	}

	for w := range uint64(4) {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			state := (id+200)*0x9e3779b97f4a7c15 + 1
			for {
				select {
				case <-stop:
					return
				default:
				}
				state ^= state << 13
				state ^= state >> 7
				state ^= state << 17
				tid := tenants[int(state%numTenants)]
				switch state % 12 {
				case 0, 1, 2:
					svc.InvalidateTenant(tid)
				case 3, 4:
					svc.InvalidateTenantRoutes(tid)
				case 5, 6:
					svc.InvalidateCredential(tid, fmt.Sprintf("mgw_%d", (state>>4)%3), fmt.Sprintf("mga_%d", (state>>8)%keysPerTenant))
				case 7, 8:
					svc.InvalidateCredential(tid, fmt.Sprintf("mgw_%d", (state>>4)%3), "")
				case 9:
					svc.sweepExpired(baseNow.Add(5 * time.Second))
				case 10:
					svc.InvalidateAllRoutes()
				case 11:
					svc.InvalidateAll()
				}
			}
		}(w)
	}

	time.Sleep(400 * time.Millisecond)
	close(stop)
	wg.Wait()

	if failed.Load() {
		t.Fatal("concurrent stress detected data corruption or zeroization leak")
	}
	assertCacheInvariants(t, svc)

	if err := svc.Close(); err != nil {
		t.Fatalf("Close() err = %v", err)
	}
	assertCacheInvariants(t, svc)
}
