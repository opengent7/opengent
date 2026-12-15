// 来源：同协议直通重写自 yetone/magpie internal/gateway/gateway.go 的 passthrough / forwardOnce / forward
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）；认证头选择源自 f8214ec9（auth.go）。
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
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/loopguard"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const PluginKey = "opengent"

const Version = "1.0.0-magpie.36f6f507ae87"

const defaultAnthropicVersion = "2023-06-01"

const copyChunk = 32 << 10

type Options struct {
	// 不应设 Timeout（流式回复靠 ctx 控制）；nil 时使用不跟随重定向的默认客户端。
	Client *http.Client
	Clock  clock.Clock
	// 仅记录协议、状态码、错误分类与耗时，严禁记录正文或凭据。
	Logger       *slog.Logger
	ProbeTimeout time.Duration
	UserAgent    string
	// 仅追加不透明关联头（不含正文或凭据，认证头会被 setAuth 覆盖）。
	RequestHeaders func(req modelgateway.CallRequest) http.Header
	TraceHeader    string
	// Magpie / OpenCode v1 供应商插件运行时（可选，nil 时返回 ErrUnsupported）。
	MagpieHost MagpiePluginRunner
	// 原生订阅上游端点覆盖（仅测试使用；零值走官方端点）。
	ChatGPTEndpoints chatgpt.Endpoints
	CopilotEndpoints copilot.Endpoints
}

type Plugin struct {
	client           *http.Client
	clock            clock.Clock
	logger           *slog.Logger
	probe            time.Duration
	agent            string
	headers          func(modelgateway.CallRequest) http.Header
	trace            string
	vertexTokens     vertexTokenCache
	mantleRoutes     mantleRouteCache
	copilotSessions  copilot.SessionCache
	chatgptEndpoints chatgpt.Endpoints
	copilotEndpoints copilot.Endpoints
	magpie           MagpiePluginRunner
}

var _ modelgateway.Plugin = (*Plugin)(nil)

func New(opt Options) *Plugin {
	p := &Plugin{
		client: opt.Client, clock: opt.Clock, logger: opt.Logger, probe: opt.ProbeTimeout,
		agent: opt.UserAgent, headers: opt.RequestHeaders, trace: opt.TraceHeader, magpie: opt.MagpieHost,
		chatgptEndpoints: opt.ChatGPTEndpoints, copilotEndpoints: opt.CopilotEndpoints,
	}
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

func (p *Plugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{
		PluginKey: PluginKey, Version: Version, Kind: modelgateway.KindNative,
		ContractVersion: modelgateway.ContractVersion, ConnectionMode: modelgateway.ConnectionBundled,
		Capabilities: []string{
			"inference", "health", modelgateway.CapabilityModels, modelgateway.CapabilityResponsesContinuation,
		}, CredentialPurposes: []string{"upstream_credential", "upstream_oauth"},
		SupportedProtocols: wire.Protocols(), BackendCompatibilityRef: CompatibilityRef,
	}
}

const CompatibilityRef = "compatibility/opengent.json"

const (
	maxModelsBody     = 8 << 20
	maxModelIDLen     = 256
	maxModelNameLen   = 128
	anthropicModelsQS = "limit=1000"
)

var _ modelgateway.ModelsPlugin = (*Plugin)(nil)

func (p *Plugin) ListModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	if domain.IsSubscriptionUpstreamProvider(up.UpstreamProvider) {
		return p.listSubscriptionModels(ctx, up)
	}
	if domain.IsMagpiePluginProvider(up.UpstreamProvider) {
		return p.listMagpiePluginModels(ctx, up)
	}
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
	} else if up.Protocol == wire.Gemini {
		res, err = p.send(ctx, http.MethodGet, up, "v1beta/models", query, nil, nil, nil, false)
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
			ID                 string          `json:"id"`
			DisplayName        string          `json:"display_name"`
			Name               string          `json:"name"`
			ContextLength      int64           `json:"context_length"`
			ContextWindow      int64           `json:"context_window"`
			SupportedEndpoints []string        `json:"supported_endpoints"`
			SupportedAPIs      []string        `json:"supported_apis"`
			SupportsResponses  *bool           `json:"supportsResponses"`
			Capabilities       json.RawMessage `json:"capabilities"`
		} `json:"data"`
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			InputTokenLimit            int64    `json:"inputTokenLimit"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxModelsBody)).Decode(&payload); err != nil || (payload.Data == nil && payload.Models == nil) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, context.DeadlineExceeded)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	seen := make(map[string]bool, len(payload.Data)+len(payload.Models))
	models := make([]modelgateway.UpstreamModel, 0, len(payload.Data)+len(payload.Models))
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
		if protos := parseSupportedProtocols(item.SupportedEndpoints, item.SupportedAPIs, item.Capabilities, item.SupportsResponses); len(protos) > 0 {
			m.SupportedProtocols = protos
		}
		models = append(models, m)
	}
	for _, item := range payload.Models {
		id := strings.TrimSpace(item.Name)
		if idx := strings.LastIndex(id, "/models/"); idx >= 0 {
			id = id[idx+len("/models/"):]
		} else {
			id = strings.TrimPrefix(id, "models/")
		}
		if !modelText(id, maxModelIDLen) || seen[id] {
			continue
		}
		if len(item.SupportedGenerationMethods) > 0 && !slices.Contains(item.SupportedGenerationMethods, "generateContent") {
			continue
		}
		seen[id] = true
		m := modelgateway.UpstreamModel{
			ID:                 id,
			SupportedProtocols: []wire.Protocol{wire.Gemini},
		}
		name := strings.TrimSpace(item.DisplayName)
		if modelText(name, maxModelNameLen) && name != id {
			m.DisplayName = name
		}
		if n := item.InputTokenLimit; n > 0 && n <= 100_000_000 {
			m.ContextTokens = &n
		}
		models = append(models, m)
	}
	return models, nil
}

func parseSupportedProtocols(endpoints, apis []string, rawCaps json.RawMessage, supportsResponses *bool) []wire.Protocol {
	var out []wire.Protocol
	add := func(p wire.Protocol) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, raw := range append(append([]string(nil), endpoints...), apis...) {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case s == "chat" || s == "openai" || strings.HasSuffix(s, "/chat/completions"):
			add(wire.Chat)
		case s == "responses" || strings.HasSuffix(s, "/responses"):
			add(wire.Responses)
		case s == "anthropic" || s == "messages" || strings.HasSuffix(s, "/messages"):
			add(wire.Anthropic)
		case s == "gemini" || strings.Contains(s, "generatecontent"):
			add(wire.Gemini)
		}
	}
	if len(rawCaps) > 0 && rawCaps[0] == '{' {
		var caps struct {
			OpenAI    *bool `json:"openai"`
			Chat      *bool `json:"chat"`
			Responses *bool `json:"responses"`
			Anthropic *bool `json:"anthropic"`
		}
		if json.Unmarshal(rawCaps, &caps) == nil {
			if (caps.OpenAI != nil && *caps.OpenAI) || (caps.Chat != nil && *caps.Chat) {
				add(wire.Chat)
			}
			if caps.Responses != nil && *caps.Responses {
				add(wire.Responses)
			}
			if caps.Anthropic != nil && *caps.Anthropic {
				add(wire.Anthropic)
			}
		}
	}
	if supportsResponses != nil && *supportsResponses {
		add(wire.Responses)
	}
	return out
}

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

func (p *Plugin) passthrough(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (result modelgateway.CallResult, rerr error) {
	up := req.Upstream
	method := req.Method
	if method == "" {
		method = http.MethodPost
	}
	reqPath := req.Path
	reqQuery := req.Query
	if up.Protocol == wire.Gemini && method == http.MethodPost {
		if _, action, ok := wire.ParseGeminiAction(reqPath); ok {
			if up.Model != "" {
				reqPath = "v1beta/models/" + url.PathEscape(up.Model) + ":" + action
			}
			if action == "streamGenerateContent" {
				q, _ := url.ParseQuery(reqQuery)
				if q == nil {
					q = url.Values{}
				}
				if q.Get("alt") == "" {
					q.Set("alt", "sse")
				}
				reqQuery = q.Encode()
			}
		}
	}
	var body []byte
	if method != http.MethodGet && method != http.MethodHead {
		body = compatBody(up.Protocol, req.Body, up.Model, req.Meta.Stream)
	}
	parentCtx := ctx
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	var gate *firstTokenGate
	if req.Meta.Stream && req.FirstTokenTimeout > 0 {
		gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
		defer gate.stop()
	}
	res, err := p.send(ctx, method, up, reqPath, reqQuery, req.Header, p.extra(req), body, req.Meta.Stream)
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
		p.subscriptionMetaInto(&result, up, res.Header)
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
					p.subscriptionMetaInto(&result, up, res.Header)
					errBody2, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
					return modelgateway.CallResult{StatusCode: res.StatusCode, BackendTraceID: result.BackendTraceID, ObservedQuota: result.ObservedQuota, ObservedCreditsActive: result.ObservedCreditsActive}, p.classifyBodyErrorForUpstream(up, res.StatusCode, errBody2, res.Header.Get("Retry-After"), req.EchoUpstreamError)
				}
				goto handleOK
			}
		}
		return modelgateway.CallResult{StatusCode: status, BackendTraceID: result.BackendTraceID, ObservedQuota: result.ObservedQuota, ObservedCreditsActive: result.ObservedCreditsActive}, p.classifyBodyErrorForUpstream(up, status, errBody, retryHdr, req.EchoUpstreamError)
	}
handleOK:
	defer func() { _ = res.Body.Close() }()
	defer p.traceInto(&result, res.Header)
	defer p.subscriptionMetaInto(&result, up, res.Header)
	ct := res.Header.Get("Content-Type")
	streamBody, sse, serr := wire.SniffEventStream(ct, res.Body)
	if serr != nil {
		if gate.expired() {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
		}
		if parentCtx.Err() != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
		}
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(serr))
	}
	if sse && !wire.IsEventStreamContentType(ct) {
		ct = "text/event-stream"
	}
	var bodyReader io.Reader
	var firstContentAt time.Time
	if sse {
		buffered, errPayload, empty, perr := peekSSEFirstEvent(streamBody)
		if perr != nil {
			clear(buffered)
			if gate.expired() {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
			}
			if parentCtx.Err() != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
			}
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(perr))
		}
		if errPayload != nil {
			gate.stop()
			clear(buffered)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, classifyBodyErrorWithEcho(res.StatusCode, errPayload, res.Header.Get("Retry-After"), p.clock, req.EchoUpstreamError)
		}
		if empty && isInferencePath(up.Protocol, method, req.Path) {
			gate.stop()
			clear(buffered)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
		}
		if gate != nil {
			held, fcAt, herr := holdUntilFirstContent(parentCtx, gate, up.Protocol, res.StatusCode, buffered, streamBody)
			if herr != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, herr
			}
			buffered, firstContentAt = held, fcAt
		}
		bodyReader = io.MultiReader(bytes.NewReader(buffered), streamBody)
	} else {
		gate.stop()
		peeked, perr := io.ReadAll(io.LimitReader(streamBody, maxErrorBody))
		if perr != nil {
			clear(peeked)
			if parentCtx.Err() != nil {
				return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
			}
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
		bodyReader = io.MultiReader(bytes.NewReader(peeked), streamBody)
	}
	if sse && !req.Meta.Stream && up.UpstreamProvider == domain.UpstreamChatGPT && up.Protocol == wire.Responses && isInferencePath(up.Protocol, method, req.Path) {
		// ChatGPT Codex backend always forces stream=true; collect SSE back into JSON for non-streaming Responses callers.
		ir, perr := translate.ParseRequest(wire.Responses, req.Body)
		if perr != nil {
			ir = &translate.Request{Model: up.Model}
		}
		if ir.Model == "" {
			ir.Model = up.Model
		}
		sniff := meter.NewSniffer(up.Protocol, "text/event-stream")
		rd := io.TeeReader(bodyReader, sniff)
		reply, trOut, terr := translate.Collect(wire.Responses, wire.Responses, ir, rd, translate.Options{Clock: p.clock, LoopGuard: req.LoopGuard})
		out := modelgateway.CallResult{
			Usage:        sniff.Usage(),
			Complete:     sniff.Whole() && !sniff.Failed(),
			StreamFailed: sniff.Failed(),
		}
		if !firstContentAt.IsZero() {
			out.FirstContentAt = firstContentAt
		} else {
			out.FirstContentAt = sniff.FirstContentAt()
		}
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
	if sse && up.UpstreamProvider == domain.UpstreamCopilot && up.Protocol == wire.Chat {
		bodyReader = copilot.NewChatObjectBackfillReader(bodyReader)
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
		// Full reply + usage already flushed before client closed (e.g. Codex after response.completed); treat as complete, not abort.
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
		return out, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	}
	return out, nil
}

func (p *Plugin) translated(ctx context.Context, client wire.Protocol, req modelgateway.CallRequest, w http.ResponseWriter) (result modelgateway.CallResult, rerr error) {
	up := req.Upstream
	if !translate.Supported(client, up.Protocol) || (req.Method != "" && req.Method != http.MethodPost) ||
		!translate.IsInferencePath(client, req.Path) {
		return modelgateway.CallResult{}, modelgateway.ErrUnsupported
	}
	ir, err := translate.ParseRequest(client, req.Body)
	if err != nil {
		return modelgateway.CallResult{}, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	if client == wire.Gemini {
		if ir.Model == "" {
			ir.Model = req.Meta.Model
		}
		ir.Stream = req.Meta.Stream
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
	upPath, upQuery := translate.UpstreamPathAndQuery(up.Protocol, model, true, req.Query)
	// the client's own anthropic-* headers are for its protocol, not the upstream's
	res, err := p.send(ctx, http.MethodPost, up, upPath, upQuery, nil, p.extra(req), body, true)
	// Do not clear(body): RoundTripper may still read body/GetBody after returning headers.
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
		p.subscriptionMetaInto(&result, up, res.Header)
		_ = res.Body.Close()
		if up.Protocol == wire.Anthropic && isAdaptiveThinkingRefusal(status, errBody) {
			if adapted, ok := rewriteThinkingAdaptive(body); ok {
				clear(errBody)
				if stream && req.FirstTokenTimeout > 0 {
					gate = startFirstTokenGate(req.FirstTokenTimeout, cancel)
					defer gate.stop()
				}
				res, err = p.send(ctx, http.MethodPost, up, upPath, upQuery, nil, p.extra(req), adapted, true)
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
					p.subscriptionMetaInto(&result, up, res.Header)
					errBody2, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
					return modelgateway.CallResult{StatusCode: res.StatusCode, BackendTraceID: result.BackendTraceID, ObservedQuota: result.ObservedQuota, ObservedCreditsActive: result.ObservedCreditsActive}, p.classifyBodyErrorForUpstream(up, res.StatusCode, errBody2, res.Header.Get("Retry-After"), req.EchoUpstreamError)
				}
				goto handleTranslatedOK
			}
		}
		return modelgateway.CallResult{StatusCode: status, BackendTraceID: result.BackendTraceID, ObservedQuota: result.ObservedQuota, ObservedCreditsActive: result.ObservedCreditsActive}, p.classifyBodyErrorForUpstream(up, status, errBody, retryHdr, req.EchoUpstreamError)
	}
handleTranslatedOK:
	defer func() { _ = res.Body.Close() }()
	defer p.traceInto(&result, res.Header)
	defer p.subscriptionMetaInto(&result, up, res.Header)
	streamBody, sse, serr := wire.SniffEventStream(res.Header.Get("Content-Type"), res.Body)
	if serr != nil {
		if gate.expired() {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
		}
		if parentCtx.Err() != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
		}
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(serr))
	}
	if !sse {
		gate.stop()
		// Upstream ignored stream:true; check pseudo-200 JSON error before writing bytes.
		peeked, _ := io.ReadAll(io.LimitReader(streamBody, maxErrorBody))
		if pe := pseudo200JSONError(peeked, res.Header.Get("Retry-After"), p.clock); pe != nil {
			clear(peeked)
			return modelgateway.CallResult{StatusCode: res.StatusCode}, pe
		}
		clear(peeked)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	}
	buffered, errPayload, empty, perr := peekSSEFirstEvent(streamBody)
	if perr != nil {
		clear(buffered)
		if gate.expired() {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, slowStartError(res.StatusCode)
		}
		if parentCtx.Err() != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorClientAborted, res.StatusCode, parentCtx.Err())
		}
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, res.StatusCode, unreachable(perr))
	}
	if errPayload != nil {
		gate.stop()
		clear(buffered)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, classifyBodyErrorWithEcho(res.StatusCode, errPayload, res.Header.Get("Retry-After"), p.clock, req.EchoUpstreamError)
	}
	if empty {
		gate.stop()
		clear(buffered)
		return modelgateway.CallResult{StatusCode: res.StatusCode}, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	var firstContentAt time.Time
	if gate != nil {
		held, fcAt, herr := holdUntilFirstContent(parentCtx, gate, up.Protocol, res.StatusCode, buffered, streamBody)
		if herr != nil {
			return modelgateway.CallResult{StatusCode: res.StatusCode}, herr
		}
		buffered, firstContentAt = held, fcAt
	}
	sniff := meter.NewSniffer(up.Protocol, "text/event-stream")
	rd := io.TeeReader(io.MultiReader(bytes.NewReader(buffered), streamBody), sniff)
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
				contRes, serr := p.send(ctx, http.MethodPost, up, upPath, upQuery, nil, p.extra(req), contBody, true)
				if serr != nil {
					return nil, serr
				}
				if contRes.StatusCode >= http.StatusBadRequest {
					_ = contRes.Body.Close()
					return nil, translate.ErrEndedShort
				}
				cStreamBody, cSSE, cSErr := wire.SniffEventStream(contRes.Header.Get("Content-Type"), contRes.Body)
				if cSErr != nil || !cSSE {
					_ = contRes.Body.Close()
					return nil, translate.ErrEndedShort
				}
				cBuf, cErrPayload, cEmpty, cPErr := peekSSEFirstEvent(cStreamBody)
				if cPErr != nil || cErrPayload != nil || cEmpty {
					clear(cBuf)
					_ = contRes.Body.Close()
					return nil, translate.ErrEndedShort
				}
				totalUsage.Accumulate(curSniff.Usage())
				closeCurrent()
				curBody = contRes.Body
				curSniff = meter.NewSniffer(up.Protocol, "text/event-stream")
				return io.TeeReader(io.MultiReader(bytes.NewReader(cBuf), cStreamBody), curSniff), nil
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

func (p *Plugin) streamError(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
	}
	return modelgateway.NewError(modelgateway.ErrorUpstreamStream, http.StatusOK, nil)
}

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

func (p *Plugin) extra(req modelgateway.CallRequest) http.Header {
	if p.headers == nil {
		return nil
	}
	return p.headers(req)
}

// Security invariant: forwards only upstream credential, anthropic-version/beta, and plugin extra headers; never client auth/cookies/fingerprints.
func (p *Plugin) send(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if domain.IsSubscriptionUpstreamProvider(up.UpstreamProvider) {
		return p.sendSubscription(ctx, method, up, rest, query, in, extra, body, stream)
	}
	if domain.IsMagpiePluginProvider(up.UpstreamProvider) {
		return p.sendMagpiePlugin(ctx, method, up, rest, query, in, extra, body, stream)
	}
	if domain.IsCloudUpstreamProvider(up.UpstreamProvider) {
		return p.sendCloud(ctx, method, up, rest, query, in, extra, body, stream)
	}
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

func unreachable(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}

// "versioned" preserves vendor path prefixes (/api/paas/v4, /v1beta/openai) by stripping leading "v1/" on chat/responses when base has a path.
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
	case wire.Gemini:
		if strings.HasSuffix(prefix, "/v1beta") && (rest == "v1beta" || strings.HasPrefix(rest, "v1beta/")) {
			prefix = strings.TrimSuffix(prefix, "/v1beta")
		}
	default:
		if strings.HasSuffix(prefix, "/v1") && (rest == "v1" || strings.HasPrefix(rest, "v1/")) {
			prefix = strings.TrimSuffix(prefix, "/v1")
		}
	}
	u.Path = prefix + "/" + rest
	u.RawPath, u.RawQuery, u.Fragment, u.User = "", query, "", nil
	return &u, true
}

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
	} else if strings.HasSuffix(prefix, "/v1beta") && (rest == "v1beta" || strings.HasPrefix(rest, "v1beta/")) {
		prefix = strings.TrimSuffix(prefix, "/v1beta")
	}
	u.Path = prefix + "/" + rest
	u.RawPath, u.RawQuery, u.Fragment, u.User = "", query, "", nil
	return &u, true
}

// delivered is true only when settled became true on a chunk flushed while ctx was still active.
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

func writeLoopErrorEvent(w http.ResponseWriter, proto wire.Protocol) {
	rc := http.NewResponseController(w)
	var payload string
	switch proto {
	case wire.Chat:
		payload = "\n\ndata: {\"error\":{\"type\":\"api_error\",\"message\":\"" + loopDetectedMessage + "\"}}\n\n"
	case wire.Responses:
		payload = "\n\nevent: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"" + loopDetectedMessage + "\"}}}\n\n"
	case wire.Gemini:
		payload = "\n\ndata: {\"error\":{\"code\":500,\"status\":\"INTERNAL\",\"message\":\"" + loopDetectedMessage + "\"}}\n\n"
	default:
		payload = "\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"" + loopDetectedMessage + "\"}}\n\n"
	}
	_, _ = io.WriteString(w, payload)
	_ = rc.Flush()
}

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
	if domain.IsSubscriptionUpstreamProvider(up.UpstreamProvider) {
		return p.probeSubscription(ctx, up)
	}
	if domain.IsMagpiePluginProvider(up.UpstreamProvider) {
		return p.checkMagpiePlugin(ctx, up)
	}
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	path := "v1/models"
	if up.Protocol == wire.Gemini {
		path = "v1beta/models"
	}
	res, err := p.send(ctx, http.MethodGet, up, path, "", nil, nil, nil, false)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxErrorBody))
	_ = res.Body.Close()
	return res.StatusCode, nil
}
