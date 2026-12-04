package translate

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/loopguard"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	// MaxStreamContinuations caps how many prefill continuation rounds may follow an
	// interrupted translated stream within the same upstream account (D-122).
	MaxStreamContinuations = 2
	// MaxContinuationInputTokens caps the prompt token budget above which stream
	// interruption continuation is skipped to avoid excessive token spend (D-122).
	MaxContinuationInputTokens = 128_000
	// maxOverlapCheck caps how many trailing bytes of accumulated text are checked for
	// echo overlap at the start of a continuation round.
	maxOverlapCheck = 64
)

// SupportsPrefill reports whether an upstream protocol + model + host pair supports
// assistant-message prefill continuation cleanly (D-122 capability table).
func SupportsPrefill(proto wire.Protocol, model, host string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	h := strings.ToLower(strings.TrimSpace(host))
	switch proto {
	case wire.Anthropic:
		// Claude 3.x / 4.0-4.5 support assistant prefill; 4.6+ removed prefill on official Anthropic.
		if !strings.Contains(m, "claude") {
			return false
		}
		if strings.Contains(m, "4-6") || strings.Contains(m, "4.6") {
			return false
		}
		return true
	case wire.Chat:
		// OpenAI official API does not support assistant-prefix continuation; DeepSeek, Qwen,
		// Moonshot/Kimi, GLM and MiniMax accept trailing assistant prefill messages.
		if h == "api.openai.com" {
			return false
		}
		for _, prefix := range []string{"deepseek", "qwen", "kimi", "moonshot", "glm", "minimax"} {
			if strings.Contains(m, prefix) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// WithPrefill returns a shallow copy of r whose Messages end with an assistant message
// holding partialText, for bounded stream-interruption continuation (D-122).
func WithPrefill(r *Request, partialText string) *Request {
	cp := *r
	msgs := make([]Message, len(r.Messages)+1)
	copy(msgs, r.Messages)
	msgs[len(r.Messages)] = Message{
		Role:  "assistant",
		Parts: []Part{{Kind: Text, Text: partialText}},
	}
	cp.Messages = msgs
	return &cp
}

// StreamContinued translates an upstream SSE stream to the client just like Stream, and when
// the upstream stream drops mid-text without tool calls or upstream error events, calls
// resume(partialText) up to MaxStreamContinuations times on the same account to finish the
// reply seamlessly on the open client SSE stream (D-122).
func StreamContinued(
	client, upstream wire.Protocol,
	r *Request,
	first io.Reader,
	w http.ResponseWriter,
	opt Options,
	resume func(partialText string) (io.Reader, error),
) (Outcome, error) {
	clk := opt.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	gap := opt.KeepaliveGap
	if gap <= 0 {
		gap = time.Second
	}
	sw := wire.NewSSEWriter(w, clk)
	enc := encoderFor(client, sw, r, clk)
	var lg *loopguard.Guard
	if opt.LoopGuard {
		lg = loopguard.New()
	}

	var col collector
	var acc strings.Builder
	hasToolCall := false
	looped := false

	runRound := func(body io.Reader, round int) (ended, failed bool, readErr error) {
		dec := decoderFor(upstream)
		stripCheck := round > 0
		emit := func(ev Event) {
			if looped {
				return
			}
			if round > 0 && ev.Kind == KStart {
				// Client stream already started in round 0.
				return
			}
			if ev.Kind == KToolStart || ev.Kind == KToolArgs {
				hasToolCall = true
			}
			if stripCheck && ev.Kind == KText && ev.Text != "" {
				stripCheck = false
				ev.Text = trimContinuationOverlap(acc.String(), ev.Text)
				if ev.Text == "" {
					return
				}
			}
			if lg != nil {
				switch ev.Kind {
				case KThink:
					if lg.FeedThink(ev.Text) {
						looped = true
						return
					}
				case KText:
					if lg.FeedText(ev.Text) {
						looped = true
						return
					}
				}
			}
			switch ev.Kind {
			case KText:
				acc.WriteString(ev.Text)
			case KStop:
				ended = ended || stopEnds(upstream)
			case KError:
				ended, failed = true, true
			}
			col.add(ev)
			enc.event(ev)
		}
		alive := func() {
			if sw.Quiet() >= gap {
				enc.keepalive()
			}
		}
		readErr = wire.ReadSSEAlive(body, func(_, data string) error {
			if upstreamEnds(upstream, data) {
				ended = true
			}
			if derr := dec(data, emit); derr != nil {
				return derr
			}
			if looped {
				return ErrLoopDetected
			}
			return nil
		}, alive)
		return ended, failed, readErr
	}

	ended, failed, err := runRound(first, 0)
	for round := 1; round <= MaxStreamContinuations; round++ {
		if errors.Is(err, ErrLoopDetected) || failed || (err == nil && ended) {
			break
		}
		if resume == nil || hasToolCall || acc.Len() == 0 {
			break
		}
		nextBody, rerr := resume(acc.String())
		if rerr != nil {
			break
		}
		ended, failed, err = runRound(nextBody, round)
	}

	out := Outcome{
		Ended:  ended,
		Failed: failed,
		Said:   saidAnything(col.res.Parts),
	}
	switch {
	case errors.Is(err, ErrLoopDetected):
		out.Failed = true
		enc.event(Event{Kind: KError, Text: loopDetectedText})
		return out, ErrLoopDetected
	case err != nil:
		if !out.Failed {
			enc.event(Event{Kind: KError})
		}
		return out, err
	case out.Failed:
		return out, ErrUpstreamFailed
	case !out.Ended:
		enc.event(Event{Kind: KError})
		return out, ErrEndedShort
	}
	enc.finish()
	return out, nil
}

// trimContinuationOverlap removes any suffix of prev that was echoed as a prefix of next
// (up to maxOverlapCheck bytes), preventing duplicate words at the continuation seam.
func trimContinuationOverlap(prev, next string) string {
	limit := min(len(prev), len(next), maxOverlapCheck)
	for k := limit; k >= 4; k-- {
		if prev[len(prev)-k:] == next[:k] {
			return next[k:]
		}
	}
	return next
}
