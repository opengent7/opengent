package oginit

import (
	"encoding/json"
	"testing"
)

func TestPreserveProviderUserSettingsRespectsDisableAndRenameOverAdapterDefaults(t *testing.T) {
	t.Parallel()

	existing := []byte(`{
		"providerInstances": {
			"qwencode": {
				"driver": "qwencode",
				"enabled": false,
				"displayName": "My Custom Qwen",
				"usageAccess": "denied",
				"config": {
					"baseURL": "http://old-gateway/m",
					"customModels": ["qwen-custom-1"]
				}
			},
			"revoked-provider": {
				"driver": "codex",
				"enabled": true,
				"displayName": "Should Be Pruned"
			}
		}
	}`)

	incoming := []byte(`{
		"providerInstances": {
			"qwencode": {
				"driver": "qwencode",
				"enabled": true,
				"displayName": "Qwen Code",
				"usageAccess": "allowed",
				"config": {
					"baseURL": "http://new-gateway/m"
				}
			}
		}
	}`)

	merged, err := preserveProviderUserSettings(existing, incoming)
	if err != nil {
		t.Fatalf("preserveProviderUserSettings: %v", err)
	}
	var out struct {
		ProviderInstances map[string]struct {
			Enabled     bool           `json:"enabled"`
			DisplayName string         `json:"displayName"`
			UsageAccess string         `json:"usageAccess"`
			Config      map[string]any `json:"config"`
		} `json:"providerInstances"`
	}
	if err := json.Unmarshal(merged, &out); err != nil {
		t.Fatalf("unmarshal merged: %v", err)
	}
	if _, stillPresent := out.ProviderInstances["revoked-provider"]; stillPresent {
		t.Fatal("expected revoked provider instance to be pruned")
	}
	qwen, ok := out.ProviderInstances["qwencode"]
	if !ok {
		t.Fatal("expected qwencode instance in merged output")
	}
	if qwen.Enabled {
		t.Fatal("expected user enabled=false preference to survive adapter enabled=true")
	}
	if qwen.DisplayName != "My Custom Qwen" {
		t.Fatalf("expected user displayName preserved, got %q", qwen.DisplayName)
	}
	if qwen.UsageAccess != "denied" {
		t.Fatalf("expected user usageAccess preserved, got %q", qwen.UsageAccess)
	}
	if qwen.Config["baseURL"] != "http://new-gateway/m" {
		t.Fatalf("expected platform baseURL updated, got %v", qwen.Config["baseURL"])
	}
	customModels, ok := qwen.Config["customModels"].([]any)
	if !ok || len(customModels) != 1 || customModels[0] != "qwen-custom-1" {
		t.Fatalf("expected customModels preserved, got %v", qwen.Config["customModels"])
	}
}
