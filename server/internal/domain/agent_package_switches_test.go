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
