//go:build integration

// Gateway 平台入口（M1a 任务 C1）：经 Gateway 调用平台 API，控制面只采信 Gateway 设置的转发头。
package test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
	// 客户端伪造的 X-Forwarded-For 被 Gateway 丢弃；控制面记录的来源 IP 是 Gateway 看到的客户端地址。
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
