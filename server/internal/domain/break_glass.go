package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// 受控访问（Break-glass，需求文档 §3.2、§7.3）的审批方式。
const (
	// BreakGlassNotify 表示紧急访问只通知所有者，无需等待其批准。
	BreakGlassNotify = "notify"
	// BreakGlassOwnerApproval 表示紧急访问需所有者批准后才能生效。
	BreakGlassOwnerApproval = "owner_approval"
)

// 受控访问授权的状态。
const (
	// BreakGlassPending 表示紧急访问等待所有者审批。
	BreakGlassPending = "pending"
	// BreakGlassActive 表示紧急访问授权已生效。
	BreakGlassActive = "active"
	// BreakGlassDenied 表示所有者拒绝了紧急访问请求。
	BreakGlassDenied = "denied"
	// BreakGlassExpired 表示紧急访问授权已到期。
	BreakGlassExpired = "expired"
	// BreakGlassRevoked 表示紧急访问授权已被撤销。
	BreakGlassRevoked = "revoked"
)

// 受控访问的取值范围。
const (
	// BreakGlassMinMinutes 是紧急访问授权的最短分钟数。
	BreakGlassMinMinutes = 15
	// BreakGlassMaxMinutes 是紧急访问授权的最长分钟数。
	BreakGlassMaxMinutes = 240
	// BreakGlassDefaultMinutes 是未指定时采用的紧急访问分钟数。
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
	// ErrInvalidBreakGlassApproval 表示紧急访问审批模式不受支持。
	ErrInvalidBreakGlassApproval = errors.New("break_glass_approval must be notify or owner_approval")
	// ErrBreakGlassReason 表示紧急访问理由不满足字符数限制。
	ErrBreakGlassReason = errors.New("reason must be 10-500 characters")
	// ErrBreakGlassDuration 表示紧急访问分钟数超出允许范围。
	ErrBreakGlassDuration = errors.New("duration_minutes must be between 15 and 240")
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

// 授权的类型：受控访问（管理员）与只读分享（所有者，M6 S1）。
const (
	// GrantKindBreakGlass 标记紧急访问产生的实例授权。
	GrantKindBreakGlass = "break_glass"
	// GrantKindShare 标记所有者分享产生的实例授权。
	GrantKindShare = "share"
)

// 只读分享的取值范围。
const (
	// ShareMaxMinutes 是实例分享授权的最长分钟数。
	ShareMaxMinutes = 7 * 24 * 60
	// ShareDefaultMinutes 是未指定时采用的分享授权分钟数。
	ShareDefaultMinutes = 24 * 60
)

// 只读分享的校验错误。
var (
	// ErrShareNote 表示分享备注超过字符数上限。
	ErrShareNote = errors.New("note must be at most 500 characters")
	// ErrShareDuration 表示分享授权分钟数超出允许范围。
	ErrShareDuration = errors.New("duration_minutes must be between 15 and 10080")
)

// ShareRequest 是所有者发起的只读分享。
type ShareRequest struct {
	GranteeID         string
	Note              string
	DurationMinutes   int
	IncludeFilesystem bool
}

// Normalize 校验并补全分享：备注可选且不超过 500 字；时长为 0 时取 1 天，最长 7 天。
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
