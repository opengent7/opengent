package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestEffectivePersonalLoginDriversFloorOverride(t *testing.T) {
	platOff := PlatformProviderPolicy{
		AllowPersonalProviderLogin:  false,
		AllowedPersonalLoginDrivers: []string{ProviderDriverClaudeAgent, ProviderDriverAntigravity},
	}
	tenantOn := ProviderPolicySwitches{
		AllowPersonalProviderLogin:  true,
		PersonalLoginDrivers:        []string{ProviderDriverClaudeAgent, ProviderDriverAntigravity},
		AllowMemberProviderRequests: true,
	}
	if got := EffectivePersonalLoginDrivers(platOff, tenantOn); len(got) != 0 {
		t.Fatalf("platform off must override tenant on, got %v", got)
	}

	platOn := PlatformProviderPolicy{
		AllowPersonalProviderLogin:  true,
		AllowedPersonalLoginDrivers: []string{ProviderDriverCodex, ProviderDriverAntigravity, ProviderDriverACPRegistry},
	}
	tenantOff := ProviderPolicySwitches{
		AllowPersonalProviderLogin: false,
		PersonalLoginDrivers:       []string{ProviderDriverCodex},
	}
	if got := EffectivePersonalLoginDrivers(platOn, tenantOff); len(got) != 0 {
		t.Fatalf("tenant off must yield empty list, got %v", got)
	}

	tenantBoth := ProviderPolicySwitches{
		AllowPersonalProviderLogin: true,
		PersonalLoginDrivers:       []string{ProviderDriverAntigravity, ProviderDriverClaudeAgent, ProviderDriverCodex, ProviderDriverACPRegistry},
	}
	got := EffectivePersonalLoginDrivers(platOn, tenantBoth)
	want := []string{ProviderDriverCodex, ProviderDriverAntigravity}
	if !slices.Equal(got, want) {
		t.Fatalf("effective drivers = %v, want %v", got, want)
	}
}

func TestValidatePersonalLoginDriversRejectsACPAndUnknown(t *testing.T) {
	if _, err := ValidatePersonalLoginDrivers([]string{ProviderDriverACPRegistry}); !errors.Is(err, ErrInvalidPersonalLoginDriver) {
		t.Fatalf("expected ErrInvalidPersonalLoginDriver for acpRegistry, got %v", err)
	}
	if _, err := ValidatePersonalLoginDrivers([]string{"nonexistent"}); !errors.Is(err, ErrUnknownProviderDriver) {
		t.Fatalf("expected ErrUnknownProviderDriver, got %v", err)
	}
	got, err := ValidatePersonalLoginDrivers([]string{ProviderDriverAntigravity, ProviderDriverClaudeAgent, ProviderDriverAntigravity})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{ProviderDriverClaudeAgent, ProviderDriverAntigravity}
	if !slices.Equal(got, want) {
		t.Fatalf("canonical order/dedupe = %v, want %v", got, want)
	}
}

func TestValidateTenantPersonalLoginAgainstPlatform(t *testing.T) {
	platOff := DefaultPlatformProviderPolicy()
	if err := ValidateTenantPersonalLoginAgainstPlatform(platOff, DefaultProviderPolicySwitches()); err != nil {
		t.Fatalf("default off switches must pass when platform off: %v", err)
	}
	if err := ValidateTenantPersonalLoginAgainstPlatform(platOff, ProviderPolicySwitches{AllowPersonalProviderLogin: true}); !errors.Is(err, ErrPersonalLoginPlatformDisabled) {
		t.Fatalf("expected ErrPersonalLoginPlatformDisabled, got %v", err)
	}

	platOn := PlatformProviderPolicy{
		AllowPersonalProviderLogin:  true,
		AllowedPersonalLoginDrivers: []string{ProviderDriverAntigravity},
	}
	if err := ValidateTenantPersonalLoginAgainstPlatform(platOn, ProviderPolicySwitches{
		AllowPersonalProviderLogin: true,
		PersonalLoginDrivers:       []string{ProviderDriverCodex},
	}); !errors.Is(err, ErrPersonalLoginDriverNotAllowed) {
		t.Fatalf("expected ErrPersonalLoginDriverNotAllowed, got %v", err)
	}
	if err := ValidateTenantPersonalLoginAgainstPlatform(platOn, ProviderPolicySwitches{
		AllowPersonalProviderLogin: true,
		PersonalLoginDrivers:       []string{ProviderDriverAntigravity},
	}); err != nil {
		t.Fatalf("allowed subset should pass: %v", err)
	}
}

func TestParseSecurityPolicyPreservesDefaultAllowMemberProviderRequests(t *testing.T) {
	// Legacy rows without allow_member_provider_requests should default to true.
	p, err := ParseSecurityPolicy([]byte(`{"min_sandbox_level":"standard","allow_member_capabilities":true}`))
	if err != nil {
		t.Fatalf("ParseSecurityPolicy: %v", err)
	}
	if !p.AllowMemberProviderRequests {
		t.Fatalf("expected legacy security policy to default allow_member_provider_requests=true")
	}
	if p.AllowPersonalProviderLogin {
		t.Fatalf("expected legacy security policy to default allow_personal_provider_login=false")
	}
	p2, err := ParseSecurityPolicy([]byte(`{"allow_member_provider_requests":false,"allow_personal_provider_login":true,"personal_login_drivers":["antigravity","acpRegistry"]}`))
	if err != nil {
		t.Fatalf("ParseSecurityPolicy explicit: %v", err)
	}
	if p2.AllowMemberProviderRequests {
		t.Fatalf("expected explicit false allow_member_provider_requests to be preserved")
	}
	if !slices.Equal(p2.PersonalLoginDrivers, []string{ProviderDriverAntigravity}) {
		t.Fatalf("expected lenient parse to drop acpRegistry, got %v", p2.PersonalLoginDrivers)
	}
}

func TestProviderPersonalLoginEgressRulesAreValidAndPublic(t *testing.T) {
	for _, def := range ProviderCatalog() {
		rules := ProviderPersonalLoginEgressRules(def.Driver)
		domains := ProviderPersonalLoginEgressDomains(def.Driver)
		if len(rules) != len(domains) {
			t.Fatalf("driver %s: %d rules != %d domains", def.Driver, len(rules), len(domains))
		}
		for _, r := range rules {
			if r.Private() {
				t.Fatalf("driver %s preset rule %q must not be private", def.Driver, r.Domain)
			}
			if !slices.Equal(r.Ports, []int32{443}) {
				t.Fatalf("driver %s preset rule %q ports = %v, want [443]", def.Driver, r.Domain, r.Ports)
			}
		}
	}
}

func TestValidateTenantProviderUpdateWithPolicyAllowsPersonalLoginHybrid(t *testing.T) {
	def, ok := LookupProviderDefinition(ProviderDriverAntigravity)
	if !ok {
		t.Fatal("antigravity missing from catalog")
	}
	if err := ValidateTenantProviderUpdateWithPolicy(def, "", true, "", "", false); !errors.Is(err, ErrProviderGatewayNotSupported) {
		t.Fatalf("without personal login, expected ErrProviderGatewayNotSupported, got %v", err)
	}
	if err := ValidateTenantProviderUpdateWithPolicy(def, "", true, "", "", true); err != nil {
		t.Fatalf("with personal login allowed, enabling antigravity should pass: %v", err)
	}
}
