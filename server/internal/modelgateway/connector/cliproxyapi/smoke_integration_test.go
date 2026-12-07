//go:build integration

package cliproxyapi_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 真实 CLIProxyAPI v8.0.36 冒烟（默认跳过）：设 OPENGENT_CLIPROXYAPI_SMOKE_URL（假上游经 host.docker.internal:18431，可用
// OPENGENT_CLIPROXYAPI_SMOKE_UPSTREAM 覆盖），运行 go test -tags=integration -run RealCLIProxyAPI。
func TestRealCLIProxyAPISmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_CLIPROXYAPI_SMOKE_URL is not set (real CLIProxyAPI smoke)")
	}
	listen := os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_UPSTREAM")
	if listen == "" {
		listen = "0.0.0.0:18431"
	}
	const (
		smokeKey    = "sk-cpa-SMOKE-FAKE-INFERENCE"
		upstreamKey = "sk-upstream-SMOKE-FAKE"
	)
	upstream := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude", "upstream-gpt"}, Addr: listen,
	})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	conn := cliproxyapi.New(connector.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: smokeKey}}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: "sk-cpa-WRONG"}}); modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	cases := []struct {
		proto wire.Protocol
		model string
	}{
		{wire.Anthropic, "smoke-claude"}, {wire.Chat, "smoke-gpt"}, {wire.Responses, "smoke-gpt"},
	}
	for _, tc := range cases {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s stream=%v", tc.proto, stream), func(t *testing.T) {
				upstream.Reset()
				b := conntest.RequestBody(tc.proto, stream)
				meta, _ := meter.ReadRequestMeta(b)
				w := httptest.NewRecorder()
				res, err := conn.Call(ctx, modelgateway.CallRequest{
					Upstream: modelgateway.Upstream{BaseURL: base, Protocol: tc.proto, Model: tc.model, Credential: modelgateway.Credential{Value: smokeKey}},
					Protocol: tc.proto, Path: conntest.ProtocolPath(tc.proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
				}, w)
				if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
					t.Fatalf("call: %+v %v\n%s", res, err, w.Body.String())
				}
				t.Logf("usage %+v complete=%v", res.Usage, res.Complete)
				reqs := upstream.Requests()
				if len(reqs) == 0 {
					t.Fatal("CLIProxyAPI did not call its upstream")
				}
				for _, r := range reqs {
					if strings.Contains(r.Authorization+r.XAPIKey, smokeKey) || !strings.Contains(r.Authorization+r.XAPIKey, upstreamKey) {
						t.Fatalf("upstream saw %+v", r)
					}
					t.Logf("CLIProxyAPI → upstream %s %s model=%s stream=%v", r.Method, r.Path, r.Model, r.Stream)
				}
			})
		}
	}
	upstream.Fail("*", cliproxyapitest.RateLimited("7"))
	b := conntest.RequestBody(wire.Anthropic, true)
	meta, _ := meter.ReadRequestMeta(b)
	w := httptest.NewRecorder()
	res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: smokeKey}},
		Protocol: wire.Anthropic, Path: "v1/messages", Body: b, Meta: meta,
	}, w)
	if c := modelgateway.Classify(err); res.Wrote || !c.Retryable() {
		t.Fatalf("upstream 429 through CLIProxyAPI: class %s wrote %v %v", c, res.Wrote, err)
	}
	t.Logf("upstream 429 through CLIProxyAPI → %v", err)
	if strings.Contains(err.Error(), "SECRET_") {
		t.Fatalf("error leaks: %v", err)
	}
}
