package domain

import (
	"errors"
	"slices"
)

const (
	GatewayPluginAllowed = "allowed"
	GatewayPluginDenied  = "denied"

	GatewayPluginEnabled  = "enabled"
	GatewayPluginDisabled = "disabled"
)

// model_gateway_plugins 的固定资源 ID（跨部署一致，不可变更）。
var GatewayPluginIDs = map[string]string{
	GatewayPluginOpenGent:    "mgp_00000000000000000000000001",
	GatewayPluginCLIProxyAPI: "mgp_00000000000000000000000002",
	GatewayPluginNewAPI:      "mgp_00000000000000000000000003",
	GatewayPluginSub2API:     "mgp_00000000000000000000000004",
	GatewayPluginLiteLLM:     "mgp_00000000000000000000000005",
}

// PlatformOnlyGatewayPluginIDs holds fixed IDs for platform-only catalog plugins (D-144).
var PlatformOnlyGatewayPluginIDs = map[string]string{
	GatewayPluginReplay: "mgp_00000000000000000000000099",
}

const (
	GatewayPluginReasonPlatformDenied = "platform_denied"
	GatewayPluginReasonTenantDisabled = "tenant_disabled"
	GatewayPluginReasonNotVerified    = "not_verified"
	GatewayPluginReasonDigestMismatch = "digest_mismatch"
)

const (
	GatewayCapabilitySupported   = "supported"
	GatewayCapabilityUnsupported = "unsupported"
)

var ErrGatewayPluginDisabled = errors.New("model gateway plugin is not enabled for the tenant")

var ErrGatewayPluginNotAllowed = errors.New("model gateway plugin is denied by the platform")

func GatewayPluginDefaultStatus(kind string) string {
	if kind == GatewayKindNative {
		return GatewayPluginEnabled
	}
	return GatewayPluginDisabled
}

type GatewayPluginState struct {
	Kind            string
	PlatformStatus  string
	TenantDefault   string
	TenantStatus    string
	IntegrityFailed bool
}

func (s GatewayPluginState) DefaultStatus() string {
	if ValidGatewayPluginTenantStatus(s.TenantDefault) {
		return s.TenantDefault
	}
	return GatewayPluginDefaultStatus(s.Kind)
}

func (s GatewayPluginState) TenantStatusOrDefault() string {
	if s.TenantStatus == "" {
		return s.DefaultStatus()
	}
	return s.TenantStatus
}

func (s GatewayPluginState) Available() (bool, string) {
	switch {
	case s.IntegrityFailed:
		return false, GatewayPluginReasonDigestMismatch
	case s.PlatformStatus != GatewayPluginAllowed:
		return false, GatewayPluginReasonPlatformDenied
	case s.TenantStatusOrDefault() != GatewayPluginEnabled:
		return false, GatewayPluginReasonTenantDisabled
	}
	return true, ""
}

func (s GatewayPluginState) CheckAvailable() error {
	switch ok, reason := s.Available(); {
	case ok:
		return nil
	case reason == GatewayPluginReasonPlatformDenied || reason == GatewayPluginReasonDigestMismatch:
		return ErrGatewayPluginNotAllowed
	default:
		return ErrGatewayPluginDisabled
	}
}

func (s GatewayPluginState) CanEnable() error {
	if s.PlatformStatus != GatewayPluginAllowed || s.IntegrityFailed {
		return ErrGatewayPluginNotAllowed
	}
	return nil
}

func ValidGatewayPluginTenantStatus(v string) bool {
	return v == GatewayPluginEnabled || v == GatewayPluginDisabled
}

type GatewayCapability struct {
	Name   string
	Status string
	Reason string
}

func EffectiveGatewayCapabilities(declared, verified []string, state GatewayPluginState) []GatewayCapability {
	available, reason := state.Available()
	out := make([]GatewayCapability, 0, len(declared))
	seen := map[string]bool{}
	for _, c := range declared {
		if seen[c] {
			continue
		}
		seen[c] = true
		item := GatewayCapability{Name: c, Status: GatewayCapabilityUnsupported}
		switch {
		case !slices.Contains(verified, c):
			item.Reason = GatewayPluginReasonNotVerified
		case !available:
			item.Reason = reason
		default:
			item.Status = GatewayCapabilitySupported
		}
		out = append(out, item)
	}
	return out
}
