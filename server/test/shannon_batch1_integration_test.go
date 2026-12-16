//go:build integration

package test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestGatewayTicketPurposeAndPortBinding(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "bind-dev", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	gw := startGateway(t, lp)

	instanceHost := inst + "." + envDomain
	preview5173Host := "5173-" + inst + "." + previewDomain
	preview3000Host := "3000-" + inst + "." + previewDomain

	// 1. Preview ticket for port 5173 must NOT work on instance /_og/session or port 3000 preview,
	//    and rejected mismatched probes must not burn the ticket before its legitimate use on 5173.
	pv := c.do(http.MethodPost, "/instances/"+inst+"/previews", map[string]any{"port": 5173}, bearer(w.memberA), h)
	expect(t, pv, http.StatusCreated, "")
	pvURL, err := url.Parse(pv.str("url"))
	if err != nil {
		t.Fatal(err)
	}
	pvTicket := pvURL.Query().Get("og_ticket")
	if pvTicket == "" {
		t.Fatalf("missing preview ticket in %v", pv.body)
	}

	if resp, _ := gwRequest(t, gw, http.MethodGet, instanceHost, "/_og/session?og_ticket="+url.QueryEscape(pvTicket), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("preview ticket accepted on instance /_og/session: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, preview3000Host, "/_og/preview-session?og_ticket="+url.QueryEscape(pvTicket), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("port-5173 preview ticket accepted on port 3000: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, preview5173Host, pvURL.RequestURI(), nil); resp.StatusCode != http.StatusFound {
		t.Fatalf("preview ticket must still succeed on matching port 5173: %d", resp.StatusCode)
	}

	// 2. Instance gateway ticket must NOT work on preview /_og/preview-session, and still work on instance /_og/session.
	tkResp := c.do(http.MethodPost, "/instances/"+inst+"/gateway-tickets", nil, bearer(w.memberA), h)
	expect(t, tkResp, http.StatusCreated, "")
	instTicket := tkResp.str("ticket")
	if resp, _ := gwRequest(t, gw, http.MethodGet, preview5173Host, "/_og/preview-session?og_ticket="+url.QueryEscape(instTicket), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("instance ticket accepted on preview session: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, instanceHost, "/_og/session?og_ticket="+url.QueryEscape(instTicket)+"&return_to=%2F", nil); resp.StatusCode != http.StatusFound {
		t.Fatalf("instance ticket must still succeed on instance /_og/session: %d", resp.StatusCode)
	}
}

func TestRefreshRevokedReplayRateLimitAndAbsoluteExpiry(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Auth.LoginRateLimit = 3
		cfg.Auth.LoginRateWindow = time.Minute
	})
	email := "refhard-" + uniqueSlug("u") + "@example.com"
	uid := createUser(t, email, "refresh-hard-password-1")

	login := c.loginBody(email, "refresh-hard-password-1")
	expect(t, login, http.StatusOK, "")
	firstRefresh := login.str("refresh_token")

	// Backdate initial session expires_at by 1 hour so a sliding refresh would visibly extend it.
	if _, err := db.DB().ExecContext(context.Background(),
		`UPDATE auth_sessions SET expires_at = expires_at - interval '1 hour' WHERE user_id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	var origExp time.Time
	if err := db.DB().QueryRowContext(context.Background(),
		`SELECT expires_at FROM auth_sessions WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, uid).Scan(&origExp); err != nil {
		t.Fatal(err)
	}

	rotated := c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": firstRefresh})
	expect(t, rotated, http.StatusOK, "")
	secondRefresh := rotated.str("refresh_token")

	var rotatedExp time.Time
	if err := db.DB().QueryRowContext(context.Background(),
		`SELECT expires_at FROM auth_sessions WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, uid).Scan(&rotatedExp); err != nil {
		t.Fatal(err)
	}
	if rotatedExp.After(origExp.Add(time.Second)) {
		t.Fatalf("refresh must not extend absolute family deadline: orig=%v rotated=%v", origExp, rotatedExp)
	}

	// Logout revokes the family; replaying the revoked refresh token repeatedly must hit 429
	// and bound audit_logs rows instead of allowing unbounded audit table amplification.
	expect(t, c.do(http.MethodPost, "/auth/logout", nil, cookie(secondRefresh)), http.StatusNoContent, "")
	replayIP := fromIP("198.51.100.88")
	for range 3 {
		expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": secondRefresh}, replayIP),
			http.StatusUnauthorized, "UNAUTHENTICATED")
	}
	throttled := c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": secondRefresh}, replayIP)
	expect(t, throttled, http.StatusTooManyRequests, "RATE_LIMITED")
	if throttled.header.Get("Retry-After") == "" {
		t.Fatal("rate-limited revoked refresh replay must include Retry-After")
	}

	if failureAudits := auditCountByActor(t, "refreshToken", uid, "failure"); failureAudits > 3 {
		t.Fatalf("revoked refresh replay audit rows = %d, want <= 3", failureAudits)
	}
}

func TestMCPStdioEnvPlaintextRejectionAndViewerRedaction(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// Plaintext credential in stdio.env must be rejected at create time.
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "bad-stdio-" + uniqueSlug("m"), "kind": "stdio",
		"stdio": map[string]any{
			"command": "npx",
			"args":    []string{"-y", "@modelcontextprotocol/server-github"},
			"env": []map[string]any{
				{"name": "GITHUB_TOKEN", "value": "ghp_plaintextsecret123456"},
			},
		},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Create a tenant secret to bind via secret_id alongside a non-credential literal env value.
	envSec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "stdio-ref-" + uniqueSlug("s"),
		"type": "env", "env_name": "STDIO_REF_SECRET", "value": "secret-val-1234",
	}, bearer(w.adminA), h)
	expect(t, envSec, http.StatusCreated, "")
	envSecID := envSec.str("id")

	// Non-credential literal values and secret_id references are allowed, but non-managers see literal values redacted.
	created := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "ok-stdio-" + uniqueSlug("m"), "kind": "stdio",
		"stdio": map[string]any{
			"command": "npx",
			"args":    []string{"-y", "demo-mcp"},
			"env": []map[string]any{
				{"name": "APP_ENV", "value": "production"},
				{"name": "API_KEY_REF", "secret_id": envSecID},
			},
		},
	}, bearer(w.adminA), h)
	expect(t, created, http.StatusCreated, "")
	mcpID := created.str("id")

	envMap := func(resp response) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, item := range resp.body["stdio"].(map[string]any)["env"].([]any) {
			m := item.(map[string]any)
			out[m["name"].(string)] = m
		}
		return out
	}

	// Admin (canManage) sees unredacted literal value.
	adminView := c.do(http.MethodGet, "/mcp-servers/"+mcpID, nil, bearer(w.adminA), h)
	expect(t, adminView, http.StatusOK, "")
	adminEnv := envMap(adminView)
	if adminEnv["APP_ENV"]["value"] != "production" || adminEnv["API_KEY_REF"]["secret_id"] != envSecID {
		t.Fatalf("admin view env = %v", adminEnv)
	}

	// Non-manager member sees literal value stripped (omitted), while secret_id reference stays intact.
	memberView := c.do(http.MethodGet, "/mcp-servers/"+mcpID, nil, bearer(w.memberA), h)
	expect(t, memberView, http.StatusOK, "")
	memberEnv := envMap(memberView)
	if _, hasValue := memberEnv["APP_ENV"]["value"]; hasValue || memberEnv["API_KEY_REF"]["secret_id"] != envSecID {
		t.Fatalf("member view env = %v, want APP_ENV literal omitted and secret_id=%s", memberEnv, envSecID)
	}
}

func TestControlPlaneExistenceOraclesClosed(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// 1. Gateway-MCP secret: invisible to regular member on GET, PATCH, and DELETE (must return 404, not 403).
	sec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "gw-mcp-sec-" + uniqueSlug("s"),
		"type": "env", "env_name": "GW_MCP_TOKEN_TEST", "value": "secret-gw-val-9999",
	}, bearer(w.adminA), h)
	expect(t, sec, http.StatusCreated, "")
	secID := sec.str("id")

	mcp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "tenant", "name": "gw-mcp-" + uniqueSlug("m"),
		"remote": map[string]any{
			"url":       "https://mcp.example.com/sse",
			"transport": "streamable_http",
			"headers": []map[string]any{
				{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "},
			},
		},
	}, bearer(w.adminA), h)
	expect(t, mcp, http.StatusCreated, "")

	expect(t, c.do(http.MethodGet, "/secrets/"+secID, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/secrets/"+secID, map[string]any{"value": "new-val"}, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/secrets/"+secID, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")

	// 2. Custom image filter on GET /instances?custom_image_id=<p3-image> must return 404 for memberA (not in p3).
	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	img := c.do(http.MethodPost, "/custom-images", map[string]any{
		"key": "hidden-" + uniqueSlug("i"), "name": "Hidden P3 Image", "project_id": w.p3, "spec": spec,
	}, bearer(w.adminA), h)
	expect(t, img, http.StatusCreated, "")
	p3ImgID := img.str("id")

	expect(t, c.do(http.MethodGet, "/instances?custom_image_id="+p3ImgID, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances?custom_image_id="+p3ImgID, nil, bearer(w.adminA), h), http.StatusOK, "")
}
