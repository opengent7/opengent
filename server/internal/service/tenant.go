package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// PasswordHasher 生成密码哈希（*auth.Hasher 满足该接口）。
type PasswordHasher interface {
	Hash(password string) (string, error)
}

// TenantService 解析请求的租户并提供租户管理（需求文档 §6.8.2、§6.8.4）。
type TenantService struct {
	store    Store
	audit    *audit.Recorder
	hasher   PasswordHasher
	stops    InstanceStopper
	notifier *notify.Notifier
	capSync  CapabilitySyncer
	logger   *slog.Logger
}

// SetCapabilitySyncer 设置安全策略变更后的实例能力推送（应用组装时注入）。
func (s *TenantService) SetCapabilitySyncer(syncer CapabilitySyncer) { s.capSync = syncer }

// SetNotifier 设置通知（修改受控访问审批方式时通知全体成员）；不设置时只写审计。
func (s *TenantService) SetNotifier(n *notify.Notifier, logger *slog.Logger) {
	s.notifier, s.logger = n, logger
}

// InstanceStopper 在调用方的事务中停止匹配的实例（*lifecycle.Queue 满足该接口）。
type InstanceStopper interface {
	RequestStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, f lifecycle.StopFilter, actor lifecycle.Actor) (int, error)
}

// NewTenantService 创建 TenantService。
func NewTenantService(s Store, rec *audit.Recorder, h PasswordHasher, stops InstanceStopper) *TenantService {
	return &TenantService{store: s, audit: rec, hasher: h, stops: stops}
}

// TenantView 是租户及其生效配额。
type TenantView struct {
	Tenant    sqlc.Tenant
	Overrides domain.Quotas
	// Quotas 是套餐默认值叠加租户覆盖后的生效配额。
	Quotas            domain.Quotas
	Branding          domain.Branding
	SecurityPolicy    domain.SecurityPolicy
	MaintenanceWindow *domain.MaintenanceWindow
}

func newTenantView(t sqlc.Tenant, plan sqlc.Plan) (*TenantView, error) {
	defaults, err := domain.ParsePlanQuotas(plan.DefaultQuotas, plan.ImageQuotas)
	if err != nil {
		return nil, fmt.Errorf("plan %s default quotas: %w", plan.ID, err)
	}
	overrides, err := domain.ParseQuotas(t.QuotaOverrides)
	if err != nil {
		return nil, fmt.Errorf("tenant %s quota overrides: %w", t.ID, err)
	}
	branding, err := domain.ParseBranding(t.Branding)
	if err != nil {
		return nil, fmt.Errorf("tenant %s: %w", t.ID, err)
	}
	policy, err := domain.ParseSecurityPolicy(t.SecurityPolicy)
	if err != nil {
		return nil, fmt.Errorf("tenant %s: %w", t.ID, err)
	}
	window, err := domain.ParseMaintenanceWindow(t.MaintenanceWindow)
	if err != nil {
		return nil, fmt.Errorf("tenant %s maintenance window: %w", t.ID, err)
	}
	return &TenantView{
		Tenant: t, Overrides: overrides, Quotas: defaults.Overlay(overrides), Branding: branding, SecurityPolicy: policy, MaintenanceWindow: window,
	}, nil
}

// loadView 在查询对象上读取租户与其套餐。
func loadView(ctx context.Context, q *sqlc.Queries, tenantID string) (*TenantView, error) {
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load tenant %s: %w", tenantID, err)
	}
	plan, err := q.GetPlan(ctx, t.PlanID)
	if err != nil {
		return nil, fmt.Errorf("load tenant %s plan %s: %w", tenantID, t.PlanID, err)
	}
	return newTenantView(t, plan)
}

// Resolve 按 ID 或 slug 解析租户并校验调用者的成员关系（租户中间件调用）。
// 不是有效成员（且不是超级管理员）时返回 NOT_FOUND；租户停用后只有超级管理员能进入，删除待定期间仅租户管理员可进入撤销删除。
func (s *TenantService) Resolve(ctx context.Context, id auth.Identity, ref string) (tenant.Scope, error) {
	// 普通用户在用户作用域内查询，RLS 只放行其所属租户；超级管理员可进入任一租户。
	scope := store.Scope{UserID: id.UserID}
	if id.IsSuperAdmin {
		scope = store.Scope{Platform: true}
	}
	var (
		t    sqlc.Tenant
		role string
	)
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		if ids.Valid(ids.Tenant, ref) {
			t, err = q.GetTenant(ctx, ref)
		} else {
			t, err = q.GetTenantBySlug(ctx, ref)
		}
		if err != nil {
			return err
		}
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: t.ID, UserID: id.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if m.Status == "active" {
			role = m.Role
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return tenant.Scope{}, errs.NotFound("tenant")
	}
	if err != nil {
		return tenant.Scope{}, fmt.Errorf("resolve tenant %q: %w", ref, err)
	}
	if role == "" && !id.IsSuperAdmin {
		return tenant.Scope{}, errs.NotFound("tenant")
	}
	if id.IsServiceAccount() {
		// Old invitations may have left a membership in another tenant. Such a
		// membership must not expand the account's immutable owning tenant.
		err := s.store.WithScope(ctx, store.Scope{TenantID: t.ID, UserID: id.UserID}, func(q *sqlc.Queries) error {
			_, err := q.GetServiceAccount(ctx, sqlc.GetServiceAccountParams{TenantID: t.ID, ID: id.UserID})
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return tenant.Scope{}, errs.NotFound("tenant")
		}
		if err != nil {
			return tenant.Scope{}, fmt.Errorf("resolve service account tenant %q: %w", ref, err)
		}
	}
	if !id.IsSuperAdmin && t.Status != domain.TenantActive && (t.Status != domain.TenantDeleting || role != authz.TenantAdmin) {
		return tenant.Scope{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	}
	return tenant.Scope{TenantID: t.ID, Slug: t.Slug, Status: t.Status, Role: role, SuperAdmin: id.IsSuperAdmin}, nil
}

// Get 返回当前租户。
func (s *TenantService) Get(ctx context.Context) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var v *TenantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", sc.TenantID, err)
	}
	return v, nil
}

// TenantUpdate 是租户的可修改字段；nil 表示不修改。
type TenantUpdate struct {
	Name              *string
	DefaultLocale     *string
	DefaultTimezone   *string
	MaintenanceWindow []byte
	// DefaultCustomImageID 是租户默认镜像（自定义镜像 CI5，只能是已发布的租户公用镜像）：nil 不修改，指向空串表示清除。
	DefaultCustomImageID *string
}

// Update 修改当前租户（租户管理员）。
func (s *TenantService) Update(ctx context.Context, in TenantUpdate) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	arg := sqlc.UpdateTenantParams{ID: sc.TenantID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.DefaultLocale != nil {
		if err := domain.ValidateLocale(*in.DefaultLocale); err != nil {
			return nil, invalidArgument("default_locale", err)
		}
		arg.DefaultLocale, changed["default_locale"] = text(*in.DefaultLocale), *in.DefaultLocale
	}
	if in.DefaultTimezone != nil {
		if err := domain.ValidateTimezone(*in.DefaultTimezone); err != nil {
			return nil, invalidArgument("default_timezone", err)
		}
		arg.DefaultTimezone, changed["default_timezone"] = text(*in.DefaultTimezone), *in.DefaultTimezone
	}
	if len(in.MaintenanceWindow) > 0 {
		window, err := domain.ParseMaintenanceWindow(in.MaintenanceWindow)
		if err != nil {
			return nil, invalidArgument("maintenance_window", err)
		}
		changed["maintenance_window"] = window
	}
	var v *TenantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if len(in.MaintenanceWindow) > 0 {
			raw := in.MaintenanceWindow
			if string(raw) == "null" {
				raw = nil
			}
			if err := q.SetTenantMaintenanceWindow(ctx, sqlc.SetTenantMaintenanceWindowParams{ID: sc.TenantID, MaintenanceWindow: raw}); err != nil {
				return err
			}
		}
		if _, err := q.UpdateTenant(ctx, arg); err != nil {
			return err
		}
		if in.DefaultCustomImageID != nil {
			id := *in.DefaultCustomImageID
			if id != "" {
				if err := checkDefaultImage(ctx, q, sc.TenantID, "", id, "default_custom_image_id"); err != nil {
					return err
				}
			}
			if err := q.SetTenantDefaultCustomImage(ctx, sqlc.SetTenantDefaultCustomImageParams{ID: sc.TenantID, CustomImageID: optText(id)}); err != nil {
				return err
			}
			changed["default_custom_image_id"] = id
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateTenant", ResourceType: "tenant", ResourceID: sc.TenantID, Params: changed,
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update tenant %s: %w", sc.TenantID, err)
	}
	return v, nil
}

// ChangeStatus 停用（op = "suspend"）或恢复（op = "resume"）当前租户，只允许超级管理员。
// 停用时租户内实例全部转为 Stopped（需求文档 §6.8.2）；恢复时实例保持 Stopped，由成员手动启动。
// 回收计时（P1）随回收功能实现。
func (s *TenantService) ChangeStatus(ctx context.Context, op, reason string) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantChangeStatus); err != nil {
		return nil, err
	}
	if len([]rune(reason)) > 500 {
		return nil, invalidArgument("reason", errors.New("reason must be at most 500 characters"))
	}
	var v *TenantView
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		t, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		next, err := domain.NextTenantStatus(t.Status, op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "tenant is "+t.Status, err).
				WithDetails(map[string]any{"status": t.Status})
		}
		if _, err := q.UpdateTenantStatus(ctx, sqlc.UpdateTenantStatusParams{ID: t.ID, Status: next}); err != nil {
			return err
		}
		stopped := 0
		if op == "suspend" {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: t.ID}, lifecycle.Actor{UserID: p.UserID}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Tenant", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{"from": t.Status, "to": next, "reason": reason, "instances_stopping": stopped},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, t.ID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s tenant %s: %w", op, sc.TenantID, err)
	}
	return v, nil
}

// SetPlan 为当前租户绑定套餐并整体替换配额覆盖，只允许超级管理员。
func (s *TenantService) SetPlan(ctx context.Context, planID string, overrides domain.Quotas) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantSetPlan); err != nil {
		return nil, err
	}
	if err := overrides.Validate(); err != nil {
		return nil, invalidArgument("quota_overrides", err)
	}
	var v *TenantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if _, err := q.GetPlan(ctx, planID); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("plan")
		} else if err != nil {
			return err
		}
		if _, err := q.UpdateTenantPlan(ctx, sqlc.UpdateTenantPlanParams{
			ID: sc.TenantID, PlanID: planID, QuotaOverrides: overrides.JSON(),
		}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTenantPlan", ResourceType: "tenant", ResourceID: sc.TenantID,
			Params: map[string]any{"plan_id": planID, "quota_overrides": overrides},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("set plan for tenant %s: %w", sc.TenantID, err)
	}
	return v, nil
}

// ListPlans 返回全部套餐（超级管理员）。
func (s *TenantService) ListPlans(ctx context.Context) ([]sqlc.Plan, error) {
	if err := s.platform(ctx, authz.PlatformListPlans); err != nil {
		return nil, err
	}
	plans, err := s.store.Queries().ListPlans(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	return plans, nil
}

// TenantPage 是一页租户。
type TenantPage struct {
	Items         []*TenantView
	NextPageToken string
}

// List 跨租户列出全部租户（超级管理员）。
func (s *TenantService) List(ctx context.Context, pageSize int, pageToken string) (*TenantPage, error) {
	if err := s.platform(ctx, authz.PlatformListTenants); err != nil {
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
	page := &TenantPage{}
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListTenants(ctx, sqlc.ListTenantsParams{
			AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		plans, err := q.ListPlans(ctx)
		if err != nil {
			return err
		}
		byID := make(map[string]sqlc.Plan, len(plans))
		for _, pl := range plans {
			byID[pl.ID] = pl
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			page.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
			})
		}
		for _, t := range rows {
			v, err := newTenantView(t, byID[t.PlanID])
			if err != nil {
				return err
			}
			page.Items = append(page.Items, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	return page, nil
}

// CreateTenantInput 是创建租户的参数。
type CreateTenantInput struct {
	Name            string
	Slug            string
	PlanID          string
	DefaultLocale   string
	DefaultTimezone string
	AdminEmail      string
	AdminName       string
}

// CreateTenantResult 是创建租户的结果。AdminInitialPassword 只在新建了管理员账号时非空。
type CreateTenantResult struct {
	Tenant               *TenantView
	AdminUserID          string
	AdminEmail           string
	AdminCreated         bool
	AdminInitialPassword string
	DefaultProjectID     string
}

// Create 创建租户，并在同一事务中指定首个租户管理员、创建 default 项目（需求文档 §6.8.2、§6.8.6）。
// 管理员邮箱尚未注册时新建本地账号，生成一次性初始密码（首次登录后必须修改）。
func (s *TenantService) Create(ctx context.Context, in CreateTenantInput) (*CreateTenantResult, error) {
	if err := s.platform(ctx, authz.PlatformCreateTenant); err != nil {
		return nil, err
	}
	actor, _ := auth.FromContext(ctx)
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	if err := domain.ValidateTenantSlug(in.Slug); err != nil {
		return nil, invalidArgument("slug", err)
	}
	if in.DefaultLocale == "" {
		in.DefaultLocale = "zh-CN"
	}
	if err := domain.ValidateLocale(in.DefaultLocale); err != nil {
		return nil, invalidArgument("default_locale", err)
	}
	if in.DefaultTimezone == "" {
		in.DefaultTimezone = "Asia/Shanghai"
	}
	if err := domain.ValidateTimezone(in.DefaultTimezone); err != nil {
		return nil, invalidArgument("default_timezone", err)
	}
	email := domain.NormalizeEmail(in.AdminEmail)
	if !validEmail(email) {
		return nil, invalidArgument("admin.email", errors.New("invalid email address"))
	}
	adminName := strings.TrimSpace(in.AdminName)
	if adminName == "" {
		adminName = email[:strings.IndexByte(email, '@')]
	}
	if adminName, err = domain.NormalizeName(adminName); err != nil {
		return nil, invalidArgument("admin.name", err)
	}
	// 初始密码在事务外生成与哈希，避免 Argon2 计算期间持有事务；账号已存在时不使用。
	password, err := randomPassword()
	if err != nil {
		return nil, fmt.Errorf("generate tenant admin initial password: %w", err)
	}
	hash, err := s.hasher.Hash(password)
	if err != nil {
		return nil, fmt.Errorf("hash tenant admin initial password: %w", err)
	}

	res := &CreateTenantResult{AdminEmail: email}
	tenantID := ids.New(ids.Tenant)
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var plan sqlc.Plan
		var err error
		if in.PlanID == "" {
			plan, err = q.GetDefaultPlan(ctx)
		} else {
			plan, err = q.GetPlan(ctx, in.PlanID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("plan")
		}
		if err != nil {
			return err
		}
		vkeys, err := insertTenant(ctx, q, tenantID, name, in.Slug, plan.ID, in.DefaultLocale, in.DefaultTimezone)
		if err != nil {
			return err
		}
		user, err := q.GetUserByEmail(ctx, email)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			user, err = q.CreateUser(ctx, sqlc.CreateUserParams{
				ID: ids.New(ids.User), Email: email, Name: adminName,
				PasswordHash: pgtype.Text{String: hash, Valid: true}, MustChangePassword: true,
			})
			if err != nil {
				return fmt.Errorf("create admin user: %w", err)
			}
			res.AdminCreated, res.AdminInitialPassword = true, password
		case err != nil:
			return err
		}
		res.AdminUserID = user.ID
		if res.DefaultProjectID, err = setupTenant(ctx, q, tenantID, user.ID, actor.UserID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, Action: "createTenant", ResourceType: "tenant", ResourceID: tenantID,
			Params: map[string]any{
				"slug": in.Slug, "plan_id": plan.ID, "admin_user_id": user.ID,
				"admin_email": email, "admin_created": res.AdminCreated, "allow_model_virtual_keys": vkeys,
			},
		}); err != nil {
			return err
		}
		res.Tenant, err = loadView(ctx, q, tenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create tenant %q: %w", in.Slug, err)
	}
	return res, nil
}

// insertTenant 写入租户记录；slug 已被占用时返回 CONFLICT。新租户的安全策略按平台设置
// new_tenant_allow_model_virtual_keys 写入 allow_model_virtual_keys 的初值（D-084 第 148 项，默认关闭时不写，保持 '{}'），
// 返回该初值供审计。只影响此后创建的租户。
func insertTenant(ctx context.Context, q *sqlc.Queries, id, name, slug, planID, locale, timezone string) (bool, error) {
	if _, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
		ID: id, Name: name, Slug: slug, PlanID: planID, DefaultLocale: locale, DefaultTimezone: timezone,
	}); err != nil {
		if isUniqueViolation(err) {
			return false, errs.New(errs.CodeConflict, "slug is already taken").WithDetails(map[string]any{"field": "slug"})
		}
		return false, err
	}
	settings, err := modelGatewaySettings(ctx, q)
	if err != nil || !settings.NewTenantAllowModelVirtualKeys {
		return false, err
	}
	// only the one key: the rest of the policy keeps reading its defaults (ParseSecurityPolicy)
	if err := q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{
		ID: id, SecurityPolicy: []byte(`{"allow_model_virtual_keys":true}`),
	}); err != nil {
		return false, err
	}
	return true, nil
}

// setupTenant 为新租户写入首个租户管理员、默认实例规格与默认项目，返回默认项目 ID。
func setupTenant(ctx context.Context, q *sqlc.Queries, tenantID, adminUserID, actorUserID string) (string, error) {
	if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
		TenantID: tenantID, UserID: adminUserID, Role: authz.TenantAdmin,
	}); err != nil {
		return "", err
	}
	if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
		return "", err
	}
	projectID := ids.New(ids.Project)
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
		ID: projectID, TenantID: tenantID, Name: "default", Slug: "default",
		CreatedBy: pgtype.Text{String: actorUserID, Valid: actorUserID != ""},
	}); err != nil {
		return "", err
	}
	return projectID, nil
}

// platform 判定平台级动作。
func (s *TenantService) platform(ctx context.Context, a authz.PlatformAction) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a)
}

// scopeAndPrincipal 取出租户中间件写入的作用域与授权主体。缺失属于路由配置错误。
func scopeAndPrincipal(ctx context.Context) (tenant.Scope, authz.Principal, error) {
	sc, ok := tenant.FromContext(ctx)
	p, ok2 := tenant.Principal(ctx)
	if !ok || !ok2 {
		return tenant.Scope{}, authz.Principal{}, errors.New("tenant scope missing from context")
	}
	return sc, p, nil
}

// validEmail 做最基本的格式检查：恰好一个 @，两侧非空，域名含点，总长不超过 254。
func validEmail(email string) bool {
	local, domainPart, ok := strings.Cut(email, "@")
	return ok && local != "" && strings.Contains(domainPart, ".") && !strings.ContainsAny(domainPart, "@ ") &&
		!strings.ContainsAny(local, " ") && len(email) <= 254
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// invalidArgument 把字段的校验错误映射为 INVALID_ARGUMENT；地址指向红线目标（egress.ErrForbiddenDestination：云元数据、
// 链路本地等）时为 ADDRESS_NOT_ALLOWED，同样带字段。
func invalidArgument(field string, err error) error {
	if errors.Is(err, egress.ErrForbiddenDestination) {
		return errs.Wrap(errs.CodeAddressNotAllowed, err.Error(), err).WithDetails(map[string]any{"field": field})
	}
	return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": field})
}

func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
