package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// TenantService 解析请求的租户并提供租户读写。
type TenantService struct {
	store Store
	audit *audit.Recorder
}

// NewTenantService 创建 TenantService。
func NewTenantService(s Store, rec *audit.Recorder) *TenantService {
	return &TenantService{store: s, audit: rec}
}

// Resolve 按 ID 或 slug 解析租户并校验调用者的成员关系（租户中间件调用）。
// 不是有效成员（且不是超级管理员）时返回 NOT_FOUND；租户停用后只有超级管理员能进入。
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
	if t.Status != "active" && !id.IsSuperAdmin {
		return tenant.Scope{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	}
	return tenant.Scope{TenantID: t.ID, Slug: t.Slug, Role: role, SuperAdmin: id.IsSuperAdmin}, nil
}

// Get 返回当前租户。
func (s *TenantService) Get(ctx context.Context) (sqlc.Tenant, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.Tenant{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return sqlc.Tenant{}, err
	}
	var t sqlc.Tenant
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		t, err = q.GetTenant(ctx, sc.TenantID)
		return err
	})
	if err != nil {
		return sqlc.Tenant{}, fmt.Errorf("get tenant %s: %w", sc.TenantID, err)
	}
	return t, nil
}

// TenantUpdate 是租户的可修改字段；nil 表示不修改。
type TenantUpdate struct {
	Name            *string
	DefaultLocale   *string
	DefaultTimezone *string
}

// Update 修改当前租户（租户管理员）。
func (s *TenantService) Update(ctx context.Context, in TenantUpdate) (sqlc.Tenant, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.Tenant{}, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return sqlc.Tenant{}, err
	}
	arg := sqlc.UpdateTenantParams{ID: sc.TenantID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return sqlc.Tenant{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.DefaultLocale != nil {
		if err := domain.ValidateLocale(*in.DefaultLocale); err != nil {
			return sqlc.Tenant{}, invalidArgument("default_locale", err)
		}
		arg.DefaultLocale, changed["default_locale"] = text(*in.DefaultLocale), *in.DefaultLocale
	}
	if in.DefaultTimezone != nil {
		if err := domain.ValidateTimezone(*in.DefaultTimezone); err != nil {
			return sqlc.Tenant{}, invalidArgument("default_timezone", err)
		}
		arg.DefaultTimezone, changed["default_timezone"] = text(*in.DefaultTimezone), *in.DefaultTimezone
	}
	var t sqlc.Tenant
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if t, err = q.UpdateTenant(ctx, arg); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateTenant", ResourceType: "tenant", ResourceID: sc.TenantID, Params: changed,
		})
	})
	if err != nil {
		return sqlc.Tenant{}, fmt.Errorf("update tenant %s: %w", sc.TenantID, err)
	}
	return t, nil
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

func invalidArgument(field string, err error) error {
	return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": field})
}

func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
