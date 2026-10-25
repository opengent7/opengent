package native

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// delayedRequestTransport models a transport that receives response headers before
// consuming the request body; RoundTripper permits this ordering.
type delayedRequestTransport struct {
	body []byte
	err  error
}

func (tr *delayedRequestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := &delayedResponseBody{
		Reader:  strings.NewReader(responsesSSE),
		request: req.Body,
		consume: func(r io.Reader) {
			tr.body, tr.err = io.ReadAll(r)
		},
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
		Request:    req,
	}, nil
}

type delayedResponseBody struct {
	*strings.Reader
	request io.ReadCloser
	consume func(io.Reader)
}

func (b *delayedResponseBody) Read(p []byte) (int, error) {
	if b.request != nil {
		b.consume(b.request)
		if err := b.Close(); err != nil {
			return 0, err
		}
	}
	return b.Reader.Read(p)
}

func (b *delayedResponseBody) Close() error {
	if b.request == nil {
		return nil
	}
	err := b.request.Close()
	b.request = nil
	return err
}

func TestTranslatedRequestBodyRemainsValidAfterResponseHeaders(t *testing.T) {
	tr := &delayedRequestTransport{}
	p := New(Options{Client: &http.Client{Transport: tr}})
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL:  &url.URL{Scheme: "https", Host: "upstream.invalid"},
			Protocol: wire.Responses, Credential: modelgateway.Credential{Value: fakeKey},
		},
		Protocol: wire.Chat, Path: "v1/chat/completions",
		Body: []byte(`{"model":"test","messages":[{"role":"user","content":"test"}]}`),
	}, httptest.NewRecorder())
	if err != nil || !res.Complete {
		t.Fatalf("result=%+v, error=%v", res, err)
	}
	if tr.err != nil || !json.Valid(tr.body) || !strings.Contains(string(tr.body), `"model":"test"`) {
		t.Fatalf("request body was invalidated before the transport closed it (read error %v)", tr.err)
	}
}
