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

// Exceeding cap releases the stream instead of buffering unbounded memory.
const maxPreambleBytes = 64 << 10

const (
	gateOpen     int32 = 0
	gateReleased int32 = 1
	gateTimedOut int32 = 2
)

// Single atomic state guarantees timeout cancel and preamble release have one winner — a released stream is never canceled.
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

// Returns true if the timer already won and canceled upstream — caller must NOT flush a truncated stream.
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

func slowStartError(status int) *modelgateway.Error {
	e := modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, status, context.DeadlineExceeded)
	e.SlowStart = true
	return e
}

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
			// Preamble-only EOF (no content, no terminal event) fails over as retryable before writing bytes.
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
