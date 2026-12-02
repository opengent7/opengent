package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// DeploymentInfo 是系统设置中只读展示的部署配置。
type DeploymentInfo struct {
	PublicURL string
	EnvDomain string
	// RelayAvailable 表示部署配置了公网中继地址（tunnel.relay_entry，D-080）。
	RelayAvailable bool
	// SandboxDrivers 是部署中注册的沙箱驱动（超级管理员选择提供哪些驱动时列出，第 119 / 126 项）。
	SandboxDrivers []string
}

// PlatformService 是超级管理员的平台管理（需求文档 §10.2.12、§10.2.14）：系统设置、套餐、跨租户的项目与用户列表。
// 跨租户读写都在显式的平台作用域中执行并写审计。
type PlatformService struct {
	store      Store
	audit      *audit.Recorder
	deploy     DeploymentInfo
	components PlatformComponentConfig
}

// NewPlatformService 创建 PlatformService。
func NewPlatformService(s Store, rec *audit.Recorder, deploy DeploymentInfo) *PlatformService {
	return &PlatformService{store: s, audit: rec, deploy: deploy}
}

// SetComponentStatus 注入平台概览展示的底层组件检查器与开关状态。
func (s *PlatformService) SetComponentStatus(cfg PlatformComponentConfig) *PlatformService {
	s.components = cfg
	return s
}

// SystemSettings 是系统设置。
type SystemSettings struct {
	Verification    *VerificationSettings
	Branding        domain.Branding
	DefaultLocale   string
	DefaultTimezone string
	Deployment      DeploymentInfo
	UpdatedAt       time.Time
}

// platform 校验调用者是超级管理员并在平台作用域中执行 fn。
func (s *PlatformService) platform(ctx context.Context, a authz.PlatformAction, fn func(q *sqlc.Queries, userID string) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries) error {
		return fn(q, id.UserID)
	})
}

func (s *PlatformService) settingsView(row sqlc.PlatformSetting) (*SystemSettings, error) {
	b, err := domain.ParseBranding(row.Branding)
	if err != nil {
		return nil, fmt.Errorf("parse platform branding: %w", err)
	}
	v, err := parseVerificationSettings(row.Verification)
	if err != nil {
		return nil, fmt.Errorf("parse platform verification settings: %w", err)
	}
	return &SystemSettings{
		Verification: v,
		Branding:     b, DefaultLocale: row.DefaultLocale, DefaultTimezone: row.DefaultTimezone,
		Deployment: s.deploy, UpdatedAt: row.UpdatedAt.Time.UTC(),
	}, nil
}

// Settings 返回系统设置（超级管理员）。
func (s *PlatformService) Settings(ctx context.Context) (*SystemSettings, error) {
	var out *SystemSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		row, err := q.GetPlatformSettings(ctx)
		if err != nil {
			return err
		}
		out, err = s.settingsView(row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get system settings: %w", err)
	}
	return out, nil
}

// SystemSettingsUpdate 是系统设置中可修改的部分。
type SystemSettingsUpdate struct {
	Verification    *VerificationSettings
	Branding        domain.Branding
	DefaultLocale   string
	DefaultTimezone string
}

// UpdateSettings 整体替换系统设置中可修改的部分（超级管理员）。Logo 必须是平台素材。
func (s *PlatformService) UpdateSettings(ctx context.Context, in SystemSettingsUpdate) (*SystemSettings, error) {
	b, err := in.Branding.Normalize()
	if err != nil {
		return nil, invalidArgument("branding", err)
	}
	if err := domain.ValidateLocale(in.DefaultLocale); err != nil {
		return nil, invalidArgument("default_locale", err)
	}
	if err := domain.ValidateTimezone(in.DefaultTimezone); err != nil {
		return nil, invalidArgument("default_timezone", err)
	}
	var out *SystemSettings
	err = s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		for _, id := range b.AssetIDs() {
			_, err := q.GetPlatformBrandAssetMeta(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("logo_asset_id", fmt.Errorf("unknown platform brand asset %s", id))
			}
			if err != nil {
				return err
			}
		}
		var verification []byte
		if in.Verification != nil {
			if err := validateVerificationSettings(ctx, q, *in.Verification); err != nil {
				return err
			}
			verification, err = json.Marshal(in.Verification)
			if err != nil {
				return err
			}
		}
		row, err := q.UpdatePlatformSettings(ctx, sqlc.UpdatePlatformSettingsParams{
			Branding: b.JSON(), DefaultLocale: in.DefaultLocale, DefaultTimezone: in.DefaultTimezone, Verification: verification,
		})
		if err != nil {
			return err
		}
		params := brandingParams(b)
		if in.Verification != nil {
			params["verification"] = in.Verification
		}
		params["default_locale"], params["default_timezone"] = in.DefaultLocale, in.DefaultTimezone
		if err := s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateSystemSettings", ResourceType: "system_settings", ResourceID: "default", Params: params,
		}); err != nil {
			return err
		}
		out, err = s.settingsView(row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update system settings: %w", err)
	}
	return out, nil
}

// PublicBranding 返回登录页等未认证页面使用的平台品牌与默认语言。
func (s *PlatformService) PublicBranding(ctx context.Context) (domain.Branding, string, error) {
	row, err := s.store.Queries().GetPlatformSettings(ctx)
	if err != nil {
		return domain.Branding{}, "", fmt.Errorf("get platform branding: %w", err)
	}
	b, err := domain.ParseBranding(row.Branding)
	return b, row.DefaultLocale, err
}

// CreateBrandAsset 上传平台品牌素材（超级管理员）。
func (s *PlatformService) CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*BrandAsset, error) {
	if err := validateBrandImage(contentType, data); err != nil {
		return nil, invalidArgument("data", err)
	}
	var out *BrandAsset
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, userID string) error {
		var err error
		out, err = insertBrandAsset(ctx, q, s.audit, pgtype.Text{}, userID, contentType, data, "createPlatformBrandAsset")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create platform brand asset: %w", err)
	}
	return out, nil
}

// PlanUpdate 是修改套餐的参数；nil 表示不修改。MaxProjects 为 0 表示不限。
type PlanUpdate struct {
	Name          *string
	DefaultQuotas *domain.Quotas
	MaxProjects   *int32
	// AllowSaaSSandbox 开放或关闭 SaaS 托管的沙箱平台（§8.8.4）。
	AllowSaaSSandbox *bool
	// SelfService 标记租户管理员可以自选本套餐（M5 T4）。
	SelfService *bool
	// AllowRelay 允许本套餐的租户管理员选择公网中继（中继设置 platform_entry_chooser=by_plan 时生效）。
	AllowRelay *bool
}

// UpdatePlan 修改套餐（超级管理员），对使用该套餐的租户立即生效。
func (s *PlatformService) UpdatePlan(ctx context.Context, planID string, in PlanUpdate) (PlanView, error) {
	arg := sqlc.UpdatePlanParams{ID: planID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return PlanView{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.DefaultQuotas != nil {
		if err := in.DefaultQuotas.Validate(); err != nil {
			return PlanView{}, invalidArgument("default_quotas", err)
		}
		arg.DefaultQuotas, arg.ImageQuotas = in.DefaultQuotas.PlanColumns()
		changed["default_quotas"] = json.RawMessage(in.DefaultQuotas.JSON())
	}
	if in.MaxProjects != nil {
		if *in.MaxProjects < 0 {
			return PlanView{}, invalidArgument("max_projects", errors.New("max_projects must not be negative"))
		}
		arg.MaxProjects, changed["max_projects"] = pgtype.Int4{Int32: *in.MaxProjects, Valid: true}, *in.MaxProjects
	}
	if in.AllowSaaSSandbox != nil {
		arg.AllowSaasSandbox, changed["allow_saas_sandbox"] = pgtype.Bool{Bool: *in.AllowSaaSSandbox, Valid: true}, *in.AllowSaaSSandbox
	}
	if in.SelfService != nil {
		arg.SelfService, changed["self_service"] = pgtype.Bool{Bool: *in.SelfService, Valid: true}, *in.SelfService
	}
	if in.AllowRelay != nil {
		arg.AllowRelay, changed["allow_relay"] = pgtype.Bool{Bool: *in.AllowRelay, Valid: true}, *in.AllowRelay
	}
	var out sqlc.Plan
	err := s.platform(ctx, authz.PlatformManagePlans, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = q.UpdatePlan(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("plan")
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updatePlan", ResourceType: "plan", ResourceID: planID, Params: changed,
		})
	})
	if err != nil {
		return PlanView{}, fmt.Errorf("update plan %s: %w", planID, err)
	}
	return newPlanView(out)
}

// PlatformProjectPage 是一页跨租户项目。
type PlatformProjectPage struct {
	Items         []PlatformProjectView
	NextPageToken string
}

// ListProjects 跨租户列出项目（超级管理员），每次查询写审计。
func (s *PlatformService) ListProjects(ctx context.Context, tenantID, query string, pageSize int, pageToken string) (*PlatformProjectPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	page := &PlatformProjectPage{}
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformProjects(ctx, sqlc.ListPlatformProjectsParams{
			TenantID: optText(tenantID), Q: optText(likeEscape(query)), AfterCreatedAt: afterAt, AfterID: afterID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			page.NextPageToken = nextToken(rows[size-1].CreatedAt, rows[size-1].ID)
		}
		for _, r := range rows {
			page.Items = append(page.Items, newPlatformProjectView(r))
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformProjects", ResourceType: "project",
			Params: map[string]any{"tenant_id": tenantID, "q": query},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform projects: %w", err)
	}
	return page, nil
}

// PlatformUser 是跨租户用户列表中的一项。时间为 UTC，LastLoginAt 没有登录过时为 nil。
type PlatformUser struct {
	ID           string
	Email        string
	Name         string
	Status       string
	IsSuperAdmin bool
	LastLoginAt  *time.Time
	CreatedAt    time.Time
	Memberships  []PlatformUserTenant
}

// PlatformUserTenant 是用户所属的租户。
type PlatformUserTenant struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Role string `json:"role"`
}

// PlatformUserPage 是一页跨租户用户。
type PlatformUserPage struct {
	Items         []PlatformUser
	NextPageToken string
}

// ListUsers 跨租户列出用户（超级管理员），每次查询写审计。
func (s *PlatformService) ListUsers(ctx context.Context, query string, pageSize int, pageToken string) (*PlatformUserPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	page := &PlatformUserPage{}
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformUsers(ctx, sqlc.ListPlatformUsersParams{
			Q: optText(likeEscape(query)), AfterCreatedAt: afterAt, AfterID: afterID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			page.NextPageToken = nextToken(rows[size-1].CreatedAt, rows[size-1].ID)
		}
		for _, r := range rows {
			u, err := newPlatformUser(r)
			if err != nil {
				return err
			}
			page.Items = append(page.Items, u)
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformUsers", ResourceType: "user", Params: map[string]any{"q": query},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform users: %w", err)
	}
	return page, nil
}

// PlatformImageBuildFilter 是跨租户构建队列的筛选条件，空值表示不过滤。
type PlatformImageBuildFilter struct {
	Statuses        []string
	TenantID        string
	BuilderTargetID string
}

// PlatformImageBuildPage 是一页跨租户构建。
type PlatformImageBuildPage struct {
	Items         []PlatformImageBuildView
	NextPageToken string
}

// ListImageBuilds 跨租户列出自定义镜像构建（超级管理员，plan-custom-images.md 第九节），新的在前；只含元数据，每次查询写审计。
func (s *PlatformService) ListImageBuilds(ctx context.Context, f PlatformImageBuildFilter, pageSize int, pageToken string) (*PlatformImageBuildPage, error) {
	for _, st := range f.Statuses {
		if !domain.ValidBuildStatus(st) {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	arg := sqlc.ListPlatformImageBuildsParams{
		TenantID: optText(f.TenantID), BuilderTargetID: optText(f.BuilderTargetID), BeforeCreatedAt: beforeAt, BeforeID: beforeID,
		PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
	}
	if len(f.Statuses) > 0 {
		arg.Statuses = f.Statuses
	}
	page := &PlatformImageBuildPage{Items: []PlatformImageBuildView{}}
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformImageBuilds(ctx, arg)
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			page.NextPageToken = nextToken(rows[size-1].CreatedAt, rows[size-1].ID)
		}
		for _, r := range rows {
			page.Items = append(page.Items, newPlatformImageBuildView(r))
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformImageBuilds", ResourceType: "custom_image_build",
			Params: map[string]any{"status": f.Statuses, "tenant_id": f.TenantID, "builder_target_id": f.BuilderTargetID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform image builds: %w", err)
	}
	return page, nil
}

// EnterTenantView 记录超级管理员进入某个租户视图（需求文档 §10.2.14）。
func (s *PlatformService) EnterTenantView(ctx context.Context) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanPlatform(p, authz.PlatformEnterTenantView); err != nil {
		return err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "enterTenantView", ResourceType: "tenant", ResourceID: sc.TenantID,
		})
	})
	if err != nil {
		return fmt.Errorf("enter tenant view %s: %w", sc.TenantID, err)
	}
	return nil
}

func pageArgs(pageToken string, pageSize int) (pgtype.Timestamptz, pgtype.Text, int, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.Text{}, 0, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	at, id, err := cursorArgs(cur)
	return at, id, pagination.PageSize(pageSize), err
}

func nextToken(createdAt pgtype.Timestamptz, id string) string {
	return pagination.Encode(pagination.Cursor{CreatedAt: createdAt.Time.UTC().Format(time.RFC3339Nano), ID: id})
}

// likeEscape 转义 LIKE 的通配符，使搜索词按字面匹配（查询中使用 ESCAPE '\'）。
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(s))
}
