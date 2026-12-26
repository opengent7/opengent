package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var (
	ErrContinuationNotFound      = errors.New("model continuation not found")
	ErrContinuationRevoked       = errors.New("model continuation revoked")
	ErrContinuationModelMismatch = errors.New("model continuation names another model")
)

type ContinuationCaller struct {
	TenantID     string
	ProjectID    string
	UserID       string
	CallerKind   string
	InstanceID   string
	VirtualKeyID string
}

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

type ContinuationResolver interface {
	RecordContinuation(ctx context.Context, c ContinuationCaller, b ContinuationBinding) error
	LookupContinuation(ctx context.Context, c ContinuationCaller, responseHash string, now time.Time) (ContinuationBinding, error)
	ResolveContinuationRoute(ctx context.Context, caller Upstream, model string, b ContinuationBinding) (ModelRoute, error)
}

type FastContinuationResolver interface {
	LookupAndResolveContinuation(ctx context.Context, c ContinuationCaller, model, responseHash string, nowFn func() time.Time) (ModelRoute, error)
}

func (c ModelCaller) continuationCaller() ContinuationCaller {
	return ContinuationCaller{
		TenantID: c.TenantID, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.callerKind(),
		InstanceID: c.InstanceID, VirtualKeyID: c.VirtualKeyID,
	}
}

func (g *ModelGateway) continuationTTL() time.Duration {
	if g.ContinuationTTL <= 0 {
		return domain.DefaultContinuationTTL
	}
	return g.ContinuationTTL
}

func (g *ModelGateway) continuationRoute(ctx context.Context, p *CredentialProxy, mc ModelCaller, model, responseID string) (ModelRoute, error) {
	if g.Continuations == nil {
		return ModelRoute{}, ErrContinuationNotFound
	}
	responseHash := domain.ContinuationHash(responseID)
	var (
		rt  ModelRoute
		err error
	)
	if fast, ok := g.Continuations.(FastContinuationResolver); ok {
		rt, err = fast.LookupAndResolveContinuation(ctx, mc.continuationCaller(), model, responseHash, p.now)
	} else {
		var b ContinuationBinding
		b, err = g.Continuations.LookupContinuation(ctx, mc.continuationCaller(), responseHash, p.now().UTC())
		if err != nil {
			return ModelRoute{}, err
		}
		if !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, p.now().UTC()) {
			return ModelRoute{}, ErrContinuationNotFound
		}
		rt, err = g.Continuations.ResolveContinuationRoute(ctx, mc.Upstream, model, b)
		if err != nil {
			if !b.ExpiresAt.IsZero() && (errors.Is(err, ErrContinuationRevoked) || errors.Is(err, ErrContinuationModelMismatch)) &&
				!domain.ContinuationLive(b.ExpiresAt, p.now().UTC()) {
				return ModelRoute{}, ErrContinuationNotFound
			}
			return ModelRoute{}, err
		}
		if !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, p.now().UTC()) {
			return ModelRoute{}, ErrContinuationNotFound
		}
	}
	if err != nil {
		return ModelRoute{}, err
	}
	if !domain.VirtualKeyAllowsRouteGroup(mc.RouteGroupIDs, rt.RouteGroupID) {
		return ModelRoute{}, ErrContinuationRevoked
	}
	return rt, nil
}

func keepsContinuations(plugin modelgateway.Plugin, singleAccount bool) bool {
	m := plugin.Manifest()
	if m.CapabilityStatus(modelgateway.CapabilityResponsesContinuation) == modelgateway.CapabilitySupported {
		return true
	}
	return singleAccount && m.Kind == modelgateway.KindExternalConnector && domain.SingleUpstreamAccountPlugin(m.PluginKey)
}

func (rt ModelRoute) memberIndex(member int) int {
	if member >= 0 && member < len(rt.MemberIndexes) {
		return rt.MemberIndexes[member]
	}
	return member
}

func (g *ModelGateway) recordContinuation(ctx context.Context, p *CredentialProxy, caller ContinuationCaller, rt ModelRoute, c route.Candidate, id string) {
	if g.Continuations == nil || id == "" {
		return
	}
	if !domain.ValidResponseID(id) {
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

type continuationWriter struct {
	http.ResponseWriter
	onEnd      func(responseID string)
	sniff      *meter.Sniffer
	fired, off bool
}

func (w *continuationWriter) Write(b []byte) (int, error) {
	if !w.off && !w.fired {
		if w.sniff == nil {
			ct := w.Header().Get("Content-Type")
			if !wire.IsEventStreamContentType(ct) {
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

func (w *continuationWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *continuationWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
