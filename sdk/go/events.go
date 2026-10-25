package opengent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Event 是事件流中的一个事件（GET /events/stream，见 docs/runtime/spec-instance-state-machine.md"事件流"）。
type Event struct {
	// ID 是续传位置；resync 事件没有 ID。
	ID string
	// Type 是 instance.updated、operation.updated 或 resync。
	Type string
	// Data 是服务端事件的 JSON 对象，由事件类型决定字段。
	Data map[string]any
}

// StreamOptions 是 StreamEvents 的参数。
type StreamOptions struct {
	// Scope 是 mine（默认）或 tenant。
	Scope string
	// LastEventID 从该位置之后续传。
	LastEventID string
	// MaxRetryDelay 是断线重连的最大间隔，默认 30 秒。
	MaxRetryDelay time.Duration
}

// StreamEvents 订阅实例事件：断线后自动重连并用 Last-Event-ID 续传；收到 resync 时应重新拉取列表。认证或权限错误
// （4xx，429 除外）不重连，产出 (Event{}, *APIError) 后结束。取消 ctx 结束订阅。
//
//	for e, err := range c.StreamEvents(ctx, opengent.StreamOptions{}) { … }
func (c *Client) StreamEvents(ctx context.Context, o StreamOptions) iter.Seq2[Event, error] {
	if o.Scope == "" {
		o.Scope = "mine"
	}
	if o.MaxRetryDelay <= 0 {
		o.MaxRetryDelay = 30 * time.Second
	}
	// 事件流是长连接，不使用整体超时。
	hc := *c.http
	hc.Timeout = 0
	return func(yield func(Event, error) bool) {
		initialDelay := min(o.MaxRetryDelay, 500*time.Millisecond)
		lastID, delay := o.LastEventID, initialDelay
		backoff := func() bool {
			if sleep(ctx, delay) != nil {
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
			connectedAt := time.Now()
			body := &eventStreamReader{Reader: resp.Body}
			stop := false
			for e := range parseSSE(body) {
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
			// 心跳或稳定保持的安静连接也表示健康；仅瞬间关闭的空流继续退避。
			if body.received || time.Since(connectedAt) >= initialDelay {
				delay = initialDelay
				continue
			}
			if !backoff() {
				return
			}
		}
	}
}

type eventStreamReader struct {
	io.Reader
	received bool
}

func (r *eventStreamReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.received = r.received || n > 0
	return n, err
}

// parseSSE 解析 text/event-stream：忽略注释（心跳），按空行分隔事件。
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
