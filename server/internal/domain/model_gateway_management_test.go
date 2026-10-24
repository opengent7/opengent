package domain

import (
	"errors"
	"testing"
	"time"
)

var (
	testDataPlane  = []string{"inference", "health", "models"}
	testManagement = []string{"quota.read", "usage.read", "pricing.read", "accounts.read", "oauth"}
)

func enabledPlugin() GatewayPluginState {
	return GatewayPluginState{Kind: GatewayKindExternal, PlatformStatus: GatewayPluginAllowed, TenantStatus: GatewayPluginEnabled}
}

func capByName(cs []ConnectionCapability, name string) (ConnectionCapability, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return ConnectionCapability{}, false
}

// TestEffectiveConnectionCapabilities 覆盖连接有效能力的全部组合（plan §6.1.1）：manifest 不提供、未实现 / 未验证、级别不具备、
// 插件对租户不可用、连接停用与支持；数据通道能力不受管理级别限制；自有内核的管理能力都是 not_offered。
func TestEffectiveConnectionCapabilities(t *testing.T) {
	base := ConnectionCapabilityInput{
		External: true, Active: true,
		Supported:      []string{"inference", "health", "models", "quota.read", "usage.read"},
		Declared:       []string{"inference", "health", "models", "quota.read", "usage.read", "accounts.read", "pricing.read"},
		Verified:       []string{"inference", "health", "models", "quota.read", "usage.read"},
		Tiers:          map[string]string{"quota.read": "inference", "usage.read": "self", "accounts.read": "dedicated", "pricing.read": "inference"},
		AvailableTiers: []string{"inference"}, Plugin: enabledPlugin(),
	}
	type want struct{ status, reason, tier string }
	cases := []struct {
		name   string
		mutate func(*ConnectionCapabilityInput)
		want   map[string]want
	}{
		{"enabled", func(*ConnectionCapabilityInput) {}, map[string]want{
			"inference":     {GatewayCapabilitySupported, "", "inference"},
			"quota.read":    {GatewayCapabilitySupported, "", "inference"},
			"usage.read":    {GatewayCapabilityUnsupported, GatewayCapabilityReasonTierUnavailable, "self"},
			"accounts.read": {GatewayCapabilityUnsupported, GatewayPluginReasonNotVerified, "dedicated"},
			"pricing.read":  {GatewayCapabilityUnsupported, GatewayPluginReasonNotVerified, "inference"},
			"oauth":         {GatewayCapabilityUnsupported, GatewayCapabilityReasonNotOffered, ""},
		}},
		{"self tier available", func(in *ConnectionCapabilityInput) { in.AvailableTiers = []string{"inference", "self"} }, map[string]want{
			"usage.read": {GatewayCapabilitySupported, "", "self"},
		}},
		{"tenant disabled", func(in *ConnectionCapabilityInput) { in.Plugin.TenantStatus = GatewayPluginDisabled }, map[string]want{
			"inference":  {GatewayCapabilityUnsupported, GatewayPluginReasonTenantDisabled, "inference"},
			"quota.read": {GatewayCapabilityUnsupported, GatewayPluginReasonTenantDisabled, "inference"},
			"usage.read": {GatewayCapabilityUnsupported, GatewayCapabilityReasonTierUnavailable, "self"},
		}},
		{"platform denied", func(in *ConnectionCapabilityInput) { in.Plugin.PlatformStatus = GatewayPluginDenied }, map[string]want{
			"quota.read": {GatewayCapabilityUnsupported, GatewayPluginReasonPlatformDenied, "inference"},
		}},
		{"digest mismatch", func(in *ConnectionCapabilityInput) { in.Plugin.IntegrityFailed = true }, map[string]want{
			"quota.read": {GatewayCapabilityUnsupported, GatewayPluginReasonDigestMismatch, "inference"},
		}},
		{"connection disabled", func(in *ConnectionCapabilityInput) { in.Active = false }, map[string]want{
			"models":     {GatewayCapabilityUnsupported, GatewayCapabilityReasonConnectionDisabled, "inference"},
			"quota.read": {GatewayCapabilityUnsupported, GatewayCapabilityReasonConnectionDisabled, "inference"},
		}},
		{"native", func(in *ConnectionCapabilityInput) { in.External, in.Tiers, in.AvailableTiers = false, nil, nil }, map[string]want{
			"models":     {GatewayCapabilitySupported, "", "inference"},
			"quota.read": {GatewayCapabilityUnsupported, GatewayCapabilityReasonNotOffered, ""},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			in.Plugin = enabledPlugin()
			tc.mutate(&in)
			got := EffectiveConnectionCapabilities(in, testDataPlane, testManagement)
			if len(got) != len(testDataPlane)+len(testManagement) {
				t.Fatalf("%d items: %+v", len(got), got)
			}
			for name, w := range tc.want {
				c, ok := capByName(got, name)
				if !ok || c.Status != w.status || c.Reason != w.reason || c.Tier != w.tier {
					t.Errorf("%s: %+v, want %+v", name, c, w)
				}
			}
		})
	}
}

func TestUnavailableCapabilityClass(t *testing.T) {
	for _, tc := range []struct {
		reason, tier string
		hasMgmt      bool
		want         string
	}{
		{GatewayCapabilityReasonNotOffered, "", false, GatewayTestUnsupported},
		{GatewayPluginReasonNotVerified, "self", true, GatewayTestUnsupported},
		{GatewayCapabilityReasonTierUnavailable, "dedicated", false, GatewayManagementNotConfigured},
		{GatewayCapabilityReasonTierUnavailable, "dedicated", true, GatewayIsolationRequired},
		{GatewayCapabilityReasonTierUnavailable, "self", true, GatewayIsolationRequired},
		{GatewayPluginReasonTenantDisabled, "inference", false, GatewayTestDisabled},
		{GatewayCapabilityReasonConnectionDisabled, "inference", false, GatewayTestDisabled},
	} {
		if got := UnavailableCapabilityClass(ConnectionCapability{Reason: tc.reason, Tier: tc.tier}, tc.hasMgmt); got != tc.want {
			t.Errorf("%s/%s/%v: %s, want %s", tc.reason, tc.tier, tc.hasMgmt, got, tc.want)
		}
	}
}

func TestExternalUsageRange(t *testing.T) {
	now := time.Date(2026, 10, 25, 15, 4, 5, 0, time.UTC)
	d := func(s string) *time.Time {
		v, _ := time.Parse(time.DateOnly, s)
		return &v
	}
	for _, tc := range []struct {
		from, to         *time.Time
		wantFrom, wantTo string
		field            string
	}{
		{nil, nil, "2026-09-26", "2026-10-25", ""},
		{d("2026-10-01"), d("2026-10-10"), "2026-10-01", "2026-10-10", ""},
		{nil, d("2026-08-01"), "2026-07-28", "2026-08-01", ""},
		{d("2026-07-28"), nil, "2026-07-28", "2026-10-25", ""},
		{d("2026-07-27"), nil, "", "", "from"},
		{d("2026-10-11"), d("2026-10-10"), "", "", "from"},
		{nil, d("2026-10-26"), "", "", "to"},
		{nil, d("2026-07-01"), "", "", "to"},
	} {
		from, to, err := ExternalUsageRange(tc.from, tc.to, now)
		var fe *GatewayFieldError
		if tc.field != "" {
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Errorf("%v..%v: %v, want a %s error", tc.from, tc.to, err, tc.field)
			}
			continue
		}
		if err != nil || from.Format(time.DateOnly) != tc.wantFrom || to.Format(time.DateOnly) != tc.wantTo {
			t.Errorf("%v..%v: %s..%s %v", tc.from, tc.to, from, to, err)
		}
	}
	if !ValidGatewayManageOp("usage.read") || ValidGatewayManageOp("accounts.read") || ValidGatewayManageOp("") {
		t.Fatal("op validation")
	}
}
