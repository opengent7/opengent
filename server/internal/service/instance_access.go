package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TokenVerifier 校验平台 Access Token 的签名与有效期（*auth.TokenSigner 满足）。
type TokenVerifier interface {
	Verify(token string) (*auth.Claims, error)
}

// InstanceAccessService 在 Gateway 中校验实例访问的平台层凭据（需求文档 §7.3、§3.2"成员私有"；任务 C2、C3）：
// 只有实例所有者可以进入实例，管理员不例外（Break-glass 为 P1）；所有者被停用、移出项目或租户停用时立即拒绝。
type InstanceAccessService struct {
	store  Store
	tokens TokenVerifier
	clock  clock.Clock
}

// NewInstanceAccessService 创建 InstanceAccessService。
func NewInstanceAccessService(s Store, tokens TokenVerifier, c clock.Clock) *InstanceAccessService {
	return &InstanceAccessService{store: s, tokens: tokens, clock: c}
}

// InstanceRoute 是通过授权的实例访问：经隧道转发到 NodeID 上的 InstanceID。
type InstanceRoute struct {
	InstanceID string
	TenantID   string
	NodeID     string
	UserID     string
}

// AuthorizeToken 以平台 Access Token 授权对实例的访问。
func (s *InstanceAccessService) AuthorizeToken(ctx context.Context, accessToken, instanceID string) (InstanceRoute, error) {
	userID, err := s.userFromToken(ctx, accessToken)
	if err != nil {
		return InstanceRoute{}, err
	}
	return s.route(ctx, userID, instanceID)
}

// userFromToken 校验 Access Token 与其登录会话，返回用户 ID。
func (s *InstanceAccessService) userFromToken(ctx context.Context, accessToken string) (string, error) {
	claims, err := s.tokens.Verify(accessToken)
	if err != nil {
		return "", errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	user, err := s.store.Queries().GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
		FamilyID: claims.SessionID, UserID: claims.Subject, Now: ts(s.clock.Now()),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errInvalidSession
	}
	if err != nil {
		return "", fmt.Errorf("load session %s: %w", claims.SessionID, err)
	}
	if user.Status != "active" {
		return "", errAccountDisabled
	}
	if user.MustChangePassword {
		return "", errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
	}
	return user.ID, nil
}

// route 校验 userID 能否访问实例并返回路由。不是所有者时与实例不存在一样返回 NOT_FOUND。
func (s *InstanceAccessService) route(ctx context.Context, userID, instanceID string) (InstanceRoute, error) {
	var r sqlc.GetInstanceRouteRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		r, err = q.GetInstanceRoute(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceRoute{}, errs.NotFound("instance")
	}
	if err != nil {
		return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
	}
	if r.OwnerID != userID {
		return InstanceRoute{}, errs.NotFound("instance")
	}
	switch {
	case r.TenantStatus != "active":
		return InstanceRoute{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case r.MembershipStatus != "active" || !r.OwnerInProject:
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	if err := InstanceReachable(r.ID, domain.InstanceState(r.State)); err != nil {
		return InstanceRoute{}, err
	}
	if !r.NodeID.Valid {
		return InstanceRoute{}, errs.New(errs.CodeInstanceUnavailable, "the instance is not placed on a node").
			WithDetails(map[string]any{"instance_id": r.ID, "state": r.State})
	}
	return InstanceRoute{InstanceID: r.ID, TenantID: r.TenantID, NodeID: r.NodeID.String, UserID: userID}, nil
}

// InstanceReachable 按实例状态判断能否转发请求（需求文档 §7.4）：运行中可以；启动、唤醒中返回 INSTANCE_WAKING
// （客户端稍后重试）；已停止返回 INSTANCE_STOPPED（不自动唤醒）；其他状态返回 INSTANCE_UNAVAILABLE。
func InstanceReachable(instanceID string, state domain.InstanceState) error {
	details := map[string]any{"instance_id": instanceID, "state": string(state)}
	switch state {
	case domain.StateRunning:
		return nil
	case domain.StatePending, domain.StateProvisioning, domain.StateStarting, domain.StateWaking,
		domain.StateRestarting, domain.StateHibernated, domain.StateHibernating:
		return errs.New(errs.CodeInstanceWaking, "the instance is starting").WithDetails(details)
	case domain.StateStopped, domain.StateStopping:
		return errs.New(errs.CodeInstanceStopped, "the instance is stopped").WithDetails(details)
	}
	return errs.New(errs.CodeInstanceUnavailable, "the instance is not available").WithDetails(details)
}
