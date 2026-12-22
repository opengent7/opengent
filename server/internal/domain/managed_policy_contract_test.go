package domain_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestManagedPolicyDocumentMatchesT3CodeSchemaAndSecretRedLines(t *testing.T) {
	plat := domain.DefaultPlatformT3Policy()
	plat.Organization = "Acme Corp"
	plat.SupportURL = "https://support.acme.example"
	plat.MaxRuntimeModeCeiling = domain.T3RuntimeModeApprovalRequired
	plat.AllowedClients = []string{domain.T3PolicyClientRemote, domain.T3PolicyClientDesktop}
	plat.AllowWebhookTasks = false
	plat.AllowPreviewTunnel = true
	plat.AllowWorktreeLayoutCommands = false
	plat.AllowLinkedEnvironments = true
	plat.ManagedSettings = map[string]domain.T3ManagedSettingRule{
		"defaultRuntimeMode": {Value: domain.T3RuntimeModeApprovalRequired, Locked: true},
	}

	ten := domain.DefaultTenantT3Policy()
	ten.Organization = "Acme Engineering"
	ten.MaxRuntimeMode = domain.T3RuntimeModeApprovalRequired
	ten.AllowedClients = []string{domain.T3PolicyClientRemote}
	ten.AllowPreviewTunnel = domain.T3PolicyToggleDisabled
	ten.AllowLinkedEnvironments = domain.T3PolicyToggleEnabled
	ten.ManagedSettings = map[string]domain.T3ManagedSettingRule{
		"promptSuggestionsEnabled": {Value: false, Locked: true},
	}

	eff := domain.ResolveEffectiveT3Policy(plat, ten)
	doc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
		Organization:   eff.Organization,
		EnabledDrivers: []string{"codex", "claudeAgent"},
	})
	doc = domain.ApplyEffectiveT3PolicyToDocument(doc, eff, []domain.ManagedPolicyMCP{
		{
			Name:      "docs-mcp",
			Kind:      "remote",
			URL:       "https://mcp.example.com",
			Transport: "streamable_http",
			Enabled:   true,
		},
	}, true)

	raw, err := domain.MarshalManagedPolicy(doc)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy: %v", err)
	}
	if err := domain.ValidateManagedPolicyJSON(raw); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON round-trip failed: %v", err)
	}

	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal policy JSON: %v", err)
	}
	allowedTopKeys := map[string]bool{
		"schemaVersion": true,
		"organization":  true,
		"supportUrl":    true,
		"settings":      true,
		"limits":        true,
	}
	for k := range top {
		if !allowedTopKeys[k] {
			t.Fatalf("unexpected top-level key %q in ManagedPolicy JSON (T3 uses onExcessProperty: error)", k)
		}
	}

	limits, ok := top["limits"].(map[string]any)
	if !ok {
		t.Fatalf("limits must be an object, got %T", top["limits"])
	}
	allowedLimitsKeys := map[string]bool{
		"maxRuntimeMode":         true,
		"clients":                true,
		"connect":                true,
		"webhookTasks":           true,
		"telemetry":              true,
		"browserCookieImport":    true,
		"previewTunnel":          true,
		"worktreeLayoutCommands": true,
		"linkedEnvironments":     true,
		"providers":              true,
		"updates":                true,
	}
	for k := range limits {
		if !allowedLimitsKeys[k] {
			t.Fatalf("unexpected limits key %q in ManagedPolicy JSON (T3 uses onExcessProperty: error)", k)
		}
	}

	// Cross-check every whitelisted setting key against t3code's unmanageable list when the submodule is present.
	managedSettingsTS := filepath.Join("..", "..", "..", "t3code", "apps", "server", "src", "policy", "managedSettings.ts")
	if src, err := os.ReadFile(managedSettingsTS); err == nil {
		text := string(src)
		for _, key := range domain.AllowedT3SettingKeysSlice() {
			for _, block := range []string{"UNMANAGEABLE_KEYS", "ENVIRONMENT_OVERRIDDEN_KEYS"} {
				idx := strings.Index(text, block)
				if idx < 0 {
					continue
				}
				end := strings.Index(text[idx:], "]);")
				if end > 0 && strings.Contains(text[idx:idx+end], `"`+key+`"`) {
					t.Fatalf("AllowedT3SettingKeys contains unmanageable/env-overridden T3 key %q (found in %s)", key, block)
				}
			}
		}
	}

	// Ensure mcpServers locks never leak raw secret strings into policy.json.
	if strings.Contains(string(raw), "sk-") || strings.Contains(string(raw), "Bearer ") {
		t.Fatalf("ManagedPolicy JSON must never embed plaintext credentials: %s", string(raw))
	}
}
