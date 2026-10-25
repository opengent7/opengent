package handler

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// EventService 是事件流接口依赖的用例。
type EventService interface {
	Open(ctx context.Context, scope, lastEventID string) (*service.EventStream, error)
}

// heartbeatInterval 是事件流空闲时发送心跳注释的间隔，防止中间代理断开空闲连接。
const heartbeatInterval = 15 * time.Second

// StreamEvents 以 SSE 推送实例事件。鉴权与续传位置的校验在打开时完成，错误按普通 JSON 错误返回；
// 之后由后台 goroutine 写入管道，客户端断开时（写入失败或请求 ctx 结束）退出。
func (a *API) StreamEvents(ctx context.Context, req gen.StreamEventsRequestObject) (gen.StreamEventsResponseObject, error) {
	last := deref(req.Params.LastEventID)
	if last == "" {
		last = deref(req.Params.LastEventId)
	}
	st, err := a.Events.Open(ctx, string(deref(req.Params.Scope)), last)
	if err != nil {
		return nil, err
	}
	pr, pw, closeStream := newStreamPipe(ctx)
	go func() {
		defer closeStream()
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		// 先写一行注释，使响应头立即发出。
		if _, err := io.WriteString(pw, ": connected\n\n"); err != nil {
			return
		}
		beat := func() error {
			_, err := io.WriteString(pw, ": heartbeat\n\n")
			return err
		}
		for {
			e, ok := st.Next(ctx, ticker.C, beat)
			if !ok {
				break
			}
			var frame string
			if e.Seq > 0 {
				frame = fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, e.Data)
			} else {
				frame = fmt.Sprintf("event: %s\ndata: %s\n\n", e.Type, e.Data)
			}
			if _, err := io.WriteString(pw, frame); err != nil {
				break
			}
		}
	}()
	noCache, noBuffer := "no-cache", "no"
	return gen.StreamEvents200TexteventStreamResponse{
		Body:    pr,
		Headers: gen.StreamEvents200ResponseHeaders{CacheControl: &noCache, XAccelBuffering: &noBuffer},
	}, nil
}

// newStreamPipe 让请求取消也能解除阻塞的管道写入；仅在发送循环里检查 ctx 无法覆盖慢客户端。
// 调用者必须在生产者退出时调用 closeStream，避免请求结束前一直保留取消回调。
func newStreamPipe(ctx context.Context) (reader *io.PipeReader, writer *io.PipeWriter, closeStream func()) {
	reader, writer = io.Pipe()
	closeWriter := func() {
		_ = writer.Close() // io.PipeWriter.Close 总是返回 nil。
	}
	stop := context.AfterFunc(ctx, closeWriter)
	return reader, writer, func() {
		stop()
		closeWriter()
	}
}
