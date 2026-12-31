package handler

import (
	"context"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

const defaultHeartbeatInterval = 15 * time.Second

var heartbeatIntervalNanos atomic.Int64

func init() {
	heartbeatIntervalNanos.Store(int64(defaultHeartbeatInterval))
}

func currentHeartbeatInterval() time.Duration {
	if d := time.Duration(heartbeatIntervalNanos.Load()); d > 0 {
		return d
	}
	return defaultHeartbeatInterval
}

func SetHeartbeatIntervalForTest(d time.Duration) func() {
	if d <= 0 {
		panic("handler: heartbeat interval must be positive")
	}
	prev := heartbeatIntervalNanos.Swap(int64(d))
	return func() {
		heartbeatIntervalNanos.Store(prev)
	}
}

func (a *API) StreamEvents(ctx context.Context, req gen.StreamEventsRequestObject) (gen.StreamEventsResponseObject, error) {
	last := deref(req.Params.LastEventID)
	if last == "" {
		last = deref(req.Params.LastEventId)
	}
	ctx, pr, pw, closeStream := newStreamPipe(ctx)
	st, err := a.Events.Open(ctx, string(deref(req.Params.Scope)), last)
	if err != nil {
		closeStream()
		return nil, err
	}
	go func() {
		defer closeStream()
		ticker := time.NewTicker(currentHeartbeatInterval())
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

type streamReader struct {
	*io.PipeReader
	cancel context.CancelFunc
}

// external: The generated SSE visitor closes the body on write failure before net/http cancels the request.
func (r *streamReader) Close() error {
	r.cancel()
	return r.PipeReader.Close()
}

func newStreamPipe(parent context.Context) (context.Context, io.ReadCloser, *io.PipeWriter, func()) {
	ctx, cancel := context.WithCancel(requestContext(parent))
	reader, writer := io.Pipe()
	closeWriter := func() {
		_ = writer.Close()
	}
	stop := context.AfterFunc(ctx, closeWriter)
	return ctx, &streamReader{reader, cancel}, writer, func() {
		stop()
		cancel()
		closeWriter()
	}
}
