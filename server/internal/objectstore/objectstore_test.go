package objectstore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

func TestStoreListKeyPrefixValidationAndWirePrefix(t *testing.T) {
	a, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix, err := a.Key("instances", "ins_01", "packs", "snp_fail-")
	if err != nil {
		t.Fatal(err)
	}

	var gotPrefix string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			gotPrefix = r.URL.Query().Get("prefix")
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` +
				`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
				`<Name>test-bucket</Name>` +
				`<Prefix>` + gotPrefix + `</Prefix>` +
				`<KeyCount>1</KeyCount>` +
				`<IsTruncated>false</IsTruncated>` +
				`<Contents><Key>` + wantPrefix + `00001.pack</Key><Size>12</Size><ETag>"abc"</ETag></Contents>` +
				`</ListBucketResult>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := New(Config{
		Endpoint:        u.Host,
		Bucket:          "test-bucket",
		AccessKey:       "ak",
		SecretKey:       "sk",
		Region:          "us-east-1",
		AddressingStyle: AddressingPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	objs, err := st.ListKeyPrefix(ctx, a, wantPrefix)
	if err != nil {
		t.Fatalf("ListKeyPrefix(%q): %v", wantPrefix, err)
	}
	if gotPrefix != wantPrefix {
		t.Fatalf("wire S3 prefix = %q, want %q (must not append trailing slash)", gotPrefix, wantPrefix)
	}
	if len(objs) != 1 || objs[0].Key != wantPrefix+"00001.pack" {
		t.Fatalf("objs = %+v, want 1 matching pack", objs)
	}

	badPrefixes := []struct {
		name   string
		scope  Scope
		prefix string
		want   error
	}{
		{name: "empty_prefix", scope: a, prefix: "", want: ErrOutOfScope},
		{name: "tenant_root_only", scope: a, prefix: "tenants/" + tenantA + "/", want: ErrOutOfScope},
		{name: "cross_tenant", scope: a, prefix: "tenants/" + tenantB + "/instances/ins_01/packs/snp_1-", want: ErrOutOfScope},
		{name: "platform_scope_from_tenant", scope: a, prefix: "platform/packs/snp_1-", want: ErrOutOfScope},
		{name: "zero_scope", scope: Scope{}, prefix: wantPrefix, want: ErrOutOfScope},
		{name: "trailing_slash", scope: a, prefix: wantPrefix + "/", want: ErrInvalidKey},
		{name: "empty_segment", scope: a, prefix: "tenants/" + tenantA + "/instances//packs/snp_1-", want: ErrInvalidKey},
		{name: "dotdot_traversal", scope: a, prefix: "tenants/" + tenantA + "/instances/../packs/snp_1-", want: ErrInvalidKey},
		{name: "leading_dash_segment", scope: a, prefix: "tenants/" + tenantA + "/instances/ins_01/packs/-snp", want: ErrInvalidKey},
		{name: "leading_dot_segment", scope: a, prefix: "tenants/" + tenantA + "/instances/ins_01/packs/.hidden", want: ErrInvalidKey},
		{name: "invalid_char_wildcard", scope: a, prefix: "tenants/" + tenantA + "/instances/ins_01/packs/snp_*", want: ErrInvalidKey},
	}
	for _, tc := range badPrefixes {
		t.Run(tc.name, func(t *testing.T) {
			gotPrefix = ""
			if _, err := st.ListKeyPrefix(ctx, tc.scope, tc.prefix); !errors.Is(err, tc.want) {
				t.Fatalf("ListKeyPrefix(%q) err = %v, want %v", tc.prefix, err, tc.want)
			}
			if gotPrefix != "" {
				t.Fatalf("rejected prefix %q still issued S3 request %q", tc.prefix, gotPrefix)
			}
		})
	}
	if strings.HasSuffix(wantPrefix, "/") {
		t.Fatalf("test sanity: wantPrefix %q should not end with /", wantPrefix)
	}
}
