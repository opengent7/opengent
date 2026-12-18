package handler

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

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
	return gen.StreamEvents200TexteventStreamResponse{
		Body:    pr,
		Headers: gen.StreamEvents200ResponseHeaders{CacheControl: ptr("no-cache"), XAccelBuffering: ptr("no")},
	}, nil
}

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
