package service

import (
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TenantView 是租户及其生效配额（AGENTS.md §3.2：handler 不依赖 store 的行类型）。时间为 UTC；可空的 ID 以空字符串表示没有。
type TenantView struct {
	ID              string
	Slug            string
	Name            string
	Status          string
	PlanID          string
	DefaultLocale   string
	DefaultTimezone string
	// DefaultCustomImageID 是租户默认的自定义镜像（没有时为空）。
	DefaultCustomImageID string
	// DeleteAfter 是删除宽限期的截止时间（没有进入删除时为 nil）。
	DeleteAfter *time.Time
	CreatedAt   time.Time
	Overrides   domain.Quotas
	// Quotas 是套餐默认值叠加租户覆盖后的生效配额。
	Quotas            domain.Quotas
	Branding          domain.Branding
	SecurityPolicy    domain.SecurityPolicy
	MaintenanceWindow *domain.MaintenanceWindow

	// row 是原始行，供 service 内部继续读取其余列（成员配额默认值、镜像策略等），不暴露给 handler。
	row sqlc.Tenant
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
		ID: t.ID, Slug: t.Slug, Name: t.Name, Status: t.Status, PlanID: t.PlanID,
		DefaultLocale: t.DefaultLocale, DefaultTimezone: t.DefaultTimezone,
		DefaultCustomImageID: t.DefaultCustomImageID.String, DeleteAfter: utcTimePtr(t.DeleteAfter), CreatedAt: t.CreatedAt.Time.UTC(),
		Overrides: overrides, Quotas: defaults.Overlay(overrides), Branding: branding, SecurityPolicy: policy, MaintenanceWindow: window,
		row: t,
	}, nil
}

// PlanView 是套餐。DefaultQuotas 已合并默认配额与镜像配额；MaxProjects 为 nil 表示没有设置。
type PlanView struct {
	ID               string
	Key              string
	Name             string
	DefaultQuotas    domain.Quotas
	MaxProjects      *int32
	IsDefault        bool
	AllowSaaSSandbox bool
	SelfService      bool
	AllowRelay       bool
}

func newPlanView(p sqlc.Plan) (PlanView, error) {
	q, err := domain.ParsePlanQuotas(p.DefaultQuotas, p.ImageQuotas)
	if err != nil {
		return PlanView{}, fmt.Errorf("plan %s default quotas: %w", p.ID, err)
	}
	v := PlanView{
		ID: p.ID, Key: p.Key, Name: p.Name, DefaultQuotas: q, IsDefault: p.IsDefault,
		AllowSaaSSandbox: p.AllowSaasSandbox, SelfService: p.SelfService, AllowRelay: p.AllowRelay,
	}
	if p.MaxProjects.Valid {
		n := p.MaxProjects.Int32
		v.MaxProjects = &n
	}
	return v, nil
}

func newPlanViews(rows []sqlc.Plan) ([]PlanView, error) {
	out := make([]PlanView, 0, len(rows))
	for _, r := range rows {
		v, err := newPlanView(r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// SignupRequestView 是注册申请。不包含密码哈希与验证令牌哈希。时间为 UTC；可空的 ID 以空字符串表示没有。
type SignupRequestView struct {
	ID           string
	Email        string
	Name         string
	TenantName   string
	TenantSlug   string
	Status       string
	RejectReason string
	// DecidedBy 是审批人（没有时为空）；TenantID 是批准后创建的租户（没有时为空）。
	DecidedBy  string
	TenantID   string
	CreatedAt  time.Time
	VerifiedAt *time.Time
	DecidedAt  *time.Time
}

func newSignupRequestView(r sqlc.SignupRequest) SignupRequestView {
	return SignupRequestView{
		ID: r.ID, Email: r.Email, Name: r.Name, TenantName: r.TenantName, TenantSlug: r.TenantSlug,
		Status: r.Status, RejectReason: r.RejectReason, DecidedBy: r.DecidedBy.String, TenantID: r.TenantID.String,
		CreatedAt: r.CreatedAt.Time.UTC(), VerifiedAt: utcTimePtr(r.VerifiedAt), DecidedAt: utcTimePtr(r.DecidedAt),
	}
}

// BrandAssetContent 是公开返回的品牌素材内容。
type BrandAssetContent struct {
	ContentType string
	Data        []byte
}
