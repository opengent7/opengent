package domain

import (
	"encoding/json"
	"errors"
	"fmt"
)

const (
	RuntimeAutoPromoteManual     = "manual"
	RuntimeAutoPromoteOnVerified = "on_verified"

	RuntimeManifestSourceManual      = "manual"
	RuntimeManifestSourceImageLabels = "image_labels"
	RuntimeManifestSourceManifest    = "manifest"
	RuntimeManifestSourceBootstrap   = "bootstrap"
)

var ErrInvalidRuntimeAutoPromote = errors.New("auto_promote must be manual or on_verified")

// RuntimeRegistrationSettings 控制新登记 Runtime 版本的自动验证与默认版本晋升策略（D-131）。
// AutoPromote 默认保持 manual，防止未经人工确认自动切换全平台默认 Runtime。
type RuntimeRegistrationSettings struct {
	AutoVerifyOnRegister bool   `json:"auto_verify_on_register"`
	AutoPromote          string `json:"auto_promote"`
}

func DefaultRuntimeRegistrationSettings() RuntimeRegistrationSettings {
	return RuntimeRegistrationSettings{
		AutoVerifyOnRegister: true,
		AutoPromote:          RuntimeAutoPromoteManual,
	}
}

func ParseRuntimeRegistrationSettings(raw []byte) (RuntimeRegistrationSettings, error) {
	s := DefaultRuntimeRegistrationSettings()
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("parse runtime registration settings: %w", err)
	}
	if s.AutoPromote == "" {
		s.AutoPromote = RuntimeAutoPromoteManual
	}
	if s.AutoPromote != RuntimeAutoPromoteManual && s.AutoPromote != RuntimeAutoPromoteOnVerified {
		s.AutoPromote = RuntimeAutoPromoteManual
	}
	return s, nil
}

func (s RuntimeRegistrationSettings) Validate() error {
	if s.AutoPromote != RuntimeAutoPromoteManual && s.AutoPromote != RuntimeAutoPromoteOnVerified {
		return ErrInvalidRuntimeAutoPromote
	}
	return nil
}

func (s RuntimeRegistrationSettings) JSON() []byte {
	raw, _ := json.Marshal(s)
	return raw
}

type RuntimeRegistrationSettingsUpdate struct {
	AutoVerifyOnRegister *bool
	AutoPromote          *string
}

func (u RuntimeRegistrationSettingsUpdate) Apply(cur RuntimeRegistrationSettings) RuntimeRegistrationSettings {
	out := cur
	if u.AutoVerifyOnRegister != nil {
		out.AutoVerifyOnRegister = *u.AutoVerifyOnRegister
	}
	if u.AutoPromote != nil {
		out.AutoPromote = *u.AutoPromote
	}
	return out
}
