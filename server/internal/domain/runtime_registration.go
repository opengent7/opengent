package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	RuntimeAutoPromoteManual     = "manual"
	RuntimeAutoPromoteOnVerified = "on_verified"

	RuntimeManifestSourceManual      = "manual"
	RuntimeManifestSourceImageLabels = "image_labels"
	RuntimeManifestSourceManifest    = "manifest"
	RuntimeManifestSourceBootstrap   = "bootstrap"

	// D-144 M2: Four-state verification coverage & required-gate identifiers.
	RuntimeGateSelfCheck = "selfcheck"
	RuntimeGateB         = "gate_b"

	GateCoveragePassed  = "passed"
	GateCoverageFailed  = "failed"
	GateCoverageNotRun  = "not_run"
	GateCoverageBlocked = "blocked"
)

var (
	ErrInvalidRuntimeAutoPromote       = errors.New("auto_promote must be manual or on_verified")
	ErrInvalidRuntimePromotionRequires = errors.New("promotion_requires must be a non-empty subset of [selfcheck, gate_b]")
)

// RuntimeVerificationCoverage records independent four-state verdicts for Gate A (selfcheck)
// and Gate B (deterministic replay scenario) per D-144.
type RuntimeVerificationCoverage struct {
	SelfCheck string `json:"selfcheck"`
	GateB     string `json:"gate_b"`
}

func DefaultPromotionRequires() []string {
	return []string{RuntimeGateSelfCheck, RuntimeGateB}
}

func NormalizePromotionRequires(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, ErrInvalidRuntimePromotionRequires
	}
	out := make([]string, 0, len(in))
	for _, g := range in {
		if g != RuntimeGateSelfCheck && g != RuntimeGateB {
			return nil, ErrInvalidRuntimePromotionRequires
		}
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out, nil
}

// EvaluateRuntimePromotionGates is the SINGLE unified required-gate evaluator (D-144)
// shared by auto-promotion, manual default selection, and runtime rollout creation.
// Historical D-070 reports without an explicit coverage object map legacyStatus=="passed"
// to {selfcheck: passed, gate_b: not_run}. Neither not_run nor blocked ever satisfies a gate.
func EvaluateRuntimePromotionGates(coverage *RuntimeVerificationCoverage, legacyStatus string, required []string) (bool, string) {
	if len(required) == 0 {
		required = DefaultPromotionRequires()
	}
	eff := RuntimeVerificationCoverage{
		SelfCheck: GateCoverageFailed,
		GateB:     GateCoverageNotRun,
	}
	if coverage != nil {
		if coverage.SelfCheck != "" {
			eff.SelfCheck = coverage.SelfCheck
		}
		if coverage.GateB != "" {
			eff.GateB = coverage.GateB
		}
	} else if legacyStatus == GateCoveragePassed {
		eff.SelfCheck = GateCoveragePassed
	}
	for _, gate := range required {
		switch gate {
		case RuntimeGateSelfCheck:
			if eff.SelfCheck != GateCoveragePassed {
				return false, fmt.Sprintf("required gate selfcheck is %s (must be passed)", eff.SelfCheck)
			}
		case RuntimeGateB:
			if eff.GateB != GateCoveragePassed {
				return false, fmt.Sprintf("required gate gate_b is %s (must be passed)", eff.GateB)
			}
		default:
			return false, fmt.Sprintf("unknown required gate %q", gate)
		}
	}
	return true, ""
}

// RuntimeRegistrationSettings 控制新登记 Runtime 版本的自动验证与默认版本晋升策略（D-131 / D-144）。
// AutoPromote 默认保持 manual；M2 K8s + Docker 连续 5 次验收通过后 PromotionRequires 默认切换为 ["selfcheck", "gate_b"]，
// 仍支持显式配置为 ["selfcheck"] 兼容历史 D-070 报告或未内置 og-gate-b-step 的旧镜像。
type RuntimeRegistrationSettings struct {
	AutoVerifyOnRegister bool     `json:"auto_verify_on_register"`
	AutoPromote          string   `json:"auto_promote"`
	PromotionRequires    []string `json:"promotion_requires,omitempty"`
}

func DefaultRuntimeRegistrationSettings() RuntimeRegistrationSettings {
	return RuntimeRegistrationSettings{
		AutoVerifyOnRegister: true,
		AutoPromote:          RuntimeAutoPromoteManual,
		PromotionRequires:    DefaultPromotionRequires(),
	}
}

func (s RuntimeRegistrationSettings) EffectivePromotionRequires() []string {
	if len(s.PromotionRequires) == 0 {
		return DefaultPromotionRequires()
	}
	return slices.Clone(s.PromotionRequires)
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
	if len(s.PromotionRequires) == 0 {
		s.PromotionRequires = DefaultPromotionRequires()
	} else if norm, err := NormalizePromotionRequires(s.PromotionRequires); err == nil {
		s.PromotionRequires = norm
	} else {
		s.PromotionRequires = DefaultPromotionRequires()
	}
	return s, nil
}

func (s RuntimeRegistrationSettings) Validate() error {
	if s.AutoPromote != RuntimeAutoPromoteManual && s.AutoPromote != RuntimeAutoPromoteOnVerified {
		return ErrInvalidRuntimeAutoPromote
	}
	if len(s.PromotionRequires) > 0 {
		if _, err := NormalizePromotionRequires(s.PromotionRequires); err != nil {
			return err
		}
	}
	return nil
}

func (s RuntimeRegistrationSettings) JSON() []byte {
	if len(s.PromotionRequires) == 0 {
		s.PromotionRequires = DefaultPromotionRequires()
	}
	raw, _ := json.Marshal(s)
	return raw
}

type RuntimeRegistrationSettingsUpdate struct {
	AutoVerifyOnRegister *bool
	AutoPromote          *string
	PromotionRequires    *[]string
}

func (u RuntimeRegistrationSettingsUpdate) Apply(cur RuntimeRegistrationSettings) RuntimeRegistrationSettings {
	out := cur
	out.PromotionRequires = cur.EffectivePromotionRequires()
	if u.AutoVerifyOnRegister != nil {
		out.AutoVerifyOnRegister = *u.AutoVerifyOnRegister
	}
	if u.AutoPromote != nil {
		out.AutoPromote = *u.AutoPromote
	}
	if u.PromotionRequires != nil {
		out.PromotionRequires = slices.Clone(*u.PromotionRequires)
	}
	return out
}
