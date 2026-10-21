package domain

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// 1×1 PNG。
var tinyPNG, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgYGD4DwABBAEAwS2OUAAAAABJRU5ErkJggg==")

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

func TestValidateBrandImage(t *testing.T) {
	for _, tc := range []struct {
		name, ct string
		data     []byte
		want     error
	}{
		{"png", "image/png", tinyPNG, nil},
		{"declared jpeg but png", "image/jpeg", tinyPNG, ErrInvalidBrandImage},
		{"svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), ErrInvalidBrandImage},
		{"html as png", "image/png", []byte("<html><script>alert(1)</script>"), ErrInvalidBrandImage},
		{"empty", "image/png", nil, ErrInvalidBrandImage},
		{"too large", "image/png", append(append([]byte{}, tinyPNG...), bytes.Repeat([]byte{0}, MaxBrandImageBytes)...), ErrBrandImageTooLarge},
	} {
		if err := ValidateBrandImage(tc.ct, tc.data); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestSecurityPolicy(t *testing.T) {
	for raw, want := range map[string]SecurityPolicy{
		"":                                    DefaultSecurityPolicy(),
		"{}":                                  DefaultSecurityPolicy(),
		`{"min_sandbox_level":"gvisor"}`:      {MinSandboxLevel: "gvisor", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify},
		`{"allow_member_capabilities":false}`: {MinSandboxLevel: "standard", AllowMemberCapabilities: false, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify},
		`{"allow_direct_model_keys":false}`:   {MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: false, BreakGlassApproval: BreakGlassNotify},
		`{"break_glass_approval":"owner_approval"}`: {
			MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassOwnerApproval,
		},
	} {
		got, err := ParseSecurityPolicy([]byte(raw))
		if err != nil || got != want {
			t.Errorf("ParseSecurityPolicy(%q) = %+v, %v", raw, got, err)
		}
		if got.Validate() != nil {
			t.Errorf("%q must be valid", raw)
		}
	}
	if (SecurityPolicy{MinSandboxLevel: "vm"}).Validate() == nil {
		t.Error("unknown sandbox level must be rejected")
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

// TestInstanceGatewayEnabled 实例经模型网关取模型需要租户策略、部署开关与 Runtime 能力同时满足（M6 L）；策略默认关闭。
func TestInstanceGatewayEnabled(t *testing.T) {
	if DefaultSecurityPolicy().InstanceModelGateway {
		t.Fatal("instance_model_gateway must default to off")
	}
	p, err := ParseSecurityPolicy([]byte(`{"instance_model_gateway":true}`))
	if err != nil || !p.InstanceModelGateway {
		t.Fatalf("parse: %+v %v", p, err)
	}
	for _, tc := range []struct {
		policy, deployment, runtime, want bool
	}{
		{true, true, true, true},
		{false, true, true, false},
		{true, false, true, false},
		{true, true, false, false},
	} {
		if got := InstanceGatewayEnabled(SecurityPolicy{InstanceModelGateway: tc.policy}, tc.deployment, tc.runtime); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
