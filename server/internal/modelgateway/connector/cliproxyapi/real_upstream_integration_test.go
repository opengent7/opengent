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

// TestRealCLIProxyAPIUpstreamInference 是 CLIProxyAPI v8.0.36 的真实上游推理验收（默认跳过，plan §10“三个外部插件兼容性”）：
// CLIProxyAPI 的上游是真实模型供应商，connector 按“模型家族 × 客户端协议 × 流式 × 协议转换位置”调用，见 realupstreamtest。
//
// 运营方准备（Key 只在 0600 文件中，不出现在命令行）：配置与 testdata/smoke-config.yaml 相同（commercial-mode、关闭请求与文件
// 日志、内层不重试、management 关闭），另把 access.api-keys 换成新的推理 Key（同时写入 OPENGENT_CLIPROXYAPI_REAL_KEY_FILE），
// 并登记两个真实上游：
//
//	api-keys:
//	  claude:                     # Anthropic 供应商
//	    - name: real-claude
//	      base-url: <anthropic base_url>
//	      keys: [{api-key: <anthropic key>}]
//	      models: [{name: <anthropic model>, alias: og-real-claude}]
//	  openai-compatibility:       # OpenAI 兼容供应商
//	    - name: real-openai
//	      base-url: <openai base_url，含 /v1>
//	      keys: [{api-key: <openai key>}]
//	      models: [{name: <openai model>, alias: og-real-gpt}, {name: og-no-such-upstream-model, alias: og-real-bogus}]
//
//	docker run -d --name og-cpa-real -p 18317:8317 -v <config>:/CLIProxyAPI/config.yaml:ro \
//	  eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea627f675e4e3714f48d3b1dd22643e45464dcc1c3c7c5688f51bc6b49fb
//	OPENGENT_REAL_UPSTREAM_PROVIDERS=<providers.json> OPENGENT_CLIPROXYAPI_REAL_URL=http://<host>:18317 \
//	  OPENGENT_CLIPROXYAPI_REAL_KEY_FILE=<key file> go test -tags=integration -run RealCLIProxyAPIUpstream -v ./internal/modelgateway/connector/cliproxyapi/
//
// 成员协议：og-real-claude 为 Messages，og-real-gpt 为 Chat。错误：后端没有的模型与上游不存在的模型都必须在首字节之前失败。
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
