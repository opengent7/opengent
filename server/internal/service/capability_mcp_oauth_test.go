package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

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

	cfgSameSecret := cfg
	rmCopy := *cfg.Remote
	oaCopy := *cfg.Remote.OAuth
	oaCopy.ClientSecretID = "sec_hdr"
	rmCopy.OAuth = &oaCopy
	cfgSameSecret.Remote = &rmCopy
	gotSame := mcpSecretOrigins(cfgSameSecret)
	require.Len(t, gotSame["sec_hdr"], 2)
}
