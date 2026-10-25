package vercel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// 即使已经读到合法 JSON，后续传输失败也不能被当作平台操作成功。
func TestResponseReadFailure(t *testing.T) {
	for _, decode := range []bool{false, true} {
		t.Run(map[bool]string{false: "discard response", true: "decode response"}[decode], func(t *testing.T) {
			body := &interruptedResponseBody{Reader: strings.NewReader(`{}`)}
			d := &Driver{HTTP: &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body, Header: http.Header{}}, nil
			})}}
			target := sandbox.Target{Endpoint: "https://sandbox.example"}
			var out any
			if decode {
				out = &map[string]any{}
			}
			err := d.do(context.Background(), target, http.MethodPost, "/v3/sandboxes", nil, nil, out)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("expected response read error, got %v", err)
			}
			if !body.closed {
				t.Fatal("response body was not closed")
			}
		})
	}
}

type responseTransport func(*http.Request) (*http.Response, error)

func (f responseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type interruptedResponseBody struct {
	*strings.Reader
	closed bool
}

func (b *interruptedResponseBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (b *interruptedResponseBody) Close() error {
	b.closed = true
	return nil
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
	const key = "sandbox-private-api-key-0001"
	recorder := &failureRecorder{}
	d := &Driver{Templates: recorder}
	cause := errors.New("build failed with credential " + key)
	err := d.recordFailure(context.Background(), sandbox.Target{APIKey: key}, sandbox.Template{Name: "tpl-test"}, cause)
	if !errors.Is(err, cause) || strings.Contains(err.Error(), key) {
		t.Fatalf("expected redacted error preserving cause, got %v", err)
	}
	if recorder.got.Status != "failed" || !strings.Contains(recorder.got.Error, "[redacted]") || strings.Contains(recorder.got.Error, key) {
		t.Fatalf("recorded unredacted or incorrect failure: %+v", recorder.got)
	}
}

type failureRecorder struct{ got sandbox.Template }

func (r *failureRecorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.got = tpl
	return nil
}
