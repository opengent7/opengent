package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestBuildInstanceProviderPolicyPlatformPoolFiltersGVisorIncompatibleDrivers(t *testing.T) {
	state := tenantProviderState{
		hasRows: true,
		byKey: map[string]sqlc.TenantProvider{
			providerKey(domain.ProviderDriverClaudeAgent, ""): {Driver: domain.ProviderDriverClaudeAgent, Enabled: true},
			providerKey(domain.ProviderDriverCodex, ""):       {Driver: domain.ProviderDriverCodex, Enabled: true},
			providerKey(domain.ProviderDriverAntigravity, ""): {Driver: domain.ProviderDriverAntigravity, Enabled: true},
			providerKey(domain.ProviderDriverCursor, ""):      {Driver: domain.ProviderDriverCursor, Enabled: true},
		},
	}
	effPersonal := []string{
		domain.ProviderDriverClaudeAgent,
		domain.ProviderDriverAntigravity,
		domain.ProviderDriverCursor,
	}
	available := []string{domain.GatewayProtocolAnthropic, domain.GatewayProtocolResponses}

	tenantPol := buildInstanceProviderPolicy(state, effPersonal, available, false)
	if len(tenantPol.poolDisabledDrivers) != 0 {
		t.Fatalf("non-pool target should not disable pool-incompatible drivers, got %v", tenantPol.poolDisabledDrivers)
	}
	if !slices.Contains(tenantPol.personalLoginDrivers, domain.ProviderDriverAntigravity) ||
		!slices.Contains(tenantPol.personalLoginDrivers, domain.ProviderDriverCursor) {
		t.Fatalf("non-pool target personalLoginDrivers = %v, want antigravity and cursor preserved", tenantPol.personalLoginDrivers)
	}

	poolPol := buildInstanceProviderPolicy(state, effPersonal, available, true)
	wantDisabled := []string{domain.ProviderDriverAntigravity, domain.ProviderDriverCursor}
	if !slices.Equal(poolPol.poolDisabledDrivers, wantDisabled) {
		t.Fatalf("poolDisabledDrivers = %v, want %v", poolPol.poolDisabledDrivers, wantDisabled)
	}
	if slices.Contains(poolPol.personalLoginDrivers, domain.ProviderDriverAntigravity) ||
		slices.Contains(poolPol.personalLoginDrivers, domain.ProviderDriverCursor) {
		t.Fatalf("pool target must exclude gVisor-incompatible drivers from personalLoginDrivers, got %v", poolPol.personalLoginDrivers)
	}
	if !slices.Contains(poolPol.personalLoginDrivers, domain.ProviderDriverClaudeAgent) {
		t.Fatalf("pool target must keep gVisor-compatible claudeAgent in personalLoginDrivers, got %v", poolPol.personalLoginDrivers)
	}
	if len(poolPol.driverPolicies) != 2 {
		t.Fatalf("pool target should keep claudeAgent + codex gateway policies, got %+v", poolPol.driverPolicies)
	}

	warn := poolGVisorIncompatibleWarning(poolPol.poolDisabledDrivers)
	if warn["code"] != "pool_gvisor_incompatible_agents" || warn["kind"] != "pool_gvisor_incompatible_agents" {
		t.Fatalf("unexpected warning code/kind: %+v", warn)
	}
	msg, _ := warn["message"].(string)
	if !strings.Contains(msg, "antigravity") || !strings.Contains(msg, "cursor") {
		t.Fatalf("warning message should name disabled drivers, got %q", msg)
	}
}

func TestDataDrivenACPCatalogAndTenantProviderPrecedence(t *testing.T) {
	catalog := domain.ACPCatalog()
	if len(catalog) == 0 {
		t.Fatal("expected non-empty data-driven ACP catalog")
	}
	def, ok := domain.LookupACPDefinition(domain.QwenCodeKey)
	if !ok || def.Wrapper != "/opt/opengent/bin/qwen" || len(def.EnvNames()) != 3 {
		t.Fatalf("unexpected qwen-code ACP definition: %+v ok=%v", def, ok)
	}
	if _, ok := domain.LookupACPDefinition("unknown-acp"); ok {
		t.Fatal("unknown ACP key must not match")
	}
	if !slices.Contains(domain.ACPRuntimeFeatures, domain.ACPRuntimeFeature(domain.QwenCodeKey)) {
		t.Fatalf("ACPRuntimeFeatures missing qwen-code: %v", domain.ACPRuntimeFeatures)
	}
	spec := domain.ACPSpec{ModelProviderType: "anthropic"}
	if spec.DefaultProtocol() != domain.GatewayProtocolAnthropic || !slices.Equal(spec.SupportedProtocols(), []string{domain.GatewayProtocolAnthropic}) {
		t.Fatalf("unexpected anthropic ACP protocol: %q %v", spec.DefaultProtocol(), spec.SupportedProtocols())
	}

	en, cfg, _ := resolveTenantACPEnablement(sqlc.TenantProvider{Enabled: false}, true, sqlc.TenantAgent{Enabled: true}, true)
	if en || !cfg {
		t.Fatalf("tenant_providers must take precedence over tenant_agents: enabled=%v configured=%v", en, cfg)
	}
	en, cfg, _ = resolveTenantACPEnablement(sqlc.TenantProvider{}, false, sqlc.TenantAgent{Enabled: true}, true)
	if !en || !cfg {
		t.Fatalf("legacy tenant_agents fallback failed when tenant_providers row absent: enabled=%v configured=%v", en, cfg)
	}
	en, cfg, _ = resolveTenantACPEnablement(sqlc.TenantProvider{}, false, sqlc.TenantAgent{}, false)
	if en || cfg {
		t.Fatalf("unconfigured ACP must default disabled: enabled=%v configured=%v", en, cfg)
	}
}
