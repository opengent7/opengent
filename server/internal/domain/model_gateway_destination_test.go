package domain

import "testing"

func TestCredentialDestinationAndCatalogKeys(t *testing.T) {
	t.Run("normalizes scheme, default port, trailing slash, and v1/v1beta", func(t *testing.T) {
		k1, ok := CredentialDestinationKey("https://API.OpenAI.com:443/v1/")
		if !ok || k1 != "https://api.openai.com" {
			t.Fatalf("got (%q, %v), want (%q, true)", k1, ok, "https://api.openai.com")
		}
		k2, ok := CredentialDestinationKey("https://api.openai.com/v1beta")
		if !ok || k2 != k1 {
			t.Fatalf("/v1beta key = (%q, %v), want %q", k2, ok, k1)
		}
		if !SameOriginAndPrefix("https://relay.example.com/v1", "https://relay.example.com/v1beta") {
			t.Fatal("same-origin /v1 <-> /v1beta must satisfy SameOriginAndPrefix")
		}
		catKey, ok := CatalogDestinationKey("https://relay.example.com/v1/models")
		if !ok || catKey != "https://relay.example.com" {
			t.Fatalf("CatalogDestinationKey = (%q, %v), want https://relay.example.com", catKey, ok)
		}
	})

	t.Run("isolates path-tenanted shared gateways (Cloudflare AI Gateway)", func(t *testing.T) {
		acctA := "https://gateway.ai.cloudflare.com/v1/acct-a/gw1/openai/v1"
		acctB := "https://gateway.ai.cloudflare.com/v1/acct-b/gw1/openai/v1"
		if SameOriginAndPrefix(acctA, acctB) {
			t.Fatal("different tenant path prefixes on shared gateway host must not match")
		}
		ka, okA := CredentialDestinationKey(acctA)
		kb, okB := CatalogDestinationKey("https://gateway.ai.cloudflare.com/v1/acct-b/gw1/openai/v1/models")
		if !okA || !okB || ka == kb {
			t.Fatalf("expected distinct keys for Cloudflare tenants, got a=%q b=%q", ka, kb)
		}
	})

	t.Run("rejects path traversal and encoded slash smuggling", func(t *testing.T) {
		for _, bad := range []string{
			"https://gateway.ai.cloudflare.com/v1/acct-a/../acct-b/openai/v1",
			"https://gateway.ai.cloudflare.com/v1/acct-a/%2e%2e/acct-b/openai/v1",
			"https://relay.example.com/tenant%2fother/v1",
			"ftp://relay.example.com/v1",
		} {
			if k, ok := CredentialDestinationKey(bad); ok {
				t.Fatalf("CredentialDestinationKey(%q) = %q, want rejected", bad, k)
			}
		}
	})
}

func TestNativeProviderDestinationKeysAndAuthorization(t *testing.T) {
	t.Run("multi-endpoint preset authorizes subset and rejects foreign additions", func(t *testing.T) {
		oldKeys, ok := NativeProviderDestinationKeys(SavedProviderURLSet{
			UpstreamProvider: UpstreamOpenAICompatible,
			ChatBaseURL:      "https://api.synthetic.new/openai/v1",
			AnthropicBaseURL: "https://api.synthetic.new/anthropic",
		}, UpstreamCloudConfig{})
		if !ok || len(oldKeys) != 2 {
			t.Fatalf("oldKeys = (%v, %v), want 2 keys", oldKeys, ok)
		}
		// Removing one protocol narrows the destination set -> allowed.
		narrowed, ok := NativeProviderDestinationKeys(SavedProviderURLSet{
			UpstreamProvider: UpstreamOpenAICompatible,
			ChatBaseURL:      "https://api.synthetic.new/openai/v1beta",
		}, UpstreamCloudConfig{})
		if !ok || !AuthorizeCredentialDestinations(oldKeys, narrowed) {
			t.Fatalf("narrowed same-prefix destination must be authorized: old=%v new=%v", oldKeys, narrowed)
		}
		// Moving to another path prefix on the same host -> rejected.
		expanded, ok := NativeProviderDestinationKeys(SavedProviderURLSet{
			UpstreamProvider: UpstreamOpenAICompatible,
			ChatBaseURL:      "https://api.synthetic.new/attacker/v1",
		}, UpstreamCloudConfig{})
		if !ok || AuthorizeCredentialDestinations(oldKeys, expanded) {
			t.Fatalf("new path prefix must be rejected: old=%v new=%v", oldKeys, expanded)
		}
	})

	t.Run("cloud qualifiers isolate Vertex projects and Bedrock regions", func(t *testing.T) {
		vOld, ok := NativeProviderDestinationKeys(
			SavedProviderURLSet{UpstreamProvider: UpstreamVertex},
			UpstreamCloudConfig{GCPProjectID: "proj-corp", GCPLocation: "us-central1"},
		)
		if !ok {
			t.Fatal("expected valid Vertex destination keys")
		}
		vOtherProj, ok := NativeProviderDestinationKeys(
			SavedProviderURLSet{UpstreamProvider: UpstreamVertex},
			UpstreamCloudConfig{GCPProjectID: "proj-evil", GCPLocation: "us-central1"},
		)
		if !ok || AuthorizeCredentialDestinations(vOld, vOtherProj) {
			t.Fatalf("Vertex project change must be rejected: old=%v new=%v", vOld, vOtherProj)
		}
		bOld, ok := NativeProviderDestinationKeys(
			SavedProviderURLSet{UpstreamProvider: UpstreamBedrock},
			UpstreamCloudConfig{AWSRegion: "us-east-1"},
		)
		bNew, ok2 := NativeProviderDestinationKeys(
			SavedProviderURLSet{UpstreamProvider: UpstreamBedrock},
			UpstreamCloudConfig{AWSRegion: "eu-west-1"},
		)
		if !ok || !ok2 || AuthorizeCredentialDestinations(bOld, bNew) {
			t.Fatalf("Bedrock region change must be rejected: old=%v new=%v", bOld, bNew)
		}
	})

	t.Run("BoundDestinationAllowsURL enforces persisted multi-destination set", func(t *testing.T) {
		bound := SerializeBoundDestinations([]string{"https://api.synthetic.new/openai", "https://api.synthetic.new/anthropic"})
		if !BoundDestinationAllowsURL(bound, "https://api.synthetic.new/openai/v1", false) {
			t.Fatal("expected bound destination to allow authorized openai endpoint")
		}
		if !BoundDestinationAllowsURL(bound, "https://api.synthetic.new/openai/v1/models", true) {
			t.Fatal("expected bound destination to allow authorized catalog endpoint")
		}
		if BoundDestinationAllowsURL(bound, "https://attacker.example/v1", false) {
			t.Fatal("bound destination must reject foreign host")
		}
		if !BoundDestinationAllowsURL("", "https://any.example/v1", false) {
			t.Fatal("empty bound_destination must stay backward-compatible for pre-migration rows")
		}
	})
}
