package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// MeService 提供当前用户视图。
type MeService struct {
	store Store
}

// NewMeService 创建 MeService。
func NewMeService(s Store) *MeService { return &MeService{store: s} }

// TenantMembership 是用户在某个租户中的成员身份。
type TenantMembership struct {
	TenantID     string
	TenantSlug   string
	TenantName   string
	TenantStatus string
	Role         string
}

// Me 是当前用户及其所属租户。
type Me struct {
	User    sqlc.User
	Tenants []TenantMembership
}

// Get 返回当前用户与其有效的租户成员身份。在用户作用域内查询，RLS 只放行本人的成员关系。
func (s *MeService) Get(ctx context.Context, id auth.Identity) (*Me, error) {
	var me Me
	err := s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		var err error
		if me.User, err = q.GetUser(ctx, id.UserID); err != nil {
			return err
		}
		rows, err := q.ListMembershipsForUser(ctx, id.UserID)
		if err != nil {
			return err
		}
		me.Tenants = make([]TenantMembership, 0, len(rows))
		for _, r := range rows {
			if r.Status != "active" {
				continue
			}
			me.Tenants = append(me.Tenants, TenantMembership{
				TenantID: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName,
				TenantStatus: r.TenantStatus, Role: r.Role,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load me %s: %w", id.UserID, err)
	}
	return &me, nil
}
