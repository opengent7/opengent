package sandboxtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type InterruptedBody struct {
	*strings.Reader
	Closed bool
}

func (b *InterruptedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (b *InterruptedBody) Close() error {
	b.Closed = true
	return nil
}

type FailureRecorder struct {
	Got sandbox.Template
}

func (r *FailureRecorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.Got = tpl
	return nil
}

func AssertResponseReadFailure(t *testing.T, call func(client *http.Client, target sandbox.Target, out any) error) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		decode bool
	}{
		{name: "discard response", decode: false},
		{name: "decode response", decode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &InterruptedBody{Reader: strings.NewReader(`{}`)}
			client := &http.Client{Transport: RoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body, Header: http.Header{}}, nil
			})}
			target := sandbox.Target{Endpoint: "https://sandbox.example"}
			var out any
			if tc.decode {
				out = &map[string]any{}
			}
			err := call(client, target, out)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("expected response read error, got %v", err)
			}
			if !body.Closed {
				t.Fatal("response body was not closed")
			}
		})
	}
}

func AssertRecordFailureRedactsAPIKey(t *testing.T, call func(ctx context.Context, recorder sandbox.TemplateRecorder, target sandbox.Target, cause error) error) {
	t.Helper()
	const key = "sandbox-private-api-key-0001" //nolint:gosec // synthetic test fixture key for redaction check
	recorder := &FailureRecorder{}
	cause := errors.New("build failed with credential " + key)
	err := call(context.Background(), recorder, sandbox.Target{APIKey: key}, cause)
	if !errors.Is(err, cause) || strings.Contains(err.Error(), key) {
		t.Fatalf("expected redacted error preserving cause, got %v", err)
	}
	if recorder.Got.Status != "failed" || !strings.Contains(recorder.Got.Error, "[redacted]") || strings.Contains(recorder.Got.Error, key) {
		t.Fatalf("recorded unredacted or incorrect failure: %+v", recorder.Got)
	}
}

func AssertCheckDoesNotEchoAPIKey(
	t *testing.T,
	options map[string]string,
	formatBody func(status int, quotedMsg string) string,
	newDriver func(client *http.Client) sandbox.Driver,
) {
	t.Helper()
	const key = "sk-REDLINE-sandbox-api-key-0001" //nolint:gosec // synthetic test fixture key for redaction check
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var seen []string
			for _, v := range r.Header {
				seen = append(seen, v...)
			}
			msg, _ := json.Marshal("rejected credential " + strings.Join(seen, " "))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, formatBody(status, string(msg)))
		}))
		d := newDriver(srv.Client())
		res := d.Check(context.Background(), sandbox.Target{ID: "tgt_1", Endpoint: srv.URL, APIKey: key, Options: options})
		srv.Close()
		if res.OK() || strings.Contains(fmt.Sprint(res), key) {
			t.Fatalf("HTTP %d: %+v", status, res)
		}
	}
}
