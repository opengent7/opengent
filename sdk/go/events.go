package opengent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Event struct {
	ID   string
	Type string
	Data map[string]any
}

type StreamOptions struct {
	Scope         string
	LastEventID   string
	MaxRetryDelay time.Duration
}

func (c *Client) StreamEvents(ctx context.Context, o StreamOptions) iter.Seq2[Event, error] {
	if o.Scope == "" {
		o.Scope = "mine"
	}
	if o.MaxRetryDelay <= 0 {
		o.MaxRetryDelay = 30 * time.Second
	}
	hc := *c.http
	hc.Timeout = 0
	return func(yield func(Event, error) bool) {
		initialDelay := min(o.MaxRetryDelay, 500*time.Millisecond)
		lastID, delay := o.LastEventID, initialDelay
		backoff := func() bool {
			if sleep(ctx, jitterDuration(delay)) != nil {
				return false
			}
			delay += min(delay, o.MaxRetryDelay-delay)
			return true
		}
		for ctx.Err() == nil {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				c.baseURL+APIPrefix+"/events/stream?"+url.Values{"scope": {o.Scope}}.Encode(), nil)
			if err != nil {
				yield(Event{}, err)
				return
			}
			req.Header.Set("Accept", "text/event-stream")
			if lastID != "" {
				req.Header.Set("Last-Event-ID", lastID)
			}
			resp, err := hc.Do(req)
			if err != nil {
				if !backoff() {
					return
				}
				continue
			}
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
				_ = resp.Body.Close()
				if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
					yield(Event{}, newAPIError(resp, body))
					return
				}
				if !backoff() {
					return
				}
				continue
			}
			if !isEventStream(resp) {
				_ = resp.Body.Close()
				if !backoff() {
					return
				}
				continue
			}
			connectedAt := time.Now()
			receivedEvent := false
			stop := false
			for e := range parseSSE(resp.Body) {
				receivedEvent = true
				if e.ID != "" {
					lastID = e.ID
				}
				if !yield(e, nil) {
					stop = true
					break
				}
			}
			_ = resp.Body.Close()
			if stop {
				return
			}
			elapsed := time.Since(connectedAt)
			if receivedEvent || elapsed >= initialDelay {
				delay = initialDelay
				if elapsed >= initialDelay {
					continue
				}
				if sleep(ctx, initialDelay) != nil {
					return
				}
				continue
			}
			if !backoff() {
				return
			}
		}
	}
}

func isEventStream(resp *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && strings.EqualFold(mediaType, "text/event-stream")
}

func parseSSE(r io.Reader) iter.Seq[Event] {
	return func(yield func(Event) bool) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		var id, typ string
		var data []string
		for sc.Scan() {
			line := strings.TrimSuffix(sc.Text(), "\r")
			if line == "" {
				if typ != "" && len(data) > 0 {
					e := Event{ID: id, Type: typ, Data: map[string]any{}}
					_ = json.Unmarshal([]byte(strings.Join(data, "\n")), &e.Data)
					if !yield(e) {
						return
					}
				}
				id, typ, data = "", "", nil
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				typ = value
			case "data":
				data = append(data, value)
			}
		}
	}
}
