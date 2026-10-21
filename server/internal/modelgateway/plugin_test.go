package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const fakeKey = "sk-ant-FAKE-not-a-real-key"

// stubPlugin 只用于确认契约可以实现。
type stubPlugin struct{}

func (stubPlugin) Manifest() Manifest {
	return Manifest{
		PluginKey: "opengent", Version: "0.0.0", Kind: KindNative, ContractVersion: ContractVersion,
		ConnectionMode: ConnectionBundled, Capabilities: []string{"inference", "health"},
		CredentialPurposes: []string{"upstream_credential"}, SupportedProtocols: wire.Protocols(),
	}
}
func (stubPlugin) ValidateConnection(context.Context, Upstream) error { return ErrUnsupported }
func (stubPlugin) Health(context.Context, Upstream) (Health, error)   { return Health{}, ErrUnsupported }

func (stubPlugin) Call(context.Context, CallRequest, http.ResponseWriter) (CallResult, error) {
	return CallResult{}, ErrUnsupported
}

var _ Plugin = stubPlugin{}

func TestCredentialIsRedacted(t *testing.T) {
	base, _ := url.Parse("https://api.anthropic.example")
	up := Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "m", Credential: Credential{Header: "x-api-key", Value: fakeKey}}
	req := CallRequest{Upstream: up, Path: "v1/messages"}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("call", "upstream", up, "credential", up.Credential, "request", req)
	j, _ := json.Marshal(req)
	for _, dump := range []string{
		fmt.Sprint(up), fmt.Sprintf("%+v", up), fmt.Sprintf("%#v", up), fmt.Sprintf("%v", req), string(j), logs.String(),
		NewError(ErrorAuth, 401, errors.New("upstream said "+fakeKey)).Error(),
	} {
		if strings.Contains(dump, fakeKey) {
			t.Fatalf("credential leaks: %s", dump)
		}
	}
}

func TestClassify(t *testing.T) {
	for status, want := range map[int]ErrorClass{
		200: "", 304: "", 400: ErrorBadRequest, 401: ErrorAuth, 403: ErrorAuth, 404: ErrorBadRequest, 413: ErrorBadRequest,
		429: ErrorRateLimited, 500: ErrorUpstreamHTTP, 503: ErrorUpstreamHTTP, 529: ErrorUpstreamHTTP,
	} {
		if got := ClassifyStatus(status); got != want {
			t.Errorf("ClassifyStatus(%d) = %q, want %q", status, got, want)
		}
	}
	wrapped := fmt.Errorf("call: %w", NewError(ErrorRateLimited, 429, nil))
	for _, tc := range []struct {
		err  error
		want ErrorClass
	}{
		{nil, ""},
		{wrapped, ErrorRateLimited},
		{ErrUnsupported, ErrorUnsupported},
		{fmt.Errorf("x: %w", context.Canceled), ErrorClientAborted},
		{context.DeadlineExceeded, ErrorUpstreamUnreachable},
		{errors.New("boom"), ErrorInternal},
	} {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("Classify(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	if !ErrorRateLimited.Retryable() || ErrorUpstreamStream.Retryable() || ErrorBadRequest.Retryable() {
		t.Fatal("retryable classes")
	}
	if !errors.Is(fmt.Errorf("w: %w", ErrUnsupported), ErrUnsupported) {
		t.Fatal("ErrUnsupported must match with errors.Is")
	}
}
