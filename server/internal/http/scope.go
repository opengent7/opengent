package http

import (
	"context"
	"errors"
	"log/slog"
	"strings"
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

func resolveTenant(resolver TenantResolver, ops map[string]operation) gen.StrictMiddlewareFunc {
	return func(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		src := ops[operationID].tenant
		if src == tenantNone {
			return next
		}
		return func(c *gin.Context, req any) (any, error) {
			ref := c.GetHeader(TenantHeader)
			if src == tenantFromPath {
				ref = c.Param("tenant")
			}
			id, ok := auth.FromContext(c.Request.Context())
			if !ok || resolver == nil {
				return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
			}
			if ref == "" {
				return nil, errs.New(errs.CodeInvalidArgument, TenantHeader+" header is required")
			}
			sc, err := resolver.Resolve(c.Request.Context(), id, ref)
			if err != nil {
				return nil, err
			}
			if sc.TenantID == ids.PoolTenant && !poolTenantOperations[operationID] {
				return nil, errs.NotFound("tenant")
			}
			if sc.Status == domain.TenantDeleting && !sc.SuperAdmin && sc.Role == authz.TenantAdmin && !deletionTenantOperations[operationID] {
				return nil, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
			}
			ctx := tenant.With(c.Request.Context(), sc)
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

// 由业务层自行审计或只读/匿名限流（防刷写审计表）的公开接口，HTTP 层不补记失败审计。
var selfAudited = map[string]bool{
	"Login": true, "RefreshToken": true, "Logout": true, "ExchangeNativeAuthorization": true,
	"PreviewInvitation": true, "GetOIDCVerificationInfo": true, "CompleteOIDCLogin": true,
	"AcceptInvitation": true, "VerifyOIDCEmail": true, "Signup": true, "VerifySignup": true,
	"RenderCustomImageSpec": true, "EvaluateModelGatewayPolicies": true,
	"PreviewDeleteInstances": true, "SimulateModelGatewayRouting": true,
}

// 须位于认证之后防匿名刷写审计表；失败补记审计，成功漏记则报错。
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
			// 内层中间件替换过 c.Request，此时的 context 带有租户作用域。
			ctx = c.Request.Context()
			success, failure := tracker.Recorded()
			switch {
			case err != nil && !failure && rec != nil:
				if errors.Is(err, errIdempotentReplayedFailure) {
					return resp, err
				}
				e := errs.From(err)
				// 锁定/限流期间不补记审计，防被盗令牌高频刷写审计表。
				if operationID == "ChangeMyPassword" && (e.Code == errs.CodeRateLimited || e.Code == errs.CodeAccountLocked) {
					return resp, err
				}
				params := map[string]any{"code": e.Code}
				resourceID := c.Param(op.resourceParam)
				if resourceID == "" && op.resourceType == "user" && strings.HasPrefix(c.FullPath(), BaseURL+"/me") {
					if id, ok := auth.FromContext(ctx); ok {
						resourceID = id.UserID
					}
				}
				sc, resolved := tenant.FromContext(ctx)
				if resolved && op.resourceParam == "tenant" {
					resourceID = sc.TenantID
				}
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
