package runtimeagent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// POST /v1/ide（M6 C17）：只对平台组件开放；T3 配置之前 409；之后经 og-init 启动 code-server，只传代理变量与 Agent 制品
// 目录（第 275 项）。
func TestStartIDE(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	platform, node := h.http(&pc), h.http(&nc)
	base := "https://" + h.ctl

	if code := do(t, node, http.MethodPost, base+"/v1/ide", nil); code != http.StatusForbidden {
		t.Fatalf("node start ide: %d", code)
	}
	if code := do(t, platform, http.MethodPost, base+"/v1/ide", nil); code != http.StatusConflict {
		t.Fatalf("start ide before config: %d", code)
	}
	// Agent 制品目录在真实流程中由 checkAgentPackages 加入 T3 的环境；这里直接放进配置的环境。
	const agentHome = "/opt/opengent/agents/claude-code/2.1.308"
	body, _ := json.Marshal(ConfigRequest{Env: map[string]string{
		"OPENAI_API_KEY": "sk-test", "HTTPS_PROXY": "http://egress:3128", "OPENGENT_AGENT_HOME_CLAUDE_CODE": agentHome,
	}})
	if code := do(t, platform, http.MethodPut, base+"/v1/config", body); code != http.StatusNoContent {
		t.Fatalf("put config: %d", code)
	}
	for i, wantStarted := range []bool{true, false} {
		resp, err := platform.Post(base+"/v1/ide", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		var st IDEStatus
		err = json.NewDecoder(resp.Body).Decode(&st)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || st != (IDEStatus{Running: true, Port: oginit.IDEPort, Started: wantStarted}) {
			t.Fatalf("start ide #%d: %d %+v %v", i, resp.StatusCode, st, err)
		}
	}
	h.init.mu.Lock()
	last := h.init.reqs[len(h.init.reqs)-1]
	h.init.mu.Unlock()
	if last.Op != oginit.OpStartIDE || last.Env["HTTPS_PROXY"] != "http://egress:3128" || last.Env["OPENAI_API_KEY"] != "" ||
		last.Env["OPENGENT_AGENT_HOME_CLAUDE_CODE"] != agentHome || last.IDE == nil || *last.IDE != (oginit.IDEOptions{}) {
		t.Fatalf("start_ide request: %+v", last)
	}

	// 租户的 IDE 设置（待确认第 29 项①③）：inherit_t3 带上 T3 的全部环境，扩展市场原样交给 og-init。
	body, _ = json.Marshal(IDEOptions{TerminalEnv: IDETerminalInheritT3, ExtensionMarketplace: "custom", ExtensionGalleryURL: "https://vsx.example.com"})
	if code := do(t, platform, http.MethodPost, base+"/v1/ide", body); code != http.StatusOK {
		t.Fatalf("start ide with options: %d", code)
	}
	h.init.mu.Lock()
	last = h.init.reqs[len(h.init.reqs)-1]
	h.init.mu.Unlock()
	if last.Env["OPENAI_API_KEY"] != "sk-test" || last.Env["HTTPS_PROXY"] != "http://egress:3128" || last.IDE == nil ||
		*last.IDE != (oginit.IDEOptions{InheritEnv: true, Marketplace: "custom", GalleryURL: "https://vsx.example.com"}) {
		t.Fatalf("start_ide with options: %+v", last)
	}
	// 不合法的设置：400，不调用 og-init。
	n := len(h.init.reqs)
	for _, bad := range []string{`{"terminal_env":"all"}`, `{"extension_marketplace":"custom","extension_gallery_url":"http://x"}`, `{`} {
		if code := do(t, platform, http.MethodPost, base+"/v1/ide", []byte(bad)); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	h.init.mu.Lock()
	defer h.init.mu.Unlock()
	if len(h.init.reqs) != n {
		t.Fatal("invalid IDE settings must not reach og-init")
	}
}

func TestIDEOptionsDefaults(t *testing.T) {
	for o, want := range map[IDEOptions]bool{
		{}: true, {TerminalEnv: IDETerminalProxyOnly, ExtensionMarketplace: "default"}: true,
		{TerminalEnv: IDETerminalInheritT3}: false, {ExtensionMarketplace: "disabled"}: false,
	} {
		if o.Defaults() != want {
			t.Errorf("%+v: %v", o, !want)
		}
	}
}

// 经预览转发到 code-server 的连接计入活跃度（ide_connections），连接结束后归零；其他端口的预览不计入。
func TestActivityReportsIDEConnections(t *testing.T) {
	a := &Agent{cfg: Config{Logger: quiet}, activity: &activityReader{
		init: &fakeInit{}, runtimeAddr: "127.0.0.1:1", procRoot: t.TempDir(), agentUID: -1,
		client: &http.Client{Timeout: time.Second},
	}}
	activity := func() Activity {
		t.Helper()
		rec := httptest.NewRecorder()
		a.getActivity(rec, httptest.NewRequest(http.MethodGet, "/v1/activity", nil))
		var out Activity
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	doneIDE := a.trackPreview(oginit.IDEPort)
	doneIDE2 := a.trackPreview(oginit.IDEPort)
	doneDev := a.trackPreview(5173)
	if got := activity().IDEConnections; got != 0 {
		t.Fatalf("before the IDE was started: %d", got)
	}
	a.idePort.Store(oginit.IDEPort)
	if got := activity().IDEConnections; got != 2 {
		t.Fatalf("ide connections: %d", got)
	}
	doneIDE()
	doneIDE2()
	doneDev()
	if got := activity().IDEConnections; got != 0 || a.previewConnections(5173) != 0 {
		t.Fatalf("after the connections closed: %d", got)
	}
}
