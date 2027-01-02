package service

import (
	"fmt"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func newBenchCredentialService(b *testing.B, maxEntries int, now time.Time) *CredentialService {
	b.Helper()
	clk := clocktest.New(now)
	svc := NewCredentialService(nil, nil)
	svc.SetClock(clk)
	svc.SetCacheTTL(10 * time.Minute)
	svc.SetCacheSweepInterval(time.Hour)
	svc.cacheMaxEntries = maxEntries
	svc.EnableSingleProcessCache()
	b.Cleanup(func() { _ = svc.Close() })
	return svc
}

func makeHeavyBenchRoute(memberCount int) gateway.ModelRoute {
	bTrue, bFalse := true, false
	i32A, i32B := int32(4), int32(60)
	i64Val := int64(4096)
	iMin, iMax, iCap := 100, 5000, 2048
	expTime := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

	members := make([]route.Member, memberCount)
	memberIndexes := make([]int, memberCount)
	baseURLs := make(map[string]*url.URL, memberCount)
	providerURLs := make(map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL, memberCount)
	providerUpdatedAt := make(map[string]time.Time, memberCount)
	accountLimits := make(map[string]domain.AccountLimits, memberCount*2)
	accountMeta := make(map[string]gateway.AccountRouteMeta, memberCount*2)
	prices := make([]*gateway.ModelPriceSnapshot, memberCount)

	for i := range memberCount {
		pid := fmt.Sprintf("mgw_%02d", i)
		a1 := fmt.Sprintf("mga_%02d_1", i)
		a2 := fmt.Sprintf("mga_%02d_2", i)
		u, _ := url.Parse(fmt.Sprintf("https://provider-%02d.example.com/v1", i))
		members[i] = route.Member{
			ProviderID: pid,
			Accounts:   []string{a1, a2},
			AccountLimits: map[string]route.Limits{
				a1: {MaxConcurrency: 4, MaxRPM: 60},
				a2: {MaxConcurrency: 4, MaxRPM: 60},
			},
			AccountQuotas: map[string]route.AccountQuota{
				a1: {Known: true, UsedPercent: 12.5},
				a2: {Known: true, UsedPercent: 25.0},
			},
		}
		memberIndexes[i] = i
		baseURLs[pid] = cloneURL(u)
		providerURLs[pid] = map[wire.Protocol]gateway.ResolvedUpstreamURL{
			wire.Chat: {
				URL:         cloneURL(u),
				AuthHeader:  "Authorization",
				CloudConfig: domain.UpstreamCloudConfig{PluginOptions: map[string]bool{"opt_a": true, "opt_b": false}},
			},
			wire.Anthropic: {
				URL:         cloneURL(u),
				AuthHeader:  "x-api-key",
				CloudConfig: domain.UpstreamCloudConfig{PluginOptions: map[string]bool{"opt_c": true}},
			},
		}
		providerUpdatedAt[pid] = expTime
		accountLimits[a1] = domain.AccountLimits{MaxConcurrency: clonePtr(&i32A), MaxRPM: clonePtr(&i32B)}
		accountLimits[a2] = domain.AccountLimits{MaxConcurrency: clonePtr(&i32A), MaxRPM: clonePtr(&i32B)}
		accountMeta[a1] = gateway.AccountRouteMeta{PlanType: "pro", TokenExpiresAt: clonePtr(&expTime)}
		accountMeta[a2] = gateway.AccountRouteMeta{PlanType: "team", TokenExpiresAt: clonePtr(&expTime)}
		prices[i] = &gateway.ModelPriceSnapshot{
			CatalogEntryID: fmt.Sprintf("mce_%02d", i),
			Price:          domain.ModelPrice{Currency: "USD", InputPerMTok: "2.5", OutputPerMTok: "10.0"},
		}
	}
	decURL, _ := url.Parse("https://decision.example.com/v1")

	return gateway.ModelRoute{
		RouteGroupID:      "mrg_heavy",
		ModelSlug:         "gpt-4o",
		RevisionID:        "mrr_heavy",
		Strategy:          domain.RouteStrategyOrder,
		Members:           members,
		MemberIndexes:     memberIndexes,
		BaseURLs:          baseURLs,
		ProviderURLs:      providerURLs,
		ProviderUpdatedAt: providerUpdatedAt,
		AccountLimits:     accountLimits,
		AccountMeta:       accountMeta,
		Prices:            prices,
		Skipped:           []gateway.SkippedMember{{ProviderID: "mgw_skip", Reason: "disabled"}},
		PIIMasking:        true,
		PIIConfig: &domain.PIIMaskingConfig{
			Emails:         clonePtr(&bTrue),
			Phones:         clonePtr(&bTrue),
			IPs:            clonePtr(&bFalse),
			Secrets:        clonePtr(&bTrue),
			CreditCards:    clonePtr(&bTrue),
			NationalIDs:    clonePtr(&bFalse),
			CustomTerms:    []string{"ACME-SECRET", "PROJECT-X"},
			AllowlistTerms: []string{"public@example.com"},
		},
		ContentRoutingEnabled: true,
		ContentRouting: &domain.ContentRoutingPolicy{
			Rules: []domain.ContentRoutingRule{{
				ID:                "crr_1",
				Name:              "code",
				HasTools:          clonePtr(&bTrue),
				HasImages:         clonePtr(&bFalse),
				MinMessageChars:   clonePtr(&iMin),
				MaxMessageChars:   clonePtr(&iMax),
				Keywords:          []string{"refactor", "sql"},
				TargetMemberIndex: 0,
			}},
			DecisionModel: &domain.DecisionModelConfig{
				ProviderID:   "mgw_00",
				BackendModel: "gpt-4o-mini",
				Protocol:     domain.GatewayProtocolChat,
				TimeoutMS:    1500,
				Hints:        []string{"prefer-fast"},
			},
		},
		DecisionTarget: &gateway.DecisionTarget{
			ProviderID:  "mgw_00",
			BaseURL:     cloneURL(decURL),
			CloudConfig: domain.UpstreamCloudConfig{PluginOptions: map[string]bool{"dec_opt": true}},
			Accounts:    []string{"mga_00_1"},
			Hints:       []string{"hint_1"},
			Price:       &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_dec", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "0.1"}},
		},
		Policies: []domain.ModelGatewayPolicy{{
			ID:       "mgp_1",
			TenantID: "tnt_0000",
			Name:     "strict-policy",
			Enabled:  true,
			Priority: 10,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				CallerKinds:     []string{domain.LLMCallerInstance},
				ProjectIDs:      []string{"prj_1"},
				RouteGroupIDs:   []string{"mrg_heavy"},
				ModelSlugs:      []string{"gpt-4o"},
				Protocols:       []string{domain.GatewayProtocolChat},
				Stream:          clonePtr(&bTrue),
				RequestBytesGT:  clonePtr(&i64Val),
				TimeWindowUTC:   &domain.PolicyTimeWindowUTC{StartHour: 9, EndHour: 17},
				HasTools:        clonePtr(&bTrue),
				HasImages:       clonePtr(&bFalse),
				MinMessageChars: clonePtr(&iMin),
				MaxMessageChars: clonePtr(&iMax),
				PromptRegexes:   []string{"secret-[0-9]+"},
			},
			Actions: domain.ModelGatewayPolicyActions{
				CapMaxTokens:      clonePtr(&iCap),
				PreferProviderIDs: []string{"mgw_00"},
				InjectSystemPrompt: &domain.PolicySystemPromptAction{
					Mode:    domain.PolicySystemPromptPrepend,
					Content: "Follow corporate policy.",
				},
			},
		}},
	}
}

func makeBenchTenantIDs(count int) []string {
	out := make([]string, count)
	for i := range count {
		out[i] = fmt.Sprintf("tnt_%04d", i)
	}
	return out
}

func BenchmarkPutCachedRoute(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	lightRoute := gateway.ModelRoute{RouteGroupID: "mrg_1", ModelSlug: "gpt-4o", RevisionID: "mrr_1"}

	for _, capSize := range []int{100, 2048, 5000, 10000} {
		b.Run(fmt.Sprintf("C=%d", capSize), func(b *testing.B) {
			svc := newBenchCredentialService(b, capSize, baseNow)
			ringSize := capSize * 2
			keys := make([]modelRouteCacheKey, ringSize)
			for i := range ringSize {
				keys[i] = modelRouteCacheKey{
					tenantID:  tenants[i%len(tenants)],
					projectID: fmt.Sprintf("prj_%d", i),
					model:     "gpt-4o",
				}
			}
			for i := range capSize {
				svc.putCachedRoute(keys[i], lightRoute, baseNow.Add(time.Minute+time.Duration(i)*time.Microsecond), baseNow, svc.routeEpochs(keys[i].tenantID))
			}
			if got := len(svc.routeCache); got != capSize {
				b.Fatalf("prefill routeCache len=%d, want %d", got, capSize)
			}
			idx := capSize
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				k := keys[idx%ringSize]
				exp := baseNow.Add(time.Minute + time.Duration(capSize+i)*time.Microsecond)
				svc.putCachedRoute(k, lightRoute, exp, baseNow, svc.routeEpochs(k.tenantID))
				idx++
			}
		})
	}
}

func BenchmarkPutCachedCred(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")

	for _, capSize := range []int{100, 2048, 5000, 10000} {
		b.Run(fmt.Sprintf("C=%d", capSize), func(b *testing.B) {
			svc := newBenchCredentialService(b, capSize, baseNow)
			ringSize := capSize * 2
			keys := make([]modelCredCacheKey, ringSize)
			for i := range ringSize {
				keys[i] = modelCredCacheKey{
					tenantID:        tenants[i%len(tenants)],
					providerID:      fmt.Sprintf("mgw_%d", i%32),
					accountID:       fmt.Sprintf("mga_%d", i),
					hasExpectedTime: true,
					expectedUnixNS:  baseNow.UnixNano(),
				}
			}
			for i := range capSize {
				g, te := svc.epochs(keys[i].tenantID)
				svc.putCachedCred(keys[i], secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, baseNow.Add(time.Minute+time.Duration(i)*time.Microsecond), baseNow, g, te)
			}
			if got := len(svc.credCache); got != capSize {
				b.Fatalf("prefill credCache len=%d, want %d", got, capSize)
			}
			idx := capSize
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				k := keys[idx%ringSize]
				g, te := svc.epochs(k.tenantID)
				exp := baseNow.Add(time.Minute + time.Duration(capSize+i)*time.Microsecond)
				svc.putCachedCred(k, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				idx++
			}
		})
	}
}

func BenchmarkPutCachedProviderCred(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	secretVal := []byte("sk-legacy-benchmark-secret-0123456789abcdef")
	allowed := []string{"prj_1", "prj_2"}
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	for _, capSize := range []int{100, 2048, 5000, 10000} {
		b.Run(fmt.Sprintf("C=%d", capSize), func(b *testing.B) {
			svc := newBenchCredentialService(b, capSize, baseNow)
			ringSize := capSize * 2
			keys := make([]providerCredCacheKey, ringSize)
			for i := range ringSize {
				keys[i] = providerCredCacheKey{
					tenantID:   tenants[i%len(tenants)],
					providerID: fmt.Sprintf("mdp_%d", i),
				}
			}
			for i := range capSize {
				g, te := svc.epochs(keys[i].tenantID)
				svc.putCachedProviderCred(keys[i], allowed, allowed, baseURL, true, secretVal, baseNow.Add(time.Minute+time.Duration(i)*time.Microsecond), baseNow, g, te)
			}
			if got := len(svc.provCredCache); got != capSize {
				b.Fatalf("prefill provCredCache len=%d, want %d", got, capSize)
			}
			idx := capSize
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				k := keys[idx%ringSize]
				g, te := svc.epochs(k.tenantID)
				exp := baseNow.Add(time.Minute + time.Duration(capSize+i)*time.Microsecond)
				svc.putCachedProviderCred(k, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
				idx++
			}
		})
	}
}

func BenchmarkInvalidateTenant(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const numTenants = 1000
	tenants := makeBenchTenantIDs(numTenants)
	lightRoute := gateway.ModelRoute{RouteGroupID: "mrg_1", ModelSlug: "gpt-4o", RevisionID: "mrr_1"}
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")
	allowed := []string{"prj_1"}
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	for _, n := range []int{100, 2048, 10000} {
		b.Run(fmt.Sprintf("N=%d/hit", n), func(b *testing.B) {
			svc := newBenchCredentialService(b, n+1024, baseNow)
			activeTenants := min(n, numTenants)
			type tenantEntries struct {
				routes []modelRouteCacheKey
				creds  []modelCredCacheKey
				provs  []providerCredCacheKey
			}
			byTenant := make([]tenantEntries, activeTenants)
			for i := range n {
				ti := i % activeTenants
				tid := tenants[ti]
				byTenant[ti].routes = append(byTenant[ti].routes, modelRouteCacheKey{
					tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o",
				})
				byTenant[ti].creds = append(byTenant[ti].creds, modelCredCacheKey{
					tenantID: tid, providerID: fmt.Sprintf("mgw_%d", i%4), accountID: fmt.Sprintf("mga_%d", i),
				})
				byTenant[ti].provs = append(byTenant[ti].provs, providerCredCacheKey{
					tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i),
				})
			}
			refillTenant := func(ti int) {
				tid := tenants[ti]
				rep := svc.routeEpochs(tid)
				g, te := svc.epochs(tid)
				exp := baseNow.Add(10 * time.Minute)
				for _, k := range byTenant[ti].routes {
					svc.putCachedRoute(k, lightRoute, exp, baseNow, rep)
				}
				for _, k := range byTenant[ti].creds {
					svc.putCachedCred(k, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				}
				for _, k := range byTenant[ti].provs {
					svc.putCachedProviderCred(k, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
				}
			}
			for ti := range activeTenants {
				refillTenant(ti)
			}
			if got := len(svc.routeCache); got != n {
				b.Fatalf("prefill routeCache len=%d, want %d", got, n)
			}

			batch := max(activeTenants/10, 1)
			dirty := make([]int, 0, batch)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ti := i % activeTenants
				svc.InvalidateTenant(tenants[ti])
				dirty = append(dirty, ti)
				if len(dirty) == batch {
					b.StopTimer()
					for _, d := range dirty {
						refillTenant(d)
					}
					dirty = dirty[:0]
					b.StartTimer()
				}
			}
		})

		b.Run(fmt.Sprintf("N=%d/empty_tenant", n), func(b *testing.B) {
			svc := newBenchCredentialService(b, n+1024, baseNow)
			exp := baseNow.Add(10 * time.Minute)
			for i := range n {
				tid := tenants[i%numTenants]
				g, te := svc.epochs(tid)
				svc.putCachedRoute(modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}, lightRoute, exp, baseNow, svc.routeEpochs(tid))
				svc.putCachedCred(modelCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mgw_%d", i%4), accountID: fmt.Sprintf("mga_%d", i)}, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				svc.putCachedProviderCred(providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i)}, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
			}
			if got := len(svc.routeCache); got != n {
				b.Fatalf("prefill routeCache len=%d, want %d", got, n)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				svc.InvalidateTenant("tnt_missing")
			}
		})
	}
}

func BenchmarkInvalidateCredential(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const numTenants = 1000
	tenants := makeBenchTenantIDs(numTenants)
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")
	allowed := []string{"prj_1"}
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	for _, n := range []int{100, 2048, 10000} {
		b.Run(fmt.Sprintf("N=%d/account", n), func(b *testing.B) {
			svc := newBenchCredentialService(b, n+1024, baseNow)
			keys := make([]modelCredCacheKey, n)
			exp := baseNow.Add(10 * time.Minute)
			for i := range n {
				k := modelCredCacheKey{
					tenantID:        tenants[i%numTenants],
					providerID:      fmt.Sprintf("mgw_%d", i%4),
					accountID:       fmt.Sprintf("mga_%d", i),
					hasExpectedTime: true,
					expectedUnixNS:  baseNow.UnixNano(),
				}
				keys[i] = k
				g, te := svc.epochs(k.tenantID)
				svc.putCachedCred(k, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
			}
			if got := len(svc.credCache); got != n {
				b.Fatalf("prefill credCache len=%d, want %d", got, n)
			}
			batch := max(n/20, 1)
			dirty := make([]int, 0, batch)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				idx := i % n
				k := keys[idx]
				svc.InvalidateCredential(k.tenantID, k.providerID, k.accountID)
				dirty = append(dirty, idx)
				if len(dirty) == batch {
					b.StopTimer()
					for _, d := range dirty {
						dk := keys[d]
						g, te := svc.epochs(dk.tenantID)
						svc.putCachedCred(dk, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
					}
					dirty = dirty[:0]
					b.StartTimer()
				}
			}
		})

		b.Run(fmt.Sprintf("N=%d/provider_all_accounts", n), func(b *testing.B) {
			svc := newBenchCredentialService(b, n+1024, baseNow)
			keys := make([]modelCredCacheKey, n)
			pkeys := make([]providerCredCacheKey, n)
			exp := baseNow.Add(10 * time.Minute)
			for i := range n {
				tid := tenants[i%numTenants]
				pid := fmt.Sprintf("mgw_%d", i)
				k := modelCredCacheKey{
					tenantID:   tid,
					providerID: pid,
					accountID:  fmt.Sprintf("mga_%d", i),
				}
				pk := providerCredCacheKey{tenantID: tid, providerID: pid}
				keys[i] = k
				pkeys[i] = pk
				g, te := svc.epochs(tid)
				svc.putCachedCred(k, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				svc.putCachedProviderCred(pk, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
			}
			if got := len(svc.credCache); got != n {
				b.Fatalf("prefill credCache len=%d, want %d", got, n)
			}
			batch := max(n/20, 1)
			dirty := make([]int, 0, batch)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				idx := i % n
				k := keys[idx]
				svc.InvalidateCredential(k.tenantID, k.providerID, "")
				dirty = append(dirty, idx)
				if len(dirty) == batch {
					b.StopTimer()
					for _, d := range dirty {
						dk := keys[d]
						g, te := svc.epochs(dk.tenantID)
						svc.putCachedCred(dk, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
						svc.putCachedProviderCred(pkeys[d], allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
					}
					dirty = dirty[:0]
					b.StartTimer()
				}
			}
		})
	}
}

func BenchmarkSweepExpiredIdle(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	lightRoute := gateway.ModelRoute{RouteGroupID: "mrg_1", ModelSlug: "gpt-4o", RevisionID: "mrr_1"}
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")
	allowed := []string{"prj_1"}
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	for _, n := range []int{2048, 10000} {
		b.Run(fmt.Sprintf("N=%d/0_expired", n), func(b *testing.B) {
			svc := newBenchCredentialService(b, n+1024, baseNow)
			exp := baseNow.Add(10 * time.Minute)
			for i := range n {
				tid := tenants[i%len(tenants)]
				g, te := svc.epochs(tid)
				svc.putCachedRoute(modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}, lightRoute, exp, baseNow, svc.routeEpochs(tid))
				svc.putCachedCred(modelCredCacheKey{tenantID: tid, providerID: "mgw_1", accountID: fmt.Sprintf("mga_%d", i)}, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				svc.putCachedProviderCred(providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i)}, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
			}
			if got := len(svc.routeCache); got != n {
				b.Fatalf("prefill routeCache len=%d, want %d", got, n)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				svc.sweepExpired(baseNow)
			}
		})
	}
}

func BenchmarkConcurrentHotReadHeavyRoute18Core(b *testing.B) {
	const capSize = 10000
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	heavyRoute := makeHeavyBenchRoute(8)

	svc := newBenchCredentialService(b, capSize, baseNow)
	keys := make([]modelRouteCacheKey, capSize)
	exp := baseNow.Add(10 * time.Minute)
	for i := range capSize {
		k := modelRouteCacheKey{
			tenantID:  tenants[i%len(tenants)],
			projectID: fmt.Sprintf("prj_%d", i),
			model:     "gpt-4o",
		}
		keys[i] = k
		svc.putCachedRoute(k, heavyRoute, exp, baseNow, svc.routeEpochs(k.tenantID))
	}
	if got := len(svc.routeCache); got != capSize {
		b.Fatalf("prefill routeCache len=%d, want %d", got, capSize)
	}

	var workerSeq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		state := workerSeq.Add(1)*0x9e3779b97f4a7c15 + 1
		for pb.Next() {
			state ^= state << 13
			state ^= state >> 7
			state ^= state << 17
			k := keys[state&63]
			rt, _, ok := svc.getCachedRoute(k, baseNow)
			if !ok || len(rt.Members) != 8 {
				b.Errorf("unexpected miss or corrupted route: ok=%v members=%d", ok, len(rt.Members))
				return
			}
		}
	})
}

func BenchmarkConcurrentHotReadCred18Core(b *testing.B) {
	const capSize = 10000
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(1000)
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")

	svc := newBenchCredentialService(b, capSize, baseNow)
	keys := make([]modelCredCacheKey, capSize)
	exp := baseNow.Add(10 * time.Minute)
	for i := range capSize {
		k := modelCredCacheKey{
			tenantID:        tenants[i%len(tenants)],
			providerID:      "mgw_1",
			accountID:       fmt.Sprintf("mga_%d", i),
			hasExpectedTime: true,
			expectedUnixNS:  baseNow.UnixNano(),
		}
		keys[i] = k
		g, te := svc.epochs(k.tenantID)
		svc.putCachedCred(k, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
	}
	if got := len(svc.credCache); got != capSize {
		b.Fatalf("prefill credCache len=%d, want %d", got, capSize)
	}

	var workerSeq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		state := workerSeq.Add(1)*0x9e3779b97f4a7c15 + 1
		for pb.Next() {
			state ^= state << 13
			state ^= state >> 7
			state ^= state << 17
			k := keys[state&63]
			val, _, _, _, _, _, ok := svc.getCachedCred(k, baseNow)
			if !ok || len(val) == 0 {
				b.Errorf("unexpected cred miss: ok=%v", ok)
				return
			}
		}
	})
}

func BenchmarkConcurrentMixedThrash18Core(b *testing.B) {
	const capSize = 10000
	const numTenants = 5000
	baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tenants := makeBenchTenantIDs(numTenants)
	heavyRoute := makeHeavyBenchRoute(8)
	secretVal := []byte("sk-live-benchmark-secret-0123456789abcdef")
	allowed := []string{"prj_1"}
	baseURL, _ := url.Parse("https://api.openai.com/v1")

	svc := newBenchCredentialService(b, capSize, baseNow)
	const ringSize = capSize * 2
	routeKeys := make([]modelRouteCacheKey, ringSize)
	credKeys := make([]modelCredCacheKey, ringSize)
	provKeys := make([]providerCredCacheKey, ringSize)
	for i := range ringSize {
		tid := tenants[i%numTenants]
		routeKeys[i] = modelRouteCacheKey{tenantID: tid, projectID: fmt.Sprintf("prj_%d", i), model: "gpt-4o"}
		credKeys[i] = modelCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mgw_%d", i%4), accountID: fmt.Sprintf("mga_%d", i)}
		provKeys[i] = providerCredCacheKey{tenantID: tid, providerID: fmt.Sprintf("mdp_%d", i)}
	}
	for i := range capSize {
		exp := baseNow.Add(10*time.Minute + time.Duration(i)*time.Microsecond)
		g, te := svc.epochs(routeKeys[i].tenantID)
		svc.putCachedRoute(routeKeys[i], heavyRoute, exp, baseNow, svc.routeEpochs(routeKeys[i].tenantID))
		svc.putCachedCred(credKeys[i], secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
		svc.putCachedProviderCred(provKeys[i], allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
	}
	if got := len(svc.routeCache); got != capSize {
		b.Fatalf("prefill routeCache len=%d, want %d", got, capSize)
	}

	var workerSeq atomic.Uint64
	var writeSeq atomic.Int64
	writeSeq.Store(capSize)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		state := workerSeq.Add(1)*0x9e3779b97f4a7c15 + 1
		for pb.Next() {
			state ^= state << 13
			state ^= state >> 7
			state ^= state << 17
			op := state % 101
			switch {
			case op < 95:
				cur := writeSeq.Load()
				offset := int64(state%(capSize/2)) + 1
				idx := int((cur - offset) % ringSize)
				_, _, _ = svc.getCachedRoute(routeKeys[idx], baseNow)
				_, _, _, _, _, _, _ = svc.getCachedCred(credKeys[idx], baseNow)
			case op < 100:
				seq := writeSeq.Add(1) - 1
				idx := int(seq % ringSize)
				rk := routeKeys[idx]
				ck := credKeys[idx]
				pk := provKeys[idx]
				g, te := svc.epochs(rk.tenantID)
				exp := baseNow.Add(10*time.Minute + time.Duration(seq)*time.Microsecond)
				svc.putCachedRoute(rk, heavyRoute, exp, baseNow, svc.routeEpochs(rk.tenantID))
				svc.putCachedCred(ck, secretVal, "https://api.openai.com", "sec_1", baseNow, baseNow, exp, baseNow, g, te)
				svc.putCachedProviderCred(pk, allowed, allowed, baseURL, true, secretVal, exp, baseNow, g, te)
			default:
				tid := tenants[int((state>>8)%numTenants)]
				svc.InvalidateTenant(tid)
			}
		}
	})
}
