//go:build integration

package cliproxyapi_test

import (
	"net/url"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 真实上游手动验收（默认跳过）：需设 OPENGENT_REAL_UPSTREAM_PROVIDERS、OPENGENT_CLIPROXYAPI_REAL_URL 与
// OPENGENT_CLIPROXYAPI_REAL_KEY_FILE（0600），运行 go test -tags=integration -run RealCLIProxyAPIUpstream。
func TestRealCLIProxyAPIUpstreamInference(t *testing.T) {
	raw := os.Getenv("OPENGENT_CLIPROXYAPI_REAL_URL")
	if raw == "" {
		t.Skip("OPENGENT_CLIPROXYAPI_REAL_URL is not set (real upstream inference)")
	}
	realupstreamtest.Providers(t)
	key := realupstreamtest.SecretFile(t, "OPENGENT_CLIPROXYAPI_REAL_KEY_FILE")
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	logs := &realupstreamtest.Logs{}
	conn := cliproxyapi.New(connector.Options{Logger: logs.Logger()})
	claude := realupstreamtest.Family{Name: "anthropic", Model: "og-real-claude", Member: wire.Anthropic, Key: key}
	gpt := realupstreamtest.Family{Name: "openai", Model: "og-real-gpt", Member: wire.Chat, Key: key}
	realupstreamtest.Run(t, realupstreamtest.Matrix{
		Backend: "cliproxyapi", Plugin: conn, BaseURL: base, Logs: logs,
		Families: []realupstreamtest.Family{claude, gpt},
		Errors: []realupstreamtest.ErrorCase{
			{Name: "unknown-backend-model", Family: gpt, Model: "og-real-not-configured", Want: []modelgateway.ErrorClass{modelgateway.ErrorBadRequest}},
			{Name: "unknown-upstream-model", Family: gpt, Model: "og-real-bogus", Want: []modelgateway.ErrorClass{modelgateway.ErrorBadRequest}},
		},
	})
}
