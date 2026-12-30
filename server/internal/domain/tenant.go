package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/pkg/tzcache"
)

var SupportedLocales = []string{"zh-CN", "en-US"}

const (
	MaxNameLength        = 100
	MaxDescriptionLength = 1000
)

var (
	ErrInvalidName        = errors.New("name must be 1-100 characters")
	ErrInvalidDescription = errors.New("description must be at most 1000 characters")
	ErrInvalidLocale      = errors.New("unsupported locale")
	ErrInvalidTimezone    = errors.New("unknown timezone")
)

func NormalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 || n > MaxNameLength {
		return "", ErrInvalidName
	}
	return name, nil
}

func ValidateDescription(d string) error {
	if utf8.RuneCountInString(d) > MaxDescriptionLength {
		return ErrInvalidDescription
	}
	return nil
}

func ValidateLocale(locale string) error {
	for _, l := range SupportedLocales {
		if l == locale {
			return nil
		}
	}
	return ErrInvalidLocale
}

// external: Go time.LoadLocation accepts "Local" (host timezone), which must be rejected for multi-tenant configs.
func ValidateTimezone(tz string) error {
	if tz == "" || tz == "Local" {
		return ErrInvalidTimezone
	}
	if _, err := tzcache.Load(tz); err != nil {
		return ErrInvalidTimezone
	}
	return nil
}

const (
	TenantActive    = "active"
	TenantSuspended = "suspended"
	TenantDeleting  = "deleting"
)

func TenantDeletionCancellable(status string, deleteAfter time.Time, now time.Time) bool {
	return status == TenantDeleting && !deleteAfter.IsZero() && now.Before(deleteAfter)
}

var (
	ErrInvalidTenantTransition = errors.New("tenant status does not allow this operation")
	ErrInvalidSlug             = errors.New("slug must be 2-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	ErrReservedSlug            = errors.New("slug is reserved")
)

func NextTenantStatus(current, op string) (string, error) {
	switch {
	case op == "suspend" && current == TenantActive:
		return TenantSuspended, nil
	case op == "resume" && current == TenantSuspended:
		return TenantActive, nil
	}
	return "", ErrInvalidTenantTransition
}

var reservedTenantSlugs = map[string]bool{
	"admin": true, "api": true, "app": true, "assets": true, "auth": true, "login": true,
	"new": true, "platform": true, "settings": true, "static": true, "www": true,
}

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
