// 来源：yetone/magpie internal/gateway@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）；本文件新写，
// 流式驱动参考上游 continuation.go 的 streamTranslated 与 gateway.go 的非流式翻译路径。
package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/loopguard"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

var (
	ErrInvalidRequest = errors.New("request body is not a valid model request")
	ErrUnsupported    = errors.New("protocol is not supported for translation")
	ErrUpstreamFailed = errors.New("upstream reported a failed reply")
	ErrEndedShort     = errors.New("upstream reply ended before it was complete")
	ErrLoopDetected   = errors.New("model reply entered a repetition loop")
	errStopRead       = errors.New("stop")
)

const (
	failedText       = "the upstream model call failed"
	loopDetectedText = "the model reply entered a repetition loop and was stopped by the gateway"
)

func errorEventText(ev Event) string {
	if ev.Text == loopDetectedText {
		return loopDetectedText
	}
	return failedText
}

func Supported(client, upstream wire.Protocol) bool {
	_, okc := wire.ParseProtocol(string(client))
	_, oku := wire.ParseProtocol(string(upstream))
	return okc && oku && client != upstream
}

func Path(p wire.Protocol) string {
	switch p {
	case wire.Chat:
		return "v1/chat/completions"
	case wire.Responses:
		return "v1/responses"
	case wire.Gemini:
		return "v1beta/models"
	}
	return "v1/messages"
}

func IsInferencePath(p wire.Protocol, path string) bool {
	clean := strings.Trim(path, "/")
	if p == wire.Gemini {
		_, action, ok := wire.ParseGeminiAction(clean)
		return ok && (action == "generateContent" || action == "streamGenerateContent")
	}
	return clean == Path(p)
}

func UpstreamPathAndQuery(p wire.Protocol, model string, stream bool, baseQuery string) (string, string) {
	if p == wire.Gemini {
		return GeminiUpstreamPathAndQuery(model, stream, baseQuery)
	}
	return Path(p), baseQuery
}

func ParseRequest(p wire.Protocol, body []byte) (*Request, error) {
	switch p {
	case wire.Anthropic:
		return parseAnthropic(body)
	case wire.Chat:
		return parseChat(body)
	case wire.Responses:
		return parseResponses(body)
	case wire.Gemini:
		return parseGemini(body)
	}
	return nil, ErrUnsupported
}

func BuildRequest(p wire.Protocol, r *Request, model, host string) ([]byte, error) {
	switch p {
	case wire.Anthropic:
		return buildAnthropic(r, model), nil
	case wire.Chat:
		return buildChat(r, model, host, false), nil
	case wire.Responses:
		return buildResponses(r, model), nil
	case wire.Gemini:
		return buildGemini(r, model), nil
	}
	return nil, ErrUnsupported
}

type Options struct {
	Clock        clock.Clock
	KeepaliveGap time.Duration
	LoopGuard    bool
}

type Outcome struct {
	Ended  bool
	Failed bool
	Said   bool
}

type streamEncoder interface {
	event(Event)
	finish()
	keepalive()
}

func encoderFor(p wire.Protocol, w *wire.SSEWriter, r *Request, clk clock.Clock) streamEncoder {
	var model string
	var named map[string]nsTool
	if r != nil {
		model = r.Model
		named = r.Namespaced
	}
	switch p {
	case wire.Chat:
		return &chatEncoder{w: w, clk: clk, model: model}
	case wire.Responses:
		return &responsesEncoder{w: w, clk: clk, model: model, named: named}
	case wire.Gemini:
		return &geminiEncoder{w: w, model: model}
	}
	return &anthropicEncoder{w: w, model: model}
}

type streamDecoder interface {
	decodeBytes(data []byte, borrow bool, emit func(Event)) (ended bool, err error)
}

func streamDecoderFor(p wire.Protocol) streamDecoder {
	switch p {
	case wire.Chat:
		return &chatDecoder{}
	case wire.Responses:
		return &responsesDecoder{}
	case wire.Gemini:
		return &geminiDecoder{}
	}
	return &anthropicDecoder{}
}

func decoderFor(p wire.Protocol) func(data string, emit func(Event)) error {
	switch p {
	case wire.Chat:
		d := &chatDecoder{}
		return d.decode
	case wire.Responses:
		d := &responsesDecoder{}
		return d.decode
	case wire.Gemini:
		d := &geminiDecoder{}
		return d.decode
	}
	return newAnthropicDecoder().decode
}

func stopEnds(upstream wire.Protocol) bool {
	return upstream == wire.Chat || upstream == wire.Gemini
}

func readTranslated(upstream wire.Protocol, body io.Reader, opt Options, sw *wire.SSEWriter, onEvent func(Event), alive func()) (Outcome, error) {
	dec := streamDecoderFor(upstream)
	var out Outcome
	var lg *loopguard.Guard
	if opt.LoopGuard {
		lg = loopguard.New()
	}
	looped := false
	emit := func(ev Event) {
		if looped || (sw != nil && sw.Err() != nil) {
			return
		}
		if lg != nil {
			switch ev.Kind {
			case KThink:
				if lg.FeedThink(ev.textString()) {
					looped = true
					return
				}
			case KText:
				if lg.FeedText(ev.textString()) {
					looped = true
					return
				}
			case KToolStart:
				lg.ResetTool()
			case KToolArgs:
				if lg.FeedToolArgs(ev.textString(), false) {
					looped = true
					return
				}
			}
		}
		switch ev.Kind {
		case KText, KToolStart:
			out.Said = true
		case KStop:
			out.Ended = out.Ended || stopEnds(upstream)
		case KError:
			out.Ended, out.Failed = true, true
		}
		onEvent(ev)
	}
	onSSE := func(_ string, data []byte) error {
		if sw != nil {
			if werr := sw.Err(); werr != nil {
				return werr
			}
		}
		ended, derr := dec.decodeBytes(data, true, emit)
		if ended {
			out.Ended = true
		}
		if derr != nil {
			return derr
		}
		if sw != nil {
			if werr := sw.Err(); werr != nil {
				return werr
			}
		}
		if looped {
			return ErrLoopDetected
		}
		if out.Failed {
			return errStopRead
		}
		return nil
	}
	var err error
	if alive != nil {
		err = wire.ReadSSEAliveBytes(body, onSSE, alive)
	} else {
		err = wire.ReadSSEBytes(body, onSSE)
	}
	if errors.Is(err, errStopRead) {
		err = nil
	}
	if errors.Is(err, ErrLoopDetected) {
		out.Failed = true
	}
	return out, err
}

func Stream(client, upstream wire.Protocol, r *Request, body io.Reader, w http.ResponseWriter, opt Options) (Outcome, error) {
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
	alive := func() {
		if sw.Quiet() >= gap {
			enc.keepalive()
		}
	}
	out, err := readTranslated(upstream, body, opt, sw, enc.event, alive)
	if werr := sw.Err(); werr != nil {
		return out, werr
	}
	switch {
	case errors.Is(err, ErrLoopDetected):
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
	if werr := sw.Err(); werr != nil {
		return out, werr
	}
	return out, nil
}

func Collect(client, upstream wire.Protocol, r *Request, body io.Reader, opt Options) ([]byte, Outcome, error) {
	var col collector
	out, err := readTranslated(upstream, body, opt, nil, col.add, nil)
	out.Said = saidAnything(col.res.Parts)
	switch {
	case errors.Is(err, ErrLoopDetected):
		return nil, out, ErrLoopDetected
	case err != nil:
		return nil, out, err
	case out.Failed && !out.Said:
		return nil, out, ErrUpstreamFailed
	case !out.Ended:
		return nil, out, ErrEndedShort
	}
	res := col.finish()
	switch client {
	case wire.Chat:
		return renderChat(res, r.Model, opt.Clock), out, nil
	case wire.Responses:
		return renderResponses(res, r.Model, r.Namespaced, opt.Clock), out, nil
	case wire.Gemini:
		return renderGemini(res, r.Model), out, nil
	}
	return renderAnthropic(res, r.Model), out, nil
}

func marshal(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return []byte("{}")
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func now(clk clock.Clock) time.Time {
	if clk == nil {
		return time.Now().UTC()
	}
	return clk.Now()
}
