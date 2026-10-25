package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// 沙箱目标创建后可以修改的设置（D-083；用户待确认第 99、121 / 130 / 143、129、140 项）。驱动选项 options 是沙箱的寻址与
// 身份（Vercel 的 team / project / region 等），创建后不能修改（M7-1）；这里的设置只影响之后的校验、调度与沙箱的保留策略，
// 修改后对已有沙箱的影响写在各项说明中。默认值就是确认时的行为，旧数据（没有该列或缺少某项）读取为默认值。

// 资源配比不符时的处理（第 129 项，只用于 vercel）。
const (
	// SandboxResourceShapeRoundUp：向上取整到平台的固定配比（默认，配额仍按规格计算）。
	SandboxResourceShapeRoundUp = "round_up"
	// SandboxResourceShapeReject：不符合固定配比的规格不调度到该目标（NO_CAPACITY）。
	SandboxResourceShapeReject = "reject"
)

// Vercel 快照保留的取值范围（https://vercel.com/docs/rest-api/sandboxes/create-a-named-sandbox-1，2026-10-24：
// keepLastSnapshots.count 为 1–10；snapshotExpiration 以毫秒计、0 为永不过期，接口没有给出上限，平台取 365 天）。
const (
	// MinSandboxSnapshotRetention 是沙箱快照最少保留份数。
	MinSandboxSnapshotRetention = 1
	// MaxSandboxSnapshotRetention 是沙箱快照最多保留份数。
	MaxSandboxSnapshotRetention = 10
	// MaxSandboxSnapshotExpirationDays 是沙箱快照过期时间的最大天数。
	MaxSandboxSnapshotExpirationDays = 365
)

// SandboxTargetSettings 是沙箱目标的可修改设置（取值都已补齐默认值）。
type SandboxTargetSettings struct {
	// StrictAccountChecks 为 true 时，驱动"无法确认账号条件"的提示（Daytona 读不到网络分级、缺少 write:registries，Vercel
	// 读不到套餐）按校验失败处理，目标为 not_ready；默认 false（只提示）。
	StrictAccountChecks bool `json:"strict_account_checks"`
	// CustomImages 为 false 时目标不运行自定义镜像（调度与指定目标创建都不选择它）；默认 true（驱动支持时）。
	CustomImages bool `json:"custom_images"`
	// SnapshotRetention 是 Vercel 持久沙箱保留的最近快照份数（keepLastSnapshots.count，1–10，默认 1）。
	SnapshotRetention int `json:"snapshot_retention"`
	// SnapshotExpirationDays 是 Vercel 快照自最后一次使用起的过期天数（0 = 永不过期，默认；1–365）。
	SnapshotExpirationDays int `json:"snapshot_expiration_days"`
	// ResourceShape 是规格不符合 Vercel 固定配比（每 vCPU 2 GB、vCPU 为 1 或偶数）时的处理（默认 round_up）。
	ResourceShape string `json:"resource_shape"`
}

// DefaultSandboxTargetSettings 返回默认设置（确认时的行为）。
func DefaultSandboxTargetSettings() SandboxTargetSettings {
	return SandboxTargetSettings{CustomImages: true, SnapshotRetention: 1, ResourceShape: SandboxResourceShapeRoundUp}
}

// SandboxTargetSettingsPatch 是一次修改（nil 表示不修改）。
type SandboxTargetSettingsPatch struct {
	StrictAccountChecks    *bool
	CustomImages           *bool
	SnapshotRetention      *int
	SnapshotExpirationDays *int
	ResourceShape          *string
}

// Empty 报告补丁是否没有任何修改。
func (p SandboxTargetSettingsPatch) Empty() bool {
	return p.StrictAccountChecks == nil && p.CustomImages == nil && p.SnapshotRetention == nil && p.SnapshotExpirationDays == nil &&
		p.ResourceShape == nil
}

// ErrInvalidSandboxSettings 表示沙箱目标设置不符合驱动的要求。
var ErrInvalidSandboxSettings = errors.New("invalid sandbox target settings")

// sandboxVercelOnly 报告驱动能否使用 Vercel 专有的设置（快照保留、资源配比）。
func sandboxVercelOnly(driver string) bool { return driver == SandboxDriverVercel }

// Apply 校验并应用补丁：snapshot_retention、snapshot_expiration_days、resource_shape 只用于 vercel。
func (s SandboxTargetSettings) Apply(driver string, p SandboxTargetSettingsPatch) (SandboxTargetSettings, error) {
	if SandboxHostings(driver) == nil {
		return s, ErrInvalidSandboxDriver
	}
	vercelOnly := func(name string) error {
		if !sandboxVercelOnly(driver) {
			return fmt.Errorf("%w: %s is only for vercel targets", ErrInvalidSandboxSettings, name)
		}
		return nil
	}
	if p.StrictAccountChecks != nil {
		s.StrictAccountChecks = *p.StrictAccountChecks
	}
	if p.CustomImages != nil {
		s.CustomImages = *p.CustomImages
	}
	if p.SnapshotRetention != nil {
		if err := vercelOnly("snapshot_retention"); err != nil {
			return s, err
		}
		if v := *p.SnapshotRetention; v < MinSandboxSnapshotRetention || v > MaxSandboxSnapshotRetention {
			return s, fmt.Errorf("%w: snapshot_retention must be between %d and %d", ErrInvalidSandboxSettings,
				MinSandboxSnapshotRetention, MaxSandboxSnapshotRetention)
		}
		s.SnapshotRetention = *p.SnapshotRetention
	}
	if p.SnapshotExpirationDays != nil {
		if err := vercelOnly("snapshot_expiration_days"); err != nil {
			return s, err
		}
		if v := *p.SnapshotExpirationDays; v < 0 || v > MaxSandboxSnapshotExpirationDays {
			return s, fmt.Errorf("%w: snapshot_expiration_days must be 0 (never) or between 1 and %d", ErrInvalidSandboxSettings,
				MaxSandboxSnapshotExpirationDays)
		}
		s.SnapshotExpirationDays = *p.SnapshotExpirationDays
	}
	if p.ResourceShape != nil {
		if err := vercelOnly("resource_shape"); err != nil {
			return s, err
		}
		if !validResourceShape(*p.ResourceShape) {
			return s, fmt.Errorf("%w: resource_shape must be round_up or reject", ErrInvalidSandboxSettings)
		}
		s.ResourceShape = *p.ResourceShape
	}
	return s, nil
}

func validResourceShape(v string) bool {
	return v == SandboxResourceShapeRoundUp || v == SandboxResourceShapeReject
}

// ParseSandboxTargetSettings 宽松读取保存的设置（D-083 第 5 点）：JSON 无效、字段缺失、类型或取值不合法时该项按默认值，
// 未知键忽略（滚动升级中新版本写入、旧版本读取）。
func ParseSandboxTargetSettings(raw []byte) SandboxTargetSettings {
	out := DefaultSandboxTargetSettings()
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return out
	}
	if b, ok := v["strict_account_checks"].(bool); ok {
		out.StrictAccountChecks = b
	}
	if b, ok := v["custom_images"].(bool); ok {
		out.CustomImages = b
	}
	if n, ok := jsonInt(v["snapshot_retention"]); ok && n >= MinSandboxSnapshotRetention && n <= MaxSandboxSnapshotRetention {
		out.SnapshotRetention = n
	}
	if n, ok := jsonInt(v["snapshot_expiration_days"]); ok && n >= 0 && n <= MaxSandboxSnapshotExpirationDays {
		out.SnapshotExpirationDays = n
	}
	if s, ok := v["resource_shape"].(string); ok && validResourceShape(s) {
		out.ResourceShape = s
	}
	return out
}

// jsonInt 读取 JSON 中的整数（float64 且没有小数部分）。
func jsonInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// SandboxDriverSettings 是平台提供哪些沙箱驱动（用户待确认第 119、126 项，超级管理员）：Hidden 中的驱动不出现在驱动列表中，
// 不能用来新建目标；已有目标照常工作（机器详情提示）。默认为空，即提供全部已注册的驱动（确认时的行为）。记录隐藏的驱动而不是
// 提供的驱动：将来新注册的驱动默认提供，与"注册即提供"的确认做法一致。
type SandboxDriverSettings struct {
	Hidden []string `json:"hidden_drivers"`
}

// ErrInvalidSandboxDriverSettings 表示隐藏的驱动不是已知的驱动或有重复。
var ErrInvalidSandboxDriverSettings = errors.New("hidden_drivers must list distinct known sandbox drivers (opensandbox, e2b, vercel, daytona)")

// Validate 校验写入的设置。
func (s SandboxDriverSettings) Validate() error {
	seen := map[string]bool{}
	for _, d := range s.Hidden {
		if SandboxHostings(d) == nil || seen[d] {
			return ErrInvalidSandboxDriverSettings
		}
		seen[d] = true
	}
	return nil
}

// Offered 报告驱动是否提供给新目标。
func (s SandboxDriverSettings) Offered(driver string) bool { return !slices.Contains(s.Hidden, driver) }

// ParseSandboxDriverSettings 宽松读取保存的设置：只保留已知驱动名（去重、排序），其余忽略。
func ParseSandboxDriverSettings(raw []byte) SandboxDriverSettings {
	out := SandboxDriverSettings{Hidden: []string{}}
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return out
	}
	list, _ := v["hidden_drivers"].([]any)
	for _, it := range list {
		if d, ok := it.(string); ok && SandboxHostings(d) != nil && !slices.Contains(out.Hidden, d) {
			out.Hidden = append(out.Hidden, d)
		}
	}
	slices.Sort(out.Hidden)
	return out
}
