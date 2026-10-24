package gateway

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

// syncBuffer is a log sink safe for the handlers' goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestEndpointBucket(t *testing.T) {
	for path, want := range map[string]string{
		"v1/files":                             "v1/files",
		"v1/files/file_1":                      "v1/files",
		"v1/messages/batches/msgbatch_1":       "v1/messages",
		"v1/responses/resp_1/cancel":           "v1/responses",
		"v1beta/models":                        "v1beta/models",
		"v1":                                   "other",
		"":                                     "other",
		"v2/files":                             "other",
		"v1/SECRET_resource":                   "other",
		"file_1/v1":                            "other",
		"v1//messages":                         "other",
		"v1/fine_tuning/jobs/ftjob-SECRET_ID_": "v1/fine_tuning",
	} {
		if got := endpointBucket(path); got != want {
			t.Errorf("endpointBucket(%q) = %q, want %q", path, got, want)
		}
	}
	for m, want := range map[string]string{"GET": "GET", "DELETE": "DELETE", "PROPFIND": "other", "get": "other", "": "other"} {
		if got := methodLabel(m); got != want {
			t.Errorf("methodLabel(%q) = %q, want %q", m, got, want)
		}
	}
}

// TestModelGatewayEndpointBlockedObservability: a refused endpoint on either entry is counted with bounded labels and
// logged at most once a minute per kind (the next line says how many were left out); the log carries no ID from the
// path, header, body or key.
func TestModelGatewayEndpointBlockedObservability(t *testing.T) {
	e, _, _, _ := newModelGatewayEnv(t, wire.Anthropic, nil)
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewModelGatewayMetrics(clk)
	reg := prometheus.NewRegistry()
	if err := m.Register(reg); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	e.proxy.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.proxy.ModelGateway.Metrics = m
	keys := &fakeKeys{touched: make(chan string, 64)}
	entry := &ModelKeyEntry{Proxy: e.proxy, Keys: keys}

	send := func(method, path string) {
		t.Helper()
		req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(mgPrompt))
		req.Header.Set("X-Api-Key", "og-ph-SECRET_PLACEHOLDER")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
		}
	}
	for range 3 {
		send(http.MethodGet, "/m/chat/v1/files/file_SECRET_ID")
	}
	send(http.MethodPost, "/m/anthropic/v1/messages/batches")
	send(http.MethodPost, "/m/responses/SECRET_SEGMENT/x")
	// the virtual key entry, refused before the key is looked at
	req := httptest.NewRequest(http.MethodDelete, "/m/responses/v1/responses/resp_SECRET_ID", strings.NewReader(mgPrompt))
	req.Header.Set("Authorization", "Bearer "+testVirtualKey)
	rec := httptest.NewRecorder()
	entry.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || len(keys.tokens) != 0 {
		t.Fatalf("virtual key entry: %d, keys looked up %d", rec.Code, len(keys.tokens))
	}

	for _, c := range []struct {
		labels []string
		want   float64
	}{
		{[]string{"chat", "GET", "v1/files", entryInstance}, 3},
		{[]string{"anthropic", "POST", "v1/messages", entryInstance}, 1},
		{[]string{"responses", "POST", "other", entryInstance}, 1},
		{[]string{"responses", "DELETE", "v1/responses", entryVirtualKey}, 1},
	} {
		if got := testutil.ToFloat64(m.blocked.WithLabelValues(c.labels...)); got != c.want {
			t.Errorf("blocked%v = %v, want %v", c.labels, got, c.want)
		}
	}
	if n := testutil.CollectAndCount(reg, "opengent_model_gateway_endpoint_blocked_total"); n != 4 {
		t.Errorf("series: %d", n)
	}

	out := logs.String()
	if n := strings.Count(out, "refused an endpoint outside the allowlist"); n != 4 {
		t.Fatalf("log lines: %d\n%s", n, out)
	}
	if strings.Contains(out, "SECRET") {
		t.Fatalf("log carries request content:\n%s", out)
	}
	if !strings.Contains(out, `"path_bucket":"v1/files"`) || !strings.Contains(out, `"entry":"virtual_key"`) {
		t.Fatalf("log lacks the bucket or entry:\n%s", out)
	}
	// a minute later the next one is logged with the count left out
	clk.Advance(time.Minute)
	send(http.MethodGet, "/m/chat/v1/files/file_SECRET_ID")
	out = logs.String()
	if strings.Count(out, "refused an endpoint outside the allowlist") != 5 || !strings.Contains(out, `"suppressed":2`) {
		t.Fatalf("throttled log after a minute:\n%s", out)
	}
}
