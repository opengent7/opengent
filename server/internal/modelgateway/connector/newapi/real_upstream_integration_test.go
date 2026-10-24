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

// TestRealNewAPIUpstreamInference 是 New API v1.0.0-rc.44 的真实上游推理验收（默认跳过，plan §10“三个外部插件兼容性”）：
// New API 的渠道是真实模型供应商，connector 按“模型家族 × 客户端协议 × 流式 × 协议转换位置”调用，见 realupstreamtest。
//
// 运营方准备（全新数据卷，`--log-dir=`，DEBUG / ERROR_LOG_ENABLED 保持默认关闭；渠道 Key 只经控制台接口的请求体写入）：
// root 初始化为自用模式；Anthropic 渠道（type 14，模型为 Anthropic 供应商的模型）与 OpenAI 渠道（type 1，地址不带 /v1，
// 模型为 OpenAI 供应商的模型与上游不存在的 og-no-such-upstream-model），分组 default；一个不限额度的推理令牌（`sk-` + Key）
// 写入 0600 文件。
//
//	OPENGENT_REAL_UPSTREAM_PROVIDERS=<providers.json> OPENGENT_NEWAPI_REAL_URL=http://<host>:13000 \
//	  OPENGENT_NEWAPI_REAL_KEY_FILE=<token file> go test -tags=integration -run RealNewAPIUpstream -v ./internal/modelgateway/connector/newapi/
//
// 已知的后端缺陷（KNOWN）：OpenAI 渠道上 Messages 客户端的流式回复由 New API 转换（conversion=backend）时，上游在
// finish_reason 之后用 choices 不为空、没有 finish_reason 的分块报告用量（OpenAI 自己发 choices: []），New API 的
// OpenAI → Claude 流转换（relaykit/relayconvert/internal/oai_chat 与 relay/channel/openai.HandleFinalResponse）就不再写
// content_block_stop / message_delta / message_stop；OpenGent 按流完整性记为 upstream_stream（用量 partial）。
//
// 成员协议：Anthropic 家族为 Messages，OpenAI 家族为 Chat。错误：没有渠道的模型 503 → upstream_http（可切换），上游不存在的
// 模型（渠道上游 4xx 透传）→ bad_request 或 auth。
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
