package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestMCPConfigValidate(t *testing.T) {
	stdio := func(f func(*MCPStdio)) MCPConfig {
		s := &MCPStdio{
			Command: "npx", Args: []string{"-y", "@acme/mcp"}, Env: []MCPValue{{Name: "ACME_KEY", SecretID: "sec_1"}},
			Install: &MCPInstall{Type: "npm", Package: "@acme/mcp", Version: "1.2.3"},
		}
		if f != nil {
			f(s)
		}
		return MCPConfig{Stdio: s}
	}
	remote := func(f func(*MCPRemote)) MCPConfig {
		r := &MCPRemote{
			URL: "https://mcp.example.com/x", Transport: "streamable_http",
			Headers: []MCPValue{{Name: "Authorization", SecretID: "sec_2", Prefix: "Bearer "}, {Name: "X-Team", Value: "core"}},
		}
		if f != nil {
			f(r)
		}
		return MCPConfig{Remote: r}
	}
	cases := []struct {
		name string
		kind string
		c    MCPConfig
		ok   bool
	}{
		{"stdio ok", "stdio", stdio(nil), true},
		{"remote ok", "remote", remote(nil), true},
		{"kind mismatch", "remote", stdio(nil), false},
		{"both", "stdio", MCPConfig{Stdio: stdio(nil).Stdio, Remote: remote(nil).Remote}, false},
		{"empty command", "stdio", stdio(func(s *MCPStdio) { s.Command = "" }), false},
		{"newline in arg", "stdio", stdio(func(s *MCPStdio) { s.Args = []string{"a\nb"} }), false},
		{"reserved env", "stdio", stdio(func(s *MCPStdio) { s.Env = []MCPValue{{Name: "PATH", Value: "/x"}} }), false},
		{"secret and value", "stdio", stdio(func(s *MCPStdio) { s.Env = []MCPValue{{Name: "A", SecretID: "s", Value: "v"}} }), false},
		{"version range", "stdio", stdio(func(s *MCPStdio) { s.Install.Version = "^1.2.0" }), false},
		{"latest", "stdio", stdio(func(s *MCPStdio) { s.Install.Version = "latest" }), false},
		{"pypi ok", "stdio", stdio(func(s *MCPStdio) { s.Install = &MCPInstall{Type: "pypi", Package: "mcp-server-git", Version: "0.6.2"} }), true},
		{"http url", "remote", remote(func(r *MCPRemote) { r.URL = "http://mcp.example.com" }), false},
		{"metadata url", "remote", remote(func(r *MCPRemote) { r.URL = "https://169.254.169.254/x" }), false},
		{"private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://10.0.0.5/x" }), false},
		{"legacy decimal loopback url", "remote", remote(func(r *MCPRemote) { r.URL = "https://2130706433/x" }), false},
		{"legacy hex private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://0x0a000001/x" }), false},
		{"nat64 private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://[64:ff9b::0a00:0001]/x" }), false},
		{"public legacy decimal url ok", "remote", remote(func(r *MCPRemote) { r.URL = "https://134744072/x" }), true},
		{"bad transport", "remote", remote(func(r *MCPRemote) { r.Transport = "ws" }), false},
		{"prefix without secret", "remote", remote(func(r *MCPRemote) { r.Headers = []MCPValue{{Name: "A", Value: "v", Prefix: "x"}} }), false},
		{"duplicate header", "remote", remote(func(r *MCPRemote) { r.Headers = []MCPValue{{Name: "A", Value: "1"}, {Name: "a", Value: "2"}} }), false},
	}
	for _, c := range cases {
		err := c.c.Validate(c.kind)
		if c.ok != (err == nil) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && !errors.Is(err, ErrInvalidCapability) {
			t.Errorf("%s: error must wrap ErrInvalidCapability", c.name)
		}
	}
	if ids := remote(nil).SecretIDs(); !slices.Equal(ids, []string{"sec_2"}) {
		t.Fatalf("secret ids: %v", ids)
	}
}
