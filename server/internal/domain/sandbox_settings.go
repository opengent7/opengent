package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	SandboxResourceShapeRoundUp = "round_up"
	SandboxResourceShapeReject  = "reject"
)

const (
	MinSandboxSnapshotRetention      = 1
	MaxSandboxSnapshotRetention      = 10
	MaxSandboxSnapshotExpirationDays = 365
)

type SandboxTargetSettings struct {
	StrictAccountChecks    bool   `json:"strict_account_checks"`
	CustomImages           bool   `json:"custom_images"`
	SnapshotRetention      int    `json:"snapshot_retention"`
	SnapshotExpirationDays int    `json:"snapshot_expiration_days"`
	ResourceShape          string `json:"resource_shape"`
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

func (s SandboxTargetSettings) Apply(driver string, p SandboxTargetSettingsPatch) (SandboxTargetSettings, error) {
	desc, ok := LookupSandboxDriverDescriptor(driver)
	if !ok {
		return s, ErrInvalidSandboxDriver
	}
	requireSnapshotSettings := func(name string) error {
		if !desc.SupportsSnapshotSettings {
			return fmt.Errorf("%w: %s is only for vercel targets", ErrInvalidSandboxSettings, name)
		}
		return nil
	}
	requireResourceShape := func(name string) error {
		if !desc.SupportsResourceShape {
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
		if err := requireSnapshotSettings("snapshot_retention"); err != nil {
			return s, err
		}
		if v := *p.SnapshotRetention; v < MinSandboxSnapshotRetention || v > MaxSandboxSnapshotRetention {
			return s, fmt.Errorf("%w: snapshot_retention must be between %d and %d", ErrInvalidSandboxSettings,
				MinSandboxSnapshotRetention, MaxSandboxSnapshotRetention)
		}
		s.SnapshotRetention = *p.SnapshotRetention
	}
	if p.SnapshotExpirationDays != nil {
		if err := requireSnapshotSettings("snapshot_expiration_days"); err != nil {
			return s, err
		}
		if v := *p.SnapshotExpirationDays; v < 0 || v > MaxSandboxSnapshotExpirationDays {
			return s, fmt.Errorf("%w: snapshot_expiration_days must be 0 (never) or between 1 and %d", ErrInvalidSandboxSettings,
				MaxSandboxSnapshotExpirationDays)
		}
		s.SnapshotExpirationDays = *p.SnapshotExpirationDays
	}
	if p.ResourceShape != nil {
		if err := requireResourceShape("resource_shape"); err != nil {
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
