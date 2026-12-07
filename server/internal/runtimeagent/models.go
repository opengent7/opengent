package runtimeagent

import (
	"encoding/json"
	"fmt"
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
	// ApplyRemovals 表示变更需要重启时仍立即去掉被移除协议的模型（租户策略 model_gateway_restart_changes 不是默认值，第 239 项）：
	// 这些协议在 T3 设置中的模型列表改为空，进程环境与其余协议的端点不变，仍返回 restart_required。旧版 Runtime Agent 忽略这个字段。
	ApplyRemovals bool `json:"apply_removals,omitempty"`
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

// finalizeProcessEnv 在能力展开之后应用包环境变量与代理/NO_PROXY 扩展，使启动配置与能力热同步产出完全一致的最终进程环境。
func (a *Agent) finalizeProcessEnv(env, pkgEnv map[string]string, substituted bool) {
	maps.Copy(env, pkgEnv)
	a.processEnv(env, substituted)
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
	a.processEnv(ex.Env, substituted || hasGatewayProxyMCP(next.Capabilities))
	settings, files := splitSettingsFile(ex.Files)
	_, appliedFiles := splitSettingsFile(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(ex.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(ex.Plan.CodexProvider, a.provider) {
		a.cfg.Logger.Info("model list change needs a runtime restart", "model_providers", len(providers))
		res := SyncResult{RestartRequired: true}
		if req.ApplyRemovals {
			trimmed, err := a.trimRemovedProtocols(r, providers, substituted)
			if err != nil {
				a.cfg.Logger.Warn("sync models", "error", err)
				writeSyncError(w, err, res)
				return
			}
			res.ModelsTrimmed = trimmed
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	var (
		nextBaseline *capabilityBaseline
		rawBaseline  json.RawMessage
	)
	if a.capBaseline != nil {
		updated := a.capBaseline.withCodexProvider(ex.Plan.CodexProvider)
		nextBaseline = &updated
	} else {
		updated, berr := buildCapabilityBaseline(a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, ex.Plan.CodexProvider, a.applied != nil)
		if berr != nil {
			a.cfg.Logger.Warn("build capability baseline after model sync", "error", berr)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "build capability baseline"})
			return
		}
		nextBaseline = &updated
	}
	if b, merr := json.Marshal(nextBaseline); merr == nil {
		rawBaseline = b
	}
	if _, err := a.cfg.Init.Do(r.Context(), oginit.Request{
		Op:                 oginit.OpSyncModels,
		Files:              []oginit.File{*settings},
		CapabilityBaseline: rawBaseline,
	}); err != nil {
		a.cfg.Logger.Warn("sync models", "error", err)
		writeSyncError(w, err, SyncResult{})
		return
	}
	// Codex 的默认模型随下一次能力同步写入 config.toml；进程环境保持 T3 实际使用的值，并同步刷新内存与 og-init 中的能力基线。
	a.applied, a.appliedFiles, a.provider, a.capBaseline, a.trimmedSettings = &next, ex.Files, ex.Plan.CodexProvider, nextBaseline, ""
	a.cfg.Logger.Info("model list updated", "model_providers", len(providers))
	writeJSON(w, http.StatusOK, SyncResult{})
}

// trimRemovedProtocols 处理需要重启的模型变更中被移除的协议（第 239 项，调用方持有 applyMu）：仍在请求中的协议取请求的模型列表、
// 被移除的协议保留启动时的条目，这样展开后的进程环境与文件与 T3 实际使用的相同；再把被移除协议对应的 Provider 实例的模型列表改为空
// （T3 平台模式只列出平台写入的 customModels，成员不能再选这些模型；Gateway 本来就会拒绝）。新增的协议与端点变化仍等重启。没有被移除的
// 协议、或保留的协议本身也需要重启时不写入，返回 false。
func (a *Agent) trimRemovedProtocols(r *http.Request, providers []adapter.ModelProvider, substituted bool) (bool, error) {
	byGateway := make(map[string]adapter.ModelProvider, len(providers))
	for _, p := range providers {
		byGateway[p.Gateway] = p
	}
	var kept, remaining []adapter.ModelProvider
	removed := false
	for _, p := range a.applied.ModelProviders {
		if np, ok := byGateway[p.Gateway]; ok {
			kept, remaining = append(kept, np), append(remaining, np)
			continue
		}
		kept, removed = append(kept, p), true
	}
	if !removed {
		return false, nil
	}
	next := *a.applied
	next.ModelProviders = kept
	full, err := Expand(next)
	if err != nil {
		return false, err
	}
	a.processEnv(full.Env, substituted || hasGatewayProxyMCP(next.Capabilities))
	settings, files := splitSettingsFile(full.Files)
	_, appliedFiles := splitSettingsFile(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(full.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(full.Plan.CodexProvider, a.provider) {
		return false, nil
	}
	rest := *a.applied
	rest.ModelProviders = remaining
	without, err := Expand(rest)
	if err != nil {
		return false, err
	}
	withoutSettings, _ := splitSettingsFile(without.Files)
	var drivers []string
	for d := range settings.ModelLists {
		if withoutSettings == nil || withoutSettings.ModelLists[d] == nil {
			drivers = append(drivers, d)
		}
	}
	if len(drivers) == 0 {
		return false, nil
	}
	patch, err := emptyModelLists(*settings, drivers)
	if err != nil {
		return false, err
	}
	if patch.Content == a.trimmedSettings {
		return true, nil
	}
	if _, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpSyncModels, Files: []oginit.File{patch}}); err != nil {
		return false, err
	}
	a.applied, a.appliedFiles, a.trimmedSettings = &next, full.Files, patch.Content
	a.cfg.Logger.Info("removed protocols' models taken out of the running model list", "drivers", len(drivers))
	return true, nil
}

// emptyModelLists 把设置补丁中这些 Provider 实例的模型列表（config.customModels 与 og-init 的 ModelLists）改为空。
func emptyModelLists(settings oginit.File, drivers []string) (oginit.File, error) {
	var doc map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(settings.Content), &doc); err != nil {
		return settings, fmt.Errorf("decode settings patch: %w", err)
	}
	lists := maps.Clone(settings.ModelLists)
	for _, d := range drivers {
		inst, ok := doc["providerInstances"][d]
		if !ok {
			continue
		}
		config, _ := inst["config"].(map[string]any)
		if config == nil {
			config = map[string]any{}
		}
		config["customModels"] = []any{}
		inst["config"] = config
		lists[d] = []string{}
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return settings, err
	}
	settings.Content, settings.ModelLists = string(b)+"\n", lists
	return settings, nil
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
