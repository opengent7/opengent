package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	SandboxUpgradeOnRebuild   = "on_rebuild"
	SandboxUpgradeAutoRebuild = "auto_rebuild"
)

var ErrInvalidSandboxUpgradeApply = errors.New("sandbox_upgrade_apply must be on_rebuild or auto_rebuild")

type SandboxSwitches struct {
	SandboxUpgradeApply string `json:"sandbox_upgrade_apply"`
}

func DefaultSandboxSwitches() SandboxSwitches {
	return SandboxSwitches{SandboxUpgradeApply: SandboxUpgradeOnRebuild}
}

// 滚动升级宽松读取：未知取值回退更保守的 on_rebuild，避免自动触发重建。
func (s SandboxSwitches) normalized() SandboxSwitches {
	switch s.SandboxUpgradeApply {
	case SandboxUpgradeOnRebuild, SandboxUpgradeAutoRebuild:
	default:
		s.SandboxUpgradeApply = SandboxUpgradeOnRebuild
	}
	return s
}

func ValidateSandboxUpgradeApply(v string) error {
	switch v {
	case "", SandboxUpgradeOnRebuild, SandboxUpgradeAutoRebuild:
		return nil
	}
	return ErrInvalidSandboxUpgradeApply
}

type SandboxImage struct {
	Image, RuntimeVersionID               string
	SandboxImage, SandboxRuntimeVersionID string
	PendingRuntime, PendingImage          bool
}

func (s SandboxImage) Stale() bool {
	return s.SandboxImage != "" && (s.SandboxImage != s.Image || s.SandboxRuntimeVersionID != s.RuntimeVersionID)
}

// 仅已有沙箱落后于实例或存在待生效变更时为真；尚未建沙箱时随创建生效，不算待重建。
func (s SandboxImage) UpgradePending() bool {
	return s.Stale() || (s.SandboxImage != "" && (s.PendingRuntime || s.PendingImage))
}

type InstanceEgressWarning struct {
	Code       string    `json:"code"`
	Reason     string    `json:"reason"`
	TargetID   string    `json:"target_id,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

const (
	EgressWarningReasonTightenTimeout = "tighten_timeout"
	EgressWarningReasonMinimalFailed  = "minimal_policy_failed"
)

func MarshalEgressWarning(w InstanceEgressWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	b, _ := json.Marshal(w)
	return b
}

func ParseEgressWarning(raw []byte) (*InstanceEgressWarning, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var w InstanceEgressWarning
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("parse egress_warning: %w", err)
	}
	if w.Code == "" {
		return nil, nil
	}
	return &w, nil
}

const MaxSessionRestartWarningMinutes = 240

var ErrInvalidSandboxInstanceSettings = errors.New("session_restart_warning_minutes must be between 0 and 240")

type SandboxInstanceSettings struct {
	SessionRestartNotifyTenantAdmins bool `json:"session_restart_notify_tenant_admins"`
	SessionRestartWarningMinutes     int  `json:"session_restart_warning_minutes"`
	EgressReapplyOnStartup           bool `json:"egress_reapply_on_startup"`
}

func ParseSandboxInstanceSettings(raw []byte) (SandboxInstanceSettings, error) {
	var s SandboxInstanceSettings
	if len(bytes.TrimSpace(raw)) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return SandboxInstanceSettings{}, fmt.Errorf("parse sandbox instance settings: %w", err)
	}
	if s.SessionRestartWarningMinutes < 0 || s.SessionRestartWarningMinutes > MaxSessionRestartWarningMinutes {
		s.SessionRestartWarningMinutes = 0
	}
	return s, nil
}

func (s SandboxInstanceSettings) Validate() error {
	if s.SessionRestartWarningMinutes < 0 || s.SessionRestartWarningMinutes > MaxSessionRestartWarningMinutes {
		return ErrInvalidSandboxInstanceSettings
	}
	return nil
}

func (s SandboxInstanceSettings) JSON() []byte {
	b, _ := json.Marshal(s)
	return b
}

func (s SandboxInstanceSettings) SessionRestartWarnDue(forced, now time.Time) bool {
	if s.SessionRestartWarningMinutes <= 0 || forced.IsZero() {
		return false
	}
	return !now.Before(forced.Add(-time.Duration(s.SessionRestartWarningMinutes)*time.Minute)) && now.Before(forced)
}
