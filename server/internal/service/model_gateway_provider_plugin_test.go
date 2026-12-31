package service

import (
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/secret"
)

func TestPluginOAuthSessionTokenBinding(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	tok, err := wrapPluginOAuthSession(box, "ten_a", "mpp_1", "mgwinst_abc123", "raw_sess_xyz", now)
	if err != nil {
		t.Fatalf("wrapPluginOAuthSession: %v", err)
	}
	if !strings.HasPrefix(tok, pluginOAuthSessionTokenPrefix) {
		t.Fatalf("expected wrapped token prefix, got %q", tok)
	}
	if strings.Contains(tok, "10.0.") || strings.Contains(tok, "127.0.") {
		t.Fatalf("token must never contain pod IP addresses: %q", tok)
	}

	rawSess, gwInst, err := unwrapPluginOAuthSession(box, "ten_a", "mpp_1", tok, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("unwrap valid token failed: %v", err)
	}
	if rawSess != "raw_sess_xyz" || gwInst != "mgwinst_abc123" {
		t.Fatalf("unexpected claims: sess=%q gw=%q", rawSess, gwInst)
	}

	if _, _, err := unwrapPluginOAuthSession(box, "ten_b", "mpp_1", tok, now.Add(time.Minute)); err == nil {
		t.Fatalf("expected cross-tenant unwrap to fail")
	}
	if _, _, err := unwrapPluginOAuthSession(box, "ten_a", "mpp_other", tok, now.Add(time.Minute)); err == nil {
		t.Fatalf("expected cross-plugin unwrap to fail")
	}

	if _, _, err := unwrapPluginOAuthSession(box, "ten_a", "mpp_1", tok, now.Add(20*time.Minute)); err == nil {
		t.Fatalf("expected expired token unwrap to fail")
	}

	tampered := tok[:len(tok)-1] + "X"
	if tampered == tok {
		tampered = tok[:len(tok)-1] + "Y"
	}
	if _, _, err := unwrapPluginOAuthSession(box, "ten_a", "mpp_1", tampered, now.Add(time.Minute)); err == nil {
		t.Fatalf("expected tampered token unwrap to fail")
	}

	if _, _, err := unwrapPluginOAuthSession(box, "ten_a", "mpp_1", "legacy_sess_1", now); err == nil {
		t.Fatalf("expected unsigned legacy token unwrap to fail")
	}
	if _, err := wrapPluginOAuthSession(nil, "ten_a", "mpp_1", "mgwinst_abc123", "raw_sess_xyz", now); err == nil {
		t.Fatalf("expected wrap without secret box to fail")
	}
	if _, err := wrapPluginOAuthSession(box, "ten_a", "mpp_1", "", "raw_sess_xyz", now); err == nil {
		t.Fatalf("expected wrap without gateway instance id to fail")
	}
}
