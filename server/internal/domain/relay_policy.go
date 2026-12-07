package domain

import (
	"encoding/json"
	"errors"
)

const (
	PlatformEntryChooserTenantAdmin    = "tenant_admin"
	PlatformEntryChooserSuperAdminOnly = "super_admin_only"
	// 套餐 allow_relay 可选 relay；切回 direct 始终允许（中继带宽由平台承担）。
	PlatformEntryChooserByPlan = "by_plan"
)

const (
	RelayCertRenewalAuto   = "auto"
	RelayCertRenewalManual = "manual"
)

type RelaySettings struct {
	PlatformEntryChooser string `json:"platform_entry_chooser"`
	CertRenewal          string `json:"cert_renewal"`
}

func DefaultRelaySettings() RelaySettings {
	return RelaySettings{PlatformEntryChooser: PlatformEntryChooserTenantAdmin, CertRenewal: RelayCertRenewalAuto}
}

var ErrInvalidRelaySettings = errors.New("platform_entry_chooser must be tenant_admin, super_admin_only or by_plan; cert_renewal must be auto or manual")

func validChooser(v string) bool {
	switch v {
	case PlatformEntryChooserTenantAdmin, PlatformEntryChooserSuperAdminOnly, PlatformEntryChooserByPlan:
		return true
	}
	return false
}

func validRenewal(v string) bool { return v == RelayCertRenewalAuto || v == RelayCertRenewalManual }

func (s RelaySettings) Validate() error {
	if !validChooser(s.PlatformEntryChooser) || !validRenewal(s.CertRenewal) {
		return ErrInvalidRelaySettings
	}
	return nil
}

// 宽松读取已存设置（无效/缺失/未知取值回退默认值），兼容滚动升级与回退。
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

var (
	ErrPlatformEntrySuperAdminOnly = errors.New("only a super administrator can change the platform entry of sandbox targets")
	ErrRelayNotInPlan              = errors.New("the tenant's plan does not allow the public relay")
)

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

func (s RelaySettings) PlatformEntryEditable(superAdmin bool) bool {
	return superAdmin || s.PlatformEntryChooser != PlatformEntryChooserSuperAdminOnly
}

func (s RelaySettings) RelaySelectable(superAdmin, planAllowsRelay bool) bool {
	return s.CheckPlatformEntryChoice(superAdmin, planAllowsRelay, PlatformEntryDirect, PlatformEntryRelay) == nil
}

const (
	PlatformEntryKeepUntilRebuild  = "keep_until_rebuild"
	PlatformEntryRebuildOnNextWake = "rebuild_on_next_wake"
)

var ErrInvalidPlatformEntryMigration = errors.New("platform_entry_migration must be keep_until_rebuild or rebuild_on_next_wake")

func ValidatePlatformEntryMigration(v string) error {
	switch v {
	case "", PlatformEntryKeepUntilRebuild, PlatformEntryRebuildOnNextWake:
		return nil
	}
	return ErrInvalidPlatformEntryMigration
}

func PlatformEntryRebuildDue(migration, targetEntry, instanceEntry string) bool {
	if migration != PlatformEntryRebuildOnNextWake || instanceEntry == "" {
		return false
	}
	if targetEntry == "" {
		targetEntry = PlatformEntryDirect
	}
	return instanceEntry != targetEntry
}
