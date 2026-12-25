package domain

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

const (
	regNS   = "opengent"
	tenantA = "tnt_01jabcdefghjkmnpqrstvwxyz0"
	tenantB = "tnt_01jzyxwvtsrqpnmkjhgfedcba0"
)

func TestRegistryTenantRepository(t *testing.T) {
	repo, err := RegistryTenantRepository(regNS, tenantA, "java-21")
	if err != nil || repo != "opengent/t-01jabcdefghjkmnpqrstvwxyz0/java-21" {
		t.Fatalf("repo = %q, %v", repo, err)
	}
	for _, bad := range []struct{ tenant, key string }{
		{"tnt_01JABCDEFGHJKMNPQRSTVWXYZ0", "java"},
		{"prj_01jabcdefghjkmnpqrstvwxyz0", "java"},
		{"tnt_short", "java"},
		{tenantA, "Java"},
		{tenantA, "../x"},
		{tenantA, ""},
	} {
		if _, err := RegistryTenantRepository(regNS, bad.tenant, bad.key); err == nil {
			t.Errorf("%v: expected error", bad)
		}
	}
}

func TestParseRegistryScopes(t *testing.T) {
	got, err := ParseRegistryScopes([]string{
		"repository:opengent/t-x/a:pull,push",
		"repository:opengent/t-x/b:pull repository:opengent/t-x/b:pull,pull",
		"registry:catalog:*",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []RegistryAccess{
		{Type: "repository", Name: "opengent/t-x/a", Actions: []string{"pull", "push"}},
		{Type: "repository", Name: "opengent/t-x/b", Actions: []string{"pull"}},
		{Type: "repository", Name: "opengent/t-x/b", Actions: []string{"pull"}},
		{Type: "registry", Name: "catalog", Actions: []string{"*"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{"repository", "repository:x", ":x:pull", "repository::pull", "repository:x:", "repository:x:PULL", "repository:x:pull;rm"} {
		if _, err := ParseRegistryScopes([]string{bad}); !errors.Is(err, ErrInvalidRegistryScope) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestGrantRegistryPull(t *testing.T) {
	repoA, _ := RegistryTenantRepository(regNS, tenantA, "java-21")
	repoB, _ := RegistryTenantRepository(regNS, tenantB, "java-21")
	cases := []struct {
		name string
		req  string
		want []RegistryAccess
	}{
		{"own pull", "repository:" + repoA + ":pull", []RegistryAccess{{Type: "repository", Name: repoA, Actions: []string{"pull"}}}},
		{"own push is reduced to pull", "repository:" + repoA + ":pull,push", []RegistryAccess{{Type: "repository", Name: repoA, Actions: []string{"pull"}}}},
		{"own push only", "repository:" + repoA + ":push", nil},
		{"own wildcard", "repository:" + repoA + ":*", nil},
		{"own delete", "repository:" + repoA + ":delete", nil},
		{"other tenant", "repository:" + repoB + ":pull", nil},
		{"other tenant prefix trick", "repository:opengent/t-01jabcdefghjkmnpqrstvwxyz0x/a:pull", nil},
		{"tenant dir itself", "repository:opengent/t-01jabcdefghjkmnpqrstvwxyz0:pull", nil},
		{"platform", "repository:opengent/platform/runtime:pull", []RegistryAccess{{Type: "repository", Name: "opengent/platform/runtime", Actions: []string{"pull"}}}},
		{"platform push", "repository:opengent/platform/runtime:push", nil},
		{"outside namespace", "repository:library/alpine:pull", nil},
		{"catalog", "registry:catalog:*", nil},
		{"plugin type", "repository(plugin):" + repoA + ":pull", nil},
		{"traversal", "repository:" + regNS + "/t-01jabcdefghjkmnpqrstvwxyz0/../t-01jzyxwvtsrqpnmkjhgfedcba0/x:pull", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := ParseRegistryScopes([]string{c.req})
			if err != nil {
				t.Fatal(err)
			}
			if got := GrantRegistryPull(regNS, tenantA, req); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
	req, _ := ParseRegistryScopes([]string{"repository:" + repoA + ":pull repository:" + repoB + ":pull repository:" + repoA + ":pull"})
	if got := GrantRegistryPull(regNS, tenantA, req); len(got) != 1 || got[0].Name != repoA {
		t.Fatalf("multi: %+v", got)
	}
	if got := GrantRegistryPull(regNS, "tnt_bad", req); got != nil {
		t.Fatalf("invalid tenant: %+v", got)
	}
}

func TestRegistryPushAndDeleteAccess(t *testing.T) {
	a, err := RegistryPushAccess(regNS, tenantA, "tools")
	if err != nil || a.Name != "opengent/t-01jabcdefghjkmnpqrstvwxyz0/tools" || !reflect.DeepEqual(a.Actions, []string{"pull", "push"}) {
		t.Fatalf("push = %+v, %v", a, err)
	}
	if _, err := RegistryPushAccess(regNS, tenantA, "../x"); err == nil {
		t.Fatal("invalid key accepted")
	}
	d, err := RegistryDeleteAccess(regNS, tenantA, a.Name)
	if err != nil || !reflect.DeepEqual(d.Actions, []string{"delete"}) {
		t.Fatalf("delete = %+v, %v", d, err)
	}
	repoB, _ := RegistryTenantRepository(regNS, tenantB, "tools")
	if _, err := RegistryDeleteAccess(regNS, tenantA, repoB); err == nil {
		t.Fatal("delete across tenants accepted")
	}
}

func TestParsePlatformRegistryImage(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	img, err := ParsePlatformRegistryImage("Registry.Example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@"+digest, "registry.example.com", regNS)
	if err != nil || img.Repository != "opengent/t-01jabcdefghjkmnpqrstvwxyz0/java" || img.Digest != digest {
		t.Fatalf("img = %+v, %v", img, err)
	}
	for _, ref := range []string{
		"docker.io/library/alpine@" + digest,
		"registry.example.com:5000/opengent/x@" + digest,
		"alpine",
	} {
		if _, err := ParsePlatformRegistryImage(ref, "registry.example.com", regNS); !errors.Is(err, ErrNotPlatformRegistryImage) {
			t.Errorf("%q: err = %v", ref, err)
		}
	}
	if _, err := ParsePlatformRegistryImage("x/opengent/a@"+digest, "", regNS); !errors.Is(err, ErrNotPlatformRegistryImage) {
		t.Fatalf("no registry configured: %v", err)
	}
	for _, ref := range []string{
		"registry.example.com/opengent/t-x/java:latest",
		"registry.example.com/opengent/t-x/java@sha256:abc",
		"registry.example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@sha256:" + strings.Repeat("Z", 64),
		"registry.example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@sha256:" + strings.Repeat("A", 64),
		"registry.example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@sha256:" + strings.Repeat("a", 63) + " ",
		"registry.example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@sha256:" + strings.Repeat("a", 63) + "-",
		"registry.example.com/other/java@" + digest,
	} {
		if _, err := ParsePlatformRegistryImage(ref, "registry.example.com", regNS); err == nil || errors.Is(err, ErrNotPlatformRegistryImage) {
			t.Errorf("%q: err = %v", ref, err)
		}
	}
	hexDigest := "sha256:" + strings.Repeat("0123456789abcdef", 4)
	if img, err := ParsePlatformRegistryImage("registry.example.com/opengent/t-01jabcdefghjkmnpqrstvwxyz0/java@"+hexDigest, "registry.example.com", regNS); err != nil || img.Digest != hexDigest {
		t.Fatalf("valid hex digest rejected: img=%+v err=%v", img, err)
	}
}

func TestRegistryPullAccessFor(t *testing.T) {
	repoA, _ := RegistryTenantRepository(regNS, tenantA, "java")
	a, err := RegistryPullAccessFor(regNS, tenantA, RegistryImage{Repository: repoA})
	if err != nil || a.Name != repoA || !reflect.DeepEqual(a.Actions, []string{"pull"}) {
		t.Fatalf("own = %+v, %v", a, err)
	}
	if _, err := RegistryPullAccessFor(regNS, tenantB, RegistryImage{Repository: repoA}); err == nil {
		t.Fatal("cross-tenant pull access issued")
	}
	if _, err := RegistryPullAccessFor(regNS, tenantB, RegistryImage{Repository: "opengent/platform/runtime"}); err != nil {
		t.Fatalf("platform: %v", err)
	}
}

func TestTargetSupportsCustomImage(t *testing.T) {
	for typ, want := range map[string]bool{"docker": true, "ssh": true, "kubernetes": true, "sandbox": false, "": false} {
		if got := TargetSupportsCustomImage(typ); got != want {
			t.Errorf("%q = %v", typ, got)
		}
	}
}

func TestImageStorageExceeded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		used, add int64
		limit     *int64
		want      bool
	}{
		{"exact limit", 0, 1 << 30, i64(1), false},
		{"one byte over", 1, 1 << 30, i64(1), true},
		{"unlimited", math.MaxInt64, math.MaxInt64, nil, false},
		{"zero empty", 0, 0, i64(0), false},
		{"zero exceeded", 0, 1, i64(0), true},
		{"negative limit", 0, 0, i64(-1), true},
		{"negative adjustment", 1 << 30, -1, i64(1), false},
		{"negative add cannot mask over-limit usage", (1 << 30) + 1, -100, i64(1), true},
		{"large negative add cannot mask over-limit usage", 2 << 30, -(2 << 30), i64(1), true},
		{"largest exact GiB", 0, (math.MaxInt64 >> 30) << 30, i64(math.MaxInt64 >> 30), false},
		{"largest exact GiB exceeded", 1, (math.MaxInt64 >> 30) << 30, i64(math.MaxInt64 >> 30), true},
		{"first overflowing GiB", 0, 1, i64(1 << 33), false},
		{"GiB wrapping to zero", 0, 1, i64(1 << 34), false},
		{"maximum GiB", 0, math.MaxInt64, i64(math.MaxInt64), false},
		{"sum overflow", math.MaxInt64, 1, i64(1), true},
		{"saturated limit exceeded", math.MaxInt64, 1, i64(math.MaxInt64), true},
		{"sum underflow", math.MinInt64, -1, i64(0), false},
		{"minimum GiB", 0, 0, i64(math.MinInt64), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := ImageStorageExceeded(c.used, c.add, c.limit); got != c.want {
				t.Errorf("ImageStorageExceeded(%d, %d, %v) = %v, want %v", c.used, c.add, c.limit, got, c.want)
			}
		})
	}
}

func TestImageStorageHeadroom(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		used, limit int64
		want        int64
	}{
		{"empty", 0, 1, 1 << 30},
		{"partly used", 1, 1, 1<<30 - 1},
		{"exact limit", 1 << 30, 1, 0},
		{"over limit", 1<<30 + 1, 1, 0},
		{"zero", 0, 0, 0},
		{"negative limit", 0, -1, 0},
		{"largest exact GiB", 1, math.MaxInt64 >> 30, (math.MaxInt64>>30)<<30 - 1},
		{"first overflowing GiB", 1, 1 << 33, math.MaxInt64 - 1},
		{"GiB wrapping to zero", 1, 1 << 34, math.MaxInt64 - 1},
		{"maximum GiB", 1, math.MaxInt64, math.MaxInt64 - 1},
		{"saturated limit reached", math.MaxInt64, math.MaxInt64, 0},
		{"minimum GiB", 1, math.MinInt64, 0},
		{"negative usage", -1, 1, 1<<30 + 1},
		{"headroom overflow", math.MinInt64, 0, math.MaxInt64},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := ImageStorageHeadroom(c.used, c.limit); got != c.want {
				t.Errorf("ImageStorageHeadroom(%d, %d) = %d, want %d", c.used, c.limit, got, c.want)
			}
		})
	}
}
