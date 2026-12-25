package native

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func assertJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("invalid got JSON %q: %v", got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("invalid want JSON %q: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("JSON mismatch:\n got:  %s\n want: %s", got, want)
	}
}

func TestCloudZeroCopyTransformBoundaryMatrix(t *testing.T) {
	t.Run("stripVertexGeminiFields", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{"strip_both", `{"model":"gemini-2.5","stream":true,"contents":[{"parts":[{"text":"hi"}]}]}`, `{"contents":[{"parts":[{"text":"hi"}]}]}`},
			{"noop_neither", `{"contents":[{"parts":[{"text":"hi"}]}]}`, `{"contents":[{"parts":[{"text":"hi"}]}]}`},
			{"escaped_keys", `{"\u006dodel":"g","\u0073tream":false,"contents":[]}`, `{"contents":[]}`},
			{"duplicate_keys", `{"model":"a","model":"b","stream":true,"stream":false,"contents":[]}`, `{"contents":[]}`},
			{"unicode_values", `{"model":"g","contents":[{"text":"你好 🚀"}]}`, `{"contents":[{"text":"你好 🚀"}]}`},
			{"gt16_fields", `{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"f10":10,"f11":11,"f12":12,"f13":13,"f14":14,"f15":15,"f16":16,"f17":17,"model":"x","stream":true}`, `{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"f10":10,"f11":11,"f12":12,"f13":13,"f14":14,"f15":15,"f16":16,"f17":17}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := stripVertexGeminiFields([]byte(tc.in))
				assertJSONEqual(t, got, []byte(tc.want))
			})
		}
		for _, bad := range []string{"", "null", "[]", "{broken"} {
			in := []byte(bad)
			if got := stripVertexGeminiFields(in); !bytes.Equal(got, in) {
				t.Fatalf("malformed %q mutated to %q", bad, got)
			}
		}
	})

	t.Run("transformAnthropicToBedrock_and_beta_merging", func(t *testing.T) {
		hdr := http.Header{
			"Anthropic-Beta": {
				"prompt-caching-2024-07-31, , extended-thinking-2025-01-24",
				" interleaved-thinking-2025-05-14 ",
			},
		}
		cases := []struct {
			name string
			in   string
			hdr  http.Header
			want string
		}{
			{
				name: "basic_strip_and_beta",
				in:   `{"model":"claude","stream":true,"max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`,
				hdr:  hdr,
				want: `{"max_tokens":100,"messages":[{"role":"user","content":"hi"}],"anthropic_version":"bedrock-2023-05-31","anthropic_beta":["prompt-caching-2024-07-31","extended-thinking-2025-01-24","interleaved-thinking-2025-05-14"]}`,
			},
			{
				name: "escaped_and_duplicate_keys_overwrite_version",
				in:   `{"\u006dodel":"c1","model":"c2","\u0073tream":true,"anthropic_version":"old","max_tokens":64}`,
				hdr:  nil,
				want: `{"anthropic_version":"bedrock-2023-05-31","max_tokens":64}`,
			},
			{
				name: "empty_beta_header_ignored",
				in:   `{"model":"c","messages":[]}`,
				hdr:  http.Header{"Anthropic-Beta": {" ,  "}},
				want: `{"messages":[],"anthropic_version":"bedrock-2023-05-31"}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := transformAnthropicToBedrock([]byte(tc.in), tc.hdr)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				assertJSONEqual(t, got, []byte(tc.want))
			})
		}
		for _, bad := range []string{"", "null", "[]", "{broken"} {
			if _, err := transformAnthropicToBedrock([]byte(bad), nil); err == nil {
				t.Fatalf("expected error for malformed input %q", bad)
			}
		}
	})

	t.Run("transformVertexAnthropicBody", func(t *testing.T) {
		cases := []struct {
			name        string
			in          string
			override    string
			countTokens bool
			stream      bool
			wantBody    string
			wantModel   string
			wantErr     bool
		}{
			{
				name:      "standard_stream_injects_version_strips_model_sets_stream",
				in:        `{"model":"claude-sonnet","max_tokens":128,"messages":[]}`,
				stream:    true,
				wantBody:  `{"max_tokens":128,"messages":[],"anthropic_version":"vertex-2023-10-16","stream":true}`,
				wantModel: "claude-sonnet",
			},
			{
				name:      "keeps_existing_anthropic_version_and_override_model",
				in:        `{"anthropic_version":"vertex-2023-10-16","model":"ignored","stream":true,"messages":[]}`,
				override:  "claude-opus",
				stream:    true,
				wantBody:  `{"anthropic_version":"vertex-2023-10-16","stream":true,"messages":[]}`,
				wantModel: "claude-opus",
			},
			{
				name:        "count_tokens_keeps_model",
				in:          `{"model":"claude-sonnet","messages":[]}`,
				countTokens: true,
				wantBody:    `{"model":"claude-sonnet","messages":[],"anthropic_version":"vertex-2023-10-16"}`,
			},
			{
				name:        "count_tokens_noop_when_version_present",
				in:          `{"model":"claude-sonnet","anthropic_version":"vertex-2023-10-16","messages":[]}`,
				countTokens: true,
				wantBody:    `{"model":"claude-sonnet","anthropic_version":"vertex-2023-10-16","messages":[]}`,
			},
			{
				name:      "escaped_model_extracted_and_stripped",
				in:        `{"\u006dodel":" claude-esc ","messages":[]}`,
				wantBody:  `{"messages":[],"anthropic_version":"vertex-2023-10-16"}`,
				wantModel: "claude-esc",
			},
			{
				name:    "missing_model_errors",
				in:      `{"messages":[]}`,
				wantErr: true,
			},
			{
				name:    "malformed_json_errors",
				in:      `{bad`,
				wantErr: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, model, err := transformVertexAnthropicBody([]byte(tc.in), tc.override, tc.countTokens, tc.stream)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("expected error, got body=%s model=%q", got, model)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if model != tc.wantModel {
					t.Fatalf("model = %q, want %q", model, tc.wantModel)
				}
				assertJSONEqual(t, got, []byte(tc.wantBody))
			})
		}
	})

	t.Run("mantle_helpers_and_extractJSONStringField", func(t *testing.T) {
		assertJSONEqual(t,
			stripMantleAnthropicFields([]byte(`{"\u006detadata":{"u":"1"},"metadata":{"u":"2"},"messages":[]}`)),
			[]byte(`{"messages":[]}`),
		)
		noop := []byte(`{"messages":[]}`)
		if got := stripMantleAnthropicFields(noop); &got[0] != &noop[0] {
			t.Fatalf("expected zero-copy return when metadata absent")
		}
		assertJSONEqual(t,
			rewriteMantleChatMaxTokens([]byte(`{"max_tokens":512,"messages":[]}`)),
			[]byte(`{"messages":[],"max_completion_tokens":512}`),
		)
		assertJSONEqual(t,
			rewriteMantleChatMaxTokens([]byte(`{"max_tokens":512,"max_completion_tokens":1024,"messages":[]}`)),
			[]byte(`{"max_completion_tokens":1024,"messages":[]}`),
		)
		assertJSONEqual(t,
			rewriteMantleChatMaxTokens([]byte(`{"\u006dax_tokens":100,"max_tokens":256}`)),
			[]byte(`{"max_completion_tokens":256}`),
		)
		if got := extractJSONStringField([]byte(`{"model":" first ","\u006dodel":" \u0067pt-5 "}`), "model"); got != "gpt-5" {
			t.Fatalf("extractJSONStringField = %q, want gpt-5", got)
		}
		if got := extractJSONStringField([]byte(`{"model":123}`), "model"); got != "" {
			t.Fatalf("non-string model should return empty, got %q", got)
		}
		if got := extractJSONStringField([]byte(`{broken`), "model"); got != "" {
			t.Fatalf("malformed json should return empty, got %q", got)
		}
	})

	t.Run("large_3mb_payload_adaptations", func(t *testing.T) {
		big := buildBenchCodingPayload(3<<20, `"metadata":{"user":"u1"}`)
		bed, err := transformAnthropicToBedrock(big, http.Header{"Anthropic-Beta": {"b1"}})
		if err != nil {
			t.Fatalf("3MB bedrock transform failed: %v", err)
		}
		if bytes.Contains(bed[:256], []byte(`"model"`)) || !bytes.Contains(bed, []byte(`"bedrock-2023-05-31"`)) {
			t.Fatalf("3MB bedrock transform missing expected fields")
		}
		if !json.Valid(bed) {
			t.Fatal("3MB bedrock output invalid JSON")
		}
		vx, modelID, err := transformVertexAnthropicBody(big, "", false, true)
		if err != nil || modelID != "claude-sonnet-4-5" || !json.Valid(vx) {
			t.Fatalf("3MB vertex transform failed: model=%q err=%v valid=%v", modelID, err, json.Valid(vx))
		}
		gem := stripVertexGeminiFields(big)
		if !json.Valid(gem) {
			t.Fatal("3MB gemini output invalid JSON")
		}
		mantle := rewriteMantleChatMaxTokens(stripMantleAnthropicFields(big))
		if !json.Valid(mantle) || !bytes.Contains(mantle, []byte(`"max_completion_tokens":16000`)) {
			t.Fatal("3MB mantle output invalid")
		}
	})
}

func TestBedrockSigV4PayloadHashParityAfterZeroCopyTransform(t *testing.T) {
	var (
		gotHashHdr string
		gotBody    []byte
		gotAuth    string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHashHdr = r.Header.Get("X-Amz-Content-Sha256")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":5,"output_tokens":2}}`))
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	inHdr := http.Header{"Anthropic-Beta": {"prompt-caching-2024-07-31, extended-thinking-2025-01-24"}}
	rec := httptest.NewRecorder()
	credJSON := `{"access_key_id":"AKIAIOSFODNN7EXAMPLE","secret_access_key":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY","session_token":"sess-tok-1"}`
	_, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages",
		Header:   inHdr,
		Body:     []byte(`{"model":"claude-sonnet","stream":false,"max_tokens":128,"messages":[{"role":"user","content":"hello 🚀"}]}`),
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
		t.Fatalf("Bedrock call failed: %v", err)
	}
	wantHash := sha256Hex(gotBody)
	if gotHashHdr != wantHash {
		t.Fatalf("SigV4 payload hash mismatch: header=%q sha256(body)=%q", gotHashHdr, wantHash)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 ") {
		t.Fatalf("missing SigV4 Authorization header: %q", gotAuth)
	}
	var parsed map[string]any
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("wire body invalid JSON: %v", err)
	}
	if parsed["anthropic_version"] != bedrockAnthropicVersion {
		t.Fatalf("anthropic_version = %v", parsed["anthropic_version"])
	}
	betas, _ := parsed["anthropic_beta"].([]any)
	if len(betas) != 2 || betas[0] != "prompt-caching-2024-07-31" || betas[1] != "extended-thinking-2025-01-24" {
		t.Fatalf("unexpected anthropic_beta: %#v", parsed["anthropic_beta"])
	}
}

func TestNativePluginOnStreamEndedFiresBeforeLastEventAndSkipsFailures(t *testing.T) {
	t.Run("fires_once_before_response_completed_written", func(t *testing.T) {
		sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_single_1\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_single_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, sse)
		}))
		defer srv.Close()
		base, _ := url.Parse(srv.URL)
		p := New(Options{Client: srv.Client(), Clock: clock.Real{}})

		rec := httptest.NewRecorder()
		var bound []string
		var bodyAtCallback string
		res, err := p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Responses,
			Method:   http.MethodPost,
			Path:     "v1/responses",
			Body:     []byte(`{"model":"gpt-5.4","stream":true,"input":"hi"}`),
			Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: true},
			Upstream: modelgateway.Upstream{
				BaseURL:    base,
				Protocol:   wire.Responses,
				Model:      "gpt-5.4",
				Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "sk-test"},
			},
			OnStreamEnded: func(id string) {
				bound = append(bound, id)
				bodyAtCallback = rec.Body.String()
			},
		}, rec)
		if err != nil || !res.Complete {
			t.Fatalf("call failed: res=%+v err=%v", res, err)
		}
		if len(bound) != 1 || bound[0] != "resp_single_1" {
			t.Fatalf("unexpected OnStreamEnded calls: %v", bound)
		}
		if strings.Contains(bodyAtCallback, "response.completed") {
			t.Fatalf("OnStreamEnded must fire BEFORE response.completed reaches client, client already saw: %q", bodyAtCallback)
		}
		if !strings.Contains(rec.Body.String(), "response.completed") {
			t.Fatalf("client never received response.completed: %q", rec.Body.String())
		}
	})

	t.Run("does_not_fire_on_response_failed", func(t *testing.T) {
		sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fail_1\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_fail_1\",\"status\":\"failed\"}}\n\n"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, sse)
		}))
		defer srv.Close()
		base, _ := url.Parse(srv.URL)
		p := New(Options{Client: srv.Client(), Clock: clock.Real{}})

		rec := httptest.NewRecorder()
		fired := false
		_, _ = p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Responses,
			Method:   http.MethodPost,
			Path:     "v1/responses",
			Body:     []byte(`{"model":"gpt-5.4","stream":true,"input":"hi"}`),
			Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: true},
			Upstream: modelgateway.Upstream{
				BaseURL:    base,
				Protocol:   wire.Responses,
				Model:      "gpt-5.4",
				Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "sk-test"},
			},
			OnStreamEnded: func(string) { fired = true },
		}, rec)
		if fired {
			t.Fatal("OnStreamEnded must not fire on response.failed")
		}
	})

	t.Run("header_data_split_waits_for_final_id_and_skips_missing_id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl := w.(http.Flusher)
			switch r.URL.Query().Get("mode") {
			case "split":
				_, _ = io.WriteString(w, "event: response.completed\n")
				fl.Flush()
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_split_final\",\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
				fl.Flush()
			case "missing_id":
				_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
				fl.Flush()
			case "truncated":
				_, _ = io.WriteString(w, "event: response.completed\n")
				fl.Flush()
			}
		}))
		defer srv.Close()
		base, _ := url.Parse(srv.URL)
		p := New(Options{Client: srv.Client(), Clock: clock.Real{}})

		rec := httptest.NewRecorder()
		var bound []string
		var seenAtCallback string
		_, err := p.Call(context.Background(), modelgateway.CallRequest{
			Protocol: wire.Responses,
			Method:   http.MethodPost,
			Path:     "v1/responses",
			Query:    "mode=split",
			Body:     []byte(`{"model":"gpt-5.4","stream":true,"input":"hi"}`),
			Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: true},
			Upstream: modelgateway.Upstream{
				BaseURL:    base,
				Protocol:   wire.Responses,
				Model:      "gpt-5.4",
				Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "sk-test"},
			},
			OnStreamEnded: func(id string) {
				bound = append(bound, id)
				seenAtCallback = rec.Body.String()
			},
		}, rec)
		if err != nil {
			t.Fatalf("split call err: %v", err)
		}
		if len(bound) != 1 || bound[0] != "resp_split_final" {
			t.Fatalf("split OnStreamEnded = %v, want [resp_split_final]", bound)
		}
		if strings.Contains(seenAtCallback, "resp_split_final") {
			t.Fatalf("OnStreamEnded fired after final data reached client: %q", seenAtCallback)
		}

		for _, mode := range []string{"missing_id", "truncated"} {
			var fired []string
			_, _ = p.Call(context.Background(), modelgateway.CallRequest{
				Protocol: wire.Responses,
				Method:   http.MethodPost,
				Path:     "v1/responses",
				Query:    "mode=" + mode,
				Body:     []byte(`{"model":"gpt-5.4","stream":true,"input":"hi"}`),
				Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: true},
				Upstream: modelgateway.Upstream{
					BaseURL:    base,
					Protocol:   wire.Responses,
					Model:      "gpt-5.4",
					Credential: modelgateway.Credential{Header: HeaderAuthorization, Value: "sk-test"},
				},
				OnStreamEnded: func(id string) { fired = append(fired, id) },
			}, httptest.NewRecorder())
			if len(fired) != 0 {
				t.Fatalf("mode=%s unexpectedly fired OnStreamEnded: %v", mode, fired)
			}
		}
	})
}
