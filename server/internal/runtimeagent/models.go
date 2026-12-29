package runtimeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type ModelsRequest struct {
	RunOpID                     string                  `json:"run_op_id,omitempty"`
	ConfigSeq                   int64                   `json:"config_seq,omitempty"`
	PolicyGeneration            int64                   `json:"policy_generation,omitempty"`
	ModelProviders              []adapter.ModelProvider `json:"model_providers"`
	ApplyRemovals               bool                    `json:"apply_removals,omitempty"`
	DriverPolicyEnforced        bool                    `json:"driver_policy_enforced,omitempty"`
	DriverPolicies              []adapter.DriverPolicy  `json:"driver_policies,omitempty"`
	PersonalLoginPolicySet      bool                    `json:"personal_login_policy_set,omitempty"`
	PersonalLoginDrivers        []string                `json:"personal_login_drivers,omitempty"`
	AllowUnroutedMemberModelEnv *bool                   `json:"allow_unrouted_member_model_env,omitempty"`
	ManagedModelTypesSet        bool                    `json:"managed_model_types_set,omitempty"`
	ManagedModelTypes           []string                `json:"managed_model_types,omitempty"`
	ACPAgentsSet                bool                    `json:"acp_agents_set,omitempty"`
	ACPAgents                   []adapter.ACPAgent      `json:"acp_agents,omitempty"`
}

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
	if p := a.appliedProjection; p != nil {
		if req.RunOpID != p.RunOpID || req.ConfigSeq < p.ConfigSeq || req.PolicyGeneration < p.PolicyGeneration {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "stale managed model projection"})
			return
		}
		if req.PolicyGeneration != p.PolicyGeneration {
			writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true, SecurityRestartRequired: true})
			return
		}
	} else if req.PolicyGeneration != 0 {
		writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true, SecurityRestartRequired: true})
		return
	}
	var nextPersonal []string
	personalShrank := false
	if req.PersonalLoginPolicySet {
		nextPersonal = availablePersonalLoginDrivers(req.PersonalLoginDrivers, a.applied.InstalledCLIs)
		personalShrank = domain.PersonalLoginDriversShrank(a.applied.PersonalLoginDrivers, nextPersonal)
	}
	var scrubbedSubscriptions []string
	var acpStatuses []ACPAgentStatus
	var modelsReceipt *domain.PolicyReceipt
	writeErrorWithSync := func(status int, err error, restartRequired bool) {
		writeJSON(w, status, struct {
			SyncResult
			Error string `json:"error"`
		}{
			SyncResult: SyncResult{
				PolicyReceipt:           modelsReceipt,
				RestartRequired:         restartRequired || personalShrank,
				SecurityRestartRequired: personalShrank,
				ScrubbedSubscriptions:   scrubbedSubscriptions,
				ACPAgents:               acpStatuses,
			},
			Error: err.Error(),
		})
	}
	if personalShrank {
		syncResp, err := a.cfg.Init.Do(r.Context(), oginit.Request{
			Op:                   oginit.OpSyncPersonalLogin,
			PersonalLoginDrivers: nextPersonal,
		})
		if syncResp != nil {
			scrubbedSubscriptions = syncResp.ScrubbedSubscriptions
		}
		if err != nil && !strings.Contains(err.Error(), "unknown op") {
			a.cfg.Logger.Warn("sync tightened personal login policy", "error", err)
			writeSyncError(w, err, SyncResult{
				RestartRequired:         true,
				SecurityRestartRequired: true,
				ScrubbedSubscriptions:   scrubbedSubscriptions,
			})
			return
		}
	}
	if !a.applied.ModelGatewayOnly {
		writeJSON(w, http.StatusOK, SyncResult{
			RestartRequired:         true,
			SecurityRestartRequired: personalShrank,
			ScrubbedSubscriptions:   scrubbedSubscriptions,
		})
		return
	}
	next := *a.applied
	if a.appliedProjection != nil {
		next.ConfigSeq = req.ConfigSeq
		next.PolicyGeneration = req.PolicyGeneration
	}
	next.ModelProviders = providers
	next.ModelBaseURL = a.ModelBaseURL()
	if req.DriverPolicyEnforced {
		next.DriverPolicyEnforced = true
		next.DriverPolicies = req.DriverPolicies
	}
	if req.PersonalLoginPolicySet {
		next.PersonalLoginDrivers = nextPersonal
	}
	if req.AllowUnroutedMemberModelEnv != nil {
		next.AllowUnroutedMemberModelEnv = *req.AllowUnroutedMemberModelEnv
	}
	if req.ManagedModelTypesSet {
		next.ManagedModelTypes = slices.Clone(req.ManagedModelTypes)
	}
	var nextOrigACP []adapter.ACPAgent
	var keptACP []adapter.ACPAgent
	var toInstallACP []adapter.ACPAgent
	if req.ACPAgentsSet && next.EntryModelEnv {
		nextOrigACP = slices.Clone(req.ACPAgents)
		for _, ag := range nextOrigACP {
			matched := false
			for _, cur := range a.applied.ACPAgents {
				if equalACPAgent(cur, ag) {
					matched = true
					break
				}
			}
			if matched {
				keptACP = append(keptACP, ag)
				acpStatuses = append(acpStatuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPReady, Cached: true})
			} else {
				toInstallACP = append(toInstallACP, ag)
			}
		}
		next.ACPAgents = nextOrigACP
	}
	ex, err := Expand(next)
	if err != nil {
		writeErrorWithSync(http.StatusBadRequest, err, false)
		return
	}
	a.finalizeProcessEnv(ex.Env, a.pkgEnv, substituted || hasGatewayProxyMCP(next.Capabilities) || next.EntryModelEnv)
	settings, hotSyncFiles, files := splitHotSyncModelFiles(ex.Files)
	_, _, appliedFiles := splitHotSyncModelFiles(a.appliedFiles)
	codexChanged := !sameCodexEndpoint(ex.Plan.CodexProvider, a.provider)
	canHotSyncCodex := next.EntryModelEnv && a.hasAppliedPlan
	needsRestart := func(expanded Expanded, sFile *oginit.File, otherFiles []oginit.File, codexDiff bool) bool {
		projected := expanded.ManagedProjection != nil
		settingsMissing := sFile == nil && !projected
		return settingsMissing || !sameEnvExceptDefaults(expanded.Env, a.runEnv) ||
			!slices.EqualFunc(otherFiles, appliedFiles, sameFile) || (codexDiff && (!canHotSyncCodex || projected)) ||
			expanded.ManagedPolicyDigest() != a.appliedManagedPolicy || personalShrank ||
			oginit.ManagedProjectionRequiresRestart(expanded.ManagedProjection, a.appliedProjection)
	}
	if p := ex.ManagedProjection; p != nil && p.ConfigSeq == a.appliedProjection.ConfigSeq && p.NormalizedDigest != a.appliedProjection.NormalizedDigest {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "conflicting managed model projection"})
		return
	}
	if needsRestart(ex, settings, files, codexChanged) {
		a.cfg.Logger.Info("model list change needs a runtime restart", "model_providers", len(providers), "security_restart_required", personalShrank)
		res := SyncResult{
			RestartRequired:         true,
			SecurityRestartRequired: personalShrank,
			ScrubbedSubscriptions:   scrubbedSubscriptions,
			ACPAgents:               acpStatuses,
		}
		if ex.ManagedProjection != nil {
			res.SecurityRestartRequired = true
		}
		if req.ApplyRemovals && ex.ManagedProjection == nil {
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
	if req.ACPAgentsSet && next.EntryModelEnv && len(toInstallACP) > 0 {
		installed, instStatuses := a.installACPAgents(r.Context(), toInstallACP, a.runEnv)
		keptACP = append(keptACP, installed...)
		acpStatuses = append(acpStatuses, instStatuses...)
		next.ACPAgents = keptACP
		ex, err = Expand(next)
		if err != nil {
			writeErrorWithSync(http.StatusBadRequest, err, false)
			return
		}
		a.finalizeProcessEnv(ex.Env, a.pkgEnv, substituted || hasGatewayProxyMCP(next.Capabilities) || next.EntryModelEnv)
		settings, hotSyncFiles, files = splitHotSyncModelFiles(ex.Files)
		codexChanged = !sameCodexEndpoint(ex.Plan.CodexProvider, a.provider)
		if needsRestart(ex, settings, files, codexChanged) {
			a.cfg.Logger.Info("model list change needs a runtime restart after ACP install", "model_providers", len(providers), "security_restart_required", personalShrank)
			writeJSON(w, http.StatusOK, SyncResult{
				RestartRequired:         true,
				SecurityRestartRequired: personalShrank,
				ScrubbedSubscriptions:   scrubbedSubscriptions,
				ACPAgents:               acpStatuses,
			})
			return
		}
	}
	if req.ACPAgentsSet && next.EntryModelEnv {
		acpStatuses = markACPConfigured(acpStatuses, ex.ACPAgents)
	}
	var (
		nextBaseline *capabilityBaseline
		rawBaseline  json.RawMessage
	)
	if a.capBaseline != nil {
		updated := a.capBaseline.withModelSync(ex.Plan.CodexProvider, ex.ProtectedEnvKeys)
		nextBaseline = &updated
	} else {
		updated, berr := buildCapabilityBaseline(a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, ex.ProtectedEnvKeys, ex.Plan.CodexProvider, a.applied != nil)
		if berr != nil {
			a.cfg.Logger.Warn("build capability baseline after model sync", "error", berr)
			writeErrorWithSync(http.StatusInternalServerError, errors.New("build capability baseline"), false)
			return
		}
		nextBaseline = &updated
	}
	a.protectedEnvKeys = ex.ProtectedEnvKeys
	if b, merr := json.Marshal(nextBaseline); merr == nil {
		rawBaseline = b
	}
	var updatedPlan *capsync.Plan
	if codexChanged && canHotSyncCodex {
		plan := a.appliedPlan
		plan.CodexProvider = ex.Plan.CodexProvider
		rawPlan, merr := json.Marshal(plan)
		if merr != nil {
			a.cfg.Logger.Warn("encode codex capability plan", "error", merr)
			writeErrorWithSync(http.StatusInternalServerError, errors.New("encode capability plan"), false)
			return
		}
		if resp, serr := a.cfg.Init.Do(r.Context(), oginit.Request{
			Op:           oginit.OpSyncCapabilities,
			Capabilities: rawPlan,
		}); serr != nil || (resp != nil && (!resp.OK || resp.Stale)) {
			status := http.StatusUnprocessableEntity
			if serr == nil && resp != nil {
				if resp.Stale {
					status = http.StatusConflict
					serr = errors.New("sync codex provider: stale capability revision")
				} else {
					serr = fmt.Errorf("sync codex provider: %s", resp.Error)
				}
			}
			a.cfg.Logger.Warn("sync codex provider config", "error", serr)
			writeErrorWithSync(status, serr, true)
			return
		}
		updatedPlan = &plan
	}
	var managedPolicy json.RawMessage
	if ex.ManagedProjection != nil {
		managedPolicy = ex.ManagedPolicy
	}
	initResp, err := a.cfg.Init.Do(r.Context(), oginit.Request{
		Op:                 oginit.OpSyncModels,
		Files:              hotSyncFiles,
		CapabilityBaseline: rawBaseline,
		ManagedProjection:  ex.ManagedProjection,
		ManagedPolicy:      managedPolicy,
		RunOpID:            next.RunOpID,
		ConfigSeq:          next.ConfigSeq,
	})
	modelsReceipt = a.recordProjectionFailure(initResp, ex.ManagedProjection)
	if err == nil {
		err = verifyProjectionResponse(initResp, ex.ManagedProjection)
	}
	if err != nil {
		if updatedPlan != nil {
			if prevRaw, rerr := json.Marshal(a.appliedPlan); rerr == nil {
				rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
				defer rbCancel()
				if _, rbErr := a.cfg.Init.Do(rbCtx, oginit.Request{
					Op:           oginit.OpSyncCapabilities,
					Capabilities: prevRaw,
				}); rbErr != nil {
					a.cfg.Logger.Warn("rollback codex provider config after sync_models failure", "error", rbErr)
				}
			}
		}
		a.cfg.Logger.Warn("sync models", "error", err)
		writeErrorWithSync(http.StatusUnprocessableEntity, err, false)
		return
	}
	if updatedPlan != nil {
		a.appliedPlan = *updatedPlan
	}
	if req.ACPAgentsSet && next.EntryModelEnv {
		a.appliedOrigACP = nextOrigACP
		a.acp.Store(&acpStatuses)
	}
	a.applied, a.appliedFiles, a.provider, a.capBaseline, a.trimmedSettings = &next, ex.Files, ex.Plan.CodexProvider, nextBaseline, ""
	a.appliedManagedPolicy = ex.ManagedPolicyDigest()
	a.appliedProjection = ex.ManagedProjection
	a.failedProjection = nil
	a.cfg.Logger.Info("model list updated", "model_providers", len(providers), "acp_agents", len(acpStatuses))
	res := SyncResult{PolicyReceipt: initResp.PolicyReceipt, ScrubbedSubscriptions: scrubbedSubscriptions, ACPAgents: acpStatuses}
	if ex.ManagedProjection != nil {
		a.populateSyncHandshake(&res, initResp, ex.ManagedPolicyDigest(), ex.ManagedProjection)
	}
	writeJSON(w, http.StatusOK, res)
}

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
	a.finalizeProcessEnv(full.Env, a.pkgEnv, a.modelSubstituted || substituted || hasGatewayProxyMCP(next.Capabilities) || next.EntryModelEnv)
	settings, _, files := splitHotSyncModelFiles(full.Files)
	_, _, appliedFiles := splitHotSyncModelFiles(a.appliedFiles)
	if settings == nil || !sameEnvExceptDefaults(full.Env, a.runEnv) || !slices.EqualFunc(files, appliedFiles, sameFile) ||
		!sameCodexEndpoint(full.Plan.CodexProvider, a.provider) || full.ManagedPolicyDigest() != a.appliedManagedPolicy {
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

func splitHotSyncModelFiles(files []oginit.File) (*oginit.File, []oginit.File, []oginit.File) {
	var settings *oginit.File
	hotSync := make([]oginit.File, 0, 2)
	rest := make([]oginit.File, 0, len(files))
	for i := range files {
		switch files[i].Path {
		case T3SettingsPath:
			settings = &files[i]
			hotSync = append(hotSync, files[i])
		case domain.PiModelsFilePath:
			hotSync = append(hotSync, files[i])
		default:
			rest = append(rest, files[i])
		}
	}
	return settings, hotSync, rest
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
