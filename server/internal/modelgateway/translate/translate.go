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

// 固定的哨兵错误：不包装 JSON 解码器或上游的错误（其文本可能带有正文片段）。
var (
	ErrInvalidRequest = errors.New("request body is not a valid model request")
	ErrUnsupported    = errors.New("protocol is not supported for translation")
	ErrUpstreamFailed = errors.New("upstream reported a failed reply")
	ErrEndedShort     = errors.New("upstream reply ended before it was complete")
	ErrLoopDetected   = errors.New("model reply entered a repetition loop")
)

// 写给客户端的固定流内错误文案，绝不含上游内容。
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

// IsInferencePath reports whether path is the primary model inference endpoint for protocol p
// (as opposed to auxiliary endpoints such as count_tokens / countTokens / compact).
func IsInferencePath(p wire.Protocol, path string) bool {
	clean := strings.Trim(path, "/")
	if p == wire.Gemini {
		_, action, ok := wire.ParseGeminiAction(clean)
		return ok && (action == "generateContent" || action == "streamGenerateContent")
	}
	return clean == Path(p)
}

// UpstreamPathAndQuery resolves the upstream path and query for a target protocol, model, and stream mode.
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
		return buildResponses(r, model, host, false), nil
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

func upstreamEnds(p wire.Protocol, data string) bool {
	if p == wire.Chat {
		return strings.TrimSpace(data) == "[DONE]"
	}
	if p == wire.Gemini {
		return geminiChunkEnds(data)
	}
	if !strings.Contains(data, `"type"`) {
		return false
	}
	var v struct {
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(data), &v) != nil {
		return false
	}
	switch v.Type {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

// 仅 Chat 与 Gemini 允许以 stop_reason/finishReason 判结束；Anthropic 须等 message_stop、Responses 须等终止 response.* 事件。
func stopEnds(upstream wire.Protocol) bool {
	return upstream == wire.Chat || upstream == wire.Gemini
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
	dec := decoderFor(upstream)
	var out Outcome
	var lg *loopguard.Guard
	if opt.LoopGuard {
		lg = loopguard.New()
	}
	looped := false
	emit := func(ev Event) {
		if looped {
			return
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
		case KText, KToolStart:
			out.Said = true
		case KStop:
			out.Ended = out.Ended || stopEnds(upstream)
		case KError:
			out.Ended, out.Failed = true, true
		}
		enc.event(ev)
	}
	alive := func() {
		// 上游仅发心跳注释时不产生翻译事件，超时则按客户端协议补发保活。
		if sw.Quiet() >= gap {
			enc.keepalive()
		}
	}
	err := wire.ReadSSEAlive(body, func(_, data string) error {
		if upstreamEnds(upstream, data) {
			out.Ended = true
		}
		if derr := dec(data, emit); derr != nil {
			return derr
		}
		if looped {
			return ErrLoopDetected
		}
		return nil
	}, alive)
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

func Collect(client, upstream wire.Protocol, r *Request, body io.Reader, opt Options) ([]byte, Outcome, error) {
	dec := decoderFor(upstream)
	var col collector
	var out Outcome
	var lg *loopguard.Guard
	if opt.LoopGuard {
		lg = loopguard.New()
	}
	looped := false
	err := wire.ReadSSE(body, func(_, data string) error {
		if upstreamEnds(upstream, data) {
			out.Ended = true
		}
		if derr := dec(data, func(ev Event) {
			if looped {
				return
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
			case KStop:
				out.Ended = out.Ended || stopEnds(upstream)
			case KError:
				out.Ended, out.Failed = true, true
			}
			col.add(ev)
		}); derr != nil {
			return derr
		}
		if looped {
			return ErrLoopDetected
		}
		return nil
	})
	out.Said = saidAnything(col.res.Parts)
	switch {
	case errors.Is(err, ErrLoopDetected):
		out.Failed = true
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

// 禁用 HTML 转义，保持客户端原文中的 <、>、&。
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
