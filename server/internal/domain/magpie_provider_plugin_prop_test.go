package domain

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestCommunitySubscriptionPluginsNeverMatchWildcardsProp(t *testing.T) {
	bases := CommunitySubscriptionPluginBases()
	wildcards := []string{
		"*",
		"@magpie-community/*",
		"@*/*",
		"github:magpie-community/*",
		"github:yetone/*",
		"@opencode/*",
	}

	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		base := proptest.OneOf(g, bases...)
		spec := base
		if g.Bool() {
			spec = fmt.Sprintf("%s@%d.%d.%d", base, g.Int(0, 5), g.Int(0, 20), g.Int(0, 20))
		}
		allowlist := make([]string, 0, 4)
		n := g.Int(1, 4)
		for range n {
			allowlist = append(allowlist, proptest.OneOf(g, wildcards...))
		}
		if MagpiePluginSpecAllowed(spec, allowlist) {
			t.Fatalf("wildcard allowlist %v must NEVER match community subscription plugin %q", allowlist, spec)
		}
		plat := ModelGatewaySettings{
			AllowProviderPlugins:                  true,
			AllowTenantSubscriptionPluginApproval: g.Bool(),
			ProviderPluginAllowedSpecs:            allowlist,
		}
		ten := ModelGatewayD129Switches{
			ModelGatewayProviderPlugins: true,
		}
		res := EvaluateProviderPluginAdmission(spec, "", plat, ten)
		if res.Allowed {
			t.Fatalf("wildcard-only platform allowlist %v admitted community subscription plugin %q: %+v", allowlist, spec, res)
		}
	})
}

func TestTenantSubscriptionPluginApprovalRequiresPlatformDelegationProp(t *testing.T) {
	bases := CommunitySubscriptionPluginBases()
	const validIntegrity = "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	const otherIntegrity = "sha512-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB="
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		base := proptest.OneOf(g, bases...)
		pinned := fmt.Sprintf("%s@%d.%d.%d", base, g.Int(1, 3), g.Int(0, 9), g.Int(0, 9))

		platProviders := g.Bool()
		platDelegate := g.Bool()
		tenProviders := g.Bool()
		tosAck := g.Bool()
		matchIntegrity := g.Bool()

		plat := ModelGatewaySettings{
			AllowProviderPlugins:                  platProviders,
			AllowTenantSubscriptionPluginApproval: platDelegate,
			ProviderPluginAllowedSpecs:            []string{"*", "@magpie-community/*"},
		}
		ten := ModelGatewayD129Switches{
			ModelGatewayProviderPlugins: tenProviders,
			SubscriptionPluginApprovals: []SubscriptionPluginApproval{{
				Spec:        pinned,
				Integrity:   validIntegrity,
				TosAck:      tosAck,
				TosAckActor: "usr_admin",
				ApprovedAt:  now,
			}},
		}
		reqIntegrity := validIntegrity
		if !matchIntegrity {
			reqIntegrity = otherIntegrity
		}

		res := EvaluateProviderPluginAdmission(pinned, reqIntegrity, plat, ten)
		wantAllowed := platProviders && tenProviders && platDelegate && tosAck && matchIntegrity
		if res.Allowed != wantAllowed {
			t.Fatalf("admission mismatch for %s (plat=%v delegate=%v ten=%v tos=%v matchInt=%v): got %+v, want allowed=%v",
				pinned, platProviders, platDelegate, tenProviders, tosAck, matchIntegrity, res, wantAllowed)
		}
		if res.Allowed && !res.ViaTenantApproval {
			t.Fatalf("expected ViaTenantApproval=true when admitted solely via tenant approval")
		}

		bareRes := EvaluateProviderPluginAdmission(base, validIntegrity, plat, ten)
		if bareRes.Allowed {
			t.Fatalf("unpinned community plugin %q must never be admitted via tenant approval: %+v", base, bareRes)
		}
	})
}

func TestMagpiePluginExactPinAndIntegrityBoundaryMatrix(t *testing.T) {
	validSHA := strings.Repeat("a", 40)
	pinCases := []struct {
		spec string
		want bool
	}{
		{"@magpie-community/opencode-copilot-auth@1.2.3", true},
		{"@magpie-community/opencode-copilot-auth@0.0.1-rc.1+build.42", true},
		{"opencode-demo@2.0.0", true},
		{"github:owner/repo#" + validSHA, true},
		{"@magpie-community/opencode-copilot-auth@latest", false},
		{"@magpie-community/opencode-copilot-auth@next", false},
		{"@magpie-community/opencode-copilot-auth@^1.2.3", false},
		{"@magpie-community/opencode-copilot-auth@~1.2.3", false},
		{"@magpie-community/opencode-copilot-auth@1.2", false},
		{"@magpie-community/opencode-copilot-auth@1.2.x", false},
		{"@magpie-community/opencode-copilot-auth@01.2.3", false},
		{"@magpie-community/opencode-copilot-auth", false},
		{"github:owner/repo#main", false},
		{"github:owner/repo#v1.2.3", false},
		{"github:owner/repo#deadbeef", false},
		{"github:owner/repo", false},
	}
	for _, tc := range pinCases {
		if got := magpiePluginSpecHasPin(tc.spec); got != tc.want {
			t.Fatalf("magpiePluginSpecHasPin(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}

	const pinned = "@magpie-community/opencode-copilot-auth@1.2.3"
	const sha256Hex = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const sha256SRI = "sha256-ASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4mrze8="
	const sha384SRI = "sha384-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const sha512SRI = "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="
	for _, validInt := range []string{sha256Hex, sha256SRI, sha384SRI, sha512SRI} {
		if _, err := ValidateSubscriptionPluginIntegrity(validInt); err != nil {
			t.Fatalf("ValidateSubscriptionPluginIntegrity(%q): %v", validInt, err)
		}
	}
	if !EqualPluginIntegrityDigest(sha256Hex, sha256SRI) {
		t.Fatalf("expected equivalent sha256 hex and SRI digests to match")
	}
	if EqualPluginIntegrityDigest(sha256Hex, sha384SRI) || EqualPluginIntegrityDigest(sha384SRI, sha512SRI) {
		t.Fatalf("expected distinct algorithm digests not to match")
	}
	for _, badInt := range []string{"", "sha256:short", "sha256:GGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGG", "md5-12345678901234567890123456789012"} {
		if _, err := ValidateSubscriptionPluginIntegrity(badInt); err == nil {
			t.Fatalf("expected invalid integrity %q to be rejected", badInt)
		}
	}

	plat := ModelGatewaySettings{
		AllowProviderPlugins:                  true,
		AllowTenantSubscriptionPluginApproval: true,
	}
	ten := ModelGatewayD129Switches{
		ModelGatewayProviderPlugins: true,
		SubscriptionPluginApprovals: []SubscriptionPluginApproval{
			{Spec: pinned, Integrity: sha256SRI, TosAck: true},
			{Spec: pinned, Integrity: sha384SRI, TosAck: true},
			{Spec: pinned, Integrity: sha512SRI, TosAck: true},
		},
	}
	if res := EvaluateProviderPluginAdmission(pinned, "", plat, ten); res.Allowed || res.Reason != "integrity_mismatch" {
		t.Fatalf("empty integrity must be rejected by EvaluateProviderPluginAdmission, got %+v", res)
	}
	for _, cand := range []string{sha256Hex, sha256SRI, sha384SRI, sha512SRI} {
		if res := EvaluateProviderPluginAdmission(pinned, cand, plat, ten); !res.Allowed || !res.ViaTenantApproval {
			t.Fatalf("matching digest %q must be allowed, got %+v", cand, res)
		}
	}
	if res := EvaluateProviderPluginSpecAdmission(pinned, plat, ten); !res.Allowed || len(res.MatchedIntegrities) != 3 {
		t.Fatalf("spec admission preview should return all matched approval integrities, got %+v", res)
	}
}
