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
	MaxStreamContinuations     = 2
	MaxContinuationInputTokens = 128_000
	maxOverlapCheck            = 64
	maxContinuationAccBytes    = 512 << 10
)

func SupportsPrefill(proto wire.Protocol, model, host string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	h := strings.ToLower(strings.TrimSpace(host))
	switch proto {
	case wire.Anthropic:
		// external: Claude 4.6+ removed trailing assistant prefill on official Anthropic.
		if !strings.Contains(m, "claude") {
			return false
		}
		if adaptiveOnly(m) || strings.Contains(m, "4-6") || strings.Contains(m, "4.6") {
			return false
		}
		return true
	case wire.Chat:
		// external: Official OpenAI rejects trailing assistant prefill, while DeepSeek/Qwen/Kimi/GLM/MiniMax accept it.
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

	var acc strings.Builder
	accOverflow := false
	said := false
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
				case KToolStart:
					lg.ResetTool()
				case KToolArgs:
					if lg.FeedToolArgs(ev.Text, false) {
						looped = true
						return
					}
				}
			}
			switch ev.Kind {
			case KText:
				said = true
				if !accOverflow {
					if acc.Len()+len(ev.Text) > maxContinuationAccBytes {
						accOverflow = true
						acc.Reset()
					} else {
						acc.WriteString(ev.Text)
					}
				}
			case KToolStart:
				said = true
			case KStop:
				ended = ended || stopEnds(upstream)
			case KError:
				ended, failed = true, true
			}
			enc.event(ev)
		}
		alive := func() {
			if sw.Quiet() >= gap {
				enc.keepalive()
			}
		}
		errStopRead := errors.New("stop")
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
			if failed {
				return errStopRead
			}
			return nil
		}, alive)
		if errors.Is(readErr, errStopRead) {
			readErr = nil
		}
		return ended, failed, readErr
	}

	ended, failed, err := runRound(first, 0)
	for round := 1; round <= MaxStreamContinuations; round++ {
		if errors.Is(err, ErrLoopDetected) || failed || (err == nil && ended) {
			break
		}
		if resume == nil || hasToolCall || accOverflow || acc.Len() == 0 {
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
		Said:   said,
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

func trimContinuationOverlap(prev, next string) string {
	limit := min(len(prev), len(next), maxOverlapCheck)
	for k := limit; k >= 4; k-- {
		if prev[len(prev)-k:] == next[:k] {
			return next[k:]
		}
	}
	return next
}
