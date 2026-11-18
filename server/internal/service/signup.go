package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 自助注册（需求文档 §6.8.2，P1；M5 T4）。
const (
	signupTokenPrefix = "ogs_"
	signupTokenTTL    = 24 * time.Hour
)

// 申请的状态。
const (
	// SignupPendingEmail 表示申请仍需通过邮件验证邮箱所有权。
	SignupPendingEmail = "pending_email"
	// SignupPendingApproval 表示邮箱已验证，等待超级管理员审批。
	SignupPendingApproval = "pending_approval"
	// SignupApproved 表示申请已获批准并完成租户创建。
	SignupApproved = "approved"
	// SignupRejected 表示超级管理员已拒绝申请。
	SignupRejected = "rejected"
	// SignupExpired 表示申请的邮箱验证期限已过。
	SignupExpired = "expired"
)

// SignupLimiter 按键限流（*ratelimit.Memory 满足）。
type SignupLimiter interface {
	Allow(key string) (bool, time.Duration)
}

// SignupService 实现租户自助注册：邮箱验证后按配置立即创建租户，或等待超级管理员审批。
type SignupService struct {
	store    Store
	hasher   PasswordHasher
	audit    *audit.Recorder
	clock    clock.Clock
	notifier *notify.Notifier
	limiter  SignupLimiter
	auth     *AuthService
	cfg      config.Signup
	logger   *slog.Logger
}

// NewSignupService 创建 SignupService。
func NewSignupService(s Store, h PasswordHasher, rec *audit.Recorder, c clock.Clock, n *notify.Notifier, limiter SignupLimiter,
	authSvc *AuthService, cfg config.Signup, logger *slog.Logger,
) *SignupService {
	return &SignupService{store: s, hasher: h, audit: rec, clock: c, notifier: n, limiter: limiter, auth: authSvc, cfg: cfg, logger: logger}
}

// Mode 返回注册方式（disabled、open、approval）。
func (s *SignupService) Mode() string { return s.cfg.Mode }

// SignupInput 是注册申请。
type SignupInput struct {
	Email, Name, Password, TenantName, TenantSlug, Locale string
}

// SignupResult 是验证邮箱后的结果：open 模式下租户已创建并登录（Tokens 非 nil），approval 模式下等待审批。
type SignupResult struct {
	Status     string
	TenantSlug string
	Tokens     *Tokens
}

func errSignupDisabled() error {
	return errs.New(errs.CodePermissionDenied, "self-service signup is disabled")
}

// Request 提交注册申请并发送验证邮件。邮箱已注册时只发送"已有账号"的邮件，响应相同，不暴露注册状态。
func (s *SignupService) Request(ctx context.Context, in SignupInput) error {
	if s.cfg.Mode == config.SignupDisabled {
		return errSignupDisabled()
	}
	if ok, retry := s.limiter.Allow("signup:" + clientinfo.From(ctx).IP); !ok {
		return errs.New(errs.CodeRateLimited, "too many signup requests").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	email := domain.NormalizeEmail(in.Email)
	if !validEmail(email) {
		return invalidArgument("email", errors.New("invalid email address"))
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return invalidArgument("name", err)
	}
	tenantName, err := domain.NormalizeName(in.TenantName)
	if err != nil {
		return invalidArgument("tenant_name", err)
	}
	if err := domain.ValidateTenantSlug(in.TenantSlug); err != nil {
		return invalidArgument("tenant_slug", err)
	}
	if err := domain.ValidateNewPassword(in.Password, ""); err != nil {
		return invalidArgument("password", err)
	}
	locale := i18n.Resolve(in.Locale)
	hash, err := s.hasher.Hash(in.Password)
	if err != nil {
		return err
	}
	token, tokenHash, err := auth.NewOpaqueToken(signupTokenPrefix)
	if err != nil {
		return err
	}
	exists := false
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.GetTenantBySlug(ctx, in.TenantSlug); err == nil {
			return errs.New(errs.CodeConflict, "slug is already taken").WithDetails(map[string]any{"field": "tenant_slug"})
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.GetUserByEmail(ctx, email); err == nil {
			exists = true
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err := q.CreateSignupRequest(ctx, sqlc.CreateSignupRequestParams{
			ID: ids.New(ids.SignupRequest), Email: email, Name: name, PasswordHash: hash, TenantName: tenantName,
			TenantSlug: in.TenantSlug, Locale: locale, TokenHash: tokenHash, ExpiresAt: ts(s.clock.Now().Add(signupTokenTTL)),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("signup: %w", err)
	}
	if !s.notifier.MailEnabled() {
		s.logger.WarnContext(ctx, "signup requested but mail is not configured")
		return nil
	}
	data := map[string]any{"Tenant": tenantName, "URL": s.notifier.Link("/admin/login")}
	key := "signup_exists"
	if !exists {
		key = "signup_verify"
		data["URL"] = s.notifier.Link("/admin/signup/verify") + "#token=" + url.QueryEscape(token)
	}
	if err := s.notifier.SendTemplate(ctx, email, locale, key, data); err != nil {
		s.logger.WarnContext(ctx, "signup mail not sent", "error", err)
	}
	return nil
}

// Verify 兑换邮件中的令牌：open 模式立即创建租户并登录，approval 模式转为待审批并通知超级管理员。
func (s *SignupService) Verify(ctx context.Context, token string) (*SignupResult, error) {
	if s.cfg.Mode == config.SignupDisabled {
		return nil, errSignupDisabled()
	}
	invalid := errs.New(errs.CodeInvalidArgument, "the signup link is invalid or has expired").WithDetails(map[string]any{"field": "token"})
	if !strings.HasPrefix(token, signupTokenPrefix) || len(token) > 128 {
		return nil, invalid
	}
	now := s.clock.Now()
	var (
		out  *SignupResult
		user sqlc.User
	)
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		r, err := q.GetSignupRequestByToken(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid
		}
		if err != nil {
			return err
		}
		if r.Status != SignupPendingEmail || !r.ExpiresAt.Time.After(now) {
			return invalid
		}
		if s.cfg.Mode == config.SignupApproval {
			if taken, err := q.SlugReservedBySignup(ctx, sqlc.SlugReservedBySignupParams{TenantSlug: r.TenantSlug, ID: r.ID}); err != nil {
				return err
			} else if taken {
				return errs.New(errs.CodeConflict, "slug is already taken").WithDetails(map[string]any{"field": "tenant_slug"})
			}
			if _, err := q.SetSignupRequestStatus(ctx, sqlc.SetSignupRequestStatusParams{
				Status: SignupPendingApproval, VerifiedAt: ts(now), ID: r.ID,
			}); err != nil {
				return err
			}
			out = &SignupResult{Status: SignupPendingApproval, TenantSlug: r.TenantSlug}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "verifySignup", ResourceType: "signup_request", ResourceID: r.ID,
				Params: map[string]any{"slug": r.TenantSlug},
			}); err != nil {
				return err
			}
			return s.notifySuperAdmins(ctx, q, r, now)
		}
		if user, err = s.provision(ctx, q, r, now, ""); err != nil {
			return err
		}
		out = &SignupResult{Status: SignupApproved, TenantSlug: r.TenantSlug}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("verify signup: %w", err)
	}
	if out.Status == SignupApproved {
		if out.Tokens, err = s.auth.StartSession(ctx, user, "signup", "signup", map[string]any{"tenant_slug": out.TenantSlug}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// provision 创建用户、租户、租户管理员身份、默认规格与默认项目。邮箱在申请后被注册时 CONFLICT。
func (s *SignupService) provision(ctx context.Context, q *sqlc.Queries, r sqlc.SignupRequest, now time.Time, decidedBy string) (sqlc.User, error) {
	if _, err := q.GetUserByEmail(ctx, r.Email); err == nil {
		return sqlc.User{}, errs.New(errs.CodeConflict, "an account with this email already exists").WithDetails(map[string]any{"field": "email"})
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return sqlc.User{}, err
	}
	var plan sqlc.Plan
	var err error
	if s.cfg.PlanKey != "" {
		plan, err = q.GetPlanByKey(ctx, s.cfg.PlanKey)
	} else {
		plan, err = q.GetDefaultPlan(ctx)
	}
	if err != nil {
		return sqlc.User{}, fmt.Errorf("load signup plan: %w", err)
	}
	tenantID := ids.New(ids.Tenant)
	vkeys, err := insertTenant(ctx, q, tenantID, r.TenantName, r.TenantSlug, plan.ID, r.Locale, "Asia/Shanghai")
	if err != nil {
		return sqlc.User{}, err
	}
	user, err := q.CreateUser(ctx, sqlc.CreateUserParams{
		ID: ids.New(ids.User), Email: r.Email, Name: r.Name, PasswordHash: pgtype.Text{String: r.PasswordHash, Valid: true},
	})
	if err != nil {
		return sqlc.User{}, err
	}
	if _, err := setupTenant(ctx, q, tenantID, user.ID, user.ID); err != nil {
		return sqlc.User{}, err
	}
	if _, err := q.SetSignupRequestStatus(ctx, sqlc.SetSignupRequestStatusParams{
		Status: SignupApproved, VerifiedAt: ts(now), DecidedAt: ts(now), DecidedBy: optText(decidedBy), TenantID: text(tenantID), ID: r.ID,
	}); err != nil {
		return sqlc.User{}, err
	}
	actorType, actorID := audit.ActorUser, user.ID
	if decidedBy != "" {
		actorID = decidedBy
	}
	return user, s.audit.Record(ctx, q, audit.Entry{
		TenantID: tenantID, ActorType: actorType, ActorID: actorID, Action: "signupTenant", ResourceType: "tenant", ResourceID: tenantID,
		Params: map[string]any{
			"signup_request_id": r.ID, "slug": r.TenantSlug, "plan_id": plan.ID, "admin_user_id": user.ID, "allow_model_virtual_keys": vkeys,
		},
	})
}

// SignupPage 是一页申请。
type SignupPage struct {
	Items         []SignupRequestView
	NextPageToken string
}

// List 返回注册申请（超级管理员）。
func (s *SignupService) List(ctx context.Context, status string, pageSize int, pageToken string) (*SignupPage, error) {
	if err := s.platform(ctx); err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	at, id, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	var rows []sqlc.SignupRequest
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err = q.ListSignupRequests(ctx, sqlc.ListSignupRequestsParams{
			Status: optText(status), BeforeCreatedAt: at, BeforeID: id, PageLimit: int32(size + 1), //nolint:gosec // 已限制范围
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("list signup requests: %w", err)
	}
	page := &SignupPage{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
	}
	page.Items = make([]SignupRequestView, 0, len(rows))
	for _, r := range rows {
		page.Items = append(page.Items, newSignupRequestView(r))
	}
	return page, nil
}

// Approve 批准待审批的申请并创建租户（超级管理员），邮件通知申请人。
func (s *SignupService) Approve(ctx context.Context, requestID string) (SignupRequestView, error) {
	r, err := s.decide(ctx, requestID, true, "")
	if err != nil {
		return SignupRequestView{}, err
	}
	return newSignupRequestView(r), nil
}

// Reject 拒绝待审批的申请（超级管理员），邮件通知申请人。
func (s *SignupService) Reject(ctx context.Context, requestID, reason string) (SignupRequestView, error) {
	r, err := s.decide(ctx, requestID, false, strings.TrimSpace(reason))
	if err != nil {
		return SignupRequestView{}, err
	}
	return newSignupRequestView(r), nil
}

func (s *SignupService) decide(ctx context.Context, requestID string, approve bool, reason string) (sqlc.SignupRequest, error) {
	if err := s.platform(ctx); err != nil {
		return sqlc.SignupRequest{}, err
	}
	if len([]rune(reason)) > 500 {
		return sqlc.SignupRequest{}, invalidArgument("reason", errors.New("reason must be at most 500 characters"))
	}
	id, _ := auth.FromContext(ctx)
	now := s.clock.Now()
	var out sqlc.SignupRequest
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		r, err := q.GetSignupRequest(ctx, requestID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("signup request")
		}
		if err != nil {
			return err
		}
		if r.Status != SignupPendingApproval {
			return errs.New(errs.CodeInvalidState, "the request is not waiting for approval").WithDetails(map[string]any{"status": r.Status})
		}
		if approve {
			if _, err := s.provision(ctx, q, r, now, id.UserID); err != nil {
				return err
			}
			// 审批本身也以 operationId 记录（与拒绝对称、与失败记录对应）；创建出的租户另有 signupTenant。
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "approveSignupRequest", ResourceType: "signup_request", ResourceID: r.ID,
				Params: map[string]any{"slug": r.TenantSlug},
			}); err != nil {
				return err
			}
		} else {
			if _, err := q.SetSignupRequestStatus(ctx, sqlc.SetSignupRequestStatusParams{
				Status: SignupRejected, DecidedAt: ts(now), DecidedBy: text(id.UserID), RejectReason: reason, ID: r.ID,
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "rejectSignupRequest", ResourceType: "signup_request", ResourceID: r.ID,
				Params: map[string]any{"slug": r.TenantSlug, "reason": reason},
			}); err != nil {
				return err
			}
		}
		out, err = q.GetSignupRequest(ctx, requestID)
		return err
	})
	if err != nil {
		return sqlc.SignupRequest{}, fmt.Errorf("decide signup request %s: %w", requestID, err)
	}
	if s.notifier.MailEnabled() {
		key := "signup_rejected"
		if approve {
			key = "signup_approved"
		}
		shown := reason
		if shown == "" {
			shown = "-"
		}
		if err := s.notifier.SendTemplate(ctx, out.Email, out.Locale, key, map[string]any{
			"Tenant": out.TenantName, "Reason": shown, "URL": s.notifier.Link("/admin/login"),
		}); err != nil {
			s.logger.WarnContext(ctx, "signup decision mail not sent", "error", err)
		}
	}
	return out, nil
}

func (s *SignupService) platform(ctx context.Context) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformCreateTenant)
}

func (s *SignupService) notifySuperAdmins(ctx context.Context, q *sqlc.Queries, r sqlc.SignupRequest, now time.Time) error {
	if s.notifier == nil {
		return nil
	}
	admins, err := q.ListSuperAdmins(ctx)
	if err != nil {
		return err
	}
	data := map[string]any{"Tenant": r.TenantName, "Slug": r.TenantSlug, "Email": r.Email}
	ref, err := json.Marshal(map[string]string{"signup_request_id": r.ID})
	if err != nil {
		return err
	}
	for _, a := range admins {
		title, body, err := s.notifier.Render("signup_pending", i18n.Resolve(a.Locale.String), data)
		if err != nil {
			return err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: a.ID, Type: "signup.pending", Title: title, Body: body, Data: ref, CreatedAt: ts(now),
		}); err != nil {
			return err
		}
	}
	return nil
}
