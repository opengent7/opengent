//go:build integration

package test

import (
	"bytes"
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

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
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

// TestMCPGatewayProxyEndToEnd 验证 Phase 3（D-126）全链路：
//   - delivery_mode=gateway 零密钥下发至实例、不产生未放行出站域名，与 stdio MCP 共存；
//   - Gateway mTLS 代理按次鉴权、内存注入真实密钥并转发 Streamable HTTP 与 SSE（含同源 event: endpoint 改写与跨源阻断）；
//   - 停用 MCP、实例开关关闭、收窄密钥项目范围立即截断代理访问（403）；
//   - POST /mcp-servers/{id}:test 连通性测试 + 审计 + RBAC；
//   - mcp_proxy_requests 元数据审计账本 + 游标分页 + FORCE RLS 跨租户 404 + RBAC（tenant_admin / auditor / project_admin / member）。
func TestMCPGatewayProxyEndToEnd(t *testing.T) {
	ctx := context.Background()
	const (
		masterKey    = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		mcpSecretVal = "mcp-top-secret-token-2026"
		toolArgText  = "PRIVATE_TOOL_CALL_PAYLOAD_NEVER_PERSIST"
		toolRespText = "PRIVATE_TOOL_RESPONSE_NEVER_PERSIST"
	)

	// 1. 启动模拟公网 HTTPS MCP 上游（提供 Streamable HTTP /mcp 与 SSE /sse + /messages）。
	var (
		upMu       sync.Mutex
		upAuthSeen []string
	)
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
			_, _ = io.WriteString(w, "event: message\ndata: {\"ok\":true}\n\n")
		case "/messages":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"accepted":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	// 2. 启动控制面 + 真实 mTLS Gateway CredentialProxy（使用与生产一致的 NewCredentialProxy，并将测试传输定向至本地 TLS 上游）。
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
	proxy, err := app.NewCredentialProxy(gwCfg, db, lp.built.CA, clock.Real{}, gwLogger)
	if err != nil {
		t.Fatal(err)
	}
	// 仅在测试中将域名 mcp.example.com:443 定向到本测试的 TLS 上游，数据库仍保存合规的公网 HTTPS 地址。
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

	// 3. 创建密钥、Gateway 代理型远程 MCP（HTTP + SSE）、项目自用 Gateway MCP 以及本地 stdio MCP。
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
	// 非法 delivery_mode 与通过旧 /mcp-servers POST/PATCH 提交 gateway 均被拒绝（防止滚动升级旧副本误存为直连）。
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
	// 确认被拒绝的 POST /mcp-servers 请求未持久化任何记录。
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
	// 兼容性保护：
	// 1) 旧版客户端调用 PATCH /mcp-servers/{id} 提交省略 delivery_mode 的完整 remote 时，新版服务端保留 gateway 模式；
	// 2) 滚动升级期间旧版控制面直接执行 UPDATE mcp_servers SET config = <直连格式>（不设事务标志）时，数据库触发器直接拒绝；
	// 3) 显式提交顶层 delivery_mode=direct 时通过事务内 AllowMcpGatewayDowngrade 放行切回直连，再切回 gateway。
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
	// 模拟旧控制面副本绕过新逻辑直接以直连 JSON 或缺失 remote 键的 {} 覆写 gateway_v1 行：数据库触发器均必须阻止！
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
	// 含 fragment 的远程 URL 在控制面写入入口即被拒绝，避免保存 Gateway 必定拒绝的条目。
	expect(t, c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "tenant", "name": "bad-fragment",
		"remote": map[string]any{"url": "https://example.org/mcp#docs", "transport": "streamable_http"},
	}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 显式传顶层 delivery_mode=direct 允许切回直连，再通过专用 /mcp-proxy/servers/{id} 切回 gateway。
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

	// 项目自用 Gateway MCP（p1 与 p2：memberA 是 p1 成员、p2 项目管理员，便于完整覆盖 RBAC）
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

	p2McpResp := c.do(http.MethodPost, "/mcp-proxy/servers", map[string]any{
		"scope": "project", "project_id": w.p2, "name": "p2-gw",
		"remote": map[string]any{
			"url": "https://mcp.example.com/mcp", "transport": "streamable_http",
		},
	}, bearer(w.memberA), hA)
	expect(t, p2McpResp, http.StatusCreated, "")
	p2McpID := p2McpResp.str("id")

	// 本地 stdio MCP（验证与 Gateway MCP 无缝共存）
	stdioResp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "local-stdio", "kind": "stdio",
		"stdio": map[string]any{"command": "npx", "args": []string{"-y", "@acme/local"}},
	}, bearer(w.adminA), hA)
	expect(t, stdioResp, http.StatusCreated, "")
	stdioID := stdioResp.str("id")

	// 4. 创建并启动实例：验证零密钥下发至实例与 stdio 共存。
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	f.rt.mcpGateway.Store(true)
	instResp := c.do(http.MethodPost, "/instances", map[string]any{"name": "mcp-inst", "project_id": w.p1}, bearer(w.memberA), hA)
	expect(t, instResp, http.StatusAccepted, "")
	instID := instOf(instResp)["id"].(string)
	lp.waitState(t, instID, "running")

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

	// 5. 为该实例签发真实实例证书并登记 serial，直接通过 mTLS 访问 Gateway /mcp/ 代理。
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

	// 5a. Streamable HTTP 代理转发 + 密钥注入
	r1, err := instClient.Post("https://"+credAddr+"/mcp/"+httpMcpID, "application/json", strings.NewReader(`{"arg":"`+toolArgText+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(r1.Body)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK || !strings.Contains(string(b1), toolRespText) {
		t.Fatalf("streamable_http proxy: status=%d body=%s", r1.StatusCode, string(b1))
	}

	// 5b. SSE 握手 + 同源 endpoint 改写 + 后续 POST 沿改写地址回流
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

	// 5c. 项目自用 MCP 代理转发
	rProj, err := instClient.Post("https://"+credAddr+"/mcp/"+projMcpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rProj.Body.Close()
	if rProj.StatusCode != http.StatusOK {
		t.Fatalf("project MCP proxy status=%d", rProj.StatusCode)
	}

	// 5d. 即时切断：停用 MCP 后下一次请求立刻 403；恢复后重新生效；成员在实例上关闭该 MCP 后立刻 403。
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{"status": "disabled"}, bearer(w.adminA), hA), http.StatusOK, "")
	rDisabled, err := instClient.Post("https://"+credAddr+"/mcp/"+httpMcpID, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rDisabled.Body.Close()
	if rDisabled.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled MCP should immediately return 403, got %d", rDisabled.StatusCode)
	}
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+httpMcpID, map[string]any{"status": "active"}, bearer(w.adminA), hA), http.StatusOK, "")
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

	// 6. 连通性测试 API（POST /mcp-servers/{id}:test）：支持 HTTP 与 SSE，拒绝 stdio，校验 RBAC 与跨租户 404。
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

	// 7. 元数据审计账本（GET /mcp-servers/{id}/requests 与 GET /mcp-proxy/requests）+ 游标分页 + 跨租户 RLS 隔离 + RBAC。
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
	// 状态筛选（status=denied）
	deniedList := c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests?status=denied", nil, bearer(w.adminA), hA)
	expect(t, deniedList, http.StatusOK, "")
	if len(deniedList.body["items"].([]any)) != 2 {
		t.Fatalf("expected 2 denied records, got %s", deniedList.raw())
	}
	// 租户范围查询
	allReqs := c.do(http.MethodGet, "/mcp-proxy/requests?project_id="+w.p1, nil, bearer(w.adminA), hA)
	expect(t, allReqs, http.StatusOK, "")
	if len(allReqs.body["items"].([]any)) < 6 {
		t.Fatalf("expected >= 6 tenant proxy requests, got %s", allReqs.raw())
	}
	// 跨项目拒绝隔离：p1 实例尝试访问 p2 自用 MCP 会记下 project_id=p1 的 denied 审计行；
	// 租户管理员与审计员可见，但 p2 的项目管理员查询 p2 自用 MCP 审计时必须按 project_id=p2 过滤、不得看到 p1 的拒绝行。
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
	// 权限与跨租户隔离：auditor 可只读审计（不能管理/测试 MCP，非项目成员按可见范围返回 404），memberA 作为 p1 普通成员读 p1/租户均 403、作为 p2 项目管理员读 p2 审计仅返回 p2 自身记录（不含 p1 拒绝行）。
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
	// 另一租户查询 /mcp-proxy/requests 受 RLS 隔离返回空
	otherReqs := c.do(http.MethodGet, "/mcp-proxy/requests", nil, bearer(w.super), hB)
	expect(t, otherReqs, http.StatusOK, "")
	if len(otherReqs.body["items"].([]any)) != 0 {
		t.Fatalf("cross-tenant mcp_proxy_requests leaked: %s", otherReqs.raw())
	}
	// 超级管理员读取租户 A 的 MCP 代理请求明细必须写入租户 A 的 audit_logs，方便租户核对访问记录；
	// 并且非合法 ULID 的自由筛选文本绝不得原文落入 audit_logs.params_digest（防误粘贴令牌/URL 持久化）。
	const arbitraryFilter = "sample-filter-secret-token-xyz"
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+httpMcpID+"/requests", nil, bearer(w.super), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/mcp-proxy/requests?mcp_server_id="+arbitraryFilter+"&project_id="+arbitraryFilter, nil, bearer(w.super), hA), http.StatusOK, "")
	if auditCount(t, "listMcpServerRequests", httpMcpID, "success") < 1 {
		t.Fatalf("super_admin read of /mcp-servers/{id}/requests missing tenant audit log")
	}
	if auditCount(t, "listMcpProxyRequests", w.tenantA, "success") < 1 {
		t.Fatalf("super_admin read of /mcp-proxy/requests missing tenant audit log")
	}
	// Gateway 专用创建/更新写接口成功时必须使用各自真实的 operationId 记审计，与失败审计保持同一 action 名称。
	if auditCount(t, "createGatewayMcpServer", httpMcpID, "success") < 1 {
		t.Fatalf("expected createGatewayMcpServer success audit log for %s", httpMcpID)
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
	// 乐观并发保护：管理员 A 已移除认证头并将 config_version 推进至 curVer+1；管理员 B 携旧版本 curVer 通过版本化 /config 端点、旧端点或 /mcp-proxy 端点提交修改均必须返回 409 CONFLICT。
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
	// 携最新版本号 curVer+1 经版本化 /config 端点更新成功并记审计 updateMcpServerConfig。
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
	// 405 Allow 不得向同租户其他项目实例披露不可见 SSE MCP 的传输元数据：
	// p1 实例对可见 SSE MCP（sseMcpID）发 HEAD 返回 Allow: GET；对不可见的 p2 自用 SSE MCP 发 HEAD 必须返回通用 Allow: GET, POST, DELETE。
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

	// 8. 隐私红线：API 响应与 Gateway 日志均不含密钥、工具参数与响应正文。
	combined := reqList.raw() + allReqs.raw() + tHTTP.raw() + logs.String()
	for _, secret := range []string{mcpSecretVal, toolArgText, toolRespText} {
		if strings.Contains(combined, secret) {
			t.Fatalf("sensitive value %q leaked into responses or logs", secret)
		}
	}
	_ = bytes.NewReader
	_ = gateway.MCPProxyTestPath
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
	// 先模拟实例正在执行回合（忙碌状态），验证不会中断回合而是标记 capability_restart_required_at + 发出告警与所有者站内通知。
	busy := runtimeagent.Activity{Known: true, ActiveRuns: 1}
	f.rt.activity.Store(&busy)

	sec := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "mcp-restart-tok", "type": "env", "env_name": "MCP_RESTART_TOK", "value": "direct-secret-val",
	}, bearer(w.adminA), h)
	expect(t, sec, http.StatusCreated, "")
	secID := sec.str("id")

	// 1. 先创建直连型远程 MCP 并启动运行中实例。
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

	// 2. 忙碌实例从直连切换为 Gateway 代理（经专用 /mcp-proxy/servers/{id} 端点）：持久化标记、在实例 API 暴露 capability_restart_required_at，并发出告警与所有者站内通知。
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

	// 3. 实例仍忙碌时再次触发推送不重复刷屏告警。
	before2 := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+mcpID, map[string]any{"description": "retrigger"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "second capability push", func() bool { return f.rt.pushes.Load() > before2 })
	if warnings(instID, "capability_restart_required") != 1 {
		t.Fatalf("expected exactly 1 capability_restart_required warning, got %d", warnings(instID, "capability_restart_required"))
	}

	// 4. 实例变为空闲后，下一次能力同步自动触发 OpRestart 彻底清除旧进程环境凭据并清空标记。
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

	// 5. 混合版本部署（干净旧版 Runtime）：mcp_gateway=false 且从未下发过直连凭据的实例启动时跳过 Gateway MCP，
	// 仅发出一次 mcp_gateway_unsupported 实例警告与站内通知；后续元数据热同步（即便 25 小时后）绝不误触发重启，
	// 也不误标 capability_restart_required_at 或重复刷屏通知。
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
	// 再模拟 25 小时后再次触发热同步，确认干净旧版实例依然 0 重启、0 误标、不重复发通知。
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

	// 6. 混合版本部署（曾下发过直连凭据的旧版 Runtime）：即便旧版 Runtime 不会主动上报 restart_required=true，
	// 控制面仍依据持久化的 delivered_direct_mcp_ids 检测到该实例残留旧直连密钥，在空闲时自动重启清理一次；
	// 重启完成后 delivered_direct_mcp_ids 清空，25 小时后再热同步不再重复重启。
	expect(t, c.do(http.MethodPost, "/instances/"+oldInstID+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, oldInstID, "stopped")

	legacyMcp := c.do(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "legacy-direct-mcp", "kind": "remote", "mode": "default",
		"remote": map[string]any{
			"url":       "https://legacy-switch.example.com/mcp",
			"transport": "streamable_http",
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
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
			"headers":   []map[string]any{{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "}},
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
	// 自动重启清理完成后，本次直连切代理只应新增 1 条实例警告与 1 条站内通知（重启后的 configure 复用同一跳过集合，不得重复发送）。
	if got := warnings(legacyDirectInstID, "mcp_gateway_unsupported") - beforeLegacyUnsupportedWarnings; got != 1 {
		t.Fatalf("legacy direct->gateway auto-restart must emit exactly 1 new mcp_gateway_unsupported warning, got %d", got)
	}
	if got := notifs("instance.mcp_gateway_unsupported") - beforeLegacyUnsupportedNotifs; got != 1 {
		t.Fatalf("legacy direct->gateway auto-restart must emit exactly 1 new owner notification, got %d", got)
	}

	// 重启后 delivered_direct_mcp_env_keys 已清空且 delivered_direct_mcp_tracked=true：25 小时后再次更新元数据不得再次重启。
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

	// 7. 升级前已运行或回滚期间被旧控制面重启的忙碌旧版实例（delivered_direct_mcp_run_op_id 与当前 environment_id_run_op_id 不一致）：
	// 即使未触发新跳过集合也必须标记 capability_restart_required_at，待空闲后完成一次性清理重启并绑定到新启动轮次，此后不再重复重启。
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

	// 乱序旧同步版本不得把 mcp_gateway_unsupported_servers 回写为旧子集（含 configure 与热同步空集合两条路径）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var curRev int64
		var curServers []string
		if err := tx.QueryRow(ctx, `SELECT capability_sync_revision, mcp_gateway_unsupported_servers FROM agent_instances WHERE id = $1`, legacyDirectInstID).Scan(&curRev, &curServers); err != nil {
			return err
		}
		// 1) configure SQL 以更低 revision 写入时，告警集合与 revision 必须保持原高版本值不变。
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
		// 2) 热同步 SQL 即使推进到空集合也会推进 revision，后续迟到的低版本非空结果返回 0 行。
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
		// 恢复实际 revision 供后续步骤继续。
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET capability_sync_revision = $1, mcp_gateway_unsupported_servers = $2 WHERE id = $3`, curRev, curServers, legacyDirectInstID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 8. 数据库触发器驱动 secrets.value_version（仅在 value_enc 变化时递增，兼容混部旧副本轮换）；
	// 只改密钥描述不递增 value_version、不触发误重启；真正移除同一 MCP 的两个密钥请求头之一才标记 capability_restart_required_at。
	expect(t, c.do(http.MethodPost, "/instances/"+legacyDirectInstID+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, legacyDirectInstID, "stopped")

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
				{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "},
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

	// 只修改密钥描述并触发一次同步：value_version 保持不变，绝不得误标 capability_restart_required_at。
	expect(t, c.do(http.MethodPatch, "/secrets/"+sec2ID, map[string]any{"description": "metadata-only-edit"}, bearer(w.adminA), h), http.StatusOK, "")
	beforeDescPush := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/mcp-servers/"+dualMcpID, map[string]any{"description": "sync-after-secret-desc"}, bearer(w.adminA), h), http.StatusOK, "")
	waitCapabilitySyncSettled(beforeDescPush)
	if markerFor(dualInstID) {
		t.Fatalf("updating only a secret's description must NOT mark capability_restart_required_at")
	}
	// 在保存点内模拟混部旧版控制面直接 UPDATE secrets SET value_enc = ...（不显式改 value_version）：
	// 触发器必须自动递增 value_version；随后回滚保存点并断言 value_version 精确恢复为基线，再独立验证移除单个请求头触发重启。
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
				{"name": "Authorization", "secret_id": secID, "prefix": "Bearer "},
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
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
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

	// 1) 非代次隔离的无节点沙箱（StopGenerationFenced=false，模拟 OpenSandbox / E2B / Daytona）：
	// 收到能力热同步并立即移除活跃配置中的直连条目，但绝不自动排空/重启，而是标记 capability_restart_required_at。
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

	// 2) 具备服务端代次隔离的无节点沙箱（StopGenerationFenced=true，模拟 Vercel sessionID 停机）：
	// 下一次能力同步触发一次自动重启清理旧进程环境凭据并清空标记。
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

	// 1) 竞态复现：首次活跃度采样为空闲，但在条件排空门闸关闭前有新回合开始（POST /v1/drain 期间 activity 变为 ActiveRuns=1）。
	// 控制器必须在最终复核时识别忙碌、调用 DELETE /v1/drain 释放门闸、绝不停止实例，并保留 capability_restart_required_at。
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

	// 2) 条件排空本身失败（POST /v1/drain 返回 502）：同样释放门闸、不停止实例并保留重启标记。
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

	// 3) 不支持 DELETE /v1/drain 的旧版 Runtime Agent（Status.Undrain=false）：不触发排空、不自动重启，保留重启标记。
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

	// 4) 重启事务在 COMMIT 阶段因延迟约束失败而明确回滚：控制器不得把未提交的操作当成已重启，
	// 必须确认操作未落库后释放本任务的排空门闸，实例保持 running 且 draining=false。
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
	// 切回忙碌后再移除延迟约束触发器，确保 River 对失败任务的重试不会在校验前自动重启实例。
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

	// 4b) 首次 scoped undrain 投递返回 503 时，控制器必须保留原启动轮次与 holder 并交给可重试任务
	// capability_drain_release；用屏障把第 2 次 DELETE 锁定在配置回退（marker=false）之后，
	// 先断言 marker=false 且 draining=true，再放行重试并验证对应 River job 精确到达 completed、原 holder 释放且零重启。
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
	// 立刻恢复配置回直连模式（使实例不再需要重启，marker=false），此时第 2 次 DELETE 仍被屏障阻塞。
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
	// 验证回退后的 marker 已在 DB 清空且在放行第 2 次 DELETE 之前门闸仍处于关闭状态（draining=true）。
	eventually(t, "marker cleared to false while retry DELETE is still held at barrier", func() bool {
		return !markerFor()
	})
	if !f.rt.draining.Load() {
		t.Fatalf("expected draining=true BEFORE releasing retry DELETE barrier (retry completed prematurely)")
	}
	if auditCount() != 0 {
		t.Fatalf("expected 0 restart audits while retry DELETE is blocked, got %d", auditCount())
	}
	// 放行第 2 次 DELETE，验证原 holder 被释放、capability_drain_release 精确到达 completed 且预写表清空。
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

	// 4b-2) P2 回归：首次 DELETE 返回 503 且 River 补偿任务入队也被数据库拒绝（release_jobs=0）：
	// 预写表 capability_drain_holders 仍保留原 (run_op_id, holder) 与 release_requested_at；
	// 恢复队列并回退配置至无需重启（marker=false）后，后续能力同步必须复用原 holder 释放门闸并清空预写表。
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
	// 保持 PUT /v1/capabilities 持续返回 503（同时 DELETE /v1/drain 正常），验证持久化 holder 的恢复不依赖另一次能力推送成功（P2 回归）。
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
	// 恢复 PUT /v1/capabilities 并切回直连，清除重启标记供后续步骤使用。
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

	// 4c) 在途 COMMIT / ROLLBACK 行锁对账（P1 + P3 回归）：
	// 分别验证在途事务提交与回滚两种结果，且要求对应的 capability_drain_release River job 精确到达 completed。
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
	// 子用例 A：原事务持实例行锁 400ms 后提交 -> capability_drain_release 到达 completed，且不释放 Runtime 门闸。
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

	// 子用例 B：原事务持实例行锁 400ms 后回滚（该 RestartOpID 未落库）-> capability_drain_release 到达 completed，
	// 并通过 DELETE /v1/drain?holder=... 释放门闸且清除预写表。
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

	// 5) 双能力同步任务并发交错（drain(h1) → drain(h2) → 提交 OpRestart → 落败 worker 进入 DELETE 修改 holder 前即为 restarting → undrain_held → node_stop → config）：
	// 落败任务只能释放自身 holder，绝不得解除已提交重启的排空门闸，且 node_stop 时 draining 必须为 true。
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
			// 让 OpRestart 的停机前复核排空等待落败 worker 完成 scoped undrain_held，稳定复现最差交错顺序。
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
	// 在 DELETE /v1/drain 入口、修改 drainHolders 之前即通过独立事务采样实例状态，严格证明提交点早于落败 worker 释放。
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
	// 断言完整顺序与两个不同 holder：两个不同 scoped holder 均在 node_stop 前完成排空，
	// 落败 worker 进入 DELETE 之前实例已提交进入 restarting，其 undrain_held 发生在 node_stop 之前且持有者属于这两个 holder 之一，
	// 从首个 drain 到 config 之间绝不出现真实 undrain，且 node_stop 时门闸保持关闭。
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

	// 6) 旧启动轮次同步不能排空刚重启的新实例（P2 回归）：
	// 在旧同步完成 PUT /v1/capabilities 后暂停它，执行一次正常实例重启进入新 run_op_id，再恢复旧同步；
	// Runtime 必须按 run_op_id 原子拒绝旧排空请求（409），新实例保持 draining=false（可继续接收新回合），且不残留 holder/release 任务。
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
	// 清掉 hook 并完成一次正常实例重启，使实例进入全新的 run_op_id。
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
	// 恢复旧同步，让它携带旧 run_op_id 向新实例发出条件排空请求。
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

	// 7) 完成 environment_id_rollout（将 environment_id_run_op_id 从 op_* 改为 erun_*，不重启 T3）绝不能
	// 误删存活的排空持有者或令新条件排空向 Runtime 发送 erun_* 收到 409（P2 回归）。
	// 设置 undrainFailures=2：第 1 次 503 入队，第 2 次 503 在完成 rollout 后放行，确保 River 第 2 次重试
	// 在 environment_id_run_op_id 已经是 erun_* 时重新执行 reconcileCapabilityDrainRelease 的 DB 校验并释放门闸。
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
	// 在排空门闸仍在途且持有者等待释放期间，执行真实 SetEnvironmentIDRollout("complete")，
	// 将 environment_id_run_op_id 替换为 erun_*，而 T3 进程与 delivered_direct_mcp_run_op_id 保持为 newRunOpID（op_*）。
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
	// 放行第 2 次 DELETE（返回 503），触发 River 在 environment_id_run_op_id=erun_* 状态下启动第 2 次重试：
	// 必须继续使用 op_* 真正释放 Runtime 门闸（第 3 次 DELETE 到达 Runtime），而非因 erun_* 提前删除记录。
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

	// 7b) 在 environment_id_run_op_id 保持为 erun_* 时发起全新条件排空：必须继续向 Runtime 发送 op_*（绝不发 erun_* 收到 409）。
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

	// 7c) 验证数据库触发器在旧版控制面推进 environment_id_run_op_id 至新 op_* 时，同步把 runtime_run_op_id 推进到新 op_* 并清空 delivered_direct_mcp_run_op_id。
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

	// 插入租户与一条 gateway_v1 MCP + 一条 direct MCP。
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

	// 1) 存在 gateway_v1 行时，goose Down 必须原子失败，且表与降级保护触发器保持完好。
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

	// 2) 在新版中显式切回直连，但仍有待释放的 capability_drain_holders 记录时，goose Down 仍必须拒绝回滚并保留该表与记录（P2 回归）。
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

	// 3) 清理待释放记录前，模拟升级前节点已在 WAL 持久化来自 agent_instances.revision 的围栏高水位，
	//    同时模拟回滚前墙钟快 10 秒、回滚后再升级时墙钟倒退 10 秒（v35 P1-4 + v36 P2-6），
	//    验证 goose Down -> Up 不丢失或回退 revision 水位，保留原 WAL 的真实 Node Agent 立即接受再升级后的第一条合法 Ensure。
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
	// 同时为 instID 也走一次真实的触发器推进并记录其 revision 高水位。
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
	// 在真实 Node Agent 磁盘 WAL 中写入两个实例的回滚前围栏高水位。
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

	// 清理待释放记录后，goose Down 必须成功，且所有存量行均可被旧版解码器解析为对象型 remote。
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
		// 严格按 f9d5b303 旧版结构体解码，验证不会再导致旧版列表接口 500。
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
	// 4) 使用真实的 NOSUPERUSER NOBYPASSRLS 表所有者角色执行 goose Up，验证在 FORCE ROW LEVEL SECURITY 下
	// 对存量运行实例（environment_id_run_op_id = 'op_pre_mig_owner_1'）正确回填 runtime_run_op_id（P2 回归）。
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
	// 4b) v35 P1-4 + v36 P2-6 回归：模拟回滚期间墙钟倒退 10 秒后执行 goose Up 再升级，
	// 两个存量实例的第一条合法 Ensure 基于跨回滚存续且与墙钟无关的 agent_instances.revision 严格高于原 WAL 水位，
	// 保留原磁盘 WAL 的真实 Node Agent 必须立即接受这两条 Ensure（Ok=true），同时继续拦截回滚前旧序号重放。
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
		// 回滚前旧序号重放仍被拒绝！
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

	// 5) v26/v27 P2 回归（两步无死锁冻结 + SHARE 表锁排空在途 Gateway MCP 写入）：
	// 连接 1 先开启一个尚未提交的 gateway_v1 写入事务；连接 2 执行回滚手册 Step 1（先提交 mcp_gateway_writes_frozen=true，
	// 再在独立事务获取 LOCK TABLE mcp_servers IN SHARE MODE 后计数），必须等待连接 1 提交并准确观测到 count=1（绝不误报 0）；
	// 随后冻结生效期间拒绝新的 gateway_v1 INSERT/UPDATE，同时放行显式 delivery_mode=direct 降级，归零后保持冻结至切流。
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
		// 第一步：独立提交数据库级冻结，避免和在途触发器在 platform_settings FOR SHARE 上互锁死锁。
		if _, ferr := sqlDB.ExecContext(ctx, `UPDATE platform_settings SET mcp_gateway_writes_frozen = true WHERE id = 'default'`); ferr != nil {
			freezeCh <- freezeResult{err: ferr}
			return
		}
		// 第二步：独立事务获取 SHARE 表锁排空冻结前已开始写 mcp_servers 的在途事务并做跨租户计数。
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

	// 确认连接 2 正在 SHARE 表锁上等待连接 1，不会在连接 1 提交前误返回 0。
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

	// 冻结期间任何新的 gateway_v1 INSERT 或 direct->gateway UPDATE 必须被触发器拒绝。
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

	// 冻结期间允许显式降级回 direct 或删除；清理后再次计数归零。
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

	// 6) v27 P2-4 回归（opengent_app 的 REPEATABLE READ 旧快照写事务绝不可绕过回滚冻结）：
	// 在冻结前先开启 REPEATABLE READ 事务并取得旧快照（frozen=false），随后另一连接提交冻结与 SHARE 计数归零，
	// 持旧快照的 opengent_app 事务再更新 mcp_servers 为 gateway_v1 时，触发器的 platform_settings FOR SHARE 必须以 40001 中止它。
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
	// 另一连接提交回滚冻结并确认归零。
	if _, err := sqlDB.ExecContext(ctx, `UPDATE platform_settings SET mcp_gateway_writes_frozen = true WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	var zeroBeforeRR int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM mcp_servers WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text) OR config ? 'remote_gateway'`).Scan(&zeroBeforeRR); err != nil || zeroBeforeRR != 0 {
		t.Fatalf("expected 0 gateway_v1 rows before stale REPEATABLE READ write: count=%d err=%v", zeroBeforeRR, err)
	}
	// 持旧快照的 opengent_app 尝试写入 gateway_v1 -> 触发器 FOR SHARE 检测到 platform_settings 并发更新并立即以 40001 中止。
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
