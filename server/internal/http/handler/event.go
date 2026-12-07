package handler

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

type EventService interface {
	Open(ctx context.Context, scope, lastEventID string) (*service.EventStream, error)
}

const heartbeatInterval = 15 * time.Second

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

// 请求取消时关闭管道以解除慢客户端阻塞写入；生产者退出时须调用 closeStream 清理回调。
func newStreamPipe(ctx context.Context) (reader *io.PipeReader, writer *io.PipeWriter, closeStream func()) {
	reader, writer = io.Pipe()
	closeWriter := func() {
		_ = writer.Close()
	}
	stop := context.AfterFunc(ctx, closeWriter)
	return reader, writer, func() {
		stop()
		closeWriter()
	}
}
