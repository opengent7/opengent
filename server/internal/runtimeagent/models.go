package runtimeagent

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type ModelsRequest struct {
	ModelProviders []adapter.ModelProvider `json:"model_providers"`
	// 需重启时仍立即清空被移除协议或被禁用驱动的 T3 列表（环境不变、仍报 restart_required）；旧版忽略。
	ApplyRemovals bool `json:"apply_removals,omitempty"`
	// 随热同步透传最新租户 Provider 策略，确保运行中实例禁用/启用驱动时能及时触发重启与模型裁剪（D-131）。
	DriverPolicyEnforced   bool                   `json:"driver_policy_enforced,omitempty"`
	DriverPolicies         []adapter.DriverPolicy `json:"driver_policies,omitempty"`
	PersonalLoginPolicySet bool                   `json:"personal_login_policy_set,omitempty"`
	PersonalLoginDrivers   []string               `json:"personal_login_drivers,omitempty"`
}

// T3 每回合显式传所选模型，默认模型环境变量运行中不热更新（不触发重启）。
var defaultModelEnv = []string{"ANTHROPIC_MODEL", qwencode.EnvModel}

func (a *Agent) processEnv(env map[string]string, substituted bool) {
	if a.cfg.AgentProxy != "" {
		agentProxyEnv(env, a.cfg.AgentProxy)
	}
	if substituted || a.cfg.AgentProxy != "" {
		noProxyLoopback(env)
	}
}

func (a *Agent) finalizeProcessEnv(env, pkgEnv map[string]string, substituted bool) {
	maps.Copy(env, pkgEnv)
	a.processEnv(env, substituted)
}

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
	var nextPersonal []string
	personalShrank := false
	if req.PersonalLoginPolicySet {
		nextPersonal = domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
		personalShrank = domain.PersonalLoginDriversShrank(a.applied.PersonalLoginDrivers, nextPersonal)
	}
	if personalShrank {
		// 平台或租户收紧 D-129 个人登录白名单属于安全收紧：立即更新 og-init 白名单并清理磁盘凭据（D-131 B1）。
		if _, err := a.cfg.Init.Do(r.Context(), oginit.Request{
			Op:                   oginit.OpSyncPersonalLogin,
			PersonalLoginDrivers: nextPersonal,
		}); err != nil && !strings.Contains(err.Error(), "unknown op") {
			a.cfg.Logger.Warn("sync tightened personal login policy", "error", err)
			writeSyncError(w, err, SyncResult{RestartRequired: true, SecurityRestartRequired: true})
			return
		}
	}
	if !a.applied.ModelGatewayOnly {
		writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true, SecurityRestartRequired: personalShrank})
		return
	}
	next := *a.applied
	next.ModelProviders = providers
	if req.DriverPolicyEnforced {
		next.DriverPolicyEnforced = true
		next.DriverPolicies = req.DriverPolicies
	}
	if req.PersonalLoginPolicySet {
		next.PersonalLoginDrivers = nextPersonal
	}
	ex, err := Expand(next)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.processEnv(ex.Env, substituted || hasGatewayProxyMCP(next.Capabilities))
	settings, files := splitSettingsFile(ex.Files)
	_, appliedFiles := splitSettingsFile(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(ex.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(ex.Plan.CodexProvider, a.provider) || domain.ManagedPolicyDigest(ex.ManagedPolicy) != a.appliedManagedPolicy || personalShrank {
		a.cfg.Logger.Info("model list change needs a runtime restart", "model_providers", len(providers), "security_restart_required", personalShrank)
		res := SyncResult{RestartRequired: true, SecurityRestartRequired: personalShrank}
		if req.ApplyRemovals {
			trimmed, err := a.trimRemovedProtocols(r, providers, substituted, req.DriverPolicyEnforced, req.DriverPolicies)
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
	// 进程环境保持 T3 实际值不变（Codex 默认模型随下次能力同步写），同步刷新内存与 og-init 基线。
	a.applied, a.appliedFiles, a.provider, a.capBaseline, a.trimmedSettings = &next, ex.Files, ex.Plan.CodexProvider, nextBaseline, ""
	a.cfg.Logger.Info("model list updated", "model_providers", len(providers))
	writeJSON(w, http.StatusOK, SyncResult{})
}

// 须持 applyMu：展开时暂留旧驱动与被移除协议以检验其余环境不变，再清空被移除协议或被禁用驱动的 customModels。
func (a *Agent) trimRemovedProtocols(r *http.Request, providers []adapter.ModelProvider, substituted, policyEnforced bool, policies []adapter.DriverPolicy) (bool, error) {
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
	if !removed && !policyEnforced {
		return false, nil
	}
	next := *a.applied
	next.ModelProviders = kept
	full, err := Expand(next)
	if err != nil {
		return false, err
	}
	a.processEnv(full.Env, a.modelSubstituted || substituted || hasGatewayProxyMCP(next.Capabilities))
	settings, files := splitSettingsFile(full.Files)
	_, appliedFiles := splitSettingsFile(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(full.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(full.Plan.CodexProvider, a.provider) || domain.ManagedPolicyDigest(full.ManagedPolicy) != a.appliedManagedPolicy {
		return false, nil
	}
	rest := *a.applied
	rest.ModelProviders = remaining
	if policyEnforced {
		rest.DriverPolicyEnforced = true
		rest.DriverPolicies = policies
	}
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
