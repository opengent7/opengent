package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

func BenchmarkPerf10WHOgctlLoadOpsCatalog(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		cat, err := buildOpsCatalog()
		if err != nil {
			b.Fatal(err)
		}
		if len(cat.platform) == 0 || len(cat.tenant) == 0 {
			b.Fatalf("empty catalog: platform=%d tenant=%d", len(cat.platform), len(cat.tenant))
		}
	}
}

func BenchmarkPerf10WHOgctlRunDescribe(b *testing.B) {
	for _, tc := range []struct {
		name string
		opID string
	}{
		{name: "WithBody_createTenant", opID: "createTenant"},
		{name: "NoBody_getPlatformOverview", opID: "getPlatformOverview"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				resetOpenAPISpecCache()
				cat, err := buildOpsCatalog()
				if err != nil {
					b.Fatal(err)
				}
				if err := runDescribe(cat, planePlatform, []string{tc.opID}, io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func newLatencyMockServer(tb testing.TB, rtt time.Duration) *httptest.Server {
	tb.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rtt > 0 {
			timer := time.NewTimer(rtt)
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/healthz":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/api/v1/platform/overview":
			_, _ = io.WriteString(w, `{"tenants":{"total":12}}`)
		case "/api/v1/signup-requests":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/platform/relay-cert-renewals":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/platform/image-builds":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/runtime-rollouts":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/runtimes":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/platform/multi-cloud-rollout":
			_, _ = io.WriteString(w, `{"rollout":"enabled"}`)
		case "/api/v1/tenants":
			_, _ = io.WriteString(w, `{"items":[],"total":0}`)
		case "/api/v1/tenants/acme":
			_, _ = io.WriteString(w, `{"id":"tnt_1","slug":"acme","status":"active"}`)
		case "/api/v1/system-status":
			_, _ = io.WriteString(w, `{"healthy":true}`)
		case "/api/v1/instance-stats":
			_, _ = io.WriteString(w, `{"running":4}`)
		case "/api/v1/quotas":
			_, _ = io.WriteString(w, `{"max_instances":100}`)
		case "/api/v1/egress-rule-requests":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/api/v1/operations":
			_, _ = io.WriteString(w, `{"items":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"not found"}}`)
		}
	}))
	tb.Cleanup(srv.Close)
	return srv
}

func BenchmarkPerf10WHOgctlPlatformHealth(b *testing.B) {
	srv := newLatencyMockServer(b, 50*time.Millisecond)
	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "ogt_plat_bench_token_1234",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := runPlaneCommandIO(c, env, planePlatform, []string{"health", "--compact"}, strings.NewReader(""), io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPerf10WHOgctlTenantSummary(b *testing.B) {
	srv := newLatencyMockServer(b, 50*time.Millisecond)
	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:     srv.URL,
		TenantToken: "ogsa_tnt_bench_token_1234",
		Tenant:      "acme",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := runPlaneCommandIO(c, env, planeTenant, []string{"summary", "--compact"}, strings.NewReader(""), io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
