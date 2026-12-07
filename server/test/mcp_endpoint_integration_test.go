//go:build integration

package test

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestMCPEndpoint(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)

	version := "test-" + ids.New(ids.RuntimeVersion)[4:16]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": version, "image": fakeDigestImage(), "t3_version": "test", "features": []string{"trusted_issuer", "mcp_assertion"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")

	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "mcp", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	id := instOf(cr)["id"].(string)
	lp.waitState(t, id, "running")
	gw := startGateway(t, lp)
	host := id + "." + envDomain
	platform := func(token string) map[string]string {
		return map[string]string{"X-OpenGent-Authorization": "Bearer " + token, "Authorization": "Bearer t3-mcp-client"}
	}
	connect := func(token string, body any, hdr opt) response {
		return c.do(http.MethodPost, "/instances/"+id+":mcp-connection", body, bearer(token), hdr)
	}

	if _, ok := f.rt.lastConfig().Env["T3CODE_MCP_ENDPOINT"]; ok {
		t.Fatal("the MCP endpoint must be off by default")
	}
	r = connect(w.memberA, nil, h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "mcp_endpoint_disabled" {
		t.Fatalf("details: %v", r.body)
	}
	if resp, body := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(w.memberA)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/mcp with the policy off: %d %v", resp.StatusCode, body)
	}

	policy := func(body map[string]any) response {
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", body, bearer(w.adminA))
	}
	r = policy(map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_mcp_endpoint": true})
	expect(t, r, http.StatusOK, "")
	if sp := r.body["security_policy"].(map[string]any); sp["allow_mcp_endpoint"] != true {
		t.Fatalf("policy: %v", r.body)
	}
	if !slices.Contains(notificationTypes(t, c, w.memberA), "mcp_endpoint.policy_changed") {
		t.Fatal("members must be notified when the MCP endpoint policy changes")
	}
	r = policy(map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true})
	expect(t, r, http.StatusOK, "")
	if sp := r.body["security_policy"].(map[string]any); sp["allow_mcp_endpoint"] != true {
		t.Fatalf("omitting allow_mcp_endpoint must keep it: %v", r.body)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	var env map[string]string
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if env = f.rt.lastConfig().Env; env["T3CODE_MCP_ENDPOINT"] == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restarted instance env: %v", env)
		}
	}
	lp.waitState(t, id, "running")

	expect(t, connect(w.adminA, nil, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, connect(w.memberB, nil, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, connect(w.memberA, map[string]any{"access": "root"}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	tok := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "mcp", "scopes": []string{"read", "write"}, "expires_in_days": 30}, bearer(w.memberA))
	expect(t, tok, http.StatusCreated, "")
	apiToken := tok.str("token")
	expect(t, connect(apiToken, nil, h), http.StatusForbidden, "PERMISSION_DENIED")

	r = connect(w.memberA, map[string]any{"label": "Claude Desktop"}, h)
	expect(t, r, http.StatusOK, "")
	if r.str("mcp_url") != "https://"+host+"/mcp" || r.str("exchange_url") != "https://"+host+"/api/opengent/mcp-client-session" ||
		r.str("access") != "approval-required" || r.str("label") != "Claude Desktop" {
		t.Fatalf("connection: %v", r.body)
	}
	block, _ := pem.Decode([]byte(env["T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"]))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	assertion := r.str("assertion")
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(assertion, claims, func(*jwt.Token) (any, error) { return pub, nil },
		jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithAudience(id), jwt.WithIssuer(env["T3CODE_OPENGENT_TRUSTED_ISSUER"]))
	if err != nil {
		t.Fatalf("verify assertion: %v", err)
	}
	if parsed.Header["typ"] != "opengent-mcp+jwt" || claims["access"] != "approval-required" || claims["label"] != "Claude Desktop" ||
		!strings.HasPrefix(claims["sub"].(string), "opengent:usr_") {
		t.Fatalf("assertion: %v %v", parsed.Header, claims)
	}
	if auditCount(t, "createMcpConnection", id, "success") != 1 || auditParamsContaining(t, assertion[:24]) != 0 {
		t.Fatal("the connection must be audited without the assertion")
	}

	resp, body := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(apiToken))
	if resp.StatusCode != http.StatusOK || body["path"] != "/mcp" || body["platform_auth"] != "" || body["authorization"] != "Bearer t3-mcp-client" {
		t.Fatalf("/mcp with an API token: %d %v", resp.StatusCode, body)
	}
	if resp, body := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(w.memberA)); resp.StatusCode != http.StatusOK {
		t.Fatalf("/mcp with a session: %d %v", resp.StatusCode, body)
	}
	if resp, body := gwRequest(t, gw, http.MethodPost, host, "/api/opengent/mcp-client-session", platform(w.memberA)); resp.StatusCode != http.StatusOK {
		t.Fatalf("exchange with a session: %d %v", resp.StatusCode, body)
	}
	if resp, _ := gwRequest(t, gw, http.MethodPost, host, "/api/opengent/mcp-client-session", platform(apiToken)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("exchange with an API token: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/api/orchestration", platform(apiToken)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("API token outside /mcp: %d", resp.StatusCode)
	}
	ro := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "ro", "scopes": []string{"read"}, "expires_in_days": 30}, bearer(w.memberA))
	expect(t, ro, http.StatusCreated, "")
	if resp, body := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(ro.str("token"))); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only API token: %d %v", resp.StatusCode, body)
	}
	other := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "x", "scopes": []string{"write"}, "expires_in_days": 30}, bearer(w.adminA))
	expect(t, other, http.StatusCreated, "")
	if resp, _ := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(other.str("token"))); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("someone else's API token: %d", resp.StatusCode)
	}
	for _, p := range []string{"/oauth/mcp/authorize", "/oauth/mcp/register", "/.well-known/oauth-protected-resource/mcp", "//mcp/../oauth/mcp/decision"} {
		if resp, _ := gwRequest(t, gw, http.MethodGet, host, p, platform(w.memberA)); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s must be blocked: %d", p, resp.StatusCode)
		}
	}

	expect(t, policy(map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_mcp_endpoint": false}), http.StatusOK, "")
	if resp, _ := gwRequest(t, gw, http.MethodPost, host, "/mcp", platform(apiToken)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/mcp after the policy is turned off: %d", resp.StatusCode)
	}

	expect(t, policy(map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_mcp_endpoint": true}), http.StatusOK, "")
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	cr = c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	legacy := instOf(cr)["id"].(string)
	lp.waitState(t, legacy, "running")
	if _, ok := f.rt.lastConfig().Env["T3CODE_MCP_ENDPOINT"]; ok {
		t.Fatal("runtimes without mcp_assertion must not register /mcp")
	}
	r = c.do(http.MethodPost, "/instances/"+legacy+":mcp-connection", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
}
