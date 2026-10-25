package domain

import (
	"errors"
	"slices"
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
		// a native connection has no management tier: its data plane still honours the plugin state and the connection status
		{"native disabled", func(in *ConnectionCapabilityInput) {
			in.External, in.Tiers, in.AvailableTiers, in.Active = false, nil, nil, false
		}, map[string]want{
			"inference": {GatewayCapabilityUnsupported, GatewayCapabilityReasonConnectionDisabled, "inference"},
			"models":    {GatewayCapabilityUnsupported, GatewayCapabilityReasonConnectionDisabled, "inference"},
		}},
		{"native platform denied", func(in *ConnectionCapabilityInput) {
			in.External, in.Tiers, in.AvailableTiers, in.Plugin.PlatformStatus = false, nil, nil, GatewayPluginDenied
		}, map[string]want{
			"health": {GatewayCapabilityUnsupported, GatewayPluginReasonPlatformDenied, "inference"},
		}},
		{"native digest mismatch", func(in *ConnectionCapabilityInput) {
			in.External, in.Tiers, in.AvailableTiers, in.Plugin.IntegrityFailed = false, nil, nil, true
		}, map[string]want{
			"inference": {GatewayCapabilityUnsupported, GatewayPluginReasonDigestMismatch, "inference"},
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
	if !ValidGatewayManageOp("usage.read") || !ValidGatewayManageOp("accounts.read") || !ValidGatewayManageOp("usage.reconcile") ||
		ValidGatewayManageOp("routes.write") || ValidGatewayManageOp("") {
		t.Fatal("op validation")
	}
}

// TestValidateManagementScope 覆盖管理级别的校验：none 总是允许；self 需要外部连接、插件提供 self 级别、管理连接与 external_scope_ref；
// dedicated 需要外部连接、插件提供 dedicated 级别与管理连接，Sub2API 另需数字分组 ID；未知取值拒绝。
func TestValidateManagementScope(t *testing.T) {
	ok := ManagementScopeInput{Scope: GatewayManagementScopeSelf, External: true, OfferedTiers: []string{GatewayTierInference, GatewayTierSelf}, HasManagement: true, ScopeRef: "42"}
	for _, tc := range []struct {
		name  string
		edit  func(*ManagementScopeInput)
		field string
	}{
		{"self", func(*ManagementScopeInput) {}, ""},
		{"none on a native provider", func(in *ManagementScopeInput) { *in = ManagementScopeInput{Scope: GatewayManagementScopeNone} }, ""},
		{"dedicated not offered", func(in *ManagementScopeInput) { in.Scope = GatewayManagementScopeDedicated }, "management_scope"},
		{"dedicated", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}
		}, ""},
		{"dedicated without a management connection", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers, in.HasManagement = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}, false
		}, "management_scope"},
		{"dedicated on a native provider", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers, in.External = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}, false
		}, "management_scope"},
		{"dedicated Sub2API group", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers, in.ScopeRefRequired = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}, true
		}, ""},
		{"dedicated Sub2API without a group", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers, in.ScopeRefRequired, in.ScopeRef = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}, true, ""
		}, "external_scope_ref"},
		{"dedicated Sub2API with a group name", func(in *ManagementScopeInput) {
			in.Scope, in.OfferedTiers, in.ScopeRefRequired, in.ScopeRef = GatewayManagementScopeDedicated, []string{GatewayTierDedicated}, true, "vip"
		}, "external_scope_ref"},
		{"unknown", func(in *ManagementScopeInput) { in.Scope = "global" }, "management_scope"},
		{"self on a native provider", func(in *ManagementScopeInput) { in.External = false }, "management_scope"},
		{"self not offered", func(in *ManagementScopeInput) { in.OfferedTiers = []string{GatewayTierInference, GatewayTierDedicated} }, "management_scope"},
		{"self without a management connection", func(in *ManagementScopeInput) { in.HasManagement = false }, "management_scope"},
		{"self without the backend user", func(in *ManagementScopeInput) { in.ScopeRef = "" }, "external_scope_ref"},
	} {
		in := ok
		tc.edit(&in)
		err := ValidateManagementScope(in)
		var fe *GatewayFieldError
		switch {
		case tc.field == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.field != "" && (!errors.As(err, &fe) || fe.Field != tc.field):
			t.Errorf("%s: %v, want a %s error", tc.name, err, tc.field)
		}
	}
}

// TestManagementProbe 覆盖探测结果与已确认的级别：特权用户优先；ID 或用户名与 external_scope_ref 逐字相同为 ok；只有 ok 的 self 才具备
// self 级别（dedicated 同时具备 self）；失败分类原样保存，空或不合法的为 internal。
func TestManagementProbe(t *testing.T) {
	for _, tc := range []struct {
		id, name   string
		privileged bool
		ref, want  string
	}{
		{"42", "og-acme", false, "42", GatewayManagementProbeOK},
		{"42", "og-acme", false, "og-acme", GatewayManagementProbeOK},
		{"42", "og-acme", false, "43", GatewayManagementProbeIdentityMismatch},
		{"42", "og-acme", false, "OG-ACME", GatewayManagementProbeIdentityMismatch},
		{"42", "", false, "", GatewayManagementProbeIdentityMismatch},
		{"1", "root", true, "1", GatewayManagementProbePrivileged},
	} {
		if got := ManagementProbeResult(tc.id, tc.name, tc.privileged, tc.ref); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
	for _, tc := range []struct {
		scope, result string
		tiers         []string
	}{
		{GatewayManagementScopeNone, "", []string{GatewayTierInference}},
		{GatewayManagementScopeSelf, GatewayManagementProbePending, []string{GatewayTierInference}},
		{GatewayManagementScopeSelf, GatewayManagementProbeIdentityMismatch, []string{GatewayTierInference}},
		{GatewayManagementScopeSelf, GatewayManagementForbidden, []string{GatewayTierInference}},
		{GatewayManagementScopeSelf, GatewayManagementProbeOK, []string{GatewayTierInference, GatewayTierSelf}},
		{GatewayManagementScopeDedicated, GatewayManagementProbeOK, []string{GatewayTierInference, GatewayTierSelf, GatewayTierDedicated}},
	} {
		st := ManagementScopeState{Scope: tc.scope, Result: tc.result, DedicatedAllowed: true, Attested: true}
		if got := ExternalAvailableTiers(true, st.Effective()); !slices.Equal(got, tc.tiers) {
			t.Errorf("%s/%s: %v", tc.scope, tc.result, got)
		}
	}
	if ExternalAvailableTiers(false, GatewayManagementScopeSelf) != nil {
		t.Error("a native provider has no management tier")
	}
	if ConfirmedManagementScope(GatewayManagementScopeNone, GatewayManagementProbeOK) != "" {
		t.Error("none is never a confirmed scope")
	}
	for class, want := range map[string]string{
		GatewayManagementForbidden: GatewayManagementForbidden, GatewayTestTimeout: GatewayTestTimeout,
		"": GatewayTestInternal, GatewayManagementProbeOK: GatewayTestInternal, "Bad Class": GatewayTestInternal,
	} {
		if got := ManagementProbeFailure(class); got != want {
			t.Errorf("failure %q: %s", class, got)
		}
	}
}

// TestDedicatedIsolation 覆盖 dedicated 级别的隔离条件：探测 ok 之外还要平台开关、租户确认、不是平台自带的后端，任一不满足时连接只有
// inference 级别（全局凭据不降级当作 self）；self 不受这些条件影响。
func TestDedicatedIsolation(t *testing.T) {
	full := ManagementScopeState{Scope: GatewayManagementScopeDedicated, Result: GatewayManagementProbeOK, DedicatedAllowed: true, Attested: true}
	if full.Effective() != GatewayManagementScopeDedicated {
		t.Fatal(full.Effective())
	}
	for name, edit := range map[string]func(*ManagementScopeState){
		"switch off":     func(s *ManagementScopeState) { s.DedicatedAllowed = false },
		"no attestation": func(s *ManagementScopeState) { s.Attested = false },
		"bundled":        func(s *ManagementScopeState) { s.Bundled = true },
		"probe shared":   func(s *ManagementScopeState) { s.Result = GatewayManagementProbeSharedBackend },
		"not privileged": func(s *ManagementScopeState) { s.Result = GatewayManagementProbeNotPrivileged },
	} {
		st := full
		edit(&st)
		if got := st.Effective(); got != "" {
			t.Errorf("%s: %q", name, got)
		}
		if tiers := ExternalAvailableTiers(true, st.Effective()); !slices.Equal(tiers, []string{GatewayTierInference}) {
			t.Errorf("%s: %v", name, tiers)
		}
	}
	self := ManagementScopeState{Scope: GatewayManagementScopeSelf, Result: GatewayManagementProbeOK}
	if self.Effective() != GatewayManagementScopeSelf {
		t.Fatal("self does not need the dedicated conditions")
	}
	for _, tc := range []struct {
		privileged      bool
		id, ref         string
		bundled, shared bool
		want            string
	}{
		{true, "", "", false, false, GatewayManagementProbeOK},
		{true, "7", "7", false, false, GatewayManagementProbeOK},
		{false, "1", "", false, false, GatewayManagementProbeNotPrivileged},
		{true, "", "7", false, false, GatewayManagementProbeIdentityMismatch},
		{true, "7", "7", true, true, GatewayManagementProbeBundledBackend},
		{true, "7", "7", false, true, GatewayManagementProbeSharedBackend},
	} {
		if got := DedicatedProbeResult(tc.privileged, tc.id, tc.ref, tc.bundled, tc.shared); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
	for in, want := range map[string]bool{"acme": true, " acme ": true, "Acme": false, "": false, "acm": false} {
		if ValidDedicatedAttestation(in, "acme") != want {
			t.Errorf("attestation %q", in)
		}
	}
}

// backendHostKeyCases 是主机比较键的用例（迁移的集成测试 TestModelGatewayDedicatedMigration 用同样的用例比对 SQL 函数 og_backend_host_key）。
var backendHostKeyCases = map[string]string{ //nolint:gosec // G101: URLs with a fake userinfo, not credentials
	"https://API.Example.com/v1":             "api.example.com:443",
	"https://api.example.com.:8443/x":        "api.example.com:8443",
	"http://api.example.com":                 "api.example.com:80",
	"HTTPS://user:pw@api.example.com/":       "api.example.com:443",
	"https://[2001:db8::1]:9000/v1":          "[2001:db8::1]:9000",
	"http://10.0.0.5:":                       "10.0.0.5:80",
	"https://api.example.com?x=1":            "api.example.com:443",
	"https://api.example.com#frag":           "api.example.com:443",
	"":                                       "",
	"api.example.com":                        "",
	"https://":                               "",
	"https://./":                             "",
	"ftp://files.example.com/a":              "files.example.com:80",
	"https://sub2api:8080":                   "sub2api:8080",
	"http://opengent-sub2api.ns.svc:8080/v1": "opengent-sub2api.ns.svc:8080",
}

func TestBackendHostKey(t *testing.T) {
	for in, want := range backendHostKeyCases {
		if got := BackendHostKey(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"http://localhost:3000": "", "http://127.0.0.1": "", "https://[::1]:8443": "", "http://0.0.0.0": "", "http://app.localhost": "",
		"https://newapi.example.com": "newapi.example.com:443", "": "",
	} {
		if got := BackendIdentityKey(in); got != want {
			t.Errorf("identity %q: %q", in, got)
		}
	}
}
