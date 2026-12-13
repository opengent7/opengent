package gateway

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

// TestModelGatewayAttemptLedgerDifferentialModel verifies Track C3 Model #3:
// across randomized upstream failures, mid-stream aborts after first byte, and
// attempt-ledger persistence failures, the ModelGateway MUST satisfy all 3 invariants:
//  1. No upstream call without a persisted dispatching attempt record.
//  2. No retry/failover after the first byte has been written to the client.
//  3. Exactly one terminal ModelRequestEvent settled per request, with superseded attempts closed once.
func TestModelGatewayAttemptLedgerDifferentialModel(t *testing.T) {
	proptest.Check(t, 45, func(t *testing.T, g *proptest.Gen) {
		// Randomly pick upstream behavior for attempt #1 and attempt #2:
		// 0 = 200 OK JSON, 1 = 503 pre-first-byte error (retryable), 2 = 200 partial stream abort (Wrote=true, non-retryable).
		mode1 := g.Int(0, 2)
		mode2 := g.Int(0, 2)
		// Optionally inject StartAttempt persistence failure on attempt 1 or 2 (0 = none).
		failStartAt := g.Int(0, 2)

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
				// Abruptly terminate stream without message_stop (mid-stream abort after first byte).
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

		// Invariant 1: NEVER invoke an upstream without a prior persisted StartAttempt.
		if called > len(started) {
			t.Fatalf("INVARIANT 1 VIOLATED: upstreamCalls=%d > startedAttempts=%d (mode1=%d mode2=%d failStartAt=%d)",
				called, len(started), mode1, mode2, failStartAt)
		}
		if failStartAt == 1 && called != 0 {
			t.Fatalf("INVARIANT 1 VIOLATED: StartAttempt failed on attempt 1 yet upstream was called %d times", called)
		}

		// Invariant 2: NEVER retry/failover after first byte was written to the client.
		if callsAfterFirstByte.Load() != 0 {
			t.Fatalf("INVARIANT 2 VIOLATED: %d upstream call(s) dispatched after first byte sent (mode1=%d mode2=%d)",
				callsAfterFirstByte.Load(), mode1, mode2)
		}

		// Invariant 3: Exactly one terminal ModelRequestEvent settled, and no duplicate FinishAttempt IDs.
		var evs []ModelRequestEvent
		deadline := time.After(2 * time.Second)
	drainLoop:
		for {
			select {
			case ev := <-sink.events:
				evs = append(evs, ev)
				if len(evs) > 1 {
					break drainLoop
				}
			case <-time.After(15 * time.Millisecond):
				if len(evs) >= 1 {
					break drainLoop
				}
			case <-deadline:
				break drainLoop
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

func boolJSON(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
