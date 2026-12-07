package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSameRemoteOrigin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://mcp.example.com/mcp", "https://mcp.example.com/v2/mcp", true},
		{"https://MCP.EXAMPLE.COM:443/a", "https://mcp.example.com/b", true},
		{"https://mcp.example.com/mcp", "https://evil.example.com/mcp", false},
		{"https://mcp.example.com:8443/mcp", "https://mcp.example.com/mcp", false},
		{"https://mcp.example.com/mcp", "http://mcp.example.com/mcp", false},
		{"not-a-url", "https://mcp.example.com/mcp", false},
	}
	for _, tc := range cases {
		if got := sameRemoteOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRemoteOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSecretVisibleWithGateway(t *testing.T) {
	t.Parallel()
	tenantSec := sqlc.Secret{ID: "sec_t", Scope: domain.SecretScopeTenant, Type: domain.SecretTypeEnv, Purpose: domain.SecretPurposeGeneral}
	projSec := sqlc.Secret{ID: "sec_p", Scope: domain.SecretScopeProject, ProjectID: "prj_1", Type: domain.SecretTypeEnv, Purpose: domain.SecretPurposeGeneral}
	gwSet := map[string]bool{"sec_t": true, "sec_p": true}

	tenantAdmin := secretAccess{tenantAdmin: true, roles: map[string]string{}}
	projAdmin := secretAccess{roles: map[string]string{"prj_1": authz.ProjectAdmin}}
	member := secretAccess{roles: map[string]string{"prj_1": authz.ProjectMember}}

	if !tenantAdmin.visibleWithGateway(tenantSec, gwSet) || !tenantAdmin.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("tenant admin must see gateway MCP secrets")
	}
	if projAdmin.visibleWithGateway(tenantSec, gwSet) {
		t.Fatalf("project admin must not see tenant-scoped gateway MCP secret")
	}
	if !projAdmin.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("project admin must see own project gateway MCP secret")
	}
	if member.visibleWithGateway(tenantSec, gwSet) || member.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("regular project member must not see gateway MCP secrets")
	}
	if !member.visibleWithGateway(tenantSec, nil) || !member.visibleWithGateway(projSec, nil) {
		t.Fatalf("regular project member should still see normal secrets")
	}
}
