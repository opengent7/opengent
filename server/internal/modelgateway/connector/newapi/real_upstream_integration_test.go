//go:build integration

package newapi_test

import (
	"net/url"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRealNewAPIUpstreamInference(t *testing.T) {
	raw := os.Getenv("OPENGENT_NEWAPI_REAL_URL")
	if raw == "" {
		t.Skip("OPENGENT_NEWAPI_REAL_URL is not set (real upstream inference)")
	}
	ps := realupstreamtest.Providers(t)
	key := realupstreamtest.SecretFile(t, "OPENGENT_NEWAPI_REAL_KEY_FILE")
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	logs := &realupstreamtest.Logs{}
	conn := newapi.New(connector.Options{Logger: logs.Logger()})
	claude := realupstreamtest.Family{Name: "anthropic", Model: realupstreamtest.Of(t, ps, "anthropic").Models[0], Member: wire.Anthropic, Key: key}
	gpt := realupstreamtest.Family{Name: "openai", Model: realupstreamtest.Of(t, ps, "openai").Models[0], Member: wire.Chat, Key: key}
	realupstreamtest.Run(t, realupstreamtest.Matrix{
		Backend: "new-api", Plugin: conn, BaseURL: base, Logs: logs,
		Families: []realupstreamtest.Family{claude, gpt},
		Known: map[string]string{
			"openai/client=anthropic/stream=true/conversion=backend": "New API rc.44 drops message_stop when the usage chunk has non-empty choices",
		},
		Errors: []realupstreamtest.ErrorCase{
			{Name: "no-channel-model", Family: gpt, Model: "og-real-not-configured", Want: []modelgateway.ErrorClass{modelgateway.ErrorUpstreamHTTP}},
			{Name: "unknown-upstream-model", Family: gpt, Model: "og-no-such-upstream-model", Want: []modelgateway.ErrorClass{modelgateway.ErrorBadRequest, modelgateway.ErrorAuth}},
		},
	})
}
