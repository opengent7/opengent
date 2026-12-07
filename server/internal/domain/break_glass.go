package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	BreakGlassNotify        = "notify"
	BreakGlassOwnerApproval = "owner_approval"
)

const (
	BreakGlassPending = "pending"
	BreakGlassActive  = "active"
	BreakGlassDenied  = "denied"
	BreakGlassExpired = "expired"
	BreakGlassRevoked = "revoked"
)

const (
	BreakGlassMinMinutes      = 15
	BreakGlassMaxMinutes      = 240
	BreakGlassDefaultMinutes  = 60
	BreakGlassApprovalTimeout = 30 * time.Minute
)

func BreakGlassScopes(includeFilesystem bool) []string {
	if includeFilesystem {
		return []string{"orchestration:read", "filesystem:read"}
	}
	return []string{"orchestration:read"}
}

var (
	ErrInvalidBreakGlassApproval = errors.New("break_glass_approval must be notify or owner_approval")
	ErrBreakGlassReason          = errors.New("reason must be 10-500 characters")
	ErrBreakGlassDuration        = errors.New("duration_minutes must be between 15 and 240")
)

type BreakGlassRequest struct {
	Reason            string
	DurationMinutes   int
	IncludeFilesystem bool
}

func (r BreakGlassRequest) Normalize() (BreakGlassRequest, error) {
	r.Reason = strings.TrimSpace(r.Reason)
	if n := utf8.RuneCountInString(r.Reason); n < 10 || n > 500 {
		return r, ErrBreakGlassReason
	}
	if r.DurationMinutes == 0 {
		r.DurationMinutes = BreakGlassDefaultMinutes
	}
	if r.DurationMinutes < BreakGlassMinMinutes || r.DurationMinutes > BreakGlassMaxMinutes {
		return r, ErrBreakGlassDuration
	}
	return r, nil
}

func BreakGlassStart(mode string, minutes int, now time.Time) (status string, deadline, activated, expires *time.Time) {
	if mode == BreakGlassOwnerApproval {
		d := now.Add(BreakGlassApprovalTimeout)
		return BreakGlassPending, &d, nil, nil
	}
	e := now.Add(time.Duration(minutes) * time.Minute)
	return BreakGlassActive, nil, &now, &e
}

const (
	GrantKindBreakGlass = "break_glass"
	GrantKindShare      = "share"
)

const (
	ShareMaxMinutes     = 7 * 24 * 60
	ShareDefaultMinutes = 24 * 60
)

var (
	ErrShareNote     = errors.New("note must be at most 500 characters")
	ErrShareDuration = errors.New("duration_minutes must be between 15 and 10080")
)

type ShareRequest struct {
	GranteeID         string
	Note              string
	DurationMinutes   int
	IncludeFilesystem bool
}

func (r ShareRequest) Normalize() (ShareRequest, error) {
	r.Note = strings.TrimSpace(r.Note)
	r.GranteeID = strings.TrimSpace(r.GranteeID)
	if utf8.RuneCountInString(r.Note) > 500 {
		return r, ErrShareNote
	}
	if r.DurationMinutes == 0 {
		r.DurationMinutes = ShareDefaultMinutes
	}
	if r.DurationMinutes < BreakGlassMinMinutes || r.DurationMinutes > ShareMaxMinutes {
		return r, ErrShareDuration
	}
	return r, nil
}
