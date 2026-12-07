//go:build integration

package sub2api_test

import (
	"net/url"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 真实上游手动验收（默认跳过）：设 OPENGENT_REAL_UPSTREAM_PROVIDERS、OPENGENT_SUB2API_REAL_URL 及 CLAUDE/OPENAI KEY_FILE。
// openai 分组须开启 allow_messages_dispatch，否则 conversion=backend 下 /v1/messages 返回 403 permission_error。
func TestRealSub2APIUpstreamInference(t *testing.T) {
	raw := os.Getenv("OPENGENT_SUB2API_REAL_URL")
	if raw == "" {
		t.Skip("OPENGENT_SUB2API_REAL_URL is not set (real upstream inference)")
	}
	ps := realupstreamtest.Providers(t)
	claudeKey := realupstreamtest.SecretFile(t, "OPENGENT_SUB2API_REAL_CLAUDE_KEY_FILE")
	openaiKey := realupstreamtest.SecretFile(t, "OPENGENT_SUB2API_REAL_OPENAI_KEY_FILE")
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	logs := &realupstreamtest.Logs{}
	conn := sub2api.New(connector.Options{Logger: logs.Logger()})
	claude := realupstreamtest.Family{Name: "anthropic", Model: realupstreamtest.Of(t, ps, "anthropic").Models[0], Member: wire.Anthropic, Key: claudeKey}
	gpt := realupstreamtest.Family{Name: "openai", Model: realupstreamtest.Of(t, ps, "openai").Models[0], Member: wire.Responses, Key: openaiKey}
	upstreamRejects := []modelgateway.ErrorClass{modelgateway.ErrorBadRequest, modelgateway.ErrorUpstreamHTTP}
	realupstreamtest.Run(t, realupstreamtest.Matrix{
		Backend: "sub2api", Plugin: conn, BaseURL: base, Logs: logs,
		Families: []realupstreamtest.Family{claude, gpt},
		Errors: []realupstreamtest.ErrorCase{
			{Name: "unknown-upstream-model", Family: claude, Model: "og-no-such-upstream-model", Want: upstreamRejects},
			{Name: "unknown-upstream-model", Family: gpt, Model: "og-no-such-upstream-model", Want: upstreamRejects},
		},
	})
}
