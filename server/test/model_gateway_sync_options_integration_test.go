//go:build integration

package test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayModelSyncOptions(t *testing.T) {
	ctx := context.Background()
	const nativeKey = "sk-ant-SYNC-OPTIONS-NATIVE"
	mp := startMailpit(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.ModelGateway.Enabled = true
		cfg.Tunnel.CredentialAddr = credAddr
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	var mu sync.Mutex
	var models []string
	setUpstream := func(ids []string) {
		mu.Lock()
		defer mu.Unlock()
		models = ids
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-Api-Key") != nativeKey {
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		parts := make([]string, 0, len(models))
		for _, id := range models {
			parts = append(parts, `{"type":"model","id":"`+id+`"}`)
		}
		_, _ = io.WriteString(rw, `{"data":[`+strings.Join(parts, ",")+`],"has_more":false}`)
	}))
	defer upstream.Close()

	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "opts-bad", "upstream_provider": "anthropic", "notify_email": true,
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if f := r.body["error"].(map[string]any)["details"].(map[string]any)["field"]; f != "notify_email" {
		t.Fatalf("field: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "opts-bad", "upstream_provider": "anthropic", "disable_on_empty_list": true,
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "opts-native", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
		"auto_disable_missing": true,
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	if r.body["disable_on_empty_list"] != false || r.body["notify_email"] != false {
		t.Fatalf("defaults: %s", r.raw())
	}
	providerID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), hA), http.StatusCreated, "")
	otherTenant := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "opts-b", "upstream_provider": "anthropic", "auto_disable_missing": true,
	}, bearer(w.super), hB).str("id")
	setURL := func(url string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, url, providerID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		syncGatewayProviderSecretBindingsForTest(t, w.tenantA, providerID)
	}
	entry := func(model string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
			"backend_model": model, "model_slug": "opts-" + model, "protocols": []string{"anthropic"}, "enabled": true,
		}, bearer(w.adminA), hA)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	entryA, entryB := entry("model-a"), entry("model-b")
	enabled := func(id string) bool {
		t.Helper()
		r := c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/models/"+id, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		return r.body["enabled"] == true
	}
	enable := func(id string) {
		t.Helper()
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+providerID+"/models/"+id, map[string]any{"enabled": true}, bearer(w.adminA), hA),
			http.StatusOK, "")
	}
	patch := func(body map[string]any) response {
		t.Helper()
		setURL("https://upstream.example.com")
		defer setURL(upstream.URL)
		return c.do(http.MethodPatch, "/model-gateway/providers/"+providerID, body, bearer(w.adminA), hA)
	}
	syncNow := func() response {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers/"+providerID+":sync-models", nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		return r
	}
	setURL(upstream.URL)

	stop, _, err := gatewayapp.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
		},
	}, db, built.CA, clock.Real{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	setUpstream(nil)
	if r := syncNow(); r.str("result") != "ok" || r.str("auto_disable_skipped") != "empty" || !enabled(entryA) || !enabled(entryB) {
		t.Fatalf("empty list with the default: %s", r.raw())
	}

	r = patch(map[string]any{"disable_on_empty_list": true, "notify_email": true})
	expect(t, r, http.StatusOK, "")
	if r.body["disable_on_empty_list"] != true || r.body["notify_email"] != true {
		t.Fatalf("patched: %s", r.raw())
	}
	if a := latestAudit(t, "updateModelGatewayProvider", providerID, "success"); !strings.Contains(a.params, "disable_on_empty_list") ||
		!strings.Contains(a.params, "notify_email") {
		t.Fatalf("audit: %+v", a)
	}
	if r := c.do(http.MethodGet, "/model-gateway/providers/"+providerID+"/model-sync", nil, bearer(w.adminA), hA); r.body["disable_on_empty_list"] != true ||
		r.body["notify_email"] != true {
		t.Fatalf("sync state: %s", r.raw())
	}
	r = syncNow()
	if disabled, _ := r.body["disabled_entries"].([]any); r.str("result") != "ok" || len(disabled) != 2 || r.body["auto_disable_skipped"] != nil {
		t.Fatalf("empty list with disable_on_empty_list: %s", r.raw())
	}
	if enabled(entryA) || enabled(entryB) {
		t.Fatal("entries must be disabled")
	}
	mail := mp.waitForMail(t, "admin-"+w.slugA+"@example.com")
	if !strings.Contains(mail.Subject, "opts-native") || !strings.Contains(mail.Text, "model-a") {
		t.Fatalf("mail: %+v", mail)
	}
	var notified int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE tenant_id = $1 AND type = 'model_gateway.catalog_auto_disabled'`, w.tenantA).Scan(&notified)
	}); err != nil {
		t.Fatal(err)
	}
	if notified < 1 {
		t.Fatal("in-app notification must always be sent")
	}

	enable(entryA)
	enable(entryB)
	many := make([]string, 0, 501)
	for i := range 501 {
		many = append(many, fmt.Sprintf("model-x%03d", i))
	}
	setUpstream(many)
	if r := syncNow(); r.body["truncated"] != true || r.str("auto_disable_skipped") != "truncated" || !enabled(entryA) || !enabled(entryB) {
		t.Fatalf("truncated list: %s", r.raw())
	}

	expect(t, patch(map[string]any{"notify_email": false}), http.StatusOK, "")
	beforeMails := mp.count(t)
	setUpstream([]string{"model-a"})
	if r := syncNow(); len(r.body["disabled_entries"].([]any)) != 1 || enabled(entryB) {
		t.Fatalf("disable model-b: %s", r.raw())
	}
	time.Sleep(500 * time.Millisecond)
	if n := mp.count(t); n != beforeMails {
		t.Fatalf("no mail expected with notify_email=false: %d -> %d", beforeMails, n)
	}

	r = patch(map[string]any{"auto_disable_missing": false})
	expect(t, r, http.StatusOK, "")
	if r.body["disable_on_empty_list"] != false || r.body["notify_email"] != false {
		t.Fatalf("auto disable off: %s", r.raw())
	}
	expect(t, patch(map[string]any{"disable_on_empty_list": true}), http.StatusBadRequest, "INVALID_ARGUMENT")

	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+providerID, map[string]any{"notify_email": true}, bearer(w.memberA), hA),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+otherTenant, map[string]any{"notify_email": true}, bearer(w.adminA), hA),
		http.StatusNotFound, "NOT_FOUND")
}

func (m *mailpit) count(t *testing.T) int {
	t.Helper()
	var list struct {
		Total int `json:"total"`
	}
	if !getJSON(t, m.apiURL+"/api/v1/messages", &list) {
		t.Fatal("read mailpit inbox")
	}
	return list.Total
}
