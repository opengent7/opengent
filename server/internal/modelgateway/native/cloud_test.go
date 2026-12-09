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
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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
		hdr.WriteByte(7)                                           // string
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
	// Rewrite https://oauth2.googleapis.com/token to the local test server while keeping production token_uri pinning intact.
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
	// Another tenant using the SAME client_email + private_key_id MUST NOT hit tenant A's cached token (P0-4 regression).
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
	// Non-Google and unrelated *.googleapis.com token_uri values must be rejected.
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
	eOff := classifyBodyErrorWithEcho(http.StatusBadRequest, append([]byte(nil), body...), "", clock.Real{}, false)
	if eOff.Detail != "" {
		t.Fatalf("expected empty detail when echo=false, got %q", eOff.Detail)
	}
	eOn := classifyBodyErrorWithEcho(http.StatusBadRequest, append([]byte(nil), body...), "", clock.Real{}, true)
	if strings.Contains(eOn.Detail, "sk-ant-") {
		t.Fatalf("secret leaked into error detail: %q", eOn.Detail)
	}
	if !strings.Contains(eOn.Detail, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error detail, got %q", eOn.Detail)
	}
	// Error() itself must never contain upstream detail text.
	if strings.Contains(eOn.Error(), "bad key") {
		t.Fatalf("Error() leaked detail: %q", eOn.Error())
	}
	// ScrubPreview must redact secrets straddling the truncation boundary as well as JWTs and Google tokens.
	jwtTok := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzNDU2In0.signaturepart123456"
	raw := []byte(strings.Repeat("a", 50) + " " + jwtTok + " tail")
	prev, trunc := ScrubPreview(raw, 65)
	if !trunc || strings.Contains(prev, "eyJhbGci") {
		t.Fatalf("expected straddling JWT to be scrubbed before truncation, got %q (trunc=%v)", prev, trunc)
	}
	_ = time.Second
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
