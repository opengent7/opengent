package gateway

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func BenchmarkResponsesContinuationStream(b *testing.B) {
	var sseBuf bytes.Buffer
	sseBuf.WriteString("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_bench_001\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n")
	for i := range 200 {
		fmt.Fprintf(&sseBuf, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"token_%04d \"}\n\n", i)
	}
	toolsBlob := strings.Repeat(`{"type":"function","name":"tool_fn","description":"A tool description for benchmark payload padding","parameters":{"type":"object","properties":{"a":{"type":"string"}}}},`, 400)
	sseBuf.WriteString(`event: response.completed` + "\n" + `data: {"type":"response.completed","response":{"id":"resp_bench_001","model":"gpt-5.4","status":"completed","tools":[` + strings.TrimSuffix(toolsBlob, ",") + `],"output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":4096,"output_tokens":200,"input_tokens_details":{"cached_tokens":1024}}}}` + "\n\n")
	sseBytes := sseBuf.Bytes()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(sseBytes)
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL)

	conts := &fakeContinuations{bindings: map[string]ContinuationBinding{}, protocol: wire.Responses, base: base}
	mg := &ModelGateway{
		Routes:        &respRoutes{base: base, protocol: wire.Responses},
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Client: upstream.Client(), Clock: clock.Real{}})},
		Registry:      route.NewRegistry(route.Options{}),
		Continuations: conts,
	}
	cp := &CredentialProxy{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelGateway: mg,
		Clock:        clock.Real{},
	}
	reqBody := []byte(`{"model":"gpt-slug","stream":true,"input":"hello"}`)
	caller := ModelCaller{
		Upstream: Upstream{
			TenantID:  "tnt_x",
			ProjectID: "prj_x",
			UserID:    "usr_x",
		},
		InstanceID: "ins_x",
	}

	b.SetBytes(int64(len(sseBytes)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		req := httptest.NewRequest(http.MethodPost, "http://gateway.local/m/responses/v1/responses", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		cp.dispatchModel(rec, req, wire.Responses, "v1/responses", caller, nil, time.Now())
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
	}
}

func TestModelGatewayResponsesContinuationRequiresTerminalResponseID(t *testing.T) {
	created := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_old\",\"status\":\"in_progress\"}}\n\n"
	cases := []struct {
		name      string
		sse       string
		wantCount int
	}{
		{
			name:      "completed_missing_id_does_not_bind_prior_created_id",
			sse:       created + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n",
			wantCount: 0,
		},
		{
			name:      "done_marker_does_not_bind_prior_created_id",
			sse:       created + "data: [DONE]\n\n",
			wantCount: 0,
		},
		{
			name:      "header_only_eof_does_not_bind_prior_created_id",
			sse:       created + "event: response.completed\n",
			wantCount: 0,
		},
		{
			name:      "valid_completed_with_id_binds",
			sse:       created + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_final_ok\",\"status\":\"completed\"}}\n\n",
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.sse)
			}))
			defer upstream.Close()
			base, _ := url.Parse(upstream.URL)

			conts := &fakeContinuations{bindings: map[string]ContinuationBinding{}, protocol: wire.Responses, base: base}
			mg := &ModelGateway{
				Routes:        &respRoutes{base: base, protocol: wire.Responses},
				Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Client: upstream.Client(), Clock: clock.Real{}})},
				Registry:      route.NewRegistry(route.Options{}),
				Continuations: conts,
			}
			cp := &CredentialProxy{
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				ModelGateway: mg,
				Clock:        clock.Real{},
			}
			reqBody := []byte(`{"model":"gpt-slug","stream":true,"input":"hello"}`)
			caller := ModelCaller{
				Upstream:   Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x"},
				InstanceID: "ins_x",
			}
			req := httptest.NewRequest(http.MethodPost, "http://gateway.local/m/responses/v1/responses", bytes.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			cp.dispatchModel(rec, req, wire.Responses, "v1/responses", caller, nil, time.Now())

			if got := len(conts.all()); got != tc.wantCount {
				t.Fatalf("bindings = %d (%+v), want %d", got, conts.all(), tc.wantCount)
			}
		})
	}
}
