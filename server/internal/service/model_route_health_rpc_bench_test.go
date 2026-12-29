package service

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func makeGlobalHealthScaleFixture(tb testing.TB, numGroups int) *routeHealthBatchFakeDB {
	tb.Helper()
	const numProviders = 5
	enabled := true
	providers := make([]sqlc.ListModelRouteProvidersRow, numProviders)
	accounts := make([]sqlc.ListModelRouteAccountsForHealthRow, 0, numProviders*2)
	catalog := make([]sqlc.ListModelRouteCatalogEntriesRow, 0, numProviders)
	for p := range numProviders {
		pid := fmt.Sprintf("mgw_bench_%02d", p)
		providers[p] = sqlc.ListModelRouteProvidersRow{
			ID:           pid,
			Name:         fmt.Sprintf("Provider %02d", p),
			PluginKey:    domain.GatewayPluginOpenGent,
			ProviderKind: domain.GatewayKindNative,
			Status:       domain.GatewayStatusActive,
		}
		for a := range 2 {
			accounts = append(accounts, sqlc.ListModelRouteAccountsForHealthRow{
				ID:             fmt.Sprintf("mga_bench_%02d_%02d", p, a),
				ProviderID:     pid,
				AccountLabel:   fmt.Sprintf("Account %02d-%02d", p, a),
				Status:         domain.AccountStatusActive,
				HasCredential:  true,
				MaxConcurrency: pgtype.Int4{Int32: 10, Valid: true},
				MaxRpm:         pgtype.Int4{Int32: 120, Valid: true},
			})
		}
		catalog = append(catalog, sqlc.ListModelRouteCatalogEntriesRow{
			ID:           fmt.Sprintf("mce_bench_%02d", p),
			ProviderID:   pid,
			BackendModel: fmt.Sprintf("model-%02d", p),
			Protocols:    []string{"chat"},
		})
	}

	strategies := []string{
		domain.RouteStrategyOrder,
		domain.RouteStrategyFastest,
		domain.RouteStrategyDrain,
	}
	groups := make([]sqlc.ModelRouteGroup, numGroups)
	revs := make([]sqlc.ModelRouteRevision, numGroups)
	for i := range numGroups {
		gid := fmt.Sprintf("mrg_bench_%04d", i)
		rid := fmt.Sprintf("mrr_bench_%04d", i)
		strategy := strategies[i%len(strategies)]
		p0 := i % numProviders
		p1 := (i + 1) % numProviders
		groups[i] = sqlc.ModelRouteGroup{
			ID:                  gid,
			TenantID:            "tnt_1",
			Name:                fmt.Sprintf("Group %04d", i),
			ModelSlug:           fmt.Sprintf("slug-%04d", i),
			Strategy:            strategy,
			Status:              domain.RouteGroupPublished,
			PublishedRevisionID: pgtype.Text{String: rid, Valid: true},
			ManagedMode:         domain.RouteGroupManagedManual,
		}
		revs[i] = sqlc.ModelRouteRevision{
			ID:               rid,
			TenantID:         "tnt_1",
			RouteGroupID:     gid,
			RevisionNo:       1,
			StrategySnapshot: mustRouteHealthJSON(tb, domain.RouteStrategySnapshot{Strategy: strategy}),
			MembersSnapshot: mustRouteHealthJSON(tb, []domain.RouteMember{
				{
					ID:           fmt.Sprintf("m_%04d_0", i),
					ProviderID:   fmt.Sprintf("mgw_bench_%02d", p0),
					BackendModel: fmt.Sprintf("model-%02d", p0),
					Protocol:     "chat",
					Priority:     0,
					Weight:       1,
					Enabled:      &enabled,
				},
				{
					ID:           fmt.Sprintf("m_%04d_1", i),
					ProviderID:   fmt.Sprintf("mgw_bench_%02d", p1),
					BackendModel: fmt.Sprintf("model-%02d", p1),
					Protocol:     "chat",
					Priority:     1,
					Weight:       1,
					Enabled:      &enabled,
				},
			}),
		}
	}

	return &routeHealthBatchFakeDB{
		skipHistory: true,
		groups:      groups,
		revisions:   revs,
		providers:   providers,
		accounts:    accounts,
		catalog:     catalog,
		plugins: []sqlc.ListTenantModelGatewayPluginStatesRow{
			{
				PluginKey:           domain.GatewayPluginOpenGent,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
		},
	}
}

func startGatewayHealthTestServer(
	tb testing.TB,
	reg *route.Registry,
	rtt time.Duration,
	reqCount *atomic.Int64,
	wrap func(http.Handler) http.Handler,
) (*gateway.ConnectionTestClient, func()) {
	tb.Helper()
	ca, _, _, err := pki.GenerateCA("opengent-bench", clock.Real{})
	if err != nil {
		tb.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(gateway.ControlPlaneComponent, time.Hour)
	if err != nil {
		tb.Fatal(err)
	}
	srvCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		tb.Fatal(err)
	}
	proxy := &gateway.CredentialProxy{
		ModelGateway: &gateway.ModelGateway{
			Registry:      reg,
			AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120},
		},
	}
	var handler http.Handler = proxy
	if wrap != nil {
		handler = wrap(handler)
	}
	if rtt > 0 || reqCount != nil {
		next := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reqCount != nil {
				reqCount.Add(1)
			}
			if rtt > 0 {
				timer := time.NewTimer(rtt)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
	srv.StartTLS()
	client := gateway.NewConnectionTestClient(srv.Listener.Addr().String(), "credentials.test", cpCert, ca)
	return client, srv.Close
}

func BenchmarkListGlobalHealthGatewayRPC(b *testing.B) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	reg := route.NewRegistry(route.Options{})
	st := reg.Tenant("tnt_1")
	st.Failed(route.Candidate{
		Member:       0,
		ProviderID:   "mgw_bench_00",
		AccountID:    "mga_bench_00_00",
		BackendModel: "model-00",
		Protocol:     wire.Chat,
	}, modelgateway.ErrorRateLimited, 5*time.Minute)
	st.RecordSpeed(route.Candidate{
		Member:       0,
		ProviderID:   "mgw_bench_01",
		AccountID:    "mga_bench_01_00",
		BackendModel: "model-01",
		Protocol:     wire.Chat,
	}, 180*time.Millisecond, 90, time.Second)

	for _, rtt := range []time.Duration{0, 10 * time.Millisecond} {
		for _, n := range []int{1, 10, 100, 500} {
			name := fmt.Sprintf("RTT=%s/Groups=%d", rtt, n)
			b.Run(name, func(b *testing.B) {
				var reqCount atomic.Int64
				client, closeSrv := startGatewayHealthTestServer(b, reg, rtt, &reqCount, nil)
				defer closeSrv()

				db := makeGlobalHealthScaleFixture(b, n)
				storeObj := &routeHealthBatchStore{
					routeHealthBatchBaseStore: routeHealthBatchBaseStore{
						db:          db,
						skipHistory: true,
					},
				}
				svc := NewModelRouteGroupService(storeObj, nil, clocktest.New(now)).WithHealthClient(client)

				warm, err := svc.ListGlobalHealth(ctx)
				if err != nil {
					b.Fatalf("warmup ListGlobalHealth: %v", err)
				}
				if !warm.GatewayReachable || len(warm.Items) != n {
					b.Fatalf("warmup unexpected result: reachable=%v items=%d want %d", warm.GatewayReachable, len(warm.Items), n)
				}

				reqCount.Store(0)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					got, err := svc.ListGlobalHealth(ctx)
					if err != nil {
						b.Fatalf("ListGlobalHealth: %v", err)
					}
					if !got.GatewayReachable || len(got.Items) != n {
						b.Fatalf("unexpected result: reachable=%v items=%d want %d", got.GatewayReachable, len(got.Items), n)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(reqCount.Load())/float64(b.N), "http-reqs/op")
			})
		}
	}
}
