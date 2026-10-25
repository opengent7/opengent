package runtimeagent

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func gatewayEntry(protocol string, slugs ...string) adapter.ModelProvider {
	models := make([]adapter.Model, 0, len(slugs))
	for _, s := range slugs {
		models = append(models, adapter.Model{Slug: s})
	}
	return adapter.ModelProvider{Gateway: protocol, Type: adapter.GatewayType(protocol), Models: models}
}

// newModelAgent 返回代换已就绪的 Agent（本地模型端点 + 实例证书），不启动控制端口。
func newModelAgent(t *testing.T, init *fakeInit) *Agent {
	t.Helper()
	a := &Agent{cfg: Config{Init: init, Logger: quiet, CredentialEndpoint: "credentials.test:443"}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	a.mdl = lis
	a.SetIdentity(&Identity{dir: t.TempDir()})
	return a
}

func callJSON(t *testing.T, h http.HandlerFunc, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(b)))
	return rec
}

func (f *fakeInit) last() oginit.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

func (f *fakeInit) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

// TestPutModelsUpdatesModelListsWhileRunning 覆盖路由组变更的热更新：只有模型列表变化时只合并写 T3 设置（不重启），
// 协议增减或非网关专用的启动配置需要重启，不写入。
func TestPutModelsUpdatesModelListsWhileRunning(t *testing.T) {
	init := &fakeInit{}
	a := newModelAgent(t, init)

	if rec := callJSON(t, a.putModels, ModelsRequest{}); rec.Code != http.StatusConflict {
		t.Fatalf("before the first configuration: %d %s", rec.Code, rec.Body)
	}

	start := ConfigRequest{
		Env:              map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly: true,
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b"),
			gatewayEntry(adapter.GatewayResponses, "gpt-a"),
		},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("put config: %d %s", rec.Code, rec.Body)
	}
	runEnv := a.runEnv
	starts := init.count()

	// 只有模型列表变化（含默认模型）：写入一个只含 providerInstances 的设置补丁，进程环境不变。
	rec := callJSON(t, a.putModels, ModelsRequest{ModelProviders: []adapter.ModelProvider{
		gatewayEntry(adapter.GatewayAnthropic, "claude-c", "claude-a"),
		gatewayEntry(adapter.GatewayResponses, "gpt-a", "gpt-b"),
	}})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("models: %d %s", rec.Code, rec.Body)
	}
	if init.count() != starts+1 {
		t.Fatalf("expected one og-init request, got %d", init.count()-starts)
	}
	req := init.last()
	if req.Op != oginit.OpSyncModels || len(req.Env) != 0 || oginit.ValidModelSettingsFiles(req.Files) != nil {
		t.Fatalf("og-init request: %+v", req)
	}
	file := req.Files[0]
	if !strings.Contains(file.Content, `"claude-c"`) || !strings.Contains(file.Content, `"gpt-b"`) ||
		strings.Contains(file.Content, `"claude-b"`) || strings.Join(file.ModelLists["claudeAgent"], ",") != "claude-c,claude-a" {
		t.Fatalf("settings patch: %s %v", file.Content, file.ModelLists)
	}
	if a.runEnv["ANTHROPIC_MODEL"] != "claude-a" || len(a.runEnv) != len(runEnv) {
		t.Fatalf("the process environment must not change: %v", a.runEnv)
	}
	if a.provider == nil || a.provider.Model != "gpt-a" {
		t.Fatalf("codex provider: %+v", a.provider)
	}

	// 去掉一个协议：Codex 的环境与托管供应商随之变化，必须重启，不写入。
	rec = callJSON(t, a.putModels, ModelsRequest{ModelProviders: []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-c")}})
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || !res.RestartRequired || init.count() != starts+1 {
		t.Fatalf("protocol removal: %d %s requests=%d", rec.Code, rec.Body, init.count()-starts)
	}

	// 只有网关条目可以在运行中更新。
	legacy := adapter.ModelProvider{ID: "mdp_x", Substitute: true, Type: "anthropic", Models: []adapter.Model{{Slug: "x"}}}
	if rec := callJSON(t, a.putModels, ModelsRequest{ModelProviders: []adapter.ModelProvider{legacy}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("legacy entry: %d", rec.Code)
	}

	// 启动配置不是网关专用：模型来自模型供应商，运行中不更新。
	start.ModelGatewayOnly = false
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("put config: %d %s", rec.Code, rec.Body)
	}
	starts = init.count()
	rec = callJSON(t, a.putModels, ModelsRequest{ModelProviders: start.ModelProviders})
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || !res.RestartRequired || init.count() != starts {
		t.Fatalf("provider mode: %d %s", rec.Code, rec.Body)
	}
}
