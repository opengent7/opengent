package gateway

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var ErrRouteRevisionConflict = errors.New("route revision conflict")

var ErrGatewayReplicaMismatch = errors.New("gateway replica changed mid-operation")

var ErrGatewayInstanceConflict = errors.New("gateway instance conflict")

var ErrRouteHealthBatchUnsupported = errors.New("route health batch endpoint unsupported")

const (
	routeRevisionConflictBody   = "route revision conflict"
	gatewayInstanceConflictBody = "gateway instance conflict"
	instanceCertRequiredBody    = "instance certificate required"
)

type RouteRevisionFencer interface {
	WithPublishedRevisionFence(ctx context.Context, tenantID, routeGroupID, revisionID string, fn func() error) error
}

const RouteHealthPath = "/internal/model-gateway/route-health"

const RouteHealthBatchPath = "/internal/model-gateway/route-health/batch"

const RouteResetCooldownPath = "/internal/model-gateway/v3/route-cooldown/reset"

const (
	MaxRouteHealthBatchGroups     = 256
	MaxRouteHealthBatchCandidates = 4000
)

const (
	maxRouteHealthCandidates         = 2000
	maxRouteHealthBodyBytes          = 2 << 20
	maxRouteHealthBatchBodyBytes     = 2 << 20
	maxRouteHealthBatchResponseBytes = 8 << 20
	routeHealthClientTimeout         = 5 * time.Second
)

type RouteHealthCandidateQuery struct {
	SnapshotIndex     int    `json:"snapshot_index"`
	Priority          int32  `json:"priority,omitempty"`
	Usable            bool   `json:"usable"`
	ProviderID        string `json:"provider_id"`
	AccountID         string `json:"account_id"`
	BackendModel      string `json:"backend_model"`
	Protocol          string `json:"protocol"`
	ExternalConnector bool   `json:"external_connector,omitempty"`
	Conversion        string `json:"conversion,omitempty"`
	MaxConcurrency    *int32 `json:"max_concurrency,omitempty"`
	MaxRPM            *int32 `json:"max_rpm,omitempty"`
}

type RouteHealthRequest struct {
	TenantID   string                      `json:"tenant_id"`
	RevisionID string                      `json:"revision_id"`
	Strategy   string                      `json:"strategy"`
	Candidates []RouteHealthCandidateQuery `json:"candidates"`
}

type RouteHealthCooldown struct {
	Scope            string    `json:"scope"`
	Reason           string    `json:"reason"`
	By               string    `json:"by"`
	Protocol         string    `json:"protocol,omitempty"`
	Until            time.Time `json:"until"`
	RemainingSeconds int64     `json:"remaining_seconds"`
	Failures         int32     `json:"failures"`
}

type RouteHealthCandidateResult struct {
	Inflight        int32                `json:"inflight"`
	Queued          int32                `json:"queued"`
	MaxConcurrency  int32                `json:"max_concurrency"`
	RecentRPM       *int32               `json:"recent_rpm,omitempty"`
	MaxRPM          int32                `json:"max_rpm"`
	DecayedTokens   int64                `json:"decayed_tokens"`
	Sunk            bool                 `json:"sunk"`
	SlowStarts      int32                `json:"slow_starts"`
	DrainActive     bool                 `json:"drain_active,omitempty"`
	TTFTMS          *int64               `json:"ttft_ms,omitempty"`
	TPS             *float64             `json:"tps,omitempty"`
	Cooldown        *RouteHealthCooldown `json:"cooldown,omitempty"`
	PartialCooldown bool                 `json:"partial_cooldown,omitempty"`
}

type RouteHealthResponse struct {
	GatewayInstanceID string                       `json:"gateway_instance_id,omitempty"`
	Candidates        []RouteHealthCandidateResult `json:"candidates"`
	DrainActiveKey    string                       `json:"drain_active_key,omitempty"`
	CheckedAt         time.Time                    `json:"checked_at"`
}

type RouteHealthBatchItem struct {
	RevisionID string                      `json:"revision_id"`
	Strategy   string                      `json:"strategy"`
	Candidates []RouteHealthCandidateQuery `json:"candidates"`
}

type RouteHealthBatchRequest struct {
	TenantID string                 `json:"tenant_id"`
	Items    []RouteHealthBatchItem `json:"items"`
}

type RouteHealthBatchItemResponse struct {
	Candidates     []RouteHealthCandidateResult `json:"candidates"`
	DrainActiveKey string                       `json:"drain_active_key,omitempty"`
}

type RouteHealthBatchResponse struct {
	GatewayInstanceID string                         `json:"gateway_instance_id,omitempty"`
	CheckedAt         time.Time                      `json:"checked_at"`
	Items             []RouteHealthBatchItemResponse `json:"items"`
}

type RouteResetCooldownTarget struct {
	ProviderID        string `json:"provider_id"`
	AccountID         string `json:"account_id"`
	BackendModel      string `json:"backend_model"`
	Protocol          string `json:"protocol"`
	ExternalConnector bool   `json:"external_connector,omitempty"`
	Conversion        string `json:"conversion,omitempty"`
	ProtocolExplicit  bool   `json:"protocol_explicit,omitempty"`
}

type RouteResetCooldownRequest struct {
	TenantID                  string                     `json:"tenant_id"`
	RouteGroupID              string                     `json:"route_group_id,omitempty"`
	RevisionID                string                     `json:"revision_id"`
	ExpectedGatewayInstanceID string                     `json:"expected_gateway_instance_id,omitempty"`
	ActorUserID               string                     `json:"actor_user_id,omitempty"`
	CorrelationID             string                     `json:"correlation_id,omitempty"`
	Targets                   []RouteResetCooldownTarget `json:"targets"`
	ResetDrain                bool                       `json:"reset_drain,omitempty"`
}

type RouteResetCooldownResponse struct {
	GatewayInstanceID string    `json:"gateway_instance_id,omitempty"`
	ClearedCooldowns  int32     `json:"cleared_cooldowns"`
	ClearedSunk       int32     `json:"cleared_sunk"`
	ClearedSlowStarts int32     `json:"cleared_slow_starts"`
	DrainReset        bool      `json:"drain_reset"`
	ResetAt           time.Time `json:"reset_at"`
}

func parseRouteHealthSpecs(candidates []RouteHealthCandidateQuery) ([]route.CandidateHealthSpec, string) {
	specs := make([]route.CandidateHealthSpec, len(candidates))
	for i, c := range candidates {
		if c.ProviderID == "" {
			return nil, "provider_id is required"
		}
		proto, ok := wire.ParseProtocol(c.Protocol)
		if !ok {
			return nil, "invalid protocol"
		}
		specs[i] = route.CandidateHealthSpec{
			SnapshotIndex:     c.SnapshotIndex,
			Priority:          c.Priority,
			Usable:            c.Usable,
			ProviderID:        c.ProviderID,
			AccountID:         c.AccountID,
			BackendModel:      c.BackendModel,
			Protocol:          proto,
			ExternalConnector: c.ExternalConnector,
			Conversion:        c.Conversion,
		}
	}
	return specs, ""
}

func evaluateRouteHealth(
	g *ModelGateway,
	state *route.State,
	revisionID, strategy string,
	candidates []RouteHealthCandidateQuery,
	specs []route.CandidateHealthSpec,
) ([]RouteHealthCandidateResult, string) {
	snaps := state.SnapshotCandidates(revisionID, strategy, specs)
	out := make([]RouteHealthCandidateResult, len(snaps))
	for i, sn := range snaps {
		c := candidates[i]
		conc, rpm := domain.AccountLimits{
			MaxConcurrency: c.MaxConcurrency,
			MaxRPM:         c.MaxRPM,
		}.Effective(g.AccountLimits.MaxConcurrency, g.AccountLimits.MaxRPM)
		conc = min(conc, route.MaxLimit)
		rpm = min(rpm, route.MaxRPMLimit)

		var recentRPM *int32
		if rpm > 0 {
			v := int32(max(sn.RecentRPM, 0)) //nolint:gosec // bounded by route.MaxRPMLimit
			recentRPM = &v
		}
		item := RouteHealthCandidateResult{
			Inflight:        int32(max(sn.Inflight, 0)), //nolint:gosec // bounded by active requests
			Queued:          int32(max(sn.Queued, 0)),   //nolint:gosec // bounded by QueueLimit
			MaxConcurrency:  int32(max(conc, 0)),        //nolint:gosec // bounded by route.MaxLimit
			RecentRPM:       recentRPM,
			MaxRPM:          int32(max(rpm, 0)), //nolint:gosec // bounded by route.MaxRPMLimit
			DecayedTokens:   max(sn.DecayedTokens, 0),
			Sunk:            sn.Sunk,
			SlowStarts:      int32(max(sn.SlowStarts, 0)), //nolint:gosec // bounded to small streak counter
			DrainActive:     sn.DrainActive,
			TTFTMS:          sn.TTFTMS,
			TPS:             sn.TPS,
			PartialCooldown: sn.PartialCooldown,
		}
		if sn.Cooldown != nil {
			item.Cooldown = &RouteHealthCooldown{
				Scope:            sn.Cooldown.Scope,
				Reason:           string(sn.Cooldown.Reason),
				By:               sn.Cooldown.By,
				Protocol:         string(sn.Cooldown.Protocol),
				Until:            sn.Cooldown.Until.UTC(),
				RemainingSeconds: sn.Cooldown.RemainingSeconds,
				Failures:         int32(max(sn.Cooldown.Failures, 0)), //nolint:gosec // small failure counter
			}
		}
		out[i] = item
	}
	return out, state.DrainActiveKey(revisionID)
}

func (p *CredentialProxy) serveRouteHealth(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g := p.ModelGateway
	if g == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req RouteHealthRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRouteHealthBodyBytes)).Decode(&req); err != nil ||
		req.TenantID == "" || req.RevisionID == "" || len(req.Candidates) > maxRouteHealthCandidates {
		http.Error(w, "invalid route health request", http.StatusBadRequest)
		return
	}
	specs, errMsg := parseRouteHealthSpecs(req.Candidates)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}

	var state *route.State
	if g.Registry != nil {
		state = g.Registry.PeekTenant(req.TenantID)
	}
	out, drainKey := evaluateRouteHealth(g, state, req.RevisionID, req.Strategy, req.Candidates, specs)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RouteHealthResponse{
		GatewayInstanceID: g.instanceID(),
		Candidates:        out,
		DrainActiveKey:    drainKey,
		CheckedAt:         p.now().UTC(),
	})
}

func (p *CredentialProxy) serveRouteHealthBatch(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g := p.ModelGateway
	if g == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength > maxRouteHealthBatchBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRouteHealthBatchBodyBytes))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid route health batch request", http.StatusBadRequest)
		return
	}
	var req RouteHealthBatchRequest
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid route health batch request", http.StatusBadRequest)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid route health batch request", http.StatusBadRequest)
		return
	}
	if req.TenantID == "" || len(req.Items) > MaxRouteHealthBatchGroups {
		http.Error(w, "invalid route health batch request", http.StatusBadRequest)
		return
	}

	specsPerItem := make([][]route.CandidateHealthSpec, len(req.Items))
	totalCandidates := 0
	for i, item := range req.Items {
		if item.RevisionID == "" || len(item.Candidates) > maxRouteHealthCandidates {
			http.Error(w, "invalid route health batch request", http.StatusBadRequest)
			return
		}
		totalCandidates += len(item.Candidates)
		if totalCandidates > MaxRouteHealthBatchCandidates {
			http.Error(w, "invalid route health batch request", http.StatusBadRequest)
			return
		}
		specs, errMsg := parseRouteHealthSpecs(item.Candidates)
		if errMsg != "" {
			http.Error(w, errMsg, http.StatusBadRequest)
			return
		}
		specsPerItem[i] = specs
	}

	var state *route.State
	if g.Registry != nil {
		state = g.Registry.PeekTenant(req.TenantID)
	}
	outItems := make([]RouteHealthBatchItemResponse, len(req.Items))
	for i, item := range req.Items {
		cands, drainKey := evaluateRouteHealth(g, state, item.RevisionID, item.Strategy, item.Candidates, specsPerItem[i])
		outItems[i] = RouteHealthBatchItemResponse{
			Candidates:     cands,
			DrainActiveKey: drainKey,
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RouteHealthBatchResponse{
		GatewayInstanceID: g.instanceID(),
		CheckedAt:         p.now().UTC(),
		Items:             outItems,
	})
}

func (p *CredentialProxy) serveRouteResetCooldown(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g := p.ModelGateway
	if g == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req RouteResetCooldownRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRouteHealthBodyBytes)).Decode(&req); err != nil ||
		req.TenantID == "" || req.RevisionID == "" || len(req.Targets) > maxRouteHealthCandidates ||
		(len(req.Targets) == 0 && !req.ResetDrain) {
		http.Error(w, "invalid route cooldown reset request", http.StatusBadRequest)
		return
	}
	targets := make([]route.ResetTarget, len(req.Targets))
	for i, t := range req.Targets {
		if t.ProviderID == "" {
			http.Error(w, "provider_id is required", http.StatusBadRequest)
			return
		}
		proto, ok := wire.ParseProtocol(t.Protocol)
		if !ok {
			http.Error(w, "invalid protocol", http.StatusBadRequest)
			return
		}
		targets[i] = route.ResetTarget{
			ProviderID:        t.ProviderID,
			AccountID:         t.AccountID,
			BackendModel:      t.BackendModel,
			Protocol:          proto,
			ExternalConnector: t.ExternalConnector,
			Conversion:        t.Conversion,
			ProtocolExplicit:  t.ProtocolExplicit,
		}
	}

	if req.ExpectedGatewayInstanceID != "" && req.ExpectedGatewayInstanceID != g.instanceID() {
		http.Error(w, gatewayInstanceConflictBody, http.StatusConflict)
		return
	}

	var state *route.State
	if g.Registry != nil {
		state = g.Registry.PeekTenant(req.TenantID)
	}
	var res route.ResetResult
	if g.RevisionFencer != nil {
		if req.RouteGroupID == "" {
			http.Error(w, "route_group_id is required", http.StatusBadRequest)
			return
		}
		err := g.RevisionFencer.WithPublishedRevisionFence(r.Context(), req.TenantID, req.RouteGroupID, req.RevisionID, func() error {
			res = state.ResetCooldowns(req.RevisionID, targets, req.ResetDrain)
			return nil
		})
		if errors.Is(err, ErrRouteRevisionConflict) {
			http.Error(w, routeRevisionConflictBody, http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "revision fence unavailable", http.StatusServiceUnavailable)
			return
		}
	} else {
		res = state.ResetCooldowns(req.RevisionID, targets, req.ResetDrain)
	}
	if p.Logger != nil {
		p.Logger.InfoContext(r.Context(), "model gateway route cooldown reset",
			"tenant_id", req.TenantID,
			"revision_id", req.RevisionID,
			"actor_user_id", req.ActorUserID,
			"correlation_id", req.CorrelationID,
			"targets", len(targets),
			"reset_drain", req.ResetDrain,
			"cleared_cooldowns", res.ClearedCooldowns,
			"cleared_sunk", res.ClearedSunk,
			"cleared_slow_starts", res.ClearedSlowStarts,
			"drain_reset", res.DrainReset,
		)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RouteResetCooldownResponse{
		GatewayInstanceID: g.instanceID(),
		ClearedCooldowns:  int32(max(res.ClearedCooldowns, 0)),  //nolint:gosec // bounded by targets
		ClearedSunk:       int32(max(res.ClearedSunk, 0)),       //nolint:gosec // bounded by targets
		ClearedSlowStarts: int32(max(res.ClearedSlowStarts, 0)), //nolint:gosec // bounded by targets
		DrainReset:        res.DrainReset,
		ResetAt:           p.now().UTC(),
	})
}
