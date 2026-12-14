package domain

import (
	"errors"
	"testing"
)

func TestParseAgentPackageSettings(t *testing.T) {
	s, err := ParseAgentPackageSettings(nil)
	if err != nil || s.CLISource != AgentCLISourceImage || s.AutoFetchOnPublish || s.PackageMode() {
		t.Fatalf("default: %+v %v", s, err)
	}
	s, err = ParseAgentPackageSettings([]byte(`{"cli_source":"package","auto_fetch_on_publish":true}`))
	if err != nil || !s.PackageMode() || !s.AutoFetchOnPublish {
		t.Fatalf("package: %+v %v", s, err)
	}
	if _, err := ParseAgentPackageSettings([]byte(`{"cli_source":"npm"}`)); !errors.Is(err, ErrInvalidAgentCLISource) {
		t.Fatalf("invalid source: %v", err)
	}
	if _, err := ParseAgentPackageSettings([]byte(`[`)); err == nil {
		t.Fatal("bad json accepted")
	}
}

func TestBuiltinAgentVersion(t *testing.T) {
	vs := []AgentVersionRef{
		{ID: "v6", Version: "2.6.0", Status: AgentVersionVerified},
		{ID: "v5", Version: "2.5.0", Status: AgentVersionPublished, Channel: "beta"},
		{ID: "v4", Version: "2.4.0", Status: AgentVersionBlocked, Channel: "stable"},
		{ID: "v3", Version: "2.3.0", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "v2", Version: "2.2.0", Status: AgentVersionDeprecated},
		{ID: "v1", Version: "2.1.0", Status: AgentVersionPublished, Channel: "stable"},
	}
	stableOnly := []AgentVersionRef{vs[3], vs[5]}
	cases := []struct {
		name     string
		versions []AgentVersionRef
		pinned   string
		channel  string
		want     string
	}{
		{"stable latest", vs, "", "stable", "2.3.0"},
		{"beta latest", vs, "", "beta", "2.5.0"},
		{"beta falls back to stable", stableOnly, "", "beta", "2.3.0"},
		{"pinned published", vs, "v1", "beta", "2.1.0"},
		{"pinned deprecated falls back to channel", vs, "v2", "stable", "2.3.0"},
		{"pinned blocked falls back to channel", vs, "v4", "stable", "2.3.0"},
		{"pinned unknown falls back", vs, "gone", "beta", "2.5.0"},
		{"pinned unpublished falls back", vs, "v6", "stable", "2.3.0"},
		{"no versions", nil, "", "stable", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := BuiltinAgentVersion(c.versions, c.pinned, c.channel).Version; got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestAgentVersionCompatible(t *testing.T) {
	cases := []struct {
		name                               string
		agent, compat, runtime, agentLimit string
		want                               bool
	}{
		{"no constraints", "2.1.300", "", "rt-1.0.0", "", true},
		{"runtime satisfies", "2.1.300", ">=rt-1.3.0", "rt-1.3.2", "", true},
		{"runtime too old", "2.1.300", ">=rt-1.3.0", "rt-1.2.9", "", false},
		{"plain runtime versions", "2.1.300", ">=0.3.0", "0.3.1", "", true},
		{"agent within runtime range", "0.162.1", "", "rt-1.0.0", ">=0.150.0 <0.200.0", true},
		{"agent outside runtime range", "0.210.0", "", "rt-1.0.0", ">=0.150.0 <0.200.0", false},
		{"unparsable constraint", "2.1.300", "newest", "rt-1.0.0", "", false},
		{"unparsable runtime version", "2.1.300", ">=1.0.0", "main", "", false},
		{"unparsable agent version", "nightly", "", "rt-1.0.0", ">=1.0.0", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AgentVersionCompatible(c.agent, c.compat, c.runtime, c.agentLimit); got != c.want {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestPlanAgentPackage(t *testing.T) {
	v := AgentVersionRef{ID: "v1", Version: "2.1.300", Status: AgentVersionPublished, Channel: "stable"}
	cases := []struct {
		name   string
		in     AgentPackagePlanInput
		ok     bool
		reason string
	}{
		{"ready", AgentPackagePlanInput{Version: v, RuntimeVersion: "rt-1.0.0", ReadyPlatforms: []string{"linux-x64"}}, true, ""},
		{"no version", AgentPackagePlanInput{RuntimeVersion: "rt-1.0.0"}, false, AgentPackageNoVersion},
		{"incompatible", AgentPackagePlanInput{Version: v, CompatibleRuntime: ">=rt-2.0.0", RuntimeVersion: "rt-1.0.0", ReadyPlatforms: []string{"linux-x64"}}, false, AgentPackageIncompatible},
		{"not fetched", AgentPackagePlanInput{Version: v, RuntimeVersion: "rt-1.0.0"}, false, AgentPackageNotFetched},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ok, reason := PlanAgentPackage(c.in)
			if ok != c.ok || reason != c.reason {
				t.Fatalf("got %v %q, want %v %q", ok, reason, c.ok, c.reason)
			}
		})
	}
}

func TestValidateTenantAgentUpdate(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		enabled bool
		pinned  string
		channel string
		want    error
	}{
		{"builtin enable", AgentKindBuiltin, true, "", "", ErrTenantAgentBuiltinEnable},
		{"builtin pin", AgentKindBuiltin, false, AgentVersionPublished, "", nil},
		{"builtin channel", AgentKindBuiltin, false, "", "beta", nil},
		{"builtin bad channel", AgentKindBuiltin, false, "", "nightly", ErrInvalidChannel},
		{"builtin pin unpublished", AgentKindBuiltin, false, AgentVersionVerified, "", ErrPinnedVersionNotPublished},
		{"acp enable", AgentKindACP, true, "", "", nil},
		{"acp pin", AgentKindACP, false, AgentVersionPublished, "", nil},
		{"acp pin deprecated", AgentKindACP, false, AgentVersionDeprecated, "", ErrPinnedVersionNotPublished},
		{"acp pin blocked", AgentKindACP, false, AgentVersionBlocked, "", ErrPinnedVersionNotPublished},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := ValidateTenantAgentUpdate(c.kind, c.enabled, c.pinned, c.channel); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
	if err := ValidateTenantAgentUpdate(AgentKindACP, false, "", "beta"); err == nil {
		t.Fatal("ACP channel accepted")
	}
}

func TestAgentPackageTargetsAndEnv(t *testing.T) {
	if !TargetSupportsAgentPackages("docker") || !TargetSupportsAgentPackages("ssh") || TargetSupportsAgentPackages("kubernetes") ||
		TargetSupportsAgentPackages("sandbox") || TargetSupportsAgentPackages("") {
		t.Fatal("TargetSupportsAgentPackages")
	}
	if got := AgentPackageEnvName("claude-code"); got != "OPENGENT_AGENT_HOME_CLAUDE_CODE" {
		t.Fatalf("env name: %s", got)
	}
}

func TestAgentPackageSkipWarns(t *testing.T) {
	cases := []struct {
		reason string
		pinned bool
		want   bool
	}{
		{AgentPackageNoVersion, false, false},
		{AgentPackageNoVersion, true, true},
		{AgentPackageIncompatible, false, true},
		{AgentPackageNotFetched, false, true},
		{AgentPackageNotInstalled, false, true},
		{AgentPackageNotFetched, true, true},
	}
	for _, c := range cases {
		if got := AgentPackageSkipWarns(c.reason, c.pinned); got != c.want {
			t.Errorf("AgentPackageSkipWarns(%s, %v) = %v, want %v", c.reason, c.pinned, got, c.want)
		}
	}
}

func TestAgentPackageSettingsObjectStorage(t *testing.T) {
	img := AgentPackageSettings{CLISource: AgentCLISourceImage}
	pkg := AgentPackageSettings{CLISource: AgentCLISourcePackage}
	cases := []struct {
		name      string
		next      AgentPackageSettings
		prev      AgentPackageSettings
		storage   bool
		wantErr   bool
		effective bool
		reason    string
	}{
		{"image without storage", img, img, false, false, true, ""},
		{"switch to package without storage", pkg, img, false, true, false, AgentPackagesIneffectiveNoObjectStorage},
		{"switch to package with storage", pkg, img, true, false, true, ""},
		{"keep package after storage removed", pkg, pkg, false, false, false, AgentPackagesIneffectiveNoObjectStorage},
		{"back to image without storage", img, pkg, false, false, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.next.CheckChange(c.prev, c.storage)
			if (err != nil) != c.wantErr || (err != nil && !errors.Is(err, ErrAgentPackagesNeedObjectStorage)) {
				t.Fatalf("CheckChange: %v", err)
			}
			if ok, reason := c.next.Effective(c.storage); ok != c.effective || reason != c.reason {
				t.Fatalf("Effective = %v %q", ok, reason)
			}
		})
	}
}
