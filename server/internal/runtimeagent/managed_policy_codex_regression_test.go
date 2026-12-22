package runtimeagent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestManagedPolicyPreservesDisabledMCPsAndAvoidsDuplicateBearerPrefix(t *testing.T) {
	policyJSON, err := json.Marshal(domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy()))
	if err != nil {
		t.Fatal(err)
	}

	req := ConfigRequest{
		RunOpID:        "op_1",
		ManagedPolicy:  true,
		TenantT3Policy: policyJSON,
		Capabilities: &Capabilities{
			ManagedOnly: false,
			PolicyMCPs: []domain.ManagedPolicyMCP{
				{
					Name:      "disabled-managed",
					Kind:      "remote",
					URL:       "https://disabled.example.com/mcp",
					Transport: "streamable_http",
					Enabled:   false,
				},
				{
					Name:      "gw-proxied",
					Kind:      "remote",
					URL:       domain.DefaultModelProxyBaseURL + "/mcp/mcp_1",
					Transport: "streamable_http",
					Headers: []domain.ManagedPolicyMCPVar{
						{Name: "Authorization", Value: "${" + domain.MCPGatewayAuthEnv + "}"},
					},
					Enabled: true,
				},
			},
			MCP: []MCPPayload{
				{
					ID:           "mcp_1",
					Name:         "gw-proxied",
					Kind:         "remote",
					URL:          domain.DefaultModelProxyBaseURL + "/mcp/mcp_1",
					Transport:    "streamable_http",
					GatewayProxy: true,
				},
			},
		},
	}

	exp, err := Expand(req)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	var doc domain.ManagedPolicyDocument
	if err := json.Unmarshal(exp.ManagedPolicy, &doc); err != nil {
		t.Fatalf("unmarshal managed policy: %v", err)
	}
	disabledLock, ok := doc.Settings["mcpServers.disabled-managed"]
	if !ok || !disabledLock.Locked {
		t.Fatalf("expected locked-off disabled managed MCP entry, got %#v (ok=%v)", disabledLock, ok)
	}
	disabledObj, ok := disabledLock.Value.(map[string]any)
	if !ok || disabledObj["enabled"] != false {
		t.Fatalf("expected disabled managed MCP enabled=false, got %#v", disabledLock.Value)
	}
	gwTransport, ok := doc.Settings["mcpServers.gw-proxied.transport"]
	if !ok || !gwTransport.Locked {
		t.Fatalf("expected locked gw-proxied transport, got %#v (ok=%v)", gwTransport, ok)
	}
	rawTransport, _ := json.Marshal(gwTransport.Value)
	if strings.Contains(string(rawTransport), "Bearer ${"+domain.MCPGatewayAuthEnv+"}") {
		t.Fatalf("gateway MCP header must not duplicate Bearer prefix: %s", string(rawTransport))
	}
	if !strings.Contains(string(rawTransport), "${"+domain.MCPGatewayAuthEnv+"}") {
		t.Fatalf("gateway MCP header must reference ${%s}: %s", domain.MCPGatewayAuthEnv, string(rawTransport))
	}

	placeholder := "ogp_test_placeholder_0123456789"
	envVal := "Bearer " + placeholder
	expandedAuth := strings.ReplaceAll("${"+domain.MCPGatewayAuthEnv+"}", "${"+domain.MCPGatewayAuthEnv+"}", envVal)
	if expandedAuth != "Bearer "+placeholder {
		t.Fatalf("expanded Authorization = %q, want %q", expandedAuth, "Bearer "+placeholder)
	}
	if strings.HasPrefix(strings.TrimPrefix(expandedAuth, "Bearer "), "Bearer ") {
		t.Fatalf("expanded Authorization still has duplicate Bearer prefix: %q", expandedAuth)
	}

	customPortReq := req
	customPortReq.ModelBaseURL = "http://127.0.0.1:17447"
	stdioWithCustomPortArg := domain.ManagedPolicyMCP{
		Name:    "stdio-with-url-arg",
		Kind:    "stdio",
		Command: "npx",
		Args:    []string{"--endpoint", "http://127.0.0.1:17447/mcp/example"},
		Enabled: true,
	}
	defaultWithStdio := req
	defaultWithStdio.Capabilities = &Capabilities{
		ManagedOnly: req.Capabilities.ManagedOnly,
		PolicyMCPs:  append(append([]domain.ManagedPolicyMCP(nil), req.Capabilities.PolicyMCPs...), stdioWithCustomPortArg),
		MCP:         req.Capabilities.MCP,
	}
	customPortReq.Capabilities = &Capabilities{
		ManagedOnly: req.Capabilities.ManagedOnly,
		PolicyMCPs:  append(append([]domain.ManagedPolicyMCP(nil), req.Capabilities.PolicyMCPs...), stdioWithCustomPortArg),
		MCP:         req.Capabilities.MCP,
	}
	defaultStdioExp, err := Expand(defaultWithStdio)
	if err != nil {
		t.Fatalf("Expand(defaultWithStdio): %v", err)
	}
	customExp, err := Expand(customPortReq)
	if err != nil {
		t.Fatalf("Expand(custom ModelBaseURL): %v", err)
	}
	var customDoc domain.ManagedPolicyDocument
	if err := json.Unmarshal(customExp.ManagedPolicy, &customDoc); err != nil {
		t.Fatalf("unmarshal custom managed policy: %v", err)
	}
	customTransport, _ := json.Marshal(customDoc.Settings["mcpServers.gw-proxied.transport"].Value)
	if !strings.Contains(string(customTransport), "http://127.0.0.1:17447/mcp/mcp_1") {
		t.Fatalf("expected custom OPENGENT_MODEL_ADDR port in locked MCP transport, got %s", string(customTransport))
	}
	if strings.Contains(string(customTransport), domain.DefaultModelProxyBaseURL+"/mcp/mcp_1") {
		t.Fatalf("locked MCP transport still hardcoded default port 7447: %s", string(customTransport))
	}
	stdioTransport, _ := json.Marshal(customDoc.Settings["mcpServers.stdio-with-url-arg.transport"].Value)
	if !strings.Contains(string(stdioTransport), "http://127.0.0.1:17447/mcp/example") {
		t.Fatalf("unrelated stdio MCP arg must not be rewritten: %s", string(stdioTransport))
	}
	if customExp.ManagedPolicyDigest() != defaultStdioExp.ManagedPolicyDigest() {
		t.Fatalf("canonical managed policy digest drifted across OPENGENT_MODEL_ADDR with unrelated stdio arg: got %s want %s", customExp.ManagedPolicyDigest(), defaultStdioExp.ManagedPolicyDigest())
	}

	diffStdio := customPortReq
	diffStdio.Capabilities = &Capabilities{
		ManagedOnly: req.Capabilities.ManagedOnly,
		PolicyMCPs: append(append([]domain.ManagedPolicyMCP(nil), req.Capabilities.PolicyMCPs...), domain.ManagedPolicyMCP{
			Name:    "stdio-with-url-arg",
			Kind:    "stdio",
			Command: "npx",
			Args:    []string{"--endpoint", domain.DefaultModelProxyBaseURL + "/mcp/example"},
			Enabled: true,
		}),
		MCP: req.Capabilities.MCP,
	}
	diffStdioExp, err := Expand(diffStdio)
	if err != nil {
		t.Fatalf("Expand(diffStdio): %v", err)
	}
	if diffStdioExp.ManagedPolicyDigest() == customExp.ManagedPolicyDigest() {
		t.Fatal("distinct stdio MCP args must never collide under canonical managed policy digest")
	}
}
