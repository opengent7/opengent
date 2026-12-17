package handler

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/service"
)

func TestMCPOAuthCallbackLocation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		publicURL string
		redir     service.MCPOAuthCallbackRedirect
		ok        bool
		want      string
	}{
		{
			name:      "tenant scope ok includes /admin prefix",
			publicURL: "https://console.example.com/",
			redir:     service.MCPOAuthCallbackRedirect{TenantSlug: "acme"},
			ok:        true,
			want:      "https://console.example.com/admin/t/acme/capabilities?oauth=ok&tab=mcp",
		},
		{
			name:      "project scope ok redirects to project capabilities tab",
			publicURL: "https://console.example.com",
			redir:     service.MCPOAuthCallbackRedirect{TenantSlug: "acme", ProjectID: "prj_123"},
			ok:        true,
			want:      "https://console.example.com/admin/t/acme/projects/prj_123?oauth=ok&tab=capabilities",
		},
		{
			name:      "project scope error preserves project redirect",
			publicURL: "https://console.example.com",
			redir:     service.MCPOAuthCallbackRedirect{TenantSlug: "acme", ProjectID: "prj_123"},
			ok:        false,
			want:      "https://console.example.com/admin/t/acme/projects/prj_123?oauth=error&tab=capabilities",
		},
		{
			name:      "unknown tenant falls back to /admin",
			publicURL: "https://console.example.com",
			redir:     service.MCPOAuthCallbackRedirect{},
			ok:        false,
			want:      "https://console.example.com/admin?oauth=error",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcpOAuthCallbackLocation(tc.publicURL, tc.redir, tc.ok); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
