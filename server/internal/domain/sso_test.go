package domain

import (
	"errors"
	"testing"
)

func TestValidateIssuer(t *testing.T) {
	for issuer, ok := range map[string]bool{
		"https://idp.example.com":      true,
		"https://idp.example.com/dex":  true,
		"http://127.0.0.1:5556/dex":    true,
		"http://localhost:5556":        true,
		"http://idp.example.com":       false,
		"ftp://idp.example.com":        false,
		"https://idp.example.com/?x=1": false,
		"idp.example.com":              false,
		"":                             false,
	} {
		if got := ValidateIssuer(issuer) == nil; got != ok {
			t.Errorf("%q: valid=%v", issuer, got)
		}
	}
}

func TestMapRole(t *testing.T) {
	ms := []RoleMapping{{Group: "admins", Role: "tenant_admin"}, {Group: "devs", Role: "member"}}
	cases := []struct {
		groups []string
		def    string
		want   string
		err    error
	}{
		{[]string{"devs", "admins"}, "", "tenant_admin", nil}, // 按映射表顺序，而不是组的顺序
		{[]string{"devs"}, "", "member", nil},
		{[]string{"sales"}, "auditor", "auditor", nil},
		{nil, "", "", ErrNoRoleMatched},
	}
	for _, tc := range cases {
		got, err := MapRole(tc.groups, ms, tc.def)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%v/%q: got %q %v", tc.groups, tc.def, got, err)
		}
	}
	if ValidateRoleMappings([]RoleMapping{{Group: "", Role: "member"}}) == nil || ValidateRoleMappings([]RoleMapping{{Group: "x", Role: "owner"}}) == nil {
		t.Error("invalid mappings must be rejected")
	}
}

func TestGroupsFromClaim(t *testing.T) {
	if g := GroupsFromClaim([]any{"a", 1, "b"}); len(g) != 2 || g[1] != "b" {
		t.Errorf("array: %v", g)
	}
	if g := GroupsFromClaim("solo"); len(g) != 1 {
		t.Errorf("string: %v", g)
	}
	if GroupsFromClaim(nil) != nil {
		t.Error("nil claim")
	}
}

func TestSafeReturnTo(t *testing.T) {
	for in, want := range map[string]string{
		"/projects?x=1":          "/projects?x=1",
		"":                       "/",
		"https://evil.example":   "/",
		"//evil.example/path":    "/",
		"/\\evil.example":        "/",
		"/safe\\still-unsafe":    "/",
		"/\t/evil.example":       "/",
		"/ok\x00still-control":   "/",
		"/ok\x1fstill-control":   "/",
		"/ok\x7fstill-control":   "/",
		"/ok\r\nSet-Cookie: x=y": "/",
		"relative":               "/",
	} {
		if got := SafeReturnTo(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
