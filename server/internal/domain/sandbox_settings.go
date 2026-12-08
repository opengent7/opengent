package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	// 向上取整到平台固定配比，配额仍按原规格计算。
	SandboxResourceShapeRoundUp = "round_up"
	SandboxResourceShapeReject  = "reject"
)

// 对齐 Vercel API：keepLastSnapshots 1–10；snapshotExpiration 0 永不过期（平台封顶 365 天）。
const (
	MinSandboxSnapshotRetention      = 1
	MaxSandboxSnapshotRetention      = 10
	MaxSandboxSnapshotExpirationDays = 365
)

type SandboxTargetSettings struct {
	// 为 true 时将 Daytona/Vercel 无法确认账号条件的提示视为失败（目标 not_ready）。
	StrictAccountChecks    bool `json:"strict_account_checks"`
	CustomImages           bool `json:"custom_images"`
	SnapshotRetention      int  `json:"snapshot_retention"`
	SnapshotExpirationDays int  `json:"snapshot_expiration_days"`
	// 规格不满足 Vercel 配比（2 GB/vCPU，vCPU 为 1 或偶数）时的处理。
	ResourceShape string `json:"resource_shape"`
}

func DefaultSandboxTargetSettings() SandboxTargetSettings {
	return SandboxTargetSettings{CustomImages: true, SnapshotRetention: 1, ResourceShape: SandboxResourceShapeRoundUp}
}

type SandboxTargetSettingsPatch struct {
	StrictAccountChecks    *bool
	CustomImages           *bool
	SnapshotRetention      *int
	SnapshotExpirationDays *int
	ResourceShape          *string
}

func (p SandboxTargetSettingsPatch) Empty() bool {
	return p.StrictAccountChecks == nil && p.CustomImages == nil && p.SnapshotRetention == nil && p.SnapshotExpirationDays == nil &&
		p.ResourceShape == nil
}

var ErrInvalidSandboxSettings = errors.New("invalid sandbox target settings")

func sandboxVercelOnly(driver string) bool { return driver == SandboxDriverVercel }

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

// 宽松读取已存设置（非法/缺省/越界回退默认，忽略未知键），兼容滚动升级。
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

func jsonInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// 记隐藏列表而非允许列表，确保新增驱动默认可见（已有目标不受影响）。
type SandboxDriverSettings struct {
	Hidden []string `json:"hidden_drivers"`
}

var ErrInvalidSandboxDriverSettings = errors.New("hidden_drivers must list distinct known sandbox drivers (opensandbox, e2b, cubesandbox, space, vercel, daytona)")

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

func (s SandboxDriverSettings) Offered(driver string) bool { return !slices.Contains(s.Hidden, driver) }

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
