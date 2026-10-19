package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// 受控访问（Break-glass，需求文档 §3.2、§7.3）的审批方式。
const (
	BreakGlassNotify        = "notify"
	BreakGlassOwnerApproval = "owner_approval"
)

// 受控访问授权的状态。
const (
	BreakGlassPending = "pending"
	BreakGlassActive  = "active"
	BreakGlassDenied  = "denied"
	BreakGlassExpired = "expired"
	BreakGlassRevoked = "revoked"
)

// 受控访问的取值范围。
const (
	BreakGlassMinMinutes     = 15
	BreakGlassMaxMinutes     = 240
	BreakGlassDefaultMinutes = 60
	// BreakGlassApprovalTimeout 是等待所有者审批的时长，超时自动拒绝。
	BreakGlassApprovalTimeout = 30 * time.Minute
)

// BreakGlassScopes 是受控访问会话的 T3 权限范围：只读查看编排状态，可选只读查看文件。
func BreakGlassScopes(includeFilesystem bool) []string {
	if includeFilesystem {
		return []string{"orchestration:read", "filesystem:read"}
	}
	return []string{"orchestration:read"}
}

// 受控访问申请的校验错误。
var (
	ErrInvalidBreakGlassApproval = errors.New("break_glass_approval must be notify or owner_approval")
	ErrBreakGlassReason          = errors.New("reason must be 10-500 characters")
	ErrBreakGlassDuration        = errors.New("duration_minutes must be between 15 and 240")
)

// BreakGlassRequest 是受控访问申请。
type BreakGlassRequest struct {
	Reason            string
	DurationMinutes   int
	IncludeFilesystem bool
}

// Normalize 校验并补全申请：原因去掉首尾空白后 10–500 字；时长为 0 时取默认值。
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

// BreakGlassStart 按审批方式计算新授权的初始状态与时间：仅通知时立即生效，需审批时等待审批到截止时间。
func BreakGlassStart(mode string, minutes int, now time.Time) (status string, deadline, activated, expires *time.Time) {
	if mode == BreakGlassOwnerApproval {
		d := now.Add(BreakGlassApprovalTimeout)
		return BreakGlassPending, &d, nil, nil
	}
	e := now.Add(time.Duration(minutes) * time.Minute)
	return BreakGlassActive, nil, &now, &e
}
