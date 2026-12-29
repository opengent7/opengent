package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func buildEventStreamFrame(t *testing.T, msgType, eventType string, payload []byte) []byte {
	t.Helper()
	var hdr bytes.Buffer
	writeStrHdr := func(name, val string) {
		hdr.WriteByte(byte(len(name))) //nolint:gosec // test fixture frame header length < 255
		hdr.WriteString(name)
		hdr.WriteByte(7)
		_ = binary.Write(&hdr, binary.BigEndian, uint16(len(val))) //nolint:gosec // test fixture value length < 65535
		hdr.WriteString(val)
	}
	writeStrHdr(":message-type", msgType)
	if eventType != "" {
		writeStrHdr(":event-type", eventType)
	}
	hdrBytes := hdr.Bytes()
	totalLen := uint32(12 + len(hdrBytes) + len(payload) + 4) //nolint:gosec // test fixture frame size
	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, totalLen)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(hdrBytes))) //nolint:gosec // test fixture header size
	preludeCRC := crc32.ChecksumIEEE(out.Bytes()[:8])
	_ = binary.Write(&out, binary.BigEndian, preludeCRC)
	out.Write(hdrBytes)
	out.Write(payload)
	msgCRC := crc32.ChecksumIEEE(out.Bytes())
	_ = binary.Write(&out, binary.BigEndian, msgCRC)
	return out.Bytes()
}

func TestAzureOpenAICloudRoutingAndAPIKey(t *testing.T) {
	var gotPath, gotQuery, gotAPIKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAPIKey = r.Header.Get("api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	rec := httptest.NewRecorder()
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Chat,
			Model:            "gpt-5-prod",
			UpstreamProvider: domain.UpstreamAzure,
			CloudConfig: domain.UpstreamCloudConfig{
				AzureAPIVersion: "2025-04-01-preview",
				AzureDeployment: "my-gpt5-deploy",
			},
			Credential: modelgateway.Credential{Value: "az-secret-key"},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Azure call failed: %v", err)
	}
	if res.StatusCode != http.StatusOK || !res.Wrote {
		t.Fatalf("unexpected result: %+v", res)
	}
	if gotPath != "/openai/deployments/my-gpt5-deploy/chat/completions" {
		t.Fatalf("unexpected azure path: %q", gotPath)
	}
	if gotQuery != "api-version=2025-04-01-preview" {
		t.Fatalf("unexpected azure query: %q", gotQuery)
	}
	if gotAPIKey != "az-secret-key" {
		t.Fatalf("expected api-key header, got %q", gotAPIKey)
	}
}

func TestBedrockSigV4AndEventStreamSSE(t *testing.T) {
	var gotAuth, gotAmzDate, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAmzDate = r.Header.Get("X-Amz-Date")
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)

		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		ev1, _ := json.Marshal(map[string]string{
			"bytes": base64.StdEncoding.EncodeToString([]byte(`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`)),
		})
		ev2, _ := json.Marshal(map[string]string{
			"bytes": base64.StdEncoding.EncodeToString([]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`)),
		})
		ev3, _ := json.Marshal(map[string]string{
			"bytes": base64.StdEncoding.EncodeToString([]byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)),
		})
		ev4, _ := json.Marshal(map[string]string{
			"bytes": base64.StdEncoding.EncodeToString([]byte(`{"type":"message_stop"}`)),
		})
		_, _ = w.Write(buildEventStreamFrame(t, "event", "chunk", ev1))
		_, _ = w.Write(buildEventStreamFrame(t, "event", "chunk", ev2))
		_, _ = w.Write(buildEventStreamFrame(t, "event", "chunk", ev3))
		_, _ = w.Write(buildEventStreamFrame(t, "event", "chunk", ev4))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	rec := httptest.NewRecorder()
	credJSON := `{"access_key_id":"AKIAIOSFODNN7EXAMPLE","secret_access_key":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}`
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages",
		Meta:     meter.RequestMeta{Stream: true},
		Body:     []byte(`{"model":"claude-sonnet","stream":true,"max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Anthropic,
			Model:            "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
			UpstreamProvider: domain.UpstreamBedrock,
			CloudConfig: domain.UpstreamCloudConfig{
				AWSRegion:   "us-east-1",
				AWSAuthMode: domain.AWSAuthModeSigV4,
			},
			Credential: modelgateway.Credential{Value: credJSON},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Bedrock streaming call failed: %v", err)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/") || gotAmzDate == "" {
		t.Fatalf("expected SigV4 auth header, got auth=%q date=%q", gotAuth, gotAmzDate)
	}
	if !strings.Contains(gotPath, "/model/us.anthropic.claude-sonnet-4-5-20250929-v1:0/invoke-with-response-stream") {
		t.Fatalf("unexpected bedrock path: %q", gotPath)
	}
	if gotBody["anthropic_version"] != bedrockAnthropicVersion {
		t.Fatalf("expected bedrock anthropic_version, got %v", gotBody["anthropic_version"])
	}
	if _, hasModel := gotBody["model"]; hasModel {
		t.Fatalf("bedrock body must strip model")
	}
	if _, hasStream := gotBody["stream"]; hasStream {
		t.Fatalf("bedrock body must strip stream")
	}
	if !strings.Contains(rec.Body.String(), "event: content_block_delta") || !strings.Contains(rec.Body.String(), `"hello"`) {
		t.Fatalf("expected Anthropic SSE output, got: %s", rec.Body.String())
	}
	if res.Usage.Input != 10 || res.Usage.Output != 3 {
		t.Fatalf("expected sniffed usage 10/3, got %+v", res.Usage)
	}
}

func TestVertexAIServiceAccountJWTAndCache(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))

	var tokenCalls int
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			tokenCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ya29.test-vertex-token","expires_in":3600}`))
			return
		}
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_v1","type":"message","role":"assistant","content":[{"type":"text","text":"vertex ok"}],"usage":{"input_tokens":8,"output_tokens":4}}`))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	testClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "oauth2.googleapis.com" {
				clone := req.Clone(req.Context())
				clone.URL.Scheme = base.Scheme
				clone.URL.Host = base.Host
				return srv.Client().Transport.RoundTrip(clone)
			}
			return srv.Client().Transport.RoundTrip(req)
		}),
	}
	saJSON, _ := json.Marshal(gcpServiceAccount{ //nolint:gosec // synthetic test fixture key
		ClientEmail:  "gw@demo-proj.iam.gserviceaccount.com",
		PrivateKey:   pemStr,
		PrivateKeyID: "kid-1234",
		TokenURI:     vertexDefaultTokenURI,
	})
	p := New(Options{Client: testClient, Clock: clock.Real{}})

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		_, err := p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Anthropic,
			Method:   http.MethodPost,
			Path:     "v1/messages",
			Body:     []byte(`{"model":"claude-sonnet-4-5@20250929","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`),
			Upstream: modelgateway.Upstream{
				TenantID:         "ten_a",
				BaseURL:          base,
				Protocol:         wire.Anthropic,
				Model:            "claude-sonnet-4-5@20250929",
				UpstreamProvider: domain.UpstreamVertex,
				CloudConfig: domain.UpstreamCloudConfig{
					GCPProjectID: "demo-proj",
					GCPLocation:  "us-east5",
					GCPPublisher: domain.GCPPublisherAnthropic,
				},
				Credential: modelgateway.Credential{Value: string(saJSON)},
			},
		}, rec)
		if err != nil {
			t.Fatalf("Vertex call %d failed: %v", i, err)
		}
	}
	if tokenCalls != 1 {
		t.Fatalf("expected 1 OAuth token exchange (cached on 2nd call), got %d", tokenCalls)
	}
	privB, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8B, _ := x509.MarshalPKCS8PrivateKey(privB)
	saJSONB, _ := json.Marshal(gcpServiceAccount{ //nolint:gosec // synthetic test fixture key
		ClientEmail:  "gw@demo-proj.iam.gserviceaccount.com",
		PrivateKey:   string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8B})),
		PrivateKeyID: "kid-1234",
		TokenURI:     vertexDefaultTokenURI,
	})
	recB := httptest.NewRecorder()
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages",
		Body:     []byte(`{"model":"claude-sonnet-4-5@20250929","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			TenantID:         "ten_b",
			BaseURL:          base,
			Protocol:         wire.Anthropic,
			Model:            "claude-sonnet-4-5@20250929",
			UpstreamProvider: domain.UpstreamVertex,
			CloudConfig: domain.UpstreamCloudConfig{
				GCPProjectID: "demo-proj",
				GCPLocation:  "us-east5",
				GCPPublisher: domain.GCPPublisherAnthropic,
			},
			Credential: modelgateway.Credential{Value: string(saJSONB)},
		},
	}, recB)
	if err != nil {
		t.Fatalf("Vertex tenant B call failed: %v", err)
	}
	if tokenCalls != 2 {
		t.Fatalf("expected separate token exchange for tenant B (no cross-tenant cache hit), got %d", tokenCalls)
	}
	for _, badURI := range []string{"https://evil.example/token", "https://storage.googleapis.com/token"} {
		evilSA, _ := json.Marshal(gcpServiceAccount{ //nolint:gosec // synthetic test fixture key
			ClientEmail: "gw@demo-proj.iam.gserviceaccount.com",
			PrivateKey:  pemStr,
			TokenURI:    badURI,
		})
		if _, err := p.vertexAccessToken(context.Background(), "ten_a", string(evilSA)); err == nil {
			t.Fatalf("expected token_uri %q to be rejected", badURI)
		}
	}
	if !allowedVertexTokenURI("https://oauth2.googleapis.com/token") || !allowedVertexTokenURI("https://www.googleapis.com/oauth2/v4/token") {
		t.Fatalf("expected official Google OAuth2 token URIs to be accepted")
	}
	if gotAuth != "Bearer ya29.test-vertex-token" {
		t.Fatalf("unexpected Vertex Authorization header: %q", gotAuth)
	}
	if gotPath != "/v1/projects/demo-proj/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5@20250929:rawPredict" {
		t.Fatalf("unexpected Vertex path: %q", gotPath)
	}
	if gotBody["anthropic_version"] != vertexAnthropicVersion {
		t.Fatalf("expected vertex anthropic_version, got %v", gotBody["anthropic_version"])
	}
}

func TestScrubErrorDetailRedactsSecretsAndRespectsFlag(t *testing.T) {
	body := []byte(`{"error":{"type":"invalid_request_error","message":"bad key sk-ant-secret12345678901234567890 for model"}}`)
	eOff := classifyBodyErrorWithEcho(http.StatusBadRequest, append([]byte(nil), body...), "", clock.Real{}, false, "")
	if eOff.Detail != "" {
		t.Fatalf("expected empty detail when echo=false, got %q", eOff.Detail)
	}
	eOn := classifyBodyErrorWithEcho(http.StatusBadRequest, append([]byte(nil), body...), "", clock.Real{}, true, "")
	if strings.Contains(eOn.Detail, "sk-ant-") {
		t.Fatalf("secret leaked into error detail: %q", eOn.Detail)
	}
	if !strings.Contains(eOn.Detail, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error detail, got %q", eOn.Detail)
	}
	if strings.Contains(eOn.Error(), "bad key") {
		t.Fatalf("Error() leaked detail: %q", eOn.Error())
	}
	jwtTok := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzNDU2In0.signaturepart123456"
	raw := []byte(strings.Repeat("a", 50) + " " + jwtTok + " tail")
	prev, trunc := ScrubPreview(raw, 65)
	if !trunc || strings.Contains(prev, "eyJhbGci") {
		t.Fatalf("expected straddling JWT to be scrubbed before truncation, got %q (trunc=%v)", prev, trunc)
	}
	payload := `{"api_key": "custom-secret-99999", "client_secret": "cs_secret_val_1234", "tok": "ogt_abcdef1234567890123456", "sa": "ogsa_abcdef1234567890123456", "ps": "ogps2.secretpayload123456", "url": "https://alice:hunter2@proxy.example.com/v1"}` + "\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw"
	scrubbed, _ := ScrubPreview([]byte(payload), 4096)
	for _, leak := range []string{
		"custom-secret-99999",
		"cs_secret_val_1234",
		"ogt_abcdef1234567890123456",
		"ogsa_abcdef1234567890123456",
		"ogps2.secretpayload123456",
		"hunter2",
		"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcw",
	} {
		if strings.Contains(scrubbed, leak) {
			t.Errorf("ScrubPreview leaked %q in output: %q", leak, scrubbed)
		}
	}
}

func TestBedrockConverseNonStreamAndStream(t *testing.T) {
	t.Run("non-stream chat to converse and back", func(t *testing.T) {
		var gotPath, gotAuth string
		var gotReq map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"output":{"message":{"role":"assistant","content":[
					{"reasoningContent":{"reasoningText":{"text":"thinking"}}},
					{"text":"hello from nova"},
					{"toolUse":{"toolUseId":"call_1","name":"get_weather","input":{"city":"Tokyo"}}}
				]}},
				"stopReason":"tool_use",
				"usage":{"inputTokens":20,"outputTokens":10,"cacheReadInputTokens":5}
			}`))
		}))
		defer srv.Close()

		base, _ := url.Parse(srv.URL)
		p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
		rec := httptest.NewRecorder()
		res, err := p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Chat,
			Method:   http.MethodPost,
			Path:     "v1/chat/completions",
			Body:     []byte(`{"model":"amazon.nova-pro-v1:0","max_tokens":128,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"weather?"}],"tools":[{"type":"function","function":{"name":"get_weather","description":"weather","parameters":{"type":"object"}}}],"tool_choice":"auto"}`),
			Upstream: modelgateway.Upstream{
				BaseURL:          base,
				Protocol:         wire.Chat,
				Model:            "amazon.nova-pro-v1:0",
				UpstreamProvider: domain.UpstreamBedrock,
				CloudConfig: domain.UpstreamCloudConfig{
					AWSRegion:   "us-east-1",
					AWSAuthMode: domain.AWSAuthModeBearer,
					AWSAPIMode:  domain.AWSAPIModeConverse,
				},
				Credential: modelgateway.Credential{Value: "bedrock-bearer-key"},
			},
		}, rec)
		if err != nil {
			t.Fatalf("Bedrock Converse call failed: %v", err)
		}
		if gotPath != "/model/amazon.nova-pro-v1:0/converse" {
			t.Fatalf("unexpected Converse path: %q", gotPath)
		}
		if gotAuth != "Bearer bedrock-bearer-key" {
			t.Fatalf("unexpected auth header: %q", gotAuth)
		}
		if gotReq["system"] == nil || gotReq["toolConfig"] == nil || gotReq["inferenceConfig"] == nil {
			t.Fatalf("expected system, toolConfig, inferenceConfig in Converse body: %+v", gotReq)
		}
		var chatResp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &chatResp); err != nil {
			t.Fatalf("invalid chat response JSON: %v (%s)", err, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"hello from nova"`) || !strings.Contains(rec.Body.String(), `"tool_calls"`) || !strings.Contains(rec.Body.String(), `"reasoning_content":"thinking"`) {
			t.Fatalf("unexpected adapted Chat response: %s", rec.Body.String())
		}
		if res.Usage.Input != 20 || res.Usage.CacheRead != 5 || res.Usage.Output != 10 {
			t.Fatalf("unexpected usage: %+v", res.Usage)
		}
	})

	t.Run("streaming converse-stream eventstream to chat SSE", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"plan"}}}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"hi"}}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "contentBlockStart", []byte(`{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"t1","name":"search"}}}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"q\":\"go\"}"}}}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "messageStop", []byte(`{"stopReason":"tool_use"}`)))
			_, _ = w.Write(buildEventStreamFrame(t, "event", "metadata", []byte(`{"usage":{"inputTokens":15,"outputTokens":7,"cacheReadInputTokens":3}}`)))
		}))
		defer srv.Close()

		base, _ := url.Parse(srv.URL)
		p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
		rec := httptest.NewRecorder()
		res, err := p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Chat,
			Method:   http.MethodPost,
			Path:     "v1/chat/completions",
			Meta:     meter.RequestMeta{Stream: true},
			Body:     []byte(`{"model":"amazon.nova-pro-v1:0","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			Upstream: modelgateway.Upstream{
				BaseURL:          base,
				Protocol:         wire.Chat,
				Model:            "amazon.nova-pro-v1:0",
				UpstreamProvider: domain.UpstreamBedrock,
				CloudConfig: domain.UpstreamCloudConfig{
					AWSRegion:   "us-east-1",
					AWSAuthMode: domain.AWSAuthModeBearer,
					AWSAPIMode:  domain.AWSAPIModeConverse,
				},
				Credential: modelgateway.Credential{Value: "bedrock-bearer-key"},
			},
		}, rec)
		if err != nil {
			t.Fatalf("Bedrock ConverseStream call failed: %v", err)
		}
		if gotPath != "/model/amazon.nova-pro-v1:0/converse-stream" {
			t.Fatalf("unexpected ConverseStream path: %q", gotPath)
		}
		out := rec.Body.String()
		if !strings.Contains(out, `"content":"hi"`) || !strings.Contains(out, `"reasoning_content":"plan"`) || !strings.Contains(out, `"name":"search"`) || !strings.Contains(out, "data: [DONE]") {
			t.Fatalf("unexpected ConverseStream SSE output: %s", out)
		}
		if res.Usage.Input != 15 || res.Usage.CacheRead != 3 || res.Usage.Output != 7 {
			t.Fatalf("unexpected streamed usage: %+v", res.Usage)
		}
	})
}

func TestBedrockMantleRoutingAndWrongRouteRetry(t *testing.T) {
	var paths []string
	var auths []string
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		if r.URL.Path == "/v1/chat/completions" && lastBody["model"] == "custom.reroute-model" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"model custom.reroute-model isn't supported on this route"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/anthropic/v1/messages" {
			_, _ = w.Write([]byte(`{"id":"msg_m","type":"message","role":"assistant","content":[{"type":"text","text":"mantle claude"}],"usage":{"input_tokens":4,"output_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-m","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"mantle ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":3}}`))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	sigv4Cred := `{"access_key_id":"AKIAIOSFODNN7EXAMPLE","secret_access_key":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}`

	rec := httptest.NewRecorder()
	_, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"global.openai.gpt-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Chat,
			Model:            "global.openai.gpt-5",
			UpstreamProvider: domain.UpstreamBedrock,
			CloudConfig: domain.UpstreamCloudConfig{
				AWSRegion:   "us-east-1",
				AWSAuthMode: domain.AWSAuthModeSigV4,
				AWSAPIMode:  domain.AWSAPIModeMantle,
			},
			Credential: modelgateway.Credential{Value: sigv4Cred},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Mantle GPT call failed: %v", err)
	}
	if len(paths) != 1 || paths[0] != "/openai/v1/chat/completions" {
		t.Fatalf("expected /openai/v1/chat/completions, got %v", paths)
	}
	if !strings.Contains(auths[0], "/bedrock-mantle/aws4_request") || strings.Contains(auths[0], "content-type") {
		t.Fatalf("expected bedrock-mantle SigV4 without content-type, got %q", auths[0])
	}
	if _, hasOld := lastBody["max_tokens"]; hasOld {
		t.Fatalf("expected max_tokens rewritten to max_completion_tokens: %+v", lastBody)
	}
	if lastBody["max_completion_tokens"] == nil {
		t.Fatalf("expected max_completion_tokens in Mantle chat body: %+v", lastBody)
	}

	paths = nil
	for i := 0; i < 2; i++ {
		rec = httptest.NewRecorder()
		_, err = p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Chat,
			Method:   http.MethodPost,
			Path:     "v1/chat/completions",
			Body:     []byte(`{"model":"custom.reroute-model","messages":[{"role":"user","content":"hi"}]}`),
			Upstream: modelgateway.Upstream{
				BaseURL:          base,
				Protocol:         wire.Chat,
				Model:            "custom.reroute-model",
				UpstreamProvider: domain.UpstreamBedrock,
				CloudConfig: domain.UpstreamCloudConfig{
					AWSRegion:   "us-east-1",
					AWSAuthMode: domain.AWSAuthModeBearer,
					AWSAPIMode:  domain.AWSAPIModeMantle,
				},
				Credential: modelgateway.Credential{Value: "mantle-key"},
			},
		}, rec)
		if err != nil {
			t.Fatalf("Mantle reroute call %d failed: %v", i, err)
		}
	}
	if len(paths) != 3 || paths[0] != "/v1/chat/completions" || paths[1] != "/openai/v1/chat/completions" || paths[2] != "/openai/v1/chat/completions" {
		t.Fatalf("expected [/v1 -> /openai/v1] then cached [/openai/v1], got %v", paths)
	}

	paths = nil
	rec = httptest.NewRecorder()
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages",
		Body:     []byte(`{"model":"anthropic.claude-sonnet-4-5-20250929-v1:0","max_tokens":64,"metadata":{"user_id":"u1"},"messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Anthropic,
			Model:            "anthropic.claude-sonnet-4-5-20250929-v1:0",
			UpstreamProvider: domain.UpstreamBedrock,
			CloudConfig: domain.UpstreamCloudConfig{
				AWSRegion:   "us-east-1",
				AWSAuthMode: domain.AWSAuthModeBearer,
				AWSAPIMode:  domain.AWSAPIModeMantle,
			},
			Credential: modelgateway.Credential{Value: "mantle-key"},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Mantle Anthropic call failed: %v", err)
	}
	if len(paths) != 1 || paths[0] != "/anthropic/v1/messages" {
		t.Fatalf("expected /anthropic/v1/messages, got %v", paths)
	}
	if _, hasMeta := lastBody["metadata"]; hasMeta {
		t.Fatalf("expected metadata stripped on Mantle Anthropic: %+v", lastBody)
	}
}

func TestVertexExpressModeMultiRegionAndNativeGemini(t *testing.T) {
	if got := domain.VertexHost("global"); got != "aiplatform.googleapis.com" {
		t.Fatalf("global host = %q", got)
	}
	if got := domain.VertexHost("us"); got != "aiplatform.us.rep.googleapis.com" {
		t.Fatalf("us multi-region host = %q", got)
	}
	if got := domain.VertexHost("eu"); got != "aiplatform.eu.rep.googleapis.com" {
		t.Fatalf("eu multi-region host = %q", got)
	}
	if got := domain.VertexHost("us-east5"); got != "us-east5-aiplatform.googleapis.com" {
		t.Fatalf("regional host = %q", got)
	}

	var gotPath, gotQuery, gotGoogKey string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotGoogKey = r.Header.Get("x-goog-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello vertex\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":9,\"candidatesTokenCount\":4}}\n\n"))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	rec := httptest.NewRecorder()
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Gemini,
		Method:   http.MethodPost,
		Path:     "v1beta/models/gemini-2.5-flash:streamGenerateContent",
		Query:    "alt=sse",
		Meta:     meter.RequestMeta{Model: "gemini-2.5-flash", Stream: true},
		Body:     []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Gemini,
			Model:            "gemini-2.5-flash",
			UpstreamProvider: domain.UpstreamVertex,
			CloudConfig: domain.UpstreamCloudConfig{
				GCPLocation:  "global",
				GCPPublisher: domain.GCPPublisherGoogle,
				GCPAuthMode:  domain.GCPAuthModeAPIKey,
			},
			Credential: modelgateway.Credential{Value: "AIza-express-test-key"},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Vertex Express Mode call failed: %v", err)
	}
	if gotPath != "/v1/publishers/google/models/gemini-2.5-flash:streamGenerateContent" || gotQuery != "alt=sse" {
		t.Fatalf("unexpected Express Mode URL: %s?%s", gotPath, gotQuery)
	}
	if gotGoogKey != "AIza-express-test-key" {
		t.Fatalf("expected x-goog-api-key header, got %q", gotGoogKey)
	}
	if res.Usage.Input != 9 || res.Usage.Output != 4 {
		t.Fatalf("unexpected Gemini usage: %+v", res.Usage)
	}

	var ctPath string
	var ctBody map[string]any
	ctSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&ctBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens":12}`))
	}))
	defer ctSrv.Close()
	ctBase, _ := url.Parse(ctSrv.URL)
	recCT := httptest.NewRecorder()
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages/count_tokens",
		Body:     []byte(`{"model":"claude-sonnet-4-5@20250929","messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:          ctBase,
			Protocol:         wire.Anthropic,
			Model:            "claude-sonnet-4-5@20250929",
			UpstreamProvider: domain.UpstreamVertex,
			CloudConfig: domain.UpstreamCloudConfig{
				GCPProjectID: "demo-proj",
				GCPLocation:  "us-east5",
				GCPPublisher: domain.GCPPublisherAnthropic,
				GCPAuthMode:  domain.GCPAuthModeAPIKey,
			},
			Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "ya29.test-token"},
		},
	}, recCT)
	if err != nil {
		t.Fatalf("Vertex count_tokens call failed: %v", err)
	}
	if ctPath != "/v1/projects/demo-proj/locations/us-east5/publishers/anthropic/models/count-tokens:rawPredict" {
		t.Fatalf("unexpected count_tokens path: %q", ctPath)
	}
	if ctBody["model"] != "claude-sonnet-4-5@20250929" {
		t.Fatalf("expected model preserved in count_tokens body, got %+v", ctBody)
	}
}

func TestNativeGeminiListModelsAndCrossProtocol(t *testing.T) {
	var gotListPath, gotListKey string
	var gotGenPath, gotGenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gotListPath = r.URL.Path
			gotListKey = r.Header.Get("x-goog-api-key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[
				{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","inputTokenLimit":1048576,"supportedGenerationMethods":["generateContent"]},
				{"name":"models/text-embedding-004","displayName":"Embed","inputTokenLimit":2048,"supportedGenerationMethods":["embedContent"]}
			]}`))
			return
		}
		gotGenPath = r.URL.Path
		gotGenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"translated gemini\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":5}}\n\n"))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	models, err := p.ListModels(context.Background(), modelgateway.Upstream{
		BaseURL:    base,
		PathStyle:  domain.GatewayPathStyleVersioned,
		Protocol:   wire.Gemini,
		Credential: modelgateway.Credential{Value: "AIza-dev-key"},
	})
	if err != nil {
		t.Fatalf("Gemini ListModels failed: %v", err)
	}
	if gotListPath != "/v1beta/models" || gotListKey != "AIza-dev-key" {
		t.Fatalf("unexpected ListModels request: path=%q key=%q", gotListPath, gotListKey)
	}
	if len(models) != 1 || models[0].ID != "gemini-2.5-pro" || models[0].ContextTokens == nil || *models[0].ContextTokens != 1048576 {
		t.Fatalf("unexpected Gemini models list: %+v", models)
	}

	rec := httptest.NewRecorder()
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Meta:     meter.RequestMeta{Model: "gemini-2.5-pro", Stream: false},
		Body:     []byte(`{"model":"gemini-2.5-pro","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
		Upstream: modelgateway.Upstream{
			BaseURL:    base,
			PathStyle:  domain.GatewayPathStyleVersioned,
			Protocol:   wire.Gemini,
			Model:      "gemini-2.5-pro",
			Credential: modelgateway.Credential{Value: "AIza-dev-key"},
		},
	}, rec)
	if err != nil {
		t.Fatalf("Chat -> Gemini translation failed: %v", err)
	}
	if gotGenPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" || gotGenQuery != "alt=sse" {
		t.Fatalf("unexpected translated Gemini upstream URL: %s?%s", gotGenPath, gotGenQuery)
	}
	if !strings.Contains(rec.Body.String(), `"translated gemini"`) || res.Usage.Input != 11 || res.Usage.Output != 5 {
		t.Fatalf("unexpected Chat<-Gemini result: body=%s usage=%+v", rec.Body.String(), res.Usage)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVertexAccessTokenCancelDoesNotPoisonCoalescedCaller(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	saJSON, _ := json.Marshal(gcpServiceAccount{ //nolint:gosec // synthetic test fixture key
		ClientEmail: "gw@demo-proj.iam.gserviceaccount.com",
		PrivateKey:  pemStr,
		TokenURI:    vertexDefaultTokenURI,
	})

	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					close(entered)
				}
				<-release
				return nil, errors.New("dial reset")
			}),
		}
		p := New(Options{Client: client, Clock: clock.Real{}})

		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()

		var wg sync.WaitGroup
		var errA, errB error
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errA = p.vertexAccessToken(ctxA, "ten_sf", string(saJSON))
		}()
		<-entered
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errB = p.vertexAccessToken(context.Background(), "ten_sf", string(saJSON))
		}()
		synctest.Wait()
		cancelA()
		synctest.Wait()
		close(release)
		wg.Wait()

		if calls.Load() != 1 {
			t.Fatalf("expected singleflight to coalesce both callers, got %d HTTP calls", calls.Load())
		}
		if modelgateway.Classify(errA) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected canceled caller A to get client_aborted, got %v", errA)
		}
		if modelgateway.Classify(errB) != modelgateway.ErrorUpstreamUnreachable {
			t.Fatalf("expected non-canceled caller B to get upstream_unreachable, got %v", errB)
		}
	})
}
