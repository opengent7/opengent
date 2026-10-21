package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// ErrModelRouteNotFound 表示请求的模型不是租户已发布的路由组，或路由组不允许实例所在的项目使用。模型网关对这些情形一律
// 返回 404，不区分原因（不泄露其他项目的路由组是否存在）。
var ErrModelRouteNotFound = errors.New("model route not found")

// ModelGateway 是模型网关路径（`/m/{protocol}/…`，M6 L，D-077）的 Host：配置来自 config.ModelGateway，依赖由 app 注入。
type ModelGateway struct {
	// Limits 是请求体大小与读取时限。
	Limits wire.Limits
	// Routes 解析路由组与账户凭据（service 层实现）；为 nil 时开关打开也只鉴权，之后一律 404。
	Routes ModelRouteResolver
	// Plugins 按 plugin_key 注册的插件（阶段 1 只有自有内核 native.PluginKey）；没有插件的连接不参与路由。
	Plugins map[string]modelgateway.Plugin
	// Registry 持有按租户隔离的路由状态（冷却、轮转、并发、每分钟请求数、会话粘连）。为 nil 时每个请求使用新的状态。
	Registry *route.Registry
	// MaxAttempts 是一次请求在首字节之前最多尝试的上游次数（≤ 0 时为 3）。
	MaxAttempts int
	// AccountLimits 是账户的同时请求数与每分钟请求数上限的默认值（0 为不限）；账户自己设置了限制时以账户为准
	// （ModelRoute.AccountLimits）。
	AccountLimits route.Limits
}

// ModelRouteResolver 为模型网关解析路由（service 层实现）。两个方法都在调用方的租户作用域内查询，每次请求都查库校验，
// 路由组停用、改发布版本、连接或账户停用立即生效。
type ModelRouteResolver interface {
	// ResolveModelRoute 按请求的模型 slug 找到租户已发布的路由组及其当前发布版本：路由组必须允许 caller 的项目使用；成员只保留
	// 连接启用、允许该项目、目录条目启用且支持成员协议的，并带上连接下启用的账户。找不到或不允许时返回 ErrModelRouteNotFound。
	ResolveModelRoute(ctx context.Context, caller Upstream, model string) (ModelRoute, error)
	// ModelCredential 解密账户的上游凭据（只在本次尝试的内存中使用）：账户与连接必须仍然启用、密钥用途必须是
	// upstream_credential。账户已不可用时返回 ErrCredentialDenied。
	ModelCredential(ctx context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error)
}

// ModelRoute 是一次请求解析出的路由：路由组、发布版本、策略与成员（含账户），以及每个连接的上游地址。不含凭据。
type ModelRoute struct {
	RouteGroupID string
	RevisionID   string
	Strategy     string
	Members      []route.Member
	// BaseURLs 是连接 ID → 上游地址（路径接在其后，例如 https://api.anthropic.com + v1/messages）。
	BaseURLs map[string]*url.URL
	// AccountLimits 是设置了调度限制的账户（账户 ID → 限制，字段为 nil 时用 ModelGateway.AccountLimits 的默认值）。
	AccountLimits map[string]domain.AccountLimits
}

// memberLimits 把成员的账户限制解析为调度限制：默认值来自配置，账户设置的字段覆盖默认值。
func (g *ModelGateway) memberLimits(m route.Member, overrides map[string]domain.AccountLimits) route.Member {
	m.Limits = g.AccountLimits
	for _, acct := range m.Accounts {
		l, ok := overrides[acct]
		if !ok {
			continue
		}
		if m.AccountLimits == nil {
			m.AccountLimits = map[string]route.Limits{}
		}
		conc, rpm := l.Effective(g.AccountLimits.MaxConcurrency, g.AccountLimits.MaxRPM)
		m.AccountLimits[acct] = route.Limits{MaxConcurrency: conc, MaxRPM: rpm}
	}
	return m
}

func (g *ModelGateway) attempts() int {
	if g.MaxAttempts <= 0 {
		return 3
	}
	return g.MaxAttempts
}

// serveModelGateway 处理 `/m/{protocol}/{path}`：
//
//  1. 协议段必须是已开放的协议（否则 404，不鉴权、不记账）；按实例限流；鉴权是 `/p/` 的第一段（实例当前证书、实例占用计算
//     资源），不满足 403。
//  2. 读取请求体（大小与读取时限受 Limits 约束），只经 meter.ReadRequestMeta 取 model 与 stream（D-076）。
//  3. 按 model 解析租户已发布的路由组版本（不在允许的项目内同样 404），展开为"成员 × 账户"候选，排除客户端协议无法转换到的
//     上游协议与未注册插件的连接；按租户路由状态排序（冷却、沉底、会话粘连）。
//  4. 依次尝试：每次尝试前才解密该账户的上游凭据（只在内存中），调用插件；首字节之前的可切换失败按顺序有界切换
//     （route.Dispatch）。全部失败时按客户端协议写 OpenGent 的固定错误（上游错误正文不回显）。
//  5. 写一条请求账本事件：最终尝试的连接与账户、路由组与版本、请求与回答的模型、上游响应 ID 与 meter 提取的 Token。
//
// 正文只在本请求的内存中（用于协议转换与会话前缀哈希，D-078），不进入日志、事件与错误；上游 Key 只在 Gateway 内存中。
func (p *CredentialProxy) serveModelGateway(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	seg, path, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !p.allow(w, instanceID, proto) {
		return
	}
	g := p.ModelGateway
	start := time.Now()
	caller, err := p.Resolver.ResolveCaller(r.Context(), instanceID, serial)
	rec := modelRequest{proxy: p, r: r, up: caller, instanceID: instanceID, path: domain.LLMPathModelGateway, start: start}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	var (
		status              int
		outcome, errorClass string
		bytesIn             int64
		attempts            int
	)
	defer func() {
		rec.record(status, outcome, errorClass, bytesIn, cw.n)
		p.Logger.InfoContext(r.Context(), "model gateway request",
			"instance_id", instanceID, "tenant_id", caller.TenantID, "protocol", string(proto), "method", r.Method,
			"status", status, "outcome", outcome, "error_class", errorClass, "route_group_id", rec.gateway.RouteGroupID,
			"revision_id", rec.gateway.RevisionID, "provider_id", rec.gateway.ProviderID, "account_id", rec.gateway.AccountID,
			"attempts", attempts, "usage_status", rec.gateway.UsageStatus, "duration_ms", time.Since(start).Milliseconds())
	}()
	fail := func(code int, o, class string, e errs.Code, msg string) {
		status, outcome, errorClass = code, o, class
		wire.WriteError(cw, proto, code, e, msg)
	}
	switch {
	case errors.Is(err, ErrCredentialDenied):
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePermissionDenied, "model gateway access denied")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model gateway caller", "instance_id", instanceID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}

	body, code, err := wire.ReadRequestBody(cw, r, g.Limits)
	defer clear(body)
	bytesIn = int64(len(body))
	if err != nil {
		msg, e := "the request body could not be read", errs.CodeInvalidArgument
		if code == http.StatusRequestEntityTooLarge {
			msg, e = "the request body is too large", errs.CodePayloadTooLarge
		}
		fail(code, domain.LLMStatusFailed, domain.LLMErrorBadRequest, e, msg)
		return
	}
	meta, err := meter.ReadRequestMeta(body)
	if err != nil || meta.Model == "" {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"the request must be a JSON object naming a model")
		return
	}
	rec.gateway.RequestedModel = meta.Model

	var rt ModelRoute
	if g.Routes == nil {
		err = ErrModelRouteNotFound
	} else {
		rt, err = g.Routes.ResolveModelRoute(r.Context(), caller, meta.Model)
	}
	switch {
	case errors.Is(err, ErrModelRouteNotFound):
		fail(http.StatusNotFound, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeNotFound, "the model is not available to this instance")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model route", "instance_id", instanceID, "tenant_id", caller.TenantID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}
	rec.gateway.RouteGroupID, rec.gateway.RevisionID = rt.RouteGroupID, rt.RevisionID

	members := make([]route.Member, len(rt.Members))
	for i, m := range rt.Members {
		members[i] = g.memberLimits(m, rt.AccountLimits)
	}
	cands := route.Candidates(members, func(m route.Member) bool {
		_, plugged := g.Plugins[m.PluginKey]
		return plugged && rt.BaseURLs[m.ProviderID] != nil && (m.Protocol == proto || translate.Supported(proto, m.Protocol))
	})
	if len(cands) == 0 {
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable, errs.CodeUnavailable,
			"no upstream is available for this model")
		return
	}
	state := p.routeState(caller.TenantID)
	sticky := ""
	if len(cands) > 1 {
		sticky = route.SessionKey(instanceID+"|"+rt.RevisionID, r.Header, translate.PrefixHash(proto, body))
	}
	ordered := state.Order(rt.Strategy, rt.RevisionID, cands, sticky)

	var last modelgateway.CallResult
	out := state.Dispatch(r.Context(), ordered, g.attempts(), func(ctx context.Context, c route.Candidate) (bool, error) {
		cred, err := g.Routes.ModelCredential(ctx, caller.TenantID, c.ProviderID, c.AccountID)
		switch {
		case errors.Is(err, ErrCredentialDenied):
			// the account was disabled or removed since the route was read: try the next one
			last = modelgateway.CallResult{}
			return false, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		case err != nil:
			p.Logger.ErrorContext(ctx, "load model gateway credential", "tenant_id", caller.TenantID,
				"provider_id", c.ProviderID, "account_id", c.AccountID, "error", err)
			last = modelgateway.CallResult{}
			return false, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
		res, err := g.Plugins[c.PluginKey].Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{BaseURL: rt.BaseURLs[c.ProviderID], Protocol: c.Protocol, Model: c.BackendModel, Credential: cred},
			Protocol: proto, Method: r.Method, Path: path, Query: r.URL.RawQuery, Header: r.Header, Body: body, Meta: meta,
		}, cw)
		last = res
		return res.Wrote, err
	})
	attempts = out.Tried
	if out.Tried > 0 {
		rec.gateway.ProviderID, rec.gateway.AccountID = out.Last.ProviderID, out.Last.AccountID
	}
	usageOf(&rec.gateway, last)
	outcome, errorClass = llmOutcome(out.Err)
	status = cw.status
	if out.Err != nil && !out.Wrote {
		native.WriteError(cw, proto, out.Err)
		status = cw.status
	}
	if out.Err == nil && sticky != "" {
		state.Stick(sticky, out.Last)
	}
}

// routeState 是租户的路由状态；没有注入 Registry 时每个请求用新的状态（只在测试中）。
func (p *CredentialProxy) routeState(tenantID string) *route.State {
	if p.ModelGateway.Registry == nil {
		return route.NewRegistry(route.Options{Clock: p.Clock}).Tenant(tenantID)
	}
	return p.ModelGateway.Registry.Tenant(tenantID)
}

// usageOf fills the event's served model, response ID and tokens from the last attempt's metered usage
// (D-076): complete when the reply reported its usage and ended whole, partial when it reported some and
// was cut short, unknown when it reported none (never counted as 0).
func usageOf(e *ModelRequestEvent, res modelgateway.CallResult) {
	u := res.Usage
	e.ServedModel, e.BackendRequestID = u.Served, u.ResponseID
	e.UsageStatus = domain.LLMUsageUnknown
	if u.Input+u.Output+u.CacheRead+u.CacheWrite == 0 {
		return
	}
	e.UsageStatus = domain.LLMUsagePartial
	if res.Complete && !res.StreamFailed {
		e.UsageStatus = domain.LLMUsageComplete
	}
	e.InputTokens, e.OutputTokens = int64(u.Input), int64(u.Output)
	e.CacheReadTokens, e.CacheWriteTokens = int64(u.CacheRead), int64(u.CacheWrite)
}

// llmOutcome maps a plugin error to the ledger's status and error class (domain.LLM*): credential refusals
// and rate limits are upstream_http failures, an unsupported request a bad request.
func llmOutcome(err error) (outcome, errorClass string) {
	switch modelgateway.Classify(err) {
	case "":
		return domain.LLMStatusSucceeded, domain.LLMErrorNone
	case modelgateway.ErrorClientAborted:
		return domain.LLMStatusAborted, domain.LLMErrorClientAborted
	case modelgateway.ErrorBadRequest, modelgateway.ErrorUnsupported:
		return domain.LLMStatusFailed, domain.LLMErrorBadRequest
	case modelgateway.ErrorAuth, modelgateway.ErrorRateLimited, modelgateway.ErrorUpstreamHTTP:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamHTTP
	case modelgateway.ErrorUpstreamUnreachable:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable
	case modelgateway.ErrorUpstreamStream:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamStream
	}
	return domain.LLMStatusFailed, domain.LLMErrorInternal
}
