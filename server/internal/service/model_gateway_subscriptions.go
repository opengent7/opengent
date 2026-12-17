package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SubscriptionTransport executes outbound HTTP operations for native subscriptions via Gateway mTLS.
type SubscriptionTransport interface {
	StartSubscriptionDevice(ctx context.Context, req gateway.SubscriptionStartDeviceRequest) (gateway.SubscriptionStartDeviceResponse, error)
	PollSubscriptionDevice(ctx context.Context, req gateway.SubscriptionPollDeviceRequest) (gateway.SubscriptionPollDeviceResponse, error)
	ExchangeSubscriptionCode(ctx context.Context, req gateway.SubscriptionExchangeCodeRequest) (gateway.SubscriptionExchangeCodeResponse, error)
	RefreshSubscriptionToken(ctx context.Context, req gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error)
	FetchSubscriptionUsage(ctx context.Context, req gateway.SubscriptionFetchUsageRequest) (gateway.SubscriptionFetchUsageResponse, error)
	RevokeSubscriptionToken(ctx context.Context, req gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error)
	EvictSubscriptionSession(ctx context.Context, req gateway.SubscriptionEvictSessionRequest) error
}

// WithSubscriptionTransport injects the Gateway mTLS client for native subscription OAuth/usage RPCs.
func (s *ModelGatewayService) WithSubscriptionTransport(t SubscriptionTransport) *ModelGatewayService {
	s.subscriptions = t
	return s
}

func (s *ModelGatewayService) subTransport() SubscriptionTransport {
	if s.subscriptions != nil {
		return s.subscriptions
	}
	if t, ok := s.tester.(SubscriptionTransport); ok {
		return t
	}
	return nil
}

func signinStatePurpose(tenantID, signinID string) string {
	return "mg_signin_state:" + tenantID + ":" + signinID
}

type signinEncryptedState struct {
	DeviceID       string `json:"device_id,omitempty"`
	UserCode       string `json:"user_code,omitempty"`
	EnterpriseHost string `json:"enterprise_host,omitempty"`
	CodeVerifier   string `json:"code_verifier,omitempty"`
	OAuthState     string `json:"oauth_state,omitempty"`
	RedirectURI    string `json:"redirect_uri,omitempty"`
}

func requireNativeSubscriptionProvidersD129(ctx context.Context, q *sqlc.Queries, tenantID string) error {
	plat, err := modelGatewaySettings(ctx, q)
	if err != nil {
		return err
	}
	if !plat.AllowSubscriptionProviders {
		return errs.New(errs.CodeSubscriptionProviderNotAllowed, "native subscription providers are disabled at platform level").
			WithDetails(map[string]any{"scope": "platform", "switch": "allow_subscription_providers"})
	}
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !pol.ModelGatewaySubscriptionProviders {
		return errs.New(errs.CodeSubscriptionProviderNotAllowed, "native subscription providers are disabled for this tenant").
			WithDetails(map[string]any{"scope": "tenant", "switch": "model_gateway_subscription_providers"})
	}
	return nil
}

type nativeSubscriptionRevocationCounts struct {
	DisabledProviders  int64
	PurgedAccounts     int64
	PurgedOAuthSecrets int64
	CancelledSignins   int64
}

func (c nativeSubscriptionRevocationCounts) any() bool {
	return c.DisabledProviders > 0 || c.PurgedAccounts > 0 || c.PurgedOAuthSecrets > 0 || c.CancelledSignins > 0
}

// revokeNativeSubscriptionsTenantTx disables all ChatGPT/Copilot providers for one tenant,
// clears secret references, physically deletes all upstream_oauth secrets, and cancels waiting sign-ins
// inside the same DB transaction as the D-129 switch-off (D-142).
func revokeNativeSubscriptionsTenantTx(ctx context.Context, q *sqlc.Queries, tenantID string) (nativeSubscriptionRevocationCounts, error) {
	var counts nativeSubscriptionRevocationCounts
	secretRows, err := q.ListTenantSubscriptionOAuthAccountSecrets(ctx, tenantID)
	if err != nil {
		return counts, err
	}
	disabledProviders, err := q.DisableTenantSubscriptionProviders(ctx, tenantID)
	if err != nil {
		return counts, err
	}
	counts.DisabledProviders = disabledProviders

	purgedAccounts, err := q.ClearTenantSubscriptionAccountCredentials(ctx, tenantID)
	if err != nil {
		return counts, err
	}
	counts.PurgedAccounts = purgedAccounts

	cancelledSignins, err := q.CancelTenantWaitingSubscriptionSignins(ctx, tenantID)
	if err != nil {
		return counts, err
	}
	counts.CancelledSignins = cancelledSignins

	for _, sr := range secretRows {
		if strings.TrimSpace(sr.SecretID) == "" {
			continue
		}
		n, derr := q.DeleteModelGatewaySecret(ctx, sqlc.DeleteModelGatewaySecretParams{
			TenantID: tenantID,
			ID:       sr.SecretID,
		})
		if derr != nil {
			return counts, derr
		}
		counts.PurgedOAuthSecrets += n
	}
	return counts, nil
}

// revokeNativeSubscriptionsPlatformTx enforces D-142 immediate revocation across all tenants
// when the platform turns off allow_subscription_providers.
func revokeNativeSubscriptionsPlatformTx(ctx context.Context, q *sqlc.Queries) (nativeSubscriptionRevocationCounts, error) {
	var total nativeSubscriptionRevocationCounts
	tenants, err := q.ListAllTenantsWithSubscriptionProviders(ctx)
	if err != nil {
		return total, err
	}
	for _, tid := range tenants {
		c, err := revokeNativeSubscriptionsTenantTx(ctx, q, tid)
		if err != nil {
			return total, err
		}
		total.DisabledProviders += c.DisabledProviders
		total.PurgedAccounts += c.PurgedAccounts
		total.PurgedOAuthSecrets += c.PurgedOAuthSecrets
		total.CancelledSignins += c.CancelledSignins
	}
	return total, nil
}

type StartDeviceSigninInput struct {
	AccountLabel   string
	FlowKind       string // device_code (default) | oauth_pkce
	EnterpriseHost string
	TosAccepted    bool
}

func (s *ModelGatewayService) StartDeviceSignin(ctx context.Context, providerID string, in StartDeviceSigninInput) (*GatewaySubscriptionSignin, error) {
	if !in.TosAccepted {
		return nil, invalidArgument("tos_accepted", errors.New("explicit Terms of Service and risk acknowledgement (tos_accepted=true) is required"))
	}
	flowKind := strings.TrimSpace(in.FlowKind)
	if flowKind == "" {
		flowKind = domain.SigninFlowDeviceCode
	}
	if flowKind != domain.SigninFlowDeviceCode && flowKind != domain.SigninFlowOAuthPKCE {
		return nil, invalidArgument("flow_kind", errors.New("flow_kind must be device_code or oauth_pkce"))
	}
	label := strings.TrimSpace(in.AccountLabel)
	if label != "" {
		var err error
		label, err = domain.NormalizeAccountLabel(label)
		if err != nil {
			return nil, gatewayFieldErr(err)
		}
	}

	var (
		tenantID         string
		userID           string
		upstreamProvider string
		enterpriseHost   string
	)
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, uid string) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tid); err != nil {
			return err
		}
		p, err := loadGatewayProvider(ctx, q, tid, providerID, false)
		if err != nil {
			return err
		}
		if !domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			return invalidArgument("provider", errors.New("provider is not a native subscription upstream (chatgpt or copilot)"))
		}
		if flowKind == domain.SigninFlowOAuthPKCE && p.UpstreamProvider != domain.UpstreamChatGPT {
			return invalidArgument("flow_kind", errors.New("oauth_pkce callback fallback is only supported for chatgpt providers"))
		}
		if p.UpstreamProvider == domain.UpstreamCopilot {
			h, herr := copilot.ValidateEnterpriseHost(in.EnterpriseHost)
			if herr != nil {
				return invalidArgument("enterprise_host", herr)
			}
			enterpriseHost = h
		} else if strings.TrimSpace(in.EnterpriseHost) != "" {
			return invalidArgument("enterprise_host", errors.New("enterprise_host is only supported for copilot providers"))
		}
		tenantID, userID, upstreamProvider = tid, uid, p.UpstreamProvider
		return nil
	}); err != nil {
		return nil, err
	}

	now := s.now().UTC()
	signinID := ids.New(ids.ModelGatewaySignin)
	var (
		userCode        string
		verificationURI string
		authorizeURL    string
		pollIntervalSec int32 = 5
		expiresAt             = now.Add(15 * time.Minute)
		encState        signinEncryptedState
	)

	if flowKind == domain.SigninFlowOAuthPKCE {
		pkce, err := chatgpt.StartPKCESignin(chatgpt.Endpoints{})
		if err != nil {
			return nil, fmt.Errorf("start chatgpt pkce signin: %w", err)
		}
		authorizeURL = pkce.AuthorizeURL
		expiresAt = now.Add(10 * time.Minute)
		encState = signinEncryptedState{
			CodeVerifier: pkce.CodeVerifier,
			OAuthState:   pkce.State,
			RedirectURI:  pkce.RedirectURI,
		}
	} else {
		tr := s.subTransport()
		if tr == nil {
			return nil, errGatewayTestUnavailable
		}
		resp, err := tr.StartSubscriptionDevice(ctx, gateway.SubscriptionStartDeviceRequest{
			UpstreamProvider: upstreamProvider,
			EnterpriseHost:   enterpriseHost,
		})
		if err != nil {
			return nil, gatewayCallError(err)
		}
		if !resp.OK {
			if resp.Unavailable {
				return nil, errs.New(errs.CodeDeviceSigninUnavailable, "upstream device-code sign-in is unavailable; use oauth_pkce callback fallback").
					WithDetails(map[string]any{"upstream_provider": upstreamProvider, "fallback_flow": domain.SigninFlowOAuthPKCE})
			}
			return nil, errs.New(errs.CodeUnavailable, "failed to initiate upstream device-code sign-in").
				WithDetails(map[string]any{"upstream_provider": upstreamProvider, "reason": resp.ErrorCode})
		}
		userCode = resp.UserCode
		verificationURI = resp.VerificationURI
		if resp.IntervalSeconds > 0 {
			pollIntervalSec = int32(resp.IntervalSeconds) //nolint:gosec // bounded poll interval
		}
		if resp.ExpiresAt != nil && !resp.ExpiresAt.IsZero() {
			expiresAt = resp.ExpiresAt.UTC()
		}
		if resp.EnterpriseHost != "" {
			enterpriseHost = resp.EnterpriseHost
		}
		encState = signinEncryptedState{
			DeviceID:       resp.DeviceID,
			UserCode:       resp.UserCode,
			EnterpriseHost: enterpriseHost,
		}
	}

	rawState, err := json.Marshal(encState)
	if err != nil {
		return nil, fmt.Errorf("marshal signin state: %w", err)
	}
	defer clear(rawState)
	sealedState, err := s.box.Seal(rawState, signinStatePurpose(tenantID, signinID))
	if err != nil {
		return nil, fmt.Errorf("seal signin state: %w", err)
	}

	var out *GatewaySubscriptionSignin
	if err := s.change(ctx, func(q *sqlc.Queries, tid, uid string) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tid); err != nil {
			return err
		}
		row, err := q.CreateModelGatewaySubscriptionSignin(ctx, sqlc.CreateModelGatewaySubscriptionSigninParams{
			ID:               signinID,
			TenantID:         tid,
			ProviderID:       providerID,
			UpstreamProvider: upstreamProvider,
			FlowKind:         flowKind,
			EnterpriseHost:   enterpriseHost,
			AccountLabel:     label,
			UserCode:         userCode,
			VerificationUri:  verificationURI,
			AuthorizeUrl:     authorizeURL,
			StateEnc:         sealedState,
			PollIntervalSec:  pollIntervalSec,
			TosAcceptedBy:    text(uid),
			TosAcceptedAt:    ts(now),
			ExpiresAt:        ts(expiresAt),
			CreatedBy:        text(uid),
		})
		if err != nil {
			return err
		}
		out = newGatewaySubscriptionSignin(row)
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "startModelGatewayDeviceSignin",
			ResourceType: "model_gateway_subscription_signin",
			ResourceID:   signinID,
			Params: map[string]any{
				"provider_id":       providerID,
				"upstream_provider": upstreamProvider,
				"flow_kind":         flowKind,
				"enterprise_host":   enterpriseHost,
				"tos_accepted":      true,
				"tos_accepted_by":   userID,
			},
		})
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ModelGatewayService) GetDeviceSignin(ctx context.Context, signinID string) (*GatewaySubscriptionSignin, error) {
	var out *GatewaySubscriptionSignin
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		row, err := q.GetModelGatewaySubscriptionSignin(ctx, sqlc.GetModelGatewaySubscriptionSigninParams{
			TenantID: tenantID,
			ID:       signinID,
		})
		if err != nil {
			return notFoundOrWrap(err, "model gateway subscription signin", "load subscription signin "+signinID)
		}
		if row.Status == domain.SigninStatusWaiting && row.ExpiresAt.Valid && !row.ExpiresAt.Time.After(s.now().UTC()) {
			row.Status = domain.SigninStatusExpired
			row.ErrorCode = string(errs.CodeDeviceSigninExpired)
			row.UserCode = ""
			row.AuthorizeUrl = ""
		}
		out = newGatewaySubscriptionSignin(row)
		return nil
	})
	return out, err
}

func (s *ModelGatewayService) CancelDeviceSignin(ctx context.Context, signinID string) (*GatewaySubscriptionSignin, error) {
	var out *GatewaySubscriptionSignin
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := q.GetModelGatewaySubscriptionSigninForUpdate(ctx, sqlc.GetModelGatewaySubscriptionSigninForUpdateParams{
			TenantID: tenantID,
			ID:       signinID,
		})
		if err != nil {
			return notFoundOrWrap(err, "model gateway subscription signin", "load subscription signin "+signinID)
		}
		if cur.Status != domain.SigninStatusWaiting {
			out = newGatewaySubscriptionSignin(cur)
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "cancelModelGatewayDeviceSignin",
				ResourceType: "model_gateway_subscription_signin",
				ResourceID:   signinID,
				Params: map[string]any{
					"provider_id":       cur.ProviderID,
					"upstream_provider": cur.UpstreamProvider,
					"status":            cur.Status,
					"noop":              true,
				},
			})
		}
		updated, err := q.CancelModelGatewaySubscriptionSignin(ctx, sqlc.CancelModelGatewaySubscriptionSigninParams{
			TenantID: tenantID,
			ID:       signinID,
		})
		if err != nil {
			return err
		}
		out = newGatewaySubscriptionSignin(updated)
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "cancelModelGatewayDeviceSignin",
			ResourceType: "model_gateway_subscription_signin",
			ResourceID:   signinID,
			Params: map[string]any{
				"provider_id":       cur.ProviderID,
				"upstream_provider": cur.UpstreamProvider,
			},
		})
	})
	return out, err
}

func (s *ModelGatewayService) CompleteDeviceSigninCallback(ctx context.Context, signinID, callbackURL string) (*GatewaySubscriptionSignin, error) {
	var (
		userID         string
		signinRow      sqlc.ModelGatewaySubscriptionSignin
		decryptedState signinEncryptedState
	)
	now := s.now().UTC()
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, uid string) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tid); err != nil {
			return err
		}
		row, err := q.GetModelGatewaySubscriptionSignin(ctx, sqlc.GetModelGatewaySubscriptionSigninParams{
			TenantID: tid,
			ID:       signinID,
		})
		if err != nil {
			return notFoundOrWrap(err, "model gateway subscription signin", "load subscription signin "+signinID)
		}
		if row.FlowKind != domain.SigninFlowOAuthPKCE {
			return invalidArgument("signin", errors.New("callback completion is only supported for oauth_pkce sign-in sessions"))
		}
		if row.Status != domain.SigninStatusWaiting {
			return errs.New(errs.CodeInvalidState, "sign-in session is no longer waiting")
		}
		if row.ExpiresAt.Valid && !row.ExpiresAt.Time.After(now) {
			return errs.New(errs.CodeDeviceSigninExpired, "sign-in session has expired; start a new sign-in")
		}
		raw, err := s.box.Open(row.StateEnc, signinStatePurpose(tid, signinID))
		if err != nil {
			return fmt.Errorf("decrypt signin state: %w", err)
		}
		defer clear(raw)
		if err := json.Unmarshal(raw, &decryptedState); err != nil {
			return fmt.Errorf("decode signin state: %w", err)
		}
		userID, signinRow = uid, row
		return nil
	}); err != nil {
		return nil, err
	}

	code, err := chatgpt.ParsePKCECallbackURL(callbackURL, decryptedState.OAuthState)
	if err != nil {
		return nil, invalidArgument("callback_url", errors.New("callback URL is invalid or state does not match"))
	}
	tr := s.subTransport()
	if tr == nil {
		return nil, errGatewayTestUnavailable
	}
	ex, err := tr.ExchangeSubscriptionCode(ctx, gateway.SubscriptionExchangeCodeRequest{
		UpstreamProvider: signinRow.UpstreamProvider,
		Code:             code,
		CodeVerifier:     decryptedState.CodeVerifier,
		RedirectURI:      decryptedState.RedirectURI,
	})
	if err != nil {
		return nil, gatewayCallError(err)
	}
	if !ex.OK || ex.CredentialJSON == "" {
		return nil, errs.New(errs.CodeUnavailable, "failed to exchange authorization code with upstream provider")
	}

	// Best-effort initial usage fetch before saving so the account immediately shows plan & rolling quota windows.
	var initialSnap *domain.SubscriptionQuotaSnapshot
	planType := ex.PlanType
	if ures, uerr := tr.FetchSubscriptionUsage(ctx, gateway.SubscriptionFetchUsageRequest{
		UpstreamProvider:   signinRow.UpstreamProvider,
		CredentialJSON:     ex.CredentialJSON,
		ExternalAccountRef: ex.ExternalAccountID,
	}); uerr == nil && ures.OK && ures.Snapshot != nil {
		initialSnap = ures.Snapshot
		if ures.PlanType != "" {
			planType = ures.PlanType
		}
	}

	var out *GatewaySubscriptionSignin
	if err := s.change(ctx, func(q *sqlc.Queries, tid, uid string) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tid); err != nil {
			return err
		}
		locked, err := q.GetModelGatewaySubscriptionSigninForUpdate(ctx, sqlc.GetModelGatewaySubscriptionSigninForUpdateParams{
			TenantID: tid,
			ID:       signinID,
		})
		if err != nil {
			return notFoundOrWrap(err, "model gateway subscription signin", "lock subscription signin "+signinID)
		}
		if locked.Status != domain.SigninStatusWaiting {
			return errs.New(errs.CodeInvalidState, "sign-in session was already completed or cancelled")
		}
		acct, err := s.upsertSubscriptionAccountTx(ctx, q, tid, uid, locked, subscriptionCompletedPayload{
			AuthKind:          domain.AccountAuthOAuthSubscription,
			CredentialJSON:    ex.CredentialJSON,
			ExternalAccountID: ex.ExternalAccountID,
			DisplayIdentity:   ex.DisplayIdentity,
			PlanType:          planType,
			TokenExpiresAt:    ex.TokenExpiresAt,
			QuotaSnapshot:     initialSnap,
		})
		if err != nil {
			return err
		}
		completed, err := q.CompleteModelGatewaySubscriptionSignin(ctx, sqlc.CompleteModelGatewaySubscriptionSigninParams{
			TenantID:  tid,
			ID:        signinID,
			AccountID: text(acct.ID),
		})
		if err != nil {
			return err
		}
		out = newGatewaySubscriptionSignin(completed)
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "completeModelGatewayDeviceSigninCallback",
			ResourceType: "model_gateway_account",
			ResourceID:   acct.ID,
			Params: map[string]any{
				"provider_id":       locked.ProviderID,
				"signin_id":         signinID,
				"upstream_provider": locked.UpstreamProvider,
				"plan_type":         acct.PlanType,
				"actor_id":          userID,
			},
		})
	}); err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

type subscriptionCompletedPayload struct {
	AuthKind          string
	CredentialJSON    string
	ExternalAccountID string
	DisplayIdentity   string
	PlanType          string
	TokenExpiresAt    *time.Time
	QuotaSnapshot     *domain.SubscriptionQuotaSnapshot
}

func (s *ModelGatewayService) upsertSubscriptionAccountTx(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, actorID string,
	signin sqlc.ModelGatewaySubscriptionSignin,
	payload subscriptionCompletedPayload,
) (*GatewayAccount, error) {
	now := s.now().UTC()
	var quotaRaw []byte
	var observedAt pgtype.Timestamptz
	if payload.QuotaSnapshot != nil {
		b, _ := json.Marshal(payload.QuotaSnapshot)
		quotaRaw = b
		observedAt = ts(now)
	}
	var tokenExp pgtype.Timestamptz
	if payload.TokenExpiresAt != nil && !payload.TokenExpiresAt.IsZero() {
		tokenExp = ts(payload.TokenExpiresAt.UTC())
	}
	last4 := subscriptionCredentialLast4(signin.UpstreamProvider, payload.CredentialJSON)

	// Renew existing account when the same external_account_ref already exists under this provider.
	if strings.TrimSpace(payload.ExternalAccountID) != "" {
		existing, err := q.FindSubscriptionAccountByExternalRef(ctx, sqlc.FindSubscriptionAccountByExternalRefParams{
			TenantID:           tenantID,
			ProviderID:         signin.ProviderID,
			ExternalAccountRef: payload.ExternalAccountID,
		})
		if err == nil {
			secretID := existing.ModelGatewayAccount.SecretID.String
			subBoundDest := "subscription:" + signin.UpstreamProvider
			if secretID != "" {
				if err := s.rotateGatewaySecretWithLast4(ctx, q, tenantID, secretID, domain.SecretPurposeUpstreamOAuth, payload.CredentialJSON, last4, subBoundDest); err != nil {
					return nil, err
				}
			} else {
				sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, actorID, existing.ModelGatewayAccount.ID, domain.SecretPurposeUpstreamOAuth, payload.CredentialJSON, last4, subBoundDest)
				if err != nil {
					return nil, err
				}
				secretID = sid
			}
			updated, err := q.UpdateSubscriptionAccountTokenMeta(ctx, sqlc.UpdateSubscriptionAccountTokenMetaParams{
				TenantID:           tenantID,
				ID:                 existing.ModelGatewayAccount.ID,
				SecretID:           text(secretID),
				PlanType:           payload.PlanType,
				ExternalAccountRef: payload.ExternalAccountID,
				TokenExpiresAt:     tokenExp,
			})
			if err != nil {
				return nil, err
			}
			if len(quotaRaw) > 0 {
				if qUpdated, qerr := q.UpdateSubscriptionAccountQuota(ctx, sqlc.UpdateSubscriptionAccountQuotaParams{
					TenantID:      tenantID,
					ID:            existing.ModelGatewayAccount.ID,
					QuotaSnapshot: quotaRaw,
					ObservedAt:    observedAt,
					PlanType:      payload.PlanType,
				}); qerr == nil {
					updated = qUpdated
				}
			}
			return newGatewayAccount(updated, last4), nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}

	label := strings.TrimSpace(signin.AccountLabel)
	if label == "" {
		label = domain.MaskEmailAddress(payload.DisplayIdentity)
	}
	if label == "" {
		label = signin.UpstreamProvider + "-account"
	}
	acctID := ids.New(ids.ModelGatewayAccount)
	sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, actorID, acctID, domain.SecretPurposeUpstreamOAuth, payload.CredentialJSON, last4, "subscription:"+signin.UpstreamProvider)
	if err != nil {
		return nil, err
	}
	tosBy := signin.TosAcceptedBy
	if !tosBy.Valid && actorID != "" {
		tosBy = text(actorID)
	}
	tosAt := signin.TosAcceptedAt
	if !tosAt.Valid {
		tosAt = ts(now)
	}
	created, err := q.CreateSubscriptionGatewayAccount(ctx, sqlc.CreateSubscriptionGatewayAccountParams{
		ID:                 acctID,
		TenantID:           tenantID,
		ProviderID:         signin.ProviderID,
		SecretID:           text(sid),
		ExternalAccountRef: payload.ExternalAccountID,
		AccountLabel:       label,
		AuthKind:           payload.AuthKind,
		Status:             domain.AccountStatusActive,
		PlanType:           payload.PlanType,
		TokenExpiresAt:     tokenExp,
		QuotaSnapshot:      quotaRaw,
		ObservedAt:         observedAt,
		TosAcceptedBy:      tosBy,
		TosAcceptedAt:      tosAt,
		CreatedBy:          text(actorID),
	})
	if err != nil {
		// Disambiguate label collision automatically for multi-seat same-email sign-ins.
		if isUniqueViolation(err) {
			suffix := acctID[max(0, len(acctID)-6):]
			created, err = q.CreateSubscriptionGatewayAccount(ctx, sqlc.CreateSubscriptionGatewayAccountParams{
				ID:                 acctID,
				TenantID:           tenantID,
				ProviderID:         signin.ProviderID,
				SecretID:           text(sid),
				ExternalAccountRef: payload.ExternalAccountID,
				AccountLabel:       label + "-" + suffix,
				AuthKind:           payload.AuthKind,
				Status:             domain.AccountStatusActive,
				PlanType:           payload.PlanType,
				TokenExpiresAt:     tokenExp,
				QuotaSnapshot:      quotaRaw,
				ObservedAt:         observedAt,
				TosAcceptedBy:      tosBy,
				TosAcceptedAt:      tosAt,
				CreatedBy:          text(actorID),
			})
		}
		if err != nil {
			return nil, err
		}
	}
	return newGatewayAccount(created, last4), nil
}

func subscriptionCredentialLast4(upstreamProvider, rawJSON string) string {
	switch upstreamProvider {
	case domain.UpstreamChatGPT:
		if c, err := chatgpt.ParseCredentials(rawJSON); err == nil {
			if c.RefreshToken != "" {
				return secret.Last4(c.RefreshToken)
			}
			return secret.Last4(c.AccessToken)
		}
	case domain.UpstreamCopilot:
		if c, err := copilot.ParseCredentials(rawJSON); err == nil {
			return secret.Last4(c.GitHubToken)
		}
	}
	return secret.Last4(rawJSON)
}

// RefreshAccountUsage fetches live rolling usage windows for a subscription account and persists quota_snapshot.
func (s *ModelGatewayService) RefreshAccountUsage(ctx context.Context, accountID string) (*GatewayAccount, error) {
	var tenantID, providerID string
	if err := s.manage(ctx, func(q *sqlc.Queries, tid, _ string) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tid); err != nil {
			return err
		}
		row, err := q.GetModelGatewayAccountByID(ctx, sqlc.GetModelGatewayAccountByIDParams{TenantID: tid, ID: accountID})
		if err != nil {
			return notFoundOrWrap(err, "model gateway account", "load model gateway account "+accountID)
		}
		if !domain.IsSubscriptionUpstreamProvider(row.UpstreamProvider) {
			return invalidArgument("account", errors.New("usage refresh is only supported for native subscription accounts"))
		}
		tenantID = tid
		providerID = row.ModelGatewayAccount.ProviderID
		return nil
	}); err != nil {
		return nil, err
	}
	return s.refreshAccountUsageInternal(ctx, tenantID, providerID, accountID, true)
}

func (s *ModelGatewayService) refreshAccountUsageInternal(ctx context.Context, tenantID, providerID, accountID string, auditManual bool) (*GatewayAccount, error) {
	tr := s.subTransport()
	if tr == nil {
		return nil, errGatewayTestUnavailable
	}
	var (
		upstreamProvider string
		extRef           string
		credJSON         string
	)
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
			return err
		}
		row, err := q.GetModelGatewayAccountCredential(ctx, sqlc.GetModelGatewayAccountCredentialParams{
			TenantID: tenantID, ProviderID: providerID, AccountID: accountID,
		})
		if err != nil {
			return notFoundOrWrap(err, "model gateway account", "load subscription account credential "+accountID)
		}
		plain, err := openSecretValue(s.box, tenantID, row.SecretID, row.ValueEnc, row.BoundDestination, row.AadVersion)
		if err != nil {
			return fmt.Errorf("decrypt subscription credential: %w", err)
		}
		credJSON = string(plain)
		clear(plain)
		upstreamProvider = row.UpstreamProvider
		extRef = row.ExternalAccountRef
		return nil
	}); err != nil {
		return nil, err
	}

	res, err := tr.FetchSubscriptionUsage(ctx, gateway.SubscriptionFetchUsageRequest{
		UpstreamProvider:   upstreamProvider,
		CredentialJSON:     credJSON,
		ExternalAccountRef: extRef,
	})
	if err != nil {
		return nil, gatewayCallError(err)
	}
	// Single forced refresh retry when ChatGPT answers 401 token_expired on /wham/usage.
	if !res.OK && res.TokenExpired && upstreamProvider == domain.UpstreamChatGPT {
		if refreshedJSON, rerr := s.refreshSubscriptionAccountTokenInternal(ctx, tenantID, accountID, chatgpt.RefreshReasonRecovery); rerr == nil && refreshedJSON != "" {
			res, err = tr.FetchSubscriptionUsage(ctx, gateway.SubscriptionFetchUsageRequest{
				UpstreamProvider:   upstreamProvider,
				CredentialJSON:     refreshedJSON,
				ExternalAccountRef: extRef,
			})
			if err != nil {
				return nil, gatewayCallError(err)
			}
		}
	}
	if !res.OK {
		if res.TokenRevoked {
			_ = s.markSubscriptionAccountError(ctx, tenantID, providerID, accountID, string(errs.CodeUpstreamAccountRevoked))
			return nil, errs.New(errs.CodeUpstreamAccountRevoked, "subscription account token was revoked by upstream; sign in again")
		}
		return nil, errs.New(errs.CodeUnavailable, "failed to fetch subscription usage from upstream").
			WithDetails(map[string]any{"reason": res.ErrorCode})
	}
	if res.Snapshot == nil {
		return nil, errs.New(errs.CodeUnavailable, "upstream returned empty usage snapshot")
	}
	snapRaw, err := json.Marshal(res.Snapshot)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	var out *GatewayAccount
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		updated, err := q.UpdateSubscriptionAccountQuota(ctx, sqlc.UpdateSubscriptionAccountQuotaParams{
			TenantID:      tenantID,
			ID:            accountID,
			QuotaSnapshot: snapRaw,
			ObservedAt:    ts(now),
			PlanType:      res.PlanType,
		})
		if err != nil {
			return err
		}
		l4, _ := secretLast4(ctx, q, tenantID, updated.SecretID)
		out = newGatewayAccount(updated, l4)
		if auditManual {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "refreshModelGatewayAccountUsage",
				ResourceType: "model_gateway_account",
				ResourceID:   accountID,
				Params: map[string]any{
					"provider_id":       providerID,
					"upstream_provider": upstreamProvider,
					"plan_type":         updated.PlanType,
					"windows_count":     len(res.Snapshot.Windows),
				},
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ModelGatewayService) refreshSubscriptionAccountTokenInternal(ctx context.Context, tenantID, accountID, reason string) (string, error) {
	tr := s.subTransport()
	if tr == nil {
		return "", errGatewayTestUnavailable
	}
	var outJSON string
	var permanentGone bool
	var (
		providerID string
		revokedErr error
	)
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.LockSubscriptionAccountRefresh(ctx, sqlc.LockSubscriptionAccountRefreshParams{
			TenantID: tenantID, AccountID: accountID,
		}); err != nil {
			return err
		}
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
			return err
		}
		row, err := q.GetSubscriptionAccountForUpdate(ctx, sqlc.GetSubscriptionAccountForUpdateParams{
			TenantID: tenantID, ID: accountID,
		})
		if err != nil {
			return err
		}
		providerID = row.ProviderID
		if row.Status != domain.AccountStatusActive || !row.SecretID.Valid || row.UpstreamProvider != domain.UpstreamChatGPT {
			return nil
		}
		// Double-check after acquiring PG advisory lock: another replica may have already rotated this token.
		if reason == chatgpt.RefreshReasonExpiry && row.TokenExpiresAt.Valid && row.TokenExpiresAt.Time.After(s.now().UTC().Add(5*time.Minute)) {
			plain, oerr := openSecretValue(s.box, tenantID, row.SecretID.String, row.SecretValueEnc, row.SecretBoundDestination, row.SecretAadVersion)
			if oerr == nil {
				outJSON = string(plain)
				clear(plain)
			}
			return nil
		}
		plain, err := openSecretValue(s.box, tenantID, row.SecretID.String, row.SecretValueEnc, row.SecretBoundDestination, row.SecretAadVersion)
		if err != nil {
			return err
		}
		curJSON := string(plain)
		clear(plain)

		resp, rerr := tr.RefreshSubscriptionToken(ctx, gateway.SubscriptionRefreshTokenRequest{
			UpstreamProvider: row.UpstreamProvider,
			CredentialJSON:   curJSON,
			Reason:           reason,
		})
		if rerr != nil {
			return rerr
		}
		if !resp.OK {
			if resp.PermanentGone {
				if _, merr := q.MarkSubscriptionAccountError(ctx, sqlc.MarkSubscriptionAccountErrorParams{
					TenantID:  tenantID,
					ID:        accountID,
					ErrorCode: string(errs.CodeUpstreamAccountRevoked),
				}); merr != nil {
					return merr
				}
				if aerr := s.audit.Record(ctx, q, audit.Entry{
					TenantID:     tenantID,
					ActorType:    audit.ActorSystem,
					ActorID:      "subscription-refresher",
					Action:       "markModelGatewayAccountError",
					ResourceType: "model_gateway_account",
					ResourceID:   accountID,
					Params:       map[string]any{"provider_id": row.ProviderID, "error_code": string(errs.CodeUpstreamAccountRevoked)},
				}); aerr != nil {
					return aerr
				}
				permanentGone = true
				revokedErr = errs.New(errs.CodeUpstreamAccountRevoked, "subscription refresh token permanently rejected")
				return nil
			}
			return errors.New("subscription token refresh failed")
		}
		last4 := subscriptionCredentialLast4(row.UpstreamProvider, resp.CredentialJSON)
		subBoundDest := row.SecretBoundDestination
		if subBoundDest == "" {
			subBoundDest = "subscription:" + row.UpstreamProvider
		}
		if err := s.rotateGatewaySecretWithLast4(ctx, q, tenantID, row.SecretID.String, domain.SecretPurposeUpstreamOAuth, resp.CredentialJSON, last4, subBoundDest); err != nil {
			return err
		}
		var tokenExp pgtype.Timestamptz
		if resp.TokenExpiresAt != nil && !resp.TokenExpiresAt.IsZero() {
			tokenExp = ts(resp.TokenExpiresAt.UTC())
		}
		if _, err := q.UpdateSubscriptionAccountTokenMeta(ctx, sqlc.UpdateSubscriptionAccountTokenMetaParams{
			TenantID:           tenantID,
			ID:                 accountID,
			PlanType:           resp.PlanType,
			ExternalAccountRef: resp.ExternalAccountID,
			TokenExpiresAt:     tokenExp,
		}); err != nil {
			return err
		}
		outJSON = resp.CredentialJSON
		return nil
	})
	if err == nil && revokedErr != nil {
		err = revokedErr
	}
	if permanentGone && err == revokedErr && s.alerts != nil && providerID != "" {
		s.alerts.EmitAlert(ctx, tenantID, notify.AlertPayload{
			EventType:  domain.AlertEventProviderCooldown,
			Severity:   "critical",
			Title:      "Subscription account authentication revoked",
			Summary:    "A native subscription account's OAuth refresh token was permanently rejected and requires re-login.",
			Metadata:   map[string]any{"provider_id": providerID, "account_id": accountID, "reason": "upstream_account_revoked"},
			OccurredAt: s.now().UTC(),
		})
	}
	return outJSON, err
}

func (s *ModelGatewayService) markSubscriptionAccountError(ctx context.Context, tenantID, providerID, accountID, errorCode string) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.MarkSubscriptionAccountError(ctx, sqlc.MarkSubscriptionAccountErrorParams{
			TenantID:  tenantID,
			ID:        accountID,
			ErrorCode: errorCode,
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID:     tenantID,
			ActorType:    audit.ActorSystem,
			ActorID:      "subscription-refresher",
			Action:       "markModelGatewayAccountError",
			ResourceType: "model_gateway_account",
			ResourceID:   accountID,
			Params:       map[string]any{"provider_id": providerID, "error_code": errorCode},
		})
	})
}

func (s *ModelGatewayService) bestEffortRevokeAccountToken(ctx context.Context, tenantID, upstreamProvider, accountID string, tokenVersion int64, secretID string) {
	tr := s.subTransport()
	if tr == nil || !domain.IsSubscriptionUpstreamProvider(upstreamProvider) {
		return
	}
	if secretID != "" {
		var rawJSON string
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: secretID})
			if err != nil {
				return err
			}
			plain, err := openSecretValue(s.box, tenantID, secretID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
			if err != nil {
				return err
			}
			rawJSON = string(plain)
			clear(plain)
			return nil
		})
		if rawJSON != "" {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_, _ = tr.RevokeSubscriptionToken(rctx, gateway.SubscriptionRevokeTokenRequest{
				UpstreamProvider: upstreamProvider,
				CredentialJSON:   rawJSON,
			})
			cancel()
		}
	}
	if upstreamProvider == domain.UpstreamCopilot && accountID != "" {
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = tr.EvictSubscriptionSession(ectx, gateway.SubscriptionEvictSessionRequest{
			TenantID:     tenantID,
			AccountID:    accountID,
			TokenVersion: tokenVersion,
		})
		cancel()
	}
}

// SweepSubscriptionSignins polls waiting device-code sign-ins and expires stale ones (River worker).
func (s *ModelGatewayService) SweepSubscriptionSignins(ctx context.Context) error {
	now := s.now().UTC()
	var waiting []sqlc.ListWaitingSubscriptionSigninsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.ExpireStaleSubscriptionSignins(ctx, ts(now)); err != nil {
			return err
		}
		var err error
		waiting, err = q.ListWaitingSubscriptionSignins(ctx, 50)
		return err
	}); err != nil {
		return err
	}
	tr := s.subTransport()
	if tr == nil || len(waiting) == 0 {
		return nil
	}
	for _, item := range waiting {
		interval := time.Duration(max(item.PollIntervalSec, 5)) * time.Second
		if item.UpdatedAt.Valid && now.Sub(item.UpdatedAt.Time) < interval {
			continue
		}
		s.pollSingleDeviceSignin(ctx, tr, item.TenantID, item.ID, now)
	}
	return nil
}

func (s *ModelGatewayService) pollSingleDeviceSignin(ctx context.Context, tr SubscriptionTransport, tenantID, signinID string, now time.Time) {
	var (
		signinRow sqlc.ModelGatewaySubscriptionSignin
		state     signinEncryptedState
		ready     bool
	)
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		row, err := q.GetModelGatewaySubscriptionSignin(ctx, sqlc.GetModelGatewaySubscriptionSigninParams{
			TenantID: tenantID, ID: signinID,
		})
		if err != nil || row.Status != domain.SigninStatusWaiting {
			return nil
		}
		if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
			_, _ = q.CancelModelGatewaySubscriptionSignin(ctx, sqlc.CancelModelGatewaySubscriptionSigninParams{TenantID: tenantID, ID: signinID})
			return nil
		}
		if row.ExpiresAt.Valid && !row.ExpiresAt.Time.After(now) {
			_, _ = q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
				TenantID: tenantID, ID: signinID, Status: domain.SigninStatusExpired, ErrorCode: string(errs.CodeDeviceSigninExpired),
			})
			return nil
		}
		plain, err := s.box.Open(row.StateEnc, signinStatePurpose(tenantID, signinID))
		if err != nil {
			return err
		}
		defer clear(plain)
		if err := json.Unmarshal(plain, &state); err != nil {
			return err
		}
		signinRow, ready = row, true
		return nil
	}); err != nil || !ready {
		return
	}

	resp, err := tr.PollSubscriptionDevice(ctx, gateway.SubscriptionPollDeviceRequest{
		UpstreamProvider: signinRow.UpstreamProvider,
		EnterpriseHost:   state.EnterpriseHost,
		DeviceID:         state.DeviceID,
		UserCode:         state.UserCode,
	})
	if err != nil || (!resp.OK && resp.Status == "failed" && resp.ErrorCode == "poll_unreachable") {
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			bumped, berr := q.BumpModelGatewaySubscriptionSigninMiss(ctx, sqlc.BumpModelGatewaySubscriptionSigninMissParams{
				TenantID: tenantID, ID: signinID,
			})
			if berr == nil && bumped.MissCount >= 5 {
				_, _ = q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
					TenantID: tenantID, ID: signinID, Status: domain.SigninStatusFailed, ErrorCode: string(errs.CodeDeviceSigninUnavailable),
				})
			}
			return nil
		})
		return
	}

	switch resp.Status {
	case "pending":
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			return q.TouchModelGatewaySubscriptionSignin(ctx, sqlc.TouchModelGatewaySubscriptionSigninParams{TenantID: tenantID, ID: signinID})
		})
	case "slow_down":
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			return q.BumpModelGatewaySubscriptionSigninInterval(ctx, sqlc.BumpModelGatewaySubscriptionSigninIntervalParams{TenantID: tenantID, ID: signinID})
		})
	case "expired":
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			_, _ = q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
				TenantID: tenantID, ID: signinID, Status: domain.SigninStatusExpired, ErrorCode: string(errs.CodeDeviceSigninExpired),
			})
			return nil
		})
	case "ready":
		if !resp.OK || resp.CredentialJSON == "" {
			_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
				_, _ = q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
					TenantID: tenantID, ID: signinID, Status: domain.SigninStatusFailed, ErrorCode: firstNonEmpty(resp.ErrorCode, "signin_failed"),
				})
				return nil
			})
			return
		}
		completed := false
		saveFailed := false
		if txErr := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
				return err
			}
			locked, lerr := q.GetModelGatewaySubscriptionSigninForUpdate(ctx, sqlc.GetModelGatewaySubscriptionSigninForUpdateParams{
				TenantID: tenantID, ID: signinID,
			})
			if lerr != nil || locked.Status != domain.SigninStatusWaiting {
				return nil
			}
			if err := requireNativeSubscriptionProvidersD129(ctx, q, tenantID); err != nil {
				_, _ = q.CancelModelGatewaySubscriptionSignin(ctx, sqlc.CancelModelGatewaySubscriptionSigninParams{TenantID: tenantID, ID: signinID})
				return nil
			}
			actorID := locked.CreatedBy.String
			acct, aerr := s.upsertSubscriptionAccountTx(ctx, q, tenantID, actorID, locked, subscriptionCompletedPayload{
				AuthKind:          domain.AccountAuthDeviceCode,
				CredentialJSON:    resp.CredentialJSON,
				ExternalAccountID: resp.ExternalAccountID,
				DisplayIdentity:   resp.DisplayIdentity,
				PlanType:          resp.PlanType,
				TokenExpiresAt:    resp.TokenExpiresAt,
				QuotaSnapshot:     resp.QuotaSnapshot,
			})
			if aerr != nil {
				// Return error so WithScopeTx rolls back any partial secret/audit writes (and avoids 25P02 aborted-tx writes).
				saveFailed = true
				return aerr
			}
			if _, cerr := q.CompleteModelGatewaySubscriptionSignin(ctx, sqlc.CompleteModelGatewaySubscriptionSigninParams{
				TenantID: tenantID, ID: signinID, AccountID: text(acct.ID),
			}); cerr != nil {
				return cerr
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "subscription-poller",
				Action:       "completeModelGatewayDeviceSignin",
				ResourceType: "model_gateway_account",
				ResourceID:   acct.ID,
				Params: map[string]any{
					"provider_id":       locked.ProviderID,
					"signin_id":         signinID,
					"upstream_provider": locked.UpstreamProvider,
					"plan_type":         acct.PlanType,
				},
			}); err != nil {
				return err
			}
			if s.instanceSync != nil {
				if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, tenantID, ""); err != nil {
					return err
				}
			}
			completed = true
			return nil
		}); txErr != nil {
			s.log().WarnContext(ctx, "complete polled subscription signin", "tenant_id", tenantID, "signin_id", signinID, "error", txErr)
		}
		if saveFailed {
			if ferr := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
				if _, err := q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
					TenantID: tenantID, ID: signinID, Status: domain.SigninStatusFailed, ErrorCode: "account_save_failed",
				}); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return nil
					}
					return err
				}
				return s.audit.Record(ctx, q, audit.Entry{
					TenantID:     tenantID,
					ActorType:    audit.ActorSystem,
					ActorID:      "subscription-poller",
					Action:       "completeModelGatewayDeviceSignin",
					ResourceType: "model_gateway_subscription_signin",
					ResourceID:   signinID,
					Result:       audit.ResultFailure,
					Params: map[string]any{
						"provider_id":       signinRow.ProviderID,
						"upstream_provider": signinRow.UpstreamProvider,
						"error_code":        "account_save_failed",
					},
				})
			}); ferr != nil {
				s.log().WarnContext(ctx, "mark polled subscription signin failed", "tenant_id", tenantID, "signin_id", signinID, "error", ferr)
			}
		}
		if completed {
			s.reconcileAutoGroupsForTenantBestEffort(ctx, tenantID)
		}
	default:
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			_, _ = q.FailModelGatewaySubscriptionSignin(ctx, sqlc.FailModelGatewaySubscriptionSigninParams{
				TenantID: tenantID, ID: signinID, Status: domain.SigninStatusFailed, ErrorCode: firstNonEmpty(resp.ErrorCode, resp.Status),
			})
			return nil
		})
	}
}

// SweepSubscriptionTokenRefreshes proactively refreshes expiring ChatGPT OAuth tokens (River worker).
func (s *ModelGatewayService) SweepSubscriptionTokenRefreshes(ctx context.Context) error {
	now := s.now().UTC()
	var due []sqlc.ListDueSubscriptionTokenRefreshesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueSubscriptionTokenRefreshes(ctx, sqlc.ListDueSubscriptionTokenRefreshesParams{
			RefreshBefore: ts(now.Add(10 * time.Minute)),
			PageLimit:     50,
		})
		return err
	}); err != nil {
		return err
	}
	for _, item := range due {
		if item.UpstreamProvider != domain.UpstreamChatGPT {
			continue
		}
		_, _ = s.refreshSubscriptionAccountTokenInternal(ctx, item.TenantID, item.ID, chatgpt.RefreshReasonExpiry)
	}
	return nil
}

// SweepSubscriptionQuotaRefreshes periodically updates rolling quota windows for active subscription accounts (River worker).
func (s *ModelGatewayService) SweepSubscriptionQuotaRefreshes(ctx context.Context) error {
	now := s.now().UTC()
	var due []sqlc.ListDueSubscriptionQuotaRefreshesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueSubscriptionQuotaRefreshes(ctx, sqlc.ListDueSubscriptionQuotaRefreshesParams{
			ObservedBefore: ts(now.Add(-time.Minute)),
			PageLimit:      50,
		})
		return err
	}); err != nil {
		return err
	}
	for _, item := range due {
		_, _ = s.refreshAccountUsageInternal(ctx, item.TenantID, item.ProviderID, item.ID, false)
	}
	return nil
}
