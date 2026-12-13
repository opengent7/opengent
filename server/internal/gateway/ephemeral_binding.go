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

// EphemeralLeaseBinding is the server-resolved identity binding derived exclusively
// from an instance's verified mTLS certificate -> ephemeral_instance_leases row (D-144).
// Client headers can NEVER supply or override any field here.
type EphemeralLeaseBinding struct {
	OwnerKind string
	// OwnerRefID is verification_run_id (for runtime_verification) or trial_id (for agent_eval).
	OwnerRefID string
	// FixtureDigest pins the synthetic Gate B fixture when OwnerKind == runtime_verification.
	FixtureDigest string

	// Eval attribution, Arm pinning & live #31 approval fields (M3/M4, populated only when OwnerKind == agent_eval).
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

// EphemeralLeaseResolver looks up the server-side ephemeral lease for an mTLS-authenticated instance.
// Returning (nil, nil) means the instance is durable (normal traffic).
type EphemeralLeaseResolver interface {
	ResolveEphemeralLease(ctx context.Context, tenantID, instanceID string) (*EphemeralLeaseBinding, error)
}

// detectAndStripTrialSpoofHeaders strips all X-OpenGent-Trial* headers and records
// the low-cardinality invariant metric when a client attempts header spoofing (D-144).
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

// dispatchRuntimeVerificationReplay structurally locks an ephemeral runtime_verification
// instance to the deterministic replay plugin ONLY: zero upstream credentials, zero real-model
// routes, zero body capture (D-144 M2).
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
		// Upstream intentionally carries zero credentials and zero URL (D-144).
		Upstream: modelgateway.Upstream{TenantID: mc.TenantID, Protocol: proto},
	}, w)
	if err != nil {
		g.Metrics.RecordInvariantViolation(telemetry.InvariantReplayUnmatched)
	}
	return res, err
}

// isRuntimeVerificationLease checks if an mTLS instance caller is bound to a platform RV ephemeral lease.
func isRuntimeVerificationLease(mc ModelCaller, lease *EphemeralLeaseBinding) bool {
	return mc.callerKind() == domain.LLMCallerInstance &&
		lease != nil &&
		lease.OwnerKind == domain.EphemeralOwnerRuntimeVerification
}
