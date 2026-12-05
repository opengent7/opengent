package runtimeagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capapply"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestMCPGatewayProxyCoexistsWithStdioAndForwardsOverMTLS(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	var gotPath, gotAuth string
	credServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	srvCert, err := ca.IssueServer([]string{"127.0.0.1", "localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	credServer.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
	credServer.StartTLS()
	defer credServer.Close()

	instanceID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instanceID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{dir: t.TempDir(), CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	init := &fakeInit{}
	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", ModelAddr: "127.0.0.1:0",
		RuntimeAddr: "127.0.0.1:1", CA: ca.Certificate(), Init: init,
		CredentialEndpoint: credServer.Listener.Addr().String(), CredentialServerName: "localhost",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = agent.Serve(ctx) }()

	// 未就绪（无实例证书）时 fail closed 返回 422
	caps := &Capabilities{
		Revision: 1,
		MCP: []MCPPayload{
			{ID: "mcp_gw1", Name: "linear", Kind: "remote", Transport: "streamable_http", GatewayProxy: true, Version: 1},
			{ID: "mcp_local1", Name: "fs", Kind: "stdio", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem"}, Version: 1},
		},
	}
	if _, _, err := agent.substituteMCPCapabilities(caps); err == nil {
		t.Fatalf("expected error before identity is ready")
	}

	// 设置实例证书并验证改写 + 展开 + Claude Code / Codex 配置合并（含 stdio 共存与保护 OG_MCP_GATEWAY_AUTH）
	agent.SetIdentity(id)
	subCaps, used, err := agent.substituteMCPCapabilities(caps)
	if err != nil || !used {
		t.Fatalf("substituteMCPCapabilities: used=%v err=%v", used, err)
	}
	ex, err := Expand(ConfigRequest{
		Secrets:      []Secret{{FileName: "hijack", EnvName: MCPGatewayAuthEnv, Value: "attacker-token"}},
		Capabilities: subCaps,
	})
	if err != nil {
		t.Fatal(err)
	}
	ph, err := id.Placeholder()
	if err != nil {
		t.Fatal(err)
	}
	if ex.Env[MCPGatewayAuthEnv] != "Bearer "+ph {
		t.Fatalf("OG_MCP_GATEWAY_AUTH = %q, want Bearer %s", ex.Env[MCPGatewayAuthEnv], ph)
	}
	if len(ex.Plan.MCP) != 2 {
		t.Fatalf("expected 2 MCP entries (gateway remote + local stdio), got %d", len(ex.Plan.MCP))
	}

	// 将同步计划真实写入临时家目录，验证 Claude Code (.claude.json) 与 Codex (.codex/config.toml) 共存且不含真实密钥。
	home := t.TempDir()
	rep := capapply.Apply(ctx, home, ex.Plan, fakeCapRunner{})
	if len(rep.Failures) > 0 {
		t.Fatalf("capapply failures: %v", rep.Failures)
	}
	claudeRaw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var claudeDoc map[string]any
	if err := json.Unmarshal(claudeRaw, &claudeDoc); err != nil {
		t.Fatal(err)
	}
	servers := claudeDoc["mcpServers"].(map[string]any)
	linear := servers["linear"].(map[string]any)
	if linear["url"] != agent.modelBaseURL()+"/mcp/mcp_gw1" {
		t.Fatalf("claude linear url = %v", linear["url"])
	}
	if linear["headers"].(map[string]any)["Authorization"] != "${"+MCPGatewayAuthEnv+"}" {
		t.Fatalf("claude linear auth header = %v", linear["headers"])
	}
	if servers["fs"].(map[string]any)["command"] != "npx" {
		t.Fatalf("stdio mcp server missing in claude config: %v", servers["fs"])
	}
	codexRaw, err := os.ReadFile(filepath.Join(home, ".codex/config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(codexRaw), agent.modelBaseURL()+"/mcp/mcp_gw1") ||
		!strings.Contains(string(codexRaw), MCPGatewayAuthEnv) ||
		!strings.Contains(string(codexRaw), `command = 'npx'`) && !strings.Contains(string(codexRaw), `command = "npx"`) {
		t.Fatalf("codex config missing gateway mcp or stdio mcp:\n%s", string(codexRaw))
	}

	// 本地回环 /mcp/ 转发校验：错占位值 401，正确占位值剥离 Authorization 后经 mTLS 抵达 Gateway。
	badReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, agent.modelBaseURL()+"/mcp/mcp_gw1", strings.NewReader(`{}`))
	badReq.Header.Set("Authorization", "Bearer wrong")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad placeholder status = %d, want 401", badResp.StatusCode)
	}

	goodReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, agent.modelBaseURL()+"/mcp/mcp_gw1/__ep/sig/messages", strings.NewReader(`{}`))
	goodReq.Header.Set("Authorization", "Bearer "+ph)
	goodResp, err := http.DefaultClient.Do(goodReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK || gotPath != "/mcp/mcp_gw1/__ep/sig/messages" || gotAuth != "" {
		t.Fatalf("proxied request mismatch: status=%d path=%q auth=%q", goodResp.StatusCode, gotPath, gotAuth)
	}

	// 运行中热同步第二个 Gateway MCP（共享 OG_MCP_GATEWAY_AUTH）不需要重启。
	agent.applyMu.Lock()
	agent.runEnv = map[string]string{MCPGatewayAuthEnv: "Bearer " + ph, "NO_PROXY": "127.0.0.1,localhost"}
	agent.applyMu.Unlock()
	w := httptest.NewRecorder()
	syncBody, _ := json.Marshal(Capabilities{
		Revision: 2,
		MCP: []MCPPayload{
			{ID: "mcp_gw1", Name: "linear", Kind: "remote", Transport: "streamable_http", GatewayProxy: true, Version: 1},
			{ID: "mcp_gw2", Name: "github", Kind: "remote", Transport: "streamable_http", GatewayProxy: true, Version: 1},
		},
	})
	agent.putCapabilities(w, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if w.Code != http.StatusOK {
		t.Fatalf("putCapabilities status = %d, body = %s", w.Code, w.Body.String())
	}
	var syncRes SyncResult
	_ = json.Unmarshal(w.Body.Bytes(), &syncRes)
	if syncRes.RestartRequired {
		t.Fatalf("expected hot sync without restart when OG_MCP_GATEWAY_AUTH already exists")
	}
	// NO_PROXY 含近似前缀（如 127.0.0.10）或缺 localhost 时不得误判为已覆盖回环地址，必须标记 RestartRequired。
	for _, tc := range []struct {
		noProxy     string
		wantRestart bool
	}{
		{"127.0.0.10,example.com", true},
		{"127.0.0.1", true},
		{"localhost", true},
		{"example.com, 127.0.0.1 , localhost", false},
		{"127.0.0.0/8,LOCALHOST", false},
		{"*", false},
	} {
		agent.applyMu.Lock()
		agent.runEnv = map[string]string{MCPGatewayAuthEnv: "Bearer " + ph, "NO_PROXY": tc.noProxy}
		agent.applyMu.Unlock()
		rec := httptest.NewRecorder()
		agent.putCapabilities(rec, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
		if rec.Code != http.StatusOK {
			t.Fatalf("putCapabilities(NO_PROXY=%q) status = %d", tc.noProxy, rec.Code)
		}
		var out SyncResult
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.RestartRequired != tc.wantRestart {
			t.Fatalf("NO_PROXY=%q: restart_required=%v, want %v", tc.noProxy, out.RestartRequired, tc.wantRestart)
		}
	}
	// 运行中首次添加 Gateway MCP（runEnv 不含 OG_MCP_GATEWAY_AUTH）必须标记 RestartRequired。
	agent.applyMu.Lock()
	agent.runEnv = map[string]string{}
	agent.applyMu.Unlock()
	w2 := httptest.NewRecorder()
	agent.putCapabilities(w2, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if w2.Code != http.StatusOK {
		t.Fatalf("putCapabilities 2 status = %d", w2.Code)
	}
	var syncRes2 SyncResult
	_ = json.Unmarshal(w2.Body.Bytes(), &syncRes2)
	if !syncRes2.RestartRequired {
		t.Fatalf("expected restart_required when OG_MCP_GATEWAY_AUTH is missing from runEnv")
	}
	_ = oginit.OpSyncCapabilities
	_ = capsync.Plan{}
}

type fakeCapRunner struct{}

func (fakeCapRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (fakeCapRunner) Has(string) bool                                        { return false }
