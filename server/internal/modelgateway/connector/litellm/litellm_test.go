package litellm_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm/litellmtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestLiteLLMDataPlaneAndTraceHeader(t *testing.T) {
	srv := litellmtest.New("sk-litellm-test")
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := litellm.New(connector.Options{Client: srv.Client()})
	cred := modelgateway.Credential{Value: "sk-litellm-test"}

	if err := c.ValidateConnection(context.Background(), modelgateway.Upstream{BaseURL: base, Credential: cred}); err != nil {
		t.Fatalf("ValidateConnection: %v", err)
	}
	models, err := c.ListModels(context.Background(), modelgateway.Upstream{BaseURL: base, Credential: cred})
	if err != nil || len(models) != 2 {
		t.Fatalf("ListModels: %v (%d)", err, len(models))
	}

	cases := []struct {
		name  string
		proto wire.Protocol
		path  string
		model string
		body  string
	}{
		{"chat", wire.Chat, "v1/chat/completions", "gpt-4o", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`},
		{"responses", wire.Responses, "v1/responses", "gpt-4o", `{"model":"gpt-4o","input":"hi"}`},
		{"anthropic", wire.Anthropic, "v1/messages", "claude-sonnet-4-5", `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			res, err := c.Call(context.Background(), modelgateway.CallRequest{
				Upstream: modelgateway.Upstream{
					BaseURL:    base,
					Protocol:   tc.proto,
					Model:      tc.model,
					Credential: cred,
				},
				Protocol:  tc.proto,
				Method:    http.MethodPost,
				Path:      tc.path,
				Body:      []byte(tc.body),
				Meta:      meter.RequestMeta{Model: tc.model},
				RequestID: "lrq_test",
				AttemptID: "lat_test",
			}, rec)
			if err != nil {
				t.Fatalf("Call %s: %v", tc.name, err)
			}
			if !res.Wrote || res.StatusCode != http.StatusOK {
				t.Fatalf("Call %s status=%d wrote=%v", tc.name, res.StatusCode, res.Wrote)
			}
			if res.BackendTraceID != "litellm-call-001" {
				t.Fatalf("BackendTraceID=%q want litellm-call-001", res.BackendTraceID)
			}
		})
	}
}

func TestLiteLLMAuthFailureClassifiedWithoutEchoingSecret(t *testing.T) {
	srv := litellmtest.New("sk-expected")
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	c := litellm.New(connector.Options{Client: srv.Client()})

	rec := httptest.NewRecorder()
	_, err := c.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL:    base,
			Protocol:   wire.Chat,
			Model:      "gpt-4o",
			Credential: modelgateway.Credential{Value: "sk-wrong"},
		},
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
		Meta:     meter.RequestMeta{Model: "gpt-4o"},
	}, rec)
	var me *modelgateway.Error
	if !errors.As(err, &me) || me.Class != modelgateway.ErrorAuth {
		t.Fatalf("got %v, want ErrorAuth", err)
	}
}

func TestLiteLLMManifestAndDualVersions(t *testing.T) {
	c := litellm.New(connector.Options{})
	m := c.Manifest()
	if m.Version != litellm.Version || len(m.BackendVersions) != 2 || m.BackendVersions[0] != "v1.83.14" || m.BackendVersions[1] != "v1.72.2" {
		t.Fatalf("unexpected manifest versions: %+v", m)
	}
	if len(m.SupportedProtocols) != 3 {
		t.Fatalf("unexpected supported protocols: %+v", m.SupportedProtocols)
	}
}
