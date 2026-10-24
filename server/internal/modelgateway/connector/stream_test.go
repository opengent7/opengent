package connector

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// leavingClient disconnects once the reply written to it contains at: its request's ctx is cancelled and
// later writes fail, as on a closed connection.
type leavingClient struct {
	*httptest.ResponseRecorder
	at     string
	cancel context.CancelFunc
	gone   bool
}

func (c *leavingClient) Write(b []byte) (int, error) {
	if c.gone {
		return 0, errors.New("client connection closed")
	}
	n, err := c.ResponseRecorder.Write(b)
	if strings.Contains(c.Body.String(), c.at) {
		c.gone = true
		c.cancel()
	}
	return n, err
}

// TestConnectorClientLeavesAfterTheReplysEnd: an external connector copies streams through the native data
// channel, so a client that leaves once response.completed reached it (the backend's [DONE] / EOF not yet
// read) had the whole reply — succeeded, usage complete — and one that leaves before it is a client abort.
func TestConnectorClientLeavesAfterTheReplysEnd(t *testing.T) {
	head := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_C\",\"model\":\"m\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_ANSWER\"}\n\n"
	whole := head + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_C\",\"model\":\"m\"," +
		"\"usage\":{\"input_tokens\":9,\"output_tokens\":4}}}\n\n"
	for _, tc := range []struct {
		name     string
		sent     string
		class    modelgateway.ErrorClass
		complete bool
	}{
		{"after response.completed", whole, "", true},
		{"before response.completed", head, modelgateway.ErrorClientAborted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.sent)
				w.(http.Flusher).Flush()
				select { // the backend's own [DONE] and EOF only come after the client is gone
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
				}
			}))
			defer srv.Close()
			base, _ := url.Parse(srv.URL)
			c := New(Backend{PluginKey: "test-backend", Version: "1.0.0", Protocols: wire.Protocols(), AuthHeader: native.HeaderAuthorization}, Options{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &leavingClient{ResponseRecorder: httptest.NewRecorder(), at: tc.sent, cancel: cancel}
			res, err := c.Call(ctx, modelgateway.CallRequest{
				Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Responses, Model: "m", Credential: modelgateway.Credential{Value: "k"}},
				Protocol: wire.Responses, Path: "v1/responses", Body: []byte(`{"model":"m","stream":true,"input":"SECRET_PROMPT"}`),
				Meta: meter.RequestMeta{Model: "m", Stream: true},
			}, w)
			if modelgateway.Classify(err) != tc.class || res.Complete != tc.complete || !res.Wrote || res.Usage.ResponseID != "resp_C" {
				t.Fatalf("result %+v, error %v", res, err)
			}
			if tc.complete && (res.Usage.Input != 9 || res.Usage.Output != 4) {
				t.Fatalf("usage %+v", res.Usage)
			}
		})
	}
}
