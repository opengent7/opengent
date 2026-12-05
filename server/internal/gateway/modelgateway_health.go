package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// ErrRouteRevisionConflict 表示 Gateway 在施加冷却清理的瞬间检测到目标路由组的已发布版本已变更、被清除或已删除（D-125）。
var ErrRouteRevisionConflict = errors.New("route revision conflict")

// ErrGatewayReplicaMismatch 表示同一次分片健康查询或分片冷却重置在不同批次落到了不同的 Gateway 副本（D-125）。
var ErrGatewayReplicaMismatch = errors.New("gateway replica changed mid-operation")

// ErrGatewayInstanceConflict 表示冷却重置请求携带了 expected_gateway_instance_id，但命中的不是对应 Gateway 副本（变更前拒绝，D-125）。
var ErrGatewayInstanceConflict = errors.New("gateway instance conflict")

const (
	routeRevisionConflictBody   = "route revision conflict"
	gatewayInstanceConflictBody = "gateway instance conflict"
)

// RouteRevisionFencer 在 Gateway 真正修改内存冷却状态的瞬间校验并持行级共享锁锁定目标路由组的当前已发布版本（D-125）。
type RouteRevisionFencer interface {
	WithPublishedRevisionFence(ctx context.Context, tenantID, routeGroupID, revisionID string, fn func() error) error
}

// RouteHealthPath 是控制面读取已发布路由组成员与账户实时运行态（`GET /model-route-groups/{route_group}/health`，D-125）时调用的
// Gateway 内部 mTLS 端点。只接受控制面平台证书，仅读取当前 Gateway 实例的租户隔离内存状态，不发起任何外部请求。
const RouteHealthPath = "/internal/model-gateway/route-health"

// RouteResetCooldownPath 是控制面手动清除路由组成员/账户冷却与沉底状态（`POST /model-route-groups/{route_group}:reset-cooldown`，
// D-125）时调用的带版本与副本双护栏的 Gateway 内部 mTLS 端点（v3 路径确保只命中同时支持 FOR SHARE 版本校验与
// expected_gateway_instance_id 副本校验的 Gateway 副本；未实现 v3 的旧版副本会在实例证书校验阶段以 403 拒绝，绝不施加内存变更）。
// 只接受控制面平台证书。
const RouteResetCooldownPath = "/internal/model-gateway/v3/route-cooldown/reset"

const (
	// maxRouteHealthCandidates 限制单次健康查询或冷却重置请求的候选数上限，防止控制面误发超大请求。
	maxRouteHealthCandidates = 2000
	// maxRouteHealthBodyBytes 限制内部健康查询与冷却重置请求体大小（20 成员 × 100 账户约 350 KB，留足安全裕度，D-125）。
	maxRouteHealthBodyBytes = 2 << 20
	// routeHealthClientTimeout 是控制面调用 Gateway 内存状态端点的超时上限（纯本地内存读取/清理，无需外部网络）。
	routeHealthClientTimeout = 5 * time.Second
)

// RouteHealthCandidateQuery 是控制面向 Gateway 请求查询单个候选运行态的最小标识（不含凭据与 URL）。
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

// RouteHealthRequest 是 RouteHealthPath 的内部请求体。
type RouteHealthRequest struct {
	TenantID   string                      `json:"tenant_id"`
	RevisionID string                      `json:"revision_id"`
	Strategy   string                      `json:"strategy"`
	Candidates []RouteHealthCandidateQuery `json:"candidates"`
}

// RouteHealthCooldown 是脱敏后的冷却信息（仅固定枚举与时间计数，遵守 D-076）。
type RouteHealthCooldown struct {
	Scope            string    `json:"scope"`
	Reason           string    `json:"reason"`
	By               string    `json:"by"`
	Protocol         string    `json:"protocol,omitempty"`
	Until            time.Time `json:"until"`
	RemainingSeconds int64     `json:"remaining_seconds"`
	Failures         int32     `json:"failures"`
}

// RouteHealthCandidateResult 是单个候选的实时运行态结果（与请求 Candidates 一一对应）。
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

// RouteHealthResponse 是 RouteHealthPath 的内部响应体。
type RouteHealthResponse struct {
	GatewayInstanceID string                       `json:"gateway_instance_id,omitempty"`
	Candidates        []RouteHealthCandidateResult `json:"candidates"`
	DrainActiveKey    string                       `json:"drain_active_key,omitempty"`
	CheckedAt         time.Time                    `json:"checked_at"`
}

// RouteResetCooldownTarget 指定要在 Gateway 内存中清理冷却的单个候选。
type RouteResetCooldownTarget struct {
	ProviderID        string `json:"provider_id"`
	AccountID         string `json:"account_id"`
	BackendModel      string `json:"backend_model"`
	Protocol          string `json:"protocol"`
	ExternalConnector bool   `json:"external_connector,omitempty"`
	Conversion        string `json:"conversion,omitempty"`
	ProtocolExplicit  bool   `json:"protocol_explicit,omitempty"`
}

// RouteResetCooldownRequest 是 RouteResetCooldownPath 的内部请求体。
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

// RouteResetCooldownResponse 是 RouteResetCooldownPath 的内部响应体。
type RouteResetCooldownResponse struct {
	GatewayInstanceID string    `json:"gateway_instance_id,omitempty"`
	ClearedCooldowns  int32     `json:"cleared_cooldowns"`
	ClearedSunk       int32     `json:"cleared_sunk"`
	ClearedSlowStarts int32     `json:"cleared_slow_starts"`
	DrainReset        bool      `json:"drain_reset"`
	ResetAt           time.Time `json:"reset_at"`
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
	specs := make([]route.CandidateHealthSpec, len(req.Candidates))
	for i, c := range req.Candidates {
		if c.ProviderID == "" {
			http.Error(w, "provider_id is required", http.StatusBadRequest)
			return
		}
		proto, ok := wire.ParseProtocol(c.Protocol)
		if !ok {
			http.Error(w, "invalid protocol", http.StatusBadRequest)
			return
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

	var state *route.State
	if g.Registry != nil {
		state = g.Registry.PeekTenant(req.TenantID)
	}
	snaps := state.SnapshotCandidates(req.RevisionID, req.Strategy, specs)
	out := make([]RouteHealthCandidateResult, len(snaps))
	for i, sn := range snaps {
		c := req.Candidates[i]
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

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RouteHealthResponse{
		GatewayInstanceID: g.instanceID(),
		Candidates:        out,
		DrainActiveKey:    state.DrainActiveKey(req.RevisionID),
		CheckedAt:         p.now().UTC(),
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
