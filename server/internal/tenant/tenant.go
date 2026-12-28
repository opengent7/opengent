package tenant

import (
	"context"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
)

type Scope struct {
	TenantID   string
	Slug       string
	Status     string
	Role       string
	SuperAdmin bool
}

type Resolution struct {
	Scope    Scope
	Err      error
	Resolved bool
}

func (s Scope) Principal(userID string) authz.Principal {
	return authz.Principal{UserID: userID, SuperAdmin: s.SuperAdmin, TenantRole: s.Role}
}

func (s Scope) ActorRole() string {
	if s.SuperAdmin {
		return "super_admin"
	}
	return s.Role
}

type ctxKey struct{}

func With(ctx context.Context, s Scope) context.Context { return context.WithValue(ctx, ctxKey{}, s) }

func FromContext(ctx context.Context) (Scope, bool) {
	s, ok := ctx.Value(ctxKey{}).(Scope)
	return s, ok
}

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
