package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 有状态 continuation（plan-model-gateway-plugins.md §4.4、§5.2，D-085）。OpenAI Responses 的回复被上游保存后，它的 ID 可以作为下一次
// 请求的 previous_response_id；上游只在产生它的连接（自有连接还要同一账户）上认得它。Gateway 在这样的回复结束前登记绑定（只存响应 ID 的
// 哈希），之后带 previous_response_id 的请求：
//
//   - 按调用方（租户、项目、成员、实例或虚拟 Key）查找绑定，查不到、已过期或属于其他调用方都是 CONTINUATION_EXPIRED（不区分原因）；
//   - 只发往绑定的连接与账户，读取绑定的发布版本快照（不是当前发布版本），每次重新校验当前授权：路由组仍发布且允许项目、连接 / 账户 /
//     目录条目 / 插件仍可用、仍是同协议直通，否则 CONTINUATION_REVOKED；
//   - 只尝试一次：不切换到其他候选、不回退到最新版本（失败按上游错误原样分类）。
//
// 只有声明了 modelgateway.CapabilityResponsesContinuation 的插件（自有内核）的回复登记绑定；三个外部后端不能保证把 continuation
// 发回保存它的上游账户，经它们的回复不登记（继续得到 CONTINUATION_EXPIRED），此前登记的这类绑定继续时为 CONTINUATION_UNSUPPORTED。
// 例外（第 195 项）：租户管理员确认 New API / Sub2API 连接的模型在后端只有一个上游账户（single_upstream_account）时，该连接的回复
// 与自有连接一样登记绑定、按同样的规则继续；确认撤销后不再登记，已有的绑定继续时为 CONTINUATION_UNSUPPORTED。
//
// Anthropic Messages 与 Chat Completions 没有服务端保存的状态（每次请求带完整上下文），总是无状态请求。
var (
	// ErrContinuationNotFound 表示调用方没有该响应 ID 的有效绑定（未知、过期、其他调用方的，或回复没有被登记）。
	ErrContinuationNotFound = errors.New("model continuation not found")
	// ErrContinuationRevoked 表示绑定的路由组、发布版本、连接、账户、目录条目或插件已不可用（撤销优先于旧快照）。
	ErrContinuationRevoked = errors.New("model continuation revoked")
	// ErrContinuationModelMismatch 表示请求的模型不是绑定的路由组的模型 slug。
	ErrContinuationModelMismatch = errors.New("model continuation names another model")
)

// ContinuationCaller 是绑定的归属：只有同一租户、项目、成员，以及同一实例（CallerKind = instance）或同一虚拟 Key（virtual_key）
// 能使用绑定。
type ContinuationCaller struct {
	TenantID     string
	ProjectID    string
	UserID       string
	CallerKind   string
	InstanceID   string
	VirtualKeyID string
}

// ContinuationBinding 是一次可被继续的回复的路由：响应 ID 的哈希（domain.ContinuationHash，不含原文）、路由组与发布版本、成员在
// 版本快照中的序号、连接与账户（外部连接为空），以及有效期。
type ContinuationBinding struct {
	ResponseHash string
	RouteGroupID string
	RevisionID   string
	MemberIndex  int
	ProviderID   string
	AccountID    string
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

// ContinuationResolver 保存与解析 continuation 绑定（service 层实现，数据库，多个 Gateway 副本共用）。都在调用方租户的作用域内。
type ContinuationResolver interface {
	// RecordContinuation 登记绑定；同一响应哈希已有绑定时不改写、不报错。
	RecordContinuation(ctx context.Context, c ContinuationCaller, b ContinuationBinding) error
	// LookupContinuation 返回调用方在 now 仍有效的绑定；没有时返回 ErrContinuationNotFound。
	LookupContinuation(ctx context.Context, c ContinuationCaller, responseHash string, now time.Time) (ContinuationBinding, error)
	// ResolveContinuationRoute 按绑定读取其发布版本快照中的那个成员，并按当前状态校验（与 ModelRouteResolver.ResolveModelRoute 相同的
	// 过滤，路由组必须仍是发布状态且允许 caller 的项目，model 必须是路由组当前的模型 slug，租户策略 continuation_model_mismatch=ignore
	// 时除外）：返回只含该成员与绑定账户的路由（RevisionID 为绑定的版本）。不可用时返回 ErrContinuationRevoked，模型不同返回
	// ErrContinuationModelMismatch。
	ResolveContinuationRoute(ctx context.Context, caller Upstream, model string, b ContinuationBinding) (ModelRoute, error)
}

// continuationCaller 是绑定的归属（虚拟 Key 调用按 Key 隔离，即使 Key 绑定了实例）。
func (c ModelCaller) continuationCaller() ContinuationCaller {
	return ContinuationCaller{
		TenantID: c.TenantID, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.callerKind(),
		InstanceID: c.InstanceID, VirtualKeyID: c.VirtualKeyID,
	}
}

// continuationTTL 是绑定的有效期（配置 model_gateway.continuation_ttl；未设置时为 domain.DefaultContinuationTTL）。
func (g *ModelGateway) continuationTTL() time.Duration {
	if g.ContinuationTTL <= 0 {
		return domain.DefaultContinuationTTL
	}
	return g.ContinuationTTL
}

// continuationRoute 解析 continuation 请求的路由：查找调用方的绑定，再按当前授权校验绑定的成员。没有注入 Continuations 时没有任何
// 绑定（ErrContinuationNotFound）。
func (g *ModelGateway) continuationRoute(ctx context.Context, p *CredentialProxy, mc ModelCaller, model, responseID string) (ModelRoute, error) {
	if g.Continuations == nil {
		return ModelRoute{}, ErrContinuationNotFound
	}
	b, err := g.Continuations.LookupContinuation(ctx, mc.continuationCaller(), domain.ContinuationHash(responseID), p.now().UTC())
	if err != nil {
		return ModelRoute{}, err
	}
	rt, err := g.Continuations.ResolveContinuationRoute(ctx, mc.Upstream, model, b)
	if err != nil {
		return ModelRoute{}, err
	}
	if !domain.VirtualKeyAllowsRouteGroup(mc.RouteGroupIDs, rt.RouteGroupID) {
		return ModelRoute{}, ErrContinuationRevoked
	}
	return rt, nil
}

// keepsContinuations 报告候选的回复能否被继续：插件声明有状态 continuation（modelgateway.CapabilityResponsesContinuation），即保证
// 上游保存回复的账户就是之后继续它的账户；或者外部连接经租户管理员确认后端只有一个上游账户（singleAccount，第 195 项，只有 New API
// 与 Sub2API 能开启，见 domain.SingleUpstreamAccountPlugin）。自有内核声明（Host 选定账户）；外部后端在自己的渠道 / 账户之间调度
// （New API 按渠道亲和缓存、Sub2API 按 1 小时的粘性会话，被绑定的渠道 / 账户不可用时都改发到别处；CLIProxyAPI 把 Responses 转成
// Chat），不声明，未确认时经它们的回复不登记绑定（plan §5.2“后端不能保证时，不发布该有状态能力”）。
func keepsContinuations(plugin modelgateway.Plugin, singleAccount bool) bool {
	m := plugin.Manifest()
	if m.CapabilityStatus(modelgateway.CapabilityResponsesContinuation) == modelgateway.CapabilitySupported {
		return true
	}
	return singleAccount && m.Kind == modelgateway.KindExternalConnector && domain.SingleUpstreamAccountPlugin(m.PluginKey)
}

// memberIndex 是候选成员在发布版本快照中的序号（ModelRoute.MemberIndexes；没有时按 Members 的序号）。
func (rt ModelRoute) memberIndex(member int) int {
	if member >= 0 && member < len(rt.MemberIndexes) {
		return rt.MemberIndexes[member]
	}
	return member
}

// recordContinuation 登记 c 在 rt 下产生的、响应 ID 为 id 的回复的绑定；失败只记 Warn（之后继续它的请求得到 CONTINUATION_EXPIRED），
// 日志不含响应 ID 与哈希。ID 不能用作 previous_response_id（domain.ValidResponseID：超过 domain.MaxResponseIDLen、含空白或控制
// 字符）时不登记，只记 Debug（ID 的长度）。脱离请求取消（客户端在回复结束后立即断开也登记）。
func (g *ModelGateway) recordContinuation(ctx context.Context, p *CredentialProxy, caller ContinuationCaller, rt ModelRoute, c route.Candidate, id string) {
	if g.Continuations == nil || id == "" {
		return
	}
	if !domain.ValidResponseID(id) {
		// the reply cannot be continued through the gateway (continuing it gets CONTINUATION_EXPIRED); only the
		// ID's length goes into the log, never the ID or its hash
		p.Logger.DebugContext(ctx, "model continuation not recorded: response id unusable", "tenant_id", caller.TenantID,
			"route_group_id", rt.RouteGroupID, "provider_id", c.ProviderID, "response_id_len", len(id),
			"max_response_id_len", domain.MaxResponseIDLen)
		return
	}
	now := p.now().UTC()
	b := ContinuationBinding{
		ResponseHash: domain.ContinuationHash(id), RouteGroupID: rt.RouteGroupID, RevisionID: rt.RevisionID,
		MemberIndex: rt.memberIndex(c.Member), ProviderID: c.ProviderID, AccountID: c.AccountID,
		CreatedAt: now, ExpiresAt: domain.ContinuationExpiry(now, g.continuationTTL()),
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.usageTimeout())
	defer cancel()
	if err := g.Continuations.RecordContinuation(ctx, caller, b); err != nil {
		p.Logger.WarnContext(ctx, "record model continuation binding", "tenant_id", caller.TenantID,
			"route_group_id", b.RouteGroupID, "revision_id", b.RevisionID, "provider_id", b.ProviderID, "error", err)
	}
}

// continuationWriter 在同协议直通的 Responses 流写给客户端之前读一遍（meter.Sniffer，只有 D-076 白名单字段）：终止事件
// （response.completed / response.incomplete）经过时先调用 onEnd 登记绑定，再把这段字节写给客户端，客户端看到回复结束时绑定已经在
// 数据库中（之后马上发出的 continuation 不会查不到）。非流式回复不在这里读取（Host 在调用返回后用插件报告的响应 ID 登记）。
type continuationWriter struct {
	http.ResponseWriter
	onEnd func(responseID string)
	sniff *meter.Sniffer
	// fired：onEnd 已被调用；off：回复不是 SSE，不读取。
	fired, off bool
}

// Write 在转发流式响应前观察终态元数据，以便及时登记 continuation 绑定。
func (w *continuationWriter) Write(b []byte) (int, error) {
	if !w.off && !w.fired {
		if w.sniff == nil {
			ct := w.Header().Get("Content-Type")
			if !strings.HasPrefix(ct, "text/event-stream") {
				w.off = true
				return w.ResponseWriter.Write(b)
			}
			w.sniff = meter.NewSniffer(wire.Responses, ct)
		}
		_, _ = w.sniff.Write(b)
		if id, ok := w.sniff.Ended(); ok {
			w.fired = true
			w.onEnd(id)
		}
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap 让插件经 http.ResponseController 刷新底层连接。
func (w *continuationWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush 刷新底层连接（插件以 http.Flusher 断言时）。
func (w *continuationWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
