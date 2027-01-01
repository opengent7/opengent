package http

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type Authenticator interface {
	Authenticate(ctx context.Context, accessToken string) (auth.Identity, error)
}

type TenantAuthenticator interface {
	AuthenticateWithTenant(ctx context.Context, accessToken, tenantRef string) (auth.Identity, tenant.Resolution, error)
}

var allowedBeforePasswordChange = map[string]bool{
	"GetMe": true, "ChangeMyPassword": true, "Logout": true,
}

var sessionOnlyOperations = map[string]bool{
	"ListMySessions": true, "ListMyAPITokens": true,
	"CreateMyAPIToken": true, "RevokeMyAPIToken": true, "ChangeMyPassword": true, "Logout": true,
	"RevokeMySession": true, "CreateNativeAuthorization": true, "ConnectInstance": true,
	"RevokeInstanceSessions": true, "TransferInstance": true,
	"CreateServiceAccount": true, "UpdateServiceAccount": true, "CreateServiceAccountKey": true,
	"RevokeServiceAccountKey": true, "CreateBreakGlassGrant": true, "ApproveBreakGlassGrant": true,
	"DenyBreakGlassGrant": true, "RevokeBreakGlassGrant": true, "ConnectBreakGlassGrant": true,
	"CreateTenant": true, "DeleteTenant": true, "UpdatePlan": true,
	"ApproveSignupRequest": true, "RejectSignupRequest": true,
	"UpdateSystemSettings": true, "UpdateSecretEnvSettings": true, "UpdateInstanceLogSettings": true,
	"UpdateModelGatewaySettings": true, "UpdatePlatformProviderPolicy": true, "UpdatePlatformT3Policy": true,
	"UpdateAgentPackageSettings": true, "UpdateImageBuildSettings": true, "UpdateRelaySettings": true,
	"UpdateRuntimeRegistrationSettings": true, "UpdateRuntimeVerificationSettings": true, "UpdateSandboxDriverSettings": true,
	"UpdateMultiCloudRollout": true, "ResolveMultiCloudTransition": true, "ClearMultiCloudFreshCreateGrant": true,
	"DestroyTargetReclaimablePlacement": true,
	"UpdateSandboxInstanceSettings":     true, "UpdateDesktopReleasePolicy": true, "RollbackRuntimeRollout": true,
	"InviteTenantMember": true, "UpdateTenantMember": true, "DisableTenantMember": true, "RevokeInvitation": true,
	"PutTenantSSO": true, "TestTenantSSO": true, "TestTenantSSODraft": true, "SetTenantSecurityPolicy": true, "UpdateTenantT3Policy": true,
	"CreateTenantDomain": true, "UpdateTenantDomain": true, "VerifyTenantDomain": true, "DeleteTenantDomain": true,
	"CreateSSHInstall":    true,
	"CreateMcpConnection": true, "OpenInstanceIde": true,
	"CreateGatewayTicket": true, "OpenInstancePreview": true, "CreateInstanceShare": true,
}

type RateLimiter interface {
	Allow(key string) (bool, time.Duration)
}

func authenticate(authn Authenticator, serviceAccounts RateLimiter, ops map[string]operation, canPreResolveTenant bool) gen.StrictMiddlewareFunc {
	tenantAuthn, hasTenantAuthn := authn.(TenantAuthenticator)
	return func(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		op := ops[operationID]
		if op.public {
			if operationID == "Logout" && authn != nil {
				return func(c *gin.Context, req any) (any, error) {
					if token, ok := bearerToken(c.GetHeader("Authorization")); ok {
						if id, err := authn.Authenticate(c.Request.Context(), token); err == nil && id.TokenID == "" && id.SessionID != "" {
							ctx := auth.WithIdentity(c.Request.Context(), id)
							c.Request = c.Request.WithContext(logx.With(ctx, slog.String("user_id", id.UserID)))
						}
					}
					return next(c, req)
				}
			}
			return next
		}
		return func(c *gin.Context, req any) (any, error) {
			token, ok := bearerToken(c.GetHeader("Authorization"))
			if !ok || authn == nil {
				return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
			}
			var (
				id         auth.Identity
				resolution tenant.Resolution
				err        error
				ref        string
			)
			if hasTenantAuthn && canPreResolveTenant && op.tenant != tenantNone {
				ref = rawTenantRef(c, op.tenant)
			}
			if ref != "" {
				id, resolution, err = tenantAuthn.AuthenticateWithTenant(c.Request.Context(), token, ref)
			} else {
				id, err = authn.Authenticate(c.Request.Context(), token)
			}
			if err != nil {
				return nil, err
			}
			if id.MustChangePassword && !allowedBeforePasswordChange[operationID] {
				return nil, errs.New(errs.CodePasswordChangeRequired, "password change required")
			}
			if id.IsServiceAccount() && serviceAccounts != nil {
				if ok, retry := serviceAccounts.Allow(id.UserID); !ok {
					return nil, errs.New(errs.CodeRateLimited, "too many requests from this service account").
						WithDetails(map[string]any{"retry_after_seconds": max(int(math.Ceil(retry.Seconds())), 1)})
				}
			}
			if id.TokenID != "" {
				if sessionOnlyOperations[operationID] {
					return nil, errs.New(errs.CodePermissionDenied, "this operation requires a signed-in session, not an API token")
				}
				if op.write && !id.HasScope("write") {
					return nil, errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
						WithDetails(map[string]any{"scope": "write"})
				}
				if !op.write && !id.HasScope("read") {
					return nil, errs.New(errs.CodePermissionDenied, "the API token lacks the read scope").
						WithDetails(map[string]any{"scope": "read"})
				}
			}
			ctx := auth.WithIdentity(c.Request.Context(), id)
			if ref != "" && resolution.Resolved && (resolution.Err != nil || resolution.Scope.TenantID != "") {
				ctx = withPreResolvedTenant(ctx, preResolvedTenant{
					rawRef:           ref,
					userID:           id.UserID,
					isServiceAccount: id.IsServiceAccount(),
					isSuperAdmin:     id.IsSuperAdmin,
					resolution:       resolution,
				})
			}
			c.Request = c.Request.WithContext(logx.With(ctx, slog.String("user_id", id.UserID)))
			return next(c, req)
		}
	}
}

func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
