package auth

import (
	"context"
	"strings"
)

type Identity struct {
	UserID             string
	SessionID          string
	Email              string
	IsSuperAdmin       bool
	MustChangePassword bool
	TokenID            string
	Scopes             []string
}

func (id Identity) IsServiceAccount() bool {
	return strings.HasPrefix(id.UserID, "sa_")
}

// 登录会话（TokenID 为空）不受 Scope 限制。
func (id Identity) HasScope(scope string) bool {
	if id.TokenID == "" {
		return true
	}
	for _, s := range id.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

type identityKey struct{}

func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}
