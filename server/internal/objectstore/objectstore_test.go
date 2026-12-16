package objectstore

import (
	"errors"
	"testing"
)

const (
	tenantA = "tnt_01m53qq6ecc85a2rp0000000aa"
	tenantB = "tnt_01m53qq6ecc85a2rp0000000bb"
)

func TestScopeKeys(t *testing.T) {
	a, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	key, err := a.Key("instances", "ins_01m53qq6ecc85a2rp0000000cc", "snapshots", "snp_1.tar.zst.enc")
	if err != nil || key != "tenants/"+tenantA+"/instances/ins_01m53qq6ecc85a2rp0000000cc/snapshots/snp_1.tar.zst.enc" {
		t.Fatalf("key = %q, %v", key, err)
	}
	if err := a.check(key); err != nil {
		t.Fatalf("own key rejected: %v", err)
	}
	b, _ := TenantScope(tenantB)
	if err := b.check(key); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("cross-tenant key: err = %v, want ErrOutOfScope", err)
	}
	if err := PlatformScope().check(key); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("platform scope reading a tenant key: err = %v", err)
	}
	p, err := PlatformScope().Key("desktop", "stable", "OpenGent-1.0.0.dmg")
	if err != nil || a.check(p) == nil {
		t.Fatalf("platform key %q: err %v, or tenant scope can read it", p, err)
	}
}

func TestKeysCannotEscapeTheirScope(t *testing.T) {
	a, _ := TenantScope(tenantA)
	for _, seg := range [][]string{{".."}, {"a", ".."}, {""}, {"a/b"}, {".hidden"}, {"-x"}, {}} {
		if k, err := a.Key(seg...); err == nil {
			t.Fatalf("segments %q produced key %q", seg, k)
		}
	}
	for _, key := range []string{
		"tenants/" + tenantA + "/", "tenants/" + tenantA + "/../" + tenantB + "/x",
		"tenants/" + tenantA + "//x", "tenants/" + tenantA + "x/y", "tenants/" + tenantB + "/x",
	} {
		if err := a.check(key); err == nil {
			t.Fatalf("key %q accepted in tenant A's scope", key)
		}
	}
	if _, err := TenantScope("tnt_SHORT"); err == nil {
		t.Fatal("invalid tenant id accepted")
	}
	if _, err := (Scope{}).Key("x"); err == nil {
		t.Fatal("zero scope must not build keys")
	}
}

func TestScopeListPrefix(t *testing.T) {
	a, _ := TenantScope(tenantA)
	wantRoot := "tenants/" + tenantA + "/"
	for _, in := range []string{"", wantRoot, "tenants/" + tenantA} {
		got, err := a.listPrefix(in)
		if err != nil || got != wantRoot {
			t.Fatalf("listPrefix(%q) = %q, %v; want %q", in, got, err, wantRoot)
		}
	}
	sub, _ := a.Key("instances", "ins_01")
	if got, err := a.listPrefix(sub); err != nil || got != sub+"/" {
		t.Fatalf("listPrefix(%q) = %q, %v; want %q", sub, got, err, sub+"/")
	}
	for _, bad := range []string{
		"tenants/" + tenantB, "tenants/" + tenantB + "/", "tenants/" + tenantB + "/x",
		"tenants/" + tenantA + "/../" + tenantB, "platform/",
	} {
		if got, err := a.listPrefix(bad); err == nil {
			t.Fatalf("listPrefix(%q) unexpectedly succeeded with %q", bad, got)
		}
	}
	if _, err := (Scope{}).listPrefix(""); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("zero scope listPrefix(\"\") = %v, want ErrOutOfScope", err)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	if _, err := New(Config{Endpoint: "minio:9000"}); err == nil {
		t.Fatal("missing bucket accepted")
	}
	if _, err := New(Config{Endpoint: "minio:9000", Bucket: "b", AddressingStyle: "weird"}); err == nil {
		t.Fatal("unknown addressing style accepted")
	}
	if _, err := New(Config{Endpoint: "minio:9000", Bucket: "b", AddressingStyle: AddressingPath}); err != nil {
		t.Fatal(err)
	}
}
