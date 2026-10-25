// Package domain 定义领域模型与规则（纯 Go，不依赖 HTTP 与数据库，AGENTS.md §3.2）。
package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// 密码长度限制（按字符计）。不要求字符类别组合，长度是主要约束（NIST SP 800-63B）。
const (
	// MinPasswordLength 是密码允许的最少字符数。
	MinPasswordLength = 12
	// MaxPasswordLength 是密码允许的最多字符数。
	MaxPasswordLength = 256
)

// 密码规则错误。
var (
	// ErrPasswordTooShort 表示密码字符数低于安全下限。
	ErrPasswordTooShort = errors.New("password too short")
	// ErrPasswordTooLong 表示密码字符数超过输入上限。
	ErrPasswordTooLong = errors.New("password too long")
	// ErrPasswordUnchanged 表示新密码与当前密码相同。
	ErrPasswordUnchanged = errors.New("new password must differ from the current one")
)

// ValidateNewPassword 校验新密码；current 为空表示不需要与当前密码比较。
func ValidateNewPassword(password, current string) error {
	n := utf8.RuneCountInString(password)
	switch {
	case n < MinPasswordLength:
		return ErrPasswordTooShort
	case n > MaxPasswordLength:
		return ErrPasswordTooLong
	case current != "" && password == current:
		return ErrPasswordUnchanged
	}
	return nil
}

// NormalizeEmail 规范化邮箱：去除首尾空白并转为小写。数据库按 lower(email) 唯一。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// LockedFor 返回账号剩余锁定时长；未锁定时返回 0。
func LockedFor(lockedUntil *time.Time, now time.Time) time.Duration {
	if lockedUntil == nil || !lockedUntil.After(now) {
		return 0
	}
	return lockedUntil.Sub(now)
}

// RefreshReuseIsTheft 判断已吊销的 Refresh Token 再次出现时是否视为泄露。
// 吊销后 grace 时间内的重放视为同一客户端的并发刷新（例如浏览器多个标签页），只拒绝不吊销；
// 超过 grace 则认为令牌被窃取，应吊销整次登录。
func RefreshReuseIsTheft(revokedAt, now time.Time, grace time.Duration) bool {
	return now.Sub(revokedAt) > grace
}
