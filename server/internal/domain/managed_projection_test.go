package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func testProviderProjection(env ...ManagedProviderEnvVar) *ManagedProjection {
	return &ManagedProjection{
		Version: ManagedProjectionVersion, RunOpID: "op_current", ConfigSeq: 2, PolicyGeneration: 1,
		Providers: []ProjectedProvider{{ProviderBinding: ProviderBinding{InstanceID: ProviderDriverCodex, Driver: ProviderDriverCodex}, Models: []ProjectedModel{{Slug: "m1"}}, Environment: env}}, MCP: ProjectedMCP{Rules: []ProjectedMCPRule{}},
	}
}

func TestManagedProjectionPlaceholderWhitelist(t *testing.T) {
	for _, name := range []string{"ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", QwenCodeAPIKeyEnv, OpenCodeAPIKeyEnv, PiAPIKeyEnv} {
		for _, tc := range []struct {
			value string
			valid bool
		}{
			{"og-ph-" + strings.Repeat("ab", 24), true}, {"og-ph-aZ0_12-3", true}, {"og-ph-1234567", false}, {"og-ph-", false}, {"", false}, {"sk-example-invalid", false}, {"Bearer og-ph-12345678", false}, {"og-ph-12345678\n", false}, {"og-ph-1234567/", false}, {"og-ph-12345678=", false}, {"OG-PH-12345678", false}, {" og-ph-12345678", false},
		} {
			p := testProviderProjection(ManagedProviderEnvVar{Name: name, Value: tc.value})
			err := ValidateManagedProjection(p)
			if (err == nil) != tc.valid || (err != nil && tc.value != "" && strings.Contains(err.Error(), tc.value)) {
				t.Errorf("%s validation mismatch or value disclosed (valid=%v)", name, tc.valid)
			}
		}
	}
	for _, name := range []string{"SECRET", "OTHER_TOKEN", "OTHER_API_KEY", "ANTHROPIC_API_KEY", "AUTHORIZATION", "OPENAI_API_KEY ", "openai_api_key", "PROXY_PASSWORD"} {
		if ValidateManagedProjection(testProviderProjection(ManagedProviderEnvVar{Name: name, Value: "og-ph-12345678"})) == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestManagedProjectionNormalizesOnlyTrustedProxyInputs(t *testing.T) {
	makeProjection := func(port, ph string) *ManagedProjection {
		base := "http://127.0.0.1:" + port
		p := testProviderProjection(ManagedProviderEnvVar{Name: "OPENAI_BASE_URL", Value: base + "/m/responses/v1"}, ManagedProviderEnvVar{Name: "OPENAI_API_KEY", Value: ph})
		transport, _ := BuildT3MCPTransport(ManagedPolicyMCP{
			Kind: "remote", Transport: "http", URL: base + "/mcp/mcp_abc",
			Headers: []ManagedPolicyMCPVar{{Name: "Authorization", Value: "${" + MCPGatewayAuthEnv + "}"}},
		})
		disabled := []string{}
		p.MCP.Rules = []ProjectedMCPRule{{Name: "tools", Source: "native", Targets: []ProviderBinding{p.Providers[0].ProviderBinding}, DisabledTools: &disabled, Transport: transport}}
		return p
	}
	p := makeProjection("61234", "og-ph-abcdef12")
	before, _ := json.Marshal(p)
	a, err := ManagedProjectionDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(p)
	if string(before) != string(after) {
		t.Fatal("digest mutated runtime projection")
	}
	q := makeProjection("7447", "og-ph-12345678")
	b, err := ManagedProjectionDigest(q)
	if err != nil || a != b {
		t.Fatal("proxy port or placeholder changed normalized digest")
	}
	q.MCP.Rules[0].Transport["url"] = DefaultModelProxyBaseURL + "/mcp/mcp_xyz"
	if other, _ := ManagedProjectionDigest(q); other == a {
		t.Fatal("different MCP routes collapsed")
	}
	for _, url := range []string{"http://127.0.0.1:0/m/responses/v1", "http://127.0.0.1:99999/m/responses/v1", "http://user@127.0.0.1:7447/m/responses/v1", "http://127.0.0.1:7447/m/responses/v1?", "http://127.0.0.1:7447/m/responses/v1#x", "http://127.0.0.1:7447/m/../test", "http://127.0.0.1:7447/m/%2fresponses/v1", "http://example.org:7447/m/responses/v1"} {
		if ValidateManagedProjection(testProviderProjection(ManagedProviderEnvVar{Name: "OPENAI_BASE_URL", Value: url})) == nil {
			t.Error("accepted non-proxy destination")
		}
	}
	env := ManagedProviderEnvVar{Name: "OPENAI_MODEL", Value: "m1"}
	if ValidateManagedProjection(testProviderProjection(env, env)) == nil {
		t.Error("accepted repeated variable")
	}
}

func TestManagedProjectionNativePolicyPort(t *testing.T) {
	const local = "http://127.0.0.1:52887"
	for _, path := range []string{"/m/anthropic", "/p/prv_abc"} {
		input := ManagedPolicyInput{EnabledDrivers: []string{ProviderDriverClaudeAgent}, DriverEnv: map[string][]ManagedProviderEnvVar{
			ProviderDriverClaudeAgent: {{Name: "ANTHROPIC_BASE_URL", Value: local + path}},
		}}
		normalized := CanonicalPolicyInput(input, local)
		if normalized.DriverEnv[ProviderDriverClaudeAgent][0].Value != DefaultModelProxyBaseURL+path || input.DriverEnv[ProviderDriverClaudeAgent][0].Value != local+path {
			t.Fatal("driver normalization lost proxy path or mutated runtime input")
		}
		if CanonicalPolicyInput(input, local+"1").DriverEnv[ProviderDriverClaudeAgent][0].Value != local+path {
			t.Fatal("unbound local origin normalized")
		}
	}
}

func TestManagedProjectionRejectsUnsafeTransport(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		ok         bool
	}{
		{"TOKEN", "sk-test", false},
		{"TOKEN", "${TOKEN}", true},
		{"TOKEN", "${OTHER}", false},
		{"PATH_ALIAS", "Bearer test", false},
		{"OPTION", "blue", true},
	} {
		p := testProviderProjection()
		transport, _ := BuildT3MCPTransport(ManagedPolicyMCP{Kind: "stdio", Command: "test", Env: []ManagedPolicyMCPVar{{Name: tc.key, Value: tc.value}}})
		tools := []string{"write"}
		p.MCP.Rules = []ProjectedMCPRule{{Name: "test", Source: "native", Targets: []ProviderBinding{p.Providers[0].ProviderBinding}, Transport: transport, DisabledTools: &tools}}
		raw, _ := json.Marshal(p)
		var decoded ManagedProjection
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		for _, candidate := range []*ManagedProjection{p, &decoded} {
			err := ValidateManagedProjection(candidate)
			if (err == nil) != tc.ok || (err != nil && strings.Contains(err.Error(), tc.value)) {
				t.Errorf("transport validation mismatch for %s", tc.key)
			}
		}
	}
}

func TestMCPLimitationValidationAndDigest(t *testing.T) {
	for _, reason := range []string{"policy_disabled", "agent_unavailable", "agent_unsupported", "tool_filter_unsupported", "transport_unsupported", "gateway_unsupported", "runtime_upgrade_required"} {
		if !(MCPLimitation{Name: "tools_2", Reason: reason}).Valid() {
			t.Fatalf("rejected known reason %s", reason)
		}
	}
	for _, name := range []string{"t3-code", "t3-code-direct", "9tools", strings.Repeat("x", 49)} {
		if !(MCPLimitation{Name: name, Reason: "name_unsupported"}).Valid() || (MCPLimitation{Name: name, Reason: "policy_disabled"}).Valid() {
			t.Fatal("unsupported platform name received a normal rule")
		}
	}
	for _, limit := range []MCPLimitation{
		{},
		{Name: "tools"},
		{Reason: "agent_unavailable"},
		{Name: "tools", Reason: "unknown"},
		{Name: "tools", Driver: "claude-code", Reason: "agent_unavailable"},
		{Name: "tools", Driver: ProviderDriverCodex, Reason: "agent_unsupported"},
		{Name: "tools", Driver: ProviderDriverCodex, Reason: "tool_filter_unsupported"},
		{Name: "tools", Driver: ProviderDriverClaudeAgent, Reason: "gateway_unsupported"},
		{Name: "tools", Reason: "name_unsupported"},
		{Name: "bad name", Reason: "name_unsupported"},
		{Name: "t3-code", Driver: "codex", Reason: "name_unsupported"},
		{Name: "tools\n", Reason: "policy_disabled"},
		{Name: strings.Repeat("x", 65), Reason: "name_unsupported"},
	} {
		if limit.Valid() {
			t.Fatal("accepted invalid MCP limitation")
		}
	}
	p := testProviderProjection()
	p.MCP.Rules = []ProjectedMCPRule{{Name: "off", Source: "blocked"}, {Name: "shared", Source: "t3"}}
	base, err := ManagedProjectionDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	off := MCPLimitation{Name: "off", Reason: "policy_disabled"}
	old := MCPLimitation{Name: "9tools", Reason: "name_unsupported"}
	p.MCPLimitations = []MCPLimitation{off, old}
	digest, err := ManagedProjectionDigest(p)
	if err != nil || digest == base || p.MCPLimitations[0] != off {
		t.Fatal("limitations missing from digest or reordered in input")
	}
	p.MCPLimitations = []MCPLimitation{old, off}
	if got, err := ManagedProjectionDigest(p); err != nil || got != digest {
		t.Fatal("unstable limitation digest")
	}
	for _, limits := range [][]MCPLimitation{
		{off, off},
		{{Name: "shared", Reason: "agent_unsupported"}},
		{{Name: "absent", Reason: "policy_disabled"}},
		{{Name: "off", Reason: "sensitive detail"}},
		{{Name: "off", Driver: "unknown", Reason: "agent_unsupported"}},
	} {
		p.MCPLimitations = limits
		if _, err := ManagedProjectionDigest(p); err == nil || strings.Contains(err.Error(), "sensitive detail") {
			t.Error("invalid limitation accepted or echoed")
		}
	}
}
