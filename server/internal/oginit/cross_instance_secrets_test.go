package oginit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/snapshot"
)

func TestSanitizeCrossInstanceT3SecretsRoundTrip(t *testing.T) {
	t.Parallel()
	srcHome := t.TempDir()
	srcWork := t.TempDir()
	srcSecrets := filepath.Join(srcHome, ".t3", "userdata", "secrets")
	if err := os.MkdirAll(srcSecrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"server-signing-key.bin":                                          "OGSS\x01encrypted-by-instance-A-signing",
		"mcp-oauth-signing-key.bin":                                       "OGSS\x01encrypted-by-instance-A-oauth",
		"source-control-github-tokens-github.bin":                         "OGSS\x01encrypted-by-instance-A-token",
		"mcp-server-remote-api-header.bin":                                "OGSS\x01encrypted-by-instance-A-mcp",
		"stale-partial.bin.tmp":                                           "OGSS\x01partial",
		"server-signing-key.bin.550e8400-e29b-41d4-a716-446655440000.tmp": "OGSS\x01uuid-temp-1",
		"source-control-github.bin.abcd1234.tmp":                          "OGSS\x01uuid-temp-2",
		"README.txt":                                                      "non-secret-note",
	} {
		if err := os.WriteFile(filepath.Join(srcSecrets, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settingsJSON := `{
  "ghqCloneLayout": true,
  "customStringList": ["__REDACTED__", "••••••"],
  "providerInstances": {
    "custom-openai": {
      "driver": "opencode",
      "displayName": "__REDACTED__",
      "config": {
        "apiKey": "••••••",
        "serverPassword": "__REDACTED__",
        "serverUrl": "https://opencode.example.com"
      },
      "environment": [
        { "name": "SECRET_ENV", "value": "", "sensitive": true, "valueRedacted": true },
        { "name": "PLAIN_ENV", "value": "__REDACTED__", "sensitive": false }
      ]
    }
  },
  "usageLimitSources": {
    "hub-1": { "name": "__REDACTED__", "managementKey": "••••••" }
  },
  "textGenerators": {
    "gen-1": { "apiKey": "••••••", "label": "••••••" }
  },
  "cloudSpeechCredentials": {
    "openai": "••••••"
  },
  "easDeviceHosts": [
    { "id": "eas-1", "name": "__REDACTED__", "accessToken": "••••••" }
  ],
  "simlockDeviceHosts": [
    { "id": "sim-1", "name": "__REDACTED__", "agentToken": "••••••" }
  ],
  "sourceControlHosts": {
    "github": {
      "tokens": {
        "github.com": "••••••",
        "ghe.corp.example": { "provider": "vault", "reference": "op://Corp/GHE/token" }
      }
    },
    "bitbucket": {
      "email": "dev@example.com",
      "apiToken": "••••••"
    }
  },
  "mcpServers": {
    "remote-api": {
      "transport": {
        "type": "http",
        "url": "https://mcp.example.com/rpc",
        "headers": [
          { "name": "Authorization", "value": "", "sensitive": true, "valueRedacted": true },
          { "name": "X-Region", "value": "__REDACTED__", "sensitive": false }
        ]
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(srcHome, ".t3", "userdata", "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var archive bytes.Buffer
	if err := snapshot.PackTar(&archive, snapshot.Roots{"home": srcHome, "workspace": srcWork}); err != nil {
		t.Fatalf("PackTar: %v", err)
	}

	sameHome := t.TempDir()
	sameWork := t.TempDir()
	if err := snapshot.UnpackTar(bytes.NewReader(archive.Bytes()), snapshot.Roots{"home": sameHome, "workspace": sameWork}); err != nil {
		t.Fatalf("UnpackTar same: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sameHome, ".t3", "userdata", "secrets", "server-signing-key.bin")); err != nil {
		t.Fatalf("same-instance restore must preserve signing key: %v", err)
	}

	dstHome := t.TempDir()
	dstWork := t.TempDir()
	if err := snapshot.UnpackTar(bytes.NewReader(archive.Bytes()), snapshot.Roots{"home": dstHome, "workspace": dstWork}); err != nil {
		t.Fatalf("UnpackTar cross: %v", err)
	}
	if err := SanitizeCrossInstanceT3Secrets(dstHome); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}

	for _, removed := range []string{
		"server-signing-key.bin",
		"mcp-oauth-signing-key.bin",
		"source-control-github-tokens-github.bin",
		"mcp-server-remote-api-header.bin",
		"stale-partial.bin.tmp",
		"server-signing-key.bin.550e8400-e29b-41d4-a716-446655440000.tmp",
		"source-control-github.bin.abcd1234.tmp",
	} {
		if _, err := os.Stat(filepath.Join(dstHome, ".t3", "userdata", "secrets", removed)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be removed on cross-instance restore, got err=%v", removed, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dstHome, ".t3", "userdata", "secrets", "README.txt")); err != nil {
		t.Fatalf("non-bin file should remain intact: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dstHome, ".t3", "userdata", "settings.json"))
	if err != nil {
		t.Fatalf("read scrubbed settings.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse scrubbed settings.json: %v", err)
	}
	if doc["ghqCloneLayout"] != true {
		t.Fatalf("non-secret setting lost: %+v", doc)
	}
	list := doc["customStringList"].([]any)
	if len(list) != 2 || list[0] != "__REDACTED__" || list[1] != "••••••" {
		t.Fatalf("non-secret string array corrupted: %+v", list)
	}
	pi := doc["providerInstances"].(map[string]any)["custom-openai"].(map[string]any)
	if pi["displayName"] != "__REDACTED__" {
		t.Fatalf("providerInstances.displayName corrupted: %+v", pi)
	}
	piCfg := pi["config"].(map[string]any)
	if piCfg["apiKey"] != "" || piCfg["serverPassword"] != "" || piCfg["serverUrl"] != "https://opencode.example.com" {
		t.Fatalf("providerInstances.config scrub mismatch: %+v", piCfg)
	}
	piEnv := pi["environment"].([]any)
	if _, hasVR := piEnv[0].(map[string]any)["valueRedacted"]; hasVR || piEnv[1].(map[string]any)["value"] != "__REDACTED__" {
		t.Fatalf("providerInstances.environment scrub mismatch: %+v", piEnv)
	}
	hub := doc["usageLimitSources"].(map[string]any)["hub-1"].(map[string]any)
	if hub["name"] != "__REDACTED__" || hub["managementKey"] != "" {
		t.Fatalf("usageLimitSources mismatch: %+v", hub)
	}
	gen := doc["textGenerators"].(map[string]any)["gen-1"].(map[string]any)
	if gen["apiKey"] != "" || gen["label"] != "••••••" {
		t.Fatalf("textGenerators mismatch: %+v", gen)
	}
	if doc["cloudSpeechCredentials"].(map[string]any)["openai"] != "" {
		t.Fatalf("cloudSpeechCredentials not scrubbed: %+v", doc["cloudSpeechCredentials"])
	}
	eas := doc["easDeviceHosts"].([]any)[0].(map[string]any)
	if eas["name"] != "__REDACTED__" || eas["accessToken"] != "" {
		t.Fatalf("easDeviceHosts mismatch: %+v", eas)
	}
	sim := doc["simlockDeviceHosts"].([]any)[0].(map[string]any)
	if sim["name"] != "__REDACTED__" || sim["agentToken"] != "" {
		t.Fatalf("simlockDeviceHosts mismatch: %+v", sim)
	}
	hosts := doc["sourceControlHosts"].(map[string]any)
	ghTokens := hosts["github"].(map[string]any)["tokens"].(map[string]any)
	if _, exists := ghTokens["github.com"]; exists {
		t.Fatalf("redacted inline github.com token must be removed: %+v", ghTokens)
	}
	ref, ok := ghTokens["ghe.corp.example"].(map[string]any)
	if !ok || ref["provider"] != "vault" || ref["reference"] != "op://Corp/GHE/token" {
		t.Fatalf("external SecretReference must be preserved: %+v", ghTokens)
	}
	bb := hosts["bitbucket"].(map[string]any)
	if bb["email"] != "dev@example.com" || bb["apiToken"] != "" {
		t.Fatalf("bitbucket redacted apiToken must be cleared while keeping email: %+v", bb)
	}
	headers := doc["mcpServers"].(map[string]any)["remote-api"].(map[string]any)["transport"].(map[string]any)["headers"].([]any)
	authHeader := headers[0].(map[string]any)
	if _, hasRedacted := authHeader["valueRedacted"]; hasRedacted || authHeader["value"] != "" {
		t.Fatalf("MCP header valueRedacted must be cleared: %+v", authHeader)
	}
	regionHeader := headers[1].(map[string]any)
	if regionHeader["value"] != "__REDACTED__" {
		t.Fatalf("non-sensitive MCP header corrupted: %+v", regionHeader)
	}
}

func TestSanitizeCrossInstanceT3SecretsScrubsInlinePlaintextAndLegacyShapes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "ghqCloneLayout": true,
  "github": {
    "tokens": {
      "github.com": "ghp_legacy_inline_secret",
      "ghe.corp.example": { "provider": "vault", "reference": "op://Corp/LegacyGHE/token" }
    },
    "signIns": {
      "github.com": "{\"accessToken\":\"ghu_legacy_signin\"}"
    }
  },
  "bitbucket": {
    "email": "legacy@example.com",
    "apiToken": "bb_legacy_api_secret",
    "accessToken": "bb_legacy_access_secret"
  },
  "providers": {
    "opencode": {
      "serverPassword": "oc_legacy_password",
      "serverUrl": "https://legacy-oc.example.com"
    }
  },
  "sourceControlHosts": {
    "github": {
      "tokens": {
        "github.com": "ghp_inline_secret",
        "ghe.corp.example": { "provider": "vault", "reference": "op://Corp/GHE/token" }
      },
      "signIns": {
        "github.com": "{\"accessToken\":\"ghu_current_signin\"}"
      }
    },
    "gitlab": {
      "tokens": { "gitlab.example.com": "glpat_inline_secret" }
    },
    "bitbucket": {
      "email": "dev@example.com",
      "apiToken": "bb_inline_api_secret",
      "accessToken": "bb_inline_access_secret"
    },
    "gitcafe": {
      "token": "cafe_inline_secret"
    }
  },
  "providerInstances": {
    "oc-1": {
      "driver": "opencode",
      "displayName": "__REDACTED__",
      "config": {
        "apiKey": "prov_inline_api_key",
        "serverPassword": "prov_inline_password",
        "serverUrl": "https://oc.example.com"
      },
      "environment": [
        { "name": "INLINE_SENSITIVE", "value": "env_inline_secret", "sensitive": true },
        { "name": "EXT_REF_ENV", "value": { "provider": "vault", "reference": "op://Corp/Env/key" }, "sensitive": true },
        { "name": "PLAIN_ENV", "value": "__REDACTED__", "sensitive": false }
      ]
    }
  },
  "mcpServers": {
    "native-http": {
      "transport": {
        "type": "http",
        "url": "https://mcp.example.com/rpc",
        "headers": [
          { "name": "Authorization", "value": "Bearer native_inline_hdr", "sensitive": true },
          { "name": "X-Region", "value": "__REDACTED__", "sensitive": false }
        ],
        "oauth": {
          "clientId": "cid-native",
          "clientSecret": { "value": "oauth_native_obj_secret", "sensitive": true, "valueRedacted": true, "storedAs": { "server": "old" } }
        }
      }
    },
    "shorthand-url": {
      "url": "https://mcp.linear.app/mcp",
      "headers": {
        "Authorization": "Bearer shorthand_hdr_secret",
        "X-Vault": { "provider": "vault", "reference": "op://Corp/Mcp/hdr" }
      },
      "oauth": {
        "clientId": "cid-short-1",
        "clientSecret": "oauth_shorthand_str_secret"
      }
    },
    "shorthand-serverUrl": {
      "serverUrl": "https://gmailmcp.googleapis.com/mcp/v1",
      "oauth": {
        "clientId": "cid-short-2",
        "clientSecret": { "value": "oauth_shorthand_obj_secret", "sensitive": true }
      }
    },
    "shorthand-stdio": {
      "command": "npx",
      "args": ["-y", "docs-mcp"],
      "env": { "DOCS_TOKEN": "${DOCS_TOKEN}" }
    }
  },
  "projectSettingsOverrides": {
    "proj-1": {
      "mcpServers": {
        "proj-http": {
          "url": "https://proj-mcp.example.com/rpc",
          "headers": { "X-Api-Key": "proj_shorthand_secret" },
          "oauth": { "clientId": "cid-proj", "clientSecret": "proj_oauth_secret" }
        },
        "proj-native": {
          "transport": {
            "type": "http",
            "url": "https://proj-native.example.com/rpc",
            "headers": [
              { "name": "Authorization", "value": "Bearer proj_native_secret", "sensitive": true }
            ],
            "oauth": {
              "clientId": "cid-proj-2",
              "clientSecret": { "value": "proj_native_oauth_secret", "sensitive": true }
            }
          }
        }
      }
    }
  },
  "usageLimitSources": {
    "hub-1": { "name": "My Hub", "managementKey": "usage_inline_secret" }
  },
  "textGenerators": {
    "gen-1": { "apiKey": "textgen_inline_secret", "label": "My Gen" }
  },
  "cloudSpeechCredentials": {
    "openai": "speech_inline_secret",
    "elevenlabs": { "provider": "vault", "reference": "op://Corp/Speech/key" }
  },
  "easDeviceHosts": [
    { "id": "eas-1", "name": "Host", "accessToken": "eas_inline_secret" }
  ],
  "simlockDeviceHosts": [
    { "id": "sim-1", "name": "Sim", "agentToken": "sim_inline_secret" }
  ]
}`
	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	rawStr := string(raw)
	for _, forbidden := range []string{
		"ghp_legacy_inline_secret",
		"ghu_legacy_signin",
		"bb_legacy_api_secret",
		"bb_legacy_access_secret",
		"oc_legacy_password",
		"ghp_inline_secret",
		"ghu_current_signin",
		"glpat_inline_secret",
		"bb_inline_api_secret",
		"bb_inline_access_secret",
		"cafe_inline_secret",
		"prov_inline_api_key",
		"prov_inline_password",
		"env_inline_secret",
		"native_inline_hdr",
		"oauth_native_obj_secret",
		"shorthand_hdr_secret",
		"oauth_shorthand_str_secret",
		"oauth_shorthand_obj_secret",
		"proj_shorthand_secret",
		"proj_oauth_secret",
		"proj_native_secret",
		"proj_native_oauth_secret",
		"usage_inline_secret",
		"textgen_inline_secret",
		"speech_inline_secret",
		"eas_inline_secret",
		"sim_inline_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("inline secret %q survived cross-instance sanitize:\n%s", forbidden, rawStr)
		}
	}
	for _, required := range []string{
		"op://Corp/LegacyGHE/token",
		"op://Corp/GHE/token",
		"op://Corp/Env/key",
		"op://Corp/Mcp/hdr",
		"op://Corp/Speech/key",
		"legacy@example.com",
		"dev@example.com",
		"https://legacy-oc.example.com",
		"https://oc.example.com",
		"${DOCS_TOKEN}",
		"__REDACTED__",
	} {
		if !bytes.Contains(raw, []byte(required)) {
			t.Fatalf("expected non-secret/external-ref %q to be preserved:\n%s", required, rawStr)
		}
	}
}

func TestSanitizeCrossInstanceT3SecretsScrubsOTLPAndNonSensitiveAuthHeadersWithLenientJSON(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := "\xEF\xBB\xBF{\n" +
		"  // User comment about OTLP & MCP\n" +
		"  \"observability\": {\n" +
		"    \"otlpTracesUrl\": \"https://user:otlp-password@otel.example/v1/traces?api_key=otlp-key\",\n" +
		"    \"otlpMetricsUrl\": \"http://localhost:4318/v1/metrics\", /* keep plain URL */\n" +
		"    \"otlpLogsUrl\": \"https://otel.example/v1/logs?token=otlp-log-secret\",\n" +
		"  },\n" +
		"  \"mcpServers\": {\n" +
		"    \"wrapped-unmarked\": {\n" +
		"      \"transport\": {\n" +
		"        \"type\": \"http\",\n" +
		"        \"url\": \"https://mcp.example.com/a//b/*not-comment*/\",\n" +
		"        \"headers\": [\n" +
		"          { \"name\": \"Authorization\", \"value\": \"Bearer omitted_sensitive_secret\" },\n" +
		"          { \"name\": \"x-api-key\", \"value\": \"explicit_false_apikey\", \"sensitive\": false },\n" +
		"          { \"name\": \"X-Auth-Token\", \"value\": \"explicit_false_token\", \"sensitive\": false },\n" +
		"          { \"name\": \"X-Region\", \"value\": \"us-east\\\"//keep,}\", \"sensitive\": false },\n" +
		"        ],\n" +
		"      },\n" +
		"    },\n" +
		"  },\n" +
		"  \"projectSettingsOverrides\": {\n" +
		"    \"proj-1\": {\n" +
		"      \"mcpServers\": {\n" +
		"        \"proj-wrapped\": {\n" +
		"          \"transport\": {\n" +
		"            \"type\": \"http\",\n" +
		"            \"url\": \"https://proj.example.com/rpc\",\n" +
		"            \"headers\": [\n" +
		"              { \"name\": \"authorization\", \"value\": \"Bearer proj_unmarked_secret\" },\n" +
		"              { \"name\": \"Cookie\", \"value\": \"sid=proj_cookie_secret\", \"sensitive\": false },\n" +
		"              { \"name\": \"X-Tenant-Hint\", \"value\": \"keep-me\", \"sensitive\": false },\n" +
		"            ],\n" +
		"          },\n" +
		"        },\n" +
		"      },\n" +
		"    },\n" +
		"  },\n" +
		"}\n"

	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets on lenient JSON: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	for _, forbidden := range []string{
		"otlp-password",
		"otlp-key",
		"otlp-log-secret",
		"omitted_sensitive_secret",
		"explicit_false_apikey",
		"explicit_false_token",
		"proj_unmarked_secret",
		"proj_cookie_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("secret %q survived cross-instance sanitize:\n%s", forbidden, string(raw))
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("sanitized settings.json must be valid JSON: %v", err)
	}
	obs := doc["observability"].(map[string]any)
	if obs["otlpTracesUrl"] != "" || obs["otlpLogsUrl"] != "" || obs["otlpMetricsUrl"] != "http://localhost:4318/v1/metrics" {
		t.Fatalf("unexpected observability after sanitize: %+v", obs)
	}
	wrapped := doc["mcpServers"].(map[string]any)["wrapped-unmarked"].(map[string]any)["transport"].(map[string]any)
	if wrapped["url"] != "https://mcp.example.com/a//b/*not-comment*/" {
		t.Fatalf("URL with comment-like tokens inside string was corrupted: %q", wrapped["url"])
	}
	hdrs := wrapped["headers"].([]any)
	if hdrs[3].(map[string]any)["value"] != `us-east"//keep,}` {
		t.Fatalf("escaped quote / comment-like business header corrupted: %+v", hdrs[3])
	}
	projHdrs := doc["projectSettingsOverrides"].(map[string]any)["proj-1"].(map[string]any)["mcpServers"].(map[string]any)["proj-wrapped"].(map[string]any)["transport"].(map[string]any)["headers"].([]any)
	if projHdrs[2].(map[string]any)["value"] != "keep-me" {
		t.Fatalf("non-sensitive project header corrupted: %+v", projHdrs[2])
	}

	merged, err := mergeJSONBytes([]byte(settingsJSON), true, []byte(`{"ghqCloneLayout": true}`))
	if err != nil {
		t.Fatalf("mergeJSONBytes lenient JSON failed: %v", err)
	}
	var mergedDoc map[string]any
	if err := json.Unmarshal(merged, &mergedDoc); err != nil || mergedDoc["ghqCloneLayout"] != true {
		t.Fatalf("unexpected merged doc: err=%v doc=%+v", err, mergedDoc)
	}

	for _, broken := range []string{
		`{"a": /* unterminated`,
		`{,"a": 1}`,
		`{"a": [1,,2]}`,
		`{"a": 1`,
	} {
		badHome := t.TempDir()
		badDir := filepath.Join(badHome, ".t3", "userdata")
		if err := os.MkdirAll(badDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badDir, "settings.json"), []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SanitizeCrossInstanceT3Secrets(badHome); err == nil {
			t.Fatalf("expected fail-closed error for broken JSON %q", broken)
		}
		if _, err := mergeJSONBytes([]byte(broken), true, []byte(`{"x":1}`)); err == nil {
			t.Fatalf("expected mergeJSONBytes fail-closed error for broken JSON %q", broken)
		}
	}
}

func TestSanitizeCrossInstanceT3SecretsRemovesCredentialBearingMcpURLs(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "mcpServers": {
    "wrapped-query-key": {
      "transport": {
        "type": "http",
        "url": "https://mcp.example.com/rpc?api_key=wrapped_url_secret",
        "headers": []
      }
    },
    "wrapped-userinfo": {
      "transport": {
        "type": "http",
        "url": "https://alice:userinfo_secret@mcp.example.com/rpc",
        "headers": []
      }
    },
    "wrapped-fragment": {
      "transport": {
        "type": "http",
        "url": "https://mcp.example.com/rpc#token=fragment_secret",
        "headers": []
      }
    },
    "shorthand-url-key": {
      "url": "https://mcp.example.com/short?access_token=shorthand_url_secret"
    },
    "shorthand-serverurl-key": {
      "serverUrl": "https://mcp.example.com/short2?key=shorthand_serverurl_secret"
    },
    "clean-with-version": {
      "transport": {
        "type": "http",
        "url": "https://mcp.example.com/rpc?version=2",
        "headers": []
      }
    }
  },
  "projectSettingsOverrides": {
    "proj-1": {
      "mcpServers": {
        "proj-url-key": {
          "transport": {
            "type": "http",
            "url": "https://proj.example.com/rpc?api_key=proj_url_secret",
            "headers": []
          }
        },
        "proj-clean": {
          "transport": {
            "type": "http",
            "url": "https://proj.example.com/rpc",
            "headers": []
          }
        }
      }
    }
  }
}`
	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	for _, forbidden := range []string{
		"wrapped_url_secret",
		"userinfo_secret",
		"fragment_secret",
		"shorthand_url_secret",
		"shorthand_serverurl_secret",
		"proj_url_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("MCP URL credential %q survived cross-instance sanitize:\n%s", forbidden, string(raw))
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse sanitized settings.json: %v", err)
	}
	mcps := doc["mcpServers"].(map[string]any)
	if len(mcps) != 1 || mcps["clean-with-version"] == nil {
		t.Fatalf("expected only clean-with-version to remain, got %+v", mcps)
	}
	projMcps := doc["projectSettingsOverrides"].(map[string]any)["proj-1"].(map[string]any)["mcpServers"].(map[string]any)
	if len(projMcps) != 1 || projMcps["proj-clean"] == nil {
		t.Fatalf("expected only proj-clean to remain, got %+v", projMcps)
	}
}

func TestMcpURLContainsCredentialsOrInvalidMatrix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		url     string
		blocked bool
	}{
		{"https://mcp.example.com/rpc#token=fixture", true},
		{"https://mcp.example.com/rpc#%74oken=fixture", true},
		{"https://mcp.example.com/rpc#%ZZ", true},
		{"https://mcp.example.com/rpc?region=%ZZ", true},
		{"https://mcp.example.com/rpc?%74oken=fixture", true},
		{"https://mcp.example.com/rpc?region=west;token=abc", true},
		{"https://mcp.example.com/rpc?region=west", false},
		{"https://mcp.example.com/rpc?region=west&version=2", false},
		{"https://mcp.example.com/rpc#section-1", false},
		{"https://user:pass@mcp.example.com/rpc", true},
		{"https://user@mcp.example.com/rpc", true},
		{"https://:@mcp.example.com/rpc", true},
		{"https://oauth.example.com/authorize?api_key=abc", true},
		{"https://oauth.example.com/token", false},
		{"https://mcp.example.com/rpc?to\tken=example", true},
		{"https://mcp.example.com/rpc?api_k\ney=example", true},
		{"https://mcp.example.com/rpc#to\rken=example", true},
		{"https://mcp.example.com/rpc?access_token=example", true},
		{"https://oauth.example.com/issuer?to\tken=example", true},
		{"https://oauth.example.com/token#api_k\ney=example", true},
		{"\thttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\t", true},
		{"\nhttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\n", true},
		{"\vhttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\v", true},
		{"\fhttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\f", true},
		{"\rhttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\r", true},
		{"\x7fhttps://mcp.example.com/rpc", true},
		{"https://mcp.example.com/rpc\x7f", true},
		{" https://mcp.example.com/rpc ", false},
	}
	for _, tc := range cases {
		got := mcpURLContainsCredentialsOrInvalid(tc.url)
		if got != tc.blocked {
			t.Errorf("mcpURLContainsCredentialsOrInvalid(%q) = %v, want %v", tc.url, got, tc.blocked)
		}
	}
}

func TestSanitizeCrossInstanceT3SecretsScrubsCredentialNamedStdioEnv(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "mcpServers": {
    "wrapped-stdio": {
      "enabled": true,
      "transport": {
        "type": "stdio",
        "command": "node",
        "args": ["server.js"],
        "env": [
          { "name": "API_TOKEN", "value": "stdio_omitted_secret" },
          { "name": "OPENAI_API_KEY", "value": "stdio_false_secret", "sensitive": false },
          { "name": "DB_PASSWORD", "value": "stdio_true_secret", "sensitive": true },
          { "name": "DOCS_TOKEN", "value": "${DOCS_TOKEN}", "sensitive": false },
          { "name": "LOG_LEVEL", "value": "debug", "sensitive": false }
        ]
      }
    },
    "shorthand-stdio": {
      "command": "npx",
      "args": ["-y", "docs-mcp"],
      "env": {
        "API_TOKEN": "shorthand_stdio_secret",
        "DOCS_TOKEN": "${DOCS_TOKEN}",
        "NODE_ENV": "production"
      }
    }
  },
  "projectSettingsOverrides": {
    "proj-1": {
      "mcpServers": {
        "proj-stdio": {
          "enabled": true,
          "transport": {
            "type": "stdio",
            "command": "python",
            "args": ["app.py"],
            "env": [
              { "name": "CLIENT_SECRET", "value": "proj_stdio_unmarked_secret", "sensitive": false },
              { "name": "REGION", "value": "us-east", "sensitive": false }
            ]
          }
        }
      }
    }
  }
}`
	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	for _, forbidden := range []string{
		"stdio_omitted_secret",
		"stdio_false_secret",
		"stdio_true_secret",
		"shorthand_stdio_secret",
		"proj_stdio_unmarked_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("stdio env credential %q survived cross-instance sanitize:\n%s", forbidden, string(raw))
		}
	}
	for _, preserved := range []string{"${DOCS_TOKEN}", "debug", "production", "us-east"} {
		if !bytes.Contains(raw, []byte(preserved)) {
			t.Fatalf("expected non-secret / env-ref %q to be preserved:\n%s", preserved, string(raw))
		}
	}
}

func TestSanitizeCrossInstanceT3SecretsScrubsHybridCommandAndURLMcpSnippets(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "mcpServers": {
    "hybrid-cmd-url": {
      "command": "node",
      "args": ["docs.js"],
      "url": "https://example.org/mcp",
      "env": {
        "API_TOKEN": "hybrid_cmd_url_secret",
        "LOG_LEVEL": "info"
      }
    },
    "hybrid-cmd-serverurl-cred": {
      "command": "node",
      "args": ["docs.js"],
      "serverUrl": "https://example.org/mcp?api_key=hybrid_srvurl_key_secret",
      "headers": { "Authorization": "Bearer hybrid_hdr_secret" },
      "oauth": { "clientId": "cid", "clientSecret": "hybrid_oauth_secret" },
      "env": { "API_TOKEN": "hybrid_cmd_srvurl_secret" }
    },
    "hybrid-cmd-empty-url": {
      "command": "node",
      "args": ["empty.js"],
      "url": "",
      "env": { "API_TOKEN": "hybrid_empty_url_secret" }
    }
  },
  "projectSettingsOverrides": {
    "proj-1": {
      "mcpServers": {
        "proj-hybrid": {
          "command": "python",
          "args": ["app.py"],
          "url": "https://proj.example.org/mcp",
          "env": {
            "API_TOKEN": "proj_hybrid_secret",
            "REGION": "eu-west"
          }
        }
      }
    }
  }
}`
	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	for _, forbidden := range []string{
		"hybrid_cmd_url_secret",
		"hybrid_srvurl_key_secret",
		"hybrid_hdr_secret",
		"hybrid_oauth_secret",
		"hybrid_cmd_srvurl_secret",
		"hybrid_empty_url_secret",
		"proj_hybrid_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("hybrid shorthand secret %q survived cross-instance sanitize:\n%s", forbidden, string(raw))
		}
	}
	for _, preserved := range []string{"info", "eu-west"} {
		if !bytes.Contains(raw, []byte(preserved)) {
			t.Fatalf("expected ordinary env value %q preserved:\n%s", preserved, string(raw))
		}
	}
}

func TestSanitizeCrossInstanceT3SecretsScrubsTransportPlusOuterShorthandFields(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	userData := filepath.Join(home, ".t3", "userdata")
	if err := os.MkdirAll(userData, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "mcpServers": {
    "docs": {
      "transport": {
        "type": "stdio",
        "command": "node",
        "args": [],
        "env": []
      },
      "headers": { "Authorization": "Bearer outer_env_header_secret" },
      "env": { "API_TOKEN": "outer_env_token_secret", "LOG_LEVEL": "debug" },
      "oauth": { "clientId": "cid", "clientSecret": "outer_env_oauth_secret" },
      "serverUrl": "https://example.org/mcp?token=outer_env_url_secret"
    }
  },
  "projectSettingsOverrides": {
    "proj-1": {
      "mcpServers": {
        "proj-docs": {
          "transport": {
            "type": "stdio",
            "command": "node",
            "args": [],
            "env": []
          },
          "headers": { "Authorization": "Bearer outer_proj_header_secret" },
          "env": { "API_TOKEN": "outer_proj_token_secret" },
          "oauth": { "clientId": "cid-p", "clientSecret": "outer_proj_oauth_secret" },
          "url": "https://example.org/proj?api_key=outer_proj_url_secret"
        }
      }
    }
  }
}`
	settingsPath := filepath.Join(userData, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err != nil {
		t.Fatalf("SanitizeCrossInstanceT3Secrets: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read sanitized settings.json: %v", err)
	}
	for _, forbidden := range []string{
		"outer_env_header_secret",
		"outer_env_token_secret",
		"outer_env_oauth_secret",
		"outer_env_url_secret",
		"outer_proj_header_secret",
		"outer_proj_token_secret",
		"outer_proj_oauth_secret",
		"outer_proj_url_secret",
	} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("outer shorthand secret %q survived transport+shorthand sanitize:\n%s", forbidden, string(raw))
		}
	}
	if !bytes.Contains(raw, []byte("debug")) {
		t.Fatalf("expected non-secret outer env value preserved:\n%s", string(raw))
	}
}

func TestSanitizeCrossInstanceT3SecretsRejectsSymlinks(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".t3", "userdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".t3", "userdata", "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := SanitizeCrossInstanceT3Secrets(home); err == nil {
		t.Fatal("expected symlinked secrets directory to be rejected")
	}
}

type fakeSanitizingAgent struct {
	fakeAgent
	called int
	err    error
}

func (f *fakeSanitizingAgent) SanitizeCrossInstanceSecrets(context.Context) error {
	f.called++
	return f.err
}

func TestHandleOpSanitizeCrossInstanceSecrets(t *testing.T) {
	t.Parallel()
	ag := &fakeSanitizingAgent{}
	srv := &Server{
		Runtime: &fakeRuntime{},
		Agent:   ag,
		Logger:  slog.New(slog.DiscardHandler),
	}
	stResp := srv.Handle(context.Background(), Request{Op: OpStatus})
	if !stResp.OK || stResp.Status == nil || !stResp.Status.CrossInstanceSanitize {
		t.Fatalf("expected CrossInstanceSanitize=true for sanitizing agent, got %+v", stResp)
	}
	legacySrv := &Server{
		Runtime: &fakeRuntime{},
		Agent:   &fakeAgent{},
		Logger:  slog.New(slog.DiscardHandler),
	}
	legacySt := legacySrv.Handle(context.Background(), Request{Op: OpStatus})
	if !legacySt.OK || legacySt.Status == nil || legacySt.Status.CrossInstanceSanitize {
		t.Fatalf("expected CrossInstanceSanitize=false for legacy agent, got %+v", legacySt)
	}
	resp := srv.Handle(context.Background(), Request{Op: OpSanitizeCrossInstanceSecrets})
	if !resp.OK || ag.called != 1 {
		t.Fatalf("expected OK and 1 call, got resp=%+v called=%d", resp, ag.called)
	}
	ag.err = errors.New("sanitize failed")
	failResp := srv.Handle(context.Background(), Request{Op: OpSanitizeCrossInstanceSecrets})
	if failResp.OK || failResp.Error == "" {
		t.Fatalf("expected failure response, got %+v", failResp)
	}
}
