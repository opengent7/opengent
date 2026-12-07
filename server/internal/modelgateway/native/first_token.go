package native

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// maxPreambleBytes caps how much SSE preamble (events before the first content delta)
// is held back while FirstTokenTimeout is armed (D-124). Once exceeded, we release the
// stream rather than buffering unbounded memory.
const maxPreambleBytes = 64 << 10

const (
	gateOpen     int32 = 0
	gateReleased int32 = 1
	gateTimedOut int32 = 2
)

// firstTokenGate arms a timer before an upstream streaming request starts and disarms it
// once the first content delta (text, reasoning, or tool call) arrives (D-124).
// A single atomic state guarantees that timeout cancellation and preamble release have
// strictly one winner — a released stream can never be canceled later by the timer.
type firstTokenGate struct {
	timer *time.Timer
	state atomic.Int32
}

func startFirstTokenGate(timeout time.Duration, cancel context.CancelFunc) *firstTokenGate {
	if timeout <= 0 {
		return nil
	}
	g := &firstTokenGate{}
	g.timer = time.AfterFunc(timeout, func() {
		if g.state.CompareAndSwap(gateOpen, gateTimedOut) {
			cancel()
		}
	})
	return g
}

func (g *firstTokenGate) stop() {
	if g != nil && g.timer != nil {
		g.state.CompareAndSwap(gateOpen, gateReleased)
		g.timer.Stop()
	}
}

// disarm transitions the gate from open to released and reports true if the timer had ALREADY
// won and canceled the upstream request — in which case we must NOT flush a truncated stream.
func (g *firstTokenGate) disarm() bool {
	if g == nil || g.timer == nil {
		return false
	}
	if g.state.CompareAndSwap(gateOpen, gateReleased) {
		g.timer.Stop()
		return false
	}
	return g.state.Load() == gateTimedOut
}

func (g *firstTokenGate) expired() bool {
	return g != nil && g.state.Load() == gateTimedOut
}

// slowStartError builds the retryable SlowStart error returned when FirstTokenTimeout
// expires before any content delta is emitted (Wrote stays false so Dispatch fails over).
func slowStartError(status int) *modelgateway.Error {
	e := modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, status, context.DeadlineExceeded)
	e.SlowStart = true
	return e
}

// holdUntilFirstContent buffers SSE preamble events (such as message_start / response.created)
// until the first content delta arrives, the stream ends, maxPreambleBytes is reached, or the
// first-token timer expires (D-124). Returns the buffered bytes to replay to the client and the
// timestamp when content was first observed.
func holdUntilFirstContent(
	parentCtx context.Context,
	gate *firstTokenGate,
	proto wire.Protocol,
	status int,
	initial []byte,
	body io.Reader,
) ([]byte, time.Time, error) {
	if gate == nil {
		return initial, time.Time{}, nil
	}
	defer gate.stop()

	probe := meter.NewSniffer(proto, "text/event-stream")
	var preamble bytes.Buffer
	release := func() ([]byte, time.Time, error) {
		if gate.disarm() {
			clear(preamble.Bytes())
			return nil, time.Time{}, slowStartError(status)
		}
		return preamble.Bytes(), probe.FirstContentAt(), nil
	}
	if len(initial) > 0 {
		_, _ = probe.Write(initial)
		_, _ = preamble.Write(initial)
		if probe.FailedSoFar() {
			clear(preamble.Bytes())
			return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, status, nil)
		}
		if probe.HasContent() || probe.EndedSoFar() || preamble.Len() >= maxPreambleBytes {
			return release()
		}
	}

	chunk := make([]byte, 4096)
	for {
		n, err := body.Read(chunk)
		if n > 0 {
			_, _ = probe.Write(chunk[:n])
			_, _ = preamble.Write(chunk[:n])
			if probe.FailedSoFar() {
				clear(preamble.Bytes())
				return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, status, nil)
			}
			if probe.HasContent() || probe.EndedSoFar() || preamble.Len() >= maxPreambleBytes {
				return release()
			}
		}
		if err == io.EOF {
			// Finalize the sniffer ONLY at EOF so fragmented SSE lines are never discarded mid-stream.
			if probe.Failed() {
				clear(preamble.Bytes())
				return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, status, nil)
			}
			// EOF after preamble alone (no content and no terminal completion event) is an empty/aborted
			// pre-first-byte response; return a retryable upstream error so Dispatch fails over cleanly.
			if !probe.HasContent() && !probe.Whole() {
				clear(preamble.Bytes())
				return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, status, nil)
			}
			return release()
		}
		if err != nil {
			clear(preamble.Bytes())
			if gate.expired() {
				return nil, time.Time{}, slowStartError(status)
			}
			if parentCtx.Err() != nil {
				return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorClientAborted, status, parentCtx.Err())
			}
			return nil, time.Time{}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, status, err)
		}
	}
}
