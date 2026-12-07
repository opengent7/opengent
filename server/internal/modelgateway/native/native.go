// Package native 是模型网关的自有内核插件（plugin_key=opengent，plugin_kind=native，D-077）：按 Host 解析出的
// Upstream（BaseURL、协议、上游模型、本次授权的凭据）发起上游请求。客户端协议与上游协议相同时同协议直通（只改写
// model 与认证头），不同时经 modelgateway/translate 在内存中做协议转换（D-078）；流式与非流式都支持，用量由
// modelgateway/meter 从上游原始字节提取（D-076 白名单）。
//
// 外部 connector（modelgateway/connector）复用同一数据通道：经 Options.UserAgent 与 Options.RequestHeaders 设置自己的
// User-Agent 与关联头，认证头由 connector 固定（Credential.Header）。
//
// 正文红线：请求与响应正文只在内存中读取与改写，不进入 CallResult、日志与错误；上游的错误正文只在内存中按错误类型
// 分类，不回显给客户端（由 Host 用 WriteError 写 OpenGent 的固定文案）。
//
// 来源：同协议直通重写自 yetone/magpie internal/gateway/gateway.go 的 passthrough / forwardOnce / forward
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md），只保留设认证头、anthropic-version / anthropic-beta
// 透传、按路由改写 model、首字节前伪 200 判定、单请求自适应 thinking 兼容重试（be55c4542）与流式复制；认证头选择来自上游 f8214ec9（auth.go）。
package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/loopguard"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// PluginKey 是自有内核在插件注册中的稳定 key。
const PluginKey = "opengent"

// Version 是自有内核的派生版本（契约 og-model-gateway-plugin-v1）。
const Version = "1.0.0-magpie.588ad98b8aa4"

// defaultAnthropicVersion 是客户端没有给出 anthropic-version 时发给 Anthropic 上游的版本。
const defaultAnthropicVersion = "2023-06-01"

// copyChunk 是流式复制的缓冲大小。
const copyChunk = 32 << 10

// Options 配置插件。
type Options struct {
	// Client 是访问上游的 HTTP 客户端（Host 注入，出站策略在其 Transport 上）；nil 时用不跟随重定向的默认客户端。
	// 不设 Client.Timeout：流式回复可以很长，期限由调用方的 ctx 决定。
	Client *http.Client
	// Clock 用于 Retry-After、健康检查时间与转换后回复的时间；nil 时用系统时钟。
	Clock clock.Clock
	// Logger 只记录协议、状态码、错误分类与耗时；nil 时不记录。
	Logger *slog.Logger
	// ProbeTimeout 是 ValidateConnection / Health 的上限；0 时为 10 秒。
	ProbeTimeout time.Duration
	// UserAgent 是发往上游的 User-Agent；为空时为 opengent-model-gateway/<Version>。
	UserAgent string
	// RequestHeaders 返回本次调用要追加到上游请求上的头（外部 connector 用它发请求 / 尝试的关联 ID）；nil 时不追加。
	// 只能是不透明的元数据：不得包含正文派生的内容与凭据（认证头由 setAuth 写入，这里写的同名头会被覆盖）。
	RequestHeaders func(req modelgateway.CallRequest) http.Header
	// TraceHeader 是上游在响应头报告自己请求 ID 的头（外部 connector 声明，如 New API 的 X-Oneapi-Request-Id）；非空时优先读取它，
	// 缺失或未声明时按 D-076 / D-122 白名单回退读取 `request-id` 与 `x-request-id`（均经 CleanTraceID 清理后放进 CallResult.BackendTraceID）。
	TraceHeader string
}

// Plugin 是自有内核。它不保存任何请求之间的状态（路由、账户与粘连状态由 Host 按租户持有）。
type Plugin struct {
	client  *http.Client
	clock   clock.Clock
	logger  *slog.Logger
	probe   time.Duration
	agent   string
	headers func(modelgateway.CallRequest) http.Header
	trace   string
}

var _ modelgateway.Plugin = (*Plugin)(nil)

// New 创建自有内核插件。
func New(opt Options) *Plugin {
	p := &Plugin{client: opt.Client, clock: opt.Clock, logger: opt.Logger, probe: opt.ProbeTimeout, agent: opt.UserAgent, headers: opt.RequestHeaders, trace: opt.TraceHeader}
	if p.agent == "" {
		p.agent = "opengent-model-gateway/" + Version
	}
	if p.client == nil {
		p.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if p.clock == nil {
		p.clock = clock.Real{}
	}
	if p.logger == nil {
		p.logger = slog.New(slog.DiscardHandler)
	}
	if p.probe <= 0 {
		p.probe = 10 * time.Second
	}
	return p
}

// Manifest 返回自有内核的注册信息（plan §6.1）。
func (p *Plugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{
		PluginKey: PluginKey, Version: Version, Kind: modelgateway.KindNative,
		ContractVersion: modelgateway.ContractVersion, ConnectionMode: modelgateway.ConnectionBundled,
		Capabilities: []string{
			"inference", "health", modelgateway.CapabilityModels, modelgateway.CapabilityResponsesContinuation,
		}, CredentialPurposes: []string{"upstream_credential"},
		SupportedProtocols: wire.Protocols(), BackendCompatibilityRef: CompatibilityRef,
	}
}

// CompatibilityRef 是自有内核在插件目录（modelgateway/catalog）中的兼容性记录：Magpie 上游提交与已验证能力。
const CompatibilityRef = "compatibility/opengent.json"

// 模型发现（ListModels）的上限：上游模型目录最多读取的字节数，模型 ID 与显示名的最大长度（与模型目录条目的
// backend_model / display_name 一致）。
const (
	maxModelsBody     = 8 << 20
	maxModelIDLen     = 256
	maxModelNameLen   = 128
	anthropicModelsQS = "limit=1000"
)

var _ modelgateway.ModelsPlugin = (*Plugin)(nil)

// ListModels 见 modelgateway.ModelsPlugin：GET v1/models（或自定义 up.ModelsURL / versioned 基址下的 /models；Anthropic
// 上游带 limit=1000），只取每项的 id、显示名与上下文长度。非 2xx 按状态分类；上游正文不进入错误与日志。
func (p *Plugin) ListModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	query := ""
	if up.Protocol == wire.Anthropic && up.ModelsURL == nil {
		query = anthropicModelsQS
	}
	var (
		res *http.Response
		err error
	)
	if up.ModelsURL != nil {
		res, err = p.sendDirect(ctx, http.MethodGet, up, up.ModelsURL, nil, nil, nil, false)
	} else {
		res, err = p.send(ctx, http.MethodGet, up, "v1/models", query, nil, nil, nil, false)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if class := modelgateway.ClassifyStatus(res.StatusCode); class != "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBody))
		return nil, modelgateway.NewError(class, res.StatusCode, nil)
	}
	var payload struct {
		Data []struct {
			ID            string `json:"id"`
			DisplayName   string `json:"display_name"`
			Name          string `json:"name"`
			ContextLength int64  `json:"context_length"`
			ContextWindow int64  `json:"context_window"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxModelsBody)).Decode(&payload); err != nil || payload.Data == nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, context.DeadlineExceeded)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	seen := make(map[string]bool, len(payload.Data))
	models := make([]modelgateway.UpstreamModel, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if !modelText(id, maxModelIDLen) || seen[id] {
			continue
		}
		seen[id] = true
		m := modelgateway.UpstreamModel{ID: id}
		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			name = strings.TrimSpace(item.Name)
		}
		if modelText(name, maxModelNameLen) && name != id {
			m.DisplayName = name
		}
		if n := max(item.ContextLength, item.ContextWindow); n > 0 && n <= 100_000_000 {
			m.ContextTokens = &n
		}
		models = append(models, m)
	}
	return models, nil
}

// modelText reports whether s is non-empty printable text of at most limit bytes (a model ID or name that can
// go into the catalog as is).
func modelText(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Call 见 modelgateway.Plugin。
func (p *Plugin) Call(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	start := p.clock.Now()
	client := req.Protocol
	if client == "" {
		client = req.Upstream.Protocol
	}
	var (
		res modelgateway.CallResult
		err error
	)
	if client == req.Upstream.Protocol {
		res, err = p.passthrough(ctx, req, w)
	} else {
		res, err = p.translated(ctx, client, req, w)
	}
	p.logger.DebugContext(ctx, "model gateway upstream call",
		"protocol", string(client), "upstream_protocol", string(req.Upstream.Protocol), "status", res.StatusCode,
		"error_class", string(modelgateway.Classify(err)), "wrote", res.Wrote,
		"duration_ms", p.clock.Now().Sub(start).Milliseconds())
	return res, err
}

// passthrough sends the client's request on the same protocol: the route's model, one credential header,
// anthropic-version / anthropic-beta as the client sent them; the reply is copied to the client byte for byte
// as it streams, its usage read on the way (meter).
func (p *Plugin) passthrough(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (result modelgateway.CallResult, rerr error) {
	up := req.Upstream
	method := req.Method
	if method == "" {
		method = http.MethodPost
	}
	var body []byte
	if method != http.MethodGet && method != http.MethodHead {
		body = compatBody(up.Protocol, req.Body, up.Model, req.Meta.Stream)
	}
	parentCtx := ctx
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel() // whatever ends the call ends the upstream's request with it
	var gate *firstTokenGate
	if req.Meta.Stream && req.FirstTokenTimeout > 0 {
		gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
		defer gate.stop()
	}
	res, err := p.send(ctx, method, up, req.Path, req.Query, req.Header, p.extra(req), body, req.Meta.Stream)
	if err != nil {
		if gate.expired() {
			return modelgateway.CallResult{}, slowStartError(0)
		}
		return modelgateway.CallResult{}, err
	}
	if res.StatusCode >= http.StatusBadRequest {
		gate.stop()
		errBody, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		retryHdr := res.Header.Get("Retry-After")
		status := res.StatusCode
		p.traceInto(&result, res.Header)
		_ = res.Body.Close()
		if up.Protocol == wire.Anthropic && isAdaptiveThinkingRefusal(status, errBody) {
			if adapted, ok := rewriteThinkingAdaptive(body); ok {
				clear(errBody)
				if req.Meta.Stream && req.FirstTokenTimeout > 0 {
					gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
					defer gate.stop()
				}
				res, err = p.send(ctx, method, up, req.Path, req.Query, req.Header, p.extra(req), adapted, req.Meta.Stream)
				if err != nil {
					if gate.expired() {
						return modelgateway.CallResult{}, slowStartError(0)
					}
					return modelgateway.CallResult{}, err
				}
				if res.StatusCode >= http.StatusBadRequest {
					gate.stop()
					defer func() { _ = res.Body.Close() }()
					p.traceInto(&result, res.Header)
					return modelgateway.CallResult{StatusCode: res.StatusCode, BackendTraceID: result.BackendTraceID}, upstreamError(res, p.clock)
				}
				goto handleOK
			}
		}
		return modelgateway.CallResult{StatusCode: status, BackendTraceID: result.BackendTraceID}, classifyBodyError(status, errBody, retryHdr, p.clock)
	}
handleOK:
	defer func() { _ = res.Body.Close() }()
	defer p.traceInto(&result, res.Header)
	ct := res.Header.Get("Content-Type")
	sse := strings.HasPrefix(ct, "text/event-stream")
	var bodyReader io.Reader
	var firstContentAt time.Time
	if sse {
		buffered, errPayload, empty, perr := peekSSEFirstEvent(res.Body)
		if perr != nil {
			clear(buffered)
			if gate.expired() {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
			}
			if parentCtx.Err() != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
			}
			// Zero bytes have been written to the client; classify early SSE read failure as retryable so Dispatch fails over cleanly.
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(perr))
		}
		if errPayload != nil {
			gate.stop()
			clear(buffered)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, classifyBodyError(res.StatusCode, errPayload, res.Header.Get("Retry-After"), p.clock)
		}
		if empty && isInferencePath(up.Protocol, method, req.Path) {
			gate.stop()
			clear(buffered)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
		}
		if gate != nil {
			held, fcAt, herr := holdUntilFirstContent(parentCtx, gate, up.Protocol, res.StatusCode, buffered, res.Body)
			if herr != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, herr
			}
			buffered, firstContentAt = held, fcAt
		}
		bodyReader = io.MultiReader(bytes.NewReader(buffered), res.Body)
	} else {
		gate.stop()
		peeked, perr := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		if perr != nil {
			clear(peeked)
			if parentCtx.Err() != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
			}
			// Zero bytes have been written to the client; classify early response read failure as retryable so Dispatch fails over cleanly.
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(perr))
		}
		if pe := pseudo200JSONError(peeked, res.Header.Get("Retry-After"), p.clock); pe != nil {
			clear(peeked)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, pe
		}
		if len(peeked) < maxErrorBody && isInferencePath(up.Protocol, method, req.Path) && isEmptyReplyJSON(up.Protocol, peeked) {
			clear(peeked)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
		}
		bodyReader = io.MultiReader(bytes.NewReader(peeked), res.Body)
	}
	h := w.Header()
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	if sse {
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
	}
	w.WriteHeader(res.StatusCode)
	out := modelgateway.CallResult{StatusCode: res.StatusCode, Wrote: true}
	sniff := meter.NewSniffer(up.Protocol, ct)
	var settled func() bool
	var guard *loopguard.Guard
	if sse {
		settled = sniff.Settled
		if req.LoopGuard {
			guard = loopguard.New()
		}
	}
	delivered, looped, cerr := copyFlush(ctx, w, io.TeeReader(bodyReader, sniff), settled, guard)
	out.Usage = sniff.Usage()
	out.StreamFailed = sniff.Failed()
	if !firstContentAt.IsZero() {
		out.FirstContentAt = firstContentAt
	} else {
		out.FirstContentAt = sniff.FirstContentAt()
	}
	if looped {
		cancel()
		writeLoopErrorEvent(w, up.Protocol)
		out.Complete = false
		out.StreamFailed = true
		return out, modelgateway.NewError(modelgateway.ErrorLoopDetected, res.StatusCode, nil)
	}
	if cerr != nil && delivered && !out.StreamFailed {
		// the reply's end and its usage had already reached the client when the copy failed: the client
		// closed the stream as soon as it had the last event (Codex does, after response.completed), before
		// the upstream's own end ([DONE], EOF) was read. The reply was served whole, not aborted.
		cerr = nil
		out.Complete = true
	} else {
		out.Complete = cerr == nil && !out.StreamFailed && (!sse || sniff.Whole())
	}
	switch {
	case cerr != nil && ctx.Err() != nil:
		return out, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, ctx.Err())
	case cerr != nil:
		return out, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	case out.StreamFailed, sniff.Truncated():
		// an error event, or an Anthropic / Responses stream that closed before its terminal event: the
		// answer was cut mid-way, a stream failure like a lost connection (the tokens read stay partial)
		return out, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	}
	return out, nil
}

// translated serves a client of protocol client from an upstream of another protocol: the request is parsed
// and built again in memory (translate), the upstream always asked to stream, and its reply translated back
// as a stream or collected whole for a non-streaming client.
func (p *Plugin) translated(ctx context.Context, client wire.Protocol, req modelgateway.CallRequest, w http.ResponseWriter) (result modelgateway.CallResult, rerr error) {
	up := req.Upstream
	if !translate.Supported(client, up.Protocol) || (req.Method != "" && req.Method != http.MethodPost) ||
		strings.Trim(req.Path, "/") != translate.Path(client) {
		// only the inference endpoint is translated (count_tokens, model lists… are not)
		return modelgateway.CallResult{}, modelgateway.ErrUnsupported
	}
	ir, err := translate.ParseRequest(client, req.Body)
	if err != nil {
		return modelgateway.CallResult{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	stream := ir.Stream
	ir.Stream = true // a whole reply is collected from the stream, one decoder for both
	ir.EffortRoundDown = up.EffortRoundDown
	model := up.Model
	if model == "" {
		model = ir.Model
	}
	host := ""
	if up.BaseURL != nil {
		host = strings.ToLower(up.BaseURL.Hostname())
	}
	body, err := translate.BuildRequest(up.Protocol, ir, model, host)
	if err != nil {
		return modelgateway.CallResult{}, modelgateway.ErrUnsupported
	}
	ir.Stream = stream
	parentCtx := ctx
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	var gate *firstTokenGate
	if stream && req.FirstTokenTimeout > 0 {
		gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
		defer gate.stop()
	}
	// the client's own anthropic-* headers are for its protocol, not the upstream's
	res, err := p.send(ctx, http.MethodPost, up, translate.Path(up.Protocol), req.Query, nil, p.extra(req), body, true)
	// RoundTripper may still read the request body after returning response headers.
	// Keep its backing bytes immutable until the transport releases them, including GetBody replays.
	if err != nil {
		if gate.expired() {
			return modelgateway.CallResult{}, slowStartError(0)
		}
		return modelgateway.CallResult{}, err
	}
	if res.StatusCode >= http.StatusBadRequest {
		gate.stop()
		errBody, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		retryHdr := res.Header.Get("Retry-After")
		status := res.StatusCode
		p.traceInto(&result, res.Header)
		_ = res.Body.Close()
		if up.Protocol == wire.Anthropic && isAdaptiveThinkingRefusal(status, errBody) {
			if adapted, ok := rewriteThinkingAdaptive(body); ok {
				clear(errBody)
				if stream && req.FirstTokenTimeout > 0 {
					gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
					defer gate.stop()
				}
				res, err = p.send(ctx, http.MethodPost, up, translate.Path(up.Protocol), req.Query, nil, p.extra(req), adapted, true)
				if err != nil {
					if gate.expired() {
						return modelgateway.CallResult{}, slowStartError(0)
					}
					return modelgateway.CallResult{}, err
				}
				if res.StatusCode >= http.StatusBadRequest {
					gate.stop()
					defer func() { _ = res.Body.Close() }()
					p.traceInto(&result, res.Header)
					return modelgateway.CallResult{StatusCode: res.StatusCode, BackendTraceID: result.BackendTraceID}, upstreamError(res, p.clock)
				}
				goto handleTranslatedOK
			}
		}
		return modelgateway.CallResult{StatusCode: status, BackendTraceID: result.BackendTraceID}, classifyBodyError(status, errBody, retryHdr, p.clock)
	}
handleTranslatedOK:
	defer func() { _ = res.Body.Close() }()
	defer p.traceInto(&result, res.Header)
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		gate.stop()
		// Upstream ignored stream:true: check for a pseudo-200 JSON error body so
		// route.Dispatch can fail over on rate-limit/auth/overload errors (D-122).
		peeked, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		if pe := pseudo200JSONError(peeked, res.Header.Get("Retry-After"), p.clock); pe != nil {
			clear(peeked)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, pe
		}
		clear(peeked)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	}
	buffered, errPayload, empty, perr := peekSSEFirstEvent(res.Body)
	if perr != nil {
		clear(buffered)
		if gate.expired() {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
		}
		if parentCtx.Err() != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
		}
		// Zero bytes have been written to the client; classify early SSE read failure as retryable so Dispatch fails over cleanly.
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(perr))
	}
	if errPayload != nil {
		gate.stop()
		clear(buffered)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, classifyBodyError(res.StatusCode, errPayload, res.Header.Get("Retry-After"), p.clock)
	}
	if empty {
		gate.stop()
		clear(buffered)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	var firstContentAt time.Time
	if gate != nil {
		held, fcAt, herr := holdUntilFirstContent(parentCtx, gate, up.Protocol, res.StatusCode, buffered, res.Body)
		if herr != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, herr
		}
		buffered, firstContentAt = held, fcAt
	}
	sniff := meter.NewSniffer(up.Protocol, "text/event-stream")
	rd := io.TeeReader(io.MultiReader(bytes.NewReader(buffered), res.Body), sniff)
	opt := translate.Options{Clock: p.clock, LoopGuard: req.LoopGuard}
	out := modelgateway.CallResult{}
	finish := func() {
		out.Usage = sniff.Usage()
		out.Complete = sniff.Whole() && !sniff.Failed()
		out.StreamFailed = sniff.Failed()
		if !firstContentAt.IsZero() {
			out.FirstContentAt = firstContentAt
		} else {
			out.FirstContentAt = sniff.FirstContentAt()
		}
	}
	if stream {
		var totalUsage meter.Usage
		curSniff := sniff
		curBody := res.Body
		closeCurrent := func() {
			if curBody != nil {
				_ = curBody.Close()
				curBody = nil
			}
		}
		defer closeCurrent()
		var terr error
		if req.StreamContinuation && translate.SupportsPrefill(up.Protocol, model, host) {
			_, terr = translate.StreamContinued(client, up.Protocol, ir, rd, w, opt, func(partialText string) (io.Reader, error) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				u := totalUsage
				u.Accumulate(curSniff.Usage())
				if u.Input+u.CacheRead+u.CacheWrite > translate.MaxContinuationInputTokens {
					return nil, translate.ErrEndedShort
				}
				contBody, berr := translate.BuildRequest(up.Protocol, translate.WithPrefill(ir, partialText), model, host)
				if berr != nil {
					return nil, berr
				}
				contRes, serr := p.send(ctx, http.MethodPost, up, translate.Path(up.Protocol), req.Query, nil, p.extra(req), contBody, true)
				if serr != nil {
					return nil, serr
				}
				if contRes.StatusCode >= http.StatusBadRequest || !strings.HasPrefix(contRes.Header.Get("Content-Type"), "text/event-stream") {
					_ = contRes.Body.Close()
					return nil, translate.ErrEndedShort
				}
				cBuf, cErrPayload, cEmpty, cPErr := peekSSEFirstEvent(contRes.Body)
				if cPErr != nil || cErrPayload != nil || cEmpty {
					clear(cBuf)
					_ = contRes.Body.Close()
					return nil, translate.ErrEndedShort
				}
				totalUsage.Accumulate(curSniff.Usage())
				closeCurrent()
				curBody = contRes.Body
				curSniff = meter.NewSniffer(up.Protocol, "text/event-stream")
				return io.TeeReader(io.MultiReader(bytes.NewReader(cBuf), contRes.Body), curSniff), nil
			})
		} else {
			_, terr = translate.Stream(client, up.Protocol, ir, rd, w, opt)
		}
		out.StatusCode, out.Wrote = http.StatusOK, true
		totalUsage.Accumulate(curSniff.Usage())
		out.Usage = totalUsage
		if !firstContentAt.IsZero() {
			out.FirstContentAt = firstContentAt
		} else {
			out.FirstContentAt = sniff.FirstContentAt()
		}
		out.Complete = curSniff.Whole() && !curSniff.Failed() && terr == nil
		out.StreamFailed = curSniff.Failed()
		if errors.Is(terr, translate.ErrLoopDetected) {
			cancel()
			out.Complete = false
			out.StreamFailed = true
			return out, modelgateway.NewError(modelgateway.ErrorLoopDetected, http.StatusOK, nil)
		}
		return out, p.streamError(ctx, terr)
	}
	reply, trOut, terr := translate.Collect(client, up.Protocol, ir, rd, opt)
	finish()
	if terr != nil {
		out.StatusCode = http.StatusBadGateway
		out.Complete = false
		if errors.Is(terr, translate.ErrLoopDetected) {
			cancel()
			out.StreamFailed = true
			return out, modelgateway.NewError(modelgateway.ErrorLoopDetected, http.StatusBadGateway, nil)
		}
		return out, p.streamError(ctx, terr)
	}
	if !trOut.Said {
		// Pre-first-byte empty translated reply (no text or tool call): retryable before writing to client (D-122).
		out.StatusCode = res.StatusCode
		out.Complete = false
		return out, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, werr := w.Write(reply)
	out.StatusCode, out.Wrote = http.StatusOK, true
	return out, p.streamError(ctx, werr)
}

// streamError is the class of a translated reply's failure: the client gone, or the upstream's stream failed
// or cut short.
func (p *Plugin) streamError(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
	}
	return modelgateway.NewError(modelgateway.ErrorUpstreamStream, http.StatusOK, nil)
}

// traceInto sets the call's backend trace ID from the upstream's reply headers (Options.TraceHeader,
// falling back to standard request-id / x-request-id per D-076 / D-122), on a success and an error
// reply alike; it runs as the call returns.
func (p *Plugin) traceInto(out *modelgateway.CallResult, h http.Header) {
	if p.trace != "" {
		if id := modelgateway.CleanTraceID(h.Get(p.trace)); id != "" {
			out.BackendTraceID = id
			return
		}
	}
	for _, key := range []string{"Request-Id", "X-Request-Id"} {
		if id := modelgateway.CleanTraceID(h.Get(key)); id != "" {
			out.BackendTraceID = id
			return
		}
	}
}

// extra is the headers Options.RequestHeaders adds to this call's upstream request (none by default).
func (p *Plugin) extra(req modelgateway.CallRequest) http.Header {
	if p.headers == nil {
		return nil
	}
	return p.headers(req)
}

// send makes the upstream request: rest joined under the upstream's base, the one credential header, the
// client's anthropic-version / anthropic-beta to an Anthropic upstream, the plugin's own extra headers; no
// other client header goes on (its placeholder credential, cookies and client fingerprints stay behind).
// Errors carry no address or body.
func (p *Plugin) send(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if _, ok := wire.ParseProtocol(string(up.Protocol)); !ok || up.BaseURL == nil {
		return nil, modelgateway.ErrUnsupported
	}
	target, ok := joinEndpoint(up.BaseURL, up.Protocol, up.PathStyle, rest, query)
	if !ok {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	return p.sendDirect(ctx, method, up, target, in, extra, body, stream)
}

func (p *Plugin) sendDirect(ctx context.Context, method string, up modelgateway.Upstream, target *url.URL,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if target == nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	// Canonicalize target so the wire path never diverges from validated decoded Path (strips RawPath/Fragment/User).
	cleanTarget := *target
	cleanTarget.RawPath, cleanTarget.Fragment, cleanTarget.User = "", "", nil
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, cleanTarget.String(), rd)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if stream {
		r.Header.Set("Accept", "text/event-stream")
	} else {
		r.Header.Set("Accept", "application/json")
	}
	for k, v := range extra {
		r.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	r.Header.Set("User-Agent", p.agent)
	if up.Protocol == wire.Anthropic {
		v := ""
		if in != nil {
			v = in.Get("anthropic-version")
			if beta := in.Values("anthropic-beta"); len(beta) > 0 {
				r.Header["Anthropic-Beta"] = append([]string(nil), beta...)
			}
		}
		if v == "" {
			v = defaultAnthropicVersion
		}
		r.Header.Set("anthropic-version", v)
	}
	if err := setAuth(r.Header, up); err != nil {
		return nil, err
	}
	res, err := p.client.Do(r)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		// not wrapped: a *url.Error names the upstream's address
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	return res, nil
}

// unreachable keeps only whether err was a deadline, for errors.Is, without its text.
func unreachable(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}

// joinEndpoint joins rest under base using either Magpie's versioned rule (D-124) or legacy joinUnder.
// Under PathStyle=="versioned":
//   - chat / responses bases that already carry a path prefix (e.g. /v1, /api/paas/v4, /api/v3, /v1beta/openai)
//     have a leading "v1/" stripped from rest so /chat/completions, /responses, and /models append directly
//     under the vendor's version segment without mis-inserting /v1.
//   - chat / responses bases with an empty root path append rest verbatim (v1/chat/completions, etc.).
//   - anthropic bases are root URLs (or /v1) and append v1/messages without doubling /v1.
func joinEndpoint(base *url.URL, proto wire.Protocol, pathStyle, rest, query string) (*url.URL, bool) {
	if pathStyle != "versioned" {
		return joinUnder(base, rest, query)
	}
	rest = strings.TrimPrefix(rest, "/")
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			return nil, false
		}
	}
	if base.Scheme != "https" && base.Scheme != "http" || base.Host == "" {
		return nil, false
	}
	u := *base
	prefix := strings.TrimSuffix(base.Path, "/")
	switch proto {
	case wire.Chat, wire.Responses:
		if prefix != "" && strings.HasPrefix(rest, "v1/") {
			rest = strings.TrimPrefix(rest, "v1/")
		}
	default: // Anthropic
		if strings.HasSuffix(prefix, "/v1") && (rest == "v1" || strings.HasPrefix(rest, "v1/")) {
			prefix = strings.TrimSuffix(prefix, "/v1")
		}
	}
	u.Path = prefix + "/" + rest
	u.RawPath, u.RawQuery, u.Fragment, u.User = "", query, "", nil
	return &u, true
}

// joinUnder joins rest (a path relative to the base, without "." or ".." segments) and query under base.
// Inference paths carry their own v1/ (v1/messages, v1/responses…); a base that already ends in /v1 — the
// form OpenAI-compatible endpoints and model providers are usually configured with — is not doubled.
func joinUnder(base *url.URL, rest, query string) (*url.URL, bool) {
	rest = strings.TrimPrefix(rest, "/")
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			return nil, false
		}
	}
	if base.Scheme != "https" && base.Scheme != "http" || base.Host == "" {
		return nil, false
	}
	u := *base
	prefix := strings.TrimSuffix(base.Path, "/")
	if strings.HasSuffix(prefix, "/v1") && (rest == "v1" || strings.HasPrefix(rest, "v1/")) {
		prefix = strings.TrimSuffix(prefix, "/v1")
	}
	u.Path = prefix + "/" + rest
	u.RawPath, u.RawQuery, u.Fragment, u.User = "", query, "", nil
	return &u, true
}

// copyFlush copies the reply to the client, flushing each chunk as it comes so a stream reaches the client as
// it streams. A write that fails (the client gone) ends it. delivered reports whether settled (nil: never)
// said the reply's end was in what had been written and flushed to a client still there — its request
// (ctx) not yet ended when the chunk was written — before the copy failed: a client that went away after
// that had the whole reply.
func copyFlush(ctx context.Context, w http.ResponseWriter, r io.Reader, settled func() bool, guard *loopguard.Guard) (delivered, looped bool, err error) {
	rc := http.NewResponseController(w)
	buf := make([]byte, copyChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if guard != nil && guard.FeedSSE(buf[:n]) {
				return delivered, true, nil
			}
			live := ctx.Err() == nil
			if _, werr := w.Write(buf[:n]); werr != nil {
				return delivered, false, werr
			}
			ferr := rc.Flush()
			if ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
				return delivered, false, ferr
			}
			if !delivered && settled != nil && live {
				delivered = settled()
			}
		}
		if errors.Is(err, io.EOF) {
			return delivered, false, nil
		}
		if err != nil {
			return delivered, false, err
		}
	}
}

const loopDetectedMessage = "the model reply entered a repetition loop and was stopped by the gateway"

// writeLoopErrorEvent appends a protocol-native SSE error event with OpenGent's fixed message
// when loop_guard aborts a passthrough stream mid-reply (D-122).
func writeLoopErrorEvent(w http.ResponseWriter, proto wire.Protocol) {
	rc := http.NewResponseController(w)
	var payload string
	switch proto {
	case wire.Chat:
		payload = "\n\ndata: {\"error\":{\"type\":\"api_error\",\"message\":\"" + loopDetectedMessage + "\"}}\n\n"
	case wire.Responses:
		payload = "\n\nevent: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"" + loopDetectedMessage + "\"}}}\n\n"
	default:
		payload = "\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"" + loopDetectedMessage + "\"}}\n\n"
	}
	_, _ = io.WriteString(w, payload)
	_ = rc.Flush()
}

// ValidateConnection 用上游的模型列表（GET v1/models）校验地址与凭据。
func (p *Plugin) ValidateConnection(ctx context.Context, up modelgateway.Upstream) error {
	status, err := p.probeModels(ctx, up)
	if err != nil {
		return err
	}
	if class := modelgateway.ClassifyStatus(status); class != "" {
		return modelgateway.NewError(class, status, nil)
	}
	return nil
}

// Health 用同样的探测判断上游健康：2xx 正常；凭据被拒、限流与其他 4xx 为降级；5xx 与不可达为不可用。
func (p *Plugin) Health(ctx context.Context, up modelgateway.Upstream) (modelgateway.Health, error) {
	status, err := p.probeModels(ctx, up)
	h := modelgateway.Health{CheckedAt: p.clock.Now()}
	switch {
	case err != nil && modelgateway.Classify(err) == modelgateway.ErrorClientAborted:
		return h, err
	case err != nil:
		h.Status = modelgateway.HealthUnavailable
		if c := modelgateway.Classify(err); c == modelgateway.ErrorUnsupported || c == modelgateway.ErrorBadRequest {
			return h, err
		}
	case status >= http.StatusInternalServerError:
		h.Status = modelgateway.HealthUnavailable
	case status >= http.StatusBadRequest:
		h.Status = modelgateway.HealthDegraded
	default:
		h.Status = modelgateway.HealthOK
	}
	return h, nil
}

func (p *Plugin) probeModels(ctx context.Context, up modelgateway.Upstream) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	res, err := p.send(ctx, http.MethodGet, up, "v1/models", "", nil, nil, nil, false)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBody))
	_ = res.Body.Close()
	return res.StatusCode, nil
}
