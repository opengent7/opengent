package domain

import (
	"errors"
	"reflect"
	"testing"
)

func TestModelKeySwitchesParse(t *testing.T) {
	for raw, want := range map[string]ModelKeySwitches{
		``:   DefaultModelKeySwitches(),
		`{}`: {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_issuers":"all_members"}`:            {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_issuers":"project_admins"}`:         {ModelVirtualKeyIssuers: ModelKeyIssuersProjectAdmins, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_issuers":"owners_only"}`:            {ModelVirtualKeyIssuers: ModelKeyIssuersProjectAdmins, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_member_limit":5}`:                   {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 5},
		`{"model_virtual_key_member_limit":0}`:                   {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_member_limit":5000}`:                {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 20},
		`{"model_virtual_key_member_limit":1000,"future_key":1}`: {ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 1000},
		`{"model_virtual_key_project_admins_loosen":true}`: {
			ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 20, ModelVirtualKeyProjectAdminsLoosen: true,
		},
	} {
		p, err := ParseSecurityPolicy([]byte(raw))
		if err != nil || p.ModelKeySwitches != want {
			t.Errorf("ParseSecurityPolicy(%q) = %+v, %v; want %+v", raw, p.ModelKeySwitches, err, want)
		}
	}
}

func TestModelKeySwitchesValidate(t *testing.T) {
	for _, tc := range []struct {
		in    ModelKeySwitches
		field string
	}{
		{ModelKeySwitches{}, ""},
		{ModelKeySwitches{ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: 1}, ""},
		{ModelKeySwitches{ModelVirtualKeyIssuers: ModelKeyIssuersProjectAdmins, ModelVirtualKeyMemberLimit: 1000}, ""},
		{ModelKeySwitches{ModelVirtualKeyIssuers: "inherit"}, "model_virtual_key_issuers"},
		{ModelKeySwitches{ModelVirtualKeyMemberLimit: -1}, "model_virtual_key_member_limit"},
		{ModelKeySwitches{ModelVirtualKeyMemberLimit: 1001}, "model_virtual_key_member_limit"},
	} {
		err := tc.in.Validate()
		if (err == nil) != (tc.field == "") || (err != nil && (!errors.Is(err, ErrInvalidModelKeySwitch) || ModelKeySwitchField(err) != tc.field)) {
			t.Errorf("Validate(%+v) = %v (field %q), want field %q", tc.in, err, ModelKeySwitchField(err), tc.field)
		}
		p := DefaultSecurityPolicy()
		p.ModelKeySwitches = tc.in
		if (p.Validate() == nil) != (tc.field == "") {
			t.Errorf("SecurityPolicy.Validate with %+v", tc.in)
		}
	}
}

func TestCanIssueModelKey(t *testing.T) {
	member := ModelKeyIssuer{ProjectRole: "project_member"}
	padmin := ModelKeyIssuer{ProjectRole: "project_admin"}
	tadmin := ModelKeyIssuer{ProjectRole: "project_member", TenantAdmin: true}
	sa := ModelKeyIssuer{ProjectRole: "project_member", ServiceAccount: true}
	for _, tc := range []struct {
		issuers string
		who     ModelKeyIssuer
		want    bool
	}{
		{ModelKeyIssuersAllMembers, member, true},
		{ModelKeyIssuersAllMembers, padmin, true},
		{ModelKeyIssuersProjectAdmins, member, false},
		{ModelKeyIssuersProjectAdmins, padmin, true},
		{ModelKeyIssuersProjectAdmins, tadmin, true},
		{ModelKeyIssuersProjectAdmins, sa, true},
	} {
		if got := CanIssueModelKey(tc.issuers, tc.who); got != tc.want {
			t.Errorf("CanIssueModelKey(%s, %+v) = %v", tc.issuers, tc.who, got)
		}
	}
	for _, tc := range []struct{ tenant, project, want string }{
		{ModelKeyIssuersAllMembers, ModelKeyIssuersInherit, ModelKeyIssuersAllMembers},
		{ModelKeyIssuersProjectAdmins, ModelKeyIssuersInherit, ModelKeyIssuersProjectAdmins},
		{ModelKeyIssuersAllMembers, "", ModelKeyIssuersAllMembers},
		{"", ModelKeyIssuersInherit, ModelKeyIssuersAllMembers},
		{ModelKeyIssuersAllMembers, ModelKeyIssuersProjectAdmins, ModelKeyIssuersProjectAdmins},
		{ModelKeyIssuersProjectAdmins, ModelKeyIssuersAllMembers, ModelKeyIssuersAllMembers},
		{ModelKeyIssuersAllMembers, "unknown", ModelKeyIssuersProjectAdmins},
	} {
		if got := EffectiveModelKeyIssuers(tc.tenant, tc.project); got != tc.want {
			t.Errorf("EffectiveModelKeyIssuers(%q, %q) = %q, want %q", tc.tenant, tc.project, got, tc.want)
		}
	}
	for v, ok := range map[string]bool{"inherit": true, "all_members": true, "project_admins": true, "": false, "x": false} {
		if ValidProjectModelKeyIssuers(v) != ok {
			t.Errorf("ValidProjectModelKeyIssuers(%q)", v)
		}
	}
}

func TestModelGatewaySettings(t *testing.T) {
	def := DefaultModelGatewaySettings()
	if !reflect.DeepEqual(def, ModelGatewaySettings{
		EffortRounding:             EffortRoundUp,
		ProviderPluginAllowedSpecs: []string{},
		BodyCaptureMaxBytes:        DefaultBodyCaptureMaxBytes,
		BodyCaptureRetentionDays:   DefaultBodyCaptureRetention,
	}) {
		t.Fatalf("defaults %+v", def)
	}
	for raw, want := range map[string]ModelGatewaySettings{
		``:   def,
		`{}`: def,
		`{"new_tenant_allow_model_virtual_keys":true,"personal_tokens_manage_model_keys":true,"audit_virtual_key_requests":true,"effort_rounding":"down"}`: {
			NewTenantAllowModelVirtualKeys: true, PersonalTokensManageModelKeys: true, AuditVirtualKeyRequests: true, EffortRounding: EffortRoundDown,
			ProviderPluginAllowedSpecs: []string{},
			BodyCaptureMaxBytes:        DefaultBodyCaptureMaxBytes, BodyCaptureRetentionDays: DefaultBodyCaptureRetention,
		},
		`{"allow_otlp_body_export":true,"provider_plugin_allowed_specs":["@opencode/*","github:yetone/magpie-plugin"]}`: {
			EffortRounding: EffortRoundUp, AllowOTLPBodyExport: true,
			ProviderPluginAllowedSpecs: []string{"@opencode/*", "github:yetone/magpie-plugin"},
			BodyCaptureMaxBytes:        DefaultBodyCaptureMaxBytes, BodyCaptureRetentionDays: DefaultBodyCaptureRetention,
		},
		`{"effort_rounding":"sideways","later_switch":true}`: def,
	} {
		got, err := ParseModelGatewaySettings([]byte(raw))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseModelGatewaySettings(%q) = %+v, %v", raw, got, err)
		}
		if again, _ := ParseModelGatewaySettings(got.JSON()); !reflect.DeepEqual(again, got) {
			t.Errorf("round trip %+v", got)
		}
	}
	if got, err := ParseModelGatewaySettings([]byte(`{`)); err == nil || !reflect.DeepEqual(got, def) {
		t.Errorf("corrupt: %+v %v", got, err)
	}
	if err := (ModelGatewaySettings{EffortRounding: "inherit"}).Validate(); !errors.Is(err, ErrInvalidModelGatewaySetting) {
		t.Errorf("validate inherit: %v", err)
	}
	if err := (ModelGatewaySettings{EffortRounding: EffortRoundUp, ProviderPluginAllowedSpecs: []string{"../evil"}}).Validate(); !errors.Is(err, ErrInvalidModelGatewaySetting) {
		t.Errorf("validate bad plugin allowlist: %v", err)
	}
	for _, v := range []string{EffortRoundUp, EffortRoundDown} {
		if err := (ModelGatewaySettings{EffortRounding: v}).Validate(); err != nil {
			t.Errorf("validate %s: %v", v, err)
		}
	}
}

func TestMagpiePluginSpecAllowlist(t *testing.T) {
	// Empty allowlist fails closed.
	if MagpiePluginSpecAllowed("@opencode/antigravity", nil) {
		t.Fatal("empty allowlist must fail closed")
	}
	allow, err := NormalizeProviderPluginAllowedSpecs([]string{
		"@opencode/*",
		"magpie-foo@1.2.3",
		"magpie-bar",
		"github:yetone/*",
		"github:acme/repo",
		"github:acme/exact#v1",
	})
	if err != nil {
		t.Fatalf("normalize valid allowlist: %v", err)
	}
	cases := []struct {
		spec string
		want bool
	}{
		{"@opencode/copilot@0.4.0", true},
		{"@other/copilot", false},
		{"magpie-foo@1.2.3", true},
		{"magpie-foo@1.2.4", false}, // pinned version must match exactly
		{"magpie-bar@2.0.0", true},  // unpinned package matches any version
		{"github:yetone/magpie-plugin", true},
		{"github:yetone/magpie-plugin#forksha1234", false}, // wildcard github:owner/* must reject #ref / fork-SHA injection
		{"github:acme/repo", true},
		{"github:acme/repo#deadbeef", false}, // unpinned github:owner/repo must reject tenant-supplied #ref
		{"github:other/magpie-plugin", false},
		{"github:acme/exact#v1", true},
		{"github:acme/exact#v2", false},
	}
	for _, tc := range cases {
		if got := MagpiePluginSpecAllowed(tc.spec, allow); got != tc.want {
			t.Errorf("MagpiePluginSpecAllowed(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}
	if !MagpiePluginSpecAllowed("anything-valid", []string{"*"}) {
		t.Fatal("explicit wildcard * must match valid specs")
	}
	// Unapproved subscription auth plugins must NEVER be matched by wildcards (* or @scope/*);
	// only an explicit allowlist entry for the specific package/version permits them (D-142).
	for _, spec := range []string{
		"@magpie-community/opencode-copilot-auth",
		"@magpie-community/opencode-copilot-auth@1.2.0",
		"@magpie-community/opencode-cursor-auth",
		"@magpie-community/opencode-kiro-auth",
		"@magpie-community/opencode-qoder-auth",
		"@magpie-community/opencode-trae-auth",
		"@magpie-community/opencode-factory-auth",
	} {
		if !IsUnapprovedSubscriptionPluginSpec(spec) {
			t.Fatalf("expected %q to be flagged as unapproved subscription plugin", spec)
		}
		if MagpiePluginSpecAllowed(spec, []string{"*"}) {
			t.Fatalf("wildcard * must not allow unapproved subscription plugin %q", spec)
		}
		if MagpiePluginSpecAllowed(spec, []string{"@magpie-community/*"}) {
			t.Fatalf("scope wildcard must not allow unapproved subscription plugin %q", spec)
		}
	}
	if !MagpiePluginSpecAllowed("@magpie-community/opencode-copilot-auth@1.2.0", []string{"@magpie-community/opencode-copilot-auth"}) {
		t.Fatal("explicit package entry must still allow the specifically approved plugin")
	}
	if _, err := NormalizeProviderPluginAllowedSpecs([]string{"bad;cmd"}); err == nil {
		t.Fatal("invalid allowlist entry must be rejected")
	}
}

func TestEffectiveEffortRounding(t *testing.T) {
	for _, tc := range []struct{ platform, connection, want string }{
		{EffortRoundUp, EffortRoundInherit, EffortRoundUp},
		{EffortRoundDown, EffortRoundInherit, EffortRoundDown},
		{EffortRoundUp, EffortRoundDown, EffortRoundDown},
		{EffortRoundDown, EffortRoundUp, EffortRoundUp},
		{"", "", EffortRoundUp},
		{"x", "y", EffortRoundUp},
	} {
		if got := EffectiveEffortRounding(tc.platform, tc.connection); got != tc.want {
			t.Errorf("EffectiveEffortRounding(%q, %q) = %q", tc.platform, tc.connection, got)
		}
	}
	for v, ok := range map[string]bool{"inherit": true, "up": true, "down": true, "": false} {
		if ValidConnectionEffortRounding(v) != ok {
			t.Errorf("ValidConnectionEffortRounding(%q)", v)
		}
	}
}

func TestGatewayPluginTenantDefault(t *testing.T) {
	for _, tc := range []struct {
		state     GatewayPluginState
		available bool
		reason    string
	}{
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed}, false, GatewayPluginReasonTenantDisabled},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginAllowed}, true, ""},
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed, TenantDefault: GatewayPluginEnabled}, true, ""},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginAllowed, TenantDefault: GatewayPluginDisabled}, false, GatewayPluginReasonTenantDisabled},
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed, TenantDefault: GatewayPluginEnabled, TenantStatus: GatewayPluginDisabled}, false, GatewayPluginReasonTenantDisabled},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginAllowed, TenantDefault: GatewayPluginDisabled, TenantStatus: GatewayPluginEnabled}, true, ""},
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginDenied, TenantDefault: GatewayPluginEnabled}, false, GatewayPluginReasonPlatformDenied},
		{GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed, TenantDefault: "bogus"}, false, GatewayPluginReasonTenantDisabled},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginDenied, TenantStatus: GatewayPluginEnabled, IntegrityFailed: true}, false, GatewayPluginReasonDigestMismatch},
		{GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginAllowed, IntegrityFailed: true}, false, GatewayPluginReasonDigestMismatch},
	} {
		ok, reason := tc.state.Available()
		if ok != tc.available || reason != tc.reason {
			t.Errorf("%+v: %v %q, want %v %q", tc.state, ok, reason, tc.available, tc.reason)
		}
	}
	failed := GatewayPluginState{Kind: GatewayKindNative, PlatformStatus: GatewayPluginAllowed, IntegrityFailed: true}
	if !errors.Is(failed.CheckAvailable(), ErrGatewayPluginNotAllowed) || !errors.Is(failed.CanEnable(), ErrGatewayPluginNotAllowed) {
		t.Fatal("a plugin that failed its digest check can't be used or enabled")
	}
}

func TestCanLoosenModelKeyIssuers(t *testing.T) {
	for _, tc := range []struct {
		issuers     string
		loosen      bool
		tenantAdmin bool
		want        bool
	}{
		{ModelKeyIssuersAllMembers, false, false, true},
		{"", false, false, true},
		{ModelKeyIssuersProjectAdmins, false, false, false},
		{ModelKeyIssuersProjectAdmins, false, true, true},
		{ModelKeyIssuersProjectAdmins, true, false, true},
		{"owners_only", false, false, false},
		{"owners_only", true, false, true},
	} {
		got := CanLoosenModelKeyIssuers(ModelKeySwitches{ModelVirtualKeyIssuers: tc.issuers, ModelVirtualKeyProjectAdminsLoosen: tc.loosen}, tc.tenantAdmin)
		if got != tc.want {
			t.Errorf("CanLoosenModelKeyIssuers(%q, loosen=%v, tenant admin=%v) = %v", tc.issuers, tc.loosen, tc.tenantAdmin, got)
		}
	}
}

func TestModelContinuationSwitches(t *testing.T) {
	for raw, ignore := range map[string]bool{
		``: false, `{}`: false, `{"continuation_model_mismatch":"reject"}`: false, `{"continuation_model_mismatch":"ignore"}`: true,
		`{"continuation_model_mismatch":"route_anyway"}`: false,
	} {
		p, err := ParseSecurityPolicy([]byte(raw))
		if err != nil || p.IgnoreContinuationModelMismatch() != ignore {
			t.Errorf("ParseSecurityPolicy(%q): ignore=%v, %v", raw, p.IgnoreContinuationModelMismatch(), err)
		}
		if want := map[bool]string{false: ContinuationModelMismatchReject, true: ContinuationModelMismatchIgnore}[ignore]; p.ContinuationModelMismatch != want {
			t.Errorf("ParseSecurityPolicy(%q) = %q", raw, p.ContinuationModelMismatch)
		}
		if p.Validate() != nil {
			t.Errorf("%q must be valid after the lenient read", raw)
		}
	}
	for v, ok := range map[string]bool{"": true, "reject": true, "ignore": true, "inherit": false} {
		err := ModelContinuationSwitches{ContinuationModelMismatch: v}.Validate()
		if (err == nil) != ok || (err != nil && !errors.Is(err, ErrInvalidContinuationSwitch)) {
			t.Errorf("Validate(%q) = %v", v, err)
		}
	}
}

func TestSingleUpstreamAccountPlugin(t *testing.T) {
	for key, want := range map[string]bool{
		GatewayPluginNewAPI: true, GatewayPluginSub2API: true, GatewayPluginCLIProxyAPI: false, GatewayPluginOpenGent: false, "": false,
	} {
		if SingleUpstreamAccountPlugin(key) != want {
			t.Errorf("SingleUpstreamAccountPlugin(%q) != %v", key, want)
		}
	}
}
