package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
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

type singleOnlyHealthClient struct {
	inner ModelRouteHealthClient
}

func (c *singleOnlyHealthClient) RouteGroupHealth(ctx context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	return c.inner.RouteGroupHealth(ctx, req)
}

func (c *singleOnlyHealthClient) ResetRouteGroupCooldown(ctx context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	return c.inner.ResetRouteGroupCooldown(ctx, req)
}

func startFixedClockGatewayServer(
	tb testing.TB,
	fixedNow time.Time,
	reg *route.Registry,
	wrap func(http.Handler) http.Handler,
) (*gateway.ConnectionTestClient, func()) {
	tb.Helper()
	ca, _, _, err := pki.GenerateCA("opengent-rpc-test", clock.Real{})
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
		Clock: clocktest.New(fixedNow),
		ModelGateway: &gateway.ModelGateway{
			Registry:      reg,
			AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120},
		},
	}
	var handler http.Handler = proxy
	if wrap != nil {
		handler = wrap(handler)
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

func makeRichGlobalHealthFixture(t *testing.T, numGroups int) (*routeHealthBatchFakeDB, *route.Registry, time.Time) {
	t.Helper()
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	reg := route.NewRegistry(route.Options{Clock: clocktest.New(fixedNow)})
	st := reg.Tenant("tnt_1")
	st.Failed(route.Candidate{
		Member:       0,
		ProviderID:   "mgw_bench_00",
		AccountID:    "mga_bench_00_00",
		BackendModel: "model-00",
		Protocol:     wire.Chat,
	}, modelgateway.ErrorRateLimited, 3*time.Minute)
	st.RecordSpeed(route.Candidate{
		Member:       0,
		ProviderID:   "mgw_bench_01",
		AccountID:    "mga_bench_01_00",
		BackendModel: "model-01",
		Protocol:     wire.Chat,
	}, 190*time.Millisecond, 82, time.Second)
	st.Failed(route.Candidate{
		Member:        0,
		ProviderID:    "mgw_ext_00",
		AccountID:     "",
		BackendModel:  "ext-model",
		Protocol:      wire.Anthropic,
		ProtocolScope: wire.Anthropic,
		Conversion:    "backend",
	}, modelgateway.ErrorUpstreamHTTP, 2*time.Minute)

	db := makeGlobalHealthScaleFixture(t, numGroups)
	db.providers = append(db.providers, sqlc.ListModelRouteProvidersRow{
		ID:           "mgw_ext_00",
		Name:         "Ext Backend",
		PluginKey:    domain.GatewayPluginOpenGent,
		ProviderKind: domain.GatewayKindExternal,
		Conversion:   "backend",
		Status:       domain.GatewayStatusActive,
	})
	db.catalog = append(db.catalog, sqlc.ListModelRouteCatalogEntriesRow{
		ID:           "mce_ext_00",
		ProviderID:   "mgw_ext_00",
		BackendModel: "ext-model",
		Protocols:    []string{"anthropic", "chat"},
	})
	if numGroups >= 3 {
		enabled := true
		db.revisions[1].MembersSnapshot = []byte(`[]`)
		db.revisions[2].StrategySnapshot = mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyPaceDrain})
		db.revisions[2].MembersSnapshot = mustRouteHealthJSON(t, []domain.RouteMember{
			{ID: "m_ext_0", ProviderID: "mgw_ext_00", BackendModel: "ext-model", Protocol: "anthropic", Priority: 0, Weight: 1, Enabled: &enabled},
			{ID: "m_nat_1", ProviderID: "mgw_bench_00", BackendModel: "model-00", Protocol: "chat", Priority: 1, Weight: 1, Enabled: &enabled},
		})
	}
	return db, reg, fixedNow
}

func TestListGlobalHealthBatchParityAcrossGroupCounts(t *testing.T) {
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	cases := []struct {
		n               int
		wantBatchCalls  int64
		wantSingleCalls int64
	}{
		{n: 0, wantBatchCalls: 0, wantSingleCalls: 1},
		{n: 1, wantBatchCalls: 0, wantSingleCalls: 1},
		{n: 5, wantBatchCalls: 1, wantSingleCalls: 0},
		{n: 100, wantBatchCalls: 1, wantSingleCalls: 0},
		{n: 300, wantBatchCalls: 2, wantSingleCalls: 0},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("Groups=%d", tc.n), func(t *testing.T) {
			db, reg, fixedNow := makeRichGlobalHealthFixture(t, tc.n)
			var batchCalls, singleCalls atomic.Int64
			client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case gateway.RouteHealthBatchPath:
						batchCalls.Add(1)
					case gateway.RouteHealthPath:
						singleCalls.Add(1)
					}
					next.ServeHTTP(w, r)
				})
			})
			defer closeSrv()

			st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
			batchSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
			singleSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(&singleOnlyHealthClient{inner: client})

			gotBatch, err := batchSvc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("batch ListGlobalHealth: %v", err)
			}
			if batchCalls.Load() != tc.wantBatchCalls || singleCalls.Load() != tc.wantSingleCalls {
				t.Fatalf("HTTP calls batch=%d single=%d, want batch=%d single=%d",
					batchCalls.Load(), singleCalls.Load(), tc.wantBatchCalls, tc.wantSingleCalls)
			}

			gotSingle, err := singleSvc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("single ListGlobalHealth: %v", err)
			}
			if !reflect.DeepEqual(gotBatch, gotSingle) {
				t.Fatalf("batch vs single parity mismatch for N=%d:\nbatch =%+v\nsingle=%+v", tc.n, gotBatch, gotSingle)
			}
		})
	}
}

func TestListGlobalHealthBatchRollingUpgradeFallback(t *testing.T) {
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	statusCases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "404_not_found", status: http.StatusNotFound, body: "404 page not found"},
		{name: "405_method_not_allowed", status: http.StatusMethodNotAllowed, body: "method not allowed"},
		{name: "501_not_implemented", status: http.StatusNotImplemented, body: "not implemented"},
		{name: "403_old_credential_proxy", status: http.StatusForbidden, body: "instance certificate required"},
	}

	for _, sc := range statusCases {
		for _, n := range []int{5, 300} {
			t.Run(fmt.Sprintf("%s/Groups=%d", sc.name, n), func(t *testing.T) {
				db, reg, fixedNow := makeRichGlobalHealthFixture(t, n)
				var batchCalls, singleCalls atomic.Int64
				client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == gateway.RouteHealthBatchPath {
							batchCalls.Add(1)
							http.Error(w, sc.body, sc.status)
							return
						}
						if r.URL.Path == gateway.RouteHealthPath {
							singleCalls.Add(1)
						}
						next.ServeHTTP(w, r)
					})
				})
				defer closeSrv()

				st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
				svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
				singleSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(&singleOnlyHealthClient{inner: client})

				gotFallback, err := svc.ListGlobalHealth(ctx)
				if err != nil {
					t.Fatalf("fallback ListGlobalHealth: %v", err)
				}
				if batchCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d, want 1 (abort remaining batch chunks after unsupported)", batchCalls.Load())
				}
				if singleCalls.Load() != int64(n) {
					t.Fatalf("singleCalls=%d, want %d", singleCalls.Load(), n)
				}

				gotSingle, err := singleSvc.ListGlobalHealth(ctx)
				if err != nil {
					t.Fatalf("reference single ListGlobalHealth: %v", err)
				}
				if !reflect.DeepEqual(gotFallback, gotSingle) {
					t.Fatalf("fallback vs single parity mismatch for %s N=%d", sc.name, n)
				}
			})
		}
	}

	t.Run("mixed_fleet_chunk1_fallback_only", func(t *testing.T) {
		const n = 300
		db, reg, fixedNow := makeRichGlobalHealthFixture(t, n)
		var batchCalls, singleCalls atomic.Int64
		client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == gateway.RouteHealthBatchPath {
					if batchCalls.Add(1) == 2 {
						http.Error(w, "instance certificate required", http.StatusForbidden)
						return
					}
				}
				if r.URL.Path == gateway.RouteHealthPath {
					singleCalls.Add(1)
				}
				next.ServeHTTP(w, r)
			})
		})
		defer closeSrv()

		st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
		singleSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(&singleOnlyHealthClient{inner: client})

		gotMixed, err := svc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("mixed fleet ListGlobalHealth: %v", err)
		}
		if batchCalls.Load() != 2 {
			t.Fatalf("batchCalls=%d, want 2", batchCalls.Load())
		}
		wantFallbackSingles := int64(n - gateway.MaxRouteHealthBatchGroups)
		if singleCalls.Load() != wantFallbackSingles {
			t.Fatalf("singleCalls=%d, want %d (chunk 0 must not be re-fetched)", singleCalls.Load(), wantFallbackSingles)
		}

		gotSingle, err := singleSvc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("reference single ListGlobalHealth: %v", err)
		}
		if !reflect.DeepEqual(gotMixed, gotSingle) {
			t.Fatal("mixed fleet chunk1 fallback parity mismatch")
		}
	})
}

func TestListGlobalHealthBatchNoFallbackOnAuthOrServerError(t *testing.T) {
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "403_control_plane_denied", status: http.StatusForbidden, body: "control plane certificate required"},
		{name: "503_unavailable", status: http.StatusServiceUnavailable, body: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, reg, fixedNow := makeRichGlobalHealthFixture(t, 10)
			var batchCalls, singleCalls atomic.Int64
			client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == gateway.RouteHealthBatchPath {
						batchCalls.Add(1)
						http.Error(w, tc.body, tc.status)
						return
					}
					if r.URL.Path == gateway.RouteHealthPath {
						singleCalls.Add(1)
					}
					next.ServeHTTP(w, r)
				})
			})
			defer closeSrv()

			st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)

			got, err := svc.ListGlobalHealth(ctx)
			if err != nil {
				t.Fatalf("ListGlobalHealth: %v", err)
			}
			if batchCalls.Load() != 1 || singleCalls.Load() != 0 {
				t.Fatalf("calls batch=%d single=%d, want 1/0 (must not fallback on %s)", batchCalls.Load(), singleCalls.Load(), tc.name)
			}
			if got.GatewayReachable || len(got.Items) != 10 {
				t.Fatalf("unexpected view: reachable=%v items=%d", got.GatewayReachable, len(got.Items))
			}
			for i, it := range got.Items {
				if it.Health == nil || it.Health.GatewayReachable {
					t.Fatalf("item[%d] expected non-nil unreachable health, got %+v", i, it.Health)
				}
			}
		})
	}
}

func TestListGlobalHealthBatchOversizedAndCandidateByteChunking(t *testing.T) {
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	enabled := true

	t.Run("candidate_count_and_oversized_single_group", func(t *testing.T) {
		const (
			acctsPerProvider = 150
			giantMembers     = 14
			largeMembers     = 10
		)
		providers := []sqlc.ListModelRouteProvidersRow{
			{ID: "mgw_big", Name: "Big", PluginKey: domain.GatewayPluginOpenGent, ProviderKind: domain.GatewayKindNative, Status: domain.GatewayStatusActive},
		}
		accounts := make([]sqlc.ListModelRouteAccountsForHealthRow, acctsPerProvider)
		for a := range acctsPerProvider {
			accounts[a] = sqlc.ListModelRouteAccountsForHealthRow{
				ID:            fmt.Sprintf("mga_%03d", a),
				ProviderID:    "mgw_big",
				AccountLabel:  fmt.Sprintf("Acct %03d", a),
				Status:        domain.AccountStatusActive,
				HasCredential: true,
			}
		}
		catalog := make([]sqlc.ListModelRouteCatalogEntriesRow, giantMembers)
		for m := range giantMembers {
			catalog[m] = sqlc.ListModelRouteCatalogEntriesRow{
				ID: fmt.Sprintf("mce_%02d", m), ProviderID: "mgw_big", BackendModel: fmt.Sprintf("model-%02d", m), Protocols: []string{"chat"},
			}
		}
		makeMembers := func(count int) []byte {
			ms := make([]domain.RouteMember, count)
			for i := range count {
				ms[i] = domain.RouteMember{
					ID: fmt.Sprintf("mem_%02d", i), ProviderID: "mgw_big", BackendModel: fmt.Sprintf("model-%02d", i),
					Protocol: "chat", Priority: int32(i), Weight: 1, Enabled: &enabled, //nolint:gosec // small loop counter
				}
			}
			return mustRouteHealthJSON(t, ms)
		}

		stratDrain := mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyDrain})
		stratOrder := mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
		db := &routeHealthBatchFakeDB{
			skipHistory: true,
			groups: []sqlc.ModelRouteGroup{
				{ID: "mrg_giant", TenantID: "tnt_1", Name: "Giant", ModelSlug: "giant", Strategy: domain.RouteStrategyDrain, Status: domain.RouteGroupPublished, PublishedRevisionID: pgtype.Text{String: "mrr_giant", Valid: true}},
				{ID: "mrg_large_1", TenantID: "tnt_1", Name: "Large1", ModelSlug: "l1", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished, PublishedRevisionID: pgtype.Text{String: "mrr_large_1", Valid: true}},
				{ID: "mrg_large_2", TenantID: "tnt_1", Name: "Large2", ModelSlug: "l2", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished, PublishedRevisionID: pgtype.Text{String: "mrr_large_2", Valid: true}},
				{ID: "mrg_large_3", TenantID: "tnt_1", Name: "Large3", ModelSlug: "l3", Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished, PublishedRevisionID: pgtype.Text{String: "mrr_large_3", Valid: true}},
			},
			revisions: []sqlc.ModelRouteRevision{
				{ID: "mrr_giant", TenantID: "tnt_1", RouteGroupID: "mrg_giant", RevisionNo: 1, StrategySnapshot: stratDrain, MembersSnapshot: makeMembers(giantMembers)},
				{ID: "mrr_large_1", TenantID: "tnt_1", RouteGroupID: "mrg_large_1", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: makeMembers(largeMembers)},
				{ID: "mrr_large_2", TenantID: "tnt_1", RouteGroupID: "mrg_large_2", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: makeMembers(largeMembers)},
				{ID: "mrr_large_3", TenantID: "tnt_1", RouteGroupID: "mrg_large_3", RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: makeMembers(largeMembers)},
			},
			providers: providers,
			accounts:  accounts,
			catalog:   catalog,
			plugins: []sqlc.ListTenantModelGatewayPluginStatesRow{
				{PluginKey: domain.GatewayPluginOpenGent, PlatformStatus: domain.GatewayPluginAllowed, TenantDefaultStatus: domain.GatewayPluginEnabled, TenantStatus: pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true}},
			},
		}

		reg := route.NewRegistry(route.Options{Clock: clocktest.New(fixedNow)})
		var batchCalls, singleCalls atomic.Int64
		client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case gateway.RouteHealthBatchPath:
					batchCalls.Add(1)
				case gateway.RouteHealthPath:
					singleCalls.Add(1)
				}
				next.ServeHTTP(w, r)
			})
		})
		defer closeSrv()

		st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
		batchSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
		singleSvc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(&singleOnlyHealthClient{inner: client})

		gotBatch, err := batchSvc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("ListGlobalHealth: %v", err)
		}
		if batchCalls.Load() != 2 || singleCalls.Load() != 2 {
			t.Fatalf("calls batch=%d single=%d, want 2 batch (1500+1500, 1500) and 2 single (giant 2100 split 2000+100)", batchCalls.Load(), singleCalls.Load())
		}
		gotSingle, err := singleSvc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("reference single ListGlobalHealth: %v", err)
		}
		if !reflect.DeepEqual(gotBatch, gotSingle) {
			t.Fatal("oversized + multi-chunk candidate batch parity mismatch")
		}
	})

	t.Run("multibyte_json_byte_bound_stays_below_gateway_limit", func(t *testing.T) {
		longModel := strings.Repeat("模", 256)
		const accts = 100
		const groups = 4
		accounts := make([]sqlc.ListModelRouteAccountsForHealthRow, accts)
		for a := range accts {
			accounts[a] = sqlc.ListModelRouteAccountsForHealthRow{
				ID: fmt.Sprintf("mga_utf8_%03d", a), ProviderID: "mgw_utf8", AccountLabel: "u", Status: domain.AccountStatusActive, HasCredential: true,
			}
		}
		ms := make([]domain.RouteMember, 8)
		for m := range ms {
			ms[m] = domain.RouteMember{ID: fmt.Sprintf("m_%d", m), ProviderID: "mgw_utf8", BackendModel: longModel, Protocol: "chat", Priority: int32(m), Weight: 1, Enabled: &enabled} //nolint:gosec // small loop counter
		}
		memJSON := mustRouteHealthJSON(t, ms)
		stratOrder := mustRouteHealthJSON(t, domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
		db := &routeHealthBatchFakeDB{
			skipHistory: true,
			providers: []sqlc.ListModelRouteProvidersRow{
				{ID: "mgw_utf8", Name: "UTF8", PluginKey: domain.GatewayPluginOpenGent, ProviderKind: domain.GatewayKindNative, Status: domain.GatewayStatusActive},
			},
			accounts: accounts,
			catalog: []sqlc.ListModelRouteCatalogEntriesRow{
				{ID: "mce_utf8", ProviderID: "mgw_utf8", BackendModel: longModel, Protocols: []string{"chat"}},
			},
			plugins: []sqlc.ListTenantModelGatewayPluginStatesRow{
				{PluginKey: domain.GatewayPluginOpenGent, PlatformStatus: domain.GatewayPluginAllowed, TenantDefaultStatus: domain.GatewayPluginEnabled, TenantStatus: pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true}},
			},
		}
		for g := range groups {
			gid := fmt.Sprintf("mrg_utf8_%d", g)
			rid := fmt.Sprintf("mrr_utf8_%d", g)
			db.groups = append(db.groups, sqlc.ModelRouteGroup{
				ID: gid, TenantID: "tnt_1", Name: gid, ModelSlug: gid, Strategy: domain.RouteStrategyOrder, Status: domain.RouteGroupPublished, PublishedRevisionID: pgtype.Text{String: rid, Valid: true},
			})
			db.revisions = append(db.revisions, sqlc.ModelRouteRevision{
				ID: rid, TenantID: "tnt_1", RouteGroupID: gid, RevisionNo: 1, StrategySnapshot: stratOrder, MembersSnapshot: memJSON,
			})
		}

		reg := route.NewRegistry(route.Options{Clock: clocktest.New(fixedNow)})
		var maxSeenBody atomic.Int64
		var batchCalls atomic.Int64
		client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == gateway.RouteHealthBatchPath {
					batchCalls.Add(1)
					if r.ContentLength > maxSeenBody.Load() {
						maxSeenBody.Store(r.ContentLength)
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		defer closeSrv()

		st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
		got, err := svc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("ListGlobalHealth multibyte: %v", err)
		}
		if !got.GatewayReachable || len(got.Items) != groups {
			t.Fatalf("multibyte global health failed: reachable=%v items=%d", got.GatewayReachable, len(got.Items))
		}
		for i, it := range got.Items {
			if it.Health == nil || !it.Health.GatewayReachable {
				t.Fatalf("multibyte item[%d] unreachable: %+v", i, it.Health)
			}
		}
		if batchCalls.Load() < 2 {
			t.Fatalf("batchCalls=%d, want >= 2 due to 1.5 MiB JSON byte bound", batchCalls.Load())
		}
		if maxSeenBody.Load() >= 2<<20 {
			t.Fatalf("batch request body %d reached 2 MiB gateway limit", maxSeenBody.Load())
		}
	})
}

func TestListGlobalHealthBatchContextCancellationNoGoroutineLeak(t *testing.T) {
	for _, mode := range []string{"batch_mid_chunk", "fallback_mid_fanout"} {
		t.Run(mode, func(t *testing.T) {
			n := 300
			if mode == "fallback_mid_fanout" {
				n = 40
			}
			db, reg, fixedNow := makeRichGlobalHealthFixture(t, n)

			ctx, cancel := context.WithCancel(routeHealthAdminCtx("tnt_1", "usr_1"))
			defer cancel()
			srvStop := make(chan struct{})
			stopOnce := sync.OnceFunc(func() { close(srvStop) })

			var batchCalls, singleCalls atomic.Int64
			client, closeSrv := startFixedClockGatewayServer(t, fixedNow, reg, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if mode == "batch_mid_chunk" && r.URL.Path == gateway.RouteHealthBatchPath {
						c := batchCalls.Add(1)
						if c == 1 {
							next.ServeHTTP(w, r)
							return
						}
						cancel()
						select {
						case <-r.Context().Done():
						case <-srvStop:
						}
						return
					}
					if mode == "fallback_mid_fanout" {
						if r.URL.Path == gateway.RouteHealthBatchPath {
							batchCalls.Add(1)
							http.NotFound(w, r)
							return
						}
						if singleCalls.Add(1) == 3 {
							cancel()
						}
						timer := time.NewTimer(30 * time.Millisecond)
						select {
						case <-timer.C:
						case <-r.Context().Done():
							timer.Stop()
							return
						case <-srvStop:
							timer.Stop()
							return
						}
					}
					next.ServeHTTP(w, r)
				})
			})
			defer func() {
				stopOnce()
				closeSrv()
			}()

			baseGoroutines := runtime.NumGoroutine()
			st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}
			svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)

			start := time.Now()
			got, err := svc.ListGlobalHealth(ctx)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("ListGlobalHealth cancelled: %v", err)
			}
			if len(got.Items) != n {
				t.Fatalf("items len=%d, want %d", len(got.Items), n)
			}
			for i, it := range got.Items {
				if it.Health == nil {
					t.Fatalf("item[%d].Health is nil after cancellation", i)
				}
			}
			if mode == "batch_mid_chunk" {
				if batchCalls.Load() != 2 {
					t.Fatalf("batchCalls=%d, want 2 (chunk 1 completed, chunk 2 cancelled mid-flight)", batchCalls.Load())
				}
				if !got.Items[0].Health.GatewayReachable || got.Items[n-1].Health.GatewayReachable {
					t.Fatalf("chunk0/chunk1 reachability mismatch: first=%v last=%v",
						got.Items[0].Health.GatewayReachable, got.Items[n-1].Health.GatewayReachable)
				}
				if elapsed > 2*time.Second {
					t.Fatalf("batch mid-chunk cancellation took too long: %v", elapsed)
				}
			} else {
				if singleCalls.Load() >= int64(n) {
					t.Fatalf("singleCalls=%d, expected early abort below %d", singleCalls.Load(), n)
				}
				if elapsed > 2*time.Second {
					t.Fatalf("fallback cancellation took too long: %v", elapsed)
				}
			}

			stopOnce()
			closeSrv()
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				runtime.GC()
				if runtime.NumGoroutine() <= baseGoroutines+6 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if after := runtime.NumGoroutine(); after > baseGoroutines+6 {
				t.Fatalf("possible goroutine leak: before=%d after=%d", baseGoroutines, after)
			}
		})
	}
}

type malformedBatchHealthClient struct {
	mu      sync.Mutex
	handler func(req gateway.RouteHealthBatchRequest) (gateway.RouteHealthBatchResponse, error)
}

func (m *malformedBatchHealthClient) RouteGroupHealth(_ context.Context, _ gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error) {
	return gateway.RouteHealthResponse{}, fmt.Errorf("unexpected single-group fallback")
}

func (m *malformedBatchHealthClient) ResetRouteGroupCooldown(_ context.Context, _ gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error) {
	return gateway.RouteResetCooldownResponse{}, nil
}

func (m *malformedBatchHealthClient) RouteGroupHealthBatch(_ context.Context, req gateway.RouteHealthBatchRequest) (gateway.RouteHealthBatchResponse, error) {
	m.mu.Lock()
	h := m.handler
	m.mu.Unlock()
	return h(req)
}

func TestListGlobalHealthBatchMalformedResponseSafeDegradation(t *testing.T) {
	ctx := routeHealthAdminCtx("tnt_1", "usr_1")
	db, _, fixedNow := makeRichGlobalHealthFixture(t, 4)
	st := &routeHealthBatchStore{routeHealthBatchBaseStore: routeHealthBatchBaseStore{db: db, skipHistory: true}}

	t.Run("mismatched_item_count", func(t *testing.T) {
		client := &malformedBatchHealthClient{
			handler: func(_ gateway.RouteHealthBatchRequest) (gateway.RouteHealthBatchResponse, error) {
				return gateway.RouteHealthBatchResponse{
					GatewayInstanceID: "gw_bad",
					CheckedAt:         fixedNow,
					Items:             []gateway.RouteHealthBatchItemResponse{{}},
				}, nil
			},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
		got, err := svc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("ListGlobalHealth: %v", err)
		}
		if got.GatewayReachable || len(got.Items) != 4 {
			t.Fatalf("expected unreachable view on item count mismatch, got %+v", got)
		}
	})

	t.Run("mismatched_single_item_candidate_count", func(t *testing.T) {
		client := &malformedBatchHealthClient{
			handler: func(req gateway.RouteHealthBatchRequest) (gateway.RouteHealthBatchResponse, error) {
				respItems := make([]gateway.RouteHealthBatchItemResponse, len(req.Items))
				for i, it := range req.Items {
					if i == 0 {
						respItems[i] = gateway.RouteHealthBatchItemResponse{Candidates: nil}
						continue
					}
					respItems[i] = gateway.RouteHealthBatchItemResponse{
						Candidates: make([]gateway.RouteHealthCandidateResult, len(it.Candidates)),
					}
				}
				return gateway.RouteHealthBatchResponse{
					GatewayInstanceID: "gw_partial",
					CheckedAt:         fixedNow,
					Items:             respItems,
				}, nil
			},
		}
		svc := NewModelRouteGroupService(st, nil, clocktest.New(fixedNow)).WithHealthClient(client)
		got, err := svc.ListGlobalHealth(ctx)
		if err != nil {
			t.Fatalf("ListGlobalHealth: %v", err)
		}
		if got.Items[0].Health.GatewayReachable {
			t.Fatal("item 0 with mismatched candidate len must be unreachable")
		}
		for i := 1; i < len(got.Items); i++ {
			if !got.Items[i].Health.GatewayReachable {
				t.Fatalf("item %d with valid candidate len should remain reachable", i)
			}
		}
	})

	rawBytes, err := json.Marshal(gateway.RouteHealthBatchItem{
		RevisionID: "mrr_est",
		Strategy:   "order",
		Candidates: []gateway.RouteHealthCandidateQuery{{
			SnapshotIndex:     123,
			Priority:          -5,
			Usable:            true,
			ProviderID:        "mgw_1",
			AccountID:         "mga_1",
			BackendModel:      "a<b>c&d\"e\\f\n\x00模",
			Protocol:          "anthropic",
			ExternalConnector: true,
			Conversion:        "backend",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	est := estimateBatchItemJSONBytes(gateway.RouteHealthBatchItem{
		RevisionID: "mrr_est",
		Strategy:   "order",
		Candidates: []gateway.RouteHealthCandidateQuery{{
			SnapshotIndex:     123,
			Priority:          -5,
			Usable:            true,
			ProviderID:        "mgw_1",
			AccountID:         "mga_1",
			BackendModel:      "a<b>c&d\"e\\f\n\x00模",
			Protocol:          "anthropic",
			ExternalConnector: true,
			Conversion:        "backend",
		}},
	})
	if est < len(rawBytes)+1 {
		t.Fatalf("estimateBatchItemJSONBytes=%d must be >= actual json bytes+1 (%d)", est, len(rawBytes)+1)
	}
}
