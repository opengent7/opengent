package gateway

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type DecisionTarget struct {
	ProviderID       string
	BaseURL          *url.URL
	PathStyle        string
	AuthHeader       string
	Protocol         wire.Protocol
	BackendModel     string
	UpstreamProvider string
	CloudConfig      domain.UpstreamCloudConfig
	PluginDefaultURL bool
	Accounts         []string
	TimeoutMS        int
	Hints            []string
	Price            *ModelPriceSnapshot
}

func (p *CredentialProxy) piiSession(tenantID string) *pii.Session {
	if p.ModelGateway.PIIRegistry == nil {
		return pii.NewRegistry(1).NewSession(tenantID)
	}
	return p.ModelGateway.PIIRegistry.NewSession(tenantID)
}

type contentRouteOutcome struct {
	Source     string
	RuleID     string
	Confidence string
}

func contentRoutingMaxLastUserBytes(rt ModelRoute) int {
	if rt.ContentRouting != nil {
		for _, r := range rt.ContentRouting.Rules {
			if len(r.Keywords) > 0 {
				return -1
			}
		}
	}
	if rt.DecisionTarget != nil {
		return contentroute.MaxDecisionExcerptBytes
	}
	return 0
}

func (g *ModelGateway) applyContentRoutingWithFeatures(
	ctx context.Context,
	p *CredentialProxy,
	r *http.Request,
	proto wire.Protocol,
	mc ModelCaller,
	rt ModelRoute,
	ordered []route.Candidate,
	reqBody []byte,
	reqTokens int64,
	precomputed *contentroute.Features,
	topFields []wire.TopLevelField,
) ([]route.Candidate, []byte, contentRouteOutcome, bool) {
	if !rt.ContentRoutingEnabled || !rt.ContentRouting.Active() {
		return ordered, reqBody, contentRouteOutcome{}, false
	}
	var features contentroute.Features
	maxLastUser := contentRoutingMaxLastUserBytes(rt)
	switch {
	case precomputed != nil:
		features = *precomputed
	case len(topFields) > 0:
		if pf, cr, ok := mgpolicy.ExtractFeaturesFromFieldsForContentRoute(proto, reqBody, topFields, maxLastUser); ok {
			features = contentroute.Features{
				HasTools:     pf.HasTools,
				HasImages:    pf.HasImages,
				MessageChars: cr.MessageChars,
				LastUserText: cr.LastUserText,
			}
		}
	default:
		if pf, cr, ok := mgpolicy.ExtractFeaturesForContentRoute(proto, reqBody, maxLastUser); ok {
			features = contentroute.Features{
				HasTools:     pf.HasTools,
				HasImages:    pf.HasImages,
				MessageChars: cr.MessageChars,
				LastUserText: cr.LastUserText,
			}
		}
	}
	var outcome contentRouteOutcome
	dec, ok := contentroute.MatchRule(rt.ContentRouting.Rules, features)
	if ok {
		outcome = contentRouteOutcome{
			Source:     "rule",
			RuleID:     dec.RuleID,
			Confidence: domain.ContentRouteConfidenceExactRule,
		}
	} else if rt.DecisionTarget != nil {
		dec, ok = g.runDecisionModel(ctx, p, r, mc, rt, features)
		if ok {
			outcome = contentRouteOutcome{
				Source:     "decision_model",
				Confidence: dec.Confidence,
			}
		} else {
			return ordered, reqBody, contentRouteOutcome{
				Source:     "decision_model",
				Confidence: domain.ContentRouteConfidenceFallback,
			}, false
		}
	}
	if !ok {
		return ordered, reqBody, contentRouteOutcome{}, false
	}
	var nextOrdered []route.Candidate
	if fits, tooSmall := route.RoomySplit(ordered, reqTokens); len(tooSmall) > 0 {
		promoted := contentroute.PromoteMember(fits, rt.MemberIndexes, dec.MemberIndex)
		nextOrdered = make([]route.Candidate, 0, len(ordered))
		nextOrdered = append(nextOrdered, promoted...)
		nextOrdered = append(nextOrdered, tooSmall...)
	} else {
		nextOrdered = contentroute.PromoteMember(ordered, rt.MemberIndexes, dec.MemberIndex)
	}
	nextBody := reqBody
	appliedEffort := false
	if dec.ReasoningEffort != "" {
		nextBody = contentroute.ApplyReasoningEffort(proto, reqBody, dec.ReasoningEffort)
		appliedEffort = true
	}
	return nextOrdered, nextBody, outcome, appliedEffort
}

func (g *ModelGateway) runDecisionModel(
	ctx context.Context,
	p *CredentialProxy,
	r *http.Request,
	mc ModelCaller,
	rt ModelRoute,
	features contentroute.Features,
) (contentroute.Decision, bool) {
	dt := rt.DecisionTarget
	if dt == nil || dt.BaseURL == nil || len(dt.Accounts) == 0 {
		return contentroute.Decision{}, false
	}
	plugin, ok := g.Plugins[native.PluginKey]
	if !ok {
		return contentroute.Decision{}, false
	}
	memberCount := len(rt.Members)
	for _, idx := range rt.MemberIndexes {
		if idx+1 > memberCount {
			memberCount = idx + 1
		}
	}
	if memberCount <= 0 {
		return contentroute.Decision{}, false
	}

	timeout := time.Duration(dt.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = domain.DefaultDecisionTimeoutMS * time.Millisecond
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	accountID := dt.Accounts[0]
	cred, err := g.loadProbeCredential(dctx, mc.TenantID, dt.ProviderID, accountID, rt.ProviderUpdatedAt[dt.ProviderID])
	if err != nil {
		return contentroute.Decision{}, false
	}
	if !credentialAllowedForUpstream(cred, ResolvedUpstreamURL{
		URL: dt.BaseURL, UpstreamProvider: dt.UpstreamProvider, CloudConfig: dt.CloudConfig, PluginDefaultURL: dt.PluginDefaultURL,
	}) {
		return contentroute.Decision{}, false
	}
	if dt.AuthHeader != "" {
		cred.Header = dt.AuthHeader
	}

	promptBody := contentroute.BuildDecisionRequest(dt.Protocol, dt.BackendModel, features, memberCount, dt.Hints)
	defer clear(promptBody)

	start := time.Now()
	rec := newBufferResponseWriter(maxDecisionReplyBytes, cancel)
	reqID := ids.New(ids.ModelRequest)
	decPath, decQuery := translate.UpstreamPathAndQuery(dt.Protocol, dt.BackendModel, false, "")
	res, callErr := plugin.Call(dctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{
			BaseURL: dt.BaseURL, PathStyle: dt.PathStyle, Protocol: dt.Protocol, Model: dt.BackendModel, Credential: cred,
			UpstreamProvider: dt.UpstreamProvider, CloudConfig: dt.CloudConfig,
		},
		Protocol: dt.Protocol, Method: http.MethodPost, Path: decPath, Query: decQuery,
		Body: promptBody, Meta: meter.RequestMeta{Model: dt.BackendModel, Stream: false},
		RequestID: reqID,
	}, rec)

	outcome, errClass := llmOutcome(callErr)
	statusCode := res.StatusCode
	if statusCode < 100 || statusCode > 599 {
		if callErr == nil {
			statusCode = http.StatusOK
		} else {
			statusCode = http.StatusBadGateway
		}
	}
	ev := ModelRequestEvent{
		RequestID:      reqID,
		TenantID:       mc.TenantID,
		ProjectID:      mc.ProjectID,
		UserID:         mc.UserID,
		InstanceID:     mc.InstanceID,
		CallerKind:     mc.callerKind(),
		VirtualKeyID:   mc.VirtualKeyID,
		TargetScope:    targetScope(mc.Upstream),
		ProviderID:     dt.ProviderID,
		RouteGroupID:   rt.RouteGroupID,
		RevisionID:     rt.RevisionID,
		AccountID:      accountID,
		RequestedModel: dt.BackendModel,
		Status:         outcome,
		ErrorClass:     errClass,
		Method:         http.MethodPost,
		ProtocolPath:   domain.LLMPathModelGateway,
		ClientProtocol: string(dt.Protocol),
		StatusCode:     int32(statusCode), //nolint:gosec // HTTP status code in int32 range
		LatencyMS:      max(time.Since(start).Milliseconds(), 0),
		BytesIn:        int64(len(promptBody)),
		BytesOut:       int64(rec.body.Len()),
		ClientAborted:  outcome == domain.LLMStatusAborted,
		OccurredAt:     p.now().UTC(),
		Price:          dt.Price,
	}
	usageOf(&ev, res)
	if p.Usage != nil {
		uctx, ucancel := context.WithTimeout(context.WithoutCancel(r.Context()), p.usageTimeout())
		if err := p.Usage.RecordModelRequest(uctx, ev); err != nil {
			p.Logger.WarnContext(uctx, "record decision model request", "tenant_id", mc.TenantID, "request_id", reqID, "error", err)
		}
		ucancel()
	}

	replyBytes := rec.body.Bytes()
	defer clear(replyBytes)
	if callErr != nil || rec.overflow {
		return contentroute.Decision{}, false
	}
	return contentroute.ParseDecisionReply(dt.Protocol, replyBytes, memberCount)
}

const maxDecisionReplyBytes = 64 << 10

var errDecisionReplyTooLarge = errors.New("decision model reply exceeded limit")

type bufferResponseWriter struct {
	hdr      http.Header
	body     bytes.Buffer
	limit    int
	cancel   context.CancelFunc
	overflow bool
}

func newBufferResponseWriter(limit int, cancel context.CancelFunc) *bufferResponseWriter {
	return &bufferResponseWriter{hdr: make(http.Header), limit: limit, cancel: cancel}
}

func (b *bufferResponseWriter) Header() http.Header { return b.hdr }
func (b *bufferResponseWriter) WriteHeader(int)     {}
func (b *bufferResponseWriter) Write(p []byte) (int, error) {
	if b.overflow {
		return 0, errDecisionReplyTooLarge
	}
	if b.limit > 0 && b.body.Len()+len(p) > b.limit {
		b.overflow = true
		if b.cancel != nil {
			b.cancel()
		}
		return 0, errDecisionReplyTooLarge
	}
	return b.body.Write(p)
}
