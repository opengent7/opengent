package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// 沙箱实例的管理开关（D-084；产品负责人 2026-10-24 确认第 106、117、137、145 项）：已确认的做法是默认值，有合理替代做法
// 的条目做成开关。租户开关保存在安全策略中（tenants.security_policy，与 RuntimeSwitches 并列），平台开关保存在
// platform_settings.sandbox_instance。

// ---------- 第 145 项：沙箱目标上 :upgrade 的生效方式（租户策略） ----------

const (
	// SandboxUpgradeOnRebuild 表示沙箱目标上的实例换了 Runtime 版本或镜像后，沙箱继续运行原镜像，直到成员或管理员 :rebuild
	// （默认，第 145 项的现状）；实例详情与接口提示"待重建后生效"。
	SandboxUpgradeOnRebuild = "on_rebuild"
	// SandboxUpgradeAutoRebuild 表示有待生效的 Runtime 版本或镜像变更的沙箱实例在下一次启动（含唤醒、:upgrade 引起的重启）时
	// 改走受保护的重建：先做重建前快照，再删除沙箱、以新镜像新建并恢复（与 platform_entry_migration=rebuild_on_next_wake 相同）。
	SandboxUpgradeAutoRebuild = "auto_rebuild"
)

// ErrInvalidSandboxUpgradeApply 表示取值无效。
var ErrInvalidSandboxUpgradeApply = errors.New("sandbox_upgrade_apply must be on_rebuild or auto_rebuild")

// SandboxSwitches 是租户安全策略中沙箱实例的可选行为。空值表示默认值（旧版本保存的策略没有这些键）。
type SandboxSwitches struct {
	SandboxUpgradeApply string `json:"sandbox_upgrade_apply"`
}

// DefaultSandboxSwitches 是未设置时的取值：与开关出现之前的行为相同。
func DefaultSandboxSwitches() SandboxSwitches {
	return SandboxSwitches{SandboxUpgradeApply: SandboxUpgradeOnRebuild}
}

// normalized 规范化已保存的取值（读取时不报错，与 RuntimeSwitches.lenient 相同）：缺少的键取默认值；不认识的取值按
// on_rebuild 处理——它不会自动发起任何改动数据的操作，是更保守的一方。
func (s SandboxSwitches) normalized() SandboxSwitches {
	switch s.SandboxUpgradeApply {
	case SandboxUpgradeOnRebuild, SandboxUpgradeAutoRebuild:
	default:
		s.SandboxUpgradeApply = SandboxUpgradeOnRebuild
	}
	return s
}

// ValidateSandboxUpgradeApply 校验 API 输入（空值表示默认值）。
func ValidateSandboxUpgradeApply(v string) error {
	switch v {
	case "", SandboxUpgradeOnRebuild, SandboxUpgradeAutoRebuild:
		return nil
	}
	return ErrInvalidSandboxUpgradeApply
}

// SandboxImage 是判断"沙箱实际运行的镜像是否落后于实例记录"需要的实例字段（第 145 项）。
type SandboxImage struct {
	// Image / RuntimeVersionID 是实例记录的镜像与 Runtime 版本（:upgrade 在下一次启动时写入）。
	Image, RuntimeVersionID string
	// SandboxImage / SandboxRuntimeVersionID 是当前沙箱创建时的镜像与 Runtime 版本；为空表示还没有沙箱（或记录已清空，
	// 下一个沙箱按实例记录创建）。
	SandboxImage, SandboxRuntimeVersionID string
	// PendingRuntime / PendingImage 表示还有待生效的变更（尚未写入实例记录）。
	PendingRuntime, PendingImage bool
}

// Stale 报告沙箱运行的镜像或 Runtime 版本与实例记录不同（变更已写入实例记录，但沙箱是在那之前创建的）。
func (s SandboxImage) Stale() bool {
	return s.SandboxImage != "" && (s.SandboxImage != s.Image || s.SandboxRuntimeVersionID != s.RuntimeVersionID)
}

// UpgradePending 报告这台沙箱上有尚未实际运行的 Runtime 版本或镜像变更：沙箱已落后于实例记录，或已有沙箱而还有待生效的
// 变更（下一次启动只恢复沙箱，变更不会实际运行）。还没有沙箱时变更随创建生效，不算待重建。
func (s SandboxImage) UpgradePending() bool {
	return s.Stale() || (s.SandboxImage != "" && (s.PendingRuntime || s.PendingImage))
}

// ---------- 第 117 项：保存在实例上的出站策略警告 ----------

// InstanceEgressWarning 是保存在实例上的最近一次出站策略警告（agent_instances.egress_warning）：离线的客户端与不能读审计的
// 角色也能看到原因。策略重新下发成功时清除。Code 为 egress_policy_fallback / egress_policy_unenforced；Reason 见
// EgressWarningReason*。
type InstanceEgressWarning struct {
	Code       string    `json:"code"`
	Reason     string    `json:"reason"`
	TargetID   string    `json:"target_id,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// 出站策略警告的原因。
const (
	// EgressWarningReasonTightenTimeout：收紧后的策略在期限（60 秒）内没能下发，已改为只放行平台地址。
	EgressWarningReasonTightenTimeout = "tighten_timeout"
	// EgressWarningReasonMinimalFailed：只放行平台地址的最小策略也没能下发，实例已被停止。
	EgressWarningReasonMinimalFailed = "minimal_policy_failed"
)

// MarshalEgressWarning 返回 egress_warning 的 JSON（时间为 UTC）。
func MarshalEgressWarning(w InstanceEgressWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	b, _ := json.Marshal(w) // 只含字符串与时间，不会失败
	return b
}

// ParseEgressWarning 解析 egress_warning；为空或没有代码时返回 nil（忽略未知键）。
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

// ---------- 第 106、137 项：平台的沙箱实例设置 ----------

// MaxSessionRestartWarningMinutes 是强制重启提前提醒的上限（分钟）。
const MaxSessionRestartWarningMinutes = 240

// ErrInvalidSandboxInstanceSettings 表示平台的沙箱实例设置取值无效。
var ErrInvalidSandboxInstanceSettings = errors.New("session_restart_warning_minutes must be between 0 and 240")

// SandboxInstanceSettings 是平台的沙箱实例设置（platform_settings.sandbox_instance，超级管理员）。零值即默认值，与开关
// 出现之前的行为相同。
type SandboxInstanceSettings struct {
	// SessionRestartNotifyTenantAdmins：会话上限前的强制重启除了通知所有者，也通知租户管理员（默认否，第 137 项）。
	SessionRestartNotifyTenantAdmins bool `json:"session_restart_notify_tenant_admins"`
	// SessionRestartWarningMinutes：强制重启前多少分钟提前提醒所有者（0 为不提醒，默认，第 137 项）。
	SessionRestartWarningMinutes int `json:"session_restart_warning_minutes"`
	// EgressReapplyOnStartup：控制面启动后对 tunnel 方式沙箱目标上运行中的实例重新下发出站规则一次（默认否，第 106 项）。
	EgressReapplyOnStartup bool `json:"egress_reapply_on_startup"`
}

// ParseSandboxInstanceSettings 读取已保存的设置：忽略未知键；超出范围的提醒时间按不提醒处理；空输入为默认值。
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

// Validate 校验 API 输入。
func (s SandboxInstanceSettings) Validate() error {
	if s.SessionRestartWarningMinutes < 0 || s.SessionRestartWarningMinutes > MaxSessionRestartWarningMinutes {
		return ErrInvalidSandboxInstanceSettings
	}
	return nil
}

// JSON 返回存储用的 JSON。
func (s SandboxInstanceSettings) JSON() []byte {
	b, _ := json.Marshal(s) // 只含基本类型，不会失败
	return b
}

// SessionRestartWarnDue 报告现在是否应提前提醒所有者即将强制重启（第 137 项）：设置了提醒时间、强制时间已知，且现在处于
// [强制时间 − 提醒时间, 强制时间) 之内。到了强制时间由强制重启本身通知。
func (s SandboxInstanceSettings) SessionRestartWarnDue(forced, now time.Time) bool {
	if s.SessionRestartWarningMinutes <= 0 || forced.IsZero() {
		return false
	}
	return !now.Before(forced.Add(-time.Duration(s.SessionRestartWarningMinutes)*time.Minute)) && now.Before(forced)
}
