//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func totalAuditCount(t *testing.T, action, result string) int {
	t.Helper()
	var n int
	if err := db.DB().QueryRowContext(context.Background(),
		`SELECT count(*) FROM audit_logs WHERE action = $1 AND result = $2`, action, result,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func requireRateLimited(t *testing.T, r response, label string) {
	t.Helper()
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if r.header.Get("Retry-After") == "" {
		t.Fatalf("%s: 429 RATE_LIMITED response must carry Retry-After header", label)
	}
}

func TestPublicAuthRateLimitsAndAnonymousAuditProtection(t *testing.T) {
	setupClient := newClient(t, nil)
	w := setupWorld(t, setupClient)
	env := newRegistryEnv(t, "registry.test", "")
	c := newClient(t, func(cfg *config.Server) {
		cfg.Auth.LoginRateLimit = 3
		cfg.Registry = env.cfg
		cfg.Registry.TokenRateLimit = 10
		cfg.Registry.TokenAuthFailureLimit = 3
		cfg.Signup.Mode = config.SignupDisabled
	})

	t.Run("registry/token per-IP auth failure limit", func(t *testing.T) {
		badUser := ids.New(ids.Tenant) + "." + ids.New(ids.RegistryRobotCredential)
		path := tokenPath("opengent-registry", "repository:opengent/platform/test:pull")
		ip := fromIP("198.51.100.101")
		for range 3 {
			expect(t, c.do(http.MethodGet, path, nil, basicAuth(badUser, "wrongsecret"), ip), http.StatusUnauthorized, "UNAUTHENTICATED")
		}
		requireRateLimited(t, c.do(http.MethodGet, path, nil, basicAuth(badUser, "wrongsecret"), ip), "registry/token per-IP failure")
	})

	t.Run("registry/token per-credential failure limit across IPs", func(t *testing.T) {
		badUser := ids.New(ids.Tenant) + "." + ids.New(ids.RegistryRobotCredential)
		path := tokenPath("opengent-registry", "repository:opengent/platform/test:pull")
		for _, ip := range []string{"198.51.100.111", "198.51.100.112", "198.51.100.113"} {
			expect(t, c.do(http.MethodGet, path, nil, basicAuth(badUser, "wrongsecret"), fromIP(ip)), http.StatusUnauthorized, "UNAUTHENTICATED")
		}
		requireRateLimited(t, c.do(http.MethodGet, path, nil, basicAuth(badUser, "wrongsecret"), fromIP("198.51.100.114")), "registry/token per-credential failure")
	})

	t.Run("registry/token per-IP total request limit even when disabled", func(t *testing.T) {
		disabled := newClient(t, func(cfg *config.Server) {
			cfg.Registry.Enabled = false
			cfg.Registry.TokenRateLimit = 2
			cfg.Registry.TokenAuthFailureLimit = 20
		})
		ip := fromIP("198.51.100.115")
		for range 2 {
			expect(t, disabled.do(http.MethodGet, "/registry/token", nil, ip), http.StatusServiceUnavailable, "UNAVAILABLE")
		}
		requireRateLimited(t, disabled.do(http.MethodGet, "/registry/token", nil, ip), "registry/token per-IP total")
	})

	t.Run("invitations:preview per-IP and per-token limits", func(t *testing.T) {
		ip := fromIP("198.51.100.121")
		for i := range 3 {
			tok := "ogi_" + strings.Repeat(string(rune('A'+i)), 43)
			expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": tok}, ip), http.StatusGone, "INVITATION_INVALID")
		}
		requireRateLimited(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": "ogi_" + strings.Repeat("Z", 43)}, ip), "invitations:preview per-IP")

		sharedTok := "ogi_" + strings.Repeat("S", 43)
		for _, srcIP := range []string{"198.51.100.122", "198.51.100.123", "198.51.100.124"} {
			expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": sharedTok}, fromIP(srcIP)), http.StatusGone, "INVITATION_INVALID")
		}
		requireRateLimited(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": sharedTok}, fromIP("198.51.100.125")), "invitations:preview per-token")
	})

	t.Run("oidcCallback rate limited and pre-state anonymous failures write zero audit rows", func(t *testing.T) {
		before := totalAuditCount(t, "oidcLogin", "failure")
		ip := fromIP("198.51.100.131")
		probes := []string{
			"/auth/oidc/nonexistent-tenant/callback?state=probe&code=probe",
			"/auth/oidc/" + w.slugA + "/callback?state=forged&code=probe",
			"/auth/oidc/" + w.slugA + "/callback?error=access_denied",
		}
		for _, p := range probes {
			r := c.do(http.MethodGet, p, nil, ip)
			if r.status != http.StatusFound {
				t.Fatalf("expected 302 redirect for %s, got %d (%s)", p, r.status, r.raw())
			}
		}
		requireRateLimited(t, c.do(http.MethodGet, probes[0], nil, ip), "oidcCallback per-IP")
		if after := totalAuditCount(t, "oidcLogin", "failure"); after != before {
			t.Fatalf("pre-state anonymous OIDC callback failures must not write audit_logs: before=%d after=%d", before, after)
		}
	})

	t.Run("signup:verify rate limited even when signup is disabled", func(t *testing.T) {
		ip := fromIP("198.51.100.141")
		body := map[string]any{"token": "ogs_" + strings.Repeat("A", 43)}
		for range 3 {
			expect(t, c.do(http.MethodPost, "/auth/signup:verify", body, ip), http.StatusForbidden, "PERMISSION_DENIED")
		}
		requireRateLimited(t, c.do(http.MethodPost, "/auth/signup:verify", body, ip), "signup:verify per-IP")
	})

	t.Run("mcp-oauth/callback rate limited per IP", func(t *testing.T) {
		ip := fromIP("198.51.100.151")
		for range 3 {
			r := c.do(http.MethodGet, "/mcp-oauth/callback?state=forged&code=x", nil, ip)
			if r.status != http.StatusFound {
				t.Fatalf("expected 302 redirect on invalid mcp-oauth callback, got %d (%s)", r.status, r.raw())
			}
		}
		requireRateLimited(t, c.do(http.MethodGet, "/mcp-oauth/callback?state=forged&code=x", nil, ip), "mcp-oauth/callback per-IP")
	})

	t.Run("logout and empty refresh rate limited per IP", func(t *testing.T) {
		ipLogout := fromIP("198.51.100.161")
		for range 3 {
			r := c.do(http.MethodPost, "/auth/logout", nil, ipLogout)
			if r.status != http.StatusNoContent {
				t.Fatalf("expected 204 on logout, got %d (%s)", r.status, r.raw())
			}
		}
		requireRateLimited(t, c.do(http.MethodPost, "/auth/logout", nil, ipLogout), "logout per-IP")

		ipRefresh := fromIP("198.51.100.162")
		for range 3 {
			expect(t, c.do(http.MethodPost, "/auth/refresh", nil, ipRefresh), http.StatusUnauthorized, "UNAUTHENTICATED")
		}
		requireRateLimited(t, c.do(http.MethodPost, "/auth/refresh", nil, ipRefresh), "empty refresh per-IP")
	})

	t.Run("oidc verification and completion endpoints enforce rate limit with Retry-After and no anonymous audit injection", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			path string
			body map[string]any
			ip   string
		}{
			{"oidc:verification-info malformed", "/auth/oidc:verification-info", map[string]any{"token": "malformed"}, "198.51.100.171"},
			{"oidc:verify malformed", "/auth/oidc:verify", map[string]any{"token": "malformed"}, "198.51.100.172"},
			{"oidc:complete forged tenant slug", "/auth/oidc:complete", map[string]any{"code": w.slugA + ".boguscode"}, "198.51.100.173"},
		} {
			before := totalAuditCount(t, "oidcLogin", "failure")
			for range 3 {
				expect(t, c.do(http.MethodPost, tc.path, tc.body, fromIP(tc.ip)), http.StatusUnauthorized, "UNAUTHENTICATED")
			}
			requireRateLimited(t, c.do(http.MethodPost, tc.path, tc.body, fromIP(tc.ip)), tc.name)
			if tc.path == "/auth/oidc:complete" {
				if after := totalAuditCount(t, "oidcLogin", "failure"); after != before {
					t.Fatalf("forged oidc:complete code must not write tenant audit_logs: before=%d after=%d", before, after)
				}
			}
		}
	})
}
