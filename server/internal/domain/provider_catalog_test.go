package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestProviderCatalogMatchesT3CodeKnownDrivers(t *testing.T) {
	cat := ProviderCatalog()
	if len(cat) != 10 {
		t.Fatalf("ProviderCatalog() len = %d, want 10", len(cat))
	}
	seen := map[string]bool{}
	for _, d := range cat {
		if seen[d.Driver] {
			t.Fatalf("duplicate driver %q in ProviderCatalog", d.Driver)
		}
		seen[d.Driver] = true
		if d.DisplayName == "" {
			t.Errorf("driver %q missing DisplayName", d.Driver)
		}
		if d.DefaultProtocol != "" && !slices.Contains(d.SupportedProtocols, d.DefaultProtocol) {
			t.Errorf("driver %q default protocol %q not in SupportedProtocols %v", d.Driver, d.DefaultProtocol, d.SupportedProtocols)
		}
	}

	// Drift guard: if t3code submodule is checked out, parse KNOWN_DRIVERS (direct known(...) entries + packaged clients)
	// and assert 1:1 equality with ProviderCatalog.
	t3Root := filepath.Join("..", "..", "..", "t3code")
	managedProvidersPath := filepath.Join(t3Root, "apps", "server", "src", "policy", "managedProviders.ts")
	raw, err := os.ReadFile(managedProvidersPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("t3code submodule not checked out at %s", managedProvidersPath)
		}
		t.Fatalf("read %s: %v", managedProvidersPath, err)
	}
	var t3Drivers []string
	directRE := regexp.MustCompile(`known\(\s*"([A-Za-z0-9_-]+)"`)
	for _, sm := range directRE.FindAllSubmatch(raw, -1) {
		t3Drivers = append(t3Drivers, string(sm[1]))
	}
	pkgImportRE := regexp.MustCompile(`@t3tools/(provider-[a-z0-9-]+)/client`)
	driverKindRE := regexp.MustCompile(`ProviderDriverKind\.make\(\s*"([A-Za-z0-9_-]+)"\s*\)`)
	for _, pm := range pkgImportRE.FindAllSubmatch(raw, -1) {
		pkgName := string(pm[1])
		if pkgName == "provider-core" {
			continue
		}
		clientPath := filepath.Join(t3Root, "packages", pkgName, "src", "client.ts")
		clientRaw, err := os.ReadFile(clientPath)
		if err != nil {
			t.Fatalf("read %s: %v", clientPath, err)
		}
		dm := driverKindRE.FindSubmatch(clientRaw)
		if dm == nil {
			t.Fatalf("could not locate ProviderDriverKind.make(...) in %s", clientPath)
		}
		t3Drivers = append(t3Drivers, string(dm[1]))
	}
	if len(t3Drivers) == 0 {
		t.Fatalf("no drivers parsed from %s", managedProvidersPath)
	}
	got := KnownProviderDrivers()
	slices.Sort(t3Drivers)
	slices.Sort(got)
	if !slices.Equal(got, t3Drivers) {
		t.Fatalf("ProviderCatalog drivers drifted from t3code KNOWN_DRIVERS:\n  opengent: %v\n  t3code:   %v", got, t3Drivers)
	}
}

func TestProviderCatalogDefaultsAndMappings(t *testing.T) {
	for _, d := range ProviderCatalog() {
		wantDefaultEnabled := d.Driver == ProviderDriverClaudeAgent || d.Driver == ProviderDriverCodex
		if d.DefaultEnabled != wantDefaultEnabled {
			t.Errorf("driver %q DefaultEnabled = %v, want %v", d.Driver, d.DefaultEnabled, wantDefaultEnabled)
		}
	}
	for agentKey, want := range map[string][2]string{
		"claude-code": {ProviderDriverClaudeAgent, ""},
		"codex":       {ProviderDriverCodex, ""},
		"opencode":    {ProviderDriverOpenCode, ""},
		"pi":          {ProviderDriverPi, ""},
		"antigravity": {ProviderDriverAntigravity, ""},
		"qwen-code":   {ProviderDriverACPRegistry, "qwen-code"},
	} {
		driver, acpKey, ok := ProviderDriverForAgentKey(agentKey)
		if !ok || driver != want[0] || acpKey != want[1] {
			t.Errorf("ProviderDriverForAgentKey(%q) = (%q, %q, %v), want (%q, %q, true)", agentKey, driver, acpKey, ok, want[0], want[1])
		}
		if back := AgentKeyForProvider(driver, acpKey); back != agentKey {
			t.Errorf("AgentKeyForProvider(%q, %q) = %q, want %q", driver, acpKey, back, agentKey)
		}
	}
}

func TestValidateTenantProviderUpdate(t *testing.T) {
	openCode, _ := LookupProviderDefinition(ProviderDriverOpenCode)
	if err := ValidateTenantProviderUpdate(openCode, "", true, GatewayProtocolChat, "gpt-5"); err != nil {
		t.Fatalf("valid opencode update failed: %v", err)
	}
	if err := ValidateTenantProviderUpdate(openCode, "", true, GatewayProtocolResponses, ""); err == nil {
		t.Fatal("expected error for unsupported responses protocol on opencode")
	}
	if err := ValidateTenantProviderUpdate(openCode, "qwen-code", true, "", ""); err == nil {
		t.Fatal("expected error for acp_key on non-acpRegistry driver")
	}

	acp, _ := LookupProviderDefinition(ProviderDriverACPRegistry)
	if err := ValidateTenantProviderUpdate(acp, "", true, "", ""); err == nil {
		t.Fatal("expected error when acp_key is empty for acpRegistry")
	}
	if err := ValidateTenantProviderUpdate(acp, "qwen-code", true, GatewayProtocolChat, ""); err != nil {
		t.Fatalf("valid qwen-code acp update failed: %v", err)
	}
	if err := ValidateTenantProviderUpdate(acp, "qwen-code", true, GatewayProtocolAnthropic, ""); err == nil {
		t.Fatal("expected error for anthropic protocol override on qwen-code")
	}

	cursor, _ := LookupProviderDefinition(ProviderDriverCursor)
	if err := ValidateTenantProviderUpdate(cursor, "", true, "", ""); err == nil {
		t.Fatal("expected error enabling account_only driver in gateway mode")
	}
	if err := ValidateTenantProviderUpdate(cursor, "", false, "", ""); err != nil {
		t.Fatalf("disabling account_only driver should succeed: %v", err)
	}

	antigravity, _ := LookupProviderDefinition(ProviderDriverAntigravity)
	if err := ValidateTenantProviderUpdate(antigravity, "", true, "", ""); err == nil {
		t.Fatal("expected error enabling antigravity before gemini gateway/D-129 support")
	}
}

func TestResolveProviderProtocol(t *testing.T) {
	openCode, _ := LookupProviderDefinition(ProviderDriverOpenCode)
	if got := ResolveProviderProtocol(openCode, "", []string{GatewayProtocolAnthropic, GatewayProtocolChat}); got != GatewayProtocolAnthropic {
		t.Errorf("default protocol = %q, want anthropic", got)
	}
	if got := ResolveProviderProtocol(openCode, "", []string{GatewayProtocolChat}); got != GatewayProtocolChat {
		t.Errorf("fallback protocol = %q, want chat", got)
	}
	if got := ResolveProviderProtocol(openCode, GatewayProtocolChat, []string{GatewayProtocolAnthropic, GatewayProtocolChat}); got != GatewayProtocolChat {
		t.Errorf("override protocol = %q, want chat", got)
	}
}

func TestBuildProviderRewriteSpecAllGatewayDrivers(t *testing.T) {
	models := []ProviderRewriteModel{
		{Slug: "model-a", Name: "Model A"},
		{Slug: "model-b", Name: "Model B"},
	}

	// Claude Code
	claudeSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverClaudeAgent, Protocol: GatewayProtocolAnthropic, DefaultModel: "model-b", Models: models,
	})
	if !ok {
		t.Fatal("expected claudeAgent rewrite spec")
	}
	if claudeSpec.LocalInstanceID != "opengent-claude" || claudeSpec.Models[0].Slug != "model-b" || !claudeSpec.Models[0].Default {
		t.Fatalf("unexpected claude spec: %+v", claudeSpec)
	}

	// Codex
	codexSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverCodex, Protocol: GatewayProtocolResponses, Models: models,
	})
	if !ok {
		t.Fatal("expected codex rewrite spec")
	}
	if codexSpec.LocalInstanceID != "opengent-codex" || codexSpec.Rewrite.Config["setupMode"] != "existing" {
		t.Fatalf("unexpected codex spec: %+v", codexSpec)
	}

	// OpenCode (anthropic appends /v1 for @ai-sdk/anthropic; no plaintext apiKey in config JSON)
	ocSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverOpenCode, Protocol: GatewayProtocolAnthropic, Models: models,
	})
	if !ok {
		t.Fatal("expected opencode rewrite spec")
	}
	if ocSpec.Rewrite.Config["serverUrl"] != "" {
		t.Fatalf("opencode serverUrl must be locked empty, got %v", ocSpec.Rewrite.Config["serverUrl"])
	}
	if ocSpec.Models[0].DisplaySlug != "opengent/model-a" {
		t.Fatalf("opencode display slug = %q, want opengent/model-a", ocSpec.Models[0].DisplaySlug)
	}
	var ocConfigEnv string
	for _, e := range ocSpec.Rewrite.Env {
		if e.Name == OpenCodeConfigEnv {
			ocConfigEnv = e.Template
			if e.Sensitive {
				t.Error("OPENCODE_CONFIG_CONTENT should reference env var rather than embed secrets")
			}
		}
	}
	var ocDoc map[string]any
	if err := json.Unmarshal([]byte(ocConfigEnv), &ocDoc); err != nil {
		t.Fatalf("invalid opencode config JSON: %v", err)
	}
	if !strings.Contains(ocConfigEnv, `"npm":"@ai-sdk/anthropic"`) || !strings.Contains(ocConfigEnv, `"baseURL":"{{base_url}}/v1"`) || !strings.Contains(ocConfigEnv, `{env:OPENGENT_OPENCODE_API_KEY}`) {
		t.Fatalf("unexpected opencode config content: %s", ocConfigEnv)
	}

	// OpenCode (chat uses @ai-sdk/openai-compatible without extra /v1)
	ocChatSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverOpenCode, Protocol: GatewayProtocolChat, Models: models,
	})
	if !ok {
		t.Fatal("expected opencode chat rewrite spec")
	}
	for _, e := range ocChatSpec.Rewrite.Env {
		if e.Name == OpenCodeConfigEnv {
			if !strings.Contains(e.Template, `"npm":"@ai-sdk/openai-compatible"`) || !strings.Contains(e.Template, `"baseURL":"{{base_url}}"`) {
				t.Fatalf("unexpected opencode chat config content: %s", e.Template)
			}
		}
	}

	// Pi (models.json uses $OPENGENT_PI_API_KEY env interpolation, never literal key)
	piSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverPi, Protocol: GatewayProtocolAnthropic, Models: models,
	})
	if !ok {
		t.Fatal("expected pi rewrite spec")
	}
	if len(piSpec.Rewrite.Files) != 1 || piSpec.Rewrite.Files[0].Path != PiModelsFilePath || !piSpec.Rewrite.Files[0].MergeJSON {
		t.Fatalf("unexpected pi files: %+v", piSpec.Rewrite.Files)
	}
	if !strings.Contains(piSpec.Rewrite.Files[0].Template, `"api": "anthropic-messages"`) || !strings.Contains(piSpec.Rewrite.Files[0].Template, `"apiKey": "$OPENGENT_PI_API_KEY"`) {
		t.Fatalf("unexpected pi models.json template: %s", piSpec.Rewrite.Files[0].Template)
	}
	if piSpec.Models[0].DisplaySlug != "opengent/model-a" {
		t.Fatalf("pi display slug = %q, want opengent/model-a", piSpec.Models[0].DisplaySlug)
	}

	// ACP Qwen Code
	qwenSpec, ok := BuildProviderRewriteSpec(ProviderRewriteInput{
		Driver: ProviderDriverACPRegistry, ACPKey: QwenCodeKey, Protocol: GatewayProtocolChat, Models: models,
	})
	if !ok {
		t.Fatal("expected qwen-code rewrite spec")
	}
	if qwenSpec.InstanceID != QwenCodeKey || len(qwenSpec.Models) != 1 || qwenSpec.Models[0].DisplaySlug != "$runtime|openai|model-a(openai)" {
		t.Fatalf("unexpected qwen-code spec: %+v", qwenSpec)
	}

	// Account-only returns false
	if _, ok := BuildProviderRewriteSpec(ProviderRewriteInput{Driver: ProviderDriverCursor, Models: models}); ok {
		t.Fatal("account_only driver must not produce a gateway rewrite spec")
	}
}

func TestProviderCatalogGVisorCompatibility(t *testing.T) {
	for _, d := range []string{
		ProviderDriverClaudeAgent,
		ProviderDriverCodex,
		ProviderDriverOpenCode,
		ProviderDriverPi,
		ProviderDriverACPRegistry,
	} {
		if !ProviderSupportsGVisor(d) {
			t.Errorf("driver %q should be gVisor-supported", d)
		}
	}
	wantUnsupported := []string{
		ProviderDriverAntigravity,
		ProviderDriverCursor,
		ProviderDriverKiro,
		ProviderDriverFx,
		ProviderDriverMuse,
	}
	for _, d := range wantUnsupported {
		if ProviderSupportsGVisor(d) {
			t.Errorf("driver %q should not be gVisor-supported on platform pool", d)
		}
	}
	got := GVisorUnsupportedDrivers()
	if len(got) != len(wantUnsupported) {
		t.Fatalf("GVisorUnsupportedDrivers = %v, want %v", got, wantUnsupported)
	}
}
