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

// TestRealSub2APIUpstreamInference 是 Sub2API 0.2.16 的真实上游推理验收（默认跳过，plan §10“三个外部插件兼容性”）：
// Sub2API 的账户是真实模型供应商，connector 按“模型家族 × 客户端协议 × 流式 × 协议转换位置”调用，见 realupstreamtest。
//
// 运营方准备（部署条件同 Compose 的 sub2api profile：GATEWAY_LOG_UPSTREAM_ERROR_BODY=false、OPS_ENABLED=false、
// LOG_OUTPUT_TO_FILE=false、GATEWAY_MAX_ACCOUNT_SWITCHES=1；账户 Key 只经管理接口的请求体写入）：完成合规确认、给管理员加测试
// 余额；anthropic 平台分组 + apikey 账户（Anthropic 供应商）与 openai 平台分组 + apikey 账户（OpenAI 兼容供应商，地址不带
// /v1，分组打开 allow_messages_dispatch），各自一个推理 Key 写入 0600 文件。openai 平台分组默认不允许 /v1/messages：
// conversion=backend 时 Messages 客户端得到 403 permission_error，connector 只读错误类型，按凭据被拒（auth）处理，
// 该成员冷却 30 分钟（arch-model-gateway.md 的部署条件）。
//
//	OPENGENT_REAL_UPSTREAM_PROVIDERS=<providers.json> OPENGENT_SUB2API_REAL_URL=http://<host>:18080 \
//	  OPENGENT_SUB2API_REAL_CLAUDE_KEY_FILE=<anthropic group key> OPENGENT_SUB2API_REAL_OPENAI_KEY_FILE=<openai group key> \
//	  go test -tags=integration -run RealSub2APIUpstream -v ./internal/modelgateway/connector/sub2api/
//
// 成员协议：Anthropic 家族为 Messages，OpenAI 家族为 Responses（Sub2API 的 openai 平台以 Responses 调用上游）。错误：上游
// 不存在的模型在首字节之前失败。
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
