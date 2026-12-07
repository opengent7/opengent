package domain

import (
	"errors"
	"reflect"
	"testing"
)

func TestGatewayPluginAvailability(t *testing.T) {
	for _, tc := range []struct {
		kind, platform, tenant string
		ok                     bool
		reason                 string
		err, enable            error
	}{
		{GatewayKindNative, GatewayPluginAllowed, "", true, "", nil, nil},
		{GatewayKindNative, GatewayPluginAllowed, GatewayPluginEnabled, true, "", nil, nil},
		{GatewayKindNative, GatewayPluginAllowed, GatewayPluginDisabled, false, GatewayPluginReasonTenantDisabled, ErrGatewayPluginDisabled, nil},
		{GatewayKindNative, GatewayPluginDenied, "", false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindNative, GatewayPluginDenied, GatewayPluginEnabled, false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindNative, GatewayPluginDenied, GatewayPluginDisabled, false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindExternal, GatewayPluginAllowed, "", false, GatewayPluginReasonTenantDisabled, ErrGatewayPluginDisabled, nil},
		{GatewayKindExternal, GatewayPluginAllowed, GatewayPluginEnabled, true, "", nil, nil},
		{GatewayKindExternal, GatewayPluginAllowed, GatewayPluginDisabled, false, GatewayPluginReasonTenantDisabled, ErrGatewayPluginDisabled, nil},
		{GatewayKindExternal, GatewayPluginDenied, "", false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindExternal, GatewayPluginDenied, GatewayPluginEnabled, false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindExternal, GatewayPluginDenied, GatewayPluginDisabled, false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
		{GatewayKindNative, "", "", false, GatewayPluginReasonPlatformDenied, ErrGatewayPluginNotAllowed, ErrGatewayPluginNotAllowed},
	} {
		s := GatewayPluginState{Kind: tc.kind, PlatformStatus: tc.platform, TenantStatus: tc.tenant}
		ok, reason := s.Available()
		if ok != tc.ok || reason != tc.reason {
			t.Errorf("%+v: available %v %q, want %v %q", s, ok, reason, tc.ok, tc.reason)
		}
		if err := s.CheckAvailable(); !errors.Is(err, tc.err) || (tc.err == nil) != (err == nil) {
			t.Errorf("%+v: CheckAvailable %v, want %v", s, err, tc.err)
		}
		if err := s.CanEnable(); !errors.Is(err, tc.enable) || (tc.enable == nil) != (err == nil) {
			t.Errorf("%+v: CanEnable %v, want %v", s, err, tc.enable)
		}
	}
	if GatewayPluginDefaultStatus(GatewayKindNative) != GatewayPluginEnabled || GatewayPluginDefaultStatus(GatewayKindExternal) != GatewayPluginDisabled {
		t.Fatal("defaults: native enabled, external connectors disabled")
	}
}

func TestEffectiveGatewayCapabilities(t *testing.T) {
	declared := []string{"inference", "health", "models", "accounts.read", "models"}
	verified := []string{"inference", "health", "models", "usage.read"}
	enabled := GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed, TenantStatus: GatewayPluginEnabled}
	got := EffectiveGatewayCapabilities(declared, verified, enabled)
	want := []GatewayCapability{
		{"inference", GatewayCapabilitySupported, ""},
		{"health", GatewayCapabilitySupported, ""},
		{"models", GatewayCapabilitySupported, ""},
		{"accounts.read", GatewayCapabilityUnsupported, GatewayPluginReasonNotVerified},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("enabled: %+v", got)
	}
	for _, tc := range []struct {
		state  GatewayPluginState
		reason string
	}{
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed}, GatewayPluginReasonTenantDisabled},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginDenied, TenantStatus: GatewayPluginEnabled}, GatewayPluginReasonPlatformDenied},
	} {
		got := EffectiveGatewayCapabilities(declared, verified, tc.state)
		for _, c := range got {
			wantReason := tc.reason
			if c.Name == "accounts.read" {
				wantReason = GatewayPluginReasonNotVerified
			}
			if c.Status != GatewayCapabilityUnsupported || c.Reason != wantReason {
				t.Errorf("%+v: %+v", tc.state, c)
			}
		}
		if len(got) != 4 {
			t.Errorf("%+v: %d capabilities", tc.state, len(got))
		}
	}
	if got := EffectiveGatewayCapabilities(nil, verified, enabled); len(got) != 0 {
		t.Fatalf("nothing declared: %+v", got)
	}
}
