package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// 合并优先级递增：平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例。
type PolicyLevel string

const (
	PolicyPlatform      PolicyLevel = "platform"
	PolicyTenant        PolicyLevel = "tenant"
	PolicyProject       PolicyLevel = "project"
	PolicyTarget        PolicyLevel = "target"
	PolicyInstanceClass PolicyLevel = "instance_class"
	PolicyInstance      PolicyLevel = "instance"
)

var PolicyLevels = []PolicyLevel{PolicyTenant, PolicyProject, PolicyTarget, PolicyInstanceClass, PolicyInstance}

const (
	MinIdleTimeoutMinutes = 10
	MaxIdleTimeoutMinutes = 30 * 24 * 60
	NeverHibernate        = 0
	MaxKeepAwakeHoursCap  = 49
	DefaultIdleTimeoutMin = 120
)

var (
	ErrPolicyIdleTimeout   = fmt.Errorf("idle_timeout_minutes must be 0 (never) or between %d and %d", MinIdleTimeoutMinutes, MaxIdleTimeoutMinutes)
	ErrPolicyKeepAwake     = fmt.Errorf("keep_awake_max_hours must be between 1 and %d", MaxKeepAwakeHoursCap)
	ErrPolicyRange         = errors.New("a lifecycle setting is out of range")
	ErrPolicyFieldNotHere  = errors.New("this setting cannot be set at this level")
	ErrPolicyAboveUpper    = errors.New("the value exceeds what the upper levels allow")
	ErrPolicyNotAdjustable = errors.New("members cannot adjust the idle timeout here")
)

type LifecycleSettings struct {
	IdleTimeoutMinutes         *int64  `json:"idle_timeout_minutes,omitempty"`
	MemberAdjustable           *bool   `json:"member_adjustable,omitempty"`
	KeepAwakeMaxHours          *int64  `json:"keep_awake_max_hours,omitempty"`
	PendingApprovalHoldMinutes *int64  `json:"pending_approval_hold_minutes,omitempty"`
	HibernateGraceSeconds      *int64  `json:"hibernate_grace_seconds,omitempty"`
	MemberPinAllowed           *bool   `json:"member_pin_allowed,omitempty"`
	DeletionGraceHours         *int64  `json:"deletion_grace_hours,omitempty"`
	ReclaimAfterDays           *int64  `json:"reclaim_after_days,omitempty"`
	ReclaimNoticeDays          []int64 `json:"reclaim_notice_days,omitempty"`
	SnapshotOnReclaim          *bool   `json:"snapshot_on_reclaim,omitempty"`
	ArchiveRetentionDays       *int64  `json:"archive_retention_days,omitempty"`
	SnapshotIntervalHours      *int64  `json:"snapshot_interval_hours,omitempty"`
	SnapshotRetain             *int64  `json:"snapshot_retain,omitempty"`
}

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

func (s LifecycleSettings) JSON() []byte {
	raw, _ := json.Marshal(s)
	return raw
}

var lifecycleFields = []string{
	"idle_timeout_minutes", "member_adjustable", "keep_awake_max_hours", "pending_approval_hold_minutes",
	"hibernate_grace_seconds", "member_pin_allowed", "deletion_grace_hours", "reclaim_after_days",
	"reclaim_notice_days", "snapshot_on_reclaim", "archive_retention_days", "snapshot_interval_hours", "snapshot_retain",
}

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
	SnapshotIntervalHours      int64
	SnapshotRetain             int64
	Sources                    map[string]PolicyLevel
}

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

// Bounded 为真时（项目管理员设置）仅可覆盖三项且不得宽松于上级。
type PolicyLayer struct {
	Level    PolicyLevel
	Settings LifecycleSettings
	Bounded  bool
}

func capIdle(v, upper int64) int64 {
	if upper == NeverHibernate {
		return v
	}
	if v == NeverHibernate || v > upper {
		return upper
	}
	return v
}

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
			continue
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
			continue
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

type PolicyWriter int

const (
	WriterTenantAdmin PolicyWriter = iota
	WriterProjectAdmin
	WriterMember
)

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
	// 无论写入者是谁，!MemberAdjustable 时禁止写实例层（合并时会静默忽略）。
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
