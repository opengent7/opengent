// Package tenant 在 context 中携带当前租户（由租户中间件解析并校验成员关系，AGENTS.md §3.5）。
// service 与 store 一律从这里取 tenant_id，不从请求体读取。
package tenant

import (
	"context"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
)

// Scope 是当前请求的租户与调用者在其中的身份。
type Scope struct {
	TenantID string
	Slug     string
	// Status is the tenant lifecycle status at resolution time.
	Status string
	// Role 是调用者的租户角色；超级管理员不是成员时为空。
	Role string
	// SuperAdmin 表示调用者是超级管理员（以超级管理员身份进入租户视图）。
	SuperAdmin bool
}

// Principal 返回授权判定用的调用者身份。
func (s Scope) Principal(userID string) authz.Principal {
	return authz.Principal{UserID: userID, SuperAdmin: s.SuperAdmin, TenantRole: s.Role}
}

// ActorRole 返回写入审计的角色。
func (s Scope) ActorRole() string {
	if s.SuperAdmin {
		return "super_admin"
	}
	return s.Role
}

type ctxKey struct{}

// With 返回携带租户作用域的 context。
func With(ctx context.Context, s Scope) context.Context { return context.WithValue(ctx, ctxKey{}, s) }

// FromContext 返回当前租户作用域。
func FromContext(ctx context.Context) (Scope, bool) {
	s, ok := ctx.Value(ctxKey{}).(Scope)
	return s, ok
}

// Principal 从 context 中的身份与租户作用域组合出授权主体。
func Principal(ctx context.Context) (authz.Principal, bool) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return authz.Principal{}, false
	}
	s, ok := FromContext(ctx)
	if !ok {
		return authz.Principal{}, false
	}
	return s.Principal(id.UserID), true
}
