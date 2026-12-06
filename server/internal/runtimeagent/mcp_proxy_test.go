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
	// 验证直连 MCP 名称为 gateway、请求头名为 Auth 时生成 OG_MCP_GATEWAY_AUTH，与 Gateway 占位变量 OG_GATEWAY_MCP_AUTH 完全互斥、不冲突。
	collisionSub, collisionUsed, err := agent.substituteMCPCapabilities(&Capabilities{
		Revision: 1,
		MCP: []MCPPayload{
			{ID: "mcp_direct_col", Name: "gateway", Kind: "remote", URL: "https://direct.example.com/mcp", Transport: "streamable_http", Headers: []MCPValue{{Name: "Auth", Value: "direct-secret-val", Secret: true}}, Version: 1},
			{ID: "mcp_gw1", Name: "linear", Kind: "remote", Transport: "streamable_http", GatewayProxy: true, Version: 1},
		},
	})
	if err != nil || !collisionUsed {
		t.Fatalf("collision substitute: used=%v err=%v", collisionUsed, err)
	}
	colEx, err := Expand(ConfigRequest{Capabilities: collisionSub})
	if err != nil {
		t.Fatal(err)
	}
	if colEx.Env["OG_MCP_GATEWAY_AUTH"] != "direct-secret-val" || colEx.Env[MCPGatewayAuthEnv] != "Bearer "+ph {
		t.Fatalf("direct and gateway MCP env vars collided: env=%v", colEx.Env)
	}
	if colEx.Plan.MCP[1].Headers["Authorization"].Var != MCPGatewayAuthEnv {
		t.Fatalf("gateway MCP Authorization header lost due to collision: %+v", colEx.Plan.MCP[1].Headers)
	}

	// NO_PROXY 含近似前缀（127.0.0.10）、CIDR（127.0.0.0/8，Node.js 26 不支持 CIDR 豁免）或缺 localhost 时均必须标记 RestartRequired。
	for _, tc := range []struct {
		noProxy     string
		wantRestart bool
	}{
		{"127.0.0.10,example.com", true},
		{"127.0.0.0/8,LOCALHOST", true},
		{"127.0.0.1", true},
		{"localhost", true},
		{"example.com, 127.0.0.1 , localhost", false},
		{"*", false},
	} {
		agent.applyMu.Lock()
		agent.runEnv = map[string]string{MCPGatewayAuthEnv: "Bearer " + ph, "NO_PROXY": tc.noProxy}
		agent.capEnvKeys = map[string]struct{}{MCPGatewayAuthEnv: {}}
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
	// 将带有真实密钥请求头的直连 MCP 切换为 Gateway 代理时，旧明文凭据仍留在已启动进程环境中：热同步必须报告 restart_required=true。
	agent.applyMu.Lock()
	agent.runEnv = map[string]string{
		MCPGatewayAuthEnv:             "Bearer " + ph,
		"OG_MCP_GITHUB_AUTHORIZATION": "Bearer real-direct-secret",
		"NO_PROXY":                    "127.0.0.1,localhost",
	}
	agent.capEnvKeys = map[string]struct{}{
		MCPGatewayAuthEnv:             {},
		"OG_MCP_GITHUB_AUTHORIZATION": {},
	}
	agent.applyMu.Unlock()
	wSwitch := httptest.NewRecorder()
	agent.putCapabilities(wSwitch, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if wSwitch.Code != http.StatusOK {
		t.Fatalf("putCapabilities direct->gateway status = %d", wSwitch.Code)
	}
	var switchRes SyncResult
	_ = json.Unmarshal(wSwitch.Body.Bytes(), &switchRes)
	if !switchRes.RestartRequired {
		t.Fatalf("expected restart_required=true when switching direct MCP with secret header to gateway mode")
	}
	// 运行中首次添加 Gateway MCP（runEnv 不含 OG_GATEWAY_MCP_AUTH）必须标记 RestartRequired。
	agent.applyMu.Lock()
	agent.runEnv = map[string]string{}
	agent.capEnvKeys = nil
	agent.applyMu.Unlock()
	w2 := httptest.NewRecorder()
	agent.putCapabilities(w2, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if w2.Code != http.StatusOK {
		t.Fatalf("putCapabilities 2 status = %d", w2.Code)
	}
	var syncRes2 SyncResult
	_ = json.Unmarshal(w2.Body.Bytes(), &syncRes2)
	if !syncRes2.RestartRequired {
		t.Fatalf("expected restart_required when OG_GATEWAY_MCP_AUTH is missing from runEnv")
	}

	// og-init 返回 Stale=true 时，putCapabilities 必须返回 409 Conflict（供控制面识别 ErrStaleCapabilities，绝不覆写重启标记）。
	agent.cfg.Init = fakeStaleInit{}
	agent.applyMu.Lock()
	agent.runEnv = map[string]string{MCPGatewayAuthEnv: "Bearer " + ph, "NO_PROXY": "127.0.0.1,localhost"}
	agent.capEnvKeys = map[string]struct{}{MCPGatewayAuthEnv: {}}
	agent.applyMu.Unlock()
	wStale := httptest.NewRecorder()
	agent.putCapabilities(wStale, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(syncBody))))
	if wStale.Code != http.StatusConflict || !strings.Contains(wStale.Body.String(), "stale") {
		t.Fatalf("stale capability sync: status=%d body=%s, want 409 stale", wStale.Code, wStale.Body.String())
	}

	_ = oginit.OpSyncCapabilities
	_ = capsync.Plan{}
}

func TestPutCapabilitiesPreservesStartupEnvPrecedence(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Version: "test", Logger: quiet, Init: &fakeInit{},
	})
	if err != nil {
		t.Fatal(err)
	}
	caps := &Capabilities{
		Revision: 10,
		MCP: []MCPPayload{
			{
				ID: "mcp_stdio_conflict", Name: "stdio-conflict", Kind: "stdio", Command: "echo",
				Env: []MCPValue{
					{Name: "SHARED_TOKEN", Value: "from-mcp", Secret: true},
					{Name: "SAME_TOKEN", Value: "identical", Secret: true},
					{Name: "MCP_ONLY_TOKEN", Value: "mcp-val", Secret: true},
				},
			},
		},
	}
	cfgBody, _ := json.Marshal(ConfigRequest{
		Secrets: []Secret{
			{FileName: "shared", EnvName: "SHARED_TOKEN", Value: "from-instance"},
			{FileName: "same", EnvName: "SAME_TOKEN", Value: "identical"},
			{FileName: "gw_collision", EnvName: MCPGatewayAuthEnv, Value: "from-user-secret"},
		},
		Capabilities: caps,
	})
	wCfg := httptest.NewRecorder()
	agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", strings.NewReader(string(cfgBody))))
	if wCfg.Code != http.StatusNoContent && wCfg.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d, body = %s", wCfg.Code, wCfg.Body.String())
	}
	if agent.runEnv["SHARED_TOKEN"] != "from-instance" {
		t.Fatalf("startup must prefer instance secret over conflicting stdio MCP env, got %q", agent.runEnv["SHARED_TOKEN"])
	}
	if agent.runEnv["MCP_ONLY_TOKEN"] != "mcp-val" {
		t.Fatalf("startup must inject non-conflicting stdio MCP env, got %q", agent.runEnv["MCP_ONLY_TOKEN"])
	}

	// 连续两次以完全相同的能力配置执行热同步：冲突警告必须保留，且两次均不得误报 restart_required=true。
	for attempt := 1; attempt <= 2; attempt++ {
		syncCaps := *caps
		syncCaps.Revision = int64(10 + attempt)
		body, _ := json.Marshal(syncCaps)
		rec := httptest.NewRecorder()
		agent.putCapabilities(rec, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: putCapabilities status = %d body = %s", attempt, rec.Code, rec.Body.String())
		}
		var res SyncResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		if res.RestartRequired {
			t.Fatalf("attempt %d: unchanged env conflict must not request restart (warnings=%v)", attempt, res.Warnings)
		}
		foundWarn := false
		for _, w := range res.Warnings {
			if strings.Contains(w, "SHARED_TOKEN") && strings.Contains(w, "already set to a different value") {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("attempt %d: expected collision warning for SHARED_TOKEN, got %v", attempt, res.Warnings)
		}
	}

	// 移除与实例密钥同值的 SAME_TOKEN 也不应误触发重启（由 baseEnv 持有）；但移除 MCP 独有的 MCP_ONLY_TOKEN 必须触发重启。
	dropSame := Capabilities{
		Revision: 20,
		MCP: []MCPPayload{{
			ID: "mcp_stdio_conflict", Name: "stdio-conflict", Kind: "stdio", Command: "echo",
			Env: []MCPValue{
				{Name: "SHARED_TOKEN", Value: "from-mcp", Secret: true},
				{Name: "MCP_ONLY_TOKEN", Value: "mcp-val", Secret: true},
			},
		}},
	}
	rawDropSame, _ := json.Marshal(dropSame)
	recDropSame := httptest.NewRecorder()
	agent.putCapabilities(recDropSame, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(rawDropSame))))
	var resDropSame SyncResult
	_ = json.Unmarshal(recDropSame.Body.Bytes(), &resDropSame)
	if resDropSame.RestartRequired {
		t.Fatalf("dropping MCP env that matched instance secret value must not require restart")
	}

	dropUnique := Capabilities{
		Revision: 21,
		MCP: []MCPPayload{{
			ID: "mcp_stdio_conflict", Name: "stdio-conflict", Kind: "stdio", Command: "echo",
			Env: []MCPValue{{Name: "SHARED_TOKEN", Value: "from-mcp", Secret: true}},
		}},
	}
	rawDropUnique, _ := json.Marshal(dropUnique)
	recDropUnique := httptest.NewRecorder()
	agent.putCapabilities(recDropUnique, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(rawDropUnique))))
	var resDropUnique SyncResult
	_ = json.Unmarshal(recDropUnique.Body.Bytes(), &resDropUnique)
	if !resDropUnique.RestartRequired {
		t.Fatalf("removing capability-owned MCP_ONLY_TOKEN must require restart")
	}
}

func TestPutCapabilitiesNoProxyParityWithAgentProxy(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Version: "test", Logger: quiet, Init: &fakeInit{},
		AgentProxy: "http://127.0.0.1:3128",
	})
	if err != nil {
		t.Fatal(err)
	}
	caps := &Capabilities{
		Revision: 30,
		MCP: []MCPPayload{{
			ID: "mcp_noproxy", Name: "stdio-noproxy", Kind: "stdio", Command: "echo",
			Env: []MCPValue{{Name: "NO_PROXY", Value: "example.com", Secret: true}},
		}},
	}
	cfgBody, _ := json.Marshal(ConfigRequest{Capabilities: caps})
	wCfg := httptest.NewRecorder()
	agent.putConfig(wCfg, httptest.NewRequest(http.MethodPut, "/v1/config", strings.NewReader(string(cfgBody))))
	if wCfg.Code != http.StatusNoContent && wCfg.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d, body = %s", wCfg.Code, wCfg.Body.String())
	}
	if agent.runEnv["NO_PROXY"] != "example.com,127.0.0.1,localhost" {
		t.Fatalf("startup NO_PROXY = %q, want example.com,127.0.0.1,localhost", agent.runEnv["NO_PROXY"])
	}

	// 1) 原样热同步两次：与启动阶段共用同一 finalizeProcessEnv 展开，绝不得误报 restart_required=true。
	for attempt := 1; attempt <= 2; attempt++ {
		syncCaps := *caps
		syncCaps.Revision = int64(30 + attempt)
		body, _ := json.Marshal(syncCaps)
		rec := httptest.NewRecorder()
		agent.putCapabilities(rec, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: status=%d body=%s", attempt, rec.Code, rec.Body.String())
		}
		var res SyncResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if res.RestartRequired {
			t.Fatalf("attempt %d: unchanged NO_PROXY under AgentProxy must not request restart", attempt)
		}
	}

	// 2) 实际变更 NO_PROXY 值（example.com → other.example.com）必须精确报告 restart_required=true。
	changed := Capabilities{
		Revision: 33,
		MCP: []MCPPayload{{
			ID: "mcp_noproxy", Name: "stdio-noproxy", Kind: "stdio", Command: "echo",
			Env: []MCPValue{{Name: "NO_PROXY", Value: "other.example.com", Secret: true}},
		}},
	}
	rawChanged, _ := json.Marshal(changed)
	recChanged := httptest.NewRecorder()
	agent.putCapabilities(recChanged, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(rawChanged))))
	var resChanged SyncResult
	_ = json.Unmarshal(recChanged.Body.Bytes(), &resChanged)
	if !resChanged.RestartRequired {
		t.Fatalf("changed NO_PROXY must request restart")
	}

	// 3) 移除能力提供的 NO_PROXY 也必须报告 restart_required=true。
	removed := Capabilities{Revision: 34}
	rawRemoved, _ := json.Marshal(removed)
	recRemoved := httptest.NewRecorder()
	agent.putCapabilities(recRemoved, httptest.NewRequest(http.MethodPut, "/v1/capabilities", strings.NewReader(string(rawRemoved))))
	var resRemoved SyncResult
	_ = json.Unmarshal(recRemoved.Body.Bytes(), &resRemoved)
	if !resRemoved.RestartRequired {
		t.Fatalf("removed NO_PROXY must request restart")
	}
}

type fakeStaleInit struct{}

func (fakeStaleInit) Do(context.Context, oginit.Request) (*oginit.Response, error) {
	return &oginit.Response{Stale: true}, nil
}

type fakeCapRunner struct{}

func (fakeCapRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (fakeCapRunner) Has(string) bool                                        { return false }
