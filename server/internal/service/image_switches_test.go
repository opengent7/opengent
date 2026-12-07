package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
)

func TestSuperAdminViewer(t *testing.T) {
	for _, tc := range []struct {
		p    authz.Principal
		want bool
	}{
		{authz.Principal{SuperAdmin: true}, true},
		{authz.Principal{SuperAdmin: true, TenantRole: authz.Member}, true},
		{authz.Principal{SuperAdmin: true, TenantRole: authz.TenantAdmin}, false},
		{authz.Principal{TenantRole: authz.TenantAdmin}, false},
		{authz.Principal{TenantRole: authz.Member}, false},
	} {
		if got := superAdminViewer(tc.p); got != tc.want {
			t.Errorf("%+v: got %v, want %v", tc.p, got, tc.want)
		}
	}
}

func TestNodeSettingsMessage(t *testing.T) {
	s := domain.DefaultImageBuildSettings()
	m1, v1, err := nodeSettingsMessage(s)
	if err != nil {
		t.Fatal(err)
	}
	g := m1.GetImageGc()
	if g.GetMinIdleSeconds() != 3600 || g.GetMaxIdleSeconds() != 7*24*3600 || g.GetMaxCacheBytes() != 20<<30 || g.GetRootfsUnreferencedSeconds() != 24*3600 {
		t.Fatalf("default message: %+v", g)
	}
	if _, again, _ := nodeSettingsMessage(s); again != v1 || v1 == "" || m1.GetVersion() != v1 {
		t.Fatalf("version must be a stable content digest: %q %q", v1, again)
	}
	s.NodeImageGC.MaxCacheGiB = 50
	if _, v2, _ := nodeSettingsMessage(s); v2 == v1 {
		t.Fatal("version must change with the content")
	}
	s = domain.DefaultImageBuildSettings()
	s.AuditRegistryTokens, s.LogMiB = true, 99
	if _, v3, _ := nodeSettingsMessage(s); v3 != v1 {
		t.Fatal("unrelated settings must not change the node settings version")
	}
}
