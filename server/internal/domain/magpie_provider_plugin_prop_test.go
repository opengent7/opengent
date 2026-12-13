package domain

import (
	"fmt"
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

		// Bare (unpinned) spec must NEVER be admitted via tenant delegation.
		bareRes := EvaluateProviderPluginAdmission(base, validIntegrity, plat, ten)
		if bareRes.Allowed {
			t.Fatalf("unpinned community plugin %q must never be admitted via tenant approval: %+v", base, bareRes)
		}
	})
}
