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
		contentType   string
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
		{name: "established event stream", body: "event: instance.updated\ndata: {}\n\n", hold: time.Second, healthy: true},
		{name: "immediate comment-only EOF", body: ": connected\n\n"},
		{name: "immediate partial line", body: ":"},
		{name: "non-SSE HTML 200", contentType: "text/html; charset=utf-8", body: "<html>login</html>"},
		{name: "established heartbeat stream", body: ": heartbeat\n\n", hold: time.Second, healthy: true},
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
						header := http.Header{"Content-Type": []string{"text/event-stream"}}
						if len(calls) == 3 {
							body = &delayedEventReader{Reader: strings.NewReader(tt.body), delay: tt.hold}
							if tt.contentType != "" {
								header.Set("Content-Type", tt.contentType)
							}
						}
						if len(calls) == 5 {
							cancel()
						}
						return &http.Response{
							StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(body),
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
				baseGaps := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}
				if tt.wantGaps != nil {
					baseGaps = tt.wantGaps
				}
				minGaps := make([]time.Duration, len(baseGaps))
				maxGaps := make([]time.Duration, len(baseGaps))
				for i, d := range baseGaps {
					minGaps[i] = d / 2
					maxGaps[i] = d
				}
				if tt.healthy {
					gap := tt.hold
					if gap < 500*time.Millisecond {
						gap += 500 * time.Millisecond
					}
					minGaps[2], maxGaps[2] = gap, gap
					minGaps[3], maxGaps[3] = 250*time.Millisecond, 500*time.Millisecond
				} else {
					minGaps[2] += tt.hold
					maxGaps[2] += tt.hold
				}
				for i := range baseGaps {
					if got := calls[i+1].Sub(calls[i]); got < minGaps[i] || got > maxGaps[i] {
						t.Errorf("reconnect %d delay = %s, want [%s, %s]", i+1, got, minGaps[i], maxGaps[i])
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
