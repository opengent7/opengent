package runtimeagent

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// ModelsRequest 是运行中实例的模型网关条目（PUT /v1/models，plan-model-gateway-plugins §7 阶段 4）：与启动配置中的网关
// 条目相同（每个协议一条，不带 ID 与 Key）。没有条目表示所有协议都没有可用的路由组。
type ModelsRequest struct {
	ModelProviders []adapter.ModelProvider `json:"model_providers"`
}

// defaultModelEnv 是 Agent 的默认模型变量（列表首项）。T3 每个回合都显式传入所选模型，这些变量只是 Agent 自身的默认值，
// 运行中不更新；下一次启动时随新的列表更新。
var defaultModelEnv = []string{"ANTHROPIC_MODEL", qwencode.EnvModel}

// processEnv 补上 Agent 进程的代理变量；使用本地模型端点时把回环地址加入 NO_PROXY。
func (a *Agent) processEnv(env map[string]string, substituted bool) {
	if a.cfg.AgentProxy != "" {
		agentProxyEnv(env, a.cfg.AgentProxy)
	}
	if substituted || a.cfg.AgentProxy != "" {
		noProxyLoopback(env)
	}
}

// putModels 在运行中更新模型网关的模型列表：以最近一次启动的配置替换网关条目后重新展开；如果只有 T3 设置中的
// providerInstances 不同（进程环境、其他文件与 Codex 托管供应商不变，默认模型变量除外），经 og-init 合并写入设置文件，
// T3 重新读取后把新的列表推送给已连接的客户端，不重启 T3、不中断回合。否则（协议增减、端点变化、启动配置不是网关专用）
// 不写入并返回 restart_required，由下一次启动类操作生效。
func (a *Agent) putModels(w http.ResponseWriter, r *http.Request) {
	var req ModelsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid models"})
		return
	}
	for _, p := range req.ModelProviders {
		if p.Gateway == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "only model gateway entries can be updated while running"})
			return
		}
	}
	providers, substituted, err := a.substituteProviders(req.ModelProviders)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.applied == nil || a.runEnv == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the runtime has not been configured yet"})
		return
	}
	if !a.applied.ModelGatewayOnly {
		writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true})
		return
	}
	next := *a.applied
	next.ModelProviders = providers
	ex, err := Expand(next)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.processEnv(ex.Env, substituted)
	settings, files := splitSettingsFile(ex.Files)
	_, appliedFiles := splitSettingsFile(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(ex.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(ex.Plan.CodexProvider, a.provider) {
		a.cfg.Logger.Info("model list change needs a runtime restart", "model_providers", len(providers))
		writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true})
		return
	}
	if _, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpSyncModels, Files: []oginit.File{*settings}}); err != nil {
		a.cfg.Logger.Warn("sync models", "error", err)
		writeSyncError(w, err, SyncResult{})
		return
	}
	// Codex 的默认模型随下一次能力同步写入 config.toml；进程环境保持 T3 实际使用的值。
	a.applied, a.appliedFiles, a.provider = &next, ex.Files, ex.Plan.CodexProvider
	a.cfg.Logger.Info("model list updated", "model_providers", len(providers))
	writeJSON(w, http.StatusOK, SyncResult{})
}

// splitSettingsFile 把 T3 设置补丁与其余文件分开。
func splitSettingsFile(files []oginit.File) (*oginit.File, []oginit.File) {
	var settings *oginit.File
	rest := make([]oginit.File, 0, len(files))
	for i := range files {
		if files[i].Path == T3SettingsPath {
			settings = &files[i]
			continue
		}
		rest = append(rest, files[i])
	}
	return settings, rest
}

func sameFile(a, b oginit.File) bool {
	return a.Path == b.Path && a.Content == b.Content && a.Mode == b.Mode && a.Delete == b.Delete && a.MergeJSON == b.MergeJSON &&
		maps.EqualFunc(a.ModelLists, b.ModelLists, slices.Equal)
}

func sameEnvExceptDefaults(a, b map[string]string) bool {
	a, b = maps.Clone(a), maps.Clone(b)
	for _, k := range defaultModelEnv {
		_, inA := a[k]
		_, inB := b[k]
		if inA != inB {
			return false
		}
		delete(a, k)
		delete(b, k)
	}
	return maps.Equal(a, b)
}

func sameCodexEndpoint(a, b *capsync.CodexProvider) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.BaseURL == b.BaseURL && a.EnvKey == b.EnvKey
}
