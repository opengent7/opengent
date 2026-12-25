package service

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestCapabilityUpdateRevocationAgents(t *testing.T) {
	for _, tc := range []struct {
		name      string
		old, next []string
		revoke    bool
	}{
		{"unrestricted", nil, []string{}, false},
		{"restrict", nil, []string{"codex"}, true},
		{"remove", []string{"codex", "pi"}, []string{"pi"}, true},
		{"replace", []string{"codex"}, []string{"pi"}, true},
		{"add", []string{"codex"}, []string{"pi", "codex"}, false},
		{"expand to all", []string{"codex"}, nil, false},
		{"reorder", []string{"codex", "pi"}, []string{"pi", "codex"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.revoke, mcpAgentsNarrowed(tc.old, tc.next))
		})
	}
}

func TestCapabilityUpdateRevocationNativeCleanup(t *testing.T) {
	remote := func() domain.MCPConfig {
		return domain.MCPConfig{Remote: &domain.MCPRemote{
			URL: "https://example.com/mcp", Transport: "streamable_http",
			Headers: []domain.MCPValue{{Name: "Authorization", SecretID: "one"}, {Name: "X-Region", Value: "east"}},
		}}
	}
	for _, tc := range []struct {
		name     string
		change   func(old, next *domain.MCPConfig)
		canDrain bool
	}{
		{"direct to gateway", func(_, next *domain.MCPConfig) { next.Remote.DeliveryMode = domain.MCPDeliveryGateway }, true},
		{"gateway to direct", func(old, _ *domain.MCPConfig) { old.Remote.DeliveryMode = domain.MCPDeliveryGateway }, true},
		{"remove credential", func(_, next *domain.MCPConfig) { next.Remote.Headers = next.Remote.Headers[1:] }, true},
		{"remove literal", func(_, next *domain.MCPConfig) { next.Remote.Headers = next.Remote.Headers[:1] }, false},
		{"replace binding", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.Remote.Headers[0].SecretID = "two"
		}, false},
		{"change address", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.Remote.URL += "/new"
		}, false},
		{"change transport", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.Remote.Transport = "sse"
		}, false},
		{"restrict tools", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.DisabledTools = []string{"publish"}
		}, false},
		{"oauth", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.Remote.OAuth = &domain.MCPRemoteOAuth{ClientID: "client"}
		}, false},
		{"builtin", func(_, next *domain.MCPConfig) {
			next.Remote.DeliveryMode = domain.MCPDeliveryGateway
			next.Remote.BuiltinWebSearch = &domain.MCPBuiltinWebSearch{Provider: domain.WebSearchProviderBrave}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := remote(), remote()
			tc.change(&old, &next)
			assert.Equal(t, tc.canDrain, nativeCredentialCleanup(old, next))
		})
	}
}

func TestCapabilityUpdateRevocationConfig(t *testing.T) {
	stdio := func() domain.MCPConfig {
		return domain.MCPConfig{
			Stdio: &domain.MCPStdio{
				Command: "example", Args: []string{"one", "two"},
				Env:     []domain.MCPValue{{Name: "FIRST", SecretID: "first"}, {Name: "SECOND", Value: "base"}},
				Install: &domain.MCPInstall{Type: "npm", Package: "example", Version: "1.0.0"},
			},
			DisabledTools: []string{"edit", "write"},
		}
	}
	remote := func() domain.MCPConfig {
		return domain.MCPConfig{Remote: &domain.MCPRemote{
			URL: "https://example.com/mcp", Transport: "streamable_http",
			Headers: []domain.MCPValue{{Name: "X-Example", SecretID: "one", Prefix: "prefix "}},
		}}
	}
	oauth := func() domain.MCPConfig {
		cfg := remote()
		cfg.Remote.DeliveryMode = domain.MCPDeliveryGateway
		cfg.Remote.OAuth = &domain.MCPRemoteOAuth{ClientID: "example", ClientSecretID: "ref", Scopes: []string{"read", "write"}}
		return cfg
	}
	builtin := func() domain.MCPConfig {
		cfg := remote()
		cfg.Remote.DeliveryMode = domain.MCPDeliveryGateway
		cfg.Remote.BuiltinWebSearch = &domain.MCPBuiltinWebSearch{Provider: domain.WebSearchProviderTavily, SecretID: "ref"}
		return cfg
	}
	for _, tc := range []struct {
		name   string
		base   func() domain.MCPConfig
		change func(*domain.MCPConfig)
		revoke bool
	}{
		{"command", stdio, func(c *domain.MCPConfig) { c.Stdio.Command = "other" }, true},
		{"ordered args", stdio, func(c *domain.MCPConfig) { c.Stdio.Args = []string{"two", "one"} }, true},
		{"install removed", stdio, func(c *domain.MCPConfig) { c.Stdio.Install = nil }, true},
		{"install changed", stdio, func(c *domain.MCPConfig) { c.Stdio.Install.Version = "2.0.0" }, true},
		{"env ref", stdio, func(c *domain.MCPConfig) { c.Stdio.Env[0].SecretID = "other" }, true},
		{"env literal", stdio, func(c *domain.MCPConfig) { c.Stdio.Env[1].Value = "other" }, true},
		{"env removed", stdio, func(c *domain.MCPConfig) { c.Stdio.Env = c.Stdio.Env[1:] }, true},
		{"env added", stdio, func(c *domain.MCPConfig) {
			c.Stdio.Env = append(c.Stdio.Env, domain.MCPValue{Name: "EXTRA", SecretID: "third"})
		}, false},
		{"deny reordered", stdio, func(c *domain.MCPConfig) { c.DisabledTools = []string{"write", "edit"} }, false},
		{"deny replaced", stdio, func(c *domain.MCPConfig) { c.DisabledTools = []string{"exec", "edit"} }, true},
		{"deny removed", stdio, func(c *domain.MCPConfig) { c.DisabledTools = nil }, false},
		{"url", remote, func(c *domain.MCPConfig) { c.Remote.URL += "/new" }, true},
		{"transport", remote, func(c *domain.MCPConfig) { c.Remote.Transport = "sse" }, true},
		{"default direct", remote, func(c *domain.MCPConfig) { c.Remote.DeliveryMode = domain.MCPDeliveryDirect }, false},
		{"gateway", remote, func(c *domain.MCPConfig) { c.Remote.DeliveryMode = domain.MCPDeliveryGateway }, true},
		{"header case", remote, func(c *domain.MCPConfig) { c.Remote.Headers[0].Name = "x-example" }, false},
		{"header prefix", remote, func(c *domain.MCPConfig) { c.Remote.Headers[0].Prefix = "" }, true},
		{"header ref", remote, func(c *domain.MCPConfig) { c.Remote.Headers[0].SecretID = "other" }, true},
		{"header added", remote, func(c *domain.MCPConfig) {
			c.Remote.Headers = append(c.Remote.Headers, domain.MCPValue{Name: "X-New", Value: "new"})
		}, false},
		{"oauth removed", oauth, func(c *domain.MCPConfig) { c.Remote.OAuth = nil }, true},
		{"oauth ref", oauth, func(c *domain.MCPConfig) { c.Remote.OAuth.ClientSecretID = "other" }, true},
		{"oauth default scope", oauth, func(c *domain.MCPConfig) { c.Remote.OAuth.TokenScope = domain.MCPOAuthTokenScopeShared }, false},
		{"oauth scopes expanded", oauth, func(c *domain.MCPConfig) { c.Remote.OAuth.Scopes = []string{"write", "read", "more"} }, false},
		{"oauth scopes reduced", oauth, func(c *domain.MCPConfig) { c.Remote.OAuth.Scopes = []string{"read"} }, true},
		{"builtin default", builtin, func(c *domain.MCPConfig) { c.Remote.BuiltinWebSearch.MaxResults = 5 }, false},
		{"builtin ref", builtin, func(c *domain.MCPConfig) { c.Remote.BuiltinWebSearch.SecretID = "other" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := tc.base(), tc.base()
			assert.False(t, mcpConfigRevokes(old, next))
			tc.change(&next)
			assert.Equal(t, tc.revoke, mcpConfigRevokes(old, next))
		})
	}
}
