package native

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRetryAfterDurationBounds(t *testing.T) {
	maxSeconds := int64(math.MaxInt64) / int64(time.Second)
	for _, tc := range []struct {
		name   string
		value  string
		want   time.Duration
		header string
	}{
		{name: "normal", value: "7", want: 7 * time.Second, header: "7"},
		{name: "largest whole seconds", value: strconv.FormatInt(maxSeconds, 10), want: time.Duration(maxSeconds) * time.Second, header: strconv.FormatInt(maxSeconds, 10)},
		{name: "overflow", value: strconv.FormatInt(maxSeconds+1, 10), want: time.Duration(math.MaxInt64), header: strconv.FormatInt(maxSeconds+1, 10)},
		{name: "max integer", value: strconv.FormatInt(math.MaxInt64, 10), want: time.Duration(math.MaxInt64), header: strconv.FormatInt(maxSeconds+1, 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeUpstream(t, http.StatusTooManyRequests, "application/json", `{"error":{"type":"rate_limit_error"}}`, http.Header{"Retry-After": {tc.value}})
			p := New(Options{})
			_, err := p.Call(context.Background(), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Chat, ""), Path: "v1/chat/completions", Body: []byte(`{"model":"test"}`),
			}, httptest.NewRecorder())
			var e *modelgateway.Error
			if !errors.As(err, &e) || e.RetryAfter != tc.want {
				t.Fatalf("error=%+v; want retry=%v", err, tc.want)
			}
			w := httptest.NewRecorder()
			WriteError(w, wire.Chat, err)
			if got := w.Header().Get("Retry-After"); got != tc.header {
				t.Fatalf("retry-after=%q; want %q", got, tc.header)
			}
		})
	}
}
