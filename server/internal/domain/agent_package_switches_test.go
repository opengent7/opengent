package domain

import (
	"errors"
	"testing"
)

func TestAgentPackageSettingsDefaultsAndUpdate(t *testing.T) {
	s, err := ParseAgentPackageSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := AgentPackageSettings{CLISource: AgentCLISourceImage, StartWait: AgentPackageStartWaitBounded, StartWaitSeconds: 180}
	if s != want {
		t.Fatalf("defaults: %+v", s)
	}
	s, err = ParseAgentPackageSettings([]byte(`{"cli_source":"package","auto_fetch_on_publish":true}`))
	if err != nil || s.StartWait != AgentPackageStartWaitBounded || s.StartWaitSeconds != 180 || s.AllowTenantOverride || s.GCUnreferencedObjects {
		t.Fatalf("legacy: %+v %v", s, err)
	}
	on, never, secs := true, AgentPackageStartWaitNever, 60
	next := AgentPackageSettingsUpdate{CLISource: AgentCLISourceImage, AllowTenantOverride: &on}.Apply(AgentPackageSettings{
		CLISource: AgentCLISourcePackage, StartWait: AgentPackageStartWaitAlways, StartWaitSeconds: 300, FetchVerifiedOnly: true,
	})
	if next.CLISource != AgentCLISourceImage || !next.AllowTenantOverride || next.StartWait != AgentPackageStartWaitAlways ||
		next.StartWaitSeconds != 300 || !next.FetchVerifiedOnly {
		t.Fatalf("apply: %+v", next)
	}
	next = AgentPackageSettingsUpdate{CLISource: AgentCLISourceImage, StartWait: &never, StartWaitSeconds: &secs}.Apply(next)
	if next.StartWait != never || next.StartWaitSeconds != 60 || next.Validate() != nil {
		t.Fatalf("apply wait: %+v", next)
	}
	for _, tc := range []struct {
		s    AgentPackageSettings
		want error
	}{
		{AgentPackageSettings{CLISource: "x", StartWait: "bounded", StartWaitSeconds: 180}, ErrInvalidAgentCLISource},
		{AgentPackageSettings{CLISource: "image", StartWait: "forever", StartWaitSeconds: 180}, ErrInvalidAgentPackageStartWait},
		{AgentPackageSettings{CLISource: "image", StartWait: "bounded", StartWaitSeconds: 9}, ErrInvalidAgentPackageStartWaitSeconds},
		{AgentPackageSettings{CLISource: "image", StartWait: "bounded", StartWaitSeconds: 1801}, ErrInvalidAgentPackageStartWaitSeconds},
		{AgentPackageSettings{CLISource: "image", StartWait: "always", StartWaitSeconds: 1800}, nil},
	} {
		if err := tc.s.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.s, err, tc.want)
		}
	}
}

func TestTenantAgentPackagePolicy(t *testing.T) {
	p, err := ParseTenantAgentPackagePolicy([]byte(`{}`))
	if err != nil || p != (TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "inherit"}) {
		t.Fatalf("defaults: %+v %v", p, err)
	}
	if _, err := ParseTenantAgentPackagePolicy([]byte(`{"cli_source":"x"}`)); !errors.Is(err, ErrInvalidTenantAgentCLISource) {
		t.Fatalf("invalid source: %v", err)
	}
	if _, err := ParseTenantAgentPackagePolicy([]byte(`{"compatible_fallback":"x"}`)); !errors.Is(err, ErrInvalidTenantCompatibleFallback) {
		t.Fatalf("invalid fallback: %v", err)
	}
	image := AgentPackageSettings{CLISource: AgentCLISourceImage}
	pkg := AgentPackageSettings{CLISource: AgentCLISourcePackage, CompatibleFallback: true}
	allow := AgentPackageSettings{CLISource: AgentCLISourceImage, AllowTenantOverride: true}
	for _, tc := range []struct {
		name         string
		platform     AgentPackageSettings
		tenant       TenantAgentPackagePolicy
		wantSource   string
		wantFallback bool
	}{
		{"default inherits image", image, TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "inherit"}, "image", false},
		{"override ignored when not allowed", image, TenantAgentPackagePolicy{CLISource: "package", CompatibleFallback: "inherit"}, "image", false},
		{"override applies when allowed", allow, TenantAgentPackagePolicy{CLISource: "package", CompatibleFallback: "inherit"}, "package", false},
		{"tenant image under platform package", AgentPackageSettings{CLISource: "package", AllowTenantOverride: true}, TenantAgentPackagePolicy{CLISource: "image", CompatibleFallback: "inherit"}, "image", false},
		{"fallback inherits platform", pkg, TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "inherit"}, "package", true},
		{"tenant disables fallback", pkg, TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "disabled"}, "package", false},
		{"tenant enables fallback", image, TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "enabled"}, "image", true},
	} {
		if got := EffectiveAgentCLISource(tc.platform, tc.tenant); got != tc.wantSource {
			t.Errorf("%s: source %s, want %s", tc.name, got, tc.wantSource)
		}
		if got := EffectiveCompatibleFallback(tc.platform, tc.tenant); got != tc.wantFallback {
			t.Errorf("%s: fallback %v", tc.name, got)
		}
	}
	inherit := TenantAgentPackagePolicy{CLISource: "inherit", CompatibleFallback: "inherit"}
	toPkg := TenantAgentPackagePolicy{CLISource: "package", CompatibleFallback: "inherit"}
	if err := toPkg.CheckChange(inherit, image, true); !errors.Is(err, ErrTenantAgentCLISourceNotOverridable) {
		t.Fatalf("not overridable: %v", err)
	}
	if err := toPkg.CheckChange(inherit, allow, false); !errors.Is(err, ErrAgentPackagesNeedObjectStorage) {
		t.Fatalf("no object storage: %v", err)
	}
	if err := toPkg.CheckChange(inherit, allow, true); err != nil {
		t.Fatalf("allowed: %v", err)
	}
	if err := toPkg.CheckChange(toPkg, image, false); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	if err := inherit.CheckChange(toPkg, image, false); err != nil {
		t.Fatalf("back to inherit: %v", err)
	}
	on, fb := true, "enabled"
	got := TenantAgentPackagePolicyUpdate{MemberVersionChoice: &on, CompatibleFallback: &fb}.Apply(inherit)
	if !got.MemberVersionChoice || got.CompatibleFallback != "enabled" || got.CLISource != "inherit" {
		t.Fatalf("apply: %+v", got)
	}
}

func TestMemberAgentVersions(t *testing.T) {
	got, err := NormalizeMemberAgentVersions(map[string]string{"claude-code": " 2.1.300 ", "codex": ""})
	if err != nil || len(got) != 1 || got["claude-code"] != "2.1.300" {
		t.Fatalf("normalize: %v %v", got, err)
	}
	if _, err := NormalizeMemberAgentVersions(map[string]string{"cursor": "1.0.0"}); !errors.Is(err, ErrMemberAgentVersionAgent) {
		t.Fatalf("agent: %v", err)
	}
	if okMap, err := NormalizeMemberAgentVersions(map[string]string{"opencode": "2.4.6"}); err != nil || okMap["opencode"] != "2.4.6" {
		t.Fatalf("opencode allowed in D-146: %v %v", okMap, err)
	}
	if _, err := NormalizeMemberAgentVersions(map[string]string{"codex": "../x"}); !errors.Is(err, ErrMemberAgentVersionInvalid) {
		t.Fatalf("version: %v", err)
	}
	if m := ParseMemberAgentVersions([]byte(`{"codex":"0.1.0"}`)); m["codex"] != "0.1.0" {
		t.Fatalf("parse: %v", m)
	}
	if m := ParseMemberAgentVersions([]byte(`not json`)); len(m) != 0 {
		t.Fatalf("parse invalid: %v", m)
	}

	versions := []AgentVersionRef{
		{ID: "v4", Version: "4.0.0", Status: AgentVersionBlocked, Channel: "stable"},
		{ID: "v3", Version: "3.0.0", Status: AgentVersionPublished, Channel: "beta"},
		{ID: "v2", Version: "2.0.0", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "v1", Version: "1.0.0", Status: AgentVersionDeprecated, Channel: "stable"},
		{ID: "v0", Version: "0.9.0", Status: AgentVersionPublished, Channel: "stable"},
	}
	for _, tc := range []struct {
		name, member, pinned, channel, want string
	}{
		{"no choice follows channel", "", "", "stable", "v2"},
		{"member choice wins over pin", "0.9.0", "v2", "stable", "v0"},
		{"deprecated choice falls back to channel", "1.0.0", "", "stable", "v2"},
		{"blocked choice falls back to pin", "4.0.0", "v0", "stable", "v0"},
		{"unknown choice falls back to channel", "9.9.9", "", "beta", "v3"},
	} {
		if got := ResolveBuiltinAgentVersion(versions, tc.member, tc.pinned, tc.channel); got.ID != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got.ID, tc.want)
		}
	}

	below := func(limit string) func(AgentVersionRef) bool {
		return func(v AgentVersionRef) bool { return v.Version < limit }
	}
	if got := CompatibleChannelVersion(versions, "stable", below("2.0.0")); got.ID != "v0" {
		t.Fatalf("stable fallback: %+v", got)
	}
	if got := CompatibleChannelVersion(versions, "beta", below("3.0.0")); got.ID != "v2" {
		t.Fatalf("beta fallback to stable: %+v", got)
	}
	if got := CompatibleChannelVersion(versions, "stable", below("0.0.1")); got.ID != "" {
		t.Fatalf("none compatible: %+v", got)
	}
}

func TestCheckArtifactVerified(t *testing.T) {
	for _, status := range []string{AgentVersionDiscovered, AgentVersionTesting, AgentVersionVerified, AgentVersionPublished, AgentVersionDeprecated} {
		if err := CheckArtifactVerified(status, false); err != nil {
			t.Errorf("default %s: %v", status, err)
		}
		err := CheckArtifactVerified(status, true)
		unverified := status == AgentVersionDiscovered || status == AgentVersionTesting
		if unverified != errors.Is(err, ErrArtifactVersionUnverified) {
			t.Errorf("verified-only %s: %v", status, err)
		}
	}
}

func TestMemberVersionNotApplied(t *testing.T) {
	pkgs := []string{RuntimeFeatureTrustedIssuer, RuntimeFeatureAgentPackages}
	for _, tc := range []struct {
		name     string
		source   string
		objects  bool
		features []string
		target   string
		want     string
	}{
		{"applies on docker", AgentCLISourcePackage, true, pkgs, "docker", ""},
		{"applies on ssh", AgentCLISourcePackage, true, pkgs, "ssh", ""},
		{"image source", AgentCLISourceImage, true, pkgs, "docker", MemberVersionNotAppliedImage},
		{"no object storage", AgentCLISourcePackage, false, pkgs, "docker", MemberVersionNotAppliedImage},
		{"runtime without agent-packages", AgentCLISourcePackage, true, []string{RuntimeFeatureTrustedIssuer}, "docker", MemberVersionNotAppliedRuntime},
		{"kubernetes", AgentCLISourcePackage, true, pkgs, "kubernetes", MemberVersionNotAppliedTarget},
		{"sandbox", AgentCLISourcePackage, true, pkgs, "sandbox", MemberVersionNotAppliedTarget},
		{"not placed", AgentCLISourcePackage, true, pkgs, "", MemberVersionNotAppliedTarget},
		{"image wins over target", AgentCLISourceImage, true, nil, "kubernetes", MemberVersionNotAppliedImage},
	} {
		if got := MemberVersionNotApplied(tc.source, tc.objects, tc.features, tc.target); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMemberAgentVersionOptions(t *testing.T) {
	versions := []AgentVersionRef{
		{ID: "a", Version: "2.1.300", Status: AgentVersionPublished, Channel: "beta"},
		{ID: "b", Version: "2.1.290", Status: AgentVersionDeprecated, Channel: "stable"},
		{ID: "c", Version: "2.1.288", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "d", Version: "2.1.287", Status: AgentVersionBlocked, Channel: "stable"},
		{ID: "e", Version: "2.1.286", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "f", Version: "2.1.285", Status: AgentVersionVerified, Channel: "stable"},
	}
	got := MemberAgentVersionOptions(versions, func(v AgentVersionRef) bool { return v.ID != "c" })
	ids := ""
	for _, v := range got {
		ids += v.ID
	}
	if ids != "ae" {
		t.Fatalf("options: got %q, want published and compatible in order (ae)", ids)
	}
	if got := MemberAgentVersionOptions(nil, func(AgentVersionRef) bool { return true }); got == nil || len(got) != 0 {
		t.Fatalf("empty: %#v", got)
	}
}
