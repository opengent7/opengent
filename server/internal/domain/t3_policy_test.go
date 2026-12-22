package domain

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPlatformT3PolicyValidationMatrix(t *testing.T) {
	valid := DefaultPlatformT3Policy()
	norm, err := valid.NormalizeAndValidate()
	if err != nil {
		t.Fatalf("default platform policy failed validation: %v", err)
	}
	if norm.Organization != DefaultManagedPolicyOrganization || norm.MaxRuntimeModeCeiling != T3RuntimeModeFullAccess {
		t.Fatalf("unexpected default platform policy: %+v", norm)
	}

	cases := []struct {
		name   string
		mutate func(*PlatformT3Policy)
		want   error
	}{
		{
			name:   "blank organization",
			mutate: func(p *PlatformT3Policy) { p.Organization = "   " },
			want:   ErrInvalidT3PolicyOrganization,
		},
		{
			name:   "control char organization",
			mutate: func(p *PlatformT3Policy) { p.Organization = "Acme\nCorp" },
			want:   ErrInvalidT3PolicyOrganization,
		},
		{
			name:   "http support url rejected",
			mutate: func(p *PlatformT3Policy) { p.SupportURL = "http://help.acme.example" },
			want:   ErrInvalidT3PolicySupportURL,
		},
		{
			name:   "userinfo support url rejected",
			mutate: func(p *PlatformT3Policy) { p.SupportURL = "https://user:pass@help.acme.example" },
			want:   ErrInvalidT3PolicySupportURL,
		},
		{
			name:   "invalid runtime mode",
			mutate: func(p *PlatformT3Policy) { p.MaxRuntimeModeCeiling = "god-mode" },
			want:   ErrInvalidT3RuntimeMode,
		},
		{
			name:   "empty clients rejected",
			mutate: func(p *PlatformT3Policy) { p.AllowedClients = []string{} },
			want:   ErrInvalidT3PolicyClients,
		},
		{
			name:   "unknown client rejected",
			mutate: func(p *PlatformT3Policy) { p.AllowedClients = []string{"remote", "ssh"} },
			want:   ErrInvalidT3PolicyClients,
		},
		{
			name: "non-whitelisted setting key rejected",
			mutate: func(p *PlatformT3Policy) {
				p.ManagedSettings = map[string]T3ManagedSettingRule{
					"observability": {Value: map[string]any{}, Locked: true},
				}
			},
			want: ErrInvalidT3ManagedSettingKey,
		},
		{
			name: "wrong type for boolean setting rejected",
			mutate: func(p *PlatformT3Policy) {
				p.ManagedSettings = map[string]T3ManagedSettingRule{
					"workflowsEnabled": {Value: "yes", Locked: true},
				}
			},
			want: ErrInvalidT3ManagedSettingValue,
		},
		{
			name: "invalid enum for defaultThreadEnvMode rejected",
			mutate: func(p *PlatformT3Policy) {
				p.ManagedSettings = map[string]T3ManagedSettingRule{
					"defaultThreadEnvMode": {Value: "container", Locked: false},
				}
			},
			want: ErrInvalidT3ManagedSettingValue,
		},
		{
			name: "defaultRuntimeMode exceeding ceiling rejected",
			mutate: func(p *PlatformT3Policy) {
				p.MaxRuntimeModeCeiling = T3RuntimeModeAutoAcceptEdits
				p.ManagedSettings = map[string]T3ManagedSettingRule{
					"defaultRuntimeMode": {Value: T3RuntimeModeFullAccess, Locked: true},
				}
			},
			want: ErrT3PolicyExceedsPlatformCeiling,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPlatformT3Policy()
			tc.mutate(&p)
			_, err := p.NormalizeAndValidate()
			if !errors.Is(err, tc.want) {
				t.Fatalf("got err=%v, want %v", err, tc.want)
			}
		})
	}

	p := DefaultPlatformT3Policy()
	p.SupportURL = " https://help.acme.example/t3?team=platform "
	p.AllowedClients = []string{T3PolicyClientRemote, T3PolicyClientDesktop, T3PolicyClientRemote}
	p.ManagedSettings = map[string]T3ManagedSettingRule{
		"pullRequestMergeMethod": {Value: nil, Locked: false},
		"worktreeSubmodules":     {Value: nil, Locked: true},
		"branchNamePrefix":       {Value: " acme/ ", Locked: false},
		"workflowsEnabled":       {Value: true, Locked: true},
	}
	norm, err = p.NormalizeAndValidate()
	if err != nil {
		t.Fatalf("valid platform policy failed: %v", err)
	}
	if norm.SupportURL != "https://help.acme.example/t3?team=platform" {
		t.Fatalf("support_url = %q", norm.SupportURL)
	}
	if !slices.Equal(norm.AllowedClients, []string{T3PolicyClientDesktop, T3PolicyClientRemote}) {
		t.Fatalf("canonical clients = %v", norm.AllowedClients)
	}
	if norm.ManagedSettings["branchNamePrefix"].Value != "acme/" {
		t.Fatalf("trimmed branchNamePrefix = %#v", norm.ManagedSettings["branchNamePrefix"].Value)
	}
}

func TestTenantT3PolicyCeilingAndLockEnforcement(t *testing.T) {
	plat := PlatformT3Policy{
		Organization:                "Platform Org",
		SupportURL:                  "https://platform.example/help",
		MaxRuntimeModeCeiling:       T3RuntimeModeAuto,
		AllowedClients:              []string{T3PolicyClientDesktop, T3PolicyClientRemote},
		AllowWebhookTasks:           false,
		AllowPreviewTunnel:          true,
		AllowWorktreeLayoutCommands: true,
		AllowLinkedEnvironments:     false,
		ManagedSettings: map[string]T3ManagedSettingRule{
			"workflowsEnabled":       {Value: false, Locked: true},
			"pullRequestMergeMethod": {Value: "squash", Locked: false},
		},
	}

	cases := []struct {
		name   string
		mutate func(*TenantT3Policy)
		want   error
	}{
		{
			name:   "relax runtime mode above ceiling",
			mutate: func(tp *TenantT3Policy) { tp.MaxRuntimeMode = T3RuntimeModeFullAccess },
			want:   ErrT3PolicyExceedsPlatformCeiling,
		},
		{
			name:   "add client forbidden by platform",
			mutate: func(tp *TenantT3Policy) { tp.AllowedClients = []string{T3PolicyClientLocalBrowser} },
			want:   ErrT3PolicyExceedsPlatformCeiling,
		},
		{
			name:   "enable webhook tasks forbidden by platform",
			mutate: func(tp *TenantT3Policy) { tp.AllowWebhookTasks = T3PolicyToggleEnabled },
			want:   ErrT3PolicyExceedsPlatformCeiling,
		},
		{
			name:   "enable linked environments forbidden by platform",
			mutate: func(tp *TenantT3Policy) { tp.AllowLinkedEnvironments = T3PolicyToggleEnabled },
			want:   ErrT3PolicyExceedsPlatformCeiling,
		},
		{
			name:   "invalid toggle value",
			mutate: func(tp *TenantT3Policy) { tp.AllowPreviewTunnel = "sometimes" },
			want:   ErrInvalidT3PolicyToggle,
		},
		{
			name: "unlock platform locked setting",
			mutate: func(tp *TenantT3Policy) {
				tp.ManagedSettings["workflowsEnabled"] = T3ManagedSettingRule{Value: false, Locked: false}
			},
			want: ErrT3PolicyCannotUnlockPlatformSetting,
		},
		{
			name: "override value of platform locked setting",
			mutate: func(tp *TenantT3Policy) {
				tp.ManagedSettings["workflowsEnabled"] = T3ManagedSettingRule{Value: true, Locked: true}
			},
			want: ErrT3PolicyCannotUnlockPlatformSetting,
		},
		{
			name: "non-whitelisted tenant setting",
			mutate: func(tp *TenantT3Policy) {
				tp.ManagedSettings["mcpServers"] = T3ManagedSettingRule{Value: map[string]any{}, Locked: true}
			},
			want: ErrInvalidT3ManagedSettingKey,
		},
		{
			name: "tenant defaultRuntimeMode above tenant narrowed mode",
			mutate: func(tp *TenantT3Policy) {
				tp.MaxRuntimeMode = T3RuntimeModeApprovalRequired
				tp.ManagedSettings["defaultRuntimeMode"] = T3ManagedSettingRule{Value: T3RuntimeModeAuto, Locked: false}
			},
			want: ErrT3PolicyExceedsPlatformCeiling,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tp := DefaultTenantT3Policy()
			tc.mutate(&tp)
			_, err := tp.NormalizeAndValidate(plat)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got err=%v, want %v", err, tc.want)
			}
		})
	}

	validTenant := DefaultTenantT3Policy()
	validTenant.Organization = "Tenant Org"
	validTenant.MaxRuntimeMode = T3RuntimeModeAutoAcceptEdits
	validTenant.AllowedClients = []string{T3PolicyClientRemote}
	validTenant.AllowPreviewTunnel = T3PolicyToggleDisabled
	validTenant.ManagedSettings = map[string]T3ManagedSettingRule{
		"workflowsEnabled":       {Value: false, Locked: true},
		"pullRequestMergeMethod": {Value: "rebase", Locked: true},
		"reviewGuidesEnabled":    {Value: true, Locked: false},
	}
	norm, err := validTenant.NormalizeAndValidate(plat)
	if err != nil {
		t.Fatalf("valid tenant policy rejected: %v", err)
	}
	eff := ResolveEffectiveT3Policy(plat, norm)
	if eff.Organization != "Tenant Org" || eff.SupportURL != "https://platform.example/help" {
		t.Fatalf("unexpected org/support: %+v", eff)
	}
	if eff.MaxRuntimeMode != T3RuntimeModeAutoAcceptEdits || !slices.Equal(eff.Clients, []string{T3PolicyClientRemote}) {
		t.Fatalf("unexpected mode/clients: %+v", eff)
	}
	if eff.WebhookTasks || eff.PreviewTunnel || !eff.WorktreeLayoutCommands || eff.LinkedEnvironments {
		t.Fatalf("unexpected booleans: %+v", eff)
	}
	if !eff.ManagedSettings["workflowsEnabled"].Locked || eff.ManagedSettings["workflowsEnabled"].Value != false {
		t.Fatalf("platform locked setting lost: %+v", eff.ManagedSettings)
	}
	if !eff.ManagedSettings["pullRequestMergeMethod"].Locked || eff.ManagedSettings["pullRequestMergeMethod"].Value != "rebase" {
		t.Fatalf("tenant override of unlocked platform setting failed: %+v", eff.ManagedSettings)
	}
}

func TestResolveEffectiveT3PolicyClampsAfterPlatformTightening(t *testing.T) {
	tightPlat := PlatformT3Policy{
		Organization:                "Platform",
		MaxRuntimeModeCeiling:       T3RuntimeModeApprovalRequired,
		AllowedClients:              []string{T3PolicyClientRemote},
		AllowWebhookTasks:           false,
		AllowPreviewTunnel:          false,
		AllowWorktreeLayoutCommands: false,
		AllowLinkedEnvironments:     false,
		ManagedSettings: map[string]T3ManagedSettingRule{
			"workflowsEnabled": {Value: false, Locked: true},
		},
	}
	olderTenant := TenantT3Policy{
		MaxRuntimeMode:              T3RuntimeModeFullAccess,
		AllowedClients:              []string{T3PolicyClientDesktop},
		AllowWebhookTasks:           T3PolicyToggleEnabled,
		AllowPreviewTunnel:          T3PolicyToggleEnabled,
		AllowWorktreeLayoutCommands: T3PolicyToggleEnabled,
		AllowLinkedEnvironments:     T3PolicyToggleEnabled,
		ManagedSettings: map[string]T3ManagedSettingRule{
			"workflowsEnabled":   {Value: true, Locked: false},
			"defaultRuntimeMode": {Value: T3RuntimeModeFullAccess, Locked: false},
		},
	}

	eff := ResolveEffectiveT3Policy(tightPlat, olderTenant)
	if eff.MaxRuntimeMode != T3RuntimeModeApprovalRequired {
		t.Fatalf("maxRuntimeMode = %q, want approval-required", eff.MaxRuntimeMode)
	}
	if !slices.Equal(eff.Clients, []string{T3PolicyClientRemote}) {
		t.Fatalf("clients = %v, want [remote]", eff.Clients)
	}
	if eff.WebhookTasks || eff.PreviewTunnel || eff.WorktreeLayoutCommands || eff.LinkedEnvironments {
		t.Fatalf("all booleans must be clamped false: %+v", eff)
	}
	if !eff.ManagedSettings["workflowsEnabled"].Locked || eff.ManagedSettings["workflowsEnabled"].Value != false {
		t.Fatalf("platform locked setting must override older tenant setting: %+v", eff.ManagedSettings)
	}
	if eff.ManagedSettings["defaultRuntimeMode"].Value != T3RuntimeModeApprovalRequired {
		t.Fatalf("defaultRuntimeMode must be clamped to maxRuntimeMode, got %+v", eff.ManagedSettings["defaultRuntimeMode"])
	}
}

func TestApplyEffectiveT3PolicyToDocumentAndMCPLocks(t *testing.T) {
	base := BuildManagedPolicyDocument(ManagedPolicyInput{
		EnabledDrivers: []string{ProviderDriverClaudeAgent},
	})
	eff := EffectiveT3Policy{
		Organization:           "Acme Eng",
		SupportURL:             "https://help.acme.example",
		MaxRuntimeMode:         T3RuntimeModeAuto,
		Clients:                []string{T3PolicyClientRemote},
		WebhookTasks:           false,
		PreviewTunnel:          true,
		WorktreeLayoutCommands: false,
		LinkedEnvironments:     false,
		ManagedSettings: map[string]T3ManagedSettingRule{
			"defaultRuntimeMode":     {Value: T3RuntimeModeAuto, Locked: true},
			"workflowsEnabled":       {Value: false, Locked: true},
			"pullRequestMergeMethod": {Value: "squash", Locked: false},
		},
	}
	mcps := []ManagedPolicyMCP{
		{
			Name: "github", Kind: "remote", URL: "http://127.0.0.1:7447/mcp/mcp_gh", Transport: "streamable_http",
			Headers: []ManagedPolicyMCPVar{{Name: "Authorization", Value: "Bearer ${OG_GATEWAY_MCP_AUTH}"}},
			Enabled: true,
		},
		{
			Name: "blocked-mcp", Kind: "stdio", Command: "npx", Args: []string{"-y", "@acme/mcp@1.0.0"},
			Env:     []ManagedPolicyMCPVar{{Name: "API_TOKEN", Value: "${API_TOKEN}"}},
			Enabled: false,
		},
		{
			Name: "legacy-sse", Kind: "remote", URL: "https://sse.example.com", Transport: "sse", Enabled: true,
		},
		{
			Name: "t3-code", Kind: "remote", URL: "https://reserved.example.com", Transport: "streamable_http", Enabled: true,
		},
	}

	docPartial := ApplyEffectiveT3PolicyToDocument(base, eff, mcps, false)
	rawPartial, err := MarshalManagedPolicy(docPartial)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy(partial): %v", err)
	}
	if err := ValidateManagedPolicyJSON(rawPartial); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON(partial): %v", err)
	}
	if _, ok := docPartial.Settings["mcpServers"]; ok {
		t.Fatal("managedOnly=false must not lock whole mcpServers map")
	}
	ghLock, ok := docPartial.Settings["mcpServers.github.transport"]
	if !ok || !ghLock.Locked {
		t.Fatalf("expected locked mcpServers.github.transport, got %+v", docPartial.Settings)
	}
	blockedLock, ok := docPartial.Settings["mcpServers.blocked-mcp"]
	if !ok || !blockedLock.Locked {
		t.Fatalf("expected locked mcpServers.blocked-mcp for disabled MCP, got %+v", docPartial.Settings)
	}
	if _, hasSSE := docPartial.Settings["mcpServers.legacy-sse.transport"]; hasSSE {
		t.Fatal("sse MCP must be skipped from T3 ManagedPolicy mcpServers")
	}
	if _, hasReserved := docPartial.Settings["mcpServers.t3-code.transport"]; hasReserved {
		t.Fatal("reserved t3-code MCP name must be skipped")
	}
	if docPartial.Limits.LinkedEnvironments == nil || *docPartial.Limits.LinkedEnvironments {
		t.Fatalf("expected linkedEnvironments=false, got %+v", docPartial.Limits)
	}

	docManagedOnly := ApplyEffectiveT3PolicyToDocument(base, eff, mcps, true)
	rawManagedOnly, err := MarshalManagedPolicy(docManagedOnly)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy(managedOnly): %v", err)
	}
	if err := ValidateManagedPolicyJSON(rawManagedOnly); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON(managedOnly): %v", err)
	}
	allLock, ok := docManagedOnly.Settings["mcpServers"]
	if !ok || !allLock.Locked {
		t.Fatalf("managedOnly=true must lock whole mcpServers key: %+v", docManagedOnly.Settings)
	}
	serversMap, ok := allLock.Value.(map[string]any)
	if !ok || len(serversMap) != 2 || serversMap["github"] == nil || serversMap["blocked-mcp"] == nil {
		t.Fatalf("unexpected locked mcpServers value: %#v", allLock.Value)
	}

	docManagedOnlyEmpty := ApplyEffectiveT3PolicyToDocument(base, eff, nil, true)
	emptyLock, ok := docManagedOnlyEmpty.Settings["mcpServers"]
	if !ok || !emptyLock.Locked {
		t.Fatalf("managedOnly=true with zero MCPs must still lock mcpServers to {}: %+v", docManagedOnlyEmpty.Settings)
	}
	b, _ := json.Marshal(emptyLock.Value)
	if string(b) != "{}" {
		t.Fatalf("expected empty object for managedOnly zero MCPs, got %s", b)
	}
	if strings.Contains(string(rawManagedOnly), "sk-") {
		t.Fatalf("policy must never contain plaintext credentials: %s", rawManagedOnly)
	}
}
