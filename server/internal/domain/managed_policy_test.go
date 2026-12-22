package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildManagedPolicyDocumentGatewayAndACP(t *testing.T) {
	doc := BuildManagedPolicyDocument(ManagedPolicyInput{
		EnabledDrivers: []string{
			ProviderDriverPi,
			ProviderDriverClaudeAgent,
			ProviderDriverCodex,
			ProviderDriverOpenCode,
			ProviderDriverClaudeAgent,
		},
		HasACPAgents: true,
		DriverEnv: map[string][]ManagedProviderEnvVar{
			ProviderDriverClaudeAgent: {
				{Name: "ANTHROPIC_BASE_URL", Value: "http://127.0.0.1:7447/m/anthropic"},
			},
		},
	})
	raw, err := MarshalManagedPolicy(doc)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy: %v", err)
	}
	if err := ValidateManagedPolicyJSON(raw); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON: %v", err)
	}

	if doc.SchemaVersion != 1 || doc.Organization != DefaultManagedPolicyOrganization {
		t.Fatalf("unexpected header: %+v", doc)
	}
	baseDir, ok := doc.Settings["addProjectBaseDirectory"]
	if !ok || baseDir.Locked || baseDir.Value != "/workspace" {
		t.Fatalf("unexpected addProjectBaseDirectory setting: %+v", doc.Settings)
	}
	ghq, ok := doc.Settings["ghqCloneLayout"]
	if !ok || ghq.Locked || ghq.Value != false {
		t.Fatalf("unexpected ghqCloneLayout setting: %+v", doc.Settings)
	}
	updateChecks, ok := doc.Settings["enableProviderUpdateChecks"]
	if !ok || !updateChecks.Locked || updateChecks.Value != false {
		t.Fatalf("unexpected enableProviderUpdateChecks setting: %+v", doc.Settings)
	}
	if doc.Limits == nil || doc.Limits.Connect == nil || *doc.Limits.Connect ||
		doc.Limits.Telemetry == nil || *doc.Limits.Telemetry ||
		doc.Limits.Updates == nil || doc.Limits.Updates.Mode != "off" {
		t.Fatalf("unexpected base limits: %+v", doc.Limits)
	}
	wantAllowed := []string{
		ProviderDriverACPRegistry,
		ProviderDriverClaudeAgent,
		ProviderDriverCodex,
		ProviderDriverOpenCode,
		ProviderDriverPi,
	}
	gotAllowed := doc.Limits.Providers.AllowedDrivers
	if len(gotAllowed) != len(wantAllowed) {
		t.Fatalf("allowedDrivers = %v, want %v", gotAllowed, wantAllowed)
	}
	for i := range wantAllowed {
		if gotAllowed[i] != wantAllowed[i] {
			t.Fatalf("allowedDrivers[%d] = %q, want %q", i, gotAllowed[i], wantAllowed[i])
		}
	}
	if _, ok := doc.Limits.Providers.Instances[ProviderDriverACPRegistry]; ok {
		t.Fatal("acpRegistry must not be placed in limits.providers.instances")
	}
	for driver, wantBin := range map[string]string{
		ProviderDriverClaudeAgent: "/opt/opengent/bin/claude",
		ProviderDriverCodex:       "/opt/opengent/bin/codex",
		ProviderDriverOpenCode:    "/opt/opengent/bin/opencode",
		ProviderDriverPi:          "/opt/opengent/bin/pi",
	} {
		pin, ok := doc.Limits.Providers.Instances[driver]
		if !ok {
			t.Fatalf("missing instance pin for %s", driver)
		}
		if !pin.Locked || pin.BinaryPath != wantBin || pin.LaunchArgs != "" {
			t.Fatalf("unexpected pin for %s: %+v", driver, pin)
		}
	}
	claudeEnv := doc.Limits.Providers.Instances[ProviderDriverClaudeAgent].Environment
	if len(claudeEnv) != 1 || claudeEnv[0].Name != "ANTHROPIC_BASE_URL" {
		t.Fatalf("unexpected claudeAgent env: %+v", claudeEnv)
	}

	raw2, err := MarshalManagedPolicy(doc)
	if err != nil || ManagedPolicyDigest(raw) != ManagedPolicyDigest(raw2) {
		t.Fatalf("digest not deterministic: err=%v", err)
	}
}

func TestBuildManagedPolicyDocumentAllDisabledOmitsProviders(t *testing.T) {
	doc := BuildManagedPolicyDocument(ManagedPolicyInput{})
	raw, err := MarshalManagedPolicy(doc)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy: %v", err)
	}
	if err := ValidateManagedPolicyJSON(raw); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON: %v", err)
	}
	if doc.Limits == nil || doc.Limits.Providers != nil {
		t.Fatalf("expected limits.providers to be nil when all providers are disabled, got %+v", doc.Limits)
	}
	if strings.Contains(string(raw), "allowedDrivers") {
		t.Fatalf("all-disabled policy must never serialize empty allowedDrivers: %s", raw)
	}
}

func TestValidateManagedPolicyJSONRejections(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"unknown top-level key", `{"schemaVersion":1,"organization":"OpenGent","extra":true}`},
		{"unknown limit key", `{"schemaVersion":1,"organization":"OpenGent","limits":{"bogus":1}}`},
		{"wrong schemaVersion", `{"schemaVersion":2,"organization":"OpenGent"}`},
		{"blank organization", `{"schemaVersion":1,"organization":"   "}`},
		{"blank settings key", `{"schemaVersion":1,"organization":"OpenGent","settings":{"   ":{"value":"/workspace","locked":true}}}`},
		{"empty allowedDrivers", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"allowedDrivers":[]}}}`},
		{"unknown allowedDriver", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"allowedDrivers":["nonexistent"]}}}`},
		{"acpRegistry binaryPath", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"instances":{"acpRegistry":{"locked":true,"binaryPath":"/opt/opengent/bin/qwen"}}}}}`},
		{"opencode launchArgs", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"instances":{"opencode":{"locked":true,"launchArgs":"--foo"}}}}}`},
		{"duplicate env var", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"instances":{"claudeAgent":{"locked":true,"environment":[{"name":"A","value":"1"},{"name":"A","value":"2"}]}}}}}`},
		{"invalid env name", `{"schemaVersion":1,"organization":"OpenGent","limits":{"providers":{"instances":{"claudeAgent":{"locked":true,"environment":[{"name":"1BAD","value":"1"}]}}}}}`},
		{"invalid updates mode", `{"schemaVersion":1,"organization":"OpenGent","limits":{"updates":{"mode":"never"}}}`},
		{"invalid updates feedUrl", `{"schemaVersion":1,"organization":"OpenGent","limits":{"updates":{"mode":"auto","feedUrl":"http://example.com/feed"}}}`},
		{"invalid maxRuntimeMode", `{"schemaVersion":1,"organization":"OpenGent","limits":{"maxRuntimeMode":"god-mode"}}`},
		{"empty clients", `{"schemaVersion":1,"organization":"OpenGent","limits":{"clients":[]}}`},
		{"invalid client", `{"schemaVersion":1,"organization":"OpenGent","limits":{"clients":["ssh"]}}`},
		{"trailing garbage", `{"schemaVersion":1,"organization":"OpenGent"}{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateManagedPolicyJSON([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	doc := BuildManagedPolicyDocument(ManagedPolicyInput{EnabledDrivers: []string{ProviderDriverCodex}})
	b, _ := MarshalManagedPolicy(doc)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		if k != "schemaVersion" && k != "organization" && k != "settings" && k != "limits" {
			t.Fatalf("unexpected top-level key %q in %s", k, b)
		}
	}
}

func TestSafeManagedPolicyURL(t *testing.T) {
	if !SafeManagedPolicyURL("http://127.0.0.1:7447/m/anthropic") {
		t.Fatal("loopback gateway URL should be safe")
	}
	if !SafeManagedPolicyLoopbackURL("http://127.0.0.1:7447/m/anthropic") {
		t.Fatal("loopback http URL should pass SafeManagedPolicyLoopbackURL")
	}
	if SafeManagedPolicyLoopbackURL("https://api.example.com/v1/secret-path-token") {
		t.Fatal("remote URL must be rejected by SafeManagedPolicyLoopbackURL")
	}
	if !SafeManagedPolicyURL("https://api.example.com/v1") {
		t.Fatal("clean https URL should be safe")
	}
	for _, bad := range []string{
		"",
		"http://user:pass@127.0.0.1:7447/m/anthropic",
		"https://api.example.com/v1?api_key=secret",
		"file:///etc/passwd",
		"https://api.example.com/v1#frag",
	} {
		if SafeManagedPolicyURL(bad) {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestManagedPolicyLinkedEnvironmentsAndDocumentDigest(t *testing.T) {
	linked := false
	doc := BuildManagedPolicyDocument(ManagedPolicyInput{
		Organization:   "Acme Corp",
		EnabledDrivers: []string{ProviderDriverClaudeAgent},
	})
	doc.SupportURL = "https://help.acme.example/t3"
	doc.Limits.LinkedEnvironments = &linked

	d1, err := ManagedPolicyDocumentDigest(doc)
	if err != nil || len(d1) != 64 {
		t.Fatalf("ManagedPolicyDocumentDigest = (%q, %v), want 64-char sha256", d1, err)
	}
	raw, err := MarshalManagedPolicy(doc)
	if err != nil {
		t.Fatalf("MarshalManagedPolicy: %v", err)
	}
	if err := ValidateManagedPolicyJSON(raw); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON: %v", err)
	}
	if !strings.Contains(string(raw), `"linkedEnvironments":false`) {
		t.Fatalf("expected linkedEnvironments in serialized policy: %s", raw)
	}
	if d2 := ManagedPolicyDigest(raw); d2 != d1 {
		t.Fatalf("digest mismatch: doc=%s raw=%s", d1, d2)
	}

	locked := ManagedPolicyLockedSettings(doc)
	if len(locked) != 1 || locked[0] != "enableProviderUpdateChecks" {
		t.Fatalf("locked settings = %v", locked)
	}

	badSupport := doc
	badSupport.SupportURL = "http://insecure.example/support"
	if _, err := ManagedPolicyDocumentDigest(badSupport); err == nil {
		t.Fatal("expected http supportUrl to be rejected")
	}

	dupClients := doc
	dupClients.Limits.Clients = []string{"remote", "remote"}
	if _, err := ManagedPolicyDocumentDigest(dupClients); err == nil {
		t.Fatal("expected duplicate clients to be rejected")
	}
}
