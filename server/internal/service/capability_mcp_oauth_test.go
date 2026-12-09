package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestPKCES256Challenge(t *testing.T) {
	t.Parallel()
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	require.Equal(t, want, pkceS256Challenge(verifier))
}

func TestExchangeOAuthToken(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, r.ParseForm())
		require.Equal(t, "authorization_code", r.Form.Get("grant_type"))
		require.Equal(t, "code123", r.Form.Get("code"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at_secret_value",
			"refresh_token": "rt_secret_value",
			"expires_in":    3600,
			"scope":         "read write",
		})
	}))
	defer srv.Close()

	tok, err := exchangeOAuthToken(t.Context(), srv.Client(), srv.URL, url.Values{
		"grant_type": {"authorization_code"},
		"code":       {"code123"},
	})
	require.NoError(t, err)
	require.Equal(t, "at_secret_value", tok.AccessToken)
	require.Equal(t, "rt_secret_value", tok.RefreshToken)
	require.Equal(t, "Bearer", tok.TokenType)
	require.Equal(t, int64(3600), tok.ExpiresIn)
	require.Equal(t, "read write", tok.Scope)
}

func TestNormalizeBuiltinWebSearchRemote(t *testing.T) {
	t.Parallel()
	rm := &domain.MCPRemote{
		DeliveryMode: domain.MCPDeliveryGateway,
		BuiltinWebSearch: &domain.MCPBuiltinWebSearch{
			Provider: domain.WebSearchProviderTavily,
			SecretID: "sec_1",
		},
	}
	normalizeBuiltinWebSearchRemote(rm)
	require.Equal(t, "streamable_http", rm.Transport)
	require.Equal(t, "https://api.tavily.com/search", rm.URL)
	require.NoError(t, (domain.MCPConfig{Remote: rm}).Validate("remote"))
}

func TestMCPSecretOriginsPinsClientSecretToTokenURL(t *testing.T) {
	t.Parallel()
	cfg := domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.approved.example/v1/mcp",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryGateway,
			Headers:      []domain.MCPValue{{Name: "X-Key", SecretID: "sec_hdr"}},
			OAuth: &domain.MCPRemoteOAuth{
				AuthorizationURL: "https://auth.idp.example/authorize",
				TokenURL:         "https://token.idp.example/oauth/token",
				ClientID:         "cid_1",
				ClientSecretID:   "sec_oauth",
			},
		},
	}
	got := mcpSecretOrigins(cfg)
	require.True(t, got["sec_hdr"]["https://mcp.approved.example:443"])
	require.False(t, got["sec_hdr"]["https://token.idp.example:443"])
	require.True(t, got["sec_oauth"]["https://token.idp.example:443"])
	require.False(t, got["sec_oauth"]["https://mcp.approved.example:443"])

	// Reusing the same secret for both Remote.URL header and a different OAuth TokenURL yields 2 distinct origins so checkMCPSecrets rejects it.
	cfgSameSecret := cfg
	rmCopy := *cfg.Remote
	oaCopy := *cfg.Remote.OAuth
	oaCopy.ClientSecretID = "sec_hdr"
	rmCopy.OAuth = &oaCopy
	cfgSameSecret.Remote = &rmCopy
	gotSame := mcpSecretOrigins(cfgSameSecret)
	require.Len(t, gotSame["sec_hdr"], 2)
}
