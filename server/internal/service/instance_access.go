package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type instanceAccessRow struct {
	ID                  string
	TenantID            string
	ProjectID           string
	OwnerID             string
	State               string
	NodeID              string
	EnvironmentIDStatus string
	TenantStatus        string
	ProjectStatus       string
	MembershipStatus    string
	OwnerInProject      bool
}

type instanceAccessKind string

const (
	instanceAccessNone       instanceAccessKind = ""
	instanceAccessOwner      instanceAccessKind = "owner"
	instanceAccessShare      instanceAccessKind = "share"
	instanceAccessBreakGlass instanceAccessKind = "break_glass"
)

type instanceAccessReason string

const (
	accessReasonAllowed         instanceAccessReason = ""
	accessReasonNotFound        instanceAccessReason = "not_found"
	accessReasonTenantSuspended instanceAccessReason = "tenant_suspended"
	accessReasonProjectArchived instanceAccessReason = "project_archived"
	accessReasonOwnerRevoked    instanceAccessReason = "owner_revoked"
)

type instanceAccessDecision struct {
	Kind   instanceAccessKind
	Reason instanceAccessReason
	Grant  *sqlc.BreakGlassGrant
}

// evaluateInstanceAccess 统一执行只读实例访问授权判定（Gateway、W1 内容核验、Gateway 票据共用）。
// 所有者与 share 均要求本人仍在项目内且租户成员有效；管理员 break_glass 允许项目外申请人。
// 删除态（delete_pending / deleting）不在此处判定，由各入口按自身契约映射。
func evaluateInstanceAccess(
	ctx context.Context,
	q *sqlc.Queries,
	r instanceAccessRow,
	userID string,
	now time.Time,
	allowBreakGlass bool,
) (instanceAccessDecision, error) {
	if r.OwnerID == userID {
		switch {
		case r.TenantStatus != "active":
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonTenantSuspended}, nil
		case r.ProjectStatus != "active":
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonProjectArchived}, nil
		case r.MembershipStatus != "active" || !r.OwnerInProject:
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonOwnerRevoked}, nil
		default:
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonAllowed}, nil
		}
	}

	g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
		TenantID: r.TenantID, InstanceID: r.ID, RequesterID: userID, Now: ts(now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}
	if err != nil {
		return instanceAccessDecision{}, err
	}
	if g.OwnerID != r.OwnerID {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}

	ok, err := validateGrantGrantee(ctx, q, r.TenantID, r.ProjectID, g, userID, allowBreakGlass)
	if err != nil {
		return instanceAccessDecision{}, err
	}
	if !ok {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}

	kind := instanceAccessShare
	if g.Kind == domain.GrantKindBreakGlass {
		kind = instanceAccessBreakGlass
	}
	switch {
	case r.TenantStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonTenantSuspended, Grant: &g}, nil
	case r.ProjectStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonProjectArchived, Grant: &g}, nil
	case kind != instanceAccessBreakGlass && (r.MembershipStatus != "active" || !r.OwnerInProject):
		return instanceAccessDecision{Kind: kind, Reason: accessReasonOwnerRevoked, Grant: &g}, nil
	default:
		return instanceAccessDecision{Kind: kind, Reason: accessReasonAllowed, Grant: &g}, nil
	}
}

func validateGrantGrantee(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, projectID string,
	g sqlc.BreakGlassGrant,
	userID string,
	allowBreakGlass bool,
) (bool, error) {
	if g.Kind == domain.GrantKindBreakGlass && !allowBreakGlass {
		return false, nil
	}
	m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		// 超级管理员可能在目标租户中无 memberships 行，但仍可持有 break_glass 授权。
		if g.Kind != domain.GrantKindBreakGlass {
			return false, nil
		}
		u, uerr := q.GetUser(ctx, userID)
		if errors.Is(uerr, pgx.ErrNoRows) {
			return false, nil
		}
		if uerr != nil {
			return false, uerr
		}
		return u.Status == "active" && u.IsSuperAdmin, nil
	}
	if err != nil {
		return false, err
	}
	if m.Status != "active" {
		return false, nil
	}
	if g.Kind == domain.GrantKindShare {
		// 共享接收人必须仍在目标项目内；被移出项目后立即失效。
		_, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: tenantID, ProjectID: projectID, UserID: userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	// break_glass 授权要求申请人当前仍持有租户管理员、超管或该项目管理员角色。
	if m.Role == authz.TenantAdmin {
		return true, nil
	}
	u, err := q.GetUser(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if err == nil && u.Status == "active" && u.IsSuperAdmin {
		return true, nil
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: tenantID, ProjectID: g.ProjectID, UserID: userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role == authz.ProjectAdmin, nil
}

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
	var (
		user     sqlc.User
		userErr  error
		routeRow sqlc.GetInstanceRouteRow
		routeErr error
	)
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		return store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				user, userErr = bq.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
					FamilyID: sessionID, UserID: userID, Now: ts(s.clock.Now()),
				})
				if errors.Is(userErr, pgx.ErrNoRows) {
					return nil
				}
				return userErr
			},
			func(bq *sqlc.Queries) error {
				routeRow, routeErr = bq.GetInstanceRoute(ctx, instanceID)
				if errors.Is(routeErr, pgx.ErrNoRows) {
					return nil
				}
				return routeErr
			},
		)
	})
	if err != nil {
		if userErr != nil && !errors.Is(userErr, pgx.ErrNoRows) {
			return InstanceRoute{}, fmt.Errorf("load session %s: %w", sessionID, userErr)
		}
		return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
	}
	if err := validateSessionUser(user, userErr, sessionID); err != nil {
		return InstanceRoute{}, err
	}
	if routeErr != nil {
		return InstanceRoute{}, notFoundOrWrap(routeErr, "instance", fmt.Sprintf("route instance %s", instanceID))
	}
	r, err := s.finishRoute(ctx, routeRow, userID, wake)
	r.SessionID = sessionID
	return r, err
}

const (
	GatewayTicketPurposeInstance = "instance"
	GatewayTicketPurposePreview  = "preview"
)

func (s *InstanceAccessService) AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (InstanceRoute, error) {
	return s.authorizeTicket(ctx, ticket, instanceID, GatewayTicketPurposeInstance, 0, wake)
}

func (s *InstanceAccessService) AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, port int, wake bool) (InstanceRoute, error) {
	if port < 1 || port > 65535 {
		return InstanceRoute{}, errs.New(errs.CodeUnauthenticated, "invalid or expired gateway ticket")
	}
	return s.authorizeTicket(ctx, ticket, instanceID, GatewayTicketPurposePreview, int32(port), wake)
}

func (s *InstanceAccessService) authorizeTicket(ctx context.Context, ticket, instanceID, purpose string, port int32, wake bool) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid or expired gateway ticket")
	if !strings.HasPrefix(ticket, GatewayTicketPrefix) || len(ticket) > 128 {
		return InstanceRoute{}, invalid
	}
	var (
		target sqlc.GetInstanceRouteRow
		t      sqlc.ConsumeGatewayTicketRow
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		target, err = q.GetInstanceRoute(ctx, instanceID)
		if err != nil {
			return err
		}
		t, err = q.ConsumeGatewayTicket(ctx, sqlc.ConsumeGatewayTicketParams{
			TenantID: target.TenantID, InstanceID: instanceID, TokenHash: auth.HashToken(ticket),
			Purpose: purpose, Port: port, Now: ts(s.clock.Now()),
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
	if err := s.checkSession(ctx, t.UserID, t.SessionID); err != nil {
		return InstanceRoute{}, err
	}
	r, err := s.finishRoute(ctx, target, t.UserID, wake)
	r.SessionID = t.SessionID
	return r, err
}

func (s *InstanceAccessService) checkSession(ctx context.Context, userID, sessionID string) error {
	user, err := s.store.Queries().GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
		FamilyID: sessionID, UserID: userID, Now: ts(s.clock.Now()),
	})
	return validateSessionUser(user, err, sessionID)
}

func validateSessionUser(user sqlc.User, err error, sessionID string) error {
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
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		r, err = q.GetInstanceRoute(ctx, instanceID)
		return err
	})
	if err != nil {
		return InstanceRoute{}, notFoundOrWrap(err, "instance", fmt.Sprintf("route instance %s", instanceID))
	}
	return s.finishRoute(ctx, r, userID, wake)
}

func (s *InstanceAccessService) finishRoute(ctx context.Context, r sqlc.GetInstanceRouteRow, userID string, wake bool) (InstanceRoute, error) {
	instanceID := r.ID
	row := instanceAccessRow{
		ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID,
		State: r.State, NodeID: r.NodeID.String,
		TenantStatus: r.TenantStatus, ProjectStatus: r.ProjectStatus,
		MembershipStatus: r.MembershipStatus, OwnerInProject: r.OwnerInProject,
	}
	var dec instanceAccessDecision
	if r.OwnerID == userID {
		var err error
		dec, err = evaluateInstanceAccess(ctx, nil, row, userID, s.clock.Now(), true)
		if err != nil {
			return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
		}
	} else {
		if err := s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			dec, err = evaluateInstanceAccess(ctx, q, row, userID, s.clock.Now(), true)
			return err
		}); err != nil {
			return InstanceRoute{}, fmt.Errorf("route instance %s: %w", instanceID, err)
		}
	}
	switch dec.Reason {
	case accessReasonNotFound:
		return InstanceRoute{}, errs.NotFound("instance")
	case accessReasonTenantSuspended:
		return InstanceRoute{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case accessReasonProjectArchived:
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "project is archived")
	case accessReasonOwnerRevoked:
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	grant := dec.Kind != instanceAccessOwner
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
	return InstanceRoute{InstanceID: r.ID, TenantID: r.TenantID, NodeID: r.NodeID.String, UserID: userID, Grant: grant}, nil
}

func (s *InstanceAccessService) activeBreakGlass(ctx context.Context, tenantID, instanceID, ownerID, userID string) (bool, string, error) {
	var (
		ok   bool
		kind string
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
			TenantID: tenantID, InstanceID: instanceID, RequesterID: userID, Now: ts(s.clock.Now()),
		})
		if err != nil {
			return err
		}
		if g.OwnerID != ownerID {
			return nil
		}
		kind = g.Kind
		ok, err = validateGrantGrantee(ctx, q, tenantID, g.ProjectID, g, userID, true)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, "", nil
	}
	return true, kind, nil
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
