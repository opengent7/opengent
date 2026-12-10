package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestBrandingNormalize(t *testing.T) {
	for _, tc := range []struct {
		in      Branding
		want    Branding
		wantErr error
	}{
		{in: Branding{}, want: Branding{}},
		{in: Branding{DisplayName: "  Acme  ", PrimaryColor: "#4F46E5"}, want: Branding{DisplayName: "Acme", PrimaryColor: "#4f46e5"}},
		{in: Branding{PrimaryColor: "red"}, wantErr: ErrInvalidPrimaryColor},
		{in: Branding{PrimaryColor: "#fff"}, wantErr: ErrInvalidPrimaryColor},
		{in: Branding{DisplayName: strings.Repeat("名", MaxNameLength+1)}, wantErr: ErrInvalidDisplayName},
	} {
		got, err := tc.in.Normalize()
		if !errors.Is(err, tc.wantErr) || (err == nil && got != tc.want) {
			t.Errorf("Normalize(%+v) = %+v, %v; want %+v, %v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
	if ids := (Branding{LogoDarkAssetID: "ast_1"}).AssetIDs(); len(ids) != 1 || ids[0] != "ast_1" {
		t.Errorf("AssetIDs: %v", ids)
	}
}

func TestSecurityPolicy(t *testing.T) {
	for raw, want := range map[string]SecurityPolicy{
		"":                                    DefaultSecurityPolicy(),
		"{}":                                  DefaultSecurityPolicy(),
		`{"min_sandbox_level":"gvisor"}`:      {MinSandboxLevel: "gvisor", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify, InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: 90},
		`{"allow_member_capabilities":false}`: {MinSandboxLevel: "standard", AllowMemberCapabilities: false, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify, InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: 90},
		`{"allow_direct_model_keys":false}`:   {MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: false, BreakGlassApproval: BreakGlassNotify, InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: 90},
		`{"instance_model_gateway":false}`:    {MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify, InstanceModelGateway: false, ModelVirtualKeyMaxTTLDays: 90},
		`{"break_glass_approval":"owner_approval"}`: {
			MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassOwnerApproval,
			InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: 90,
		},
		`{"allow_model_virtual_keys":true,"model_virtual_key_max_ttl_days":30}`: {
			MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify,
			InstanceModelGateway: true, AllowModelVirtualKeys: true, ModelVirtualKeyMaxTTLDays: 30,
		},
	} {
		want.RuntimeSwitches = DefaultRuntimeSwitches()
		want.SandboxSwitches = DefaultSandboxSwitches()
		want.ModelKeySwitches = DefaultModelKeySwitches()
		want.ModelContinuationSwitches = DefaultModelContinuationSwitches()
		want.ModelRestartSwitches = DefaultModelRestartSwitches()
		want.ModelGatewayRoutingDefaults = DefaultModelGatewayRoutingDefaults()
		want.ProviderPolicySwitches = DefaultProviderPolicySwitches()
		if want.SkillScanHighAction == "" {
			want.SkillScanHighAction = SkillScanHighWarn
		}
		if want.MCPStdioScanHighAction == "" {
			want.MCPStdioScanHighAction = SkillScanHighWarn
		}
		got, err := ParseSecurityPolicy([]byte(raw))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseSecurityPolicy(%q) = %+v, %v", raw, got, err)
		}
		if got.Validate() != nil {
			t.Errorf("%q must be valid", raw)
		}
	}
	if (SecurityPolicy{MinSandboxLevel: "vm"}).Validate() == nil {
		t.Error("unknown sandbox level must be rejected")
	}
	pBlock, err := ParseSecurityPolicy([]byte(`{"skill_scan_high_action":"block"}`))
	if err != nil || !pBlock.BlocksHighRiskSkills() || pBlock.EffectiveSkillScanHighAction() != SkillScanHighBlock {
		t.Fatalf("expected block skill scan high action, got %+v err=%v", pBlock, err)
	}
	pInvalid := DefaultSecurityPolicy()
	pInvalid.SkillScanHighAction = "drop"
	if !errors.Is(pInvalid.Validate(), ErrInvalidSkillScanHighAction) {
		t.Fatalf("expected ErrInvalidSkillScanHighAction, got %v", pInvalid.Validate())
	}
	pMCPBlock, err := ParseSecurityPolicy([]byte(`{"mcp_stdio_scan_high_action":"block"}`))
	if err != nil || !pMCPBlock.BlocksHighRiskStdioMCP() || pMCPBlock.EffectiveMCPStdioScanHighAction() != SkillScanHighBlock {
		t.Fatalf("expected block mcp stdio scan high action, got %+v err=%v", pMCPBlock, err)
	}
	if pMCPBlock.BlocksHighRiskSkills() {
		t.Fatalf("mcp_stdio_scan_high_action must remain independent of skill_scan_high_action")
	}
	pInvalidMCP := DefaultSecurityPolicy()
	pInvalidMCP.MCPStdioScanHighAction = "drop"
	if !errors.Is(pInvalidMCP.Validate(), ErrInvalidMCPStdioScanHighAction) {
		t.Fatalf("expected ErrInvalidMCPStdioScanHighAction, got %v", pInvalidMCP.Validate())
	}
}

func TestPreferences(t *testing.T) {
	base := Preferences{Theme: "dark", ColorTheme: "blue"}
	if got := base.Overlay(Preferences{ColorTheme: "violet"}); got != (Preferences{Theme: "dark", ColorTheme: "violet"}) {
		t.Errorf("Overlay: %+v", got)
	}
	for _, p := range []Preferences{{}, {Theme: "system"}, {Theme: "light", ColorTheme: "zinc"}} {
		if err := p.Validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	for _, p := range []Preferences{{Theme: "sepia"}, {ColorTheme: "pink"}} {
		if !errors.Is(p.Validate(), ErrInvalidPreferences) {
			t.Errorf("%+v must be rejected", p)
		}
	}
	got, err := ParsePreferences([]byte(`{"theme":"dark","unknown":1}`))
	if err != nil || got != (Preferences{Theme: "dark"}) {
		t.Errorf("ParsePreferences: %+v, %v", got, err)
	}
}

func TestInstanceModelSourceFor(t *testing.T) {
	if !DefaultSecurityPolicy().InstanceModelGateway {
		t.Fatal("instance_model_gateway must default to on")
	}
	p, err := ParseSecurityPolicy([]byte(`{"instance_model_gateway":false}`))
	if err != nil || p.InstanceModelGateway {
		t.Fatalf("parse false: %+v %v", p, err)
	}
	pOn, err := ParseSecurityPolicy([]byte(`{"instance_model_gateway":true}`))
	if err != nil || !pOn.InstanceModelGateway {
		t.Fatalf("parse true: %+v %v", pOn, err)
	}
	for _, tc := range []struct {
		policy, deployment, runtime bool
		want                        InstanceModelSource
	}{
		{true, true, true, ModelSourceGateway},
		{true, false, true, ModelSourceNone},
		{true, true, false, ModelSourceNone},
		{true, false, false, ModelSourceNone},
		{false, true, true, ModelSourceProviders},
		{false, false, false, ModelSourceProviders},
	} {
		if got := InstanceModelSourceFor(SecurityPolicy{InstanceModelGateway: tc.policy}, tc.deployment, tc.runtime); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestCapabilitiesManagedOnly(t *testing.T) {
	for raw, want := range map[string]bool{
		"":                                    false,
		"{}":                                  false,
		`{"allow_member_capabilities":true}`:  false,
		`{"allow_member_capabilities":false}`: true,
	} {
		p, err := ParseSecurityPolicy([]byte(raw))
		if err != nil {
			t.Fatalf("ParseSecurityPolicy(%q): %v", raw, err)
		}
		if got := p.CapabilitiesManagedOnly(); got != want {
			t.Errorf("CapabilitiesManagedOnly(%q) = %v, want %v", raw, got, want)
		}
	}
}
