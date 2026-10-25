package domain

import (
	"errors"
	"testing"
)

// TestModelKeySwitchesParse: stored policies without the keys read the defaults (all_members, 20); both values of
// the issuers switch round-trip; an unknown value reads as the stricter project_admins and an out-of-range limit
// as the default (lenient reads, D-084).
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

// TestCanIssueModelKey covers the issuers switch for every issuer kind and the project override.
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

// TestModelGatewaySettings: '{}' and missing keys are the defaults (everything off, rounding up); both values of
// every switch round-trip; unknown keys are ignored and an unknown rounding reads as up; input is validated.
func TestModelGatewaySettings(t *testing.T) {
	def := DefaultModelGatewaySettings()
	if def != (ModelGatewaySettings{EffortRounding: EffortRoundUp}) {
		t.Fatalf("defaults %+v", def)
	}
	for raw, want := range map[string]ModelGatewaySettings{
		``:   def,
		`{}`: def,
		`{"new_tenant_allow_model_virtual_keys":true,"personal_tokens_manage_model_keys":true,"audit_virtual_key_requests":true,"effort_rounding":"down"}`: {
			NewTenantAllowModelVirtualKeys: true, PersonalTokensManageModelKeys: true, AuditVirtualKeyRequests: true, EffortRounding: EffortRoundDown,
		},
		`{"effort_rounding":"sideways","later_switch":true}`: def,
	} {
		got, err := ParseModelGatewaySettings([]byte(raw))
		if err != nil || got != want {
			t.Errorf("ParseModelGatewaySettings(%q) = %+v, %v", raw, got, err)
		}
		if again, _ := ParseModelGatewaySettings(got.JSON()); again != got {
			t.Errorf("round trip %+v", got)
		}
	}
	if got, err := ParseModelGatewaySettings([]byte(`{`)); err == nil || got != def {
		t.Errorf("corrupt: %+v %v", got, err)
	}
	if err := (ModelGatewaySettings{EffortRounding: "inherit"}).Validate(); !errors.Is(err, ErrInvalidModelGatewaySetting) {
		t.Errorf("validate inherit: %v", err)
	}
	for _, v := range []string{EffortRoundUp, EffortRoundDown} {
		if err := (ModelGatewaySettings{EffortRounding: v}).Validate(); err != nil {
			t.Errorf("validate %s: %v", v, err)
		}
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

// TestGatewayPluginTenantDefault: the platform's per-plugin default replaces the built-in one for tenants that
// never set the plugin (both values), a tenant's own setting still wins, and a digest mismatch makes the
// plugin unavailable to every tenant ahead of the platform's deny.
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

// TestCanLoosenModelKeyIssuers（第 151、157 项）：租户管理员总是可以；租户策略不是 project_admins 时设为 all_members 不算放宽；
// 租户策略为 project_admins 时项目管理员只有在开关开启后可以（默认关闭）。不认识的租户取值按 project_admins。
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

// TestModelContinuationSwitches（第 191 项）：缺少或不认识的取值读作更严的 reject（默认）；两个取值都能保存与读取；API 输入只接受
// reject / ignore（空为默认值）。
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

// TestSingleUpstreamAccountPlugin（第 195 项）：只有 New API 与 Sub2API 把 previous_response_id 原样转给上游。
func TestSingleUpstreamAccountPlugin(t *testing.T) {
	for key, want := range map[string]bool{
		GatewayPluginNewAPI: true, GatewayPluginSub2API: true, GatewayPluginCLIProxyAPI: false, GatewayPluginOpenGent: false, "": false,
	} {
		if SingleUpstreamAccountPlugin(key) != want {
			t.Errorf("SingleUpstreamAccountPlugin(%q) != %v", key, want)
		}
	}
}
