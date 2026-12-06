package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func qwenAgent() adapter.ACPAgent {
	return adapter.ACPAgent{
		Key: "qwen-code", DisplayName: "Qwen Code", Version: "0.25.3", Args: []string{"--acp"}, AuthMethodID: "openai",
		ModelProviderType: "openai", Wrapper: "qwen",
		Package: adapter.ACPPackage{
			NPM: "@qwen-code/qwen-code@0.25.3", Registry: "https://registry.npmjs.org/",
			Integrity: "sha512-oEQlxLRQHqIMO/zgE9CVqesZpJA6FrpiJMDLC8tl4c5ARicyYP4A5EfOK/F/6c6NXuVhLLNirloIGA+ivqZpiw==",
		},
	}
}

type settingsFile struct {
	ProviderInstances map[string]map[string]any `json:"providerInstances"`
}

func t3Settings(t *testing.T, ex Expanded) settingsFile {
	t.Helper()
	for _, f := range ex.Files {
		if f.Path == T3SettingsPath {
			var s settingsFile
			if err := json.Unmarshal([]byte(f.Content), &s); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	t.Fatal("no T3 settings")
	return settingsFile{}
}

func TestExpandACPAgents(t *testing.T) {
	anthropic := adapter.ModelProvider{Type: "anthropic", APIKey: "og-ph-1", BaseURL: "http://127.0.0.1:7447/p/mp_a", Models: []adapter.Model{{Slug: "claude-x"}}}
	openai := adapter.ModelProvider{Type: "openai", APIKey: "og-ph-1", BaseURL: "http://127.0.0.1:7447/p/mp_o", Models: []adapter.Model{{Slug: "qwen3-coder-plus"}, {Slug: "gpt-6"}}}
	unknown := qwenAgent()
	unknown.Key = "gemini"
	cases := []struct {
		name      string
		providers []adapter.ModelProvider
		agents    []adapter.ACPAgent
		instances []string
		acp       []string
		warning   string
	}{
		{
			name: "qwen code next to claude and codex", providers: []adapter.ModelProvider{anthropic, openai},
			agents: []adapter.ACPAgent{qwenAgent()}, instances: []string{"claudeAgent", "codex", "qwen-code"}, acp: []string{"qwen-code"},
		},
		{
			name: "no openai provider", providers: []adapter.ModelProvider{anthropic},
			agents: []adapter.ACPAgent{qwenAgent()}, instances: []string{"claudeAgent"}, warning: "no openai model provider",
		},
		{
			name: "no adapter in this runtime", providers: []adapter.ModelProvider{openai},
			agents: []adapter.ACPAgent{unknown}, instances: []string{"codex"}, warning: "no adapter",
		},
		{name: "no acp agents", providers: []adapter.ModelProvider{openai}, instances: []string{"codex"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ex, err := Expand(ConfigRequest{ModelProviders: tc.providers, ACPAgents: tc.agents})
			if err != nil {
				t.Fatal(err)
			}
			s := t3Settings(t, ex)
			var got []string
			for k := range s.ProviderInstances {
				got = append(got, k)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.instances) {
				t.Fatalf("providerInstances = %v, want %v", got, tc.instances)
			}
			if !slices.Equal(ex.ACPAgents, tc.acp) {
				t.Fatalf("acp agents = %v, want %v", ex.ACPAgents, tc.acp)
			}
			if tc.warning != "" && (len(ex.Warnings) != 1 || !strings.Contains(ex.Warnings[0], tc.warning)) {
				t.Fatalf("warnings = %v, want %q", ex.Warnings, tc.warning)
			}
			if tc.warning == "" && len(ex.Warnings) != 0 {
				t.Fatalf("unexpected warnings %v", ex.Warnings)
			}
			if q, ok := s.ProviderInstances["qwen-code"]; ok {
				cfg := q["config"].(map[string]any)
				if q["driver"] != "acpRegistry" || q["enabled"] != true || cfg["source"] != "local" ||
					cfg["commandPath"] != "/opt/opengent/bin/qwen" || cfg["authMethodId"] != "openai" {
					t.Fatalf("qwen instance: %+v", q)
				}
				// Qwen Code 只能用经 OPENAI_MODEL 指定的第一个模型，customModels 是它在 ACP 中的模型 ID。
				if models := cfg["customModels"].([]any); len(models) != 1 || models[0] != "$runtime|openai|qwen3-coder-plus(openai)" {
					t.Fatalf("customModels must be Qwen Code's ACP id of the first model: %v", models)
				}
				if ex.Env["OPENGENT_QWEN_API_KEY"] != "og-ph-1" || ex.Env["OPENGENT_QWEN_BASE_URL"] != "http://127.0.0.1:7447/p/mp_o" {
					t.Fatalf("qwen env: %v", ex.Env)
				}
				// Codex 的条目保持原样（没有 enabled 等新字段）。
				if _, ok := s.ProviderInstances["codex"]["enabled"]; ok {
					t.Fatal("builtin entries must keep their shape")
				}
			}
		})
	}
}

// acpInit 模拟 og-init 的 install_acp 与 start_runtime。
type acpInit struct {
	mu       sync.Mutex
	results  []oginit.ACPInstallResult
	failErr  error
	installs []oginit.Request
	start    *oginit.Request
}

func (f *acpInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req.Op {
	case oginit.OpInstallACP:
		f.installs = append(f.installs, req)
		if f.failErr != nil {
			return nil, f.failErr
		}
		return &oginit.Response{OK: true, ACP: f.results}, nil
	case oginit.OpStartRuntime:
		f.start = &req
		return &oginit.Response{OK: true}, nil
	case oginit.OpStatus:
		return &oginit.Response{OK: true, Status: &oginit.Status{}}, nil
	}
	return &oginit.Response{Error: "unknown"}, nil
}

func TestPutConfigInstallsACPAgents(t *testing.T) {
	openai := adapter.ModelProvider{Type: "openai", APIKey: "sk-direct", BaseURL: "https://llm.example.com/v1", Models: []adapter.Model{{Slug: "qwen3-coder-plus"}}}
	binary := qwenAgent()
	binary.Package = adapter.ACPPackage{Binary: map[string]adapter.ACPBinaryArtifact{"linux-riscv": {URL: "https://x.example.com/q.tgz", SHA256: strings.Repeat("a", 64), Command: "q"}}}
	cases := []struct {
		name     string
		init     *acpInit
		agents   []adapter.ACPAgent
		proxy    string
		state    string
		inT3     bool
		installs int
	}{
		{
			name: "installed", init: &acpInit{results: []oginit.ACPInstallResult{{Key: "qwen-code", Version: "0.25.3", OK: true, Cached: true}}},
			agents: []adapter.ACPAgent{qwenAgent()}, state: ACPReady, inT3: true, installs: 1, proxy: "http://127.0.0.1:7449",
		},
		{
			name: "integrity mismatch", init: &acpInit{results: []oginit.ACPInstallResult{{Key: "qwen-code", Version: "0.25.3", Error: "integrity mismatch: the registry served sha512-x"}}},
			agents: []adapter.ACPAgent{qwenAgent()}, state: ACPInstallFailed, installs: 1,
		},
		{
			name: "og-init unavailable", init: &acpInit{failErr: errors.New("connect og-init: refused")},
			agents: []adapter.ACPAgent{qwenAgent()}, state: ACPInstallFailed, installs: 1,
		},
		{
			name: "no binary for this platform", init: &acpInit{},
			agents: []adapter.ACPAgent{binary}, state: ACPInstallFailed, installs: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent := &Agent{cfg: Config{Init: tc.init, Logger: quiet, AgentProxy: tc.proxy}}
			body, err := json.Marshal(ConfigRequest{ModelProviders: []adapter.ModelProvider{openai}, ACPAgents: tc.agents})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			agent.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var res SyncResult
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.ACPAgents) != 1 || res.ACPAgents[0].State != tc.state {
				t.Fatalf("result: %s", rec.Body.String())
			}
			if len(tc.init.installs) != tc.installs {
				t.Fatalf("install requests = %d, want %d", len(tc.init.installs), tc.installs)
			}
			if tc.installs > 0 {
				in := tc.init.installs[0]
				if in.ACP[0].NPM != "@qwen-code/qwen-code@0.25.3" || in.ACP[0].Bin != "qwen" || in.ACP[0].Registry == "" {
					t.Fatalf("install request: %+v", in.ACP)
				}
				if tc.proxy != "" && (in.Env["HTTPS_PROXY"] != tc.proxy || in.Env["OPENAI_API_KEY"] != "") {
					t.Fatalf("install env must only carry the proxy: %v", in.Env)
				}
			}
			// 启动请求总是发出（失败不阻止实例启动）；只有安装成功的 Agent 写入 T3 设置。
			if tc.init.start == nil {
				t.Fatal("the runtime must start even when the install fails")
			}
			var settings settingsFile
			for _, f := range tc.init.start.Files {
				if f.Path == T3SettingsPath {
					if err := json.Unmarshal([]byte(f.Content), &settings); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, ok := settings.ProviderInstances["qwen-code"]; ok != tc.inT3 {
				t.Fatalf("qwen-code in T3 settings = %v, want %v", ok, tc.inT3)
			}
			if st := agent.acp.Load(); st == nil || (*st)[0].State != tc.state {
				t.Fatalf("status not recorded: %+v", st)
			}
		})
	}
}

// TestPutConfigBaselineEntropyFailureDoesNotInstallACPOrPublishStatus 验证 PUT /v1/config 在基线随机盐熵源失败时
// 必须在调用 OpInstallACP 与发布新 ACP / Agent 制品状态前 fail closed 返回 500，且在 OpStartRuntime 被拒绝或判定 stale 时
// 也不得覆写既有 GET /v1/status 报告的已接受状态（D-126 P3 回归）。
func TestPutConfigBaselineEntropyFailureDoesNotInstallACPOrPublishStatus(t *testing.T) {
	openai := adapter.ModelProvider{Type: "openai", APIKey: "sk-direct", BaseURL: "https://llm.example.com/v1", Models: []adapter.Model{{Slug: "qwen3-coder-plus"}}}
	init := &acpInit{results: []oginit.ACPInstallResult{{Key: "qwen-code", Version: "0.25.3", OK: true}}}
	agent := &Agent{cfg: Config{Init: init, Logger: quiet}}
	prevACP := []ACPAgentStatus{{Key: "qwen-code", Version: "0.25.2", State: ACPReady}}
	prevPkgs := []AgentPackageStatus{{Key: "claude-code", Version: "1.0.0", State: AgentPackageReady}}
	agent.acp.Store(&prevACP)
	agent.agentPackages.Store(&prevPkgs)

	origRand := baselineRandReader
	baselineRandReader = errRandReader{err: errors.New("entropy unavailable")}
	t.Cleanup(func() { baselineRandReader = origRand })

	body, err := json.Marshal(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{openai},
		ACPAgents:      []adapter.ACPAgent{qwenAgent()},
		AgentPackages:  []AgentPackage{{Key: "claude-code", Version: "2.0.0"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	agent.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s, want 500", rec.Code, rec.Body.String())
	}
	if len(init.installs) != 0 {
		t.Fatalf("OpInstallACP must not run when baseline entropy fails, got %d calls", len(init.installs))
	}
	if init.start != nil {
		t.Fatalf("OpStartRuntime must not run when baseline entropy fails")
	}
	statusRec := httptest.NewRecorder()
	agent.status(statusRec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status endpoint = %d body=%s", statusRec.Code, statusRec.Body.String())
	}
	var st StatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.ACPAgents) != 1 || st.ACPAgents[0].Version != "0.25.2" || st.ACPAgents[0].State != ACPReady {
		t.Fatalf("GET /v1/status ACP agents mutated on entropy failure: %+v", st.ACPAgents)
	}
	if len(st.AgentPackages) != 1 || st.AgentPackages[0].Version != "1.0.0" || st.AgentPackages[0].State != AgentPackageReady {
		t.Fatalf("GET /v1/status agent packages mutated on entropy failure: %+v", st.AgentPackages)
	}

	// 恢复熵源，验证 OpStartRuntime 返回 Stale=true 时也不得发布未接受的 ACP / 制品状态。
	baselineRandReader = origRand
	staleInit := &staleStartACPInit{acpInit: &acpInit{results: []oginit.ACPInstallResult{{Key: "qwen-code", Version: "0.25.3", OK: true}}}}
	agent.cfg.Init = staleInit
	rec2 := httptest.NewRecorder()
	agent.putConfig(rec2, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec2.Code != http.StatusConflict {
		t.Fatalf("stale start status = %d body=%s, want 409", rec2.Code, rec2.Body.String())
	}
	statusRec2 := httptest.NewRecorder()
	agent.status(statusRec2, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st2 StatusResponse
	if err := json.Unmarshal(statusRec2.Body.Bytes(), &st2); err != nil {
		t.Fatal(err)
	}
	if len(st2.ACPAgents) != 1 || st2.ACPAgents[0].Version != "0.25.2" || st2.ACPAgents[0].State != ACPReady {
		t.Fatalf("GET /v1/status ACP agents mutated on stale OpStartRuntime: %+v", st2.ACPAgents)
	}
	if len(st2.AgentPackages) != 1 || st2.AgentPackages[0].Version != "1.0.0" || st2.AgentPackages[0].State != AgentPackageReady {
		t.Fatalf("GET /v1/status agent packages mutated on stale OpStartRuntime: %+v", st2.AgentPackages)
	}
}

type staleStartACPInit struct{ *acpInit }

func (f *staleStartACPInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpStartRuntime {
		return &oginit.Response{OK: true, Stale: true}, nil
	}
	return f.acpInit.Do(ctx, req)
}
