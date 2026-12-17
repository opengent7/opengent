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
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type Notifier interface {
	// SendInvitation 发送包含一次性邀请令牌的邮件；调用方不会把令牌写入队列。
	SendInvitation(ctx context.Context, inv notify.Invitation) error
	SendJoined(ctx context.Context, j notify.Joined) error
	JoinedText(j notify.Joined) (title, body string, err error)
}

type MemberService struct {
	store       Store
	audit       *audit.Recorder
	hasher      PasswordHasher
	clock       clock.Clock
	notifier    Notifier
	stops       InstanceStopper
	limiter     SignupLimiter
	failLimiter FailureLimiter
	logger      *slog.Logger
}

func NewMemberService(s Store, rec *audit.Recorder, h PasswordHasher, c clock.Clock, n Notifier, stops InstanceStopper,
	limiter SignupLimiter, logger *slog.Logger,
) *MemberService {
	return &MemberService{store: s, audit: rec, hasher: h, clock: c, notifier: n, stops: stops, limiter: limiter, logger: logger}
}

// SetFailureLimiter 注入邀请令牌探测失败计数限流器。
func (s *MemberService) SetFailureLimiter(l FailureLimiter) {
	if l != nil {
		s.failLimiter = l
	}
}

type TenantMember struct {
	UserID      string
	Email       string
	Name        string
	Role        string
	Status      string
	JoinedAt    time.Time
	LastLoginAt *time.Time
}

type MemberPage = Page[TenantMember]

func (s *MemberService) List(ctx context.Context, query string, userIDs []string, pageSize int, pageToken string) (*MemberPage, error) {
	sc, _, err := tenantAuth(ctx, authz.MemberList)
	if err != nil {
		return nil, err
	}
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var page MemberPage
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := q.ListMembersPage(ctx, sqlc.ListMembersPageParams{
			TenantID: sc.TenantID, Q: optText(likeEscape(query)), UserIds: userIDs, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page = buildPage(rows, size,
			func(r sqlc.ListMembersPageRow) (time.Time, string) { return r.CreatedAt.Time, r.UserID },
			func(r sqlc.ListMembersPageRow) TenantMember {
				return TenantMember{UserID: r.UserID, Email: r.Email, Name: r.Name, Role: r.Role, Status: r.Status, JoinedAt: r.CreatedAt.Time, LastLoginAt: timePtr(r.LastLoginAt)}
			},
		)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list members of %s: %w", sc.TenantID, err)
	}
	return &page, nil
}

type InviteInput struct {
	Email      string
	Role       string
	ProjectIDs []string
}

type InviteResult struct {
	Joined     bool
	UserID     string
	Invitation *InvitationView
	token      string
	EmailSent  bool
}

type inviteContext struct {
	tenant          sqlc.Tenant
	inviterName     string
	recipientLocale string
}

func (s *MemberService) Invite(ctx context.Context, in InviteInput) (*InviteResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.MemberManage)
	if err != nil {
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
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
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
			// Service accounts are bound to their creating tenant and cannot join via member invitations.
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
	// 邀请令牌仅存内存不入队列表，故提交后同步发信（失败不回滚）。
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

func (s *MemberService) joinExisting(ctx context.Context, q *sqlc.Queries, tenantID, userID, role string,
	projectIDs []string, res *InviteResult,
) error {
	if _, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: tenantID, UserID: userID}); err == nil {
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

type MemberUpdate struct {
	Role   *string
	Status *string
}

func (s *MemberService) Update(ctx context.Context, userID string, in MemberUpdate) (*TenantMember, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.MemberManage)
	if err != nil {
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
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		// 先取租户级锁，再读取成员与管理员数量，避免并发降级把租户变成没有管理员。
		if err := q.LockTenantAdmins(ctx, sc.TenantID); err != nil {
			return err
		}
		m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: sc.TenantID, UserID: userID})
		if err != nil {
			return notFoundOr(err, "member")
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
		out = &TenantMember{UserID: userID, Email: m.Email, Name: m.Name, Role: role, Status: status, LastLoginAt: timePtr(m.LastLoginAt), JoinedAt: m.CreatedAt.Time}
		stopped, keys := 0, 0
		if status == "disabled" && m.Status != "disabled" {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: sc.TenantID, OwnerID: userID},
				lifecycle.Actor{UserID: p.UserID}); err != nil {
				return err
			}
			if keys, err = RevokeModelVirtualKeysFor(ctx, q, sc.TenantID, "", userID, domain.VirtualKeyRevokedMemberDisabled, p.UserID); err != nil {
				return err
			}
			if _, err = revokeBreakGlassGrantsFor(ctx, q, sc.TenantID, "", userID, "", nil, true, s.clock.Now(), p.UserID); err != nil {
				return err
			}
		} else if m.Role == authz.TenantAdmin && role != authz.TenantAdmin {
			projRows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: userID})
			if err != nil {
				return err
			}
			keepAdmins := map[string]bool{}
			for _, pr := range projRows {
				if pr.Role == authz.ProjectAdmin {
					keepAdmins[pr.ProjectID] = true
				}
			}
			if _, err = revokeBreakGlassGrantsFor(ctx, q, sc.TenantID, "", userID, domain.GrantKindBreakGlass, keepAdmins, false, s.clock.Now(), p.UserID); err != nil {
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

func WithDisableAction(ctx context.Context) context.Context {
	return context.WithValue(ctx, memberActionKey{}, "disableTenantMember")
}

func actionForMemberUpdate(ctx context.Context) string {
	if a, ok := ctx.Value(memberActionKey{}).(string); ok {
		return a
	}
	return "updateTenantMember"
}

func (s *MemberService) ListInvitations(ctx context.Context) ([]InvitationView, error) {
	sc, _, err := tenantAuth(ctx, authz.MemberManage)
	if err != nil {
		return nil, err
	}
	var out []InvitationView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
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

func (s *MemberService) RevokeInvitation(ctx context.Context, invitationID string) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	sc, _, err := tenantAuth(ctx, authz.MemberManage)
	if err != nil {
		return err
	}
	return s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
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

type InvitationPreview struct {
	TenantName string
	TenantSlug string
	Email      string
	Role       string
	ExpiresAt  time.Time
}

func (s *MemberService) Preview(ctx context.Context, token string) (*InvitationPreview, error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("preview-invitation:ip:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
	fl := s.tokenFailureLimiter()
	tokKey := ""
	if token != "" && fl != nil {
		tokKey = "preview-invitation:tok:" + auth.HashToken(token)
		if blocked, retry := fl.Blocked(tokKey); blocked {
			return nil, rateLimited(retry)
		}
	}
	var out *InvitationPreview
	err := s.withInvitation(ctx, token, func(_ *sqlc.Queries, inv sqlc.GetInvitationByTokenHashRow) error {
		out = &InvitationPreview{
			TenantName: inv.TenantName, TenantSlug: inv.TenantSlug, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt.Time,
		}
		return nil
	})
	if err != nil && tokKey != "" && fl != nil {
		fl.Allow(tokKey)
	}
	return out, err
}

func (s *MemberService) tokenFailureLimiter() FailureLimiter {
	if s.failLimiter != nil {
		return s.failLimiter
	}
	fl, _ := s.limiter.(FailureLimiter)
	return fl
}

type AcceptInput struct {
	Token    string
	Name     string
	Password string
}

type AcceptResult struct {
	UserID         string
	TenantID       string
	TenantSlug     string
	AccountCreated bool
}

// 公开接口先按 IP 限流并校验令牌，仅确需建号时执行 Argon2id 哈希；已注册邮箱不改写密码。
func (s *MemberService) Accept(ctx context.Context, in AcceptInput) (*AcceptResult, error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("accept-invitation:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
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
		// Guard against invitations created before this address became a service account or by an older server.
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
