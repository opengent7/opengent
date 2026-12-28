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

func TestClassifyErrorMagpie36f6Alignments(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		body           string
		wantClass      modelgateway.ErrorClass
		wantQuota      bool
		wantModelScope bool
	}{
		{
			name:      "concurrent limit 429 is rate limit not quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"type":"rate_limit_error","message":"Too many concurrent requests, concurrency limit reached"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: false,
		},
		{
			name:      "concurrent limit 403 is rate limit not auth or quota",
			status:    http.StatusForbidden,
			body:      `{"error":{"message":"Maximum concurrent requests exceeded"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: false,
		},
		{
			name:      "high demand is transient overload not quota",
			status:    http.StatusServiceUnavailable,
			body:      `{"error":{"message":"We are experiencing high demand right now, please retry"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "high demand alongside insufficient balance still counts as quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"message":"Insufficient balance during high demand"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "astron points exhausted is quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"message":"Astron points exhausted"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "copilot 402 is quota exhausted",
			status:    http.StatusPaymentRequired,
			body:      `{"error":{"message":"payment required"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "nvidia safety screening 400 is retryable refusal",
			status:    http.StatusBadRequest,
			body:      `{"error":{"message":"Request blocked by content safety screening"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "sensetime 100041 is retryable refusal",
			status:    http.StatusBadRequest,
			body:      `{"error":{"code":"100041","message":"rejected"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "oauth token revoked is auth error",
			status:    http.StatusUnauthorized,
			body:      `{"error":{"message":"token_revoked"}}`,
			wantClass: modelgateway.ErrorAuth,
			wantQuota: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyError(tc.status, []byte(tc.body))
			if got.class != tc.wantClass || got.quotaExhausted != tc.wantQuota || got.modelScoped != tc.wantModelScope {
				t.Fatalf("got class=%s quota=%v modelScoped=%v; want class=%s quota=%v modelScoped=%v",
					got.class, got.quotaExhausted, got.modelScoped, tc.wantClass, tc.wantQuota, tc.wantModelScope)
			}
		})
	}
}
