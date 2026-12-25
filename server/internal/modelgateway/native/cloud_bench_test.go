package native

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func BenchmarkCloudRequestAdapt(b *testing.B) {
	base512 := buildBenchCodingPayload(512<<10, `"metadata":{"user_id":"usr_123"}`)
	geminiNoOp := stripVertexGeminiFields(buildBenchCodingPayload(512<<10, ""))

	b.Run("StripVertexGeminiFields_Strip_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := stripVertexGeminiFields(base512)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("StripVertexGeminiFields_NoOp_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(geminiNoOp)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := stripVertexGeminiFields(geminiNoOp)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	betaHdr := http.Header{"Anthropic-Beta": {"prompt-caching-2024-07-31, extended-thinking-2025-01-24"}}
	b.Run("TransformAnthropicToBedrock_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, err := transformAnthropicToBedrock(base512, betaHdr)
			if err != nil || len(out) == 0 {
				b.Fatalf("err=%v len=%d", err, len(out))
			}
		}
	})

	b.Run("StripMantleAnthropicFields_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := stripMantleAnthropicFields(base512)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("RewriteMantleChatMaxTokens_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := rewriteMantleChatMaxTokens(base512)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("ExtractJSONStringField_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := extractJSONStringField(base512, "model"); got != "claude-sonnet-4-5" {
				b.Fatalf("got %q", got)
			}
		}
	})

	okResp := []byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	p := New(Options{
		Client: &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(okResp)),
				}, nil
			}),
		},
		Clock: clock.Real{},
	})
	baseURL, _ := url.Parse("https://us-east5-aiplatform.googleapis.com")
	up := modelgateway.Upstream{
		TenantID:         "tnt_1",
		BaseURL:          baseURL,
		Protocol:         wire.Anthropic,
		Model:            "claude-sonnet-4-5@20250929",
		UpstreamProvider: domain.UpstreamVertex,
		CloudConfig: domain.UpstreamCloudConfig{
			GCPProjectID: "demo-proj",
			GCPLocation:  "us-east5",
			GCPPublisher: domain.GCPPublisherAnthropic,
			GCPAuthMode:  domain.GCPAuthModeAPIKey,
		},
		Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "ya29.bench"},
	}
	b.Run("SendVertexAnthropic_512KB", func(b *testing.B) {
		ctx := context.Background()
		b.SetBytes(int64(len(base512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := p.sendVertex(ctx, http.MethodPost, up, "v1/messages", "", nil, nil, base512, true)
			if err != nil {
				b.Fatalf("sendVertex: %v", err)
			}
			_ = res.Body.Close()
		}
	})
}
