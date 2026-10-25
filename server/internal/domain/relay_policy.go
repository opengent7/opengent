package domain

import (
	"encoding/json"
	"errors"
)

// 公网中继的平台开关（D-080；产品负责人 2026-10-24：已确认的默认行为改为管理员开关，默认值保持原行为）。
//
//   - 确认事项 34/53：谁可以为沙箱目标选择平台入口（platform_entry_chooser）。
//   - 确认事项 49：中继证书在线续期是否需要超级管理员批准（cert_renewal）。
//   - 确认事项 54：修改入口后已有实例的处理（目标级的 platform_entry_migration）。

// 谁可以为沙箱目标选择平台入口。
const (
	// PlatformEntryChooserTenantAdmin：租户管理员在自己的沙箱目标上选择（默认）。
	PlatformEntryChooserTenantAdmin = "tenant_admin"
	// PlatformEntryChooserSuperAdminOnly：只有超级管理员可以修改入口（两个方向都限制）。
	PlatformEntryChooserSuperAdminOnly = "super_admin_only"
	// PlatformEntryChooserByPlan：套餐 allow_relay 的租户管理员可以选择中继；改回直连始终允许（中继带宽由平台承担）。
	PlatformEntryChooserByPlan = "by_plan"
)

// 中继证书的在线续期方式。
const (
	// RelayCertRenewalAuto：收到续期请求的 Gateway 直接签发并写审计（默认）。
	RelayCertRenewalAuto = "auto"
	// RelayCertRenewalManual：登记续期申请，超级管理员批准后，中继下一次请求时签发；批准前中继继续使用当前证书。
	RelayCertRenewalManual = "manual"
)

// RelaySettings 是平台的中继设置（platform_settings.relay）。
type RelaySettings struct {
	PlatformEntryChooser string `json:"platform_entry_chooser"`
	CertRenewal          string `json:"cert_renewal"`
}

// DefaultRelaySettings 返回默认设置（确认时的行为）。
func DefaultRelaySettings() RelaySettings {
	return RelaySettings{PlatformEntryChooser: PlatformEntryChooserTenantAdmin, CertRenewal: RelayCertRenewalAuto}
}

// ErrInvalidRelaySettings 表示中继设置的取值无效。
var ErrInvalidRelaySettings = errors.New("platform_entry_chooser must be tenant_admin, super_admin_only or by_plan; cert_renewal must be auto or manual")

func validChooser(v string) bool {
	switch v {
	case PlatformEntryChooserTenantAdmin, PlatformEntryChooserSuperAdminOnly, PlatformEntryChooserByPlan:
		return true
	}
	return false
}

func validRenewal(v string) bool { return v == RelayCertRenewalAuto || v == RelayCertRenewalManual }

// Validate 校验写入的设置（两项都必须是已知取值）。
func (s RelaySettings) Validate() error {
	if !validChooser(s.PlatformEntryChooser) || !validRenewal(s.CertRenewal) {
		return ErrInvalidRelaySettings
	}
	return nil
}

// ParseRelaySettings 宽松读取保存的设置：JSON 无效、字段缺失或取值无法识别时，该项按默认值（例如新版本写入、旧版本读取）。
func ParseRelaySettings(raw []byte) RelaySettings {
	out := DefaultRelaySettings()
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return out
	}
	if c, ok := v["platform_entry_chooser"].(string); ok && validChooser(c) {
		out.PlatformEntryChooser = c
	}
	if r, ok := v["cert_renewal"].(string); ok && validRenewal(r) {
		out.CertRenewal = r
	}
	return out
}

// 修改平台入口被设置拒绝的原因（PERMISSION_DENIED 的 details.reason）。
var (
	// ErrPlatformEntrySuperAdminOnly 表示只有超级管理员能修改沙箱目标的平台入口。
	ErrPlatformEntrySuperAdminOnly = errors.New("only a super administrator can change the platform entry of sandbox targets")
	// ErrRelayNotInPlan 表示租户套餐不包含公共中继能力。
	ErrRelayNotInPlan = errors.New("the tenant's plan does not allow the public relay")
)

// CheckPlatformEntryChoice 判断调用者能否把沙箱目标的入口从 from 改为 to（新建目标时 from 为空，视为 direct）。入口不变时
// 总是允许；超级管理员总是允许。部署是否配置了中继另行检查。
func (s RelaySettings) CheckPlatformEntryChoice(superAdmin, planAllowsRelay bool, from, to string) error {
	if from == "" {
		from = PlatformEntryDirect
	}
	if to == "" {
		to = PlatformEntryDirect
	}
	if from == to || superAdmin {
		return nil
	}
	switch s.PlatformEntryChooser {
	case PlatformEntryChooserSuperAdminOnly:
		return ErrPlatformEntrySuperAdminOnly
	case PlatformEntryChooserByPlan:
		if to == PlatformEntryRelay && !planAllowsRelay {
			return ErrRelayNotInPlan
		}
	}
	return nil
}

// PlatformEntryEditable 报告调用者能否修改沙箱目标的入口。
func (s RelaySettings) PlatformEntryEditable(superAdmin bool) bool {
	return superAdmin || s.PlatformEntryChooser != PlatformEntryChooserSuperAdminOnly
}

// RelaySelectable 报告调用者能否选择中继入口（不含"部署配置了中继"这一条件）。
func (s RelaySettings) RelaySelectable(superAdmin, planAllowsRelay bool) bool {
	return s.CheckPlatformEntryChoice(superAdmin, planAllowsRelay, PlatformEntryDirect, PlatformEntryRelay) == nil
}

// 修改沙箱目标的平台入口后已有实例的处理（确认事项 54）。
const (
	// PlatformEntryKeepUntilRebuild：已有实例在重建前沿用原入口（默认）。
	PlatformEntryKeepUntilRebuild = "keep_until_rebuild"
	// PlatformEntryRebuildOnNextWake：使用另一个入口的实例下一次启动或唤醒时自动改为重建（先做重建前快照）。
	PlatformEntryRebuildOnNextWake = "rebuild_on_next_wake"
)

// ErrInvalidPlatformEntryMigration 表示取值无效。
var ErrInvalidPlatformEntryMigration = errors.New("platform_entry_migration must be keep_until_rebuild or rebuild_on_next_wake")

// ValidatePlatformEntryMigration 校验修改入口后已有实例的处理（空视为 keep_until_rebuild）。
func ValidatePlatformEntryMigration(v string) error {
	switch v {
	case "", PlatformEntryKeepUntilRebuild, PlatformEntryRebuildOnNextWake:
		return nil
	}
	return ErrInvalidPlatformEntryMigration
}

// PlatformEntryRebuildDue 报告实例的下一次启动 / 唤醒是否应改为重建：目标要求下一次唤醒时重建，且实例的沙箱记录了与目标当前
// 入口不同的入口（没有记录表示还没有沙箱，按目标当前的入口创建即可）。
func PlatformEntryRebuildDue(migration, targetEntry, instanceEntry string) bool {
	if migration != PlatformEntryRebuildOnNextWake || instanceEntry == "" {
		return false
	}
	if targetEntry == "" {
		targetEntry = PlatformEntryDirect
	}
	return instanceEntry != targetEntry
}
