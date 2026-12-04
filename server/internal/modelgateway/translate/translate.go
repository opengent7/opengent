// Package translate 是模型网关（M6 L，D-078）的跨协议转换：把客户端协议的请求解析为中间表示（Request），再按上游协议
// 编码；把上游的流式响应解码为事件，再按客户端协议编码为流式或非流式回复。三种协议（Anthropic Messages、OpenAI Chat
// Completions、OpenAI Responses）两两之间都可转换。
//
// 解析与改写只在内存中进行，只用于协议转换：中间表示与事件不保存、不记录、不出现在日志与错误中；上游的错误正文与
// 错误事件内容不读取，客户端只收到 OpenGent 的固定文案。用于账本的 D-076 元数据由 modelgateway/meter 从上游原始字节
// 提取，不来自本包。
//
// 来源：yetone/magpie internal/gateway@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）；本文件新写，
// 流式驱动参考上游 continuation.go 的 streamTranslated 与 gateway.go 的非流式翻译路径（不含续写、空回复重试、
// 循环检测与文本工具调用）。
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
	// ErrInvalidRequest 表示客户端请求体不是该协议的合法请求。
	ErrInvalidRequest = errors.New("request body is not a valid model request")
	// ErrUnsupported 表示协议不在已开放的范围内。
	ErrUnsupported = errors.New("protocol is not supported for translation")
	// ErrUpstreamFailed 表示上游在流内报告了失败（错误事件）。
	ErrUpstreamFailed = errors.New("upstream reported a failed reply")
	// ErrEndedShort 表示上游的流在最后一个事件之前结束。
	ErrEndedShort = errors.New("upstream reply ended before it was complete")
	// ErrLoopDetected 表示开启 loop_guard 时检测到模型回复进入死循环并主动中止（D-122）。
	ErrLoopDetected = errors.New("model reply entered a repetition loop")
)

// failedText 是转换后写给客户端的流内错误文案（OpenGent 自己的，不含上游内容）。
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

// Supported reports whether a client speaking client can be served by an upstream speaking upstream through
// translation (both must be open protocols and differ; the same protocol is passed through by native).
func Supported(client, upstream wire.Protocol) bool {
	_, okc := wire.ParseProtocol(string(client))
	_, oku := wire.ParseProtocol(string(upstream))
	return okc && oku && client != upstream
}

// Path is the inference path of a protocol, joined under the upstream's base URL (without a leading slash).
func Path(p wire.Protocol) string {
	switch p {
	case wire.Chat:
		return "v1/chat/completions"
	case wire.Responses:
		return "v1/responses"
	}
	return "v1/messages"
}

// ParseRequest parses a client request of protocol p into the intermediate form. Errors are only
// ErrInvalidRequest or ErrUnsupported.
func ParseRequest(p wire.Protocol, body []byte) (*Request, error) {
	switch p {
	case wire.Anthropic:
		return parseAnthropic(body)
	case wire.Chat:
		return parseChat(body)
	case wire.Responses:
		return parseResponses(body)
	}
	return nil, ErrUnsupported
}

// BuildRequest renders r for an upstream of protocol p, asking for model; host is the upstream's host (some
// vendor differences depend on it, such as max_completion_tokens on api.openai.com).
func BuildRequest(p wire.Protocol, r *Request, model, host string) ([]byte, error) {
	switch p {
	case wire.Anthropic:
		return buildAnthropic(r, model), nil
	case wire.Chat:
		return buildChat(r, model, host, false), nil
	case wire.Responses:
		return buildResponses(r, model, host, false), nil
	}
	return nil, ErrUnsupported
}

// Options configure a reply's translation.
type Options struct {
	// Clock 用于回复的 created 时间与 SSE 的静默计时；nil 时用系统时钟。
	Clock clock.Clock
	// KeepaliveGap 是上游仍在发心跳而客户端已静默多久时，按客户端协议补发心跳；0 时为 1 秒。
	KeepaliveGap time.Duration
	// LoopGuard 为 true 时在内存中检测回复死循环，触发时写入固定错误事件并返回 ErrLoopDetected（D-122）。
	LoopGuard bool
}

// Outcome is what a translated reply came to (flags only).
type Outcome struct {
	// Ended: the upstream's stream got to its last event.
	Ended bool
	// Failed: the upstream reported a failed reply in its stream.
	Failed bool
	// Said: the reply had more than reasoning (text or a tool call).
	Said bool
}

// streamEncoder writes events in the client's protocol.
type streamEncoder interface {
	event(Event)
	finish()
	// keepalive tells the client the reply goes on, as its protocol does
	// with no answer to give: one its idle timeout counts (#436)
	keepalive()
}

func encoderFor(p wire.Protocol, w *wire.SSEWriter, r *Request, clk clock.Clock) streamEncoder {
	switch p {
	case wire.Chat:
		return &chatEncoder{w: w, clk: clk, model: r.Model}
	case wire.Responses:
		return &responsesEncoder{w: w, clk: clk, model: r.Model, named: r.Namespaced}
	}
	return &anthropicEncoder{w: w, model: r.Model}
}

func decoderFor(p wire.Protocol) func(data string, emit func(Event)) error {
	switch p {
	case wire.Chat:
		d := &chatDecoder{}
		return d.decode
	case wire.Responses:
		d := &responsesDecoder{}
		return d.decode
	}
	return newAnthropicDecoder().decode
}

// upstreamEnds says whether an upstream SSE event ends its reply, by its type (an Anthropic message_stop or
// error, a Responses response.completed / incomplete / failed, Chat's [DONE]).
func upstreamEnds(p wire.Protocol, data string) bool {
	if p == wire.Chat {
		return strings.TrimSpace(data) == "[DONE]"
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

// stopEnds says whether a stop reason decoded from the upstream's stream ends it. Only for Chat, whose stream
// has no terminal event of its own beyond [DONE]: an Anthropic stop_reason comes in message_delta, before the
// message_stop that ends the stream, and a Responses stream ends with its response.* event (upstreamEnds), so
// a stream of theirs cut after the stop reason is still cut short (wire.Protocol.EndsWithEvent).
func stopEnds(upstream wire.Protocol) bool {
	return !upstream.EndsWithEvent()
}

// Stream translates an upstream SSE reply (protocol upstream) into a streaming reply to the client (protocol
// client) on w. r is the client's request as ParseRequest gave it. A failed or cut reply ends with an error
// event of the client's protocol carrying OpenGent's fixed text. The error is a read error of body (the
// caller's ctx cancelled, the connection lost), wire.ErrSSEEventTooLarge,
// ErrUpstreamFailed or ErrEndedShort.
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
	var col collector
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
		case KStop:
			out.Ended = out.Ended || stopEnds(upstream)
		case KError:
			out.Ended, out.Failed = true, true
		}
		col.add(ev)
		enc.event(ev)
	}
	alive := func() {
		// the upstream's keepalives aren't events to translate: while it is
		// heard from, the client hears from the gateway (#436)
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
	out.Said = saidAnything(col.res.Parts)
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

// Collect reads a whole upstream SSE reply (protocol upstream) and renders it as the non-streaming reply of
// protocol client. A reply that failed before saying anything, or ended short, is an error (ErrUpstreamFailed,
// ErrEndedShort, ErrLoopDetected, wire.ErrSSEEventTooLarge, or a read error of body) and renders nothing.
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
	}
	return renderAnthropic(res, r.Model), out, nil
}

// marshal is json.Marshal without HTML escaping (<, > and & as the client wrote them).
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
