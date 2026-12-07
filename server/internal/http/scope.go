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

// TenantResolver 按 ID 或 slug 解析租户并校验调用者的成员关系。
type TenantResolver interface {
	// Resolve 在解析租户引用的同时验证调用者是否可访问该租户。
	Resolve(ctx context.Context, id auth.Identity, ref string) (tenant.Scope, error)
}

// FailureRecorder 在独立事务中写入失败审计（业务事务已回滚）。
type FailureRecorder interface {
	// RecordFailure 在业务事务结束后保存失败事件。
	RecordFailure(ctx context.Context, e audit.Entry) error
}

// resolveTenant 对声明了 X-OpenGent-Tenant 头或 {tenant} 路径参数的接口解析当前租户，写入 request context。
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
				// 平台资源池的系统租户只用于接入与维护资源池机器，没有成员、项目与实例（M6 R）。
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

// deletionTenantOperations 是删除宽限期内租户管理员仍可使用的最小接口集合：查看状态并撤销删除。
var deletionTenantOperations = map[string]bool{
	"GetTenant":     true,
	"RestoreTenant": true,
}

// poolTenantOperations 是平台资源池系统租户中允许的接口：机器与节点的接入和维护（M6 R）。
var poolTenantOperations = map[string]bool{
	"GetTenant": true, "ListTargets": true, "CreateTarget": true, "GetTarget": true, "UpdateTarget": true, "DeleteTarget": true,
	"CreateRegistrationToken": true, "ListTargetNodes": true, "DeleteTargetNode": true,
	"CordonNode": true, "UncordonNode": true, "DrainNode": true,
}

// selfAudited 是由业务服务负责审计、不由 HTTP 层补记的公开接口。
// RefreshToken 只审计实际提交了令牌的尝试；缺失、空值和绑定失败不形成可归属的安全事件。
// 邀请预览是只读的 POST；接受邀请自行记录成功，令牌无效的匿名失败不入审计，避免刷写。
// 自助注册的申请是匿名请求（按 IP 限流），只在验证邮箱后由服务记录 verifySignup / signupTenant。
// 自定义镜像规范预览与模型网关策略干跑模拟都是只读的 POST（不保存、不读取敏感数据），不审计。
var selfAudited = map[string]bool{
	"Login": true, "RefreshToken": true, "Logout": true, "ExchangeNativeAuthorization": true,
	"PreviewInvitation": true, "GetOIDCVerificationInfo": true,
	"AcceptInvitation": true, "VerifyOIDCEmail": true, "Signup": true, "VerifySignup": true,
	"RenderCustomImageSpec": true, "EvaluateModelGatewayPolicies": true,
}

// auditWrites 保证每个写操作都有审计（AGENTS.md §3.6）：失败时在这里补记失败记录；
// 成功时应已由 service 在业务事务内记录，否则记一条错误日志（集成测试会检查）。
// 位于认证之后：未认证的请求不审计，避免匿名请求刷写审计表。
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
				// 修改密码在账号锁定与限流期间直接拒绝，不因持有被盗令牌的高频请求持续刷写审计表。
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
					resourceID = sc.TenantID // 路径中可能是 slug，统一记录租户 ID
				}
				if !resolved && op.tenant != tenantNone {
					// 租户未能解析（不存在或无权访问），租户 ID 无法作为外键写入，只记录请求值。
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
