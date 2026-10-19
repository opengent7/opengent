// Package auth 提供认证机制：密码哈希（Argon2id）、Access Token（JWT）、
// Refresh Token 与请求身份（需求文档 §6.2）。登录、刷新等用例编排在 service 层。
package auth

import (
	"context"
	"strings"
)

// Identity 是已认证的调用者。
type Identity struct {
	UserID             string
	SessionID          string
	Email              string
	IsSuperAdmin       bool
	MustChangePassword bool
	// TokenID 非空表示经个人 API Token 认证（M5 A1），Scopes 是该 Token 的权限范围（read / write）。
	TokenID string
	Scopes  []string
}

// IsServiceAccount 报告调用者是否为服务账号（经服务账号的 API Key 认证，M5 A2）。服务账号对应的用户记录 ID 以 sa_ 开头。
func (id Identity) IsServiceAccount() bool {
	return strings.HasPrefix(id.UserID, "sa_")
}

// HasScope 报告经 API Token 认证的调用者是否有该范围；登录会话不受范围限制。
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

// WithIdentity 返回携带调用者身份的 context。
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// FromContext 返回调用者身份；未认证时 ok 为 false。
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}
