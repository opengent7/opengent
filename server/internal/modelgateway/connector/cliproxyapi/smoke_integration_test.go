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
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealCLIProxyAPISmoke 是对真实 CLIProxyAPI 进程的冒烟（默认跳过）：connector 经 CLIProxyAPI v8.0.36 的推理 API 调用三种协议，
// CLIProxyAPI 的上游是本测试进程里的假服务（cliproxyapitest，只有假 Key）。启动方式：
//
//	docker run -d --name og-cpa-smoke -p 18317:8317 \
//	  -v $PWD/internal/modelgateway/connector/cliproxyapi/testdata/smoke-config.yaml:/CLIProxyAPI/config.yaml:ro \
//	  eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea627f675e4e3714f48d3b1dd22643e45464dcc1c3c7c5688f51bc6b49fb
//	OPENGENT_CLIPROXYAPI_SMOKE_URL=http://127.0.0.1:18317 go test -tags=integration -run RealCLIProxyAPI ./internal/modelgateway/connector/cliproxyapi/
//
// 容器经 host.docker.internal:18431 访问假上游（OPENGENT_CLIPROXYAPI_SMOKE_UPSTREAM 可改监听地址）。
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
				b := body(tc.proto, stream)
				meta, _ := meter.ReadRequestMeta(b)
				w := httptest.NewRecorder()
				res, err := conn.Call(ctx, modelgateway.CallRequest{
					Upstream: modelgateway.Upstream{BaseURL: base, Protocol: tc.proto, Model: tc.model, Credential: modelgateway.Credential{Value: smokeKey}},
					Protocol: tc.proto, Path: path(tc.proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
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
					// CLIProxyAPI uses its own upstream key; OpenGent's inference key stays between OpenGent and CLIProxyAPI
					if strings.Contains(r.Authorization+r.XAPIKey, smokeKey) || !strings.Contains(r.Authorization+r.XAPIKey, upstreamKey) {
						t.Fatalf("upstream saw %+v", r)
					}
					t.Logf("CLIProxyAPI → upstream %s %s model=%s stream=%v", r.Method, r.Path, r.Model, r.Stream)
				}
			})
		}
	}
	// the backend's upstream rate-limits: CLIProxyAPI's error maps to rate_limited (or upstream_http) before the first byte
	upstream.Fail("*", cliproxyapitest.RateLimited("7"))
	b := body(wire.Anthropic, true)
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
