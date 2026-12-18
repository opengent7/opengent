package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// external: Password validation follows NIST SP 800-63B (character length only, no composition rules).
const (
	MinPasswordLength = 12
	MaxPasswordLength = 256
)

var (
	ErrPasswordTooShort  = errors.New("password too short")
	ErrPasswordTooLong   = errors.New("password too long")
	ErrPasswordUnchanged = errors.New("new password must differ from the current one")
)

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

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func LockedFor(lockedUntil *time.Time, now time.Time) time.Duration {
	if lockedUntil == nil || !lockedUntil.After(now) {
		return 0
	}
	return lockedUntil.Sub(now)
}

func RefreshReuseIsTheft(revokedAt, now time.Time, grace time.Duration) bool {
	return now.Sub(revokedAt) > grace
}
