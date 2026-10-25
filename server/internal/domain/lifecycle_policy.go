package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// PolicyLevel 是生命周期策略的层级（需求文档 §5.3.6）：平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例。
type PolicyLevel string

// 策略层级，按合并顺序排列。
const (
	// PolicyPlatform 标记平台默认生命周期策略层级。
	PolicyPlatform PolicyLevel = "platform"
	// PolicyTenant 标记租户生命周期策略层级。
	PolicyTenant PolicyLevel = "tenant"
	// PolicyProject 标记项目生命周期策略层级。
	PolicyProject PolicyLevel = "project"
	// PolicyTarget 标记执行目标生命周期策略层级。
	PolicyTarget PolicyLevel = "target"
	// PolicyInstanceClass 标记实例规格生命周期策略层级。
	PolicyInstanceClass PolicyLevel = "instance_class"
	// PolicyInstance 标记单个实例生命周期策略层级。
	PolicyInstance PolicyLevel = "instance"
)

// PolicyLevels 是可以保存策略的层级（平台默认由代码给出）。
var PolicyLevels = []PolicyLevel{PolicyTenant, PolicyProject, PolicyTarget, PolicyInstanceClass, PolicyInstance}

// 存活时间与保持唤醒的取值范围（需求文档 §5.3.1，PRD v1.21）。
const (
	// MinIdleTimeoutMinutes 是启用自动休眠时允许的最小空闲分钟数。
	MinIdleTimeoutMinutes = 10
	// MaxIdleTimeoutMinutes 是自动休眠允许的最大空闲分钟数。
	MaxIdleTimeoutMinutes = 30 * 24 * 60
	// NeverHibernate 表示"不自动休眠"。
	NeverHibernate = 0
	// MaxKeepAwakeHoursCap 是保持唤醒时间的最大小时数。
	MaxKeepAwakeHoursCap = 49
	// DefaultIdleTimeoutMin 是平台默认的自动休眠空闲分钟数。
	DefaultIdleTimeoutMin = 120
)

// 策略校验错误。
var (
	// ErrPolicyIdleTimeout 表示自动休眠时间既非禁用值，也不在允许范围内。
	ErrPolicyIdleTimeout = fmt.Errorf("idle_timeout_minutes must be 0 (never) or between %d and %d", MinIdleTimeoutMinutes, MaxIdleTimeoutMinutes)
	// ErrPolicyKeepAwake 表示保持唤醒时间超出允许范围。
	ErrPolicyKeepAwake = fmt.Errorf("keep_awake_max_hours must be between 1 and %d", MaxKeepAwakeHoursCap)
	// ErrPolicyRange 表示生命周期策略中的数值超出允许范围。
	ErrPolicyRange = errors.New("a lifecycle setting is out of range")
	// ErrPolicyFieldNotHere 表示当前策略层级不允许设置该字段。
	ErrPolicyFieldNotHere = errors.New("this setting cannot be set at this level")
	// ErrPolicyAboveUpper 表示策略值超出上级允许的范围。
	ErrPolicyAboveUpper = errors.New("the value exceeds what the upper levels allow")
	// ErrPolicyNotAdjustable 表示上级策略禁止成员调整空闲超时。
	ErrPolicyNotAdjustable = errors.New("members cannot adjust the idle timeout here")
)

// LifecycleSettings 是一层策略中设置的值；nil 表示该层不设置（继承上一层）。
type LifecycleSettings struct {
	// IdleTimeoutMinutes 是存活时间（空闲超时）；0 表示不自动休眠。
	IdleTimeoutMinutes *int64 `json:"idle_timeout_minutes,omitempty"`
	// MemberAdjustable 表示成员能否调整自己实例的存活时间（不超过上级生效值）。
	MemberAdjustable *bool `json:"member_adjustable,omitempty"`
	// KeepAwakeMaxHours 是成员单次"保持唤醒"的上限（不超过 49 小时）。
	KeepAwakeMaxHours *int64 `json:"keep_awake_max_hours,omitempty"`
	// PendingApprovalHoldMinutes 是待处理的权限确认阻止休眠的最长时间；0 表示不阻止（§5.3.1 条件 3）。
	PendingApprovalHoldMinutes *int64 `json:"pending_approval_hold_minutes,omitempty"`
	// HibernateGraceSeconds 是休眠时的优雅停止时间（§5.3.2 graceful_timeout）。
	HibernateGraceSeconds *int64 `json:"hibernate_grace_seconds,omitempty"`
	// MemberPinAllowed 表示成员能否钉住自己的实例（§5.3.4）。
	MemberPinAllowed *bool `json:"member_pin_allowed,omitempty"`
	// DeletionGraceHours 是删除宽限期（§5.3.5）。
	DeletionGraceHours *int64 `json:"deletion_grace_hours,omitempty"`
	// 长期未用回收（§5.3.4，见 service/reclaim.go）。
	ReclaimAfterDays     *int64  `json:"reclaim_after_days,omitempty"`
	ReclaimNoticeDays    []int64 `json:"reclaim_notice_days,omitempty"`
	SnapshotOnReclaim    *bool   `json:"snapshot_on_reclaim,omitempty"`
	ArchiveRetentionDays *int64  `json:"archive_retention_days,omitempty"`
	// 定时快照（§5.3.7，P1；M5 P1）：间隔 0 表示关闭；只保留最近 SnapshotRetain 份定时快照。
	SnapshotIntervalHours *int64 `json:"snapshot_interval_hours,omitempty"`
	SnapshotRetain        *int64 `json:"snapshot_retain,omitempty"`
}

// ParseLifecycleSettings 解析存储的策略。
func ParseLifecycleSettings(raw []byte) (LifecycleSettings, error) {
	var s LifecycleSettings
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("parse lifecycle settings: %w", err)
	}
	return s, nil
}

// JSON 返回存储用的 JSON。
func (s LifecycleSettings) JSON() []byte {
	raw, _ := json.Marshal(s) // 只含基本类型字段，不会失败
	return raw
}

// lifecycleFields 是全部策略字段名（与 JSON 字段一致）。
var lifecycleFields = []string{
	"idle_timeout_minutes", "member_adjustable", "keep_awake_max_hours", "pending_approval_hold_minutes",
	"hibernate_grace_seconds", "member_pin_allowed", "deletion_grace_hours", "reclaim_after_days",
	"reclaim_notice_days", "snapshot_on_reclaim", "archive_retention_days", "snapshot_interval_hours", "snapshot_retain",
}

// fields 返回已设置的字段名。
func (s LifecycleSettings) fields() []string {
	var out []string
	add := func(set bool, name string) {
		if set {
			out = append(out, name)
		}
	}
	add(s.IdleTimeoutMinutes != nil, "idle_timeout_minutes")
	add(s.MemberAdjustable != nil, "member_adjustable")
	add(s.KeepAwakeMaxHours != nil, "keep_awake_max_hours")
	add(s.PendingApprovalHoldMinutes != nil, "pending_approval_hold_minutes")
	add(s.HibernateGraceSeconds != nil, "hibernate_grace_seconds")
	add(s.MemberPinAllowed != nil, "member_pin_allowed")
	add(s.DeletionGraceHours != nil, "deletion_grace_hours")
	add(s.ReclaimAfterDays != nil, "reclaim_after_days")
	add(s.ReclaimNoticeDays != nil, "reclaim_notice_days")
	add(s.SnapshotOnReclaim != nil, "snapshot_on_reclaim")
	add(s.ArchiveRetentionDays != nil, "archive_retention_days")
	add(s.SnapshotIntervalHours != nil, "snapshot_interval_hours")
	add(s.SnapshotRetain != nil, "snapshot_retain")
	return out
}

func inRange(p *int64, lo, hi int64) bool { return p == nil || (*p >= lo && *p <= hi) }

// Validate 校验取值范围（与层级、写入者无关的部分）。
func (s LifecycleSettings) Validate() error {
	if s.IdleTimeoutMinutes != nil && *s.IdleTimeoutMinutes != NeverHibernate &&
		!inRange(s.IdleTimeoutMinutes, MinIdleTimeoutMinutes, MaxIdleTimeoutMinutes) {
		return ErrPolicyIdleTimeout
	}
	if !inRange(s.KeepAwakeMaxHours, 1, MaxKeepAwakeHoursCap) {
		return ErrPolicyKeepAwake
	}
	if !inRange(s.PendingApprovalHoldMinutes, 0, 7*24*60) || !inRange(s.HibernateGraceSeconds, 10, 600) ||
		!inRange(s.DeletionGraceHours, 0, 30*24) || !inRange(s.ReclaimAfterDays, 1, 3650) ||
		!inRange(s.ArchiveRetentionDays, 1, 3650) || len(s.ReclaimNoticeDays) > 5 ||
		!inRange(s.SnapshotRetain, 1, MaxSnapshotRetain) {
		return ErrPolicyRange
	}
	if s.SnapshotIntervalHours != nil && *s.SnapshotIntervalHours != 0 &&
		!inRange(s.SnapshotIntervalHours, MinSnapshotIntervalHours, MaxSnapshotIntervalHours) {
		return ErrPolicyRange
	}
	for _, d := range s.ReclaimNoticeDays {
		if d < 1 || d > 90 {
			return ErrPolicyRange
		}
	}
	return nil
}

// Lifecycle 是合并后的生效策略。
type Lifecycle struct {
	IdleTimeoutMinutes         int64
	MemberAdjustable           bool
	KeepAwakeMaxHours          int64
	PendingApprovalHoldMinutes int64
	HibernateGraceSeconds      int64
	MemberPinAllowed           bool
	DeletionGraceHours         int64
	ReclaimAfterDays           int64
	ReclaimNoticeDays          []int64
	SnapshotOnReclaim          bool
	ArchiveRetentionDays       int64
	// SnapshotIntervalHours 为 0 表示不做定时快照。
	SnapshotIntervalHours int64
	SnapshotRetain        int64
	// Sources 记录每个字段的值来自哪一层。
	Sources map[string]PolicyLevel
}

// PlatformLifecycleDefaults 是平台默认策略（PRD v1.21）。
func PlatformLifecycleDefaults() Lifecycle {
	l := Lifecycle{
		IdleTimeoutMinutes: DefaultIdleTimeoutMin, MemberAdjustable: true, KeepAwakeMaxHours: MaxKeepAwakeHoursCap,
		PendingApprovalHoldMinutes: 0, HibernateGraceSeconds: 60, MemberPinAllowed: false,
		DeletionGraceHours: int64(DeletionGrace / time.Hour), ReclaimAfterDays: 30, ReclaimNoticeDays: []int64{7, 1},
		SnapshotOnReclaim: true, ArchiveRetentionDays: 30, SnapshotIntervalHours: 0, SnapshotRetain: DefaultSnapshotRetain,
		Sources: map[string]PolicyLevel{},
	}
	for _, f := range lifecycleFields {
		l.Sources[f] = PolicyPlatform
	}
	return l
}

// PolicyLayer 是参与合并的一层策略。Bounded 为 true 表示该层由项目管理员设置，数值不能超过上一层的生效值。
type PolicyLayer struct {
	Level    PolicyLevel
	Settings LifecycleSettings
	Bounded  bool
}

// capIdle 返回不超过上级值的存活时间（上级为"不自动休眠"时不限制）。
func capIdle(v, upper int64) int64 {
	if upper == NeverHibernate {
		return v
	}
	if v == NeverHibernate || v > upper {
		return upper
	}
	return v
}

// MergeLifecycle 按层级顺序合并策略：下层设置的字段覆盖上层。项目管理员设置的层（Bounded）与实例层（成员设置）
// 的存活时间与保持唤醒上限不能超过上级生效值；成员不可调整时实例层的存活时间被忽略。
func MergeLifecycle(layers []PolicyLayer) Lifecycle {
	l := PlatformLifecycleDefaults()
	set := func(field string, level PolicyLevel) { l.Sources[field] = level }
	for _, layer := range layers {
		s, lv := layer.Settings, layer.Level
		bounded := layer.Bounded || lv == PolicyInstance
		if s.IdleTimeoutMinutes != nil && (lv != PolicyInstance || l.MemberAdjustable) {
			v := *s.IdleTimeoutMinutes
			if bounded {
				v = capIdle(v, l.IdleTimeoutMinutes)
			}
			if v != l.IdleTimeoutMinutes || !bounded {
				l.IdleTimeoutMinutes = v
				set("idle_timeout_minutes", lv)
			}
		}
		if lv == PolicyInstance {
			continue // 实例层只有存活时间
		}
		if s.MemberAdjustable != nil {
			v := *s.MemberAdjustable
			if bounded && !l.MemberAdjustable {
				v = false
			}
			if v != l.MemberAdjustable || !bounded {
				l.MemberAdjustable = v
				set("member_adjustable", lv)
			}
		}
		if s.KeepAwakeMaxHours != nil {
			v := *s.KeepAwakeMaxHours
			if bounded {
				v = min(v, l.KeepAwakeMaxHours)
			}
			l.KeepAwakeMaxHours = v
			set("keep_awake_max_hours", lv)
		}
		if layer.Bounded {
			continue // 项目管理员只能设置上面三项
		}
		if s.PendingApprovalHoldMinutes != nil {
			l.PendingApprovalHoldMinutes = *s.PendingApprovalHoldMinutes
			set("pending_approval_hold_minutes", lv)
		}
		if s.HibernateGraceSeconds != nil {
			l.HibernateGraceSeconds = *s.HibernateGraceSeconds
			set("hibernate_grace_seconds", lv)
		}
		if s.MemberPinAllowed != nil {
			l.MemberPinAllowed = *s.MemberPinAllowed
			set("member_pin_allowed", lv)
		}
		if s.DeletionGraceHours != nil {
			l.DeletionGraceHours = *s.DeletionGraceHours
			set("deletion_grace_hours", lv)
		}
		if s.ReclaimAfterDays != nil {
			l.ReclaimAfterDays = *s.ReclaimAfterDays
			set("reclaim_after_days", lv)
		}
		if s.ReclaimNoticeDays != nil {
			l.ReclaimNoticeDays = slices.Clone(s.ReclaimNoticeDays)
			set("reclaim_notice_days", lv)
		}
		if s.SnapshotOnReclaim != nil {
			l.SnapshotOnReclaim = *s.SnapshotOnReclaim
			set("snapshot_on_reclaim", lv)
		}
		if s.ArchiveRetentionDays != nil {
			l.ArchiveRetentionDays = *s.ArchiveRetentionDays
			set("archive_retention_days", lv)
		}
		if s.SnapshotIntervalHours != nil {
			l.SnapshotIntervalHours = *s.SnapshotIntervalHours
			set("snapshot_interval_hours", lv)
		}
		if s.SnapshotRetain != nil {
			l.SnapshotRetain = *s.SnapshotRetain
			set("snapshot_retain", lv)
		}
	}
	return l
}

// PolicyWriter 是写入策略的角色。
type PolicyWriter int

// 写入者。
const (
	// WriterTenantAdmin 表示由租户管理员写入生命周期策略。
	WriterTenantAdmin PolicyWriter = iota
	// WriterProjectAdmin 表示由项目管理员写入生命周期策略。
	WriterProjectAdmin
	// WriterMember 表示由实例成员写入生命周期策略。
	WriterMember
)

// CheckPolicyWrite 校验某个角色能否在该层级写入这些设置。upper 是该层级之上的生效策略：项目管理员的设置与
// 实例层（无论谁写入）的数值不能超过它；租户管理员在租户、项目、目标、规格层可以设置平台范围内的任意值。
func CheckPolicyWrite(w PolicyWriter, level PolicyLevel, s LifecycleSettings, upper Lifecycle) error {
	if err := s.Validate(); err != nil {
		return err
	}
	allowed := map[PolicyWriter][]string{
		WriterProjectAdmin: {"idle_timeout_minutes", "keep_awake_max_hours", "member_adjustable"},
		WriterMember:       {"idle_timeout_minutes"},
	}
	switch {
	case level == PolicyInstance:
		for _, f := range s.fields() {
			if f != "idle_timeout_minutes" {
				return fmt.Errorf("%s: %w", f, ErrPolicyFieldNotHere)
			}
		}
	case w == WriterMember:
		return ErrPolicyFieldNotHere
	case w == WriterProjectAdmin && level != PolicyProject:
		return ErrPolicyFieldNotHere
	}
	if w == WriterTenantAdmin && level != PolicyInstance {
		return nil
	}
	for _, f := range s.fields() {
		if w != WriterTenantAdmin && !slices.Contains(allowed[w], f) {
			return fmt.Errorf("%s: %w", f, ErrPolicyFieldNotHere)
		}
	}
	// 实例层对任何写入者都受"成员可调整"约束（合并时不可调整则忽略实例层），避免写入不生效的值。
	if level == PolicyInstance && s.IdleTimeoutMinutes != nil && !upper.MemberAdjustable {
		return ErrPolicyNotAdjustable
	}
	if s.IdleTimeoutMinutes != nil && capIdle(*s.IdleTimeoutMinutes, upper.IdleTimeoutMinutes) != *s.IdleTimeoutMinutes {
		return fmt.Errorf("idle_timeout_minutes: %w", ErrPolicyAboveUpper)
	}
	if s.KeepAwakeMaxHours != nil && *s.KeepAwakeMaxHours > upper.KeepAwakeMaxHours {
		return fmt.Errorf("keep_awake_max_hours: %w", ErrPolicyAboveUpper)
	}
	if s.MemberAdjustable != nil && *s.MemberAdjustable && !upper.MemberAdjustable {
		return fmt.Errorf("member_adjustable: %w", ErrPolicyAboveUpper)
	}
	return nil
}
