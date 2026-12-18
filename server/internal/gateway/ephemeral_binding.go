package gateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

type EphemeralLeaseBinding struct {
	OwnerKind     string
	OwnerRefID    string
	FixtureDigest string

	SuiteID            string
	RunID              string
	TrialID            string
	RouteGroupID       string
	RequestedModel     string
	EvalApprovalID     string
	EvalApprovalPlugin string
	EvalApprovalDigest string
	EvalApprovalActive bool
	CaptureEnabled     bool
	EvalCaptureEpoch   int64
}

type EphemeralLeaseResolver interface {
	ResolveEphemeralLease(ctx context.Context, tenantID, instanceID string) (*EphemeralLeaseBinding, error)
}

func detectAndStripTrialSpoofHeaders(h http.Header, m *ModelGatewayMetrics) bool {
	spoofed := false
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-opengent-trial") {
			delete(h, k)
			spoofed = true
		}
	}
	if spoofed && m != nil {
		m.RecordInvariantViolation(telemetry.InvariantTrialHeaderSpoof)
	}
	return spoofed
}

func (g *ModelGateway) dispatchRuntimeVerificationReplay(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	proto wire.Protocol,
	path string,
	body []byte,
	mc ModelCaller,
	lease *EphemeralLeaseBinding,
) (modelgateway.CallResult, error) {
	p, ok := g.Plugins[replay.PluginKey]
	if !ok || p == nil {
		g.Metrics.RecordInvariantViolation(telemetry.InvariantReplayUnmatched)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"type":"replay_unavailable","message":"replay verification plugin is not configured"}}`))
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, nil)
	}
	certID := mc.CertSerial
	if certID == "" {
		certID = mc.InstanceID
	}
	rctx := replay.WithSessionContext(ctx, replay.SessionContext{
		Key: replay.SessionKey{
			TenantID:          mc.TenantID,
			VerificationRunID: lease.OwnerRefID,
			InstanceCertID:    certID,
		},
		FixtureDigest: lease.FixtureDigest,
	})
	res, err := p.Call(rctx, modelgateway.CallRequest{
		Protocol: proto,
		Method:   r.Method,
		Path:     path,
		Body:     body,
		Upstream: modelgateway.Upstream{TenantID: mc.TenantID, Protocol: proto},
	}, w)
	if err != nil {
		g.Metrics.RecordInvariantViolation(telemetry.InvariantReplayUnmatched)
	}
	return res, err
}

func isRuntimeVerificationLease(mc ModelCaller, lease *EphemeralLeaseBinding) bool {
	return mc.callerKind() == domain.LLMCallerInstance &&
		lease != nil &&
		lease.OwnerKind == domain.EphemeralOwnerRuntimeVerification
}
