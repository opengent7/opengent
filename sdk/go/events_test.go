package opengent

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamEventsReconnectBackoff(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		body          string
		hold          time.Duration
		healthy       bool
		maxRetryDelay time.Duration
		wantGaps      []time.Duration
	}{
		{name: "immediate empty EOF"},
		{name: "short quiet stream", hold: 250 * time.Millisecond},
		{
			name: "retry cap below initial delay", maxRetryDelay: 20 * time.Millisecond,
			wantGaps: []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond},
		},
		{name: "event", body: "event: instance.updated\ndata: {}\n\n", healthy: true},
		{name: "heartbeat", body: ": heartbeat\n\n", healthy: true},
		{name: "partial line", body: ":", healthy: true},
		{name: "quiet established stream", hold: time.Second, healthy: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				var calls []time.Time
				c, err := New(Options{
					BaseURL: "https://platform.example",
					HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
						calls = append(calls, time.Now())
						var body io.Reader = strings.NewReader("")
						// Build up backoff before a healthy stream, then verify the next
						// empty stream uses the initial delay again.
						if len(calls) == 3 {
							body = &delayedEventReader{Reader: strings.NewReader(tt.body), delay: tt.hold}
						}
						if len(calls) == 5 {
							cancel()
						}
						return &http.Response{
							StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(body),
						}, nil
					})},
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, err := range c.StreamEvents(ctx, StreamOptions{MaxRetryDelay: tt.maxRetryDelay}) {
					if err != nil {
						t.Fatal(err)
					}
				}
				if len(calls) != 5 {
					t.Fatalf("requests = %d, want 5", len(calls))
				}
				wantGaps := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}
				if tt.wantGaps != nil {
					wantGaps = tt.wantGaps
				}
				if tt.healthy {
					wantGaps[2], wantGaps[3] = tt.hold, 500*time.Millisecond
				} else {
					wantGaps[2] += tt.hold
				}
				for i, want := range wantGaps {
					if got := calls[i+1].Sub(calls[i]); got != want {
						t.Errorf("reconnect %d delay = %s, want %s", i+1, got, want)
					}
				}
			})
		})
	}
}

type delayedEventReader struct {
	io.Reader
	delay time.Duration
}

func (r *delayedEventReader) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	r.delay = 0
	return r.Reader.Read(p)
}
