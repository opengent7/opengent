package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type TokenVerifier interface {
	Verify(token string) (*auth.Claims, error)
}

type InstanceAccessService struct {
	store  Store
	tokens TokenVerifier
	clock  clock.Clock
	waker  Waker
}

type Waker interface {
	WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error
}

func NewInstanceAccessService(s Store, tokens TokenVerifier, c clock.Clock, waker Waker) *InstanceAccessService {
	return &InstanceAccessService{store: s, tokens: tokens, clock: c, waker: waker}
}

type InstanceRoute struct {
	InstanceID string
	TenantID   string
	NodeID     string
	UserID     string
	SessionID  string
	Grant      bool
}

func (s *InstanceAccessService) AuthorizeToken(ctx context.Context, accessToken, instanceID string, wake bool) (InstanceRoute, error) {
	claims, err := s.tokens.Verify(accessToken)
	if err != nil {
		return InstanceRoute{}, errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	return s.AuthorizeSession(ctx, claims.Subject, claims.SessionID, instanceID, wake)
}

// 仅用于外部 MCP 端点，要求个人 write API Token，拒绝服务账号 Key。
func (s *InstanceAccessService) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid API token")
	if !strings.HasPrefix(token, APITokenPrefix) || len(token) > 256 {
		return InstanceRoute{}, invalid
	}
	row, err := s.store.Queries().GetActiveApiTokenUser(ctx, sqlc.GetActiveApiTokenUserParams{TokenHash: auth.HashToken(token), Now: ts(s.clock.Now())})
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceRoute{}, invalid
	}
	if err != nil {
		return InstanceRoute{}, fmt.Errorf("load API token: %w", err)
	}
	switch {
	case row.Status != "active":
		return InstanceRoute{}, errAccountDisabled
	case row.MustChangePassword:
		return InstanceRoute{}, errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
	case !slices.Contains(row.Scopes, ScopeWrite):
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
			WithDetails(map[string]any{"scope": ScopeWrite})
	}
	return s.route(ctx, row.ID, instanceID, true)
}

func (s *InstanceAccessService) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (InstanceRoute, error) {
	return s.authorizeSession(ctx, userID, sessionID, instanceID, wake)
}

func (s *InstanceAccessService) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (InstanceRoute, error) {
	return s.authorizeSession(ctx, userID, sessionID, instanceID, false)
}

func (s *InstanceAccessService) authorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (InstanceRoute, error) {
	if err := s.checkSession(ctx, userID, sessionID); err != nil {
		return InstanceRoute{}, err
	}
	r, err := s.route(ctx, userID, instanceID, wake)
	r.SessionID = sessionID
	return r, err
}

func (s *InstanceAccessService) AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid or expired gateway ticket")
	if !strings.HasPrefix(ticket, GatewayTicketPrefix) || len(ticket) > 128 {
		return InstanceRoute{}, invalid
	}
	var t sqlc.ConsumeGatewayTicketRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		target, err := q.GetInstanceRoute(ctx, instanceID)
		if err != nil {
			return err
		}
		t, err = q.ConsumeGatewayTicket(ctx, sqlc.ConsumeGatewayTicketParams{
			TenantID: target.TenantID, InstanceID: instanceID, TokenHash: auth.HashToken(ticket), Now: ts(s.clock.Now()),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceRoute{}, invalid
	}
	if err != nil {
		return InstanceRoute{}, fmt.Errorf("consume gateway ticket: %w", err)
	}
	if t.InstanceID != instanceID {
		return InstanceRoute{}, invalid
	}
	return s.AuthorizeSession(ctx, t.UserID, t.SessionID, instanceID, wake)
}

func (s *InstanceAccessService) checkSession(ctx context.Context, userID, sessionID string) error {
	user, err := s.store.Queries().GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
		FamilyID: sessionID, UserID: userID, Now: ts(s.clock.Now()),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidSession
	}
	if err != nil {
		return fmt.Errorf("load session %s: %w", sessionID, err)
	}
	if user.Status != "active" {
		return errAccountDisabled
	}
	if user.MustChangePassword {
		return errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
	}
	return nil
}

// 非所有者且无授权时返回 NOT_FOUND，防泄露实例存在性。
func (s *InstanceAccessService) route(ctx context.Context, userID, instanceID string, wake bool) (InstanceRoute, error) {
	var r sqlc.GetInstanceRouteRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		r, err = q.GetInstanceRoute(ctx, instanceID)
		return err
	})
	if err != nil {
		return InstanceRoute{}, notFoundOrWrap(err, "instance", fmt.Sprintf("route instance %s", instanceID))
	}
	breakGlass := false
	if r.OwnerID != userID {
		ok, err := s.activeBreakGlass(ctx, r.TenantID, r.ID, r.OwnerID, userID)
		if err != nil {
			return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
		}
		if !ok {
			return InstanceRoute{}, errs.NotFound("instance")
		}
		breakGlass = true
	}
	switch {
	case r.TenantStatus != "active":
		return InstanceRoute{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case r.ProjectStatus != "active":
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "project is archived")
	case !breakGlass && (r.MembershipStatus != "active" || !r.OwnerInProject):
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	// 仅在完成上述授权后才触发休眠实例自动唤醒。
	if wake && r.State == string(domain.StateHibernated) && s.waker != nil {
		return InstanceRoute{}, s.waker.WakeForAccess(ctx, r.TenantID, r.ID, userID)
	}
	if r.State == string(domain.StateFailed) {
		var failure error
		if err := s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: r.TenantID, ID: r.ID})
			if err != nil {
				return err
			}
			failure = wakeFailure(ctx, q, inst)
			return nil
		}); err != nil {
			return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
		}
		if failure != nil {
			return InstanceRoute{}, failure
		}
	}
	if err := InstanceReachable(r.ID, domain.InstanceState(r.State)); err != nil {
		return InstanceRoute{}, err
	}
	// 无节点的运行中实例（沙箱等 API 型目标）经实例主动隧道到达，Gateway 以实例 ID 为隧道键。
	return InstanceRoute{InstanceID: r.ID, TenantID: r.TenantID, NodeID: r.NodeID.String, UserID: userID, Grant: breakGlass}, nil
}

func (s *InstanceAccessService) activeBreakGlass(ctx context.Context, tenantID, instanceID, ownerID, userID string) (bool, error) {
	ok := false
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
			TenantID: tenantID, InstanceID: instanceID, RequesterID: userID, Now: ts(s.clock.Now()),
		})
		if err != nil {
			return err
		}
		if g.OwnerID != ownerID {
			return nil
		}
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			// 超级管理员可能在目标租户中无 memberships 行，但仍可持有 break_glass 授权。
			if g.Kind != domain.GrantKindBreakGlass {
				return nil
			}
			u, uerr := q.GetUser(ctx, userID)
			if errors.Is(uerr, pgx.ErrNoRows) {
				return nil
			}
			if uerr != nil {
				return uerr
			}
			ok = u.Status == "active" && u.IsSuperAdmin
			return nil
		}
		if err != nil {
			return err
		}
		if m.Status != "active" {
			return nil
		}
		if g.Kind == domain.GrantKindShare {
			ok = true
			return nil
		}
		// break_glass 授权要求申请人当前仍持有租户管理员、超管或该项目管理员角色。
		if m.Role == authz.TenantAdmin {
			ok = true
			return nil
		}
		u, err := q.GetUser(ctx, userID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && u.Status == "active" && u.IsSuperAdmin {
			ok = true
			return nil
		}
		role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: tenantID, ProjectID: g.ProjectID, UserID: userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ok = role == authz.ProjectAdmin
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

func InstanceReachable(instanceID string, state domain.InstanceState) error {
	details := map[string]any{"instance_id": instanceID, "state": string(state)}
	switch state {
	case domain.StateRunning:
		return nil
	case domain.StatePending, domain.StateProvisioning, domain.StateStarting, domain.StateWaking,
		domain.StateRestarting:
		return errs.New(errs.CodeInstanceWaking, "the instance is starting").WithDetails(details)
	case domain.StateStopped, domain.StateStopping:
		return errs.New(errs.CodeInstanceStopped, "the instance is stopped").WithDetails(details)
	case domain.StateHibernated, domain.StateHibernating:
		return errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").WithDetails(details)
	}
	return errs.New(errs.CodeInstanceUnavailable, "the instance is not available").WithDetails(details)
}

func (s *InstanceAccessService) TouchActivity(ctx context.Context, tenantID, instanceID string) error {
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{TenantID: tenantID, ID: instanceID, At: ts(s.clock.Now())})
	})
	if err != nil {
		return fmt.Errorf("touch instance %s: %w", instanceID, err)
	}
	return nil
}
