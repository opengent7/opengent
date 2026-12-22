package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeCLIOverride(t *testing.T) {
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	sha := strings.Repeat("a", 64)

	spec, pkgs, err := NormalizeCLIOverride(ProviderDriverOpenCode, "2.4.7", AgentPackages{
		NPM:       "@opencode/cli@2.4.7",
		Integrity: integrity,
	})
	if err != nil {
		t.Fatalf("opencode npm override failed: %v", err)
	}
	if spec.Key != "opencode" || spec.Bin != "opencode" || pkgs.NPM != "@opencode/cli@2.4.7" {
		t.Fatalf("unexpected result: spec=%+v pkgs=%+v", spec, pkgs)
	}

	if _, _, err := NormalizeCLIOverride(ProviderDriverAntigravity, "1.5.27", AgentPackages{
		NPM:       "agy@1.5.27",
		Integrity: integrity,
	}); !errors.Is(err, ErrCLIOverrideNPMNotAllowed) {
		t.Fatalf("expected ErrCLIOverrideNPMNotAllowed, got %v", err)
	}
	spec, pkgs, err = NormalizeCLIOverride(ProviderDriverAntigravity, "1.5.27", AgentPackages{
		Binary: map[string]BinaryPackage{
			"linux-x64": {URL: "https://storage.googleapis.com/antigravity-public/agy.tar.gz", SHA256: sha, Command: "bin/agy"},
		},
	})
	if err != nil || spec.Key != "antigravity" || spec.Bin != "agy" || spec.Manifest != "antigravity" || len(pkgs.Binary) != 1 {
		t.Fatalf("antigravity binary override failed: spec=%+v pkgs=%+v err=%v", spec, pkgs, err)
	}
	sha512Hex := strings.Repeat("b", 128)
	spec, pkgs, err = NormalizeCLIOverride(ProviderDriverAntigravity, "1.5.28", AgentPackages{
		Binary: map[string]BinaryPackage{
			"linux-x64": {URL: "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-1/linux-x64/cli_linux_x64.tar.gz", SHA512: sha512Hex, Command: "antigravity"},
		},
	})
	if err != nil || pkgs.Binary["linux-x64"].SHA512 != sha512Hex || pkgs.Binary["linux-x64"].SHA256 != "" {
		t.Fatalf("antigravity sha512 binary override failed: spec=%+v pkgs=%+v err=%v", spec, pkgs, err)
	}

	if _, _, err := NormalizeCLIOverride(ProviderDriverClaudeAgent, "2.1.305", AgentPackages{
		NPM:       "@evil/claude-code@2.1.305",
		Integrity: integrity,
	}); !errors.Is(err, ErrInvalidNPMSpec) {
		t.Fatalf("expected ErrInvalidNPMSpec, got %v", err)
	}

	if _, _, err := NormalizeCLIOverride(ProviderDriverACPRegistry, "1.0.0", AgentPackages{
		NPM:       "@qwen-code/qwen-code@1.0.0",
		Integrity: integrity,
	}); !errors.Is(err, ErrUnsupportedCLIOverrideDriver) {
		t.Fatalf("expected ErrUnsupportedCLIOverrideDriver, got %v", err)
	}
}

func TestCLIOverrideSatisfiesRuntimeConstraint(t *testing.T) {
	cases := []struct {
		version    string
		constraint string
		want       bool
	}{
		{"2.4.7", "", true},
		{"2.4.7", ">=2.4.0 <2.5.0", true},
		{"2.5.0", ">=2.4.0 <2.5.0", false},
		{"2.4.7", ">=2.4.8", false},
		{"not-semver", ">=2.0.0", false},
		{"2.4.7", "invalid-constraint!!", false},
	}
	for _, tc := range cases {
		if got := CLIOverrideSatisfiesRuntimeConstraint(tc.version, tc.constraint); got != tc.want {
			t.Errorf("CLIOverrideSatisfiesRuntimeConstraint(%q, %q) = %v, want %v", tc.version, tc.constraint, got, tc.want)
		}
	}
}
