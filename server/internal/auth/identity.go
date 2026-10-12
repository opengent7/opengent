// Package auth 提供认证机制：密码哈希（Argon2id）、Access Token（JWT）、
// Refresh Token 与请求身份（需求文档 §6.2）。登录、刷新等用例编排在 service 层。
package auth

import "context"

// Identity 是已认证的调用者。
type Identity struct {
	UserID             string
	SessionID          string
	Email              string
	IsSuperAdmin       bool
	MustChangePassword bool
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
