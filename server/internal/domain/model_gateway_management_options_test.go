package domain

import (
	"errors"
	"testing"
)

func TestConnectionManagementOptions(t *testing.T) {
	def := DefaultConnectionManagementOptions()
	if def.ReconcileQuotaPerUnit || def.ReconcileScope != ReconcileScopeBackendUser || !def.RotationDeleteOriginalKey {
		t.Fatalf("defaults %+v", def)
	}
	with := func(f func(*ConnectionManagementOptions)) ConnectionManagementOptions {
		o := def
		f(&o)
		return o
	}
	quota := with(func(o *ConnectionManagementOptions) { o.ReconcileQuotaPerUnit = true })
	token := with(func(o *ConnectionManagementOptions) { o.ReconcileScope = ReconcileScopeCurrentToken })
	keep := with(func(o *ConnectionManagementOptions) { o.RotationDeleteOriginalKey = false })
	bad := with(func(o *ConnectionManagementOptions) { o.ReconcileScope = "everything" })
	cases := []struct {
		name, kind, plugin string
		opts               ConnectionManagementOptions
		field              string
	}{
		{"defaults on native", GatewayKindNative, GatewayPluginOpenGent, def, ""},
		{"defaults on sub2api", GatewayKindExternal, GatewayPluginSub2API, def, ""},
		{"quota per unit on new api", GatewayKindExternal, GatewayPluginNewAPI, quota, ""},
		{"current token on new api", GatewayKindExternal, GatewayPluginNewAPI, token, ""},
		{"quota per unit on sub2api", GatewayKindExternal, GatewayPluginSub2API, quota, "reconcile_quota_per_unit"},
		{"current token on cliproxyapi", GatewayKindExternal, GatewayPluginCLIProxyAPI, token, "reconcile_scope"},
		{"keep original on cliproxyapi", GatewayKindExternal, GatewayPluginCLIProxyAPI, keep, ""},
		{"keep original on new api", GatewayKindExternal, GatewayPluginNewAPI, keep, ""},
		{"keep original on native", GatewayKindNative, GatewayPluginOpenGent, keep, "rotation_delete_original_key"},
		{"unknown scope", GatewayKindExternal, GatewayPluginNewAPI, bad, "reconcile_scope"},
	}
	for _, c := range cases {
		err := ValidateConnectionManagementOptions(c.kind, c.plugin, c.opts)
		var fe *GatewayFieldError
		switch {
		case c.field == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.field != "" && (!errors.As(err, &fe) || fe.Field != c.field):
			t.Errorf("%s: %v, want field %s", c.name, err, c.field)
		}
	}
}

func TestQuotaToUSD(t *testing.T) {
	for _, c := range []struct{ quota, qpu, want string }{
		{"500000", "500000", "1"},
		{"5000", "500000", "0.01"},
		{"1", "500000", "0.000002"},
		{"0", "500000", "0"},
		{"750", "1000.5", "0.749625187406"},
		{"", "500000", ""},
		{"abc", "500000", ""},
		{"100", "", ""},
		{"100", "0", ""},
		{"100", "-1", ""},
		{"100", "x", ""},
	} {
		if got := QuotaToUSD(c.quota, c.qpu); got != c.want {
			t.Errorf("QuotaToUSD(%q, %q) = %q, want %q", c.quota, c.qpu, got, c.want)
		}
	}
	if !costMatches("0.0100", QuotaToUSD("5050", "500000")) || costMatches("0.0100", QuotaToUSD("5200", "500000")) {
		t.Fatal("1 % rule on converted costs")
	}
}

func TestCleanupCandidate(t *testing.T) {
	for _, s := range []string{ManagedRefCreating, ManagedRefActive, ManagedRefRevoking, ManagedRefCleanupPending, ManagedRefDetached} {
		if !CleanupCandidate(ManagedRefIssued, s) {
			t.Errorf("issued %s should be cleaned up", s)
		}
	}
	for _, s := range []string{ManagedRefRevoked, ManagedRefFailed} {
		if CleanupCandidate(ManagedRefIssued, s) {
			t.Errorf("issued %s is gone already", s)
		}
	}
	for _, s := range []string{ManagedRefCreating, ManagedRefActive, ManagedRefRevoking, ManagedRefRevoked, ManagedRefFailed, ManagedRefCleanupPending, ManagedRefDetached} {
		if CleanupCandidate(ManagedRefAdopted, s) {
			t.Errorf("the admin's original key (%s) must never be deleted", s)
		}
	}
}
