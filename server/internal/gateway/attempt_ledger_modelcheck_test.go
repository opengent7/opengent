package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelGatewayAttemptLedgerDifferentialModel(t *testing.T) {
	t.Parallel()
	for mode1 := range 3 {
		for mode2 := range 3 {
			for failStartAt := range 3 {
				t.Run(fmt.Sprintf("m1_%d_m2_%d_fail_%d", mode1, mode2, failStartAt), func(t *testing.T) {
					t.Parallel()
					var upstreamCalls atomic.Int32
					var firstByteWritten atomic.Bool
					var callsAfterFirstByte atomic.Int32

					e, attempts, sink := attemptEnv(t, func(w http.ResponseWriter, _ *http.Request) {
						if firstByteWritten.Load() {
							callsAfterFirstByte.Add(1)
						}
						callNo := int(upstreamCalls.Add(1))
						mode := mode1
						if callNo >= 2 {
							mode = mode2
						}
						switch mode {
						case 0:
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusOK)
							firstByteWritten.Store(true)
							_, _ = w.Write([]byte(`{"id":"msg_ok","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`))
						case 1:
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusServiceUnavailable)
							_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))
						case 2:
							w.Header().Set("Content-Type", "text/event-stream")
							w.WriteHeader(http.StatusOK)
							firstByteWritten.Store(true)
							_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_p\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n"))
							if fl, ok := w.(http.Flusher); ok {
								fl.Flush()
							}
							panic(http.ErrAbortHandler)
						}
					})
					e.proxy.ModelGateway.MaxAttempts = 2
					if failStartAt > 0 {
						attempts.startErr = errors.New("db unavailable")
						attempts.failAt = failStartAt
					}

					body := `{"model":"claude-sonnet-4-5","max_tokens":16,"stream":` + boolJSON(mode1 == 2 || mode2 == 2) + `,"messages":[{"role":"user","content":"hi"}]}`
					_, _ = mgPost(t, e, "/m/anthropic/v1/messages", body)

					started, finished := attempts.snapshot()
					called := int(upstreamCalls.Load())

					if called > len(started) {
						t.Fatalf("INVARIANT 1 VIOLATED: upstreamCalls=%d > startedAttempts=%d (mode1=%d mode2=%d failStartAt=%d)",
							called, len(started), mode1, mode2, failStartAt)
					}
					if failStartAt == 1 && called != 0 {
						t.Fatalf("INVARIANT 1 VIOLATED: StartAttempt failed on attempt 1 yet upstream was called %d times", called)
					}

					if callsAfterFirstByte.Load() != 0 {
						t.Fatalf("INVARIANT 2 VIOLATED: %d upstream call(s) dispatched after first byte sent (mode1=%d mode2=%d)",
							callsAfterFirstByte.Load(), mode1, mode2)
					}

					var evs []ModelRequestEvent
					select {
					case ev := <-sink.events:
						evs = append(evs, ev)
					case <-time.After(2 * time.Second):
					}
				drainExtra:
					for {
						select {
						case ev := <-sink.events:
							evs = append(evs, ev)
						default:
							break drainExtra
						}
					}
					if len(evs) != 1 {
						t.Fatalf("INVARIANT 3 VIOLATED: got %d terminal ModelRequestEvents, want exactly 1 (mode1=%d mode2=%d failStartAt=%d)",
							len(evs), mode1, mode2, failStartAt)
					}
					seenFin := map[string]bool{}
					for _, f := range finished {
						if seenFin[f.AttemptID] {
							t.Fatalf("INVARIANT 3 VIOLATED: attempt %s settled twice via FinishAttempt", f.AttemptID)
						}
						seenFin[f.AttemptID] = true
					}
					if evs[0].FinalAttempt != nil && seenFin[evs[0].FinalAttempt.AttemptID] {
						t.Fatalf("INVARIANT 3 VIOLATED: final attempt %s settled BOTH in FinishAttempt and terminal event", evs[0].FinalAttempt.AttemptID)
					}
				})
			}
		}
	}
}

func boolJSON(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
