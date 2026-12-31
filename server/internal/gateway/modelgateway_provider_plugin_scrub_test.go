package gateway

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/native"
)

func TestScrubPluginErrRedactsSubmittedSecretsWithoutKnownPrefix(t *testing.T) {
	const key, code = "7f3c9a1b2d4e5f60718293a4", "oauthcode-5e6f7a8b9c0d"
	secrets := providerPluginAPIKeySecrets(ProviderPluginAPIKeyRequest{Key: key, Inputs: map[string]string{"token": "inputtoken-1a2b3c4d"}})
	got := scrubPluginErr("rejected key "+key+" and inputtoken-1a2b3c4d", secrets...)
	if strings.Contains(got, key) || strings.Contains(got, "inputtoken-1a2b3c4d") {
		t.Fatalf("api key path leaked: %q", got)
	}
	got = scrubPluginErr("invalid code "+code, native.CredentialSecrets(code)...)
	if strings.Contains(got, code) || !strings.Contains(got, "invalid code") {
		t.Fatalf("oauth path scrub = %q", got)
	}
	oauthSecrets := providerPluginOAuthStartSecrets(ProviderPluginOAuthStartRequest{
		Inputs: map[string]string{"client_secret": "oauthsecret-9f8e7d6c5b4a"},
	})
	got = scrubPluginErr("oauth start failed: oauthsecret-9f8e7d6c5b4a", oauthSecrets...)
	if strings.Contains(got, "oauthsecret-9f8e7d6c5b4a") {
		t.Fatalf("oauth start path leaked input secret: %q", got)
	}
}
