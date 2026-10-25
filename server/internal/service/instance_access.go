package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	// Verify 校验签名与有效期，成功时返回非 nil 的平台声明。
	Verify(token string) (*auth.Claims, error)
}

// InstanceAccessService 在 Gateway 中校验实例访问的平台层凭据（需求文档 §7.3、§3.2"成员私有"；任务 C2、C3）：
// 只有实例所有者，或持有该实例生效中受控访问授权的申请人（Break-glass，M5 B1）可以进入实例；所有者被停用、移出项目或
// 租户停用时立即拒绝，授权到期或吊销后立即拒绝。
type InstanceAccessService struct {
	store  Store
	tokens TokenVerifier
	clock  clock.Clock
	waker  Waker
}

// Waker 唤醒休眠的实例（*InstanceService 满足）。返回 INSTANCE_WAKING 或 INSTANCE_WAKE_FAILED。
type Waker interface {
	// WakeForAccess 在调用方完成访问授权后触发唤醒，以错误码告知客户端重试或失败。
	WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error
}

// NewInstanceAccessService 创建 InstanceAccessService。waker 为 nil 时不自动唤醒（休眠的实例返回 INSTANCE_WAKING）。
func NewInstanceAccessService(s Store, tokens TokenVerifier, c clock.Clock, waker Waker) *InstanceAccessService {
	return &InstanceAccessService{store: s, tokens: tokens, clock: c, waker: waker}
}

// InstanceRoute 是通过授权的实例访问：经隧道转发到 NodeID 上的 InstanceID。
type InstanceRoute struct {
	InstanceID string
	TenantID   string
	NodeID     string
	UserID     string
	// SessionID 是凭据所属的平台登录会话，用于 og_gw Cookie 绑定会话。
	SessionID string
	// Grant 表示经受控访问或只读分享进入（调用者不是所有者）。
	Grant bool
}

// AuthorizeToken 以平台 Access Token 授权对实例的访问。
func (s *InstanceAccessService) AuthorizeToken(ctx context.Context, accessToken, instanceID string) (InstanceRoute, error) {
	claims, err := s.tokens.Verify(accessToken)
	if err != nil {
		return InstanceRoute{}, errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	return s.AuthorizeSession(ctx, claims.Subject, claims.SessionID, instanceID)
}

// AuthorizeAPIToken 以个人 API Token（write 范围）授权对实例的访问。只用于 MCP 端点（M6 M，D-073）：外部 MCP 客户端
// 只能配置静态请求头，没有登录会话；其他路径仍要求登录会话的 Access Token。服务账号的 Key 不接受（服务账号没有实例）。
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

// AuthorizeSession 以平台登录会话授权对实例的访问（og_gw Cookie 中记录的会话）：会话被吊销、用户被停用时立即失效。
func (s *InstanceAccessService) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (InstanceRoute, error) {
	return s.authorizeSession(ctx, userID, sessionID, instanceID, true)
}

// ReauthorizeSession 重验已建立连接；不因状态变化触发实例唤醒。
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

// AuthorizeTicket 兑换一次性票据（og_ticket）：原子地标记为已使用；票据只对签发时的实例有效。
func (s *InstanceAccessService) AuthorizeTicket(ctx context.Context, ticket, instanceID string) (InstanceRoute, error) {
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
	return s.AuthorizeSession(ctx, t.UserID, t.SessionID, instanceID)
}

// checkSession 校验登录会话仍有效、用户未停用且已修改初始密码。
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

// route 校验 userID 能否访问实例并返回路由。不是所有者时与实例不存在一样返回 NOT_FOUND。
func (s *InstanceAccessService) route(ctx context.Context, userID, instanceID string, wake bool) (InstanceRoute, error) {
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
	breakGlass := false
	if r.OwnerID != userID {
		ok, err := s.activeBreakGlass(ctx, r.TenantID, r.ID, userID)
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
	// 访问休眠的实例时唤醒它（需求文档 §5.3.3、§7.4），只在完成上面的授权之后进行。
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
	// 没有节点的运行中实例（沙箱平台等 API 型目标）经实例主动隧道到达，Gateway 以实例 ID 作为隧道键（§8.8.3）；
	// 节点型目标上运行中的实例总有节点。隧道未连接时打开数据流失败，按实例不可用处理。
	return InstanceRoute{InstanceID: r.ID, TenantID: r.TenantID, NodeID: r.NodeID.String, UserID: userID, Grant: breakGlass}, nil
}

// activeBreakGlass 报告 userID 是否持有实例生效中、未到期的受控访问授权，且仍是该租户的有效成员。
func (s *InstanceAccessService) activeBreakGlass(ctx context.Context, tenantID, instanceID, userID string) (bool, error) {
	ok := false
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
			TenantID: tenantID, InstanceID: instanceID, RequesterID: userID, Now: ts(s.clock.Now()),
		}); err != nil {
			return err
		}
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
		if err != nil {
			return err
		}
		ok = m.Status == "active"
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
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

// TouchActivity 记录实例最近一次被访问的时间（Gateway 调用，系统组件，平台作用域）。
func (s *InstanceAccessService) TouchActivity(ctx context.Context, tenantID, instanceID string) error {
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{TenantID: tenantID, ID: instanceID, At: ts(s.clock.Now())})
	})
	if err != nil {
		return fmt.Errorf("touch instance %s: %w", instanceID, err)
	}
	return nil
}
