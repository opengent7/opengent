package http

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const failureAuditTimeout = 5 * time.Second

type TenantResolver interface {
	Resolve(ctx context.Context, id auth.Identity, ref string) (tenant.Scope, error)
}

type FailureRecorder interface {
	RecordFailure(ctx context.Context, e audit.Entry) error
}

type preResolvedTenantKey struct{}

type preResolvedTenant struct {
	rawRef           string
	userID           string
	isServiceAccount bool
	isSuperAdmin     bool
	resolution       tenant.Resolution
}

func withPreResolvedTenant(ctx context.Context, pre preResolvedTenant) context.Context {
	return context.WithValue(ctx, preResolvedTenantKey{}, pre)
}

func preResolvedTenantFromContext(ctx context.Context) (preResolvedTenant, bool) {
	pre, ok := ctx.Value(preResolvedTenantKey{}).(preResolvedTenant)
	return pre, ok
}

func rawTenantRef(c *gin.Context, src tenantSource) string {
	switch src {
	case tenantFromHeader:
		return c.GetHeader(TenantHeader)
	case tenantFromPath:
		return c.Param("tenant")
	default:
		return ""
	}
}

func resolveTenant(resolver TenantResolver, ops map[string]operation) gen.StrictMiddlewareFunc {
	return func(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		src := ops[operationID].tenant
		if src == tenantNone {
			return next
		}
		return func(c *gin.Context, req any) (any, error) {
			ref := rawTenantRef(c, src)
			ctx := c.Request.Context()
			id, ok := auth.FromContext(ctx)
			if !ok || resolver == nil {
				return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
			}
			if ref == "" {
				return nil, errs.New(errs.CodeInvalidArgument, TenantHeader+" header is required")
			}
			var (
				sc  tenant.Scope
				err error
			)
			if pre, ok := preResolvedTenantFromContext(ctx); ok &&
				pre.resolution.Resolved &&
				pre.rawRef == ref &&
				pre.userID == id.UserID &&
				pre.isServiceAccount == id.IsServiceAccount() &&
				pre.isSuperAdmin == id.IsSuperAdmin &&
				(pre.resolution.Err != nil || pre.resolution.Scope.TenantID != "") {
				sc, err = pre.resolution.Scope, pre.resolution.Err
			} else {
				sc, err = resolver.Resolve(ctx, id, ref)
			}
			if err != nil {
				return nil, err
			}
			if sc.TenantID == ids.PoolTenant && !poolTenantOperations[operationID] {
				return nil, errs.NotFound("tenant")
			}
			if sc.Status == domain.TenantDeleting && !sc.SuperAdmin && sc.Role == authz.TenantAdmin && !deletionTenantOperations[operationID] {
				return nil, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
			}
			ctx = tenant.With(ctx, sc)
			c.Request = c.Request.WithContext(logx.With(ctx, slog.String("tenant_id", sc.TenantID)))
			return next(c, req)
		}
	}
}

var deletionTenantOperations = map[string]bool{
	"GetTenant":     true,
	"RestoreTenant": true,
}

var poolTenantOperations = map[string]bool{
	"GetTenant": true, "ListTargets": true, "CreateTarget": true, "GetTarget": true, "UpdateTarget": true, "DeleteTarget": true,
	"CreateRegistrationToken": true, "ListTargetNodes": true, "DeleteTargetNode": true,
	"CordonNode": true, "UncordonNode": true, "DrainNode": true,
}

var selfAudited = map[string]bool{
	"Login": true, "RefreshToken": true, "Logout": true, "ExchangeNativeAuthorization": true,
	"PreviewInvitation": true, "GetOIDCVerificationInfo": true, "CompleteOIDCLogin": true,
	"AcceptInvitation": true, "VerifyOIDCEmail": true, "Signup": true, "VerifySignup": true,
	"RenderCustomImageSpec": true, "EvaluateModelGatewayPolicies": true,
	"PreviewDeleteInstances": true, "SimulateModelGatewayRouting": true, "PreviewTenantT3Policy": true,
}

func auditWrites(rec FailureRecorder, logger *slog.Logger, ops map[string]operation) gen.StrictMiddlewareFunc {
	return func(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		op := ops[operationID]
		if !op.write || selfAudited[operationID] {
			return next
		}
		return func(c *gin.Context, req any) (any, error) {
			ctx, tracker := audit.WithTracker(c.Request.Context())
			c.Request = c.Request.WithContext(ctx)
			resp, err := next(c, req)
			ctx = c.Request.Context()
			success, failure := tracker.Recorded()
			switch {
			case err != nil && !failure && rec != nil:
				if errors.Is(err, errIdempotentReplayedFailure) {
					return resp, err
				}
				e := errs.From(err)
				if operationID == "ChangeMyPassword" && (e.Code == errs.CodeRateLimited || e.Code == errs.CodeAccountLocked) {
					return resp, err
				}
				params := map[string]any{"code": e.Code}
				userID := ""
				if id, ok := auth.FromContext(ctx); ok {
					userID = id.UserID
				}
				sc, resolved := tenant.FromContext(ctx)
				tenantID := ""
				if resolved {
					tenantID = sc.TenantID
				}
				resourceID := auditResourceID(c, op, userID, tenantID)
				if !resolved && op.tenant != tenantNone {
					params["requested_tenant"] = requestedTenant(c, op)
				}
				auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureAuditTimeout)
				entry := audit.Entry{
					Action: op.id, ResourceType: op.resourceType, ResourceID: resourceID,
					Result: audit.ResultFailure, Params: params,
				}
				rerr := rec.RecordFailure(auditCtx, entry)
				cancel()
				if rerr != nil {
					logger.ErrorContext(auditCtx, "record failure audit", "operation", op.id, "error", rerr)
				}
			case err == nil && !success:
				logger.ErrorContext(ctx, "write operation succeeded without an audit record", "operation", op.id)
			}
			return resp, err
		}
	}
}

func requestedTenant(c *gin.Context, op operation) string {
	if op.tenant == tenantFromPath {
		return c.Param("tenant")
	}
	v := c.GetHeader(TenantHeader)
	if len(v) > 64 {
		v = v[:64]
	}
	return v
}
