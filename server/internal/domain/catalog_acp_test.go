package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestNormalizeAgentPackages(t *testing.T) {
	spec := &ACPSpec{RegistryID: "qwen-code", NPMPackage: "@qwen-code/qwen-code"}
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	sum := strings.Repeat("ab", 32)
	sum512 := strings.Repeat("cd", 64)
	bin := func(platform, u, s, cmd string) AgentPackages {
		return AgentPackages{Binary: map[string]BinaryPackage{platform: {URL: u, SHA256: s, Command: cmd}}}
	}
	bin512 := func(platform, u, s512, cmd string) AgentPackages {
		return AgentPackages{Binary: map[string]BinaryPackage{platform: {URL: u, SHA512: s512, Command: cmd}}}
	}
	cases := []struct {
		name string
		kind string
		spec *ACPSpec
		in   AgentPackages
		want error
	}{
		{"builtin without packages", AgentKindBuiltin, nil, AgentPackages{}, nil},
		{"builtin with packages", AgentKindBuiltin, nil, AgentPackages{NPM: "@anthropic-ai/claude-code@0.5.0", Integrity: integrity}, nil},
		{"acp missing packages", AgentKindACP, spec, AgentPackages{}, ErrPackagesRequired},
		{"acp npm ok", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@0.5.0", Integrity: integrity}, nil},
		{"acp npm unscoped ok without spec package", AgentKindACP, &ACPSpec{}, AgentPackages{NPM: "some-agent@0.5.0", Integrity: integrity}, nil},
		{"acp npm other package", AgentKindACP, spec, AgentPackages{NPM: "@evil/qwen-code@0.5.0", Integrity: integrity}, ErrInvalidNPMSpec},
		{"acp npm version mismatch", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@0.6.0", Integrity: integrity}, ErrInvalidNPMSpec},
		{"acp npm range", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@^0.5.0", Integrity: integrity}, ErrInvalidNPMSpec},
		{"acp npm no version", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code", Integrity: integrity}, ErrInvalidNPMSpec},
		{"acp npm missing integrity", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@0.5.0"}, ErrInvalidIntegrity},
		{"acp npm sha1 integrity", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@0.5.0", Integrity: "sha1-" + strings.Repeat("A", 27) + "="}, ErrInvalidIntegrity},
		{"acp integrity without npm", AgentKindACP, spec, AgentPackages{Integrity: integrity}, ErrInvalidNPMSpec},
		{"acp npm and binary", AgentKindACP, spec, AgentPackages{NPM: "@qwen-code/qwen-code@0.5.0", Integrity: integrity, Binary: bin("linux-x64", "https://example.com/a.tgz", sum, "bin/qwen").Binary}, ErrPackagesAmbiguous},
		{"acp binary ok", AgentKindACP, spec, bin("linux-arm64", "https://github.com/o/r/releases/download/v0.5.0/a.tar.gz", sum, "dist/qwen"), nil},
		{"acp binary sha512 ok", AgentKindACP, spec, bin512("linux-x64", "https://storage.googleapis.com/antigravity-public/antigravity-cli/0.5.0-1/linux-x64/cli_linux_x64.tar.gz", sum512, "antigravity"), nil},
		{"acp binary both digests ok", AgentKindACP, spec, AgentPackages{Binary: map[string]BinaryPackage{"linux-x64": {URL: "https://example.com/a.tgz", SHA256: sum, SHA512: sum512, Command: "antigravity"}}}, nil},
		{"acp binary bad sha512", AgentKindACP, spec, bin512("linux-x64", "https://example.com/a.tgz", "abc", "antigravity"), ErrInvalidSHA512},
		{"acp binary upper sha512", AgentKindACP, spec, bin512("linux-x64", "https://example.com/a.tgz", strings.ToUpper(sum512), "antigravity"), ErrInvalidSHA512},
		{"acp binary bad platform", AgentKindACP, spec, bin("darwin-arm64", "https://example.com/a.tgz", sum, "qwen"), ErrInvalidBinaryPlatform},
		{"acp binary http", AgentKindACP, spec, bin("linux-x64", "http://example.com/a.tgz", sum, "qwen"), ErrInvalidBinaryURL},
		{"acp binary relative url", AgentKindACP, spec, bin("linux-x64", "/a.tgz", sum, "qwen"), ErrInvalidBinaryURL},
		{"acp binary userinfo", AgentKindACP, spec, bin("linux-x64", "https://u:p@example.com/a.tgz", sum, "qwen"), ErrInvalidBinaryURL},
		{"acp binary missing sha", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", "", "qwen"), ErrInvalidSHA256},
		{"acp binary upper sha", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", strings.ToUpper(sum), "qwen"), ErrInvalidSHA256},
		{"acp binary absolute cmd", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", sum, "/usr/bin/qwen"), ErrInvalidBinaryCommand},
		{"acp binary escaping cmd", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", sum, "../qwen"), ErrInvalidBinaryCommand},
		{"acp binary unclean cmd", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", sum, "bin/../../qwen"), ErrInvalidBinaryCommand},
		{"acp binary empty cmd", AgentKindACP, spec, bin("linux-x64", "https://example.com/a.tgz", sum, ""), ErrInvalidBinaryCommand},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NormalizeAgentPackages(tc.kind, tc.spec, "0.5.0", tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err == nil && tc.kind == AgentKindACP && out.Empty() {
				t.Fatalf("normalized packages are empty")
			}
		})
	}
}

func TestNormalizeAgentPackagesForDefinitionBinaryOnly(t *testing.T) {
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	sum512 := strings.Repeat("ef", 64)

	if _, err := NormalizeAgentPackagesForDefinition(AgentKindBuiltin, "", true, "1.5.27", AgentPackages{
		NPM: "agy@1.5.27", Integrity: integrity,
	}); !errors.Is(err, ErrAgentNPMNotAllowed) {
		t.Fatalf("expected ErrAgentNPMNotAllowed, got %v", err)
	}
	if _, err := NormalizeAgentPackagesForDefinition(AgentKindBuiltin, "", true, "1.5.27", AgentPackages{
		PlatformPackages: map[string][]PlatformNPMPackage{"linux-x64": {{NPM: "agy-x64@1.5.27", Integrity: integrity}}},
	}); !errors.Is(err, ErrAgentNPMNotAllowed) {
		t.Fatalf("expected ErrAgentNPMNotAllowed for platform_packages, got %v", err)
	}
	out, err := NormalizeAgentPackagesForDefinition(AgentKindBuiltin, "", true, "1.5.27", AgentPackages{})
	if err != nil || !out.Empty() {
		t.Fatalf("empty builtin packages must be allowed: out=%+v err=%v", out, err)
	}
	out, err = NormalizeAgentPackagesForDefinition(AgentKindBuiltin, "", true, "1.5.27", AgentPackages{
		Binary: map[string]BinaryPackage{
			"linux-x64": {URL: "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-1/linux-x64/cli_linux_x64.tar.gz", SHA512: sum512, Command: "antigravity"},
		},
	})
	if err != nil || out.Binary["linux-x64"].SHA512 != sum512 || out.Binary["linux-x64"].SHA256 != "" {
		t.Fatalf("binary sha512 failed: out=%+v err=%v", out, err)
	}
}

func TestNormalizeAgentPackagesTrims(t *testing.T) {
	integrity := "sha512-" + strings.Repeat("b", 86) + "=="
	out, err := NormalizeAgentPackages(AgentKindACP, nil, "1.0.0", AgentPackages{NPM: " pkg@1.0.0 ", Integrity: " " + integrity})
	if err != nil || out.NPM != "pkg@1.0.0" || out.Integrity != integrity || out.Binary != nil {
		t.Fatalf("got %+v, %v", out, err)
	}
}

func TestEffectiveAgentVersion(t *testing.T) {
	vs := []AgentVersionRef{
		{ID: "v4", Version: "0.4.0", Status: AgentVersionVerified},
		{ID: "v3", Version: "0.3.0", Status: AgentVersionPublished, Channel: "beta"},
		{ID: "v2", Version: "0.2.0", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "v1", Version: "0.1.0", Status: AgentVersionPublished, Channel: "stable"},
		{ID: "v0", Version: "0.0.9", Status: AgentVersionBlocked},
		{ID: "vd", Version: "0.0.8", Status: AgentVersionDeprecated},
	}
	cases := []struct {
		name, pinned, want string
		versions           []AgentVersionRef
	}{
		{"latest stable", "", "0.2.0", vs},
		{"pinned beta", "v3", "0.3.0", vs},
		{"pinned older stable", "v1", "0.1.0", vs},
		{"pinned then deprecated exits candidates", "vd", "", vs},
		{"pinned then blocked", "v0", "", vs},
		{"pinned unknown", "nope", "", vs},
		{"no stable", "", "", vs[:2]},
		{"no versions", "", "", nil},
	}
	for _, tc := range cases {
		if got := EffectiveAgentVersion(tc.versions, tc.pinned); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTenantAgentEnabled(t *testing.T) {
	cases := []struct {
		kind                string
		configured, enabled bool
		want                bool
	}{
		{AgentKindBuiltin, false, false, true},
		{AgentKindBuiltin, true, false, true},
		{AgentKindACP, false, false, false},
		{AgentKindACP, false, true, false},
		{AgentKindACP, true, false, false},
		{AgentKindACP, true, true, true},
	}
	for _, tc := range cases {
		if got := TenantAgentEnabled(tc.kind, tc.configured, tc.enabled); got != tc.want {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

func TestNormalizeRuntimeFeaturesACP(t *testing.T) {
	got, err := NormalizeRuntimeFeatures([]string{"acp:qwen-code", "trusted_issuer", "acp:qwen-code"})
	if err != nil || len(got) != 2 || got[0] != "acp:qwen-code" {
		t.Fatalf("got %v err %v", got, err)
	}
	for _, f := range []string{"acp:gemini", "acp:", "acp:anything"} {
		if _, err := NormalizeRuntimeFeatures([]string{f}); !errors.Is(err, ErrUnknownRuntimeFeature) {
			t.Errorf("%q: err = %v", f, err)
		}
	}
}

func TestACPDelivery(t *testing.T) {
	npm := AgentPackages{NPM: "@qwen-code/qwen-code@0.25.3", Integrity: "sha512-x"}
	base := ACPDeliveryInput{
		Key: "qwen-code", Enabled: true, RuntimeFeatures: []string{"trusted_issuer", "acp:qwen-code"}, Version: "0.25.3",
		Packages: npm, RequiredProviderType: "openai", ProviderTypes: []string{"anthropic", "openai"},
	}
	cases := []struct {
		name   string
		mutate func(*ACPDeliveryInput)
		ok     bool
		reason string
	}{
		{name: "delivered", mutate: func(*ACPDeliveryInput) {}, ok: true},
		{name: "disabled is silent", mutate: func(in *ACPDeliveryInput) { in.Enabled = false; in.ProviderTypes = nil }},
		{name: "runtime without the feature", mutate: func(in *ACPDeliveryInput) { in.RuntimeFeatures = []string{"trusted_issuer"} }, reason: ACPSkipRuntimeUnsupported},
		{name: "old runtime without features", mutate: func(in *ACPDeliveryInput) { in.RuntimeFeatures = nil }, reason: ACPSkipRuntimeUnsupported},
		{name: "no published version", mutate: func(in *ACPDeliveryInput) { in.Version = "" }, reason: ACPSkipNoVersion},
		{name: "version without packages", mutate: func(in *ACPDeliveryInput) { in.Packages = AgentPackages{} }, reason: ACPSkipNoVersion},
		{name: "provider missing", mutate: func(in *ACPDeliveryInput) { in.ProviderTypes = []string{"anthropic"} }, reason: ACPSkipModelProviderMissing},
		{name: "no provider type in spec", mutate: func(in *ACPDeliveryInput) { in.RequiredProviderType = "" }, reason: ACPSkipModelProviderMissing},
		{name: "feature of another agent", mutate: func(in *ACPDeliveryInput) { in.Key = "gemini" }, reason: ACPSkipRuntimeUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			tc.mutate(&in)
			ok, reason := ACPDelivery(in)
			if ok != tc.ok || reason != tc.reason {
				t.Fatalf("got (%v, %q), want (%v, %q)", ok, reason, tc.ok, tc.reason)
			}
		})
	}
}

func TestAgentPackageDomains(t *testing.T) {
	cases := []struct {
		name     string
		pkgs     AgentPackages
		registry string
		want     []string
	}{
		{name: "npm default", pkgs: AgentPackages{NPM: "a@1"}, registry: "https://registry.npmjs.org/", want: []string{"registry.npmjs.org"}},
		{name: "npm mirror", pkgs: AgentPackages{NPM: "a@1"}, registry: "https://Registry.NPMMirror.com/", want: []string{"registry.npmmirror.com"}},
		{name: "binary hosts deduplicated", pkgs: AgentPackages{Binary: map[string]BinaryPackage{
			"linux-x64": {URL: "https://dl.example.com/x64.tgz"}, "linux-arm64": {URL: "https://dl.example.com:8443/arm.tgz"},
		}}, want: []string{"dl.example.com"}},
		{name: "nothing", pkgs: AgentPackages{}, registry: "https://registry.npmjs.org/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgentPackageDomains(tc.pkgs, tc.registry); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
