//go:build integration

package test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
)

func TestPlatformAPIThroughGateway(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.HTTP.TrustedProxies = []string{"127.0.0.1"} })
	cp := httptest.NewServer(c.h)
	t.Cleanup(cp.Close)
	u, _ := url.Parse(cp.URL)
	gw, err := gateway.NewHandler(gateway.Options{Logger: discard, ControlPlane: u})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any, header map[string]string) (*httptest.ResponseRecorder, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, "https://opengent.test/api/v1"+path, rd)
		req.RemoteAddr = "198.51.100.9:51000"
		req.Header.Set("Content-Type", "application/json")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}

	if rec, _ := call(http.MethodGet, "/healthz", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("healthz through gateway: %d", rec.Code)
	}
	email := "gw-" + uniqueSlug("u") + "@example.com"
	userID := createUser(t, email, "gateway-password-1")
	rec, body := call(http.MethodPost, "/auth/login", map[string]any{"email": email, "password": "gateway-password-1", "refresh_token_delivery": "body"},
		map[string]string{"X-Forwarded-For": "6.6.6.6"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login through gateway: %d %v", rec.Code, body)
	}
	access, _ := body["access_token"].(string)
	if rec, me := call(http.MethodGet, "/me", nil, map[string]string{"Authorization": "Bearer " + access}); rec.Code != http.StatusOK || me["user"].(map[string]any)["id"] != userID {
		t.Fatalf("me through gateway: %d %v", rec.Code, me)
	}
	if ip := loginAuditIP(t, userID); ip != "198.51.100.9" {
		t.Fatalf("audit must record the client address seen by the gateway, got %q", ip)
	}
}

func TestPlatformAPIThroughGatewayTrustedProxies(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.HTTP.TrustedProxies = []string{"127.0.0.1"} })
	cp := httptest.NewServer(c.h)
	t.Cleanup(cp.Close)
	u, _ := url.Parse(cp.URL)
	_, proxyNet, _ := net.ParseCIDR("163.61.30.153/32")
	gw, err := gateway.NewHandler(gateway.Options{
		Logger: discard, ControlPlane: u, TrustedProxies: []*net.IPNet{proxyNet},
	})
	if err != nil {
		t.Fatal(err)
	}
	callFrom := func(remote, xff, realIP string, body any) (*httptest.ResponseRecorder, map[string]any) {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "https://opengent.test/api/v1/auth/login", bytes.NewReader(b))
		req.RemoteAddr = remote
		req.Header.Set("Content-Type", "application/json")
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		if realIP != "" {
			req.Header.Set("X-Real-Ip", realIP)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}

	email := "gw-tp-" + uniqueSlug("u") + "@example.com"
	userID := createUser(t, email, "gateway-password-1")

	// Attacker IP A behind trusted proxy fails 5 times -> locks (IP A, email) only.
	for i := range 5 {
		rec, _ := callFrom("163.61.30.153:50001", "1.2.3.4, 203.0.113.10", "9.9.9.9", map[string]any{
			"email": email, "password": "wrong-password", "refresh_token_delivery": "body",
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong attempt %d: got %d, want 401", i+1, rec.Code)
		}
	}
	// Attacker IP A is now blocked even with the right password.
	if rec, _ := callFrom("163.61.30.153:50002", "203.0.113.10", "", map[string]any{
		"email": email, "password": "gateway-password-1", "refresh_token_delivery": "body",
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("locked IP A with right password: got %d, want 401", rec.Code)
	}

	// Legitimate user on IP B behind the SAME trusted proxy can still log in and audit records IP B (ignoring spoofed 1.2.3.4 and X-Real-Ip 9.9.9.9).
	rec, body := callFrom("163.61.30.153:50003", "1.2.3.4, 203.0.113.42", "9.9.9.9", map[string]any{
		"email": email, "password": "gateway-password-1", "refresh_token_delivery": "body",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("legit user on IP B behind trusted proxy must succeed: %d %v", rec.Code, body)
	}
	if ip := loginAuditIP(t, userID); ip != "203.0.113.42" {
		t.Fatalf("audit must record rightmost untrusted XFF IP 203.0.113.42, got %q", ip)
	}

	// Direct request from untrusted peer ignores X-Forwarded-For and X-Real-Ip.
	rec, body = callFrom("198.51.100.77:51000", "203.0.113.99", "9.9.9.9", map[string]any{
		"email": email, "password": "gateway-password-1", "refresh_token_delivery": "body",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("direct login from untrusted peer: %d %v", rec.Code, body)
	}
	if ip := loginAuditIP(t, userID); ip != "198.51.100.77" {
		t.Fatalf("audit from untrusted peer must record peer IP 198.51.100.77, got %q", ip)
	}
}

func loginAuditIP(t *testing.T, userID string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var ip string
	if err := tx.QueryRowContext(ctx, `SELECT ip FROM audit_logs WHERE action = 'login' AND actor_id = $1 ORDER BY created_at DESC LIMIT 1`, userID).Scan(&ip); err != nil {
		t.Fatal(err)
	}
	return ip
}
