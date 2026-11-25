package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Notifier 发送邀请与加入通知（*notify.Notifier 满足该接口）。
type Notifier interface {
	// SendInvitation 发送包含一次性邀请令牌的邮件；调用方不会把令牌写入队列。
	SendInvitation(ctx context.Context, inv notify.Invitation) error
	// SendJoined 通知已注册用户被加入租户；失败不回滚已提交的成员关系。
	SendJoined(ctx context.Context, j notify.Joined) error
	// JoinedText 按接收者语言渲染站内通知，供成员关系事务同时保存。
	JoinedText(j notify.Joined) (title, body string, err error)
}

// MemberService 管理租户成员与邀请（需求文档 §6.8.3）。
type MemberService struct {
	store    Store
	audit    *audit.Recorder
	hasher   PasswordHasher
	clock    clock.Clock
	notifier Notifier
	stops    InstanceStopper
	limiter  SignupLimiter
	logger   *slog.Logger
}

// NewMemberService 创建 MemberService。limiter 按来源 IP 限制公开的接受邀请请求。
func NewMemberService(s Store, rec *audit.Recorder, h PasswordHasher, c clock.Clock, n Notifier, stops InstanceStopper,
	limiter SignupLimiter, logger *slog.Logger,
) *MemberService {
	return &MemberService{store: s, audit: rec, hasher: h, clock: c, notifier: n, stops: stops, limiter: limiter, logger: logger}
}

// TenantMember 是租户成员。
type TenantMember struct {
	UserID      string
	Email       string
	Name        string
	Role        string
	Status      string
	JoinedAt    time.Time
	LastLoginAt *time.Time
}

// MemberPage 是一页租户成员。
type MemberPage struct {
	Items         []TenantMember
	NextPageToken string
}

// List 返回当前租户的成员目录；query 非空时按邮箱或姓名搜索，userIDs 非空时只返回这些成员。
func (s *MemberService) List(ctx context.Context, query string, userIDs []string, pageSize int, pageToken string) (*MemberPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.MemberList); err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	afterAt, afterID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &MemberPage{}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		rows, err := q.ListMembersPage(ctx, sqlc.ListMembersPageParams{
			TenantID: sc.TenantID, Q: optText(likeEscape(query)), UserIds: userIDs, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: int32(size + 1), //nolint:gosec // size <= MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			page.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.UserID,
			})
		}
		page.Items = make([]TenantMember, 0, len(rows))
		for _, r := range rows {
			page.Items = append(page.Items, TenantMember{
				UserID: r.UserID, Email: r.Email, Name: r.Name, Role: r.Role, Status: r.Status, JoinedAt: r.CreatedAt.Time, LastLoginAt: timePtr(r.LastLoginAt),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list members of %s: %w", sc.TenantID, err)
	}
	return page, nil
}

// InviteInput 是邀请参数。
type InviteInput struct {
	Email      string
	Role       string
	ProjectIDs []string
}

// InviteResult 是邀请结果：邮箱已注册时 Joined 为 true；否则返回邀请记录，令牌仅供服务内部发邮件。
// EmailSent 表示通知邮件是否已发出（未配置 SMTP 或发送失败时为 false，管理员可重新邀请）。
type InviteResult struct {
	Joined     bool
	UserID     string
	Invitation *InvitationView
	token      string
	EmailSent  bool
}

// inviteContext 是发送通知所需的信息，在事务中读取、提交后使用。
type inviteContext struct {
	tenant      sqlc.Tenant
	inviterName string
	// recipientLocale 是已注册用户自己的语言设置。
	recipientLocale string
}

// Invite 邀请成员（租户管理员）。按已确认的口径（需求文档 §6.8.3）：邮箱已注册时直接加入租户与指定项目；
// 未注册时创建 7 天有效、只能使用一次的邀请，并吊销同一邮箱此前的待接受邀请。
func (s *MemberService) Invite(ctx context.Context, in InviteInput) (*InviteResult, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.MemberManage); err != nil {
		return nil, err
	}
	email := domain.NormalizeEmail(in.Email)
	if !validEmail(email) {
		return nil, invalidArgument("email", errors.New("invalid email address"))
	}
	if err := domain.ValidateTenantRole(in.Role); err != nil {
		return nil, invalidArgument("role", err)
	}
	if err := domain.ValidateInvitationProjects(in.ProjectIDs); err != nil {
		return nil, invalidArgument("project_ids", err)
	}
	projectIDs := dedupe(in.ProjectIDs)
	now := s.clock.Now()
	res := &InviteResult{}
	var ic inviteContext
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var err error
		if ic.tenant, err = q.GetTenant(ctx, sc.TenantID); err != nil {
			return err
		}
		inviter, err := q.GetUser(ctx, p.UserID)
		if err != nil {
			return fmt.Errorf("load inviting user: %w", err)
		}
		ic.inviterName = inviter.Name
		if len(projectIDs) > 0 {
			n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: sc.TenantID, Ids: projectIDs})
			if err != nil {
				return err
			}
			if n != int64(len(projectIDs)) {
				return errs.NotFound("project")
			}
		}
		user, err := q.GetUserByEmail(ctx, email)
		switch {
		case err == nil:
			// Service accounts belong to their creating tenant and are managed
			// through the service-account API, never through member invitations.
			if user.Kind != "human" {
				return errs.NotFound("user")
			}
			ic.recipientLocale = user.Locale.String
			if err := s.joinExisting(ctx, q, sc.TenantID, user.ID, in.Role, projectIDs, res); err != nil {
				return err
			}
			return s.notifyJoinedInApp(ctx, q, ic, user, in.Role)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		token, hash, err := auth.NewOpaqueToken(auth.InvitationTokenPrefix)
		if err != nil {
			return err
		}
		if err := q.RevokePendingInvitationsForEmail(ctx, sqlc.RevokePendingInvitationsForEmailParams{
			TenantID: sc.TenantID, Email: email, Now: ts(now),
		}); err != nil {
			return err
		}
		inv, err := q.CreateInvitation(ctx, sqlc.CreateInvitationParams{
			ID: ids.New(ids.Invitation), TenantID: sc.TenantID, Email: email, Role: in.Role, ProjectIds: projectIDs,
			TokenHash: hash, InvitedBy: text(p.UserID), ExpiresAt: ts(now.Add(domain.InvitationTTL)),
		})
		if err != nil {
			return err
		}
		v := newInvitationView(inv)
		res.Invitation, res.token = &v, token
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "inviteTenantMember", ResourceType: "invitation", ResourceID: inv.ID,
			Params: map[string]any{"email": email, "role": in.Role, "project_ids": projectIDs, "result": "invited"},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("invite %s to %s: %w", email, sc.TenantID, err)
	}
	// 邮件在事务提交后同步发送：邀请令牌只在内存中出现，不写入任何队列表。发送失败不回滚邀请。
	var mailErr error
	if res.Joined {
		mailErr = s.notifier.SendJoined(ctx, notify.Joined{
			To: email, Locale: i18n.Resolve(ic.recipientLocale, ic.tenant.DefaultLocale),
			TenantName: ic.tenant.Name, InviterName: ic.inviterName, Role: in.Role,
		})
	} else {
		mailErr = s.notifier.SendInvitation(ctx, notify.Invitation{
			To: email, Locale: i18n.Resolve(ic.tenant.DefaultLocale), TenantName: ic.tenant.Name,
			InviterName: ic.inviterName, Role: in.Role, Token: res.token,
			ExpiresAt: res.Invitation.ExpiresAt, Timezone: ic.tenant.DefaultTimezone,
		})
	}
	res.EmailSent = mailErr == nil
	if mailErr != nil && !errors.Is(mailErr, notify.ErrMailDisabled) {
		s.logger.WarnContext(ctx, "member notification mail not sent", "tenant_id", sc.TenantID, "error", mailErr)
	}
	return res, nil
}

// notifyJoinedInApp 在同一事务中为被加入的用户写一条站内通知（按其语言渲染）。
func (s *MemberService) notifyJoinedInApp(ctx context.Context, q *sqlc.Queries, ic inviteContext, user sqlc.User, role string) error {
	title, body, err := s.notifier.JoinedText(notify.Joined{
		Locale: i18n.Resolve(user.Locale.String, ic.tenant.DefaultLocale), TenantName: ic.tenant.Name,
		InviterName: ic.inviterName, Role: role,
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{"tenant_id": ic.tenant.ID, "tenant_slug": ic.tenant.Slug})
	if err != nil {
		return err
	}
	return q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: user.ID, TenantID: text(ic.tenant.ID), Type: "member.joined",
		Title: title, Body: body, Data: data, CreatedAt: ts(s.clock.Now()),
	})
}

// joinExisting 让已注册用户直接成为租户成员并加入指定项目。
func (s *MemberService) joinExisting(ctx context.Context, q *sqlc.Queries, tenantID, userID, role string,
	projectIDs []string, res *InviteResult,
) error {
	if _, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: tenantID, UserID: userID}); err == nil {
		// 已停用的成员也算已存在：恢复请用 PATCH /members/{user}。
		return errs.New(errs.CodeConflict, "user is already a member of the tenant")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := addMemberships(ctx, q, tenantID, userID, role, projectIDs, currentUserID(ctx)); err != nil {
		return err
	}
	res.Joined, res.UserID = true, userID
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "inviteTenantMember", ResourceType: "user", ResourceID: userID,
		Params: map[string]any{"role": role, "project_ids": projectIDs, "result": "joined"},
	})
}

// addMemberships 写入租户成员关系与项目成员关系（项目成员角色）。
func addMemberships(ctx context.Context, q *sqlc.Queries, tenantID, userID, role string, projectIDs []string, addedBy string) error {
	if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: role}); err != nil {
		return err
	}
	for _, pid := range projectIDs {
		if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: pid, TenantID: tenantID, UserID: userID, Role: authz.ProjectMember,
			AddedBy: pgtype.Text{String: addedBy, Valid: addedBy != ""},
		}); err != nil {
			return err
		}
	}
	return nil
}

// MemberUpdate 是成员的可修改字段；nil 表示不修改。
type MemberUpdate struct {
	Role   *string
	Status *string
}

// Update 修改成员角色或状态（租户管理员），保证租户至少保留一个有效的租户管理员。
func (s *MemberService) Update(ctx context.Context, userID string, in MemberUpdate) (*TenantMember, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.MemberManage); err != nil {
		return nil, err
	}
	if in.Role != nil {
		if err := domain.ValidateTenantRole(*in.Role); err != nil {
			return nil, invalidArgument("role", err)
		}
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
		return nil, invalidArgument("status", errors.New("status must be active or disabled"))
	}
	var out *TenantMember
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		// 先取租户级锁，再读取成员与管理员数量，避免并发降级把租户变成没有管理员。
		if err := q.LockTenantAdmins(ctx, sc.TenantID); err != nil {
			return err
		}
		m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: sc.TenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("member")
		}
		if err != nil {
			return err
		}
		role, status := m.Role, m.Status
		if in.Role != nil {
			role = *in.Role
		}
		if in.Status != nil {
			status = *in.Status
		}
		admins, err := q.CountActiveTenantAdmins(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		if err := domain.CheckTenantAdminChange(admins, m.Role, m.Status, role, status); err != nil {
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err)
		}
		if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{
			TenantID: sc.TenantID, UserID: userID, Role: role, Status: status,
		}); err != nil {
			return err
		}
		out = &TenantMember{UserID: userID, Email: m.Email, Name: m.Name, Role: role, Status: status, JoinedAt: m.CreatedAt.Time}
		// 停用成员时其实例转 Stopped，由管理员决定后续处理（需求文档 §5.3.5）。
		stopped, keys := 0, 0
		if status == "disabled" && m.Status != "disabled" {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: sc.TenantID, OwnerID: userID},
				lifecycle.Actor{UserID: p.UserID}); err != nil {
				return err
			}
			// 停用的成员在本租户的模型网关虚拟 Key 全部吊销（重新启用不恢复）。
			if keys, err = RevokeModelVirtualKeysFor(ctx, q, sc.TenantID, "", userID, domain.VirtualKeyRevokedMemberDisabled, p.UserID); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: actionForMemberUpdate(ctx), ResourceType: "user", ResourceID: userID,
			Params: map[string]any{
				"from_role": m.Role, "to_role": role, "from_status": m.Status, "to_status": status, "instances_stopping": stopped,
				"model_keys_revoked": keys,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("update member %s: %w", userID, err)
	}
	return out, nil
}

type memberActionKey struct{}

// WithDisableAction 标记本次 Update 来自 disableTenantMember，使审计动作名与接口一致。
func WithDisableAction(ctx context.Context) context.Context {
	return context.WithValue(ctx, memberActionKey{}, "disableTenantMember")
}

func actionForMemberUpdate(ctx context.Context) string {
	if a, ok := ctx.Value(memberActionKey{}).(string); ok {
		return a
	}
	return "updateTenantMember"
}

// ListInvitations 返回当前租户待接受的邀请（租户管理员）。
func (s *MemberService) ListInvitations(ctx context.Context) ([]InvitationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.MemberManage); err != nil {
		return nil, err
	}
	var out []InvitationView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		rows, err := q.ListPendingInvitations(ctx, sqlc.ListPendingInvitationsParams{TenantID: sc.TenantID, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		out = make([]InvitationView, 0, len(rows))
		for _, r := range rows {
			out = append(out, newInvitationView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list invitations of %s: %w", sc.TenantID, err)
	}
	return out, nil
}

// RevokeInvitation 吊销待接受的邀请（租户管理员）。
func (s *MemberService) RevokeInvitation(ctx context.Context, invitationID string) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.MemberManage); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		n, err := q.RevokeInvitation(ctx, sqlc.RevokeInvitationParams{TenantID: sc.TenantID, ID: invitationID, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("invitation")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "revokeInvitation", ResourceType: "invitation", ResourceID: invitationID})
	})
}

// InvitationPreview 是接受邀请前展示的信息。
type InvitationPreview struct {
	TenantName string
	TenantSlug string
	Email      string
	Role       string
	ExpiresAt  time.Time
}

// Preview 凭令牌查看邀请（公开）。
func (s *MemberService) Preview(ctx context.Context, token string) (*InvitationPreview, error) {
	var out *InvitationPreview
	err := s.withInvitation(ctx, token, func(_ *sqlc.Queries, inv sqlc.GetInvitationByTokenHashRow) error {
		out = &InvitationPreview{
			TenantName: inv.TenantName, TenantSlug: inv.TenantSlug, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt.Time,
		}
		return nil
	})
	return out, err
}

// AcceptInput 是接受邀请的参数。
type AcceptInput struct {
	Token    string
	Name     string
	Password string
}

// AcceptResult 是接受邀请的结果。
type AcceptResult struct {
	UserID         string
	TenantID       string
	TenantSlug     string
	AccountCreated bool
}

// Accept 接受邀请（公开）：为邀请邮箱创建本地账号并加入租户与指定项目。
// 邀请之后该邮箱已注册时直接加入，不修改其密码（持有邀请令牌即证明能收到该邮箱的邮件）。
// 接口公开且 Argon2id 代价高：先按 IP 限流，并且只在令牌有效、确实要创建账号时才计算密码哈希。
func (s *MemberService) Accept(ctx context.Context, in AcceptInput) (*AcceptResult, error) {
	if ok, retry := s.limiter.Allow("accept-invitation:" + clientinfo.From(ctx).IP); !ok {
		return nil, errs.New(errs.CodeRateLimited, "too many invitation requests").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	if err := domain.ValidateNewPassword(in.Password, ""); err != nil {
		return nil, weakPassword(err)
	}
	var res *AcceptResult
	err = s.withInvitation(ctx, in.Token, func(q *sqlc.Queries, inv sqlc.GetInvitationByTokenHashRow) error {
		res = &AcceptResult{TenantID: inv.TenantID, TenantSlug: inv.TenantSlug}
		user, err := q.GetUserByEmail(ctx, inv.Email)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			hash, err := s.hasher.Hash(in.Password)
			if err != nil {
				return err
			}
			user, err = q.CreateUser(ctx, sqlc.CreateUserParams{
				ID: ids.New(ids.User), Email: inv.Email, Name: name, PasswordHash: pgtype.Text{String: hash, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("create user: %w", err)
			}
			res.AccountCreated = true
		case err != nil:
			return err
		}
		// Also protect invitations issued before this address belonged to a
		// service account, or persisted by an older server.
		if user.Kind != "human" {
			return errs.New(errs.CodeInvitationInvalid, "invitation is invalid")
		}
		res.UserID = user.ID
		if _, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: inv.TenantID, UserID: user.ID}); err == nil {
			return errs.New(errs.CodeConflict, "user is already a member of the tenant")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := addMemberships(ctx, q, inv.TenantID, user.ID, inv.Role, inv.ProjectIds, inv.InvitedBy.String); err != nil {
			return err
		}
		if err := q.MarkInvitationAccepted(ctx, sqlc.MarkInvitationAcceptedParams{TenantID: inv.TenantID, ID: inv.ID, AcceptedAt: ts(s.clock.Now())}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inv.TenantID, ActorType: audit.ActorUser, ActorID: user.ID,
			Action: "acceptInvitation", ResourceType: "invitation", ResourceID: inv.ID,
			Params: map[string]any{"account_created": res.AccountCreated},
		})
	})
	return res, err
}

// withInvitation 在平台作用域（接受邀请时尚不知道租户）中加载并锁定可用的邀请后执行 fn。
func (s *MemberService) withInvitation(ctx context.Context, token string,
	fn func(q *sqlc.Queries, inv sqlc.GetInvitationByTokenHashRow) error,
) error {
	invalid := func(reason string) error {
		return errs.New(errs.CodeInvitationInvalid, "invitation is invalid").WithDetails(map[string]any{"reason": reason})
	}
	if !strings.HasPrefix(token, auth.InvitationTokenPrefix) || len(token) > 256 {
		return invalid("not_found")
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		inv, err := q.GetInvitationByTokenHash(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("not_found")
		}
		if err != nil {
			return err
		}
		switch err := domain.CheckInvitationUsable(inv.ExpiresAt.Time, inv.AcceptedAt.Valid, inv.RevokedAt.Valid, s.clock.Now()); {
		case errors.Is(err, domain.ErrInvitationExpired):
			return invalid("expired")
		case err != nil:
			return invalid("used")
		}
		if inv.TenantStatus != domain.TenantActive {
			return invalid("tenant_unavailable")
		}
		return fn(q, inv)
	})
	if err != nil {
		return fmt.Errorf("invitation: %w", err)
	}
	return nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
