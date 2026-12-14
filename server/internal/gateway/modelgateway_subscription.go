package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/notify"
)

const (
	SubscriptionStartDevicePath  = "/internal/model-gateway/subscriptions/device/start"
	SubscriptionPollDevicePath   = "/internal/model-gateway/subscriptions/device/poll"
	SubscriptionExchangeCodePath = "/internal/model-gateway/subscriptions/oauth/exchange"
	SubscriptionRefreshTokenPath = "/internal/model-gateway/subscriptions/oauth/refresh"
	SubscriptionFetchUsagePath   = "/internal/model-gateway/subscriptions/usage"
	SubscriptionRevokeTokenPath  = "/internal/model-gateway/subscriptions/oauth/revoke"
	SubscriptionEvictSessionPath = "/internal/model-gateway/subscriptions/session/evict"

	subscriptionRPCTimeout = 30 * time.Second
)

// AccountRouteMeta carries non-secret per-account runtime metadata resolved alongside ModelRoute.
type AccountRouteMeta struct {
	AuthKind           string
	ExternalAccountRef string
	TokenVersion       int64
	PlanType           string
	TokenExpiresAt     *time.Time
}

// SubscriptionAccountOps coordinates multi-replica token refresh, revocation marking,
// and live quota header persistence on the Gateway inference hot path.
type SubscriptionAccountOps interface {
	RefreshChatGPTAccountToken(
		ctx context.Context,
		tenantID, providerID, accountID, staleAccessToken, reason string,
		refreshFn func(ctx context.Context, prev chatgpt.Credentials, reason string) (chatgpt.Credentials, bool, error),
	) (modelgateway.Credential, AccountRouteMeta, bool, error)
	MarkSubscriptionAccountRevoked(ctx context.Context, tenantID, providerID, accountID, errorCode string) error
	MergeSubscriptionObservedQuota(ctx context.Context, tenantID, providerID, accountID string, windows []domain.SubscriptionQuotaWindow, creditsActive *bool, observedAt time.Time) error
}

type SubscriptionStartDeviceRequest struct {
	UpstreamProvider string `json:"upstream_provider"`
	EnterpriseHost   string `json:"enterprise_host,omitempty"`
}

type SubscriptionStartDeviceResponse struct {
	OK              bool       `json:"ok"`
	Unavailable     bool       `json:"unavailable,omitempty"`
	ErrorCode       string     `json:"error_code,omitempty"`
	DeviceID        string     `json:"device_id,omitempty"`
	UserCode        string     `json:"user_code,omitempty"`
	VerificationURI string     `json:"verification_uri,omitempty"`
	IntervalSeconds int        `json:"interval_seconds,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	EnterpriseHost  string     `json:"enterprise_host,omitempty"`
}

type SubscriptionPollDeviceRequest struct {
	UpstreamProvider string `json:"upstream_provider"`
	EnterpriseHost   string `json:"enterprise_host,omitempty"`
	DeviceID         string `json:"device_id"`
	UserCode         string `json:"user_code,omitempty"`
}

type SubscriptionPollDeviceResponse struct {
	OK                bool                              `json:"ok"`
	Status            string                            `json:"status"` // pending | slow_down | ready | expired | denied | refused | failed
	ErrorCode         string                            `json:"error_code,omitempty"`
	CredentialJSON    string                            `json:"credential_json,omitempty"`
	ExternalAccountID string                            `json:"external_account_id,omitempty"`
	DisplayIdentity   string                            `json:"display_identity,omitempty"`
	PlanType          string                            `json:"plan_type,omitempty"`
	TokenExpiresAt    *time.Time                        `json:"token_expires_at,omitempty"`
	QuotaSnapshot     *domain.SubscriptionQuotaSnapshot `json:"quota_snapshot,omitempty"`
}

type SubscriptionExchangeCodeRequest struct {
	UpstreamProvider string `json:"upstream_provider"`
	Code             string `json:"code"`
	CodeVerifier     string `json:"code_verifier"`
	RedirectURI      string `json:"redirect_uri"`
}

type SubscriptionExchangeCodeResponse struct {
	OK                bool       `json:"ok"`
	ErrorCode         string     `json:"error_code,omitempty"`
	CredentialJSON    string     `json:"credential_json,omitempty"`
	ExternalAccountID string     `json:"external_account_id,omitempty"`
	DisplayIdentity   string     `json:"display_identity,omitempty"`
	PlanType          string     `json:"plan_type,omitempty"`
	TokenExpiresAt    *time.Time `json:"token_expires_at,omitempty"`
}

type SubscriptionRefreshTokenRequest struct {
	UpstreamProvider string `json:"upstream_provider"`
	CredentialJSON   string `json:"credential_json"`
	Reason           string `json:"reason,omitempty"`
}

type SubscriptionRefreshTokenResponse struct {
	OK                bool       `json:"ok"`
	PermanentGone     bool       `json:"permanent_gone,omitempty"`
	ErrorCode         string     `json:"error_code,omitempty"`
	CredentialJSON    string     `json:"credential_json,omitempty"`
	ExternalAccountID string     `json:"external_account_id,omitempty"`
	PlanType          string     `json:"plan_type,omitempty"`
	TokenExpiresAt    *time.Time `json:"token_expires_at,omitempty"`
}

type SubscriptionFetchUsageRequest struct {
	UpstreamProvider   string `json:"upstream_provider"`
	CredentialJSON     string `json:"credential_json"`
	ExternalAccountRef string `json:"external_account_ref,omitempty"`
}

type SubscriptionFetchUsageResponse struct {
	OK           bool                              `json:"ok"`
	TokenExpired bool                              `json:"token_expired,omitempty"`
	TokenRevoked bool                              `json:"token_revoked,omitempty"`
	Restricted   bool                              `json:"restricted,omitempty"`
	ErrorCode    string                            `json:"error_code,omitempty"`
	PlanType     string                            `json:"plan_type,omitempty"`
	Snapshot     *domain.SubscriptionQuotaSnapshot `json:"snapshot,omitempty"`
}

type SubscriptionRevokeTokenRequest struct {
	UpstreamProvider string `json:"upstream_provider"`
	CredentialJSON   string `json:"credential_json"`
}

type SubscriptionRevokeTokenResponse struct {
	OK        bool   `json:"ok"`
	ErrorCode string `json:"error_code,omitempty"`
}

type SubscriptionEvictSessionRequest struct {
	TenantID     string `json:"tenant_id"`
	AccountID    string `json:"account_id"`
	TokenVersion int64  `json:"token_version"`
}

func (p *CredentialProxy) serveSubscriptionOp(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate,
	run func(ctx context.Context, g *ModelGateway) (any, int),
) {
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
	res, status := run(r.Context(), g)
	w.Header().Set("Content-Type", "application/json")
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}

func (p *CredentialProxy) serveSubscriptionStartDevice(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionStartDeviceRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			return SubscriptionStartDeviceResponse{OK: false, ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, subscriptionRPCTimeout)
		defer cancel()
		client := g.savedNativeProbeClient()
		now := p.now().UTC()
		switch req.UpstreamProvider {
		case domain.UpstreamChatGPT:
			res, err := chatgpt.StartDeviceSignin(ctx, client, g.ChatGPTEndpoints, now)
			if err != nil {
				unavail := errors.Is(err, chatgpt.ErrDeviceAuthUnavailable)
				code := "upstream_unavailable"
				if unavail {
					code = "device_auth_unavailable"
				}
				return SubscriptionStartDeviceResponse{OK: false, Unavailable: unavail, ErrorCode: code}, http.StatusOK
			}
			exp := res.ExpiresAt
			return SubscriptionStartDeviceResponse{
				OK: true, DeviceID: res.DeviceAuthID, UserCode: res.UserCode,
				VerificationURI: res.VerificationURI, IntervalSeconds: res.IntervalSeconds, ExpiresAt: &exp,
			}, http.StatusOK
		case domain.UpstreamCopilot:
			res, err := copilot.StartDeviceSignin(ctx, client, req.EnterpriseHost, g.CopilotEndpoints, now)
			if err != nil {
				code := "upstream_unavailable"
				if errors.Is(err, copilot.ErrInvalidHost) {
					code = "invalid_enterprise_host"
				}
				return SubscriptionStartDeviceResponse{OK: false, ErrorCode: code}, http.StatusOK
			}
			exp := res.ExpiresAt
			return SubscriptionStartDeviceResponse{
				OK: true, DeviceID: res.DeviceCode, UserCode: res.UserCode,
				VerificationURI: res.VerificationURI, IntervalSeconds: res.IntervalSeconds,
				ExpiresAt: &exp, EnterpriseHost: res.EnterpriseHost,
			}, http.StatusOK
		default:
			return SubscriptionStartDeviceResponse{OK: false, ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
	})
}

func (p *CredentialProxy) serveSubscriptionPollDevice(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionPollDeviceRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || strings.TrimSpace(req.DeviceID) == "" {
			return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, subscriptionRPCTimeout)
		defer cancel()
		client := g.savedNativeProbeClient()
		now := p.now().UTC()
		switch req.UpstreamProvider {
		case domain.UpstreamChatGPT:
			poll, err := chatgpt.PollDeviceSignin(ctx, client, g.ChatGPTEndpoints, req.DeviceID, req.UserCode)
			if err != nil {
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "poll_unreachable"}, http.StatusOK
			}
			if poll.Status != "ready" {
				return SubscriptionPollDeviceResponse{OK: true, Status: poll.Status}, http.StatusOK
			}
			creds, err := chatgpt.ExchangeCode(ctx, client, g.ChatGPTEndpoints, poll.AuthorizationCode, poll.CodeVerifier, "", now)
			if err != nil {
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "token_exchange_failed"}, http.StatusOK
			}
			raw, err := creds.MarshalSecretJSON()
			if err != nil {
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "internal"}, http.StatusOK
			}
			defer clear(raw)
			snap, _ := chatgpt.FetchUsage(ctx, client, g.ChatGPTEndpoints, creds.AccessToken, creds.AccountID, now)
			plan := creds.PlanType
			if snap != nil && snap.PlanType != "" {
				plan = snap.PlanType
			}
			extRef := creds.AccountID
			if extRef == "" {
				extRef = creds.Email
			}
			return SubscriptionPollDeviceResponse{
				OK: true, Status: "ready", CredentialJSON: string(raw),
				ExternalAccountID: extRef, DisplayIdentity: creds.Email,
				PlanType: plan, TokenExpiresAt: creds.ExpiresAt, QuotaSnapshot: snap,
			}, http.StatusOK
		case domain.UpstreamCopilot:
			poll, err := copilot.PollDeviceSignin(ctx, client, req.EnterpriseHost, g.CopilotEndpoints, req.DeviceID)
			if err != nil {
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "poll_unreachable"}, http.StatusOK
			}
			if poll.Status != "ready" {
				return SubscriptionPollDeviceResponse{OK: true, Status: poll.Status, ErrorCode: poll.ErrorCode}, http.StatusOK
			}
			uq, err := copilot.FetchUserAndQuota(ctx, client, req.EnterpriseHost, g.CopilotEndpoints, poll.GitHubToken, true, now)
			if err != nil {
				code := "copilot_user_failed"
				if errors.Is(err, copilot.ErrNoSubscription) {
					code = "no_copilot_subscription"
				}
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: code}, http.StatusOK
			}
			host, _ := copilot.ValidateEnterpriseHost(req.EnterpriseHost)
			creds := copilot.Credentials{
				GitHubToken:    poll.GitHubToken,
				EnterpriseHost: host,
				Login:          uq.Login,
				PlanType:       uq.PlanType,
				AccessSKU:      uq.AccessSKU,
			}
			raw, err := creds.MarshalSecretJSON()
			if err != nil {
				return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "internal"}, http.StatusOK
			}
			defer clear(raw)
			extRef := uq.Login
			if host != "" {
				extRef = uq.Login + "@" + host
			}
			return SubscriptionPollDeviceResponse{
				OK: true, Status: "ready", CredentialJSON: string(raw),
				ExternalAccountID: extRef, DisplayIdentity: extRef,
				PlanType: uq.PlanType, QuotaSnapshot: uq.Snapshot,
			}, http.StatusOK
		default:
			return SubscriptionPollDeviceResponse{OK: false, Status: "failed", ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
	})
}

func (p *CredentialProxy) serveSubscriptionExchangeCode(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionExchangeCodeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.Code == "" || req.CodeVerifier == "" {
			return SubscriptionExchangeCodeResponse{OK: false, ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		if req.UpstreamProvider != domain.UpstreamChatGPT {
			return SubscriptionExchangeCodeResponse{OK: false, ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, subscriptionRPCTimeout)
		defer cancel()
		creds, err := chatgpt.ExchangeCode(ctx, g.savedNativeProbeClient(), g.ChatGPTEndpoints, req.Code, req.CodeVerifier, req.RedirectURI, p.now().UTC())
		if err != nil {
			return SubscriptionExchangeCodeResponse{OK: false, ErrorCode: "token_exchange_failed"}, http.StatusOK
		}
		raw, err := creds.MarshalSecretJSON()
		if err != nil {
			return SubscriptionExchangeCodeResponse{OK: false, ErrorCode: "internal"}, http.StatusOK
		}
		defer clear(raw)
		extRef := creds.AccountID
		if extRef == "" {
			extRef = creds.Email
		}
		return SubscriptionExchangeCodeResponse{
			OK: true, CredentialJSON: string(raw), ExternalAccountID: extRef,
			DisplayIdentity: creds.Email, PlanType: creds.PlanType, TokenExpiresAt: creds.ExpiresAt,
		}, http.StatusOK
	})
}

func (p *CredentialProxy) serveSubscriptionRefreshToken(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionRefreshTokenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			return SubscriptionRefreshTokenResponse{OK: false, ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		if req.UpstreamProvider != domain.UpstreamChatGPT {
			return SubscriptionRefreshTokenResponse{OK: false, ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
		prev, err := chatgpt.ParseCredentials(req.CredentialJSON)
		if err != nil {
			return SubscriptionRefreshTokenResponse{OK: false, PermanentGone: true, ErrorCode: "invalid_credentials"}, http.StatusOK
		}
		ctx, cancel := context.WithTimeout(ctx, subscriptionRPCTimeout)
		defer cancel()
		next, gone, err := chatgpt.RefreshToken(ctx, g.savedNativeProbeClient(), g.ChatGPTEndpoints, prev, req.Reason, p.now().UTC())
		if err != nil {
			code := "refresh_failed"
			if gone {
				code = "UPSTREAM_ACCOUNT_REVOKED"
			}
			return SubscriptionRefreshTokenResponse{OK: false, PermanentGone: gone, ErrorCode: code}, http.StatusOK
		}
		raw, err := next.MarshalSecretJSON()
		if err != nil {
			return SubscriptionRefreshTokenResponse{OK: false, ErrorCode: "internal"}, http.StatusOK
		}
		defer clear(raw)
		return SubscriptionRefreshTokenResponse{
			OK: true, CredentialJSON: string(raw), ExternalAccountID: next.AccountID,
			PlanType: next.PlanType, TokenExpiresAt: next.ExpiresAt,
		}, http.StatusOK
	})
}

func (p *CredentialProxy) serveSubscriptionFetchUsage(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionFetchUsageRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			return SubscriptionFetchUsageResponse{OK: false, ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, subscriptionRPCTimeout)
		defer cancel()
		client := g.savedNativeProbeClient()
		now := p.now().UTC()
		switch req.UpstreamProvider {
		case domain.UpstreamChatGPT:
			creds, err := chatgpt.ParseCredentials(req.CredentialJSON)
			if err != nil {
				return SubscriptionFetchUsageResponse{OK: false, TokenRevoked: true, ErrorCode: "invalid_credentials"}, http.StatusOK
			}
			acctID := creds.AccountID
			if acctID == "" {
				acctID = strings.TrimSpace(req.ExternalAccountRef)
			}
			snap, err := chatgpt.FetchUsage(ctx, client, g.ChatGPTEndpoints, creds.AccessToken, acctID, now)
			if err != nil {
				var se *chatgpt.StatusError
				if errors.As(err, &se) {
					return SubscriptionFetchUsageResponse{
						OK: false, TokenExpired: se.TokenExpired, TokenRevoked: se.TokenRevoked, ErrorCode: "usage_fetch_failed",
					}, http.StatusOK
				}
				return SubscriptionFetchUsageResponse{OK: false, ErrorCode: "usage_unreachable"}, http.StatusOK
			}
			return SubscriptionFetchUsageResponse{OK: true, PlanType: snap.PlanType, Snapshot: snap}, http.StatusOK
		case domain.UpstreamCopilot:
			creds, err := copilot.ParseCredentials(req.CredentialJSON)
			if err != nil {
				return SubscriptionFetchUsageResponse{OK: false, TokenRevoked: true, ErrorCode: "invalid_credentials"}, http.StatusOK
			}
			uq, err := copilot.FetchUserAndQuota(ctx, client, creds.EnterpriseHost, g.CopilotEndpoints, creds.GitHubToken, false, now)
			if err != nil {
				var se *copilot.StatusError
				if errors.As(err, &se) {
					return SubscriptionFetchUsageResponse{
						OK: false, TokenRevoked: se.TokenRevoked, Restricted: se.Restricted, ErrorCode: "usage_fetch_failed",
					}, http.StatusOK
				}
				return SubscriptionFetchUsageResponse{OK: false, ErrorCode: "usage_unreachable"}, http.StatusOK
			}
			return SubscriptionFetchUsageResponse{OK: true, PlanType: uq.PlanType, Snapshot: uq.Snapshot}, http.StatusOK
		default:
			return SubscriptionFetchUsageResponse{OK: false, ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
	})
}

func (p *CredentialProxy) serveSubscriptionRevokeToken(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(ctx context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionRevokeTokenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			return SubscriptionRevokeTokenResponse{OK: false, ErrorCode: "invalid_request"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		switch req.UpstreamProvider {
		case domain.UpstreamChatGPT:
			creds, err := chatgpt.ParseCredentials(req.CredentialJSON)
			if err != nil || creds.RefreshToken == "" {
				return SubscriptionRevokeTokenResponse{OK: true}, http.StatusOK
			}
			if err := chatgpt.RevokeToken(ctx, g.savedNativeProbeClient(), g.ChatGPTEndpoints, creds.RefreshToken); err != nil {
				return SubscriptionRevokeTokenResponse{OK: false, ErrorCode: "revoke_failed"}, http.StatusOK
			}
			return SubscriptionRevokeTokenResponse{OK: true}, http.StatusOK
		case domain.UpstreamCopilot:
			return SubscriptionRevokeTokenResponse{OK: true}, http.StatusOK
		default:
			return SubscriptionRevokeTokenResponse{OK: false, ErrorCode: "unsupported_provider"}, http.StatusBadRequest
		}
	})
}

func (g *ModelGateway) emitSubscriptionRevokedAlert(ctx context.Context, tenantID, providerID, accountID string, at time.Time) {
	if g == nil || g.Alerts == nil {
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	g.Alerts.EmitAlert(actx, tenantID, notify.AlertPayload{
		EventType:  domain.AlertEventProviderCooldown,
		Severity:   "critical",
		Title:      "Subscription account authentication revoked",
		Summary:    "A native subscription account's OAuth token was revoked or permanently rejected by the upstream provider and requires re-login.",
		Metadata:   map[string]any{"provider_id": providerID, "account_id": accountID, "reason": "upstream_account_revoked"},
		OccurredAt: at,
	})
}

func (p *CredentialProxy) serveSubscriptionEvictSession(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveSubscriptionOp(w, r, leaf, func(_ context.Context, g *ModelGateway) (any, int) {
		var req SubscriptionEvictSessionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			return map[string]any{"ok": false}, http.StatusBadRequest
		}
		if np, ok := g.Plugins[native.PluginKey].(*native.Plugin); ok && np != nil {
			np.InvalidateCopilotSession(req.TenantID, req.AccountID, req.TokenVersion)
		}
		return map[string]any{"ok": true}, http.StatusOK
	})
}
