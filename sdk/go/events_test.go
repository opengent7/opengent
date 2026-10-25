package opengent

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStreamEventsBacksOffAfterEOF(t *testing.T) {
	for _, body := range []string{"", "event: instance.updated\ndata: {}\n\n"} {
		name := "empty stream"
		if body != "" {
			name = "after event"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var calls []time.Time
			c, err := New(Options{
				BaseURL: "https://platform.example",
				HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
					calls = append(calls, time.Now())
					if len(calls) == 2 {
						cancel()
					}
					return &http.Response{
						StatusCode: http.StatusOK, Header: make(http.Header),
						Body: io.NopCloser(strings.NewReader(body)),
					}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			const delay = 20 * time.Millisecond
			for _, err := range c.StreamEvents(ctx, StreamOptions{MaxRetryDelay: delay}) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(calls) != 2 {
				t.Fatalf("requests = %d, want 2", len(calls))
			}
			if elapsed := calls[1].Sub(calls[0]); elapsed < delay {
				t.Fatalf("reconnected after %s, want at least %s", elapsed, delay)
			}
		})
	}
}
