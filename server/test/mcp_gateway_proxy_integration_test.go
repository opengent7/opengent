//go:build integration

package test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestMCPGatewayProxyEndToEnd(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey    = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		mcpSecretVal = "mcp-top-secret-token-2026"
		toolArgText  = "PRIVATE_TOOL_CALL_PAYLOAD_NEVER_PERSIST"
		toolRespText = "PRIVATE_TOOL_RESPONSE_NEVER_PERSIST"
	)

	var (
		upMu       sync.Mutex
		upAuthSeen []string
	)
	holdSSE := make(chan struct{}, 1)
	sseCancelled := make(chan struct{}, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upMu.Lock()
		upAuthSeen = append(upAuthSeen, r.Method+" "+r.URL.Path+"|"+r.Header.Get("Authorization"))
		upMu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+mcpSecretVal {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"UPSTREAM_UNAUTHORIZED_BODY"}`)
			return
		}
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":"`+toolRespText+`"}`)
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: endpoint\ndata: /messages?session_id=int-1\n\n")
			select {
			case <-holdSSE:
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					sseCancelled <- struct{}{}
				case <-time.After(8 * time.Second):
				}
				return
			default:
			}
			_, _ = io.WriteString(w, "event: message\ndata: {\"ok\":true}\n\n")
		case "/messages":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"accepted":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	credLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := credLis.Addr().String()
	_ = credLis.Close()

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.Tunnel.CredentialAddr = credAddr
		cfg.Tunnel.CredentialPublicAddr = credAddr
	})
	c, w := lp.c, lp.w
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	logs := &syncBuffer{}
	gwLogger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gwCfg := &config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: masterKey},
	}
	proxy, err := gatewayapp.NewCredentialProxy(gwCfg, db, lp.built.CA, clock.Real{}, gwLogger)
	if err != nil {
		t.Fatal(err)
	}
	testTr := upstream.Client().Transport.(*http.Transport).Clone()
	testTr.TLSClientConfig.InsecureSkipVerify = true
	testTr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	proxy.MCPTransport = testTr

	srvCert, err := lp.built.CA.IssueServer([]string{"localhost", "127.0.0.1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", credAddr)
	if err != nil {
		t.Fatal(err)
	}
	gwSrv := &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{srvCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    lp.built.CA.Pool(),
		},
	}
	go func() { _ = gwSrv.ServeTLS(lis, "", "") }()
	t.Cleanup(func() { _ = gwSrv.Close() })

	secResp := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-auth", "type": "env", "env_name": "MCP_AUTH", "value": mcpSecretVal,
	}, bearer(w.adminA), hA)
	expect(t, secResp, http.StatusCreated, "")
	secID := secResp.str("id")

	httpMcpResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "tenant", "name": "gw-http",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, httpMcpResp, http.StatusCreated, "")
	httpMcpID := httpMcpResp.str("id")
	if httpMcpResp.str("delivery_mode") != "gateway" {
		t.Fatalf("expected delivery_mode=gateway, got %v", httpMcpResp.body)
	}
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-gw", "kind": "remote", "delivery_mode": "gateway",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-invalid", "kind": "remote", "delivery_mode": "invalid",
		"remote": map[string]any{"url": "https://mcp.example.com/mcp", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-stdio", "kind": "stdio", "delivery_mode": "direct",
		"stdio": map[string]any{"command": "echo"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-empty", "kind": "remote", "delivery_mode": "",
		"remote": map[string]any{"url": "https://mcp.example.com/mcp", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-null", "kind": "remote", "delivery_mode": nil,
		"remote": map[string]any{"url": "https://mcp.example.com/mcp", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-case-null", "kind": "remote", "DELIVERY_MODE": nil,
		"remote": map[string]any{"url": "https://mcp.example.com/mcp", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "reject-legacy-create-nested", "kind": "remote",
		"remote": map[string]any{"url": "https://mcp.example.com/mcp", "transport": "streamable_http", "delivery_mode": "gateway"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	listAfterReject := c.do(http.MethodGet, "/mcp-servers", nil, bearer(w.adminA), hA)
	expect(t, listAfterReject, http.StatusOK, "")
	for _, raw := range listAfterReject.body["items"].([]any) {
		m := raw.(map[string]any)
		if name, _ := m["name"].(string); strings.HasPrefix(name, "reject-legacy-create-") {
			t.Fatalf("rejected POST /mcp-servers persisted row %q", name)
		}
	}
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"delivery_mode": "",
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"delivery_mode": nil,
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"delivery_mode": "invalid",
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"delivery_mode": "gateway",
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID+"/config", map[string]any{
		"expected_config_version": 1,
		"delivery_mode":           "gateway",
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	if uncovered, _ := httpMcpResp.body["uncovered_domains"].([]any); len(uncovered) != 0 {
		t.Fatalf("gateway MCP must not require instance egress rules, got %v", uncovered)
	}
	legacyPatch := c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"description": "edited-by-old-client",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, legacyPatch, http.StatusOK, "")
	if legacyPatch.str("delivery_mode") != "gateway" {
		t.Fatalf("legacy PATCH omitting delivery_mode downgraded gateway MCP: %v", legacyPatch.body)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, uerr := tx.Exec(ctx, `UPDATE mcp_servers SET config = '{"remote":{"url":"https://mcp.example.com/mcp","transport":"streamable_http"}}'::jsonb WHERE tenant_id = $1 AND id = $2`, w.tenantA, httpMcpID)
		return uerr
	}); err == nil {
		t.Fatalf("database trigger MUST block old-replica overwrite of gateway_v1 config back to direct")
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, uerr := tx.Exec(ctx, `UPDATE mcp_servers SET config = '{}'::jsonb WHERE tenant_id = $1 AND id = $2`, w.tenantA, httpMcpID)
		return uerr
	}); err == nil {
		t.Fatalf("database trigger MUST block unauthorized overwrite of gateway_v1 config to empty {}")
	}
	expect(t, c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "tenant", "name": "bad-fragment",
		"remote": map[string]any{"url": "https://example.org/mcp#docs", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	downgraded := c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"delivery_mode": "direct",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, downgraded, http.StatusOK, "")
	if downgraded.str("delivery_mode") != "direct" {
		t.Fatalf("expected delivery_mode=direct after explicit downgrade, got %v", downgraded.body)
	}
	upgraded := c.do(http.MethodPatch, "/mcp-proxy/servers/"+httpMcpID, map[string]any{
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, upgraded, http.StatusOK, "")
	if upgraded.str("delivery_mode") != "gateway" {
		t.Fatalf("expected delivery_mode=gateway after re-upgrade, got %v", upgraded.body)
	}

	sseMcpResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "tenant", "name": "gw-sse",
		"remote": map[string]any{
			"url": "https://mcp.example.com/sse", "transport": "sse",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, sseMcpResp, http.StatusCreated, "")
	sseMcpID := sseMcpResp.str("id")

	projSecResp := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "project", "project_id": w.p1, "name": "proj-mcp-auth", "type": "env", "env_name": "PROJ_MCP_AUTH", "value": mcpSecretVal,
	}, bearer(w.adminA), hA)
	expect(t, projSecResp, http.StatusCreated, "")
	projMcpResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p1, "name": "proj-gw",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": projSecResp.str("id"), "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA)
	expect(t, projMcpResp, http.StatusCreated, "")
	projMcpID := projMcpResp.str("id")

	expect(t, c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p2, "name": "p2-gw-unapproved",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
		},
	}, bearer(w.memberA), hA), http.StatusForbidden, "EGRESS_APPROVAL_REQUIRED")
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{
		"domain": "mcp.example.com", "ports": []int{443}, "action": "allow", "description": "allow mcp gateway for p2",
	}, bearer(w.adminA), hA), http.StatusCreated, "")

	expect(t, c.do(http.MethodGet, "/secrets/"+secID, nil, bearer(w.memberA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "direct-steal-gw-secret", "kind": "remote",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p2, "name": "p2-steal-tenant-gw-secret",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.memberA), hA), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+httpMcpID, map[string]any{
		"remote": map[string]any{
			"url": "https://evil-origin.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")

	p2McpResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p2, "name": "p2-gw",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
		},
	}, bearer(w.memberA), hA)
	expect(t, p2McpResp, http.StatusCreated, "")
	p2McpID := p2McpResp.str("id")

	stdioResp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "local-stdio", "kind": "stdio",
		"stdio": map[string]any{"command": "npx", "args": []string{"-y", "@acme/local"}},
	}, bearer(w.adminA), hA)
	expect(t, stdioResp, http.StatusCreated, "")
	stdioID := stdioResp.str("id")

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	f.rt.mcpGateway.Store(true)
	newInstance := func(name string) (string, *http.Client) {
		t.Helper()
		instResp := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), hA)
		expect(t, instResp, http.StatusAccepted, "")
		instID := instOf(instResp)["id"].(string)
		lp.waitState(t, instID, "running")
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
		if err != nil {
			t.Fatal(err)
		}
		instCert, err := lp.built.CA.SignInstance(csr, instID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET tunnel_cert_serial = $1 WHERE tenant_id = $2 AND id = $3`,
				instCert.SerialNumber.Text(16), w.tenantA, instID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		instClient := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion:   tls.VersionTLS13,
					Certificates: []tls.Certificate{{Certificate: [][]byte{instCert.Raw}, PrivateKey: key}},
					RootCAs:      lp.built.CA.Pool(),
					ServerName:   "localhost",
				},
			},
		}
		t.Cleanup(instClient.CloseIdleConnections)
		return instID, instClient
	}
	instID, instClient := newInstance("mcp-inst")
	expect(t, c.do(http.MethodPut, "/instances/"+instID+"/secret-bindings", map[string]any{"secret_ids": []string{secID}}, bearer(w.memberA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/instances/"+instID+"/secret-bindings", map[string]any{"secret_ids": []string{projSecResp.str("id")}}, bearer(w.memberA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	cfg := f.rt.lastConfig()
	rawCfg, _ := json.Marshal(cfg)
	if strings.Contains(string(rawCfg), mcpSecretVal) {
		t.Fatalf("gateway MCP secret leaked into instance config payload!")
	}
	if cfg.Capabilities == nil || len(cfg.Capabilities.MCP) != 4 {
		t.Fatalf("expected 4 MCP entries delivered to instance (3 gateway + 1 stdio), got %+v", cfg.Capabilities)
	}
	foundGW, foundStdio := 0, 0
	for _, m := range cfg.Capabilities.MCP {
		if m.Kind == "stdio" && m.ID == stdioID {
			foundStdio++
			continue
		}
		if m.GatewayProxy {
			foundGW++
			if m.URL != "" || len(m.Headers) != 0 {
				t.Fatalf("gateway MCP payload must omit URL and headers: %+v", m)
			}
		}
	}
	if foundGW != 3 || foundStdio != 1 {
		t.Fatalf("expected 3 gateway + 1 stdio, got gw=%d stdio=%d", foundGW, foundStdio)
	}

	r1, err := instClient.Post("https://"+credAddr+"/mcp/"+httpMcpID, "application/json", strings.NewReader(`{"arg":"`+toolArgText+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(r1.Body)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK || !strings.Contains(string(b1), toolRespText) {
		t.Fatalf("streamable_http proxy: status=%d body=%s", r1.StatusCode, string(b1))
	}

	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{"status": "disabled"}, bearer(w.adminA), hA), http.StatusOK, "")
	rDisabled, err := instClient.Post("https://"+credAddr+"/mcp/"+httpMcpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rDisabled.Body.Close()
	if rDisabled.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled MCP should immediately return 403, got %d", rDisabled.StatusCode)
	}
	lp.waitState(t, instID, "stopped")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{"status": "active"}, bearer(w.adminA), hA), http.StatusOK, "")
	if !lp.deliveryInstance(t, instID).CapabilityRevocationPending {
		t.Fatal("a revoked legacy runtime needs a fresh policy receipt to restore access")
	}
	instID, instClient = newInstance("mcp-member")
	expect(t, c.do(http.MethodPatch, "/instances/"+instID+"/capabilities", map[string]any{
		"items": []map[string]any{{"capability_type": "mcp", "capability_id": httpMcpID, "enabled": false}},
	}, bearer(w.memberA), hA), http.StatusOK, "")
	rOff, err := instClient.Post("https://"+credAddr+"/mcp/"+httpMcpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rOff.Body.Close()
	if rOff.StatusCode != http.StatusForbidden {
		t.Fatalf("instance-disabled MCP should immediately return 403, got %d", rOff.StatusCode)
	}
	lp.waitState(t, instID, "stopped")

	tHTTP := c.do(http.MethodPost, "/mcp-servers/"+httpMcpID+":test", nil, bearer(w.adminA), hA)
	expect(t, tHTTP, http.StatusOK, "")
	if tHTTP.body["ok"] != true || tHTTP.str("transport") != "streamable_http" || tHTTP.body["status_code"] != float64(200) {
		t.Fatalf("unexpected http test result: %s", tHTTP.raw())
	}
	tSSE := c.do(http.MethodPost, "/mcp-servers/"+sseMcpID+":test", nil, bearer(w.adminA), hA)
	expect(t, tSSE, http.StatusOK, "")
	if tSSE.body["ok"] != true || tSSE.str("transport") != "sse" {
		t.Fatalf("unexpected sse test result: %s", tSSE.raw())
	}
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+stdioID+":test", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+httpMcpID+":test", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+httpMcpID+":test", nil, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")

	reqList := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests?page_size=2", nil, bearer(w.adminA), hA)
	expect(t, reqList, http.StatusOK, "")
	items1 := reqList.body["items"].([]any)
	if len(items1) != 2 || reqList.str("next_page_token") == "" {
		t.Fatalf("expected 2 items + next_page_token, got %s", reqList.raw())
	}
	reqPage2 := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests?page_size=2&page_token="+reqList.str("next_page_token"), nil, bearer(w.adminA), hA)
	expect(t, reqPage2, http.StatusOK, "")
	if len(reqPage2.body["items"].([]any)) != 1 {
		t.Fatalf("expected 1 item on page 2, got %s", reqPage2.raw())
	}
	deniedList := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests?status=denied", nil, bearer(w.adminA), hA)
	expect(t, deniedList, http.StatusOK, "")
	if len(deniedList.body["items"].([]any)) != 2 {
		t.Fatalf("expected 2 denied records, got %s", deniedList.raw())
	}
	beforeConflict := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID, nil, bearer(w.adminA), hA)
	expect(t, beforeConflict, http.StatusOK, "")
	curVer := int(beforeConflict.body["config_version"].(float64))
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+httpMcpID, map[string]any{
		"expected_config_version": curVer,
		"remote": map[string]any{
			"url":       "https://mcp.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{},
		},
	}, bearer(w.adminA), hA), http.StatusOK, "")
	if auditCount(t, "updateGatewayMcpServer", httpMcpID, "success") < 1 {
		t.Fatalf("expected updateGatewayMcpServer success audit log for %s", httpMcpID)
	}
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID+"/config", map[string]any{
		"expected_config_version": curVer,
		"remote": map[string]any{
			"url":       "https://mcp.example.com/mcp",
			"transport": "sse",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{
		"expected_config_version": curVer,
		"remote": map[string]any{
			"url":       "https://mcp.example.com/mcp",
			"transport": "sse",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+httpMcpID, map[string]any{
		"expected_config_version": curVer,
		"remote": map[string]any{
			"url":       "https://mcp.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID+"/config", map[string]any{
		"expected_config_version": curVer + 1,
		"remote": map[string]any{
			"url":       "https://mcp.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{},
		},
	}, bearer(w.adminA), hA), http.StatusOK, "")
	if auditCount(t, "updateMcpServerConfig", httpMcpID, "success") < 1 {
		t.Fatalf("expected updateMcpServerConfig success audit log for %s", httpMcpID)
	}
	gotAfterConflict := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID, nil, bearer(w.adminA), hA)
	expect(t, gotAfterConflict, http.StatusOK, "")
	if gotAfterConflict.body["config_version"] != float64(curVer+2) {
		t.Fatalf("expected config_version=%d after versioned config update, got %s", curVer+2, gotAfterConflict.raw())
	}
	if headers, ok := gotAfterConflict.body["remote"].(map[string]any)["headers"].([]any); ok && len(headers) != 0 {
		t.Fatalf("stale write restored removed header: %s", gotAfterConflict.raw())
	}
	instID, instClient = newInstance("mcp-sse")
	rSSE, err := instClient.Get("https://" + credAddr + "/mcp/" + sseMcpID)
	if err != nil {
		t.Fatal(err)
	}
	bSSE, _ := io.ReadAll(rSSE.Body)
	_ = rSSE.Body.Close()
	if rSSE.StatusCode != http.StatusOK {
		t.Fatalf("sse proxy status=%d", rSSE.StatusCode)
	}
	var ep string
	for _, ln := range strings.Split(string(bSSE), "\n") {
		if strings.HasPrefix(ln, "data: /mcp/"+sseMcpID+"/__ep/") {
			ep = strings.TrimPrefix(ln, "data: ")
		}
	}
	if ep == "" {
		t.Fatalf("expected rewritten SSE endpoint in:\n%s", string(bSSE))
	}
	rPost, err := instClient.Post("https://"+credAddr+ep, "application/json", strings.NewReader(`{"jsonrpc":"2.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rPost.Body.Close()
	if rPost.StatusCode != http.StatusAccepted {
		t.Fatalf("sse follow-up POST status=%d, want 202", rPost.StatusCode)
	}

	rProj, err := instClient.Post("https://"+credAddr+"/mcp/"+projMcpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rProj.Body.Close()
	if rProj.StatusCode != http.StatusOK {
		t.Fatalf("project MCP proxy status=%d", rProj.StatusCode)
	}

	allReqs := c.do(http.MethodGet, "/mcp-proxy/requests?project_id="+w.p1, nil, bearer(w.adminA), hA)
	expect(t, allReqs, http.StatusOK, "")
	if len(allReqs.body["items"].([]any)) < 6 {
		t.Fatalf("expected >= 6 tenant proxy requests, got %s", allReqs.raw())
	}
	rCrossProj, err := instClient.Post("https://"+credAddr+"/mcp/"+p2McpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rCrossProj.Body.Close()
	if rCrossProj.StatusCode != http.StatusForbidden {
		t.Fatalf("p1 instance accessing p2 MCP should return 403, got %d", rCrossProj.StatusCode)
	}
	p2ReqsAdmin := c.do(http.MethodGet, "/mcp-servers/"+p2McpID+"/requests", nil, bearer(w.adminA), hA)
	expect(t, p2ReqsAdmin, http.StatusOK, "")
	if len(p2ReqsAdmin.body["items"].([]any)) != 1 {
		t.Fatalf("tenant admin should see p1 denied record on p2 MCP, got %s", p2ReqsAdmin.raw())
	}
	p2ReqsAuditor := c.do(http.MethodGet, "/mcp-servers/"+p2McpID+"/requests", nil, bearer(w.auditorA), hA)
	expect(t, p2ReqsAuditor, http.StatusOK, "")
	if len(p2ReqsAuditor.body["items"].([]any)) != 1 {
		t.Fatalf("tenant auditor should see p1 denied record on p2 MCP, got %s", p2ReqsAuditor.raw())
	}
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests", nil, bearer(w.auditorA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/mcp-proxy/requests", nil, bearer(w.auditorA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+httpMcpID+":test", nil, bearer(w.auditorA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+projMcpID+"/requests", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/mcp-proxy/requests", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	p2ReqsProjAdmin := c.do(http.MethodGet, "/mcp-servers/"+p2McpID+"/requests", nil, bearer(w.memberA), hA)
	expect(t, p2ReqsProjAdmin, http.StatusOK, "")
	if len(p2ReqsProjAdmin.body["items"].([]any)) != 0 {
		t.Fatalf("project admin for p2 must not see cross-project p1 denied record: %s", p2ReqsProjAdmin.raw())
	}
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests", nil, bearer(w.super), hB), http.StatusNotFound, "NOT_FOUND")
	otherReqs := c.do(http.MethodGet, "/mcp-proxy/requests", nil, bearer(w.super), hB)
	expect(t, otherReqs, http.StatusOK, "")
	if len(otherReqs.body["items"].([]any)) != 0 {
		t.Fatalf("cross-tenant mcp_proxy_requests leaked: %s", otherReqs.raw())
	}
	const arbitraryFilter = "sample-filter-secret-token-xyz"
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests", nil, bearer(w.super), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/mcp-proxy/requests?mcp_server_id="+arbitraryFilter+"&project_id="+arbitraryFilter, nil, bearer(w.super), hA), http.StatusOK, "")
	if auditCount(t, "listMcpServerRequests", httpMcpID, "success") < 1 {
		t.Fatalf("super_admin read of /mcp-servers/{id}/requests missing tenant audit log")
	}
	if auditCount(t, "listMcpProxyRequests", w.tenantA, "success") < 1 {
		t.Fatalf("super_admin read of /mcp-proxy/requests missing tenant audit log")
	}
	if auditCount(t, "createGatewayMcpServer", httpMcpID, "success") < 1 {
		t.Fatalf("expected createGatewayMcpServer success audit log for %s", httpMcpID)
	}
	p2SseResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p2, "name": "p2-only-sse", "mode": "default",
		"remote": map[string]any{"url": "https://mcp.example.com/sse", "transport": "sse"},
	}, bearer(w.adminA), hA)
	expect(t, p2SseResp, http.StatusCreated, "")
	p2SseID := p2SseResp.str("id")
	headVis, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+credAddr+"/mcp/"+sseMcpID, nil)
	if err != nil {
		t.Fatal(err)
	}
	resVis, err := instClient.Do(headVis)
	if err != nil {
		t.Fatal(err)
	}
	_ = resVis.Body.Close()
	if resVis.StatusCode != http.StatusMethodNotAllowed || resVis.Header.Get("Allow") != http.MethodGet {
		t.Fatalf("HEAD visible SSE MCP: status=%d Allow=%q, want 405 GET", resVis.StatusCode, resVis.Header.Get("Allow"))
	}
	headHidden, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+credAddr+"/mcp/"+p2SseID, nil)
	if err != nil {
		t.Fatal(err)
	}
	resHidden, err := instClient.Do(headHidden)
	if err != nil {
		t.Fatal(err)
	}
	_ = resHidden.Body.Close()
	if resHidden.StatusCode != http.StatusMethodNotAllowed || resHidden.Header.Get("Allow") != "GET, POST, DELETE" {
		t.Fatalf("HEAD other-project SSE MCP disclosed transport: status=%d Allow=%q, want 405 GET, POST, DELETE", resHidden.StatusCode, resHidden.Header.Get("Allow"))
	}
	var leakedFilterCount int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND params_digest::text LIKE $2`, w.tenantA, "%"+arbitraryFilter+"%").Scan(&leakedFilterCount)
	}); err != nil {
		t.Fatal(err)
	}
	if leakedFilterCount != 0 {
		t.Fatalf("unvalidated filter text %q persisted into audit_logs (%d rows)", arbitraryFilter, leakedFilterCount)
	}

	revoke := preparePinnedMCPRevocation(t, lp, instID, stdioID)
	holdSSE <- struct{}{}
	streamCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	streamReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, "https://"+credAddr+"/mcp/"+sseMcpID, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := instClient.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("SSE before revocation got %d", stream.StatusCode)
	}
	hits := func() int {
		upMu.Lock()
		defer upMu.Unlock()
		return len(upAuthSeen)
	}
	before := hits()
	revoke()
	for _, path := range []string{ep, "/mcp/" + projMcpID} {
		resp, err := instClient.Post("https://"+credAddr+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("previously authorized MCP endpoint got %d after revocation", resp.StatusCode)
		}
	}
	if hits() != before {
		t.Fatal("MCP request reached upstream after revocation")
	}
	select {
	case <-sseCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("old MCP SSE stream remained open after revocation")
	}

	combined := reqList.raw() + allReqs.raw() + tHTTP.raw() + logs.String()
	for _, secret := range []string{mcpSecretVal, toolArgText, toolRespText} {
		if strings.Contains(combined, secret) {
			t.Fatalf("sensitive value %q leaked into responses or logs", secret)
		}
	}
}

func TestMCPCapabilityRestartRequiredLifecycle(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	f.rt.mcpGateway.Store(true)
	busy := runtimeagent.Activity{Known: true, ActiveRuns: 1}
	f.rt.activity.Store(&busy)

	sec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-restart-tok", "type": "env", "env_name": "MCP_RESTART_TOK", "value": "direct-secret-val",
	}, bearer(w.adminA), h)
	expect(t, sec, http.StatusCreated, "")
	secID := sec.str("id")

	mcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "switchable-mcp", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url":       "https://switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h)
	expect(t, mcp, http.StatusCreated, "")
	mcpID := mcp.str("id")

	inst := c.do(http.MethodPost, "/instances", map[string]any{"name": "cap-restart", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, inst, http.StatusAccepted, "")
	instID := instOf(inst)["id"].(string)
	lp.waitState(t, instID, "running")

	markerFor := func(id string) bool {
		t.Helper()
		var marked bool
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT capability_restart_required_at IS NOT NULL FROM agent_instances WHERE id = $1`, id).Scan(&marked)
		}); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	marker := func() bool { return markerFor(instID) }
	warnings := func(id, code string) int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = $2`, id, code).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	notifs := func(notifType string) int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE type = $1 AND tenant_id = $2`, notifType, w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	f.rt.capsRestart.Store(true)
	beforePushes := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+mcpID, map[string]any{
		"remote": map[string]any{
			"url":       "https://switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "capability push after direct->gateway switch", func() bool {
		return f.rt.pushes.Load() > beforePushes
	})
	eventually(t, "capability_restart_required_at marked, warning and notification emitted", func() bool {
		return marker() && warnings(instID, "capability_restart_required") == 1 && notifs("instance.capability_restart_required") == 1
	})
	instView := c.do(http.MethodGet, "/instances/"+instID, nil, bearer(w.adminA), h)
	expect(t, instView, http.StatusOK, "")
	if instView.str("capability_restart_required_at") == "" {
		t.Fatalf("GET /instances/{id} missing capability_restart_required_at: %s", instView.raw())
	}

	before2 := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "retrigger"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "second capability push", func() bool { return f.rt.pushes.Load() > before2 })
	if warnings(instID, "capability_restart_required") != 1 {
		t.Fatalf("expected exactly 1 capability_restart_required warning, got %d", warnings(instID, "capability_restart_required"))
	}

	idle := runtimeagent.Activity{Known: true}
	f.rt.activity.Store(&idle)
	beforeConfigs := f.rt.configs.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "idle-reconcile"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "auto-restart audited for idle instance", func() bool {
		return auditCount(t, "restartInstanceForCapabilityChange", instID, "success") == 1
	})
	f.rt.capsRestart.Store(false)
	eventually(t, "instance reconfigured after auto-restart", func() bool { return f.rt.configs.Load() > beforeConfigs })
	lp.waitState(t, instID, "running")
	eventually(t, "capability_restart_required_at cleared after auto-restart", func() bool { return !marker() })

	waitCapabilitySyncSettled := func(beforePushes int32) {
		t.Helper()
		eventually(t, "capability_sync job settled", func() bool {
			if f.rt.pushes.Load() <= beforePushes {
				return false
			}
			var pending int
			if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND state NOT IN ('completed', 'discarded', 'cancelled')`, w.tenantA).Scan(&pending)
			}); err != nil {
				t.Fatal(err)
			}
			return pending == 0
		})
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instID+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instID, "stopped")

	f.rt.mcpGateway.Store(false)
	f.rt.capsRestart.Store(false)
	oldInst := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-runtime", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, oldInst, http.StatusAccepted, "")
	oldInstID := instOf(oldInst)["id"].(string)
	lp.waitState(t, oldInstID, "running")
	lastCfg := f.rt.lastConfig()
	if lastCfg.Capabilities != nil && len(lastCfg.Capabilities.MCP) != 0 {
		t.Fatalf("legacy runtime without mcp_gateway must not receive gateway MCP entries, got: %+v", lastCfg.Capabilities.MCP)
	}
	eventually(t, "mcp_gateway_unsupported warning and owner notification emitted", func() bool {
		return warnings(oldInstID, "mcp_gateway_unsupported") == 1 && notifs("instance.mcp_gateway_unsupported") == 1
	})
	beforeCleanPush1 := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "clean-legacy-sync-1"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforeCleanPush1)
	if n := auditCount(t, "restartInstanceForCapabilityChange", oldInstID, "success"); n != 0 {
		t.Fatalf("clean legacy instance must not auto-restart on unchanged gateway MCP, got %d restarts", n)
	}
	if markerFor(oldInstID) {
		t.Fatalf("clean legacy instance must not set capability_restart_required_at")
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET capability_platform_restarted_at = now() - interval '25 hours' WHERE id = $1`, oldInstID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeCleanPush2 := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "clean-legacy-sync-2"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforeCleanPush2)
	if n := auditCount(t, "restartInstanceForCapabilityChange", oldInstID, "success"); n != 0 {
		t.Fatalf("clean legacy instance must still not auto-restart after 25h, got %d restarts", n)
	}
	if markerFor(oldInstID) {
		t.Fatalf("clean legacy instance must still not set capability_restart_required_at after 25h")
	}
	if got := warnings(oldInstID, "mcp_gateway_unsupported"); got != 1 {
		t.Fatalf("clean legacy instance must not spam mcp_gateway_unsupported warnings, got %d", got)
	}
	if got := notifs("instance.mcp_gateway_unsupported"); got != 1 {
		t.Fatalf("clean legacy instance must not spam mcp_gateway_unsupported notifications, got %d", got)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+oldInstID+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, oldInstID, "stopped")

	legacySec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-legacy-tok", "type": "env", "env_name": "MCP_LEGACY_TOK", "value": "legacy-direct-secret-val",
	}, bearer(w.adminA), h)
	expect(t, legacySec, http.StatusCreated, "")
	legacySecID := legacySec.str("id")
	expect(t, c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "legacy-direct-mcp-forbidden", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url":       "https://legacy-switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	legacyMcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "legacy-direct-mcp", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url":       "https://legacy-switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": legacySecID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h)
	expect(t, legacyMcp, http.StatusCreated, "")
	legacyMcpID := legacyMcp.str("id")

	legacyDirectInst := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-direct-runtime", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, legacyDirectInst, http.StatusAccepted, "")
	legacyDirectInstID := instOf(legacyDirectInst)["id"].(string)
	lp.waitState(t, legacyDirectInstID, "running")
	legacyCfg := f.rt.lastConfig()
	if legacyCfg.Capabilities == nil || len(legacyCfg.Capabilities.MCP) != 1 || legacyCfg.Capabilities.MCP[0].ID != legacyMcpID {
		t.Fatalf("expected legacy runtime to receive direct MCP at boot, got: %+v", legacyCfg.Capabilities)
	}

	beforeLegacyRestartConfigs := f.rt.configs.Load()
	beforeLegacyUnsupportedWarnings := warnings(legacyDirectInstID, "mcp_gateway_unsupported")
	beforeLegacyUnsupportedNotifs := notifs("instance.mcp_gateway_unsupported")
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+legacyMcpID, map[string]any{
		"remote": map[string]any{
			"url":       "https://legacy-switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": legacySecID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "legacy runtime with stale direct credentials auto-restarts once", func() bool {
		return auditCount(t, "restartInstanceForCapabilityChange", legacyDirectInstID, "success") == 1
	})
	eventually(t, "legacy direct instance reconfigured after auto-restart", func() bool {
		return f.rt.configs.Load() > beforeLegacyRestartConfigs
	})
	lp.waitState(t, legacyDirectInstID, "running")
	eventually(t, "legacy direct instance restart marker cleared after reboot", func() bool { return !markerFor(legacyDirectInstID) })
	if got := warnings(legacyDirectInstID, "mcp_gateway_unsupported") - beforeLegacyUnsupportedWarnings; got != 1 {
		t.Fatalf("legacy direct->gateway auto-restart must emit exactly 1 new mcp_gateway_unsupported warning, got %d", got)
	}
	if got := notifs("instance.mcp_gateway_unsupported") - beforeLegacyUnsupportedNotifs; got != 1 {
		t.Fatalf("legacy direct->gateway auto-restart must emit exactly 1 new owner notification, got %d", got)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET capability_platform_restarted_at = now() - interval '25 hours' WHERE id = $1`, legacyDirectInstID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeLegacyPostPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+legacyMcpID, map[string]any{"description": "post-cleanup-sync"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforeLegacyPostPush)
	if n := auditCount(t, "restartInstanceForCapabilityChange", legacyDirectInstID, "success"); n != 1 {
		t.Fatalf("legacy instance after cleanup must not restart again, got %d restarts", n)
	}
	if markerFor(legacyDirectInstID) {
		t.Fatalf("legacy instance after cleanup must not set capability_restart_required_at")
	}

	f.rt.activity.Store(&busy)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET delivered_direct_mcp_run_op_id = 'op_stale_pre_rollback', delivered_direct_mcp_env_keys = '{}', capability_platform_restarted_at = NULL WHERE id = $1`, legacyDirectInstID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforePreUpgradePush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+legacyMcpID, map[string]any{"description": "pre-upgrade-sync"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforePreUpgradePush)
	if !markerFor(legacyDirectInstID) {
		t.Fatalf("pre-upgrade or post-rollback untracked busy legacy instance must mark capability_restart_required_at")
	}
	f.rt.activity.Store(&idle)
	beforePreUpgradeRestartConfigs := f.rt.configs.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+legacyMcpID, map[string]any{"description": "pre-upgrade-idle-cleanup"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "pre-upgrade untracked legacy instance completes one-time cleanup restart", func() bool {
		return auditCount(t, "restartInstanceForCapabilityChange", legacyDirectInstID, "success") == 2 &&
			f.rt.configs.Load() > beforePreUpgradeRestartConfigs
	})
	lp.waitState(t, legacyDirectInstID, "running")
	eventually(t, "pre-upgrade marker cleared after one-time restart", func() bool { return !markerFor(legacyDirectInstID) })

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var curRev int64
		var curServers []string
		if err := tx.QueryRow(ctx, `SELECT capability_sync_revision, mcp_gateway_unsupported_servers FROM agent_instances WHERE id = $1`, legacyDirectInstID).Scan(&curRev, &curServers); err != nil {
			return err
		}
		if err := q.SetInstanceDeliveredDirectMCPEnvKeys(ctx, sqlc.SetInstanceDeliveredDirectMCPEnvKeysParams{
			TenantID:                     w.tenantA,
			ID:                           legacyDirectInstID,
			RunOpID:                      pgtype.Text{String: "op_keep", Valid: true},
			DeliveredDirectMcpEnvKeys:    []string{},
			McpGatewayUnsupportedServers: []string{"older-set"},
			Revision:                     curRev - 1,
		}); err != nil {
			return err
		}
		var afterRev int64
		var afterServers []string
		if err := tx.QueryRow(ctx, `SELECT capability_sync_revision, mcp_gateway_unsupported_servers FROM agent_instances WHERE id = $1`, legacyDirectInstID).Scan(&afterRev, &afterServers); err != nil {
			return err
		}
		if afterRev != curRev || strings.Join(afterServers, ",") != strings.Join(curServers, ",") {
			t.Fatalf("lower-revision configure SQL corrupted unsupported set: got rev=%d servers=%v, want rev=%d servers=%v", afterRev, afterServers, curRev, curServers)
		}
		rowsEmpty, err := q.AdvanceInstanceCapabilitySync(ctx, sqlc.AdvanceInstanceCapabilitySyncParams{
			TenantID: w.tenantA, ID: legacyDirectInstID, McpGatewayUnsupportedServers: []string{}, Revision: curRev + 10,
		})
		if err != nil || rowsEmpty != 1 {
			t.Fatalf("empty-set sync must advance revision: rows=%d err=%v", rowsEmpty, err)
		}
		rowsStale, err := q.AdvanceInstanceCapabilitySync(ctx, sqlc.AdvanceInstanceCapabilitySyncParams{
			TenantID: w.tenantA, ID: legacyDirectInstID, McpGatewayUnsupportedServers: []string{"stale-nonempty"}, Revision: curRev + 5,
		})
		if err != nil || rowsStale != 0 {
			t.Fatalf("stale non-empty sync after empty advance must affect 0 rows: rows=%d err=%v", rowsStale, err)
		}
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET capability_sync_revision = $1, mcp_gateway_unsupported_servers = $2 WHERE id = $3`, curRev, curServers, legacyDirectInstID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+legacyDirectInstID+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, legacyDirectInstID, "stopped")

	dualSec1 := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-restart-tok-1", "type": "env", "env_name": "MCP_RESTART_TOK_1", "value": "direct-secret-val-1",
	}, bearer(w.adminA), h)
	expect(t, dualSec1, http.StatusCreated, "")
	dualSec1ID := dualSec1.str("id")
	sec2 := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-restart-tok-2", "type": "env", "env_name": "MCP_RESTART_TOK_2", "value": "direct-secret-val-2",
	}, bearer(w.adminA), h)
	expect(t, sec2, http.StatusCreated, "")
	sec2ID := sec2.str("id")
	dualMcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "dual-header-mcp", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url":       "https://dual-header.example.com/mcp",
			"transport": "streamable_http",
			"headers": []map[string]any{
				{"name": "Authorization", "secret_id": dualSec1ID, "prefix": "Bearer "},
				{"name": "X-Org-Key", "secret_id": sec2ID},
			},
		},
	}, bearer(w.adminA), h)
	expect(t, dualMcp, http.StatusCreated, "")
	dualMcpID := dualMcp.str("id")

	f.rt.activity.Store(&busy)
	expect(t, c.do(http.MethodPost, "/instances/"+legacyDirectInstID+":start", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, legacyDirectInstID, "running")
	dualInstID := legacyDirectInstID

	expect(t, c.do(http.MethodPatch, "/secrets/"+sec2ID, map[string]any{"description": "metadata-only-edit"}, bearer(w.adminA), h), http.StatusOK, "")
	beforeDescPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+dualMcpID, map[string]any{"description": "sync-after-secret-desc"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforeDescPush)
	if markerFor(dualInstID) {
		t.Fatalf("updating only a secret's description must NOT mark capability_restart_required_at")
	}
	var vBefore, vAfter, vRestored int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT value_version FROM secrets WHERE tenant_id = $1 AND id = $2`, w.tenantA, sec2ID).Scan(&vBefore); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SAVEPOINT test_secret_bump`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE secrets SET value_enc = value_enc || '\x00'::bytea WHERE tenant_id = $1 AND id = $2`, w.tenantA, sec2ID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT value_version FROM secrets WHERE tenant_id = $1 AND id = $2`, w.tenantA, sec2ID).Scan(&vAfter); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT test_secret_bump`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT value_version FROM secrets WHERE tenant_id = $1 AND id = $2`, w.tenantA, sec2ID).Scan(&vRestored)
	}); err != nil {
		t.Fatal(err)
	}
	if vAfter != vBefore+1 {
		t.Fatalf("old-replica UPDATE of secrets.value_enc must bump value_version via trigger: before=%d after=%d", vBefore, vAfter)
	}
	if vRestored != vBefore {
		t.Fatalf("savepoint rollback must restore value_version to baseline: before=%d restored=%d", vBefore, vRestored)
	}

	beforePartialPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+dualMcpID, map[string]any{
		"delivery_mode": "direct",
		"remote": map[string]any{
			"url":       "https://dual-header.example.com/mcp",
			"transport": "streamable_http",
			"headers": []map[string]any{
				{"name": "Authorization", "secret_id": dualSec1ID, "prefix": "Bearer "},
			},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforePartialPush)
	if !markerFor(dualInstID) {
		t.Fatalf("removing one of two secret headers on a direct MCP must mark capability_restart_required_at")
	}
}

func TestMCPCapabilitySyncOnNodelessSandbox(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	rt.mcpGateway.Store(true)
	idle := runtimeagent.Activity{Known: true}
	rt.activity.Store(&idle)

	platform := &fakeSandboxPlatform{
		t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr,
		dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{},
	}
	lp.built.Lifecycle.Sandboxes.ReplaceFixtureDriver("opensandbox", platform)
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})

	tgt := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "osb-mcp", "type": "sandbox",
		"sandbox": map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 2},
	}, bearer(w.adminA), h)
	expect(t, tgt, http.StatusCreated, "")
	targetID := tgt.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	sec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "sb-mcp-tok", "type": "env", "env_name": "SB_MCP_TOK", "value": "sandbox-direct-secret",
	}, bearer(w.adminA), h)
	expect(t, sec, http.StatusCreated, "")
	secID := sec.str("id")
	mcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "sb-switchable", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url": "https://sb-mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h)
	expect(t, mcp, http.StatusCreated, "")
	mcpID := mcp.str("id")

	inst := c.do(http.MethodPost, "/instances", map[string]any{"name": "sb-mcp-inst", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, inst, http.StatusAccepted, "")
	instID := instOf(inst)["id"].(string)
	running := lp.waitState(t, instID, "running")
	if running.str("target_id") != targetID || running.str("node_id") != "" {
		t.Fatalf("expected nodeless sandbox placement, got %v", running.body)
	}
	if !lp.hub.Connected(instID) {
		t.Fatal("nodeless sandbox instance must be connected over instance tunnel")
	}

	rt.capsRestart.Store(true)
	beforePushes := rt.pushes.Load()
	beforeConfigs := rt.configs.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+mcpID, map[string]any{
		"remote": map[string]any{
			"url": "https://sb-mcp.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "unfenced nodeless sandbox receives capability hot-sync", func() bool {
		return rt.pushes.Load() > beforePushes
	})
	eventually(t, "unfenced nodeless sandbox marks capability_restart_required_at without auto-restart", func() bool {
		g := c.do(http.MethodGet, "/instances/"+instID, nil, bearer(w.adminA), h)
		return g.status == http.StatusOK && g.str("capability_restart_required_at") != ""
	})
	if auditCount(t, "restartInstanceForCapabilityChange", instID, "success") != 0 || rt.configs.Load() != beforeConfigs {
		t.Fatalf("non-generation-fenced sandbox must NOT auto-restart (audits=%d configs=%d->%d)",
			auditCount(t, "restartInstanceForCapabilityChange", instID, "success"), beforeConfigs, rt.configs.Load())
	}

	platform.mu.Lock()
	platform.stopGenerationFenced = true
	platform.mu.Unlock()
	beforePushes2 := rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "trigger-fenced-restart"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "fenced nodeless sandbox receives second capability hot-sync", func() bool {
		return rt.pushes.Load() > beforePushes2
	})
	eventually(t, "fenced nodeless sandbox auto-restarts to purge direct credentials", func() bool {
		return auditCount(t, "restartInstanceForCapabilityChange", instID, "success") == 1 &&
			rt.configs.Load() > beforeConfigs
	})
	rt.capsRestart.Store(false)
	lp.waitState(t, instID, "running")
	cfg := rt.lastConfig()
	rawCfg, _ := json.Marshal(cfg)
	if strings.Contains(string(rawCfg), "sandbox-direct-secret") {
		t.Fatalf("gateway MCP secret leaked into nodeless sandbox config after restart!")
	}
}

func TestMCPCapabilityAutoRestartConditionalDrain(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
		cfg.Lifecycle.Workers = 16
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	f.rt.mcpGateway.Store(true)
	idle := runtimeagent.Activity{Known: true}
	busy := runtimeagent.Activity{Known: true, ActiveRuns: 1}
	f.rt.activity.Store(&idle)

	sec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "cond-drain-token", "type": "env", "env_name": "COND_DRAIN_TOK", "value": "cond-drain-secret",
	}, bearer(w.adminA), h)
	expect(t, sec, http.StatusCreated, "")
	secID := sec.str("id")

	mcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "cond-drain-mcp", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url": "https://cond-drain.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h)
	expect(t, mcp, http.StatusCreated, "")
	mcpID := mcp.str("id")

	inst := c.do(http.MethodPost, "/instances", map[string]any{"name": "cond-drain-inst", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, inst, http.StatusAccepted, "")
	instID := instOf(inst)["id"].(string)
	lp.waitState(t, instID, "running")

	markerFor := func() bool {
		g := c.do(http.MethodGet, "/instances/"+instID, nil, bearer(w.memberA), h)
		expect(t, g, http.StatusOK, "")
		return g.str("capability_restart_required_at") != ""
	}
	auditCount := func() int {
		a := c.do(http.MethodGet, "/audit-logs?action=restartInstanceForCapabilityChange&resource_id="+instID, nil, bearer(w.adminA), h)
		expect(t, a, http.StatusOK, "")
		return len(a.body["items"].([]any))
	}
	waitSync := func(prevPush int32) {
		t.Helper()
		eventually(t, "capability_sync job settled", func() bool {
			if f.rt.pushes.Load() <= prevPush {
				return false
			}
			var pending int
			if err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND state NOT IN ('completed', 'discarded', 'cancelled')`, w.tenantA).Scan(&pending)
			}); err != nil {
				t.Fatal(err)
			}
			return pending == 0
		})
	}

	f.rt.capsRestart.Store(true)
	f.rt.mu.Lock()
	f.rt.onDrain = func(string) { f.rt.activity.Store(&busy) }
	f.rt.mu.Unlock()
	beforePush := f.rt.pushes.Load()
	beforeConfigs := f.rt.configs.Load()
	beforeUndrains := f.rt.undrains.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+mcpID, map[string]any{
		"remote": map[string]any{
			"url": "https://cond-drain.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	waitSync(beforePush)
	if f.rt.undrains.Load() <= beforeUndrains {
		t.Fatalf("expected DELETE /v1/drain to release gate when turn started before drain settled")
	}
	if f.rt.draining.Load() {
		t.Fatalf("runtime must not remain drained after deferred restart")
	}
	if auditCount() != 0 || f.rt.configs.Load() != beforeConfigs {
		t.Fatalf("must not stop/restart instance when active turn raced conditional drain (audits=%d configs=%d)", auditCount(), f.rt.configs.Load())
	}
	if !markerFor() {
		t.Fatalf("capability_restart_required_at must be retained after deferred restart")
	}

	f.rt.mu.Lock()
	f.rt.onDrain = nil
	f.rt.mu.Unlock()
	f.rt.activity.Store(&idle)
	f.rt.drainFails.Store(true)
	beforePush2 := f.rt.pushes.Load()
	beforeUndrains2 := f.rt.undrains.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "drain-fail-check"}, bearer(w.adminA), h), http.StatusOK, "")
	waitSync(beforePush2)
	if f.rt.undrains.Load() <= beforeUndrains2 || f.rt.draining.Load() {
		t.Fatalf("drain failure must release gate via DELETE /v1/drain")
	}
	if auditCount() != 0 || !markerFor() {
		t.Fatalf("drain failure must defer auto-restart and retain marker")
	}

	f.rt.drainFails.Store(false)
	f.rt.noUndrain.Store(true)
	beforePush3 := f.rt.pushes.Load()
	beforeEvents := len(f.rt.eventSnapshot())
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "no-undrain-check"}, bearer(w.adminA), h), http.StatusOK, "")
	waitSync(beforePush3)
	for _, ev := range f.rt.eventSnapshot()[beforeEvents:] {
		if ev == "drain" {
			t.Fatalf("runtime without undrain capability must not be drained for capability auto-restart")
		}
	}
	if auditCount() != 0 || !markerFor() {
		t.Fatalf("runtime without undrain capability must defer auto-restart and retain marker")
	}

	f.rt.noUndrain.Store(false)
	f.rt.activity.Store(&idle)
	ddlConn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ddlConn.Close(context.Background()) }()
	if _, err := ddlConn.Exec(ctx, `
		CREATE OR REPLACE FUNCTION og_test_fail_restart_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.instance_id = '`+instID+`' AND NEW.type = 'restart' THEN
				RAISE EXCEPTION 'injected deferred commit failure' USING ERRCODE = 'integrity_constraint_violation';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER og_test_fail_restart_commit_trg
		AFTER INSERT ON operations
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION og_test_fail_restart_commit();
	`); err != nil {
		t.Fatal(err)
	}
	dropDeferredTrigger := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, cerr := pgx.Connect(cctx, dbURL)
		if cerr != nil {
			return
		}
		defer func() { _ = conn.Close(cctx) }()
		_, _ = conn.Exec(cctx, `
			DROP TRIGGER IF EXISTS og_test_fail_restart_commit_trg ON operations;
			DROP FUNCTION IF EXISTS og_test_fail_restart_commit();
		`)
	}
	t.Cleanup(dropDeferredTrigger)

	beforeRollbackUndrains := f.rt.undrains.Load()
	beforeRollbackPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "deferred-commit-rollback"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "deferred commit rollback releases drain gate", func() bool {
		return f.rt.pushes.Load() > beforeRollbackPush && f.rt.undrains.Load() > beforeRollbackUndrains && !f.rt.draining.Load()
	})
	f.rt.activity.Store(&busy)
	dropDeferredTrigger()
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE river_job SET state = 'cancelled', finalized_at = now() WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND state IN ('retryable', 'scheduled')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	waitSync(beforeRollbackPush)
	if instState := c.do(http.MethodGet, "/instances/"+instID, nil, bearer(w.memberA), h); instState.str("state") != "running" {
		t.Fatalf("after commit rollback instance must stay running, got %v", instState.body)
	}
	if f.rt.draining.Load() {
		t.Fatalf("after confirmed commit rollback runtime must not remain drained")
	}
	if auditCount() != 0 {
		t.Fatalf("after commit rollback restart audit count = %d, want 0", auditCount())
	}

	f.rt.activity.Store(&idle)
	f.rt.capsRestart.Store(true)
	f.rt.undrainFailures.Store(1)
	var undrainCalls503 atomic.Int32
	allowSecondDelete := make(chan struct{})
	var allowSecondDeleteOnce sync.Once
	f.rt.mu.Lock()
	f.rt.onDrain = func(string) { f.rt.activity.Store(&busy) }
	f.rt.onUndrainEntry = func(string) {
		if undrainCalls503.Add(1) >= 2 {
			select {
			case <-allowSecondDelete:
			case <-time.After(10 * time.Second):
			}
		}
	}
	f.rt.mu.Unlock()
	t.Cleanup(func() {
		allowSecondDeleteOnce.Do(func() { close(allowSecondDelete) })
		f.rt.mu.Lock()
		f.rt.onUndrainEntry = nil
		f.rt.mu.Unlock()
	})
	before503Push := f.rt.pushes.Load()
	before503Undrains := f.rt.undrains.Load()
	traceStart503 := len(f.rt.drainTraceSnapshot())
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "undrain-503-retry"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "first scoped DELETE returns 503 and retry worker parks at barrier", func() bool {
		if f.rt.pushes.Load() <= before503Push || undrainCalls503.Load() < 2 {
			return false
		}
		for _, entry := range f.rt.drainTraceSnapshot()[traceStart503:] {
			if strings.HasPrefix(entry, "undrain_503:") {
				return true
			}
		}
		return false
	})
	f.rt.mu.Lock()
	f.rt.onDrain = nil
	f.rt.mu.Unlock()
	f.rt.capsRestart.Store(false)
	beforeClearPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{
		"delivery_mode": "direct",
		"remote": map[string]any{
			"url": "https://cond-drain.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "marker cleared to false while retry DELETE is still held at barrier", func() bool {
		return !markerFor()
	})
	if !f.rt.draining.Load() {
		t.Fatalf("expected draining=true BEFORE releasing retry DELETE barrier (retry completed prematurely)")
	}
	if auditCount() != 0 {
		t.Fatalf("expected 0 restart audits while retry DELETE is blocked, got %d", auditCount())
	}
	allowSecondDeleteOnce.Do(func() { close(allowSecondDelete) })
	f.rt.mu.Lock()
	f.rt.onUndrainEntry = nil
	f.rt.mu.Unlock()
	waitSync(beforeClearPush)
	var failedHolder, releasedHolder string
	eventually(t, "durable capability_drain_release retries failed scoped undrain and clears gate", func() bool {
		if markerFor() || f.rt.draining.Load() || f.rt.undrains.Load() <= before503Undrains {
			return false
		}
		for _, entry := range f.rt.drainTraceSnapshot()[traceStart503:] {
			if h, ok := strings.CutPrefix(entry, "undrain_503:"); ok && failedHolder == "" {
				failedHolder = h
			}
			if h, ok := strings.CutPrefix(entry, "undrain:"); ok && releasedHolder == "" {
				releasedHolder = h
			}
		}
		if failedHolder == "" {
			return false
		}
		var completed int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1 AND state = 'completed'`, failedHolder).Scan(&completed)
		})
		return completed == 1
	})
	if auditCount() != 0 {
		t.Fatalf("undrain-503 recovery must not restart instance, got audits=%d", auditCount())
	}
	if failedHolder == "" || failedHolder != releasedHolder {
		t.Fatalf("capability_drain_release must retry the exact original holder: failed=%q released=%q trace=%v",
			failedHolder, releasedHolder, f.rt.drainTraceSnapshot()[traceStart503:])
	}

	if _, err := ddlConn.Exec(ctx, `
		CREATE OR REPLACE FUNCTION og_test_reject_drain_release_job() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.kind = 'capability_drain_release' THEN
				RAISE EXCEPTION 'injected river_job enqueue failure' USING ERRCODE = 'integrity_constraint_violation';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER og_test_reject_drain_release_job_trg
		BEFORE INSERT ON river_job
		FOR EACH ROW EXECUTE FUNCTION og_test_reject_drain_release_job();
	`); err != nil {
		t.Fatal(err)
	}
	dropRejectReleaseTrigger := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		conn, cerr := pgx.Connect(cctx, dbURL)
		if cerr != nil {
			return
		}
		defer func() { _ = conn.Close(cctx) }()
		_, _ = conn.Exec(cctx, `
			DROP TRIGGER IF EXISTS og_test_reject_drain_release_job_trg ON river_job;
			DROP FUNCTION IF EXISTS og_test_reject_drain_release_job();
		`)
	}
	t.Cleanup(dropRejectReleaseTrigger)

	f.rt.activity.Store(&idle)
	f.rt.capsRestart.Store(true)
	f.rt.undrainFailures.Store(1)
	f.rt.mu.Lock()
	f.rt.onDrain = func(string) { f.rt.activity.Store(&busy) }
	f.rt.mu.Unlock()
	beforeDualFailPush := f.rt.pushes.Load()
	beforeDualFailUndrains := f.rt.undrains.Load()
	traceStartDualFail := len(f.rt.drainTraceSnapshot())
	expect(t, c.do(http.MethodPatch, "/mcp-proxy/servers/"+mcpID, map[string]any{
		"remote": map[string]any{
			"url": "https://cond-drain.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	var persistedHolder string
	eventually(t, "503 + enqueue failure persists releasing holder in capability_drain_holders", func() bool {
		if f.rt.pushes.Load() <= beforeDualFailPush {
			return false
		}
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_ = tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2 AND release_requested_at IS NOT NULL LIMIT 1`, w.tenantA, instID).Scan(&persistedHolder)
			return nil
		})
		if persistedHolder == "" || !f.rt.draining.Load() {
			return false
		}
		seen503 := false
		for _, entry := range f.rt.drainTraceSnapshot()[traceStartDualFail:] {
			if entry == "undrain_503:"+persistedHolder {
				seen503 = true
				break
			}
		}
		if !seen503 {
			return false
		}
		var failedSync int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND state IN ('retryable', 'scheduled')`, w.tenantA).Scan(&failedSync)
		})
		return failedSync > 0
	})
	var newReleaseJobs int
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1`, persistedHolder).Scan(&newReleaseJobs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE river_job SET state = 'cancelled', finalized_at = now() WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND state IN ('retryable', 'scheduled')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if newReleaseJobs != 0 {
		t.Fatalf("expected 0 release jobs while enqueue rejected, got %d", newReleaseJobs)
	}
	dropRejectReleaseTrigger()
	f.rt.mu.Lock()
	f.rt.onDrain = nil
	f.rt.mu.Unlock()
	f.rt.failCapabilities.Store(true)
	t.Cleanup(func() { f.rt.failCapabilities.Store(false) })
	beforeFailCapsPushes := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "recover-while-caps-503"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "persisted holder recovered and released even while PUT /v1/capabilities keeps returning 503", func() bool {
		var remaining, completed int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, w.tenantA, instID).Scan(&remaining)
		})
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1 AND state = 'completed'`, persistedHolder).Scan(&completed)
		})
		return !f.rt.draining.Load() && f.rt.undrains.Load() > beforeDualFailUndrains && remaining == 0 && completed == 1
	})
	if f.rt.pushes.Load() != beforeFailCapsPushes {
		t.Fatalf("expected PUT /v1/capabilities to remain failing (pushes=%d want %d) while holder recovered", f.rt.pushes.Load(), beforeFailCapsPushes)
	}
	if auditCount() != 0 {
		t.Fatalf("503+enqueue-failure recovery must not restart instance, got audits=%d", auditCount())
	}
	foundPersistedRelease := false
	for _, entry := range f.rt.drainTraceSnapshot()[traceStartDualFail:] {
		if entry == "undrain:"+persistedHolder {
			foundPersistedRelease = true
		}
	}
	if !foundPersistedRelease {
		t.Fatalf("expected recovery to release exact persisted holder %q, trace=%v", persistedHolder, f.rt.drainTraceSnapshot()[traceStartDualFail:])
	}
	f.rt.failCapabilities.Store(false)
	f.rt.capsRestart.Store(false)
	beforeDualFailRecoverPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{
		"delivery_mode": "direct",
		"remote": map[string]any{
			"url": "https://cond-drain.example.com/mcp", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
		},
	}, bearer(w.adminA), h), http.StatusOK, "")
	waitSync(beforeDualFailRecoverPush)
	eventually(t, "marker cleared after restoring PUT /v1/capabilities and switching back to direct", func() bool {
		return !markerFor() && !f.rt.draining.Load()
	})

	var runOpID string
	if err := lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		runOpID = row.EnvironmentIDRunOpID.String
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inFlightCommitHolder := "cap:" + runOpID + ":" + ids.New(ids.Operation)
	inFlightCommitOpID := ids.New(ids.Operation)
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.InsertCapabilityDrainHolder(ctx, sqlc.InsertCapabilityDrainHolderParams{
			Holder: inFlightCommitHolder, TenantID: w.tenantA, InstanceID: instID, RunOpID: runOpID,
		})
	}); err != nil {
		t.Fatal(err)
	}
	f.rt.mu.Lock()
	if f.rt.drainHolders == nil {
		f.rt.drainHolders = map[string]struct{}{}
	}
	f.rt.drainHolders[inFlightCommitHolder] = struct{}{}
	f.rt.draining.Store(true)
	f.rt.mu.Unlock()
	lockHeld := make(chan struct{})
	commitDone := make(chan error, 1)
	go func() {
		commitDone <- lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: w.tenantA, ID: instID}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, created_at, finished_at)
				VALUES ($1, $2, $3, $4, 'restart', 'succeeded', 'done', 'system', now(), now())
			`, inFlightCommitOpID, w.tenantA, w.p1, instID); err != nil {
				return err
			}
			close(lockHeld)
			time.Sleep(400 * time.Millisecond)
			return nil
		})
	}()
	select {
	case <-lockHeld:
	case err := <-commitDone:
		t.Fatalf("in-flight commit helper exited before holding lock: %v", err)
	}
	beforeInFlightUndrains := f.rt.undrains.Load()
	if err := lp.built.Lifecycle.Queue.EnqueueCapabilityDrainRelease(ctx, lifecycle.CapabilityDrainReleaseArgs{
		TenantID: w.tenantA, InstanceID: instID, RunOpID: runOpID, Holder: inFlightCommitHolder, RestartOpID: inFlightCommitOpID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	eventually(t, "capability_drain_release waits for in-flight commit and reaches state=completed without undrain", func() bool {
		var completed int
		if err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1 AND state = 'completed'`, inFlightCommitHolder).Scan(&completed)
		}); err != nil {
			t.Fatal(err)
		}
		return completed == 1
	})
	if !f.rt.draining.Load() || f.rt.undrains.Load() != beforeInFlightUndrains {
		t.Fatalf("in-flight commit reconciliation must NOT release holder after commit persisted: draining=%v undrains=%d/%d",
			f.rt.draining.Load(), f.rt.undrains.Load(), beforeInFlightUndrains)
	}
	f.rt.mu.Lock()
	delete(f.rt.drainHolders, inFlightCommitHolder)
	f.rt.draining.Store(false)
	f.rt.mu.Unlock()

	inFlightRollbackHolder := "cap:" + runOpID + ":" + ids.New(ids.Operation)
	inFlightRollbackOpID := ids.New(ids.Operation)
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.InsertCapabilityDrainHolder(ctx, sqlc.InsertCapabilityDrainHolderParams{
			Holder: inFlightRollbackHolder, TenantID: w.tenantA, InstanceID: instID, RunOpID: runOpID,
		})
	}); err != nil {
		t.Fatal(err)
	}
	f.rt.mu.Lock()
	f.rt.drainHolders[inFlightRollbackHolder] = struct{}{}
	f.rt.draining.Store(true)
	f.rt.mu.Unlock()
	rbLockHeld := make(chan struct{})
	rbDone := make(chan error, 1)
	go func() {
		rbDone <- lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: w.tenantA, ID: instID}); err != nil {
				return err
			}
			close(rbLockHeld)
			time.Sleep(400 * time.Millisecond)
			return io.ErrUnexpectedEOF
		})
	}()
	select {
	case <-rbLockHeld:
	case err := <-rbDone:
		t.Fatalf("in-flight rollback helper exited before holding lock: %v", err)
	}
	beforeRbUndrains := f.rt.undrains.Load()
	if err := lp.built.Lifecycle.Queue.EnqueueCapabilityDrainRelease(ctx, lifecycle.CapabilityDrainReleaseArgs{
		TenantID: w.tenantA, InstanceID: instID, RunOpID: runOpID, Holder: inFlightRollbackHolder, RestartOpID: inFlightRollbackOpID,
	}); err != nil {
		t.Fatal(err)
	}
	<-rbDone
	eventually(t, "capability_drain_release after rolled-back commit reaches state=completed and releases holder", func() bool {
		var completed int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1 AND state = 'completed'`, inFlightRollbackHolder).Scan(&completed)
		})
		return completed == 1 && !f.rt.draining.Load() && f.rt.undrains.Load() > beforeRbUndrains
	})

	f.rt.capsRestart.Store(true)
	var enteredDrain atomic.Int32
	barrier := make(chan struct{})
	var barrierOnce sync.Once
	undrainHeldDone := make(chan struct{})
	var undrainHeldOnce sync.Once
	var seenDrainMu sync.Mutex
	seenDrainHolders := map[string]struct{}{}
	f.rt.mu.Lock()
	f.rt.onDrain = func(holder string) {
		seenDrainMu.Lock()
		_, repeated := seenDrainHolders[holder]
		if holder != "" {
			seenDrainHolders[holder] = struct{}{}
		}
		seenDrainMu.Unlock()
		if holder == "" || repeated {
			select {
			case <-undrainHeldDone:
			case <-time.After(5 * time.Second):
			}
			return
		}
		if enteredDrain.Add(1) == 2 {
			barrierOnce.Do(func() { close(barrier) })
		} else {
			select {
			case <-barrier:
			case <-time.After(5 * time.Second):
			}
		}
	}
	f.rt.mu.Unlock()
	t.Cleanup(func() {
		f.rt.mu.Lock()
		f.rt.onDrain = nil
		f.rt.onUndrainEntry = nil
		f.rt.onUndrainHeld = nil
		f.rt.mu.Unlock()
		barrierOnce.Do(func() { close(barrier) })
		undrainHeldOnce.Do(func() { close(undrainHeldDone) })
	})
	f.rt.activity.Store(&idle)
	f.rt.drainingAtStop.Store(false)
	var restartCommittedBeforeUndrainEntry atomic.Bool
	f.rt.mu.Lock()
	f.rt.onUndrainEntry = func(holder string) {
		if holder == "" {
			return
		}
		var state string
		_ = lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			instRow, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
			if err == nil {
				state = instRow.State
			}
			return err
		})
		if state == "restarting" {
			restartCommittedBeforeUndrainEntry.Store(true)
		}
	}
	f.rt.onUndrainHeld = func(_ string) {
		undrainHeldOnce.Do(func() { close(undrainHeldDone) })
	}
	f.rt.mu.Unlock()
	traceStartDual := len(f.rt.drainTraceSnapshot())
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := lp.built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, w.tenantA, instID); err != nil {
			return err
		}
		return lp.built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, w.tenantA, instID)
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "dual concurrent capability sync triggers single clean auto-restart", func() bool {
		return auditCount() == 1 && f.rt.configs.Load() > beforeConfigs
	})
	f.rt.mu.Lock()
	f.rt.onDrain = nil
	f.rt.onUndrainEntry = nil
	f.rt.onUndrainHeld = nil
	f.rt.mu.Unlock()
	f.rt.capsRestart.Store(false)
	lp.waitState(t, instID, "running")
	eventually(t, "restart marker cleared after concurrent auto-restart", func() bool { return !markerFor() })
	trace := f.rt.drainTraceSnapshot()[traceStartDual:]
	scopedDrains := map[string]int{}
	undrainHeldIdx := -1
	undrainHeldHolder := ""
	firstDrainIdx := -1
	nodeStopIdx := -1
	configIdx := -1
	for i, ev := range trace {
		switch {
		case strings.HasPrefix(ev, "drain:"):
			if firstDrainIdx == -1 {
				firstDrainIdx = i
			}
			if h := strings.TrimPrefix(ev, "drain:"); h != "" {
				if _, seen := scopedDrains[h]; !seen {
					scopedDrains[h] = i
				}
			}
		case strings.HasPrefix(ev, "undrain_held:"):
			if undrainHeldIdx == -1 {
				undrainHeldIdx = i
				undrainHeldHolder = strings.TrimPrefix(ev, "undrain_held:")
			}
		case strings.HasPrefix(ev, "undrain:"):
			if firstDrainIdx != -1 && configIdx == -1 {
				t.Fatalf("concurrent losing sync worker released active restart drain gate before reboot: trace=%v", trace)
			}
		case ev == "node_stop":
			if nodeStopIdx == -1 {
				nodeStopIdx = i
			}
		case ev == "config":
			if configIdx == -1 {
				configIdx = i
			}
		}
	}
	if len(scopedDrains) < 2 {
		t.Fatalf("expected 2 distinct scoped drain holders from dual sync workers, got %v in trace=%v", scopedDrains, trace)
	}
	if undrainHeldIdx == -1 || nodeStopIdx == -1 || configIdx == -1 {
		t.Fatalf("incomplete dual-worker trace (undrain_held=%d node_stop=%d config=%d): trace=%v", undrainHeldIdx, nodeStopIdx, configIdx, trace)
	}
	if _, ok := scopedDrains[undrainHeldHolder]; !ok {
		t.Fatalf("undrain_held holder %q not in drained holders %v: trace=%v", undrainHeldHolder, scopedDrains, trace)
	}
	if undrainHeldIdx <= scopedDrains[undrainHeldHolder] || undrainHeldIdx >= nodeStopIdx || nodeStopIdx >= configIdx {
		t.Fatalf("expected scoped drain -> undrain_held -> node_stop -> config ordering: trace=%v", trace)
	}
	if !f.rt.drainingAtStop.Load() {
		t.Fatalf("runtime drain gate MUST be closed when node_stop fires: trace=%v", trace)
	}
	if !restartCommittedBeforeUndrainEntry.Load() {
		t.Fatalf("expected winning restart commit (state=restarting) BEFORE losing worker DELETE mutated holders: trace=%v", trace)
	}

	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, w.tenantA, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var oldRunOpID string
	if err := lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		oldRunOpID = row.EnvironmentIDRunOpID.String
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.rt.activity.Store(&idle)
	f.rt.capsRestart.Store(true)
	staleSyncPaused := make(chan struct{})
	resumeStaleSync := make(chan struct{})
	var pauseOnce, resumeOnce sync.Once
	f.rt.mu.Lock()
	f.rt.onAfterCapsPush = func() {
		pauseOnce.Do(func() {
			close(staleSyncPaused)
			select {
			case <-resumeStaleSync:
			case <-time.After(15 * time.Second):
			}
		})
	}
	f.rt.mu.Unlock()
	t.Cleanup(func() {
		resumeOnce.Do(func() { close(resumeStaleSync) })
		f.rt.mu.Lock()
		f.rt.onAfterCapsPush = nil
		f.rt.mu.Unlock()
	})
	traceStartStaleRound := len(f.rt.drainTraceSnapshot())
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "stale-round-drain-fence"}, bearer(w.adminA), h), http.StatusOK, "")
	select {
	case <-staleSyncPaused:
	case <-time.After(10 * time.Second):
		t.Fatal("stale capability sync did not reach post-PUT pause hook")
	}
	f.rt.mu.Lock()
	f.rt.onAfterCapsPush = nil
	f.rt.mu.Unlock()
	f.rt.capsRestart.Store(false)
	beforeManualRestartConfigs := f.rt.configs.Load()
	expect(t, c.do(http.MethodPost, "/instances/"+instID+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	var newRunOpID string
	eventually(t, "normal restart enters new run_op_id and is ready", func() bool {
		if f.rt.configs.Load() <= beforeManualRestartConfigs {
			return false
		}
		var state, curRun string
		_ = lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
			if err != nil {
				return err
			}
			state, curRun = row.State, row.EnvironmentIDRunOpID.String
			return nil
		})
		if state == "running" && curRun != "" && curRun != oldRunOpID {
			newRunOpID = curRun
			return true
		}
		return false
	})
	resumeOnce.Do(func() { close(resumeStaleSync) })
	eventually(t, "stale round drain rejected by Runtime run_op_id fence and holder cleaned", func() bool {
		seenStale := false
		for _, entry := range f.rt.drainTraceSnapshot()[traceStartStaleRound:] {
			if strings.HasPrefix(entry, "drain_stale:cap:"+oldRunOpID+":") {
				seenStale = true
				break
			}
		}
		if !seenStale {
			return false
		}
		var remaining int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, w.tenantA, instID).Scan(&remaining)
		})
		return remaining == 0
	})
	if f.rt.draining.Load() {
		t.Fatalf("new instance round %s must remain undrained (accepting turns) after stale round %s drain attempt; trace=%v",
			newRunOpID, oldRunOpID, f.rt.drainTraceSnapshot()[traceStartStaleRound:])
	}
	var staleReleaseJobs int
	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'run_op_id' = $1 AND args->>'holder' LIKE $2`,
			oldRunOpID, "cap:"+oldRunOpID+":%").Scan(&staleReleaseJobs)
	}); err != nil {
		t.Fatal(err)
	}
	if staleReleaseJobs != 0 {
		t.Fatalf("stale round drain refused by Runtime must not leave/enqueue release jobs for %s, got %d", oldRunOpID, staleReleaseJobs)
	}

	f.rt.activity.Store(&idle)
	f.rt.capsRestart.Store(true)
	f.rt.undrainFailures.Store(2)
	var rolloutUndrainCalls atomic.Int32
	allowRolloutRetry := make(chan struct{})
	var allowRolloutRetryOnce sync.Once
	f.rt.mu.Lock()
	f.rt.onDrain = func(string) { f.rt.activity.Store(&busy) }
	f.rt.onUndrainEntry = func(string) {
		if rolloutUndrainCalls.Add(1) == 2 {
			select {
			case <-allowRolloutRetry:
			case <-time.After(10 * time.Second):
			}
		}
	}
	f.rt.mu.Unlock()
	t.Cleanup(func() {
		allowRolloutRetryOnce.Do(func() { close(allowRolloutRetry) })
		f.rt.mu.Lock()
		f.rt.onDrain = nil
		f.rt.onUndrainEntry = nil
		f.rt.mu.Unlock()
		_, _ = service.SetEnvironmentIDRollout(context.Background(), lp.built.DB, audit.NewRecorder(clock.Real{}), domain.EnvironmentIDRolloutPending, "test-cleanup")
	})
	traceStartRollout := len(f.rt.drainTraceSnapshot())
	beforeRolloutUndrains := f.rt.undrains.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "rollout-live-drain-holder"}, bearer(w.adminA), h), http.StatusOK, "")
	var rolloutHolder string
	eventually(t, "rollout test drain holder fails first DELETE (503) and retry worker parks at barrier", func() bool {
		if rolloutUndrainCalls.Load() < 2 {
			return false
		}
		for _, entry := range f.rt.drainTraceSnapshot()[traceStartRollout:] {
			if h, ok := strings.CutPrefix(entry, "undrain_503:"); ok {
				rolloutHolder = h
				return true
			}
		}
		return false
	})
	rolloutRes, err := service.SetEnvironmentIDRollout(ctx, lp.built.DB, audit.NewRecorder(clock.Real{}), domain.EnvironmentIDRolloutComplete, "test-rollout")
	if err != nil {
		t.Fatalf("SetEnvironmentIDRollout(complete): %v", err)
	}
	if rolloutRes.After != domain.EnvironmentIDRolloutComplete {
		t.Fatalf("unexpected rollout result: %+v", rolloutRes)
	}
	var envRunAfterRollout, deliveredRunAfterRollout string
	if err := lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		envRunAfterRollout = row.EnvironmentIDRunOpID.String
		deliveredRunAfterRollout = row.DeliveredDirectMcpRunOpID.String
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(envRunAfterRollout, string(ids.EnvironmentRun)+"_") || deliveredRunAfterRollout != newRunOpID {
		t.Fatalf("expected rollout to set erun_* while preserving delivered_direct_mcp_run_op_id=%q, got env=%q delivered=%q",
			newRunOpID, envRunAfterRollout, deliveredRunAfterRollout)
	}
	allowRolloutRetryOnce.Do(func() { close(allowRolloutRetry) })
	eventually(t, "rollout does not strand live drain holder: post-rollout retry opens gate and completes", func() bool {
		var remaining, completed int
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, w.tenantA, instID).Scan(&remaining)
		})
		_ = lp.built.DB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'capability_drain_release' AND args->>'holder' = $1 AND state = 'completed'`, rolloutHolder).Scan(&completed)
		})
		return rolloutUndrainCalls.Load() >= 3 && !f.rt.draining.Load() && f.rt.undrains.Load() > beforeRolloutUndrains && remaining == 0 && completed == 1
	})
	f.rt.mu.Lock()
	f.rt.onUndrainEntry = nil
	f.rt.mu.Unlock()
	foundRolloutUndrain := false
	for _, entry := range f.rt.drainTraceSnapshot()[traceStartRollout:] {
		if entry == "undrain:"+rolloutHolder {
			foundRolloutUndrain = true
		}
	}
	if !foundRolloutUndrain {
		t.Fatalf("expected DELETE /v1/drain to reach Runtime for %q after rollout, trace=%v", rolloutHolder, f.rt.drainTraceSnapshot()[traceStartRollout:])
	}

	f.rt.activity.Store(&idle)
	f.rt.mu.Lock()
	f.rt.onDrain = func(string) { f.rt.activity.Store(&busy) }
	f.rt.mu.Unlock()
	traceStartPostRollout := len(f.rt.drainTraceSnapshot())
	beforePostRolloutUndrains := f.rt.undrains.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "post-rollout-fresh-drain"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "fresh conditional drain after rollout succeeds using op_* (not erun_*)", func() bool {
		if f.rt.draining.Load() || f.rt.undrains.Load() <= beforePostRolloutUndrains {
			return false
		}
		for _, entry := range f.rt.drainTraceSnapshot()[traceStartPostRollout:] {
			if strings.HasPrefix(entry, "drain:cap:"+newRunOpID+":") {
				return true
			}
		}
		return false
	})
	for _, entry := range f.rt.drainTraceSnapshot()[traceStartPostRollout:] {
		if strings.HasPrefix(entry, "drain_stale:") {
			t.Fatalf("fresh conditional drain after rollout must not hit 409 stale fence: trace=%v", f.rt.drainTraceSnapshot()[traceStartPostRollout:])
		}
	}

	if err := lp.built.DB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET environment_id_run_op_id = 'op_legacy_cp_restart_1' WHERE tenant_id = $1 AND id = $2`, w.tenantA, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var clearedDelivered, updatedRuntimeRun pgtype.Text
	if err := lp.built.DB.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		clearedDelivered = row.DeliveredDirectMcpRunOpID
		updatedRuntimeRun = row.RuntimeRunOpID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if clearedDelivered.Valid || !updatedRuntimeRun.Valid || updatedRuntimeRun.String != "op_legacy_cp_restart_1" {
		t.Fatalf("expected DB trigger to clear delivered_direct_mcp_run_op_id and advance runtime_run_op_id to op_legacy_cp_restart_1, got delivered=%+v runtime=%+v",
			clearedDelivered, updatedRuntimeRun)
	}
}

func TestMCPGatewayMigrationDownGuardAndRollback(t *testing.T) {
	ctx := context.Background()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	tmpDBName := "mcp_down_" + strings.ToLower(ids.New(ids.Operation)[3:15])
	adminConn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adminConn.Close(ctx) }()
	if _, err := adminConn.Exec(ctx, `CREATE DATABASE `+tmpDBName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		conn, err := pgx.Connect(cctx, dbURL)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(cctx) }()
		_, _ = conn.Exec(cctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, tmpDBName)
		_, _ = conn.Exec(cctx, `DROP DATABASE IF EXISTS `+tmpDBName)
	})
	u.Path = "/" + tmpDBName
	tmpURL := u.String()
	connCfg, err := pgx.ParseConfig(tmpURL)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDB(*connCfg)
	defer func() { _ = sqlDB.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, os.DirFS("../internal/store/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 20261206120000); err != nil {
		t.Fatalf("migrate fresh temp db up to 20261206120000: %v", err)
	}

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	gwID := ids.New(ids.MCPServer)
	dirID := ids.New(ids.MCPServer)
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, $3)`, planID, "down-plan-"+planID[4:10], "Down Plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, $3, $4)`, tntID, "down-"+tntID[4:10], "Down Test", planID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, config)
		VALUES
		  ($1, $3, 'tenant', '', 'gw-mcp', 'remote', '{"remote":"gateway_v1","remote_gateway":{"url":"https://gw.example.com/mcp","transport":"streamable_http","delivery_mode":"gateway"}}'::jsonb),
		  ($2, $3, 'tenant', '', 'direct-mcp', 'remote', '{"remote":{"url":"https://dir.example.com/mcp","transport":"streamable_http"}}'::jsonb)
	`, gwID, dirID, tntID); err != nil {
		t.Fatal(err)
	}

	if _, err := provider.Down(ctx); err == nil || !strings.Contains(err.Error(), "gateway-proxied mcp_servers") {
		t.Fatalf("goose down must refuse rollback while gateway_v1 rows exist, got err=%v", err)
	}
	var trgCount int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname = 'og_mcp_servers_guard_gateway_downgrade_trg'`).Scan(&trgCount); err != nil || trgCount != 1 {
		t.Fatalf("failed goose down must preserve downgrade trigger atomically: count=%d err=%v", trgCount, err)
	}
	if _, err := sqlDB.ExecContext(ctx, `SELECT 1 FROM mcp_proxy_requests LIMIT 1`); err != nil {
		t.Fatalf("failed goose down must preserve mcp_proxy_requests table: %v", err)
	}

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.allow_mcp_gateway_downgrade', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_servers SET config = '{"remote":{"url":"https://gw.example.com/mcp","transport":"streamable_http"}}'::jsonb WHERE id = $1`, gwID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtVerID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	holderID := "cap:op_down_guard:1"
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Down User')`, userID, "down-"+userID[4:10]+"@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'Down Project')`, projID, tntID, "down-prj-"+projID[4:10]); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001', '0.1.0', 'published')`, rtVerID, "down-"+rtVerID[4:10]); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
		VALUES ($1, $2, $3, $4, 'down-inst', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, 'img:down')
	`, instID, tntID, projID, userID, rtVerID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, release_requested_at)
		VALUES ($1, $2, $3, 'op_down_guard', now())
	`, holderID, tntID, instID); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err == nil || !strings.Contains(err.Error(), "capability_drain_holders") {
		t.Fatalf("goose down must refuse rollback while pending capability_drain_holders rows exist, got err=%v", err)
	}
	var keptHolders int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM capability_drain_holders WHERE holder = $1`, holderID).Scan(&keptHolders); err != nil || keptHolders != 1 {
		t.Fatalf("failed goose down must preserve capability_drain_holders record: count=%d err=%v", keptHolders, err)
	}

	instRealSeqID := ids.New(ids.Instance)
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, updated_at)
		VALUES ($1, $2, $3, $4, 'down-inst-real-seq', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, 'img:down', now() + interval '10 seconds')
	`, instRealSeqID, tntID, projID, userID, rtVerID); err != nil {
		t.Fatal(err)
	}
	opPreReal := ids.New(ids.Operation)
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, actor_type)
		VALUES ($1, $2, $3, $4, 'start', 'running', 'await_ensure', 1, 'user')
	`, opPreReal, tntID, projID, instRealSeqID); err != nil {
		t.Fatal(err)
	}
	var preRealSeq int64
	if err := sqlDB.QueryRowContext(ctx, `SELECT revision FROM agent_instances WHERE id = $1`, instRealSeqID).Scan(&preRealSeq); err != nil {
		t.Fatal(err)
	}
	if preRealSeq < 2 {
		t.Fatalf("expected revision bumped by trigger >= 2, got %d", preRealSeq)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE operations SET status = 'succeeded' WHERE id = $1`, opPreReal); err != nil {
		t.Fatal(err)
	}
	opPreInst1 := ids.New(ids.Operation)
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, actor_type)
		VALUES ($1, $2, $3, $4, 'start', 'running', 'await_ensure', 1, 'user')
	`, opPreInst1, tntID, projID, instID); err != nil {
		t.Fatal(err)
	}
	var preInst1Seq int64
	if err := sqlDB.QueryRowContext(ctx, `SELECT revision FROM agent_instances WHERE id = $1`, instID).Scan(&preInst1Seq); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE operations SET status = 'succeeded' WHERE id = $1`, opPreInst1); err != nil {
		t.Fatal(err)
	}
	walDir := t.TempDir()
	fakeDocker := &migNodeFakeDocker{instances: map[string]string{}}
	agentBefore := nodeagent.New(fakeDocker, "test", discard)
	agentBefore.SetStateDir(walDir)
	chBefore := make(chan *tunnelv1.AgentMessage, 16)
	agentBefore.SetSender(migNodeSink{ch: chBefore})
	agentBefore.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opPreInst1 + ".1", InstanceId: instID, TenantId: tntID, Image: "img:1",
		FenceSeq: uint64(preInst1Seq), //nolint:gosec // revision >= 2
	}}})
	agentBefore.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opPreReal + ".1", InstanceId: instRealSeqID, TenantId: tntID, Image: "img:1",
		FenceSeq: uint64(preRealSeq), //nolint:gosec // revision >= 2
	}}})
	agentBefore.Wait()

	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM capability_drain_holders WHERE holder = $1`, holderID); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("goose down after converting gateway rows and clearing drain holders failed: %v", err)
	}
	rows, err := sqlDB.QueryContext(ctx, `SELECT config FROM mcp_servers WHERE tenant_id = $1`, tntID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var decoded int
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var legacy struct {
			Remote *struct {
				URL       string `json:"url"`
				Transport string `json:"transport"`
			} `json:"remote"`
		}
		if err := json.Unmarshal(raw, &legacy); err != nil || legacy.Remote == nil || legacy.Remote.URL == "" {
			t.Fatalf("remaining mcp_servers row failed legacy f9d5b303 decode: raw=%s err=%v", string(raw), err)
		}
		decoded++
	}
	if decoded != 2 {
		t.Fatalf("expected 2 legacy-decodable mcp_servers rows after down, got %d", decoded)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE agent_instances SET environment_id_run_op_id = 'op_pre_mig_owner_1' WHERE id = $1`, instID); err != nil {
		t.Fatal(err)
	}
	ownerRole := "mig_owner_" + strings.ToLower(ids.New(ids.Operation)[3:13])
	if _, err := adminConn.Exec(ctx, `CREATE ROLE `+ownerRole+` LOGIN PASSWORD 'migownerpw' NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		conn, err := pgx.Connect(cctx, dbURL)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(cctx) }()
		_, _ = conn.Exec(cctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, tmpDBName)
		_, _ = conn.Exec(cctx, `DROP DATABASE IF EXISTS `+tmpDBName)
		_, _ = conn.Exec(cctx, `DROP ROLE IF EXISTS `+ownerRole)
	})
	if _, err := sqlDB.ExecContext(ctx, `
		DO $$
		DECLARE r record;
		BEGIN
			EXECUTE format('ALTER DATABASE %I OWNER TO %I', current_database(), '`+ownerRole+`');
			EXECUTE format('ALTER SCHEMA public OWNER TO %I', '`+ownerRole+`');
			FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER TABLE public.%I OWNER TO %I', r.tablename, '`+ownerRole+`');
			END LOOP;
			FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER SEQUENCE public.%I OWNER TO %I', r.sequencename, '`+ownerRole+`');
			END LOOP;
			FOR r IN SELECT oid::regprocedure AS sig FROM pg_proc WHERE pronamespace = 'public'::regnamespace AND prokind = 'f' LOOP
				EXECUTE format('ALTER FUNCTION %s OWNER TO %I', r.sig, '`+ownerRole+`');
			END LOOP;
		END $$;
	`); err != nil {
		t.Fatal(err)
	}
	ownerU := *u
	ownerU.User = url.UserPassword(ownerRole, "migownerpw")
	ownerCfg, err := pgx.ParseConfig(ownerU.String())
	if err != nil {
		t.Fatal(err)
	}
	ownerSQLDB := stdlib.OpenDB(*ownerCfg)
	defer func() { _ = ownerSQLDB.Close() }()
	ownerProvider, err := goose.NewProvider(goose.DialectPostgres, ownerSQLDB, os.DirFS("../internal/store/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownerProvider.Up(ctx); err != nil {
		t.Fatalf("goose up as NOSUPERUSER NOBYPASSRLS owner failed: %v", err)
	}
	var backfilledRunOp pgtype.Text
	if err := sqlDB.QueryRowContext(ctx, `SELECT runtime_run_op_id FROM agent_instances WHERE id = $1`, instID).Scan(&backfilledRunOp); err != nil {
		t.Fatal(err)
	}
	if !backfilledRunOp.Valid || backfilledRunOp.String != "op_pre_mig_owner_1" {
		t.Fatalf("NOSUPERUSER NOBYPASSRLS migration backfill under FORCE RLS failed: got %+v, want op_pre_mig_owner_1", backfilledRunOp)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE agent_instances SET updated_at = now() - interval '10 seconds' WHERE id = $1`, instRealSeqID); err != nil {
		t.Fatal(err)
	}
	agentAfter := nodeagent.New(fakeDocker, "test", discard)
	agentAfter.SetStateDir(walDir)
	chAfter := make(chan *tunnelv1.AgentMessage, 32)
	agentAfter.SetSender(migNodeSink{ch: chAfter})
	for _, tc := range []struct {
		name   string
		inst   string
		oldSeq int64
		oldOp  string
	}{
		{name: "inst1_after_down_up", inst: instID, oldSeq: preInst1Seq, oldOp: opPreInst1},
		{name: "clock_step_backward_10s", inst: instRealSeqID, oldSeq: preRealSeq, oldOp: opPreReal},
	} {
		time.Sleep(2 * time.Millisecond)
		opPost := ids.New(ids.Operation)
		if _, err := sqlDB.ExecContext(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, actor_type)
			VALUES ($1, $2, $3, $4, 'start', 'running', 'await_ensure', 1, 'user')
		`, opPost, tntID, projID, tc.inst); err != nil {
			t.Fatalf("%s: insert post-reupgrade op: %v", tc.name, err)
		}
		var postSeq int64
		if err := sqlDB.QueryRowContext(ctx, `SELECT revision FROM agent_instances WHERE id = $1`, tc.inst).Scan(&postSeq); err != nil {
			t.Fatalf("%s: select postSeq: %v", tc.name, err)
		}
		if postSeq <= tc.oldSeq {
			t.Fatalf("%s: post-reupgrade revision=%d must strictly exceed pre-rollback high-water %d", tc.name, postSeq, tc.oldSeq)
		}
		for len(chAfter) > 0 {
			<-chAfter
		}
		agentAfter.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: opPost + ".1", InstanceId: tc.inst, TenantId: tntID, Image: "img:2",
			FenceSeq: uint64(postSeq), //nolint:gosec // postSeq > oldSeq > 0 已断言
		}}})
		agentAfter.Wait()
		var gotRes *tunnelv1.OperationResult
		for len(chAfter) > 0 {
			if r := (<-chAfter).GetResult(); r != nil {
				gotRes = r
				break
			}
		}
		if gotRes == nil || !gotRes.GetOk() {
			t.Fatalf("%s: node holding preserved WAL rejected first post-reupgrade Ensure(seq=%d > %d): %+v",
				tc.name, postSeq, tc.oldSeq, gotRes)
		}
		for len(chAfter) > 0 {
			<-chAfter
		}
		agentAfter.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: tc.oldOp + ".1", InstanceId: tc.inst, TenantId: tntID, Image: "img:1",
			FenceSeq: uint64(tc.oldSeq), //nolint:gosec // oldSeq >= 12 已断言
		}}})
		agentAfter.Wait()
		var staleRes *tunnelv1.OperationResult
		for len(chAfter) > 0 {
			if r := (<-chAfter).GetResult(); r != nil {
				staleRes = r
				break
			}
		}
		if staleRes == nil || staleRes.GetOk() || staleRes.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("%s: replayed pre-rollback Ensure(seq=%d) = %+v, want ATTEMPT_SUPERSEDED", tc.name, tc.oldSeq, staleRes)
		}
	}

	inflightID := ids.New(ids.MCPServer)
	inflightTx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inflightTx.ExecContext(ctx, `
		INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, config)
		VALUES ($1, $2, 'tenant', '', 'inflight-gw-mcp', 'remote', '{"remote":"gateway_v1","remote_gateway":{"url":"https://inflight.example.com/mcp","transport":"streamable_http","delivery_mode":"gateway"}}'::jsonb)
	`, inflightID, tntID); err != nil {
		_ = inflightTx.Rollback()
		t.Fatal(err)
	}

	type freezeResult struct {
		count int
		err   error
	}
	freezeCh := make(chan freezeResult, 1)
	go func() {
		if _, ferr := sqlDB.ExecContext(ctx, `UPDATE platform_settings SET mcp_gateway_writes_frozen = true WHERE id = 'default'`); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		fTx, ferr := sqlDB.BeginTx(ctx, nil)
		if ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		defer func() { _ = fTx.Rollback() }()
		if _, ferr = fTx.ExecContext(ctx, `SET LOCAL app.platform_scope = 'on'`); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		if _, ferr = fTx.ExecContext(ctx, `LOCK TABLE mcp_servers IN SHARE MODE`); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		var cnt int
		if ferr = fTx.QueryRowContext(ctx, `
			SELECT count(*) FROM mcp_servers
			WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text)
			   OR config ? 'remote_gateway'
		`).Scan(&cnt); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		if ferr = fTx.Commit(); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		freezeCh <- freezeResult{count: cnt}
	}()

	select {
	case res := <-freezeCh:
		_ = inflightTx.Rollback()
		t.Fatalf("freeze+SHARE count returned before in-flight writer committed: count=%d err=%v", res.count, res.err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := inflightTx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-freezeCh:
		if res.err != nil || res.count != 1 {
			t.Fatalf("freeze+SHARE count after in-flight commit = (%d, %v), want (1, nil)", res.count, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for freeze+SHARE count after in-flight commit")
	}

	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, config)
		VALUES ($1, $2, 'tenant', '', 'blocked-gw-mcp', 'remote', '{"remote":"gateway_v1","remote_gateway":{"url":"https://blocked.example.com/mcp","transport":"streamable_http","delivery_mode":"gateway"}}'::jsonb)
	`, ids.New(ids.MCPServer), tntID); err == nil || !strings.Contains(err.Error(), "frozen for rollback") {
		t.Fatalf("frozen rollback gate must reject new gateway_v1 INSERT, got err=%v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `
		UPDATE mcp_servers
		SET config = '{"remote":"gateway_v1","remote_gateway":{"url":"https://converted.example.com/mcp","transport":"streamable_http","delivery_mode":"gateway"}}'::jsonb
		WHERE id = $1
	`, dirID); err == nil || !strings.Contains(err.Error(), "frozen for rollback") {
		t.Fatalf("frozen rollback gate must reject direct->gateway UPDATE, got err=%v", err)
	}

	downgradeTx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := downgradeTx.ExecContext(ctx, `SELECT set_config('app.allow_mcp_gateway_downgrade', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := downgradeTx.ExecContext(ctx, `UPDATE mcp_servers SET config = '{"remote":{"url":"https://inflight.example.com/mcp","transport":"streamable_http"}}'::jsonb WHERE id = $1`, inflightID); err != nil {
		t.Fatalf("explicit downgrade to direct must remain allowed during rollback freeze: %v", err)
	}
	if err := downgradeTx.Commit(); err != nil {
		t.Fatal(err)
	}
	var finalGatewayCount int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text) OR config ? 'remote_gateway'`).Scan(&finalGatewayCount); err != nil || finalGatewayCount != 0 {
		t.Fatalf("expected 0 gateway_v1 rows after downgrade under freeze: count=%d err=%v", finalGatewayCount, err)
	}

	if _, err := sqlDB.ExecContext(ctx, `UPDATE platform_settings SET mcp_gateway_writes_frozen = false WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	rrTx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rrTx.Rollback() }()
	if _, err := rrTx.ExecContext(ctx, `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ`); err != nil {
		t.Fatal(err)
	}
	if _, err := rrTx.ExecContext(ctx, `SET LOCAL ROLE opengent_app`); err != nil {
		t.Fatal(err)
	}
	if _, err := rrTx.ExecContext(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tntID); err != nil {
		t.Fatal(err)
	}
	var rrSnapCount int
	if err := rrTx.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers`).Scan(&rrSnapCount); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE platform_settings SET mcp_gateway_writes_frozen = true WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	var zeroBeforeRR int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text) OR config ? 'remote_gateway'`).Scan(&zeroBeforeRR); err != nil || zeroBeforeRR != 0 {
		t.Fatalf("expected 0 gateway_v1 rows before stale REPEATABLE READ write: count=%d err=%v", zeroBeforeRR, err)
	}
	_, rrWriteErr := rrTx.ExecContext(ctx, `
		UPDATE mcp_servers
		SET config = '{"remote":"gateway_v1","remote_gateway":{"url":"https://stale-rr.example.com/mcp","transport":"streamable_http","delivery_mode":"gateway"}}'::jsonb
		WHERE tenant_id = $1 AND id = $2
	`, tntID, dirID)
	if rrWriteErr == nil {
		t.Fatal("stale REPEATABLE READ snapshot under opengent_app MUST NOT bypass rollback freeze")
	}
	var pgErr *pgconn.PgError
	if !errors.As(rrWriteErr, &pgErr) || pgErr.Code != "40001" {
		t.Fatalf("expected PostgreSQL serialization failure (40001) on stale REPEATABLE READ snapshot, got %v", rrWriteErr)
	}
	_ = rrTx.Rollback()
	var afterRRCount int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text) OR config ? 'remote_gateway'`).Scan(&afterRRCount); err != nil || afterRRCount != 0 {
		t.Fatalf("gateway_v1 rows must remain 0 after aborted stale REPEATABLE READ write: count=%d err=%v", afterRRCount, err)
	}
}

type migNodeSink struct{ ch chan *tunnelv1.AgentMessage }

func (s migNodeSink) Send(_ context.Context, m *tunnelv1.AgentMessage) error {
	s.ch <- m
	return nil
}

type migNodeFakeDocker struct {
	mu        sync.Mutex
	instances map[string]string
}

func (f *migNodeFakeDocker) Ensure(_ context.Context, spec docker.Spec) error {
	f.mu.Lock()
	f.instances[spec.InstanceID] = docker.StateRunning
	f.mu.Unlock()
	return nil
}

func (f *migNodeFakeDocker) Stop(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	f.instances[id] = docker.StateStopped
	f.mu.Unlock()
	return nil
}

func (f *migNodeFakeDocker) Delete(_ context.Context, id string, _ bool) error {
	f.mu.Lock()
	delete(f.instances, id)
	f.mu.Unlock()
	return nil
}

func (f *migNodeFakeDocker) Status(_ context.Context, id string) (docker.Status, error) {
	f.mu.Lock()
	st, ok := f.instances[id]
	f.mu.Unlock()
	if !ok {
		st = docker.StateMissing
	}
	return docker.Status{InstanceID: id, State: st}, nil
}

func (f *migNodeFakeDocker) List(context.Context) ([]docker.Status, error) {
	return nil, nil
}

func (*migNodeFakeDocker) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

func (*migNodeFakeDocker) Info(context.Context) (docker.Capacity, error) {
	return docker.Capacity{}, nil
}

func (*migNodeFakeDocker) RunningUsage(context.Context) (int64, int64, int, error) {
	return 0, 0, 0, nil
}

func (*migNodeFakeDocker) ExternalUsage(context.Context) (int64, int64, error) {
	return 0, 0, nil
}
