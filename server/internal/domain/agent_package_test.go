package domain

import (
	"errors"
	"testing"
)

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
