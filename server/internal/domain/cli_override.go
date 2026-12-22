package domain

import (
	"errors"
	"fmt"
	"strings"
)

const (
	CLIOverrideStatusPublished = "published"
	CLIOverrideStatusBlocked   = "blocked"
)

var (
	ErrUnsupportedCLIOverrideDriver = errors.New("provider driver does not support channel-C CLI overrides")
	ErrCLIOverrideNPMNotAllowed     = errors.New("this provider driver only accepts binary CLI override packages")
)

type CLIOverrideSpec struct {
	Driver     string
	Key        string
	Bin        string
	NPMPackage string
	Manifest   string
}

var cliOverrideSpecs = map[string]CLIOverrideSpec{
	ProviderDriverClaudeAgent: {
		Driver:     ProviderDriverClaudeAgent,
		Key:        "claude-code",
		Bin:        "claude",
		NPMPackage: "@anthropic-ai/claude-code",
	},
	ProviderDriverCodex: {
		Driver:     ProviderDriverCodex,
		Key:        "codex",
		Bin:        "codex",
		NPMPackage: "@openai/codex",
	},
	ProviderDriverOpenCode: {
		Driver:     ProviderDriverOpenCode,
		Key:        "opencode",
		Bin:        "opencode",
		NPMPackage: "@opencode/cli",
	},
	ProviderDriverPi: {
		Driver:     ProviderDriverPi,
		Key:        "pi",
		Bin:        "pi",
		NPMPackage: "@earendil-works/pi-coding-agent",
	},
	ProviderDriverAntigravity: {
		Driver:   ProviderDriverAntigravity,
		Key:      "antigravity",
		Bin:      "agy",
		Manifest: "antigravity",
	},
}

func LookupCLIOverrideSpec(driver string) (CLIOverrideSpec, bool) {
	spec, ok := cliOverrideSpecs[driver]
	return spec, ok
}

func LookupCLIOverrideSpecByKey(key string) (CLIOverrideSpec, bool) {
	for _, spec := range cliOverrideSpecs {
		if spec.Key == key {
			return spec, true
		}
	}
	return CLIOverrideSpec{}, false
}

func NormalizeCLIOverride(driver, version string, in AgentPackages) (CLIOverrideSpec, AgentPackages, error) {
	spec, ok := LookupCLIOverrideSpec(driver)
	if !ok {
		return CLIOverrideSpec{}, AgentPackages{}, fmt.Errorf("%w: %q", ErrUnsupportedCLIOverrideDriver, driver)
	}
	version = strings.TrimSpace(version)
	if err := ValidateVersion(version); err != nil {
		return CLIOverrideSpec{}, AgentPackages{}, err
	}
	if spec.NPMPackage == "" && (in.NPM != "" || in.Integrity != "" || len(in.PlatformPackages) > 0) {
		return CLIOverrideSpec{}, AgentPackages{}, ErrCLIOverrideNPMNotAllowed
	}
	pkgs, err := NormalizeAgentPackages(AgentKindACP, &ACPSpec{NPMPackage: spec.NPMPackage}, version, in)
	if err != nil {
		return CLIOverrideSpec{}, AgentPackages{}, err
	}
	return spec, pkgs, nil
}

func CLIOverrideSatisfiesRuntimeConstraint(version, runtimeConstraint string) bool {
	c, ok := compileRuntimeAgentConstraint(runtimeConstraint)
	if !ok {
		return false
	}
	if c == nil {
		return true
	}
	sv, err := ParseAgentSemver(version)
	if err != nil {
		return false
	}
	return c.Check(sv)
}
