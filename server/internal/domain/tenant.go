package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// SupportedLocales 是平台支持的语言（AGENTS.md §5）。
var SupportedLocales = []string{"zh-CN", "en-US"}

// 名称与描述长度限制（按字符计）。
const (
	// MaxNameLength 是资源名称允许的最多字符数。
	MaxNameLength = 100
	// MaxDescriptionLength 是资源说明允许的最多字符数。
	MaxDescriptionLength = 1000
)

// 字段校验错误。
var (
	// ErrInvalidName 表示资源名称为空或超过字符数上限。
	ErrInvalidName = errors.New("name must be 1-100 characters")
	// ErrInvalidDescription 表示资源说明超过字符数上限。
	ErrInvalidDescription = errors.New("description must be at most 1000 characters")
	// ErrInvalidLocale 表示所选语言不受支持。
	ErrInvalidLocale = errors.New("unsupported locale")
	// ErrInvalidTimezone 表示时区名称无法识别。
	ErrInvalidTimezone = errors.New("unknown timezone")
)

// NormalizeName 去除首尾空白并校验长度。
func NormalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 || n > MaxNameLength {
		return "", ErrInvalidName
	}
	return name, nil
}

// ValidateDescription 校验描述长度。
func ValidateDescription(d string) error {
	if utf8.RuneCountInString(d) > MaxDescriptionLength {
		return ErrInvalidDescription
	}
	return nil
}

// ValidateLocale 校验语言是否受支持。
func ValidateLocale(locale string) error {
	for _, l := range SupportedLocales {
		if l == locale {
			return nil
		}
	}
	return ErrInvalidLocale
}

// ValidateTimezone 校验 IANA 时区名。"Local" 依赖服务器环境，不接受。
func ValidateTimezone(tz string) error {
	if tz == "" || tz == "Local" {
		return ErrInvalidTimezone
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return ErrInvalidTimezone
	}
	return nil
}

// 租户状态，与 tenants.status 的 CHECK 约束一致。
const (
	// TenantActive 表示租户可正常使用平台。
	TenantActive = "active"
	// TenantSuspended 表示租户已暂停使用。
	TenantSuspended = "suspended"
	// TenantDeleting 表示租户已进入删除流程。
	TenantDeleting = "deleting"
)

// TenantDeletionCancellable reports whether a tenant is still inside its deletion grace period.
// The caller supplies the clock so the boundary is deterministic in tests and services.
func TenantDeletionCancellable(status string, deleteAfter time.Time, now time.Time) bool {
	return status == TenantDeleting && !deleteAfter.IsZero() && now.Before(deleteAfter)
}

// 租户状态与 slug 错误。
var (
	// ErrInvalidTenantTransition 表示当前租户状态不允许请求的操作。
	ErrInvalidTenantTransition = errors.New("tenant status does not allow this operation")
	// ErrInvalidSlug 表示租户 slug 的长度或字符集不合法。
	ErrInvalidSlug = errors.New("slug must be 2-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	// ErrReservedSlug 表示租户 slug 被平台保留，不能使用。
	ErrReservedSlug = errors.New("slug is reserved")
)

// NextTenantStatus 返回执行停用（suspend）或恢复（resume）后的状态（需求文档 §6.8.2）。
// 只允许 active → suspended 与 suspended → active；删除宽限期（deleting）中的租户只能走删除流程（P1）。
func NextTenantStatus(current, op string) (string, error) {
	switch {
	case op == "suspend" && current == TenantActive:
		return TenantSuspended, nil
	case op == "resume" && current == TenantSuspended:
		return TenantActive, nil
	}
	return "", ErrInvalidTenantTransition
}

// reservedTenantSlugs 会与平台路由或常见子域名冲突。
var reservedTenantSlugs = map[string]bool{
	"admin": true, "api": true, "app": true, "assets": true, "auth": true, "login": true,
	"new": true, "platform": true, "settings": true, "static": true, "www": true,
}

// ValidateTenantSlug 校验租户 slug（与 tenants.slug 的 CHECK 约束一致，另排除保留字）。
func ValidateTenantSlug(slug string) error {
	if len(slug) < 2 || len(slug) > 63 {
		return ErrInvalidSlug
	}
	for i, r := range slug {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '-' && i > 0)
		if !ok {
			return ErrInvalidSlug
		}
	}
	if reservedTenantSlugs[slug] {
		return ErrReservedSlug
	}
	return nil
}
