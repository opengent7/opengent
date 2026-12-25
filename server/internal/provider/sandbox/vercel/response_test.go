package vercel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/sandboxtest"
)

type responseTransport = sandboxtest.RoundTripFunc

func TestResponseReadFailure(t *testing.T) {
	sandboxtest.AssertResponseReadFailure(t, func(client *http.Client, target sandbox.Target, out any) error {
		d := &Driver{HTTP: client}
		return d.do(context.Background(), target, http.MethodPost, "/v3/sandboxes", nil, nil, out)
	})
}

func TestRetryCancellationPreservesCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &Driver{HTTP: &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
		cancel()
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limited"}}`)),
		}, nil
	})}}
	err := d.do(ctx, sandbox.Target{Endpoint: "https://sandbox.example"}, http.MethodGet, "/v2/sandboxes", nil, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation in error chain, got %v", err)
	}
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		t.Fatalf("expected rate limit in error chain, got %v", err)
	}
}

func TestRecordFailureRedactsAPIKey(t *testing.T) {
	sandboxtest.AssertRecordFailureRedactsAPIKey(t, func(ctx context.Context, recorder sandbox.TemplateRecorder, target sandbox.Target, cause error) error {
		d := &Driver{Templates: recorder}
		return d.recordFailure(ctx, target, sandbox.Template{Name: "tpl-test"}, cause)
	})
}
